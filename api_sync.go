package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hekmon/cunits/v3"
)

/*
	Sync
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#sync
*/

const (
	syncAPIName = "sync"
	// separator of the files list of a peer (files of the piece being downloaded)
	peerFilesSeparator = "\n"
)

/*
	Get main data
*/

// GetMainDataDelta returns the changes since the response identified by rid (0 requests a full update).
// With rid > 0 the server only sends what changed: absent keys are nil in the returned delta.
// Use a MainData value and SyncMainData (or MainData.Apply) to maintain the merged state.
//
// A full update (FullUpdate true) carries every current item and no removal list: see MainDataDelta for when the
// server sends one. After a failed call, request rid 0 (as SyncMainData does): the server may have sent a
// response the client did not get, and qBittorrent ≤ 5.2 then computes the next deltas from it (a torrent the
// lost response added comes back with only its later changes). The request is a POST, which the Go HTTP client
// never sends again by itself (it may replay a GET whose answer it lost, the server having processed it).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-main-data
func (c *Client) GetMainDataDelta(ctx context.Context, rid int) (delta MainDataDelta, err error) {
	req, err := c.requestBuild(ctx, "POST", syncAPIName, "maindata", map[string]string{
		"rid": strconv.Itoa(rid),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &delta, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// SyncMainData fetches the changes since the last response applied to state (a full update for the zero
// value) and applies them: one call per poll keeps state up to date. The delta is returned as well,
// to know what changed. On error the items of state are left untouched and state.RID is reset to 0: the next
// call gets a full update (the server may have sent a response the client did not get, see GetMainDataDelta).
//
// A full update replaces the whole state and carries no removal list: the items it lacks are gone, the
// delta lists every current item (as added). The server sends one for the first call (or rid 0), after a
// failed call, on a new server session (an explicit Login, the automatic login of PasswordAuth after the session
// expired, a server restart) and when it no longer has the response state.RID identifies.
//
// The server keeps a single maindata sync state per session: poll it with one MainData state per session (per
// Client, and per API key for the Clients using APIKeyAuth). Several states polled alternately get a full
// update at each poll: the server computes a delta from the last response of the session only.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-main-data
func (c *Client) SyncMainData(ctx context.Context, state *MainData) (delta MainDataDelta, err error) {
	if state == nil {
		err = errors.New("state can not be nil")
		return
	}
	if delta, err = c.GetMainDataDelta(ctx, state.RID); err != nil {
		state.RID = 0 // a full update next time: the server may have processed the request
		err = fmt.Errorf("getting main data failed: %w", err)
		return
	}
	state.Apply(delta)
	return
}

// MainDataDelta is a sync/maindata response. When FullUpdate is false only the changes since the
// previous response are present: nil pointers (and nil maps or slices) mean "unchanged". A full update
// (FullUpdate true) carries every current item and no removal list (TorrentsRemoved, CategoriesRemoved,
// TagsRemoved, TrackersRemoved are empty): the items missing from it are gone. The server sends one for rid 0,
// on a new server session (a new login, a server restart) and when it no longer has the response rid identifies.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-main-data
type MainDataDelta struct {
	RID               int                         `json:"rid"`                          // Response ID, to send back for the next request
	FullUpdate        bool                        `json:"full_update,omitempty"`        // Whether the response contains all the data or partial data
	Torrents          map[string]TorrentInfoDelta `json:"torrents,omitempty"`           // Property: torrent hash, value: same as torrent list (new torrents are complete, changed ones only carry the changed keys)
	TorrentsRemoved   []string                    `json:"torrents_removed,omitempty"`   // List of hashes of torrents removed since last request
	Categories        map[string]CategoryDelta    `json:"categories,omitempty"`         // Info for categories added (complete) or changed (changed keys only) since last request
	CategoriesRemoved []string                    `json:"categories_removed,omitempty"` // List of categories removed since last request
	Tags              []string                    `json:"tags,omitempty"`               // List of tags added since last request
	TagsRemoved       []string                    `json:"tags_removed,omitempty"`       // List of tags removed since last request
	// undocumented
	Trackers map[string][]string `json:"trackers,omitempty"` // Property: tracker URL, value: complete list of the hashes of the torrents using it (for the trackers added or changed since last request)
	// undocumented
	TrackersRemoved []string          `json:"trackers_removed,omitempty"` // List of trackers no longer used by any torrent since last request
	ServerState     *ServerStateDelta `json:"server_state,omitempty"`     // Global transfer info (changed keys only), nil if nothing changed
}

// MainData is the state maintained from successive sync/maindata responses (see SyncMainData).
// Its zero value is ready to use: the first call gets a full update. Use one state per server session (see
// SyncMainData).
type MainData struct {
	RID         int                    // ID of the last response applied
	Torrents    map[string]TorrentInfo // Torrents by hash (TorrentInfo.Hash is filled from the key)
	Categories  map[string]Category    // Categories by name (Category.Name is filled from the key)
	Tags        []string               // All the tags
	Trackers    map[string][]string    // Hashes of the torrents using each tracker URL
	ServerState ServerState            // Global transfer info and server metrics
}

// Apply merges a sync/maindata response into the state: a full update replaces everything (with new maps: the
// maps of the state before it are left as they were, e.g. to find the items it no longer has, since it carries no
// removal list), a partial update only overwrites the keys present in the delta and drops the removed items.
func (md *MainData) Apply(delta MainDataDelta) {
	if delta.FullUpdate {
		md.Torrents = nil
		md.Categories = nil
		md.Tags = nil
		md.Trackers = nil
		md.ServerState = ServerState{}
	}
	md.RID = delta.RID
	// torrents
	if md.Torrents == nil {
		md.Torrents = make(map[string]TorrentInfo, len(delta.Torrents))
	}
	for hash, torrentDelta := range delta.Torrents {
		torrent := md.Torrents[hash] // zero value for a new torrent (the server sends it complete)
		torrentDelta.ApplyTo(&torrent)
		torrent.Hash = hash
		md.Torrents[hash] = torrent
	}
	for _, hash := range delta.TorrentsRemoved {
		delete(md.Torrents, hash)
	}
	// categories
	if md.Categories == nil {
		md.Categories = make(map[string]Category, len(delta.Categories))
	}
	for name, categoryDelta := range delta.Categories {
		category, found := md.Categories[name]
		if !found {
			category = newCategory() // same defaults as a decoded category for the keys older servers do not send
		}
		categoryDelta.ApplyTo(&category)
		category.Name = name
		md.Categories[name] = category
	}
	for _, name := range delta.CategoriesRemoved {
		delete(md.Categories, name)
	}
	// tags
	for _, tag := range delta.Tags {
		if !slices.Contains(md.Tags, tag) {
			md.Tags = append(md.Tags, tag)
		}
	}
	if len(delta.TagsRemoved) > 0 {
		md.Tags = slices.DeleteFunc(md.Tags, func(tag string) bool {
			return slices.Contains(delta.TagsRemoved, tag)
		})
	}
	if md.Tags == nil {
		md.Tags = []string{}
	}
	// trackers
	if md.Trackers == nil {
		md.Trackers = make(map[string][]string, len(delta.Trackers))
	}
	for tracker, hashes := range delta.Trackers {
		md.Trackers[tracker] = hashes
	}
	for _, tracker := range delta.TrackersRemoved {
		delete(md.Trackers, tracker)
	}
	// server state
	if delta.ServerState != nil {
		delta.ServerState.ApplyTo(&md.ServerState)
	}
}

/*
	Server state
*/

// ServerState contains the global transfer info and the server metrics sent in the sync/maindata
// server_state object (a superset of GlobalTransferInfo).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-main-data
type ServerState struct {
	DownloadSpeed      Speed            `json:"-"`                 // Global download rate
	DownloadedSession  cunits.Bits      `json:"-"`                 // Data downloaded this session
	UploadSpeed        Speed            `json:"-"`                 // Global upload rate
	UploadedSession    cunits.Bits      `json:"-"`                 // Data uploaded this session
	DownloadSpeedLimit Speed            `json:"-"`                 // Current download rate limit (alternative limit when enabled). UnlimitedSpeedLimit() if unlimited (0 on the wire).
	UploadSpeedLimit   Speed            `json:"-"`                 // Current upload rate limit (alternative limit when enabled). UnlimitedSpeedLimit() if unlimited (0 on the wire).
	DHTNodes           int              `json:"dht_nodes"`         // DHT nodes connected to
	ConnectionStatus   ConnectionStatus `json:"connection_status"` // Connection status
	// undocumented
	LastExternalAddressV4 string `json:"last_external_address_v4"` // Last external IPv4 address seen by the server, empty if unknown (qBittorrent ≥ 5.1)
	// undocumented
	LastExternalAddressV6 string `json:"last_external_address_v6"` // Last external IPv6 address seen by the server, empty if unknown (qBittorrent ≥ 5.1)
	Queueing              bool   `json:"queueing"`                 // True if torrent queueing is enabled
	UseAltSpeedLimits     bool   `json:"use_alt_speed_limits"`     // True if alternative speed limits are enabled
	// undocumented
	UseSubcategories bool          `json:"use_subcategories"` // True if subcategories are enabled (qBittorrent ≤ 5.1, sent in the full updates and, like the other keys, in the partial ones when it changes; qBittorrent ≥ 5.2 always uses them)
	RefreshInterval  time.Duration `json:"-"`                 // Transfer list refresh interval (milliseconds on the wire)
	// undocumented
	SessionPaused bool `json:"session_state"` // True if the BitTorrent session is paused (`session_state` on the wire, qBittorrent ≥ 5.3)
	// undocumented
	FreeSpaceOnDisk cunits.Bits `json:"-"` // Free space on the disk of the default save path, 0 while not computed yet (the server sends -1 until its first disk check)
	// undocumented
	AllTimeDownloaded cunits.Bits `json:"-"` // Data downloaded since the statistics were reset
	// undocumented
	AllTimeUploaded cunits.Bits `json:"-"` // Data uploaded since the statistics were reset
	// undocumented
	TotalWastedSession cunits.Bits `json:"-"` // Data wasted this session
	// undocumented
	GlobalRatio float64 `json:"-"` // All-time share ratio (2 decimals), -1 while it can not be computed (`-` on the wire). Formatted with the server locale on the wire; a value that can not be parsed is skipped (see ServerStateDelta): 0 in a full update, the previous value kept by MainData.Apply in a partial one.
	// undocumented
	TotalPeerConnections int `json:"total_peer_connections"` // Number of peer connections
	// undocumented
	ReadCacheHits float64 `json:"-"` // Read cache hits in percent (2 decimals, string formatted with the server locale on the wire, skipped if it can not be parsed, as GlobalRatio)
	// undocumented
	TotalBuffersSize cunits.Bits `json:"-"` // Size of the disk buffers in use
	// undocumented
	WriteCacheOverload float64 `json:"-"` // Write cache overload in percent (2 decimals, string formatted with the server locale on the wire, skipped if it can not be parsed, as GlobalRatio)
	// undocumented
	ReadCacheOverload float64 `json:"-"` // Read cache overload in percent (2 decimals, string formatted with the server locale on the wire, skipped if it can not be parsed, as GlobalRatio)
	// undocumented
	QueuedIOJobs int `json:"queued_io_jobs"` // Number of queued disk I/O jobs
	// undocumented
	AverageTimeQueue time.Duration `json:"-"` // Average disk job time (microseconds on the wire)
	// undocumented
	TotalQueuedSize cunits.Bits `json:"-"` // Data queued for disk I/O
	// undocumented
	RequestLatency time.Duration `json:"-"` // Disk request latency (microseconds on the wire, qBittorrent ≥ 5.3)
	// undocumented
	QueuedTrackerAnnounces int `json:"queued_tracker_announces"` // Number of queued tracker announces (qBittorrent ≥ 5.3)
}

// UnmarshalJSON decodes the server wire format into the Go types of ServerState (units, timestamps, sentinel values).
func (ss *ServerState) UnmarshalJSON(data []byte) (err error) {
	var delta ServerStateDelta
	if err = json.Unmarshal(data, &delta); err != nil {
		return
	}
	*ss = ServerState{}
	delta.ApplyTo(ss)
	return
}

// MarshalJSON encodes ServerState back into the server wire format (the reverse of UnmarshalJSON).
func (ss ServerState) MarshalJSON() ([]byte, error) {
	return json.Marshal(ss.delta())
}

// delta returns a ServerStateDelta with every field set (used to encode the full value).
func (ss ServerState) delta() ServerStateDelta {
	return ServerStateDelta{
		DownloadSpeed:          &ss.DownloadSpeed,
		DownloadedSession:      &ss.DownloadedSession,
		UploadSpeed:            &ss.UploadSpeed,
		UploadedSession:        &ss.UploadedSession,
		DownloadSpeedLimit:     &ss.DownloadSpeedLimit,
		UploadSpeedLimit:       &ss.UploadSpeedLimit,
		DHTNodes:               &ss.DHTNodes,
		ConnectionStatus:       &ss.ConnectionStatus,
		LastExternalAddressV4:  &ss.LastExternalAddressV4,
		LastExternalAddressV6:  &ss.LastExternalAddressV6,
		Queueing:               &ss.Queueing,
		UseAltSpeedLimits:      &ss.UseAltSpeedLimits,
		UseSubcategories:       &ss.UseSubcategories,
		RefreshInterval:        &ss.RefreshInterval,
		SessionPaused:          &ss.SessionPaused,
		FreeSpaceOnDisk:        &ss.FreeSpaceOnDisk,
		AllTimeDownloaded:      &ss.AllTimeDownloaded,
		AllTimeUploaded:        &ss.AllTimeUploaded,
		TotalWastedSession:     &ss.TotalWastedSession,
		GlobalRatio:            &ss.GlobalRatio,
		TotalPeerConnections:   &ss.TotalPeerConnections,
		ReadCacheHits:          &ss.ReadCacheHits,
		TotalBuffersSize:       &ss.TotalBuffersSize,
		WriteCacheOverload:     &ss.WriteCacheOverload,
		ReadCacheOverload:      &ss.ReadCacheOverload,
		QueuedIOJobs:           &ss.QueuedIOJobs,
		AverageTimeQueue:       &ss.AverageTimeQueue,
		TotalQueuedSize:        &ss.TotalQueuedSize,
		RequestLatency:         &ss.RequestLatency,
		QueuedTrackerAnnounces: &ss.QueuedTrackerAnnounces,
	}
}

// ServerStateDelta is a partial ServerState: nil fields were not sent (unchanged).
// Its JSON decoding is the only place where the server state wire values are converted
// (GlobalTransferInfo and ServerState decode through it).
//
// GlobalRatio, ReadCacheHits, WriteCacheOverload and ReadCacheOverload are sent as strings formatted with
// the locale of the server system ("1,00", "1.234,56", "1 234,56"...): they are parsed leniently, and a
// value that still can not be parsed (e.g. non ASCII digits) is left nil instead of failing the decoding.
// They are always encoded back with the C locale ("1234.56").
type ServerStateDelta struct {
	DownloadSpeed      *Speed            `json:"-"`                           // Global download rate
	DownloadedSession  *cunits.Bits      `json:"-"`                           // Data downloaded this session
	UploadSpeed        *Speed            `json:"-"`                           // Global upload rate
	UploadedSession    *cunits.Bits      `json:"-"`                           // Data uploaded this session
	DownloadSpeedLimit *Speed            `json:"-"`                           // Current download rate limit. UnlimitedSpeedLimit() if unlimited.
	UploadSpeedLimit   *Speed            `json:"-"`                           // Current upload rate limit. UnlimitedSpeedLimit() if unlimited.
	DHTNodes           *int              `json:"dht_nodes,omitempty"`         // DHT nodes connected to
	ConnectionStatus   *ConnectionStatus `json:"connection_status,omitempty"` // Connection status
	// undocumented
	LastExternalAddressV4 *string `json:"last_external_address_v4,omitempty"` // Last external IPv4 address (qBittorrent ≥ 5.1)
	// undocumented
	LastExternalAddressV6 *string `json:"last_external_address_v6,omitempty"` // Last external IPv6 address (qBittorrent ≥ 5.1)
	Queueing              *bool   `json:"queueing,omitempty"`                 // True if torrent queueing is enabled
	UseAltSpeedLimits     *bool   `json:"use_alt_speed_limits,omitempty"`     // True if alternative speed limits are enabled
	// undocumented
	UseSubcategories *bool          `json:"use_subcategories,omitempty"` // True if subcategories are enabled (qBittorrent ≤ 5.1)
	RefreshInterval  *time.Duration `json:"-"`                           // Transfer list refresh interval
	// undocumented
	SessionPaused *bool `json:"session_state,omitempty"` // True if the BitTorrent session is paused (qBittorrent ≥ 5.3)
	// undocumented
	FreeSpaceOnDisk *cunits.Bits `json:"-"` // Free space on the disk of the default save path, 0 while not computed yet (the server sends -1 until its first disk check)
	// undocumented
	AllTimeDownloaded *cunits.Bits `json:"-"` // Data downloaded since the statistics were reset
	// undocumented
	AllTimeUploaded *cunits.Bits `json:"-"` // Data uploaded since the statistics were reset
	// undocumented
	TotalWastedSession *cunits.Bits `json:"-"` // Data wasted this session
	// undocumented
	GlobalRatio *float64 `json:"-"` // All-time share ratio, -1 while it can not be computed
	// undocumented
	TotalPeerConnections *int `json:"total_peer_connections,omitempty"` // Number of peer connections
	// undocumented
	ReadCacheHits *float64 `json:"-"` // Read cache hits in percent
	// undocumented
	TotalBuffersSize *cunits.Bits `json:"-"` // Size of the disk buffers in use
	// undocumented
	WriteCacheOverload *float64 `json:"-"` // Write cache overload in percent
	// undocumented
	ReadCacheOverload *float64 `json:"-"` // Read cache overload in percent
	// undocumented
	QueuedIOJobs *int `json:"queued_io_jobs,omitempty"` // Number of queued disk I/O jobs
	// undocumented
	AverageTimeQueue *time.Duration `json:"-"` // Average disk job time
	// undocumented
	TotalQueuedSize *cunits.Bits `json:"-"` // Data queued for disk I/O
	// undocumented
	RequestLatency *time.Duration `json:"-"` // Disk request latency (qBittorrent ≥ 5.3)
	// undocumented
	QueuedTrackerAnnounces *int `json:"queued_tracker_announces,omitempty"` // Number of queued tracker announces (qBittorrent ≥ 5.3)
}

// globalRatioUnknownWireValue is what the server sends as global_ratio while no data was transferred.
const globalRatioUnknownWireValue = "-"

// UnmarshalJSON decodes the server wire format into the Go types of ServerStateDelta (units, timestamps, sentinel values).
func (ssd *ServerStateDelta) UnmarshalJSON(data []byte) (err error) {
	type mask ServerStateDelta
	tmp := struct {
		*mask
		// Custom unmarshaling
		DownloadSpeed      *int64  `json:"dl_info_speed"`        // Global download rate (bytes/s)
		DownloadedSession  *int64  `json:"dl_info_data"`         // Data downloaded this session (bytes)
		UploadSpeed        *int64  `json:"up_info_speed"`        // Global upload rate (bytes/s)
		UploadedSession    *int64  `json:"up_info_data"`         // Data uploaded this session (bytes)
		DownloadSpeedLimit *int64  `json:"dl_rate_limit"`        // Download rate limit (bytes/s), 0 if unlimited
		UploadSpeedLimit   *int64  `json:"up_rate_limit"`        // Upload rate limit (bytes/s), 0 if unlimited
		RefreshInterval    *int64  `json:"refresh_interval"`     // Transfer list refresh interval (milliseconds)
		FreeSpaceOnDisk    *int64  `json:"free_space_on_disk"`   // Free space on disk (bytes)
		AllTimeDownloaded  *int64  `json:"alltime_dl"`           // All-time downloaded data (bytes)
		AllTimeUploaded    *int64  `json:"alltime_ul"`           // All-time uploaded data (bytes)
		TotalWastedSession *int64  `json:"total_wasted_session"` // Data wasted this session (bytes)
		GlobalRatio        *string `json:"global_ratio"`         // All-time share ratio, "-" if unknown
		ReadCacheHits      *string `json:"read_cache_hits"`      // Read cache hits (percent)
		TotalBuffersSize   *int64  `json:"total_buffers_size"`   // Disk buffers size (bytes)
		WriteCacheOverload *string `json:"write_cache_overload"` // Write cache overload (percent)
		ReadCacheOverload  *string `json:"read_cache_overload"`  // Read cache overload (percent)
		AverageTimeQueue   *int64  `json:"average_time_queue"`   // Average disk job time (microseconds)
		TotalQueuedSize    *int64  `json:"total_queued_size"`    // Data queued for disk I/O (bytes)
		RequestLatency     *int64  `json:"request_latency"`      // Disk request latency (microseconds)
	}{
		mask: (*mask)(ssd),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	ssd.DownloadSpeed = optionalSpeedFromRate(tmp.DownloadSpeed)
	ssd.DownloadedSession = optionalBitsFromBytes(tmp.DownloadedSession)
	ssd.UploadSpeed = optionalSpeedFromRate(tmp.UploadSpeed)
	ssd.UploadedSession = optionalBitsFromBytes(tmp.UploadedSession)
	ssd.DownloadSpeedLimit = optionalSpeedFromLimit(tmp.DownloadSpeedLimit)
	ssd.UploadSpeedLimit = optionalSpeedFromLimit(tmp.UploadSpeedLimit)
	if tmp.RefreshInterval != nil {
		ssd.RefreshInterval = Duration(time.Duration(*tmp.RefreshInterval) * time.Millisecond)
	}
	ssd.FreeSpaceOnDisk = optionalBitsFromBytes(tmp.FreeSpaceOnDisk)
	ssd.AllTimeDownloaded = optionalBitsFromBytes(tmp.AllTimeDownloaded)
	ssd.AllTimeUploaded = optionalBitsFromBytes(tmp.AllTimeUploaded)
	ssd.TotalWastedSession = optionalBitsFromBytes(tmp.TotalWastedSession)
	// numbers formatted with the server locale: an unparsable value leaves the field unset instead of failing the decoding
	if tmp.GlobalRatio != nil && *tmp.GlobalRatio == globalRatioUnknownWireValue {
		ssd.GlobalRatio = Float64(-1)
	} else {
		ssd.GlobalRatio = parseOptionalWireFloat(tmp.GlobalRatio)
	}
	ssd.ReadCacheHits = parseOptionalWireFloat(tmp.ReadCacheHits)
	ssd.TotalBuffersSize = optionalBitsFromBytes(tmp.TotalBuffersSize)
	ssd.WriteCacheOverload = parseOptionalWireFloat(tmp.WriteCacheOverload)
	ssd.ReadCacheOverload = parseOptionalWireFloat(tmp.ReadCacheOverload)
	if tmp.AverageTimeQueue != nil {
		ssd.AverageTimeQueue = Duration(time.Duration(*tmp.AverageTimeQueue) * time.Microsecond)
	}
	ssd.TotalQueuedSize = optionalBitsFromBytes(tmp.TotalQueuedSize)
	if tmp.RequestLatency != nil {
		ssd.RequestLatency = Duration(time.Duration(*tmp.RequestLatency) * time.Microsecond)
	}
	return
}

// MarshalJSON encodes ServerStateDelta back into the server wire format (the reverse of UnmarshalJSON).
func (ssd ServerStateDelta) MarshalJSON() ([]byte, error) {
	type mask ServerStateDelta
	tmp := struct {
		mask
		// Custom marshaling
		DownloadSpeed      *int64  `json:"dl_info_speed,omitempty"`        // Global download rate (bytes/s)
		DownloadedSession  *int64  `json:"dl_info_data,omitempty"`         // Data downloaded this session (bytes)
		UploadSpeed        *int64  `json:"up_info_speed,omitempty"`        // Global upload rate (bytes/s)
		UploadedSession    *int64  `json:"up_info_data,omitempty"`         // Data uploaded this session (bytes)
		DownloadSpeedLimit *int64  `json:"dl_rate_limit,omitempty"`        // Download rate limit (bytes/s), 0 if unlimited
		UploadSpeedLimit   *int64  `json:"up_rate_limit,omitempty"`        // Upload rate limit (bytes/s), 0 if unlimited
		RefreshInterval    *int64  `json:"refresh_interval,omitempty"`     // Transfer list refresh interval (milliseconds)
		FreeSpaceOnDisk    *int64  `json:"free_space_on_disk,omitempty"`   // Free space on disk (bytes)
		AllTimeDownloaded  *int64  `json:"alltime_dl,omitempty"`           // All-time downloaded data (bytes)
		AllTimeUploaded    *int64  `json:"alltime_ul,omitempty"`           // All-time uploaded data (bytes)
		TotalWastedSession *int64  `json:"total_wasted_session,omitempty"` // Data wasted this session (bytes)
		GlobalRatio        *string `json:"global_ratio,omitempty"`         // All-time share ratio, "-" if unknown
		ReadCacheHits      *string `json:"read_cache_hits,omitempty"`      // Read cache hits (percent)
		TotalBuffersSize   *int64  `json:"total_buffers_size,omitempty"`   // Disk buffers size (bytes)
		WriteCacheOverload *string `json:"write_cache_overload,omitempty"` // Write cache overload (percent)
		ReadCacheOverload  *string `json:"read_cache_overload,omitempty"`  // Read cache overload (percent)
		AverageTimeQueue   *int64  `json:"average_time_queue,omitempty"`   // Average disk job time (microseconds)
		TotalQueuedSize    *int64  `json:"total_queued_size,omitempty"`    // Data queued for disk I/O (bytes)
		RequestLatency     *int64  `json:"request_latency,omitempty"`      // Disk request latency (microseconds)
	}{
		mask:               mask(ssd),
		DownloadSpeed:      optionalSpeedToRate(ssd.DownloadSpeed),
		DownloadedSession:  optionalBitsToBytes(ssd.DownloadedSession),
		UploadSpeed:        optionalSpeedToRate(ssd.UploadSpeed),
		UploadedSession:    optionalBitsToBytes(ssd.UploadedSession),
		DownloadSpeedLimit: optionalSpeedToLimit(ssd.DownloadSpeedLimit, 0),
		UploadSpeedLimit:   optionalSpeedToLimit(ssd.UploadSpeedLimit, 0),
		FreeSpaceOnDisk:    optionalBitsToBytes(ssd.FreeSpaceOnDisk),
		AllTimeDownloaded:  optionalBitsToBytes(ssd.AllTimeDownloaded),
		AllTimeUploaded:    optionalBitsToBytes(ssd.AllTimeUploaded),
		TotalWastedSession: optionalBitsToBytes(ssd.TotalWastedSession),
		ReadCacheHits:      formatOptionalWireFloat(ssd.ReadCacheHits),
		TotalBuffersSize:   optionalBitsToBytes(ssd.TotalBuffersSize),
		WriteCacheOverload: formatOptionalWireFloat(ssd.WriteCacheOverload),
		ReadCacheOverload:  formatOptionalWireFloat(ssd.ReadCacheOverload),
		TotalQueuedSize:    optionalBitsToBytes(ssd.TotalQueuedSize),
	}
	if ssd.RefreshInterval != nil {
		tmp.RefreshInterval = Int64(int64(*ssd.RefreshInterval / time.Millisecond))
	}
	if ssd.GlobalRatio != nil {
		if *ssd.GlobalRatio < 0 {
			tmp.GlobalRatio = String(globalRatioUnknownWireValue)
		} else {
			tmp.GlobalRatio = formatOptionalWireFloat(ssd.GlobalRatio)
		}
	}
	if ssd.AverageTimeQueue != nil {
		tmp.AverageTimeQueue = Int64(int64(*ssd.AverageTimeQueue / time.Microsecond))
	}
	if ssd.RequestLatency != nil {
		tmp.RequestLatency = Int64(int64(*ssd.RequestLatency / time.Microsecond))
	}
	return json.Marshal(tmp)
}

// ApplyTo copies the fields present in the delta to state.
func (ssd ServerStateDelta) ApplyTo(state *ServerState) {
	if ssd.DownloadSpeed != nil {
		state.DownloadSpeed = *ssd.DownloadSpeed
	}
	if ssd.DownloadedSession != nil {
		state.DownloadedSession = *ssd.DownloadedSession
	}
	if ssd.UploadSpeed != nil {
		state.UploadSpeed = *ssd.UploadSpeed
	}
	if ssd.UploadedSession != nil {
		state.UploadedSession = *ssd.UploadedSession
	}
	if ssd.DownloadSpeedLimit != nil {
		state.DownloadSpeedLimit = *ssd.DownloadSpeedLimit
	}
	if ssd.UploadSpeedLimit != nil {
		state.UploadSpeedLimit = *ssd.UploadSpeedLimit
	}
	if ssd.DHTNodes != nil {
		state.DHTNodes = *ssd.DHTNodes
	}
	if ssd.ConnectionStatus != nil {
		state.ConnectionStatus = *ssd.ConnectionStatus
	}
	if ssd.LastExternalAddressV4 != nil {
		state.LastExternalAddressV4 = *ssd.LastExternalAddressV4
	}
	if ssd.LastExternalAddressV6 != nil {
		state.LastExternalAddressV6 = *ssd.LastExternalAddressV6
	}
	if ssd.Queueing != nil {
		state.Queueing = *ssd.Queueing
	}
	if ssd.UseAltSpeedLimits != nil {
		state.UseAltSpeedLimits = *ssd.UseAltSpeedLimits
	}
	if ssd.UseSubcategories != nil {
		state.UseSubcategories = *ssd.UseSubcategories
	}
	if ssd.RefreshInterval != nil {
		state.RefreshInterval = *ssd.RefreshInterval
	}
	if ssd.SessionPaused != nil {
		state.SessionPaused = *ssd.SessionPaused
	}
	if ssd.FreeSpaceOnDisk != nil {
		state.FreeSpaceOnDisk = *ssd.FreeSpaceOnDisk
	}
	if ssd.AllTimeDownloaded != nil {
		state.AllTimeDownloaded = *ssd.AllTimeDownloaded
	}
	if ssd.AllTimeUploaded != nil {
		state.AllTimeUploaded = *ssd.AllTimeUploaded
	}
	if ssd.TotalWastedSession != nil {
		state.TotalWastedSession = *ssd.TotalWastedSession
	}
	if ssd.GlobalRatio != nil {
		state.GlobalRatio = *ssd.GlobalRatio
	}
	if ssd.TotalPeerConnections != nil {
		state.TotalPeerConnections = *ssd.TotalPeerConnections
	}
	if ssd.ReadCacheHits != nil {
		state.ReadCacheHits = *ssd.ReadCacheHits
	}
	if ssd.TotalBuffersSize != nil {
		state.TotalBuffersSize = *ssd.TotalBuffersSize
	}
	if ssd.WriteCacheOverload != nil {
		state.WriteCacheOverload = *ssd.WriteCacheOverload
	}
	if ssd.ReadCacheOverload != nil {
		state.ReadCacheOverload = *ssd.ReadCacheOverload
	}
	if ssd.QueuedIOJobs != nil {
		state.QueuedIOJobs = *ssd.QueuedIOJobs
	}
	if ssd.AverageTimeQueue != nil {
		state.AverageTimeQueue = *ssd.AverageTimeQueue
	}
	if ssd.TotalQueuedSize != nil {
		state.TotalQueuedSize = *ssd.TotalQueuedSize
	}
	if ssd.RequestLatency != nil {
		state.RequestLatency = *ssd.RequestLatency
	}
	if ssd.QueuedTrackerAnnounces != nil {
		state.QueuedTrackerAnnounces = *ssd.QueuedTrackerAnnounces
	}
}

/*
	Torrent delta
*/

// TorrentInfoDelta is a partial TorrentInfo as sent by sync/maindata: nil fields were not sent
// (unchanged). Its JSON decoding is the only place where the torrent wire values are converted
// (TorrentInfo decodes through it), so both share the same units and sentinel rules (see TorrentInfo).
// The server never sends `hash` in sync/maindata: the hash is the key of MainDataDelta.Torrents.
type TorrentInfoDelta struct {
	AddedOn                  *time.Time        `json:"-"`                                  // Time when the torrent was added to the client
	AmountLeft               *cunits.Bits      `json:"-"`                                  // Amount of data left to download
	AutoTMM                  *bool             `json:"auto_tmm,omitempty"`                 // Whether this torrent is managed by Automatic Torrent Management
	Availability             *float64          `json:"availability,omitempty"`             // Distributed copies of the pieces (see TorrentInfo.Availability)
	Category                 *string           `json:"category,omitempty"`                 // Category of the torrent
	Comment                  *string           `json:"comment,omitempty"`                  // Torrent comment
	Completed                *cunits.Bits      `json:"-"`                                  // Amount of transfer data completed
	CompletionOn             *time.Time        `json:"-"`                                  // Time when the torrent completed (zero if not completed yet)
	ConnectionsCount         *int              `json:"connections_count,omitempty"`        // Number of peer connections (qBittorrent ≥ 5.2)
	ConnectionsLimit         *int              `json:"connections_limit,omitempty"`        // Maximum number of peer connections (qBittorrent ≥ 5.2)
	ContentPath              *string           `json:"content_path,omitempty"`             // Absolute path of torrent content
	CreatedBy                *string           `json:"created_by,omitempty"`               // Torrent creator (qBittorrent ≥ 5.2)
	CreationDate             *time.Time        `json:"-"`                                  // Torrent creation date (qBittorrent ≥ 5.2)
	DownloadPath             *string           `json:"download_path,omitempty"`            // Path where this torrent's data is stored while incomplete
	DownloadSpeedLimit       *Speed            `json:"-"`                                  // Torrent download speed limit. UnlimitedSpeedLimit() if unlimited.
	DownloadSpeed            *Speed            `json:"-"`                                  // Torrent download speed
	Downloaded               *cunits.Bits      `json:"-"`                                  // Amount of data downloaded
	DownloadedSession        *cunits.Bits      `json:"-"`                                  // Amount of data downloaded this session
	ETA                      *time.Duration    `json:"-"`                                  // Torrent ETA. InfiniteETA if the torrent will never complete.
	Files                    *[]TorrentContent `json:"files,omitempty"`                    // Torrent content (torrent list with includeFiles only, never sent by sync/maindata)
	FirstLastPiecePriority   *bool             `json:"f_l_piece_prio,omitempty"`           // True if first last piece are prioritized
	ForceStart               *bool             `json:"force_start,omitempty"`              // True if force start is enabled for this torrent
	HasMetadata              *bool             `json:"has_metadata,omitempty"`             // True once the torrent metadata is known
	HasTrackerWarning        *bool             `json:"has_tracker_warning,omitempty"`      // True if a working tracker sent a message (sync/maindata only, qBittorrent ≥ 5.2)
	HasTrackerError          *bool             `json:"has_tracker_error,omitempty"`        // True if a tracker reported an error (sync/maindata only, qBittorrent ≥ 5.2)
	HasOtherAnnounceError    *bool             `json:"has_other_announce_error,omitempty"` // True if a tracker is not working or unreachable (sync/maindata only, qBittorrent ≥ 5.2)
	Hash                     *string           `json:"hash,omitempty"`                     // Torrent hash (never sent by sync/maindata)
	InfoHashV1               *string           `json:"infohash_v1,omitempty"`              // BitTorrent v1 info hash
	InfoHashV2               *string           `json:"infohash_v2,omitempty"`              // BitTorrent v2 info hash
	Private                  *bool             `json:"-"`                                  // True if torrent is from a private tracker (nil when `private` is null and no fallback key is sent)
	LastActivity             *time.Time        `json:"-"`                                  // Last time when a chunk was downloaded/uploaded
	MagnetURI                *url.URL          `json:"-"`                                  // Magnet URI corresponding to this torrent
	MaxRatio                 *float64          `json:"max_ratio,omitempty"`                // Effective maximum share ratio. NoRatioLimit if none.
	MaxSeedingTime           *time.Duration    `json:"-"`                                  // Effective maximum seeding time. NoSeedingTimeLimit if none.
	MaxInactiveSeedingTime   *time.Duration    `json:"-"`                                  // Effective maximum inactive seeding time. NoSeedingTimeLimit if none.
	Name                     *string           `json:"name,omitempty"`                     // Torrent name
	NumComplete              *int              `json:"num_complete,omitempty"`             // Number of seeds in the swarm
	NumIncomplete            *int              `json:"num_incomplete,omitempty"`           // Number of leechers in the swarm
	NumLeeches               *int              `json:"num_leechs,omitempty"`               // Number of leechers connected to
	NumSeeds                 *int              `json:"num_seeds,omitempty"`                // Number of seeds connected to
	PieceSize                *cunits.Bits      `json:"-"`                                  // Torrent piece size (qBittorrent ≥ 5.2)
	PiecesHave               *int              `json:"pieces_have,omitempty"`              // Number of pieces owned (qBittorrent ≥ 5.2)
	PiecesNum                *int              `json:"pieces_num,omitempty"`               // Number of pieces of the torrent (qBittorrent ≥ 5.2, -1 while the metadata is missing)
	Popularity               *float64          `json:"popularity,omitempty"`               // Torrent popularity (ratio per month, see TorrentInfo.Popularity)
	Priority                 *int              `json:"priority,omitempty"`                 // Torrent priority (queue position)
	Progress                 *float64          `json:"progress,omitempty"`                 // Torrent progress (percentage/100)
	Ratio                    *float64          `json:"ratio,omitempty"`                    // Torrent share ratio
	RatioLimit               *float64          `json:"ratio_limit,omitempty"`              // Per-torrent configured share ratio limit
	Reannounce               *time.Duration    `json:"-"`                                  // Time until the next tracker reannounce
	RootPath                 *string           `json:"root_path,omitempty"`                // Absolute path of the torrent root folder
	SavePath                 *string           `json:"save_path,omitempty"`                // Path where this torrent's data is stored
	SeedingTime              *time.Duration    `json:"-"`                                  // Torrent elapsed time while complete
	SeedingTimeLimit         *time.Duration    `json:"-"`                                  // Per-torrent configured seeding time limit
	InactiveSeedingTimeLimit *time.Duration    `json:"-"`                                  // Per-torrent configured inactive seeding time limit
	SeenComplete             *time.Time        `json:"-"`                                  // Time when this torrent was last seen complete
	SequentialDownload       *bool             `json:"seq_dl,omitempty"`                   // True if sequential download is enabled
	ShareLimitAction         *ShareLimitAction `json:"share_limit_action,omitempty"`       // Action taken when a share limit is reached (qBittorrent ≥ 5.2)
	ShareLimitsMode          *ShareLimitsMode  `json:"share_limits_mode,omitempty"`        // How the share limits combine (qBittorrent ≥ 5.3)
	Size                     *cunits.Bits      `json:"-"`                                  // Total size of files selected for download
	State                    *TorrentState     `json:"state,omitempty"`                    // Torrent state
	SuperSeeding             *bool             `json:"super_seeding,omitempty"`            // True if super seeding is enabled
	Tags                     *[]string         `json:"-"`                                  // Tag list of the torrent (an empty, non nil, slice when all the tags were removed)
	TimeActive               *time.Duration    `json:"-"`                                  // Total active time
	TotalSize                *cunits.Bits      `json:"-"`                                  // Total size of all files in this torrent
	TotalWasted              *cunits.Bits      `json:"-"`                                  // Total data wasted for torrent (qBittorrent ≥ 5.2)
	Tracker                  *string           `json:"tracker,omitempty"`                  // The first tracker with working status
	Trackers                 *[]TorrentTracker `json:"trackers,omitempty"`                 // Trackers of the torrent (torrent list with includeTrackers only, never sent by sync/maindata)
	TrackersCount            *int              `json:"trackers_count,omitempty"`           // Number of trackers of the torrent
	UploadSpeedLimit         *Speed            `json:"-"`                                  // Torrent upload speed limit. UnlimitedSpeedLimit() if unlimited.
	Uploaded                 *cunits.Bits      `json:"-"`                                  // Amount of data uploaded
	UploadedSession          *cunits.Bits      `json:"-"`                                  // Amount of data uploaded this session
	UploadSpeed              *Speed            `json:"-"`                                  // Torrent upload speed
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentInfoDelta (units, timestamps, sentinel values).
func (tid *TorrentInfoDelta) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentInfoDelta
	tmp := struct {
		*mask
		// Custom unmarshaling
		AddedOn                  *int64  `json:"added_on"`                    // Time (Unix Epoch) when the torrent was added to the client
		AmountLeft               *int64  `json:"amount_left"`                 // Amount of data left to download (bytes)
		Completed                *int64  `json:"completed"`                   // Amount of transfer data completed (bytes)
		CompletionOn             *int64  `json:"completion_on"`               // Time (Unix Epoch) when the torrent completed, -1 if not completed
		CreationDate             *int64  `json:"creation_date"`               // Torrent creation date (Unix Epoch), -1 while the metadata is missing
		DownloadSpeedLimit       *int64  `json:"dl_limit"`                    // Torrent download speed limit (bytes/s). 0 if unlimited.
		DownloadSpeed            *int64  `json:"dlspeed"`                     // Torrent download speed (bytes/s)
		Downloaded               *int64  `json:"downloaded"`                  // Amount of data downloaded (bytes)
		DownloadedSession        *int64  `json:"downloaded_session"`          // Amount of data downloaded this session (bytes)
		ETA                      *int64  `json:"eta"`                         // Torrent ETA (seconds), 8640000 if infinite
		LastActivity             *int64  `json:"last_activity"`               // Last time (Unix Epoch) when a chunk was downloaded/uploaded
		MagnetURI                *string `json:"magnet_uri"`                  // Magnet URI corresponding to this torrent
		MaxSeedingTime           *int64  `json:"max_seeding_time"`            // Maximum seeding time (minutes) until torrent is stopped from seeding
		MaxInactiveSeedingTime   *int64  `json:"max_inactive_seeding_time"`   // Maximum inactive seeding time (minutes) until torrent is stopped from seeding
		PieceSize                *int64  `json:"piece_size"`                  // Torrent piece size (bytes), -1 while the metadata is missing
		Reannounce               *int64  `json:"reannounce"`                  // Time until the next tracker reannounce (seconds)
		SeedingTime              *int64  `json:"seeding_time"`                // Torrent elapsed time while complete (seconds)
		SeedingTimeLimit         *int64  `json:"seeding_time_limit"`          // Per-torrent configured seeding time limit (minutes). -1 means no limit, -2 means use global limit
		InactiveSeedingTimeLimit *int64  `json:"inactive_seeding_time_limit"` // Per-torrent configured inactive seeding time limit (minutes). -1 means no limit, -2 means use global limit
		SeenComplete             *int64  `json:"seen_complete"`               // Time (Unix Epoch) when this torrent was last seen complete, -1 if never
		Size                     *int64  `json:"size"`                        // Total size (bytes) of files selected for download
		Tags                     *string `json:"tags"`                        // Comma-concatenated tag list of the torrent
		TimeActive               *int64  `json:"time_active"`                 // Total active time (seconds)
		TotalSize                *int64  `json:"total_size"`                  // Total size (bytes) of all files in this torrent (including unselected ones), -1 while the metadata is missing
		TotalWasted              *int64  `json:"total_wasted"`                // Total data wasted for torrent (bytes)
		UploadSpeedLimit         *int64  `json:"up_limit"`                    // Torrent upload speed limit (bytes/s). 0 if unlimited.
		Uploaded                 *int64  `json:"uploaded"`                    // Amount of data uploaded (bytes)
		UploadedSession          *int64  `json:"uploaded_session"`            // Amount of data uploaded this session (bytes)
		UploadSpeed              *int64  `json:"upspeed"`                     // Torrent upload speed (bytes/s)
		// `private` is what the server sends (null when metadata is missing), `isPrivate` (documented) and `is_private` are fallbacks.
		PrivateKey     *bool `json:"private"`
		IsPrivateDoc   *bool `json:"isPrivate"`
		IsPrivateSnake *bool `json:"is_private"`
	}{
		mask: (*mask)(tid),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	switch {
	case tmp.PrivateKey != nil:
		tid.Private = Bool(*tmp.PrivateKey)
	case tmp.IsPrivateDoc != nil || tmp.IsPrivateSnake != nil:
		tid.Private = Bool((tmp.IsPrivateDoc != nil && *tmp.IsPrivateDoc) || (tmp.IsPrivateSnake != nil && *tmp.IsPrivateSnake))
	}
	tid.AddedOn = optionalTimeFromUnix(tmp.AddedOn)
	tid.AmountLeft = optionalBitsFromBytes(tmp.AmountLeft)
	tid.Completed = optionalBitsFromBytes(tmp.Completed)
	tid.CompletionOn = optionalTimeFromUnix(tmp.CompletionOn)
	tid.CreationDate = optionalTimeFromUnix(tmp.CreationDate)
	tid.DownloadSpeedLimit = optionalSpeedFromLimit(tmp.DownloadSpeedLimit)
	tid.DownloadSpeed = optionalSpeedFromRate(tmp.DownloadSpeed)
	tid.Downloaded = optionalBitsFromBytes(tmp.Downloaded)
	tid.DownloadedSession = optionalBitsFromBytes(tmp.DownloadedSession)
	tid.ETA = optionalSecondsToDuration(tmp.ETA)
	tid.LastActivity = optionalTimeFromUnix(tmp.LastActivity)
	if tmp.MagnetURI != nil {
		if tid.MagnetURI, err = url.Parse(*tmp.MagnetURI); err != nil {
			err = fmt.Errorf("parsing magnet URI failed: %w", err)
			return
		}
	}
	tid.MaxSeedingTime = optionalMinutesToDuration(tmp.MaxSeedingTime)
	tid.MaxInactiveSeedingTime = optionalMinutesToDuration(tmp.MaxInactiveSeedingTime)
	tid.PieceSize = optionalBitsFromBytes(tmp.PieceSize)
	tid.Reannounce = optionalSecondsToDuration(tmp.Reannounce)
	tid.SeedingTime = optionalSecondsToDuration(tmp.SeedingTime)
	tid.SeedingTimeLimit = optionalMinutesToDuration(tmp.SeedingTimeLimit)
	tid.InactiveSeedingTimeLimit = optionalMinutesToDuration(tmp.InactiveSeedingTimeLimit)
	tid.SeenComplete = optionalTimeFromUnix(tmp.SeenComplete)
	tid.Size = optionalBitsFromBytes(tmp.Size)
	if tmp.Tags != nil {
		tags := []string{}
		if *tmp.Tags != "" {
			tags = strings.Split(*tmp.Tags, tagListSeparator)
			for i := range tags {
				tags[i] = strings.TrimSpace(tags[i])
			}
		}
		tid.Tags = &tags
	}
	tid.TimeActive = optionalSecondsToDuration(tmp.TimeActive)
	tid.TotalSize = optionalBitsFromBytes(tmp.TotalSize)
	tid.TotalWasted = optionalBitsFromBytes(tmp.TotalWasted)
	tid.UploadSpeedLimit = optionalSpeedFromLimit(tmp.UploadSpeedLimit)
	tid.Uploaded = optionalBitsFromBytes(tmp.Uploaded)
	tid.UploadedSession = optionalBitsFromBytes(tmp.UploadedSession)
	tid.UploadSpeed = optionalSpeedFromRate(tmp.UploadSpeed)
	return
}

// MarshalJSON encodes TorrentInfoDelta back into the server wire format (the reverse of UnmarshalJSON).
func (tid TorrentInfoDelta) MarshalJSON() ([]byte, error) {
	type mask TorrentInfoDelta
	tmp := struct {
		mask
		// Custom marshaling
		AddedOn                  *int64  `json:"added_on,omitempty"`                    // Time (Unix Epoch) when the torrent was added to the client
		AmountLeft               *int64  `json:"amount_left,omitempty"`                 // Amount of data left to download (bytes)
		Completed                *int64  `json:"completed,omitempty"`                   // Amount of transfer data completed (bytes)
		CompletionOn             *int64  `json:"completion_on,omitempty"`               // Time (Unix Epoch) when the torrent completed, -1 if not completed
		CreationDate             *int64  `json:"creation_date,omitempty"`               // Torrent creation date (Unix Epoch), -1 while the metadata is missing
		DownloadSpeedLimit       *int64  `json:"dl_limit,omitempty"`                    // Torrent download speed limit (bytes/s). 0 if unlimited.
		DownloadSpeed            *int64  `json:"dlspeed,omitempty"`                     // Torrent download speed (bytes/s)
		Downloaded               *int64  `json:"downloaded,omitempty"`                  // Amount of data downloaded (bytes)
		DownloadedSession        *int64  `json:"downloaded_session,omitempty"`          // Amount of data downloaded this session (bytes)
		ETA                      *int64  `json:"eta,omitempty"`                         // Torrent ETA (seconds), 8640000 if infinite
		LastActivity             *int64  `json:"last_activity,omitempty"`               // Last time (Unix Epoch) when a chunk was downloaded/uploaded
		MagnetURI                *string `json:"magnet_uri,omitempty"`                  // Magnet URI corresponding to this torrent
		MaxSeedingTime           *int64  `json:"max_seeding_time,omitempty"`            // Maximum seeding time (minutes) until torrent is stopped from seeding
		MaxInactiveSeedingTime   *int64  `json:"max_inactive_seeding_time,omitempty"`   // Maximum inactive seeding time (minutes) until torrent is stopped from seeding
		PieceSize                *int64  `json:"piece_size,omitempty"`                  // Torrent piece size (bytes)
		Reannounce               *int64  `json:"reannounce,omitempty"`                  // Time until the next tracker reannounce (seconds)
		SeedingTime              *int64  `json:"seeding_time,omitempty"`                // Torrent elapsed time while complete (seconds)
		SeedingTimeLimit         *int64  `json:"seeding_time_limit,omitempty"`          // Per-torrent configured seeding time limit (minutes). -1 means no limit, -2 means use global limit
		InactiveSeedingTimeLimit *int64  `json:"inactive_seeding_time_limit,omitempty"` // Per-torrent configured inactive seeding time limit (minutes). -1 means no limit, -2 means use global limit
		SeenComplete             *int64  `json:"seen_complete,omitempty"`               // Time (Unix Epoch) when this torrent was last seen complete, -1 if never
		Size                     *int64  `json:"size,omitempty"`                        // Total size (bytes) of files selected for download
		Tags                     *string `json:"tags,omitempty"`                        // Comma-concatenated tag list of the torrent
		TimeActive               *int64  `json:"time_active,omitempty"`                 // Total active time (seconds)
		TotalSize                *int64  `json:"total_size,omitempty"`                  // Total size (bytes) of all files in this torrent (including unselected ones)
		TotalWasted              *int64  `json:"total_wasted,omitempty"`                // Total data wasted for torrent (bytes)
		UploadSpeedLimit         *int64  `json:"up_limit,omitempty"`                    // Torrent upload speed limit (bytes/s). 0 if unlimited.
		Uploaded                 *int64  `json:"uploaded,omitempty"`                    // Amount of data uploaded (bytes)
		UploadedSession          *int64  `json:"uploaded_session,omitempty"`            // Amount of data uploaded this session (bytes)
		UploadSpeed              *int64  `json:"upspeed,omitempty"`                     // Torrent upload speed (bytes/s)
		// Marshal `private` to match the wire format used by qBittorrent v5+.
		Private *bool `json:"private,omitempty"`
	}{
		mask:                     mask(tid),
		AddedOn:                  optionalTimeToUnix(tid.AddedOn, timeNeverWireValue),
		AmountLeft:               optionalBitsToBytes(tid.AmountLeft),
		Completed:                optionalBitsToBytes(tid.Completed),
		CompletionOn:             optionalTimeToUnix(tid.CompletionOn, timeNeverWireValue),
		CreationDate:             optionalTimeToUnix(tid.CreationDate, timeNeverWireValue),
		DownloadSpeedLimit:       optionalSpeedToLimit(tid.DownloadSpeedLimit, 0),
		DownloadSpeed:            optionalSpeedToRate(tid.DownloadSpeed),
		Downloaded:               optionalBitsToBytes(tid.Downloaded),
		DownloadedSession:        optionalBitsToBytes(tid.DownloadedSession),
		ETA:                      optionalDurationToSeconds(tid.ETA),
		LastActivity:             optionalTimeToUnix(tid.LastActivity, timeNeverWireValue),
		MaxSeedingTime:           optionalDurationToMinutes(tid.MaxSeedingTime),
		MaxInactiveSeedingTime:   optionalDurationToMinutes(tid.MaxInactiveSeedingTime),
		PieceSize:                optionalBitsToBytes(tid.PieceSize),
		Reannounce:               optionalDurationToSeconds(tid.Reannounce),
		SeedingTime:              optionalDurationToSeconds(tid.SeedingTime),
		SeedingTimeLimit:         optionalDurationToMinutes(tid.SeedingTimeLimit),
		InactiveSeedingTimeLimit: optionalDurationToMinutes(tid.InactiveSeedingTimeLimit),
		SeenComplete:             optionalTimeToUnix(tid.SeenComplete, timeNeverWireValue),
		Size:                     optionalBitsToBytes(tid.Size),
		TimeActive:               optionalDurationToSeconds(tid.TimeActive),
		TotalSize:                optionalBitsToBytes(tid.TotalSize),
		TotalWasted:              optionalBitsToBytes(tid.TotalWasted),
		UploadSpeedLimit:         optionalSpeedToLimit(tid.UploadSpeedLimit, 0),
		Uploaded:                 optionalBitsToBytes(tid.Uploaded),
		UploadedSession:          optionalBitsToBytes(tid.UploadedSession),
		UploadSpeed:              optionalSpeedToRate(tid.UploadSpeed),
		Private:                  tid.Private,
	}
	if tid.MagnetURI != nil {
		tmp.MagnetURI = String(tid.MagnetURI.String())
	}
	if tid.Tags != nil {
		tmp.Tags = String(strings.Join(*tid.Tags, tagListSeparator))
	}
	return json.Marshal(tmp)
}

// ApplyTo copies the fields present in the delta to torrent.
func (tid TorrentInfoDelta) ApplyTo(torrent *TorrentInfo) {
	if tid.AddedOn != nil {
		torrent.AddedOn = *tid.AddedOn
	}
	if tid.AmountLeft != nil {
		torrent.AmountLeft = *tid.AmountLeft
	}
	if tid.AutoTMM != nil {
		torrent.AutoTMM = *tid.AutoTMM
	}
	if tid.Availability != nil {
		torrent.Availability = *tid.Availability
	}
	if tid.Category != nil {
		torrent.Category = *tid.Category
	}
	if tid.Comment != nil {
		torrent.Comment = *tid.Comment
	}
	if tid.Completed != nil {
		torrent.Completed = *tid.Completed
	}
	if tid.CompletionOn != nil {
		torrent.CompletionOn = *tid.CompletionOn
	}
	if tid.ConnectionsCount != nil {
		torrent.ConnectionsCount = *tid.ConnectionsCount
	}
	if tid.ConnectionsLimit != nil {
		torrent.ConnectionsLimit = *tid.ConnectionsLimit
	}
	if tid.ContentPath != nil {
		torrent.ContentPath = *tid.ContentPath
	}
	if tid.CreatedBy != nil {
		torrent.CreatedBy = *tid.CreatedBy
	}
	if tid.CreationDate != nil {
		torrent.CreationDate = *tid.CreationDate
	}
	if tid.DownloadPath != nil {
		torrent.DownloadPath = *tid.DownloadPath
	}
	if tid.DownloadSpeedLimit != nil {
		torrent.DownloadSpeedLimit = *tid.DownloadSpeedLimit
	}
	if tid.DownloadSpeed != nil {
		torrent.DownloadSpeed = *tid.DownloadSpeed
	}
	if tid.Downloaded != nil {
		torrent.Downloaded = *tid.Downloaded
	}
	if tid.DownloadedSession != nil {
		torrent.DownloadedSession = *tid.DownloadedSession
	}
	if tid.ETA != nil {
		torrent.ETA = *tid.ETA
	}
	if tid.Files != nil {
		torrent.Files = slices.Clone(*tid.Files)
	}
	if tid.FirstLastPiecePriority != nil {
		torrent.FirstLastPiecePriority = *tid.FirstLastPiecePriority
	}
	if tid.ForceStart != nil {
		torrent.ForceStart = *tid.ForceStart
	}
	if tid.HasMetadata != nil {
		torrent.HasMetadata = *tid.HasMetadata
	}
	if tid.HasTrackerWarning != nil {
		torrent.HasTrackerWarning = *tid.HasTrackerWarning
	}
	if tid.HasTrackerError != nil {
		torrent.HasTrackerError = *tid.HasTrackerError
	}
	if tid.HasOtherAnnounceError != nil {
		torrent.HasOtherAnnounceError = *tid.HasOtherAnnounceError
	}
	if tid.Hash != nil {
		torrent.Hash = *tid.Hash
	}
	if tid.InfoHashV1 != nil {
		torrent.InfoHashV1 = *tid.InfoHashV1
	}
	if tid.InfoHashV2 != nil {
		torrent.InfoHashV2 = *tid.InfoHashV2
	}
	if tid.Private != nil {
		torrent.Private = *tid.Private
	}
	if tid.LastActivity != nil {
		torrent.LastActivity = *tid.LastActivity
	}
	if tid.MagnetURI != nil {
		torrent.MagnetURI = tid.MagnetURI
		if *tid.MagnetURI == (url.URL{}) {
			torrent.MagnetURI = nil // an empty magnet_uri: no magnet URI
		}
	}
	if tid.MaxRatio != nil {
		torrent.MaxRatio = *tid.MaxRatio
	}
	if tid.MaxSeedingTime != nil {
		torrent.MaxSeedingTime = *tid.MaxSeedingTime
	}
	if tid.MaxInactiveSeedingTime != nil {
		torrent.MaxInactiveSeedingTime = *tid.MaxInactiveSeedingTime
	}
	if tid.Name != nil {
		torrent.Name = *tid.Name
	}
	if tid.NumComplete != nil {
		torrent.NumComplete = *tid.NumComplete
	}
	if tid.NumIncomplete != nil {
		torrent.NumIncomplete = *tid.NumIncomplete
	}
	if tid.NumLeeches != nil {
		torrent.NumLeeches = *tid.NumLeeches
	}
	if tid.NumSeeds != nil {
		torrent.NumSeeds = *tid.NumSeeds
	}
	if tid.PieceSize != nil {
		torrent.PieceSize = *tid.PieceSize
	}
	if tid.PiecesHave != nil {
		torrent.PiecesHave = *tid.PiecesHave
	}
	if tid.PiecesNum != nil {
		torrent.PiecesNum = *tid.PiecesNum
	}
	if tid.Popularity != nil {
		torrent.Popularity = *tid.Popularity
	}
	if tid.Priority != nil {
		torrent.Priority = *tid.Priority
	}
	if tid.Progress != nil {
		torrent.Progress = *tid.Progress
	}
	if tid.Ratio != nil {
		torrent.Ratio = *tid.Ratio
	}
	if tid.RatioLimit != nil {
		torrent.RatioLimit = *tid.RatioLimit
	}
	if tid.Reannounce != nil {
		torrent.Reannounce = *tid.Reannounce
	}
	if tid.RootPath != nil {
		torrent.RootPath = *tid.RootPath
	}
	if tid.SavePath != nil {
		torrent.SavePath = *tid.SavePath
	}
	if tid.SeedingTime != nil {
		torrent.SeedingTime = *tid.SeedingTime
	}
	if tid.SeedingTimeLimit != nil {
		torrent.SeedingTimeLimit = *tid.SeedingTimeLimit
	}
	if tid.InactiveSeedingTimeLimit != nil {
		torrent.InactiveSeedingTimeLimit = *tid.InactiveSeedingTimeLimit
	}
	if tid.SeenComplete != nil {
		torrent.SeenComplete = *tid.SeenComplete
	}
	if tid.SequentialDownload != nil {
		torrent.SequentialDownload = *tid.SequentialDownload
	}
	if tid.ShareLimitAction != nil {
		torrent.ShareLimitAction = *tid.ShareLimitAction
	}
	if tid.ShareLimitsMode != nil {
		torrent.ShareLimitsMode = *tid.ShareLimitsMode
	}
	if tid.Size != nil {
		torrent.Size = *tid.Size
	}
	if tid.State != nil {
		torrent.State = *tid.State
	}
	if tid.SuperSeeding != nil {
		torrent.SuperSeeding = *tid.SuperSeeding
	}
	if tid.Tags != nil {
		torrent.Tags = nil // an empty tag list: no tags
		if len(*tid.Tags) > 0 {
			torrent.Tags = slices.Clone(*tid.Tags)
		}
	}
	if tid.TimeActive != nil {
		torrent.TimeActive = *tid.TimeActive
	}
	if tid.TotalSize != nil {
		torrent.TotalSize = *tid.TotalSize
	}
	if tid.TotalWasted != nil {
		torrent.TotalWasted = *tid.TotalWasted
	}
	if tid.Tracker != nil {
		torrent.Tracker = *tid.Tracker
	}
	if tid.Trackers != nil {
		torrent.Trackers = slices.Clone(*tid.Trackers)
	}
	if tid.TrackersCount != nil {
		torrent.TrackersCount = *tid.TrackersCount
	}
	if tid.UploadSpeedLimit != nil {
		torrent.UploadSpeedLimit = *tid.UploadSpeedLimit
	}
	if tid.Uploaded != nil {
		torrent.Uploaded = *tid.Uploaded
	}
	if tid.UploadedSession != nil {
		torrent.UploadedSession = *tid.UploadedSession
	}
	if tid.UploadSpeed != nil {
		torrent.UploadSpeed = *tid.UploadSpeed
	}
}

// delta returns a TorrentInfoDelta with every field of ti set (used to encode the full value), except
// Files and Trackers which stay nil (key absent) when ti does not carry them.
func (ti TorrentInfo) delta() (delta TorrentInfoDelta) {
	delta = TorrentInfoDelta{
		AddedOn:                  &ti.AddedOn,
		AmountLeft:               &ti.AmountLeft,
		AutoTMM:                  &ti.AutoTMM,
		Availability:             &ti.Availability,
		Category:                 &ti.Category,
		Comment:                  &ti.Comment,
		Completed:                &ti.Completed,
		CompletionOn:             &ti.CompletionOn,
		ConnectionsCount:         &ti.ConnectionsCount,
		ConnectionsLimit:         &ti.ConnectionsLimit,
		ContentPath:              &ti.ContentPath,
		CreatedBy:                &ti.CreatedBy,
		CreationDate:             &ti.CreationDate,
		DownloadPath:             &ti.DownloadPath,
		DownloadSpeedLimit:       &ti.DownloadSpeedLimit,
		DownloadSpeed:            &ti.DownloadSpeed,
		Downloaded:               &ti.Downloaded,
		DownloadedSession:        &ti.DownloadedSession,
		ETA:                      &ti.ETA,
		FirstLastPiecePriority:   &ti.FirstLastPiecePriority,
		ForceStart:               &ti.ForceStart,
		HasMetadata:              &ti.HasMetadata,
		HasTrackerWarning:        &ti.HasTrackerWarning,
		HasTrackerError:          &ti.HasTrackerError,
		HasOtherAnnounceError:    &ti.HasOtherAnnounceError,
		Hash:                     &ti.Hash,
		InfoHashV1:               &ti.InfoHashV1,
		InfoHashV2:               &ti.InfoHashV2,
		Private:                  &ti.Private,
		LastActivity:             &ti.LastActivity,
		MagnetURI:                ti.MagnetURI,
		MaxRatio:                 &ti.MaxRatio,
		MaxSeedingTime:           &ti.MaxSeedingTime,
		MaxInactiveSeedingTime:   &ti.MaxInactiveSeedingTime,
		Name:                     &ti.Name,
		NumComplete:              &ti.NumComplete,
		NumIncomplete:            &ti.NumIncomplete,
		NumLeeches:               &ti.NumLeeches,
		NumSeeds:                 &ti.NumSeeds,
		PieceSize:                &ti.PieceSize,
		PiecesHave:               &ti.PiecesHave,
		PiecesNum:                &ti.PiecesNum,
		Popularity:               &ti.Popularity,
		Priority:                 &ti.Priority,
		Progress:                 &ti.Progress,
		Ratio:                    &ti.Ratio,
		RatioLimit:               &ti.RatioLimit,
		Reannounce:               &ti.Reannounce,
		RootPath:                 &ti.RootPath,
		SavePath:                 &ti.SavePath,
		SeedingTime:              &ti.SeedingTime,
		SeedingTimeLimit:         &ti.SeedingTimeLimit,
		InactiveSeedingTimeLimit: &ti.InactiveSeedingTimeLimit,
		SeenComplete:             &ti.SeenComplete,
		SequentialDownload:       &ti.SequentialDownload,
		ShareLimitAction:         &ti.ShareLimitAction,
		ShareLimitsMode:          &ti.ShareLimitsMode,
		Size:                     &ti.Size,
		State:                    &ti.State,
		SuperSeeding:             &ti.SuperSeeding,
		Tags:                     &ti.Tags,
		TimeActive:               &ti.TimeActive,
		TotalSize:                &ti.TotalSize,
		TotalWasted:              &ti.TotalWasted,
		Tracker:                  &ti.Tracker,
		TrackersCount:            &ti.TrackersCount,
		UploadSpeedLimit:         &ti.UploadSpeedLimit,
		Uploaded:                 &ti.Uploaded,
		UploadedSession:          &ti.UploadedSession,
		UploadSpeed:              &ti.UploadSpeed,
	}
	if ti.Files != nil {
		delta.Files = &ti.Files
	}
	if ti.Trackers != nil {
		delta.Trackers = &ti.Trackers
	}
	return
}

/*
	Category delta
*/

// CategoryDelta is a partial Category as sent by sync/maindata: nil fields were not sent (unchanged).
// Its JSON decoding is the only place where the category wire values are converted (Category decodes
// through it). The server does not send `name` for a changed category: the name is the key of
// MainDataDelta.Categories.
type CategoryDelta struct {
	Name     *string `json:"name,omitempty"`     // Category name
	SavePath *string `json:"savePath,omitempty"` // Category save path
	// undocumented
	DownloadPath *CategoryDownloadPath `json:"-"` // Download path setting (`download_path` on the wire: null for the global setting, false when disabled, the path when enabled). qBittorrent ≤ 5.1 omits the key instead of sending null, so a category switching back to the global setting is not reported by those servers.
	// undocumented
	RatioLimit *float64 `json:"ratio_limit,omitempty"` // Category share ratio limit (qBittorrent ≥ 5.2)
	// undocumented
	SeedingTimeLimit *time.Duration `json:"-"` // Category seeding time limit (qBittorrent ≥ 5.2, minutes on the wire)
	// undocumented
	InactiveSeedingTimeLimit *time.Duration `json:"-"` // Category inactive seeding time limit (qBittorrent ≥ 5.2, minutes on the wire)
	// undocumented
	ShareLimitAction *ShareLimitAction `json:"share_limit_action,omitempty"` // Action taken when a share limit is reached (qBittorrent ≥ 5.2)
	// undocumented
	ShareLimitsMode *ShareLimitsMode `json:"share_limits_mode,omitempty"` // How the share limits combine (qBittorrent ≥ 5.3)
}

// UnmarshalJSON decodes the server wire format into the Go types of CategoryDelta (units, timestamps, sentinel values).
func (cd *CategoryDelta) UnmarshalJSON(data []byte) (err error) {
	type mask CategoryDelta
	tmp := struct {
		*mask
		// Custom unmarshaling
		DownloadPath             optionalJSONValue `json:"download_path"`               // null (global setting), false (disabled) or the path (enabled)
		SeedingTimeLimit         *int64            `json:"seeding_time_limit"`          // Category seeding time limit (minutes), -2 when using the global limit
		InactiveSeedingTimeLimit *int64            `json:"inactive_seeding_time_limit"` // Category inactive seeding time limit (minutes), -2 when using the global limit
	}{
		mask: (*mask)(cd),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	if tmp.DownloadPath.present {
		switch downloadPath := tmp.DownloadPath.value.(type) {
		case nil:
			cd.DownloadPath = &CategoryDownloadPath{}
		case bool:
			cd.DownloadPath = &CategoryDownloadPath{Enabled: Bool(downloadPath)}
		case string:
			cd.DownloadPath = &CategoryDownloadPath{Enabled: Bool(true), Path: downloadPath}
		default:
			err = fmt.Errorf("unexpected download_path value %v (%T)", downloadPath, downloadPath)
			return
		}
	}
	cd.SeedingTimeLimit = optionalMinutesToDuration(tmp.SeedingTimeLimit)
	cd.InactiveSeedingTimeLimit = optionalMinutesToDuration(tmp.InactiveSeedingTimeLimit)
	return
}

// MarshalJSON encodes CategoryDelta back into the server wire format (the reverse of UnmarshalJSON).
func (cd CategoryDelta) MarshalJSON() ([]byte, error) {
	type mask CategoryDelta
	tmp := struct {
		mask
		// Custom marshaling
		DownloadPath             *any   `json:"download_path,omitempty"`               // null (global setting), false (disabled) or the path (enabled)
		SeedingTimeLimit         *int64 `json:"seeding_time_limit,omitempty"`          // Category seeding time limit (minutes)
		InactiveSeedingTimeLimit *int64 `json:"inactive_seeding_time_limit,omitempty"` // Category inactive seeding time limit (minutes)
	}{
		mask:                     mask(cd),
		SeedingTimeLimit:         optionalDurationToMinutes(cd.SeedingTimeLimit),
		InactiveSeedingTimeLimit: optionalDurationToMinutes(cd.InactiveSeedingTimeLimit),
	}
	if cd.DownloadPath != nil {
		var downloadPath any // null: global setting
		if cd.DownloadPath.Enabled != nil {
			if *cd.DownloadPath.Enabled {
				downloadPath = cd.DownloadPath.Path
			} else {
				downloadPath = false
			}
		}
		tmp.DownloadPath = &downloadPath
	}
	return json.Marshal(tmp)
}

// ApplyTo copies the fields present in the delta to category.
func (cd CategoryDelta) ApplyTo(category *Category) {
	if cd.Name != nil {
		category.Name = *cd.Name
	}
	if cd.SavePath != nil {
		category.SavePath = *cd.SavePath
	}
	if cd.DownloadPath != nil {
		category.DownloadPath = CategoryDownloadPath{Path: cd.DownloadPath.Path}
		if cd.DownloadPath.Enabled != nil {
			category.DownloadPath.Enabled = Bool(*cd.DownloadPath.Enabled)
		}
	}
	if cd.RatioLimit != nil {
		category.RatioLimit = *cd.RatioLimit
	}
	if cd.SeedingTimeLimit != nil {
		category.SeedingTimeLimit = *cd.SeedingTimeLimit
	}
	if cd.InactiveSeedingTimeLimit != nil {
		category.InactiveSeedingTimeLimit = *cd.InactiveSeedingTimeLimit
	}
	if cd.ShareLimitAction != nil {
		category.ShareLimitAction = *cd.ShareLimitAction
	}
	if cd.ShareLimitsMode != nil {
		category.ShareLimitsMode = *cd.ShareLimitsMode
	}
}

// delta returns a CategoryDelta with every field of cat set (used to encode the full value).
func (cat Category) delta() CategoryDelta {
	return CategoryDelta{
		Name:                     &cat.Name,
		SavePath:                 &cat.SavePath,
		DownloadPath:             &cat.DownloadPath,
		RatioLimit:               &cat.RatioLimit,
		SeedingTimeLimit:         &cat.SeedingTimeLimit,
		InactiveSeedingTimeLimit: &cat.InactiveSeedingTimeLimit,
		ShareLimitAction:         &cat.ShareLimitAction,
		ShareLimitsMode:          &cat.ShareLimitsMode,
	}
}

/*
	Get torrent peers data
*/

// GetTorrentPeersDelta returns the peers of a torrent changed since the response identified by rid
// (0 requests a full update). With rid > 0 only what changed is sent: absent keys are nil in the
// returned delta. Use a TorrentPeers value and SyncTorrentPeers (or TorrentPeers.Apply) to maintain
// the merged state.
//
// The server keeps a single sync/torrentPeers state per session, not one per torrent: a delta is computed
// against the last response of the session, whatever its torrent (and rid 0 restarts the response IDs). A
// rid > 0 only gives a correct delta when no other torrent, and no other state of the same torrent, was polled
// on the session since the response it identifies. SyncTorrentPeers takes care of it; a GetTorrentPeersDelta
// call makes the next SyncTorrentPeers of the Client a full update. A full update (FullUpdate true) carries every
// current peer and no removal list (see TorrentPeersDelta).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-peers-data
func (c *Client) GetTorrentPeersDelta(ctx context.Context, hash string, rid int) (delta TorrentPeersDelta, err error) {
	if err = c.peersLock.acquire(ctx); err != nil {
		err = fmt.Errorf("waiting for the torrent peers request in progress failed: %w", err)
		return
	}
	defer c.peersLock.release()
	c.peersHash = "" // no TorrentPeers state applies this response
	delta, err = c.torrentPeersDeltaLocked(ctx, hash, rid)
	return
}

// torrentPeersDeltaLocked sends a sync/torrentPeers request, peersLock must be held.
func (c *Client) torrentPeersDeltaLocked(ctx context.Context, hash string, rid int) (delta TorrentPeersDelta, err error) {
	req, err := c.requestBuild(ctx, "GET", syncAPIName, "torrentPeers", map[string]string{
		"hash": hash,
		"rid":  strconv.Itoa(rid),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &delta, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// SyncTorrentPeers fetches the peers changes of the torrent state.Hash since the last response applied
// to state and applies them (one call per poll). The delta is returned as well. state is left untouched
// on error.
//
// The server keeps a single peers sync state per session, shared by every torrent (see GetTorrentPeersDelta):
// SyncTorrentPeers asks for the changes since state.RID only when the previous sync/torrentPeers request of the
// Client was a successful SyncTorrentPeers of the same torrent, and for a full update otherwise. Polling the
// peers of several torrents (one TorrentPeers state each) therefore costs a full update on every switch from
// one torrent to another. Keep a single TorrentPeers state per torrent and Client: two states of the same
// torrent polled alternately would get each other's changes. The calls of a Client are serialized (the wait
// for the call of another goroutine ends with ctx).
//
// A full update replaces every peer of the state and carries no removal list: the peers it lacks are gone, the
// delta lists every current peer (as added). The server sends one for the first call, after a failed call, on
// each switch to the torrent from another one (or after a GetTorrentPeersDelta call) and on a new server session
// (an explicit Login, the automatic login of PasswordAuth after the session expired, a server restart).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-peers-data
func (c *Client) SyncTorrentPeers(ctx context.Context, state *TorrentPeers) (delta TorrentPeersDelta, err error) {
	if state == nil {
		err = errors.New("state can not be nil")
		return
	}
	if state.Hash == "" {
		err = errors.New("state hash can not be empty")
		return
	}
	if err = c.peersLock.acquire(ctx); err != nil {
		err = fmt.Errorf("waiting for the torrent peers request in progress failed: %w", err)
		return
	}
	defer c.peersLock.release()
	rid := state.RID
	if state.Hash != c.peersHash {
		rid = 0 // the last response of the session is not one of this torrent: a full update
	}
	c.peersHash = "" // unknown until the response is applied
	if delta, err = c.torrentPeersDeltaLocked(ctx, state.Hash, rid); err != nil {
		err = fmt.Errorf("getting torrent peers data failed: %w", err)
		return
	}
	c.peersHash = state.Hash
	state.Apply(delta)
	return
}

// TorrentPeersDelta is a sync/torrentPeers response. When FullUpdate is false only the changes since the
// previous response are present: nil pointers (and nil maps or slices) mean "unchanged". A full update
// (FullUpdate true) carries every current peer and an empty PeersRemoved: the peers missing from it are gone
// (see SyncTorrentPeers for when the server sends one).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-peers-data
type TorrentPeersDelta struct {
	RID        int  `json:"rid"`                   // Response ID, to send back for the next request
	FullUpdate bool `json:"full_update,omitempty"` // Whether the response contains all the data or partial data
	// undocumented
	ShowFlags    *bool                       `json:"show_flags,omitempty"`    // True if the peer countries are resolved (Country and CountryCode are then filled)
	Peers        map[string]TorrentPeerDelta `json:"peers,omitempty"`         // Property: peer address ("ip:port", or the I2P destination), value: peer (new peers are complete, changed ones only carry the changed keys)
	PeersRemoved []string                    `json:"peers_removed,omitempty"` // List of the peers removed since last request
}

// TorrentPeers is the state maintained from successive sync/torrentPeers responses (see SyncTorrentPeers).
// Set Hash; the rest of the zero value is ready to use (the first call gets a full update). Use one state per
// torrent: the server keeps a single peers sync state per session, so switching between the states of several
// torrents costs a full update at each switch (see SyncTorrentPeers).
type TorrentPeers struct {
	Hash      string                 // Hash of the torrent (set it before the first call)
	RID       int                    // ID of the last response applied
	ShowFlags bool                   // True if the peer countries are resolved
	Peers     map[string]TorrentPeer // Peers by address ("ip:port", or the I2P destination)
}

// Apply merges a sync/torrentPeers response into the state: a full update replaces every peer (with a new map:
// the map of the state before it is left as it was), a partial update only overwrites the keys present in the
// delta and drops the removed peers. While ShowFlags is false the peers have no country: qBittorrent ≤ 5.1
// stops sending the country keys when the country resolution is turned off (instead of the null of newer
// servers), Apply clears them.
func (tp *TorrentPeers) Apply(delta TorrentPeersDelta) {
	if delta.FullUpdate {
		tp.Peers = nil
		tp.ShowFlags = false
	}
	tp.RID = delta.RID
	if delta.ShowFlags != nil {
		tp.ShowFlags = *delta.ShowFlags
	}
	if tp.Peers == nil {
		tp.Peers = make(map[string]TorrentPeer, len(delta.Peers))
	}
	for address, peerDelta := range delta.Peers {
		peer := tp.Peers[address] // zero value for a new peer (the server sends it complete)
		peerDelta.ApplyTo(&peer)
		tp.Peers[address] = peer
	}
	for _, address := range delta.PeersRemoved {
		delete(tp.Peers, address)
	}
	if !tp.ShowFlags {
		for address, peer := range tp.Peers {
			if peer.Country != "" || peer.CountryCode != "" {
				peer.Country, peer.CountryCode = "", ""
				tp.Peers[address] = peer
			}
		}
	}
}

// TorrentPeer represents a peer of a torrent.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-peers-data
type TorrentPeer struct {
	Client string `json:"client"` // Client name and version (from the extension handshake)
	// undocumented
	PeerIDClient     string      `json:"peer_id_client"` // Client name and version deduced from the peer ID
	Connection       string      `json:"connection"`     // Connection type (e.g. BT, μTP, Web)
	Country          string      `json:"country"`        // Country name (empty unless ShowFlags; "N/A", translated, for an unknown country)
	CountryCode      string      `json:"country_code"`   // Lower case ISO 3166-1 alpha-2 country code (empty unless ShowFlags, and for an unknown country)
	DownloadSpeed    Speed       `json:"-"`              // Payload download speed from the peer
	Downloaded       cunits.Bits `json:"-"`              // Data downloaded from the peer
	Files            []string    `json:"-"`              // Files of the piece being downloaded from the peer (newline-separated on the wire; nil when none, and while the metadata is missing)
	Flags            string      `json:"flags"`          // Peer flags (space-separated one letter codes, see FlagsDescription)
	FlagsDescription string      `json:"flags_desc"`     // Description of the flags (newline-separated)
	IP               string      `json:"ip"`             // Peer IP address (empty for I2P peers)
	Port             int         `json:"port"`           // Peer port (0 for I2P peers)
	Progress         float64     `json:"progress"`       // Peer progress (percentage/100)
	Relevance        float64     `json:"relevance"`      // Share of the pieces the peer has that we miss (percentage/100)
	UploadSpeed      Speed       `json:"-"`              // Payload upload speed to the peer
	Uploaded         cunits.Bits `json:"-"`              // Data uploaded to the peer
	// undocumented
	HostName string `json:"host_name"` // Peer host name, empty unless host name resolution is enabled (qBittorrent ≥ 5.2)
	// undocumented
	I2PDestination string `json:"i2p_dest"` // I2P destination, only for I2P peers (qBittorrent ≥ 5.2)
	// undocumented
	Contribution float64 `json:"contribution"` // Data uploaded to the peer relative to its progress (qBittorrent ≥ 5.3)
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentPeer (units, timestamps, sentinel values).
func (tp *TorrentPeer) UnmarshalJSON(data []byte) (err error) {
	var delta TorrentPeerDelta
	if err = json.Unmarshal(data, &delta); err != nil {
		return
	}
	*tp = TorrentPeer{}
	delta.ApplyTo(tp)
	return
}

// MarshalJSON encodes TorrentPeer back into the server wire format (the reverse of UnmarshalJSON).
func (tp TorrentPeer) MarshalJSON() ([]byte, error) {
	return json.Marshal(tp.delta())
}

// delta returns a TorrentPeerDelta with every field set (used to encode the full value).
func (tp TorrentPeer) delta() TorrentPeerDelta {
	return TorrentPeerDelta{
		Client:           &tp.Client,
		PeerIDClient:     &tp.PeerIDClient,
		Connection:       &tp.Connection,
		Country:          &tp.Country,
		CountryCode:      &tp.CountryCode,
		DownloadSpeed:    &tp.DownloadSpeed,
		Downloaded:       &tp.Downloaded,
		Files:            &tp.Files,
		Flags:            &tp.Flags,
		FlagsDescription: &tp.FlagsDescription,
		IP:               &tp.IP,
		Port:             &tp.Port,
		Progress:         &tp.Progress,
		Relevance:        &tp.Relevance,
		UploadSpeed:      &tp.UploadSpeed,
		Uploaded:         &tp.Uploaded,
		HostName:         &tp.HostName,
		I2PDestination:   &tp.I2PDestination,
		Contribution:     &tp.Contribution,
	}
}

// TorrentPeerDelta is a partial TorrentPeer: nil fields were not sent (unchanged). Its JSON decoding is
// the only place where the peer wire values are converted (TorrentPeer decodes through it).
// qBittorrent ≥ 5.2 sends null for Country and CountryCode when the countries are not resolved: a null decodes
// as a pointer to an empty string (the country is cleared), unlike an absent key (nil: unchanged).
type TorrentPeerDelta struct {
	Client *string `json:"client,omitempty"` // Client name and version
	// undocumented
	PeerIDClient     *string      `json:"peer_id_client,omitempty"` // Client name and version deduced from the peer ID
	Connection       *string      `json:"connection,omitempty"`     // Connection type
	Country          *string      `json:"country,omitempty"`        // Country name (empty when null: countries not resolved)
	CountryCode      *string      `json:"country_code,omitempty"`   // Lower case country code (empty when null: countries not resolved)
	DownloadSpeed    *Speed       `json:"-"`                        // Payload download speed from the peer
	Downloaded       *cunits.Bits `json:"-"`                        // Data downloaded from the peer
	Files            *[]string    `json:"-"`                        // Files of the piece being downloaded from the peer
	Flags            *string      `json:"flags,omitempty"`          // Peer flags
	FlagsDescription *string      `json:"flags_desc,omitempty"`     // Description of the flags
	IP               *string      `json:"ip,omitempty"`             // Peer IP address
	Port             *int         `json:"port,omitempty"`           // Peer port
	Progress         *float64     `json:"progress,omitempty"`       // Peer progress (percentage/100)
	Relevance        *float64     `json:"relevance,omitempty"`      // Peer relevance (percentage/100)
	UploadSpeed      *Speed       `json:"-"`                        // Payload upload speed to the peer
	Uploaded         *cunits.Bits `json:"-"`                        // Data uploaded to the peer
	// undocumented
	HostName *string `json:"host_name,omitempty"` // Peer host name (qBittorrent ≥ 5.2)
	// undocumented
	I2PDestination *string `json:"i2p_dest,omitempty"` // I2P destination (qBittorrent ≥ 5.2)
	// undocumented
	Contribution *float64 `json:"contribution,omitempty"` // Data uploaded to the peer relative to its progress (qBittorrent ≥ 5.3)
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentPeerDelta (units, timestamps, sentinel values).
func (tpd *TorrentPeerDelta) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentPeerDelta
	tmp := struct {
		*mask
		// Custom unmarshaling
		Country       optionalJSONValue `json:"country"`      // Country name, null when the countries are not resolved (qBittorrent ≥ 5.2)
		CountryCode   optionalJSONValue `json:"country_code"` // Lower case country code, null when the countries are not resolved (qBittorrent ≥ 5.2)
		DownloadSpeed *int64            `json:"dl_speed"`     // Payload download speed (bytes/s)
		Downloaded    *int64            `json:"downloaded"`   // Data downloaded (bytes)
		Files         *string           `json:"files"`        // Newline-separated files
		UploadSpeed   *int64            `json:"up_speed"`     // Payload upload speed (bytes/s)
		Uploaded      *int64            `json:"uploaded"`     // Data uploaded (bytes)
	}{
		mask: (*mask)(tpd),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	if tpd.Country, err = optionalNullableString(tmp.Country); err != nil {
		err = fmt.Errorf("decoding country failed: %w", err)
		return
	}
	if tpd.CountryCode, err = optionalNullableString(tmp.CountryCode); err != nil {
		err = fmt.Errorf("decoding country_code failed: %w", err)
		return
	}
	tpd.DownloadSpeed = optionalSpeedFromRate(tmp.DownloadSpeed)
	tpd.Downloaded = optionalBitsFromBytes(tmp.Downloaded)
	if tmp.Files != nil {
		files := []string{}
		if *tmp.Files != "" {
			files = strings.Split(*tmp.Files, peerFilesSeparator)
		}
		tpd.Files = &files
	}
	tpd.UploadSpeed = optionalSpeedFromRate(tmp.UploadSpeed)
	tpd.Uploaded = optionalBitsFromBytes(tmp.Uploaded)
	return
}

// MarshalJSON encodes TorrentPeerDelta back into the server wire format (the reverse of UnmarshalJSON).
func (tpd TorrentPeerDelta) MarshalJSON() ([]byte, error) {
	type mask TorrentPeerDelta
	tmp := struct {
		mask
		// Custom marshaling
		DownloadSpeed *int64  `json:"dl_speed,omitempty"`   // Payload download speed (bytes/s)
		Downloaded    *int64  `json:"downloaded,omitempty"` // Data downloaded (bytes)
		Files         *string `json:"files,omitempty"`      // Newline-separated files
		UploadSpeed   *int64  `json:"up_speed,omitempty"`   // Payload upload speed (bytes/s)
		Uploaded      *int64  `json:"uploaded,omitempty"`   // Data uploaded (bytes)
	}{
		mask:          mask(tpd),
		DownloadSpeed: optionalSpeedToRate(tpd.DownloadSpeed),
		Downloaded:    optionalBitsToBytes(tpd.Downloaded),
		UploadSpeed:   optionalSpeedToRate(tpd.UploadSpeed),
		Uploaded:      optionalBitsToBytes(tpd.Uploaded),
	}
	if tpd.Files != nil {
		tmp.Files = String(strings.Join(*tpd.Files, peerFilesSeparator))
	}
	return json.Marshal(tmp)
}

// ApplyTo copies the fields present in the delta to peer.
func (tpd TorrentPeerDelta) ApplyTo(peer *TorrentPeer) {
	if tpd.Client != nil {
		peer.Client = *tpd.Client
	}
	if tpd.PeerIDClient != nil {
		peer.PeerIDClient = *tpd.PeerIDClient
	}
	if tpd.Connection != nil {
		peer.Connection = *tpd.Connection
	}
	if tpd.Country != nil {
		peer.Country = *tpd.Country
	}
	if tpd.CountryCode != nil {
		peer.CountryCode = *tpd.CountryCode
	}
	if tpd.DownloadSpeed != nil {
		peer.DownloadSpeed = *tpd.DownloadSpeed
	}
	if tpd.Downloaded != nil {
		peer.Downloaded = *tpd.Downloaded
	}
	if tpd.Files != nil {
		peer.Files = nil // an empty files value: no file
		if len(*tpd.Files) > 0 {
			peer.Files = slices.Clone(*tpd.Files)
		}
	}
	if tpd.Flags != nil {
		peer.Flags = *tpd.Flags
	}
	if tpd.FlagsDescription != nil {
		peer.FlagsDescription = *tpd.FlagsDescription
	}
	if tpd.IP != nil {
		peer.IP = *tpd.IP
	}
	if tpd.Port != nil {
		peer.Port = *tpd.Port
	}
	if tpd.Progress != nil {
		peer.Progress = *tpd.Progress
	}
	if tpd.Relevance != nil {
		peer.Relevance = *tpd.Relevance
	}
	if tpd.UploadSpeed != nil {
		peer.UploadSpeed = *tpd.UploadSpeed
	}
	if tpd.Uploaded != nil {
		peer.Uploaded = *tpd.Uploaded
	}
	if tpd.HostName != nil {
		peer.HostName = *tpd.HostName
	}
	if tpd.I2PDestination != nil {
		peer.I2PDestination = *tpd.I2PDestination
	}
	if tpd.Contribution != nil {
		peer.Contribution = *tpd.Contribution
	}
}
