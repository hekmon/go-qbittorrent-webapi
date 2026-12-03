package qbtapi

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hekmon/cunits/v3"
)

/*
	Torrent management
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#torrent-management
*/

const (
	torrentsAPIName   = "torrents"
	tagListSeparator  = ","
	hashListSeparator = "|"
	// categories of removeCategories (`categories`)
	categoryListSeparator = "\n"
	// tracker URLs of removeTrackers and reannounce (`urls`)
	trackerURLListSeparator = "|"
	// tracker URLs of addTrackers (`urls`): one tracker per line, each blank line moves to the next tier
	trackerURLAddSeparator = "\n"
	// web seed URLs of addWebSeeds and removeWebSeeds (`urls`)
	webSeedURLListSeparator = "|"
	// file priorities of torrents/add (`filePriorities`)
	filePriorityListSeparator = ","
	// URLs of torrents/add (`urls`): one URL per line
	torrentAddURLSeparator = "\n"
	// text/plain body returned by qBittorrent ≤ 5.1 when no torrent could be added (newer servers answer 409)
	torrentAddFailureResponse = "Fails."
)

/*
	URL parameters decoded twice by the server
	(not documented in the wiki: src/webui/api/torrentscontroller.cpp and torrentcreatorcontroller.cpp)
*/

// After the form decoding of the request, some actions split a URL list on "|" and run
// QUrl::fromPercentEncoding(url.toLatin1()) on each URL: its percent-escapes are decoded a second time and its
// characters outside Latin-1 are lost. These actions are torrents/removeTrackers (qBittorrent ≥ 5.0.4),
// addWebSeeds, editWebSeed and removeWebSeeds (every version having them, ≥ 5.1), reannounce (`urls`, ≥ 5.2),
// fetchMetadata and saveMetadata (`source`, 5.2.0 to 5.3.0 only) and torrentcreator/addTask (`trackers` and
// `urlSeeds`, ≥ 5.2).

// escapeURLForDoubleDecoding percent-encodes '%', '|' and every non ASCII byte of rawURL: a server decoding
// it once more (QUrl::fromPercentEncoding(value.toLatin1()), after splitting the list on "|") gets rawURL back
// exactly. Only for the parameters every server version decodes twice.
func escapeURLForDoubleDecoding(rawURL string) string {
	return percentEncodeBytes(rawURL, func(b byte) bool {
		return b == '%' || b == '|' || b >= utf8.RuneSelf
	})
}

// escapeURLInvalidCharacters percent-encodes (as UTF-8) the characters a URI cannot contain: controls, space,
// `"<>\^`+"`"+`{|}` and every non ASCII character, leaving '%' (and the existing escapes) alone. The result is
// the same URL (the RFC 3987 IRI to URI mapping) and survives the second decoding of the servers that do one:
// for the parameters only some server versions decode twice.
func escapeURLInvalidCharacters(rawURL string) string {
	return percentEncodeBytes(rawURL, func(b byte) bool {
		return b <= ' ' || b >= 0x7f || strings.IndexByte("\"<>\\^`{|}", b) >= 0
	})
}

// urlTextAsGiven returns the text of a URL of the caller as written: url.URL.String with the path and the fragment
// as given (RawPath, RawFragment), escaped by escapeURLInvalidCharacters so that they stay valid encodings, which
// url.URL.String keeps (otherwise it escapes the decoded ones again, writing "(", "!", "*", "'" as %28, %21, %2A,
// %27, or a %2F as "/", once they hold a space or a non ASCII character). RawQuery and Opaque are written as they
// are (escape the result with escapeURLInvalidCharacters before sending it).
func urlTextAsGiven(u *url.URL) string {
	sent := *u
	if sent.RawPath != "" {
		sent.RawPath = escapeURLInvalidCharacters(sent.RawPath)
	}
	if sent.RawFragment != "" {
		sent.RawFragment = escapeURLInvalidCharacters(sent.RawFragment)
	}
	return sent.String()
}

// percentEncodeBytes returns s with every byte for which escape is true replaced by its %XX escape.
func percentEncodeBytes(s string, escape func(b byte) bool) string {
	const hexDigits = "0123456789ABCDEF"
	var encoded strings.Builder
	encoded.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if b := s[i]; escape(b) {
			encoded.WriteByte('%')
			encoded.WriteByte(hexDigits[b>>4])
			encoded.WriteByte(hexDigits[b&0x0f])
		} else {
			encoded.WriteByte(b)
		}
	}
	return encoded.String()
}

// joinHashes joins the hashes of a request (the server splits them on "|"), refusing a hash that is empty or holds
// "|": torrents/setTags (qBittorrent ≥ 5.1) and torrents/removeTrackers (≥ 5.2) skip the empty parts of the list,
// reading ["all", ""] as every torrent, while the other actions read it as no torrent. A nil or empty list is sent
// as an empty parameter (see the methods).
func joinHashes(hashes []string) (joined string, err error) {
	for index, hash := range hashes {
		if hash == "" || strings.Contains(hash, hashListSeparator) {
			err = fmt.Errorf("hash #%d %q is empty or holds %q", index, hash, hashListSeparator)
			return
		}
	}
	joined = strings.Join(hashes, hashListSeparator)
	return
}

// AllTorrents is the special hash that targets every torrent of the server: pass []string{AllTorrents}
// as the hashes of the methods that change several torrents (start, stop, delete, recheck, reannounce,
// limit and share limit setters, tags, category, location, ...). The queue priority methods and the
// limit getters do not support it; RemoveTorrentTrackers supports it on qBittorrent ≥ 5.1 only, AddTorrentTrackers
// on qBittorrent ≥ 5.2 only. Every method taking a list of hashes refuses, before any request, a hash that is empty
// or holds "|" (the server splits the list on "|": some actions skip its empty parts, reading []string{AllTorrents,
// ""} as every torrent, the others read them as no torrent).
const AllTorrents = "all"

/*
	Shared enums
	(not documented in the wiki: wire values and meanings come from the qBittorrent sources,
	src/base/bittorrent/torrentcontentlayout.h, torrent.h and sharelimits.h)
*/

// ContentLayout controls the filesystem structure of a torrent content.
type ContentLayout string

const (
	ContentLayoutOriginal    ContentLayout = "Original"    // Keep the layout of the torrent (root folder only if the torrent has one)
	ContentLayoutSubfolder   ContentLayout = "Subfolder"   // Always create a root folder (named after the torrent) for the content
	ContentLayoutNoSubfolder ContentLayout = "NoSubfolder" // Never create a root folder: the root folder of the torrent (if any) is removed
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (cl ContentLayout) Ptr() *ContentLayout {
	return &cl
}

// StopCondition is the condition that automatically stops a newly added torrent.
type StopCondition string

const (
	StopConditionNone             StopCondition = "None"             // Do not stop the torrent automatically
	StopConditionMetadataReceived StopCondition = "MetadataReceived" // Stop the torrent once its metadata has been received
	StopConditionFilesChecked     StopCondition = "FilesChecked"     // Stop the torrent once its files have been checked
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (sc StopCondition) Ptr() *StopCondition {
	return &sc
}

// ShareLimitAction is the action taken when a share limit (ratio, seeding time or inactive seeding time) is reached.
type ShareLimitAction string

const (
	ShareLimitActionDefault            ShareLimitAction = "Default"            // Use the action configured globally (or by the category)
	ShareLimitActionStop               ShareLimitAction = "Stop"               // Stop the torrent
	ShareLimitActionRemove             ShareLimitAction = "Remove"             // Remove the torrent (keeping its content)
	ShareLimitActionRemoveWithContent  ShareLimitAction = "RemoveWithContent"  // Remove the torrent and its content
	ShareLimitActionEnableSuperSeeding ShareLimitAction = "EnableSuperSeeding" // Enable super seeding for the torrent
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (sla ShareLimitAction) Ptr() *ShareLimitAction {
	return &sla
}

// ShareLimitsMode defines how the share limits combine (qBittorrent ≥ 5.3).
type ShareLimitsMode string

const (
	ShareLimitsModeDefault  ShareLimitsMode = "Default"  // Use the mode configured globally (or by the category)
	ShareLimitsModeMatchAny ShareLimitsMode = "MatchAny" // The action is taken as soon as any of the limits is reached
	ShareLimitsModeMatchAll ShareLimitsMode = "MatchAll" // The action is taken once all the limits are reached
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (slm ShareLimitsMode) Ptr() *ShareLimitsMode {
	return &slm
}

/*
	Listing
*/

// TorrentListFilters contains all filters that can be applied to torrent listing.
// All values will be automatically url encoded and so does not need pre encoding.
type TorrentListFilters struct {
	State       *FilterState    // Filter torrent list by state
	Category    *string         // Get torrents with the given category and its subcategories ("a/b" for "a": always on qBittorrent ≥ 5.2, only while subcategories are enabled before, see ServerState.UseSubcategories; compare TorrentInfo.Category for an exact match). Empty string means "without category"; nil parameter means "any category".
	Tag         *string         // Get torrents with the given tag (empty string means "without tag"; nil parameter means "any tag")
	Sort        *TorrentSortKey // Sort torrents by the given key (TorrentSortKeyName, TorrentSortKeyAddedOn, ...)
	ReverseSort *bool           // Enable reverse sorting. Defaults to false.
	Limit       *int            // Limit the number of torrents returned (at most 2147483647: a 32 bits int for the server)
	Offset      *int            // Set offset (if less than 0, offset from end; a 32 bits int for the server)
	Hashes      []string        // Filter by hashes (nil: no filter; a non nil slice without any hash, empty or holding only empty strings (e.g. the InfoHashV2 of a v1 torrent), matches no torrent: GetTorrentList then returns an empty list without any request, the server would read an empty `hashes` as no filter, as it skips the empty parts of the list split on "|")
	// undocumented
	Private *bool // Only the torrents from private trackers (true) or only the public ones (false) (`private`)
	// undocumented
	IncludeFiles *bool // Fill TorrentInfo.Files with the content of each torrent having its metadata (`includeFiles`, qBittorrent ≥ 5.2, ignored before)
	// undocumented
	IncludeTrackers *bool // Fill TorrentInfo.Trackers with the trackers of each torrent (`includeTrackers`, qBittorrent ≥ 5.1, ignored before)
}

func (lf TorrentListFilters) getLowLevelRepr() (filters map[string]string) {
	filters = make(map[string]string, reflect.TypeOf(lf).NumField())
	if lf.State != nil {
		filters["filter"] = string(*lf.State)
	}
	if lf.Category != nil {
		filters["category"] = *lf.Category
	}
	if lf.Tag != nil {
		filters["tag"] = *lf.Tag
	}
	if lf.Sort != nil {
		filters["sort"] = string(*lf.Sort)
	}
	if lf.ReverseSort != nil {
		filters["reverse"] = strconv.FormatBool(*lf.ReverseSort)
	}
	if lf.Limit != nil {
		filters["limit"] = strconv.Itoa(*lf.Limit)
	}
	if lf.Offset != nil {
		filters["offset"] = strconv.Itoa(*lf.Offset)
	}
	if lf.Hashes != nil {
		filters["hashes"] = strings.Join(lf.Hashes, hashListSeparator)
	}
	if lf.Private != nil {
		filters["private"] = strconv.FormatBool(*lf.Private)
	}
	if lf.IncludeFiles != nil {
		filters["includeFiles"] = strconv.FormatBool(*lf.IncludeFiles)
	}
	if lf.IncludeTrackers != nil {
		filters["includeTrackers"] = strconv.FormatBool(*lf.IncludeTrackers)
	}
	return
}

// TorrentSortKey is a key the torrent list is sorted by (TorrentListFilters.Sort): the server sorts by any key
// of the torrent objects it sends, the JSON keys of TorrentInfo (its fields are named in the comments). A key
// the server does not send (unknown, or added by a newer version than the server: see the version notes)
// gives a 400 HTTPError ("'sort' parameter is invalid") whenever the list is not empty.
type TorrentSortKey string

const (
	TorrentSortKeyAddedOn                  TorrentSortKey = "added_on"                    // Time when the torrent was added to the client (AddedOn)
	TorrentSortKeyAmountLeft               TorrentSortKey = "amount_left"                 // Amount of data left to download (AmountLeft)
	TorrentSortKeyAutoTMM                  TorrentSortKey = "auto_tmm"                    // Whether this torrent is managed by Automatic Torrent Management (AutoTMM)
	TorrentSortKeyAvailability             TorrentSortKey = "availability"                // Distributed copies of the pieces (Availability)
	TorrentSortKeyCategory                 TorrentSortKey = "category"                    // Category of the torrent (Category)
	TorrentSortKeyComment                  TorrentSortKey = "comment"                     // Torrent comment (Comment)
	TorrentSortKeyCompleted                TorrentSortKey = "completed"                   // Amount of transfer data completed (Completed)
	TorrentSortKeyCompletionOn             TorrentSortKey = "completion_on"               // Time when the torrent completed (CompletionOn)
	TorrentSortKeyConnectionsCount         TorrentSortKey = "connections_count"           // Number of peer connections (ConnectionsCount, qBittorrent ≥ 5.2)
	TorrentSortKeyConnectionsLimit         TorrentSortKey = "connections_limit"           // Maximum number of peer connections (ConnectionsLimit, qBittorrent ≥ 5.2)
	TorrentSortKeyContentPath              TorrentSortKey = "content_path"                // Absolute path of torrent content (ContentPath)
	TorrentSortKeyCreatedBy                TorrentSortKey = "created_by"                  // Torrent creator (CreatedBy, qBittorrent ≥ 5.2)
	TorrentSortKeyCreationDate             TorrentSortKey = "creation_date"               // Torrent creation date (CreationDate, qBittorrent ≥ 5.2)
	TorrentSortKeyDownloadPath             TorrentSortKey = "download_path"               // Path where this torrent's data is stored while incomplete (DownloadPath)
	TorrentSortKeyDownloadSpeedLimit       TorrentSortKey = "dl_limit"                    // Torrent download speed limit (DownloadSpeedLimit)
	TorrentSortKeyDownloadSpeed            TorrentSortKey = "dlspeed"                     // Torrent download speed (DownloadSpeed)
	TorrentSortKeyDownloaded               TorrentSortKey = "downloaded"                  // Amount of data downloaded (Downloaded)
	TorrentSortKeyDownloadedSession        TorrentSortKey = "downloaded_session"          // Amount of data downloaded this session (DownloadedSession)
	TorrentSortKeyETA                      TorrentSortKey = "eta"                         // Torrent ETA (ETA)
	TorrentSortKeyFirstLastPiecePriority   TorrentSortKey = "f_l_piece_prio"              // True if first last piece are prioritized (FirstLastPiecePriority)
	TorrentSortKeyForceStart               TorrentSortKey = "force_start"                 // True if force start is enabled for this torrent (ForceStart)
	TorrentSortKeyHasMetadata              TorrentSortKey = "has_metadata"                // True once the torrent metadata is known (HasMetadata)
	TorrentSortKeyHash                     TorrentSortKey = "hash"                        // Torrent hash (Hash)
	TorrentSortKeyInfoHashV1               TorrentSortKey = "infohash_v1"                 // BitTorrent v1 info hash (InfoHashV1)
	TorrentSortKeyInfoHashV2               TorrentSortKey = "infohash_v2"                 // BitTorrent v2 info hash (InfoHashV2)
	TorrentSortKeyPrivate                  TorrentSortKey = "private"                     // True if torrent is from a private tracker (Private)
	TorrentSortKeyLastActivity             TorrentSortKey = "last_activity"               // Last time when a chunk was downloaded/uploaded (LastActivity)
	TorrentSortKeyMagnetURI                TorrentSortKey = "magnet_uri"                  // Magnet URI corresponding to this torrent (MagnetURI)
	TorrentSortKeyMaxRatio                 TorrentSortKey = "max_ratio"                   // Effective maximum share ratio (MaxRatio)
	TorrentSortKeyMaxSeedingTime           TorrentSortKey = "max_seeding_time"            // Effective maximum seeding time (MaxSeedingTime)
	TorrentSortKeyMaxInactiveSeedingTime   TorrentSortKey = "max_inactive_seeding_time"   // Effective maximum inactive seeding time (MaxInactiveSeedingTime)
	TorrentSortKeyName                     TorrentSortKey = "name"                        // Torrent name (Name)
	TorrentSortKeyNumComplete              TorrentSortKey = "num_complete"                // Number of seeds in the swarm (NumComplete)
	TorrentSortKeyNumIncomplete            TorrentSortKey = "num_incomplete"              // Number of leechers in the swarm (NumIncomplete)
	TorrentSortKeyNumLeeches               TorrentSortKey = "num_leechs"                  // Number of leechers connected to (NumLeeches)
	TorrentSortKeyNumSeeds                 TorrentSortKey = "num_seeds"                   // Number of seeds connected to (NumSeeds)
	TorrentSortKeyPieceSize                TorrentSortKey = "piece_size"                  // Torrent piece size (PieceSize, qBittorrent ≥ 5.2)
	TorrentSortKeyPiecesHave               TorrentSortKey = "pieces_have"                 // Number of pieces owned (PiecesHave, qBittorrent ≥ 5.2)
	TorrentSortKeyPiecesNum                TorrentSortKey = "pieces_num"                  // Number of pieces of the torrent (PiecesNum, qBittorrent ≥ 5.2)
	TorrentSortKeyPopularity               TorrentSortKey = "popularity"                  // Torrent popularity (Popularity)
	TorrentSortKeyPriority                 TorrentSortKey = "priority"                    // Torrent priority, its queue position (Priority)
	TorrentSortKeyProgress                 TorrentSortKey = "progress"                    // Torrent progress (Progress)
	TorrentSortKeyRatio                    TorrentSortKey = "ratio"                       // Torrent share ratio (Ratio)
	TorrentSortKeyRatioLimit               TorrentSortKey = "ratio_limit"                 // Per-torrent configured share ratio limit (RatioLimit)
	TorrentSortKeyReannounce               TorrentSortKey = "reannounce"                  // Time until the next tracker reannounce (Reannounce)
	TorrentSortKeyRootPath                 TorrentSortKey = "root_path"                   // Absolute path of the torrent root folder (RootPath)
	TorrentSortKeySavePath                 TorrentSortKey = "save_path"                   // Path where this torrent's data is stored (SavePath)
	TorrentSortKeySeedingTime              TorrentSortKey = "seeding_time"                // Torrent elapsed time while complete (SeedingTime)
	TorrentSortKeySeedingTimeLimit         TorrentSortKey = "seeding_time_limit"          // Per-torrent configured seeding time limit (SeedingTimeLimit)
	TorrentSortKeyInactiveSeedingTimeLimit TorrentSortKey = "inactive_seeding_time_limit" // Per-torrent configured inactive seeding time limit (InactiveSeedingTimeLimit)
	TorrentSortKeySeenComplete             TorrentSortKey = "seen_complete"               // Time when this torrent was last seen complete (SeenComplete)
	TorrentSortKeySequentialDownload       TorrentSortKey = "seq_dl"                      // True if sequential download is enabled (SequentialDownload)
	TorrentSortKeyShareLimitAction         TorrentSortKey = "share_limit_action"          // Action taken when a share limit is reached (ShareLimitAction, qBittorrent ≥ 5.2)
	TorrentSortKeyShareLimitsMode          TorrentSortKey = "share_limits_mode"           // How the share limits combine (ShareLimitsMode, qBittorrent ≥ 5.3)
	TorrentSortKeySize                     TorrentSortKey = "size"                        // Total size of files selected for download (Size)
	TorrentSortKeyState                    TorrentSortKey = "state"                       // Torrent state (State)
	TorrentSortKeySuperSeeding             TorrentSortKey = "super_seeding"               // True if super seeding is enabled (SuperSeeding)
	TorrentSortKeyTags                     TorrentSortKey = "tags"                        // Tag list of the torrent (Tags)
	TorrentSortKeyTimeActive               TorrentSortKey = "time_active"                 // Total active time (TimeActive)
	TorrentSortKeyTotalSize                TorrentSortKey = "total_size"                  // Total size of all files in this torrent (TotalSize)
	TorrentSortKeyTotalWasted              TorrentSortKey = "total_wasted"                // Total data wasted for torrent (TotalWasted, qBittorrent ≥ 5.2)
	TorrentSortKeyTracker                  TorrentSortKey = "tracker"                     // The first tracker with working status (Tracker)
	TorrentSortKeyTrackersCount            TorrentSortKey = "trackers_count"              // Number of trackers of the torrent (TrackersCount)
	TorrentSortKeyUploadSpeedLimit         TorrentSortKey = "up_limit"                    // Torrent upload speed limit (UploadSpeedLimit)
	TorrentSortKeyUploaded                 TorrentSortKey = "uploaded"                    // Amount of data uploaded (Uploaded)
	TorrentSortKeyUploadedSession          TorrentSortKey = "uploaded_session"            // Amount of data uploaded this session (UploadedSession)
	TorrentSortKeyUploadSpeed              TorrentSortKey = "upspeed"                     // Torrent upload speed (UploadSpeed)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (tsk TorrentSortKey) Ptr() *TorrentSortKey {
	return &tsk
}

// FilterState filters the torrent list by state (TorrentListFilters.State).
type FilterState string

const (
	FilterStateAll                FilterState = "all"                 // Every torrent (no filtering)
	FilterStateDownloading        FilterState = "downloading"         // Torrents downloading
	FilterStateSeeding            FilterState = "seeding"             // Torrents seeding (uploading)
	FilterStateCompleted          FilterState = "completed"           // Completed torrents
	FilterStateStopped            FilterState = "stopped"             // Stopped torrents ("paused" before qBittorrent 5.0)
	FilterStateActive             FilterState = "active"              // Torrents transferring data
	FilterStateInactive           FilterState = "inactive"            // Torrents not transferring data
	FilterStateRunning            FilterState = "running"             // Running (not stopped) torrents ("resumed" before qBittorrent 5.0)
	FilterStateStalled            FilterState = "stalled"             // Stalled torrents, downloading or uploading
	FilterStateStalledUploading   FilterState = "stalled_uploading"   // Stalled seeding torrents
	FilterStateStalledDownloading FilterState = "stalled_downloading" // Stalled downloading torrents
	FilterStateErrored            FilterState = "errored"             // Torrents in error
	FilterStateChecking           FilterState = "checking"            // Torrents being checked (undocumented in the wiki, accepted by the server)
	FilterStateMoving             FilterState = "moving"              // Torrents being moved (undocumented in the wiki, accepted by the server)
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (fs FilterState) Ptr() *FilterState {
	return &fs
}

// GetTorrentList returns a torrent listing. filters are optional and can be nil.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-list
func (c *Client) GetTorrentList(ctx context.Context, filters *TorrentListFilters) (list []TorrentInfo, err error) {
	var preparedFilters map[string]string
	if filters != nil {
		if filters.Hashes != nil && !slices.ContainsFunc(filters.Hashes, func(hash string) bool { return strings.Trim(hash, hashListSeparator) != "" }) {
			// no hash (the server skips the empty parts of the list split on "|") matches no torrent: the server
			// would read an empty list as "no filter"
			list = []TorrentInfo{}
			return
		}
		// read as 32 bits ints by the server: a bigger value would be read as 0 (no limit, no offset)
		for name, value := range map[string]*int{"Limit": filters.Limit, "Offset": filters.Offset} {
			if value != nil {
				if err = checkInt32Parameter(name, int64(*value)); err != nil {
					err = fmt.Errorf("invalid filters: %w", err)
					return
				}
			}
		}
		preparedFilters = filters.getLowLevelRepr()
	}
	// build request
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces (category and tag names)
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "info", preparedFilters, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// execute request
	if err = c.requestExecute(req, &list, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// InfiniteETA is the ETA reported by the server when a torrent will never complete (stopped,
// no download speed, no share limit to reach while seeding, ...): 8640000 seconds (100 days).
const InfiniteETA = 8640000 * time.Second

// TorrentInfo contains the properties of a torrent, as listed by GetTorrentList.
// Timestamps the server reports as "never" or "unknown" (-1) are the zero time.Time (use IsZero()).
// Sizes the server reports as -1 while the metadata is missing are 0. Sizes are cunits.Bits, an unsigned
// type: subtracting a larger size wraps around to a huge value (e.g. Size - Downloaded, Downloaded counting
// the wasted and downloaded again data): read AmountLeft for the data left to download.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-list
type TorrentInfo struct {
	AddedOn      time.Time   `json:"-"`            // Time when the torrent was added to the client
	AmountLeft   cunits.Bits `json:"-"`            // Amount of data left to download
	AutoTMM      bool        `json:"auto_tmm"`     // Whether this torrent is managed by Automatic Torrent Management
	Availability float64     `json:"availability"` // Distributed copies of the pieces among the connected peers and the client (libtorrent distributed_copies, not a percentage), -1 once the torrent has all its pieces
	Category     string      `json:"category"`     // Category of the torrent
	// undocumented
	Comment      string      `json:"comment"` // Torrent comment
	Completed    cunits.Bits `json:"-"`       // Amount of transfer data completed
	CompletionOn time.Time   `json:"-"`       // Time when the torrent completed (zero if not completed yet)
	// undocumented
	ConnectionsCount int `json:"connections_count"` // Number of peer connections (qBittorrent ≥ 5.2)
	// undocumented
	ConnectionsLimit int    `json:"connections_limit"` // Maximum number of peer connections (qBittorrent ≥ 5.2)
	ContentPath      string `json:"content_path"`      // Absolute path of torrent content (root path for multifile torrents, absolute file path for singlefile torrents)
	// undocumented
	CreatedBy string `json:"created_by"` // Torrent creator (qBittorrent ≥ 5.2)
	// undocumented
	CreationDate time.Time `json:"-"` // Torrent creation date (qBittorrent ≥ 5.2, zero while the metadata is missing)
	// undocumented
	DownloadPath       string        `json:"download_path"` // Path where this torrent's data is stored while incomplete (empty if not used)
	DownloadSpeedLimit Speed         `json:"-"`             // Torrent download speed limit per second. UnlimitedSpeedLimit() if unlimited (the server sends 0, the wiki says -1).
	DownloadSpeed      Speed         `json:"-"`             // Torrent download speed per second
	Downloaded         cunits.Bits   `json:"-"`             // Amount of data downloaded
	DownloadedSession  cunits.Bits   `json:"-"`             // Amount of data downloaded this session
	ETA                time.Duration `json:"-"`             // Torrent ETA. InfiniteETA if the torrent will never complete.
	// undocumented
	Files                  []TorrentContent `json:"files,omitempty"` // Torrent content, as GetTorrentContents returns it without IsSeed (only with TorrentListFilters.IncludeFiles, qBittorrent ≥ 5.2; nil otherwise and while the metadata is missing)
	FirstLastPiecePriority bool             `json:"f_l_piece_prio"`  // True if first last piece are prioritized
	ForceStart             bool             `json:"force_start"`     // True if force start is enabled for this torrent
	// undocumented
	HasMetadata bool `json:"has_metadata"` // True once the torrent metadata is known (false for a magnet still fetching it)
	// undocumented
	HasTrackerWarning bool `json:"has_tracker_warning"` // True if a working tracker sent a message (only sent by sync/maindata, qBittorrent ≥ 5.2: always false in GetTorrentList)
	// undocumented
	HasTrackerError bool `json:"has_tracker_error"` // True if a tracker reported an error (only sent by sync/maindata, qBittorrent ≥ 5.2: always false in GetTorrentList)
	// undocumented
	HasOtherAnnounceError bool   `json:"has_other_announce_error"` // True if a tracker is not working or unreachable (only sent by sync/maindata, qBittorrent ≥ 5.2: always false in GetTorrentList)
	Hash                  string `json:"hash"`                     // Torrent hash (torrent ID: on a server built with libtorrent ≥ 2.0, the v2 info hash truncated to 40 characters for v2-only and hybrid torrents, the v1 info hash otherwise; see InfoHashes.TorrentID for libtorrent 1.2 and when it changes). Filled from the map key by MainData.Apply.
	// undocumented
	InfoHashV1 string `json:"infohash_v1"` // BitTorrent v1 info hash (empty for v2-only torrents)
	// undocumented
	InfoHashV2             string        `json:"infohash_v2"`    // BitTorrent v2 info hash (empty for v1-only torrents, and for every torrent on a server built with libtorrent 1.2)
	Private                bool          `json:"-"`              // True if torrent is from a private tracker. The server sends `private` (null, decoded as false, while metadata is missing); `is_private` and `isPrivate` are accepted as fallbacks.
	LastActivity           time.Time     `json:"-"`              // Last time when a chunk was downloaded/uploaded
	MagnetURI              *url.URL      `json:"-"`              // Magnet URI corresponding to this torrent (use .Query() to access values), nil if the server sends none
	MaxRatio               float64       `json:"max_ratio"`      // Effective maximum share ratio until torrent is stopped from seeding/uploading. NoRatioLimit if none.
	MaxSeedingTime         time.Duration `json:"-"`              // Effective maximum seeding time until torrent is stopped from seeding (minutes on the wire). NoSeedingTimeLimit if none.
	MaxInactiveSeedingTime time.Duration `json:"-"`              // Effective maximum inactive seeding time until torrent is stopped from seeding (minutes on the wire). NoSeedingTimeLimit if none.
	Name                   string        `json:"name"`           // Torrent name
	NumComplete            int           `json:"num_complete"`   // Number of seeds in the swarm
	NumIncomplete          int           `json:"num_incomplete"` // Number of leechers in the swarm
	NumLeeches             int           `json:"num_leechs"`     // Number of leechers connected to
	NumSeeds               int           `json:"num_seeds"`      // Number of seeds connected to
	// undocumented
	PieceSize cunits.Bits `json:"-"` // Torrent piece size (qBittorrent ≥ 5.2, 0 while the metadata is missing)
	// undocumented
	PiecesHave int `json:"pieces_have"` // Number of pieces owned (qBittorrent ≥ 5.2)
	// undocumented
	PiecesNum int `json:"pieces_num"` // Number of pieces of the torrent (qBittorrent ≥ 5.2, -1 while the metadata is missing)
	// undocumented
	Popularity float64       `json:"popularity"`  // Torrent popularity (ratio per month), not capped (unlike TorrentGenericProperties.Popularity)
	Priority   int           `json:"priority"`    // Torrent priority (queue position). 0 if queuing is disabled or torrent is in seed mode (the wiki says -1 but the server sends 0).
	Progress   float64       `json:"progress"`    // Torrent progress (percentage/100)
	Ratio      float64       `json:"ratio"`       // Torrent share ratio: capped at 9999 by qBittorrent 5.0, -1 from 9999 on with newer servers (9999 is also the ratio of a torrent that uploaded data, nothing downloaded nor held)
	RatioLimit float64       `json:"ratio_limit"` // Per-torrent configured share ratio limit. NoRatioLimit (-1) means no limit, GlobalRatioLimit (-2) means use global limit
	Reannounce time.Duration `json:"-"`           // Time until the next tracker reannounce
	// undocumented
	RootPath         string        `json:"root_path"` // Absolute path of the torrent root folder (empty for single file torrents and while the metadata is missing)
	SavePath         string        `json:"save_path"` // Path where this torrent's data is stored
	SeedingTime      time.Duration `json:"-"`         // Torrent elapsed time while complete
	SeedingTimeLimit time.Duration `json:"-"`         // Per-torrent configured seeding time limit (minutes on the wire). NoSeedingTimeLimit (-1 minute) means no limit, GlobalSeedingTimeLimit (-2 minutes) means use global limit
	// undocumented
	InactiveSeedingTimeLimit time.Duration `json:"-"`      // Per-torrent configured inactive seeding time limit (minutes on the wire). NoSeedingTimeLimit (-1 minute) means no limit, GlobalSeedingTimeLimit (-2 minutes) means use global limit
	SeenComplete             time.Time     `json:"-"`      // Time when this torrent was last seen complete (zero if never)
	SequentialDownload       bool          `json:"seq_dl"` // True if sequential download is enabled
	// undocumented
	ShareLimitAction ShareLimitAction `json:"share_limit_action"` // Action taken when a share limit is reached (qBittorrent ≥ 5.2, empty before)
	// undocumented
	ShareLimitsMode ShareLimitsMode `json:"share_limits_mode"` // How the share limits combine (qBittorrent ≥ 5.3, empty before)
	Size            cunits.Bits     `json:"-"`                 // Total size of files selected for download
	State           TorrentState    `json:"state"`             // Torrent state
	SuperSeeding    bool            `json:"super_seeding"`     // True if super seeding is enabled
	Tags            []string        `json:"-"`                 // Tag list of the torrent (comma-concatenated on the wire), nil if none
	TimeActive      time.Duration   `json:"-"`                 // Total active time
	TotalSize       cunits.Bits     `json:"-"`                 // Total size of all files in this torrent (including unselected ones, 0 while the metadata is missing)
	// undocumented
	TotalWasted cunits.Bits `json:"-"`       // Total data wasted for torrent (qBittorrent ≥ 5.2)
	Tracker     string      `json:"tracker"` // The first tracker with working status. Returns empty string if no tracker is working.
	// undocumented
	Trackers []TorrentTracker `json:"trackers,omitempty"` // Trackers of the torrent, as GetTorrentTrackers returns them without the DHT, PeX and LSD pseudo-entries (only with TorrentListFilters.IncludeTrackers, qBittorrent ≥ 5.1; nil otherwise)
	// undocumented
	TrackersCount    int         `json:"trackers_count"` // Number of trackers of the torrent
	UploadSpeedLimit Speed       `json:"-"`              // Torrent upload speed limit per second. UnlimitedSpeedLimit() if unlimited (the server sends 0, the wiki says -1).
	Uploaded         cunits.Bits `json:"-"`              // Amount of data uploaded
	UploadedSession  cunits.Bits `json:"-"`              // Amount of data uploaded this session
	UploadSpeed      Speed       `json:"-"`              // Torrent upload speed (per second)
}

// UnmarshalJSON decodes through TorrentInfoDelta, the single place where the torrent wire values are
// converted (shared with sync/maindata). Keys absent from data leave the zero value.
func (ti *TorrentInfo) UnmarshalJSON(data []byte) (err error) {
	var delta TorrentInfoDelta
	if err = json.Unmarshal(data, &delta); err != nil {
		return
	}
	*ti = TorrentInfo{}
	delta.ApplyTo(ti)
	return
}

// MarshalJSON encodes through TorrentInfoDelta (every key is written, a nil MagnetURI as an empty string).
func (ti TorrentInfo) MarshalJSON() ([]byte, error) {
	delta := ti.delta()
	if delta.MagnetURI == nil {
		delta.MagnetURI = &url.URL{}
	}
	return json.Marshal(delta)
}

// ShareLimits returns the share limits configured on the torrent (RatioLimit, SeedingTimeLimit,
// InactiveSeedingTimeLimit, ShareLimitAction and ShareLimitsMode) in the form SetTorrentShareLimits takes. A
// limit following the global setting is reported with its global sentinel (GlobalRatioLimit,
// GlobalSeedingTimeLimit, ShareLimitActionDefault, ShareLimitsModeDefault), which SetTorrentShareLimits treats
// as a nil field; Action and Mode are nil when the server does not send them (before qBittorrent 5.2 and 5.3).
func (ti TorrentInfo) ShareLimits() (limits ShareLimits) {
	limits = ShareLimits{
		RatioLimit:               Float64(ti.RatioLimit),
		SeedingTimeLimit:         Duration(ti.SeedingTimeLimit),
		InactiveSeedingTimeLimit: Duration(ti.InactiveSeedingTimeLimit),
	}
	if ti.ShareLimitAction != "" {
		limits.ShareLimitAction = ti.ShareLimitAction.Ptr()
	}
	if ti.ShareLimitsMode != "" {
		limits.ShareLimitsMode = ti.ShareLimitsMode.Ptr()
	}
	return
}

// TorrentState is the state of a torrent as reported by the server.
type TorrentState string

const (
	TorrentStateError                     TorrentState = "error"              // Some error occurred, applies to paused torrents
	TorrentStateMissingFiles              TorrentState = "missingFiles"       // Torrent data files is missing
	TorrentStateUploading                 TorrentState = "uploading"          // Torrent is being seeded and data is being transferred
	TorrentStateStoppedUploading          TorrentState = "stoppedUP"          // Torrent is stopped and has finished downloading
	TorrentStateQueuedUploading           TorrentState = "queuedUP"           // Queuing is enabled and torrent is queued for upload
	TorrentStateStalledUploading          TorrentState = "stalledUP"          // Torrent is being seeded, but no connection were made
	TorrentStateCheckingUploading         TorrentState = "checkingUP"         // Torrent has finished downloading and is being checked
	TorrentStateForcedUploading           TorrentState = "forcedUP"           // Torrent is forced to uploading and ignore queue limit
	TorrentStateDownloading               TorrentState = "downloading"        // Torrent is being downloaded and data is being transferred
	TorrentStateMetadataDownloading       TorrentState = "metaDL"             // Torrent has just started downloading and is fetching metadata
	TorrentStateForcedMetadataDownloading TorrentState = "forcedMetaDL"       // Same as TorrentStateMetadataDownloading, but torrent is forced to ignore queue limit
	TorrentStateStoppedDownloading        TorrentState = "stoppedDL"          // Torrent is stopped and has not finished downloading
	TorrentStateQueuedDownloading         TorrentState = "queuedDL"           // Queuing is enabled and torrent is queued for download
	TorrentStateStalledDownloading        TorrentState = "stalledDL"          // Torrent is being downloaded, but no connection were made
	TorrentStateCheckingDownloading       TorrentState = "checkingDL"         // Same as TorrentStateCheckingUploading, but torrent has NOT finished downloading
	TorrentStateForcedDownloading         TorrentState = "forcedDL"           // Torrent is forced to downloading to ignore queue limit
	TorrentStateCheckingResumeData        TorrentState = "checkingResumeData" // Checking resume data on qBt startup
	TorrentStateMoving                    TorrentState = "moving"             // Torrent is moving to another location
	TorrentStateUnknown                   TorrentState = "unknown"            // Unknown torrent state
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (ts TorrentState) Ptr() *TorrentState {
	return &ts
}

/*
	Generic properties
*/

// GetTorrentGenericProperties returns the generic properties of a torrent identified by its hash.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-generic-properties
func (c *Client) GetTorrentGenericProperties(ctx context.Context, hash string) (torrentProperties TorrentGenericProperties, err error) {
	// build request
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "properties", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// execute request
	if err = c.requestExecute(req, &torrentProperties, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// TorrentGenericProperties represents the generic properties of a torrent.
// Timestamps the server reports as "never" or "unknown" (-1) are the zero time.Time (use IsZero()).
// Sizes the server reports as -1 while the metadata is missing are 0.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-generic-properties
type TorrentGenericProperties struct {
	SavePath             string        `json:"save_path"`            // Torrent save path
	CreationDate         time.Time     `json:"-"`                    // Torrent creation date (zero while the metadata is missing)
	PieceSize            cunits.Bits   `json:"-"`                    // Torrent piece size (0 while the metadata is missing)
	Comment              string        `json:"comment"`              // Torrent comment
	TotalWasted          cunits.Bits   `json:"-"`                    // Total data wasted for torrent
	Uploaded             cunits.Bits   `json:"-"`                    // Total data uploaded for torrent (`total_uploaded`)
	UploadedSession      cunits.Bits   `json:"-"`                    // Total data uploaded this session (`total_uploaded_session`)
	Downloaded           cunits.Bits   `json:"-"`                    // Total data downloaded for torrent (`total_downloaded`)
	DownloadedSession    cunits.Bits   `json:"-"`                    // Total data downloaded this session (`total_downloaded_session`)
	UploadSpeedLimit     Speed         `json:"-"`                    // Torrent upload speed limit (`up_limit`). UnlimitedSpeedLimit() if unlimited (-1 on the wire).
	DownloadSpeedLimit   Speed         `json:"-"`                    // Torrent download speed limit (`dl_limit`). UnlimitedSpeedLimit() if unlimited (-1 on the wire).
	TimeActive           time.Duration `json:"-"`                    // Total active time (`time_elapsed`)
	SeedingTime          time.Duration `json:"-"`                    // Torrent elapsed time while complete
	ConnectionsCount     int           `json:"nb_connections"`       // Torrent connection count
	ConnectionsLimit     int           `json:"nb_connections_limit"` // Torrent connection count limit
	Ratio                float64       `json:"share_ratio"`          // Torrent share ratio: capped at 9999 by qBittorrent 5.0, -1 from 9999 on with newer servers (9999 is also the ratio of a torrent that uploaded data, nothing downloaded nor held)
	AddedOn              time.Time     `json:"-"`                    // When this torrent was added (`addition_date`)
	CompletionOn         time.Time     `json:"-"`                    // Torrent completion date (`completion_date`, zero if not completed yet)
	CreatedBy            string        `json:"created_by"`           // Torrent creator
	DownloadSpeedAverage Speed         `json:"-"`                    // Torrent average download speed (0 while it cannot be computed yet, -1 on the wire)
	DownloadSpeed        Speed         `json:"-"`                    // Torrent download speed
	ETA                  time.Duration `json:"-"`                    // Torrent ETA. InfiniteETA if the torrent will never complete.
	SeenComplete         time.Time     `json:"-"`                    // Last seen complete date (`last_seen`, zero if never)
	NumLeeches           int           `json:"peers"`                // Number of leechers connected to (the wiki says peers; the server counts the leechers)
	NumIncomplete        int           `json:"peers_total"`          // Number of leechers in the swarm
	PiecesHave           int           `json:"pieces_have"`          // Number of pieces owned
	PiecesNum            int           `json:"pieces_num"`           // Number of pieces of the torrent (-1 while the metadata is missing)
	Reannounce           time.Duration `json:"-"`                    // Duration until the next announce
	NumSeeds             int           `json:"seeds"`                // Number of seeds connected to
	NumComplete          int           `json:"seeds_total"`          // Number of seeds in the swarm (`seeds_total`)
	TotalSize            cunits.Bits   `json:"-"`                    // Torrent total size (0 while the metadata is missing)
	UploadSpeedAverage   Speed         `json:"-"`                    // Torrent average upload speed (0 while it cannot be computed yet, -1 on the wire)
	UploadSpeed          Speed         `json:"-"`                    // Torrent upload speed
	Private              bool          `json:"-"`                    // True if torrent is from a private tracker. The server sends `private` (null while metadata is missing) and the deprecated `is_private`; `isPrivate` (documented) is also accepted.
	// undocumented
	Availability float64 `json:"availability"` // Distributed copies of the pieces among the connected peers and the client (libtorrent distributed_copies, not a percentage; qBittorrent ≥ 5.2), -1 once the torrent has all its pieces
	// undocumented
	DownloadPath string `json:"download_path"` // Path where the torrent data is stored while incomplete (empty if not used)
	// undocumented
	HasMetadata bool `json:"has_metadata"` // True once the torrent metadata is known
	// undocumented
	Hash string `json:"hash"` // Torrent hash (torrent ID, see InfoHashes.TorrentID)
	// undocumented
	InfoHashV1 string `json:"infohash_v1"` // BitTorrent v1 info hash (empty for v2-only torrents)
	// undocumented
	InfoHashV2 string `json:"infohash_v2"` // BitTorrent v2 info hash (empty for v1-only torrents, and for every torrent on a server built with libtorrent 1.2)
	// undocumented
	Name string `json:"name"` // Torrent name
	// undocumented
	Popularity float64 `json:"popularity"` // Torrent popularity (ratio per month): -1 above 9999 on qBittorrent 5.0, from 9999 on with newer servers
	// undocumented
	Progress float64 `json:"progress"` // Torrent progress (percentage/100, qBittorrent ≥ 5.1)
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentGenericProperties (units, timestamps, sentinel values).
func (tgp *TorrentGenericProperties) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentGenericProperties
	tmp := struct {
		*mask
		// Custom unmarshaling
		CreationDate           int64 `json:"creation_date"`            // Torrent creation date (Unix timestamp), -1 while the metadata is missing
		PieceSize              int64 `json:"piece_size"`               // Torrent piece size (bytes), -1 while the metadata is missing
		TotalWasted            int64 `json:"total_wasted"`             // Total data wasted for torrent (bytes)
		TotalUploaded          int64 `json:"total_uploaded"`           // Total data uploaded for torrent (bytes)
		TotalUploadedSession   int64 `json:"total_uploaded_session"`   // Total data uploaded this session (bytes)
		TotalDownloaded        int64 `json:"total_downloaded"`         // Total data downloaded for torrent (bytes)
		TotalDownloadedSession int64 `json:"total_downloaded_session"` // Total data downloaded this session (bytes)
		UploadLimit            int64 `json:"up_limit"`                 // Torrent upload limit (bytes/s), -1 if unlimited
		DownloadLimit          int64 `json:"dl_limit"`                 // Torrent download limit (bytes/s), -1 if unlimited
		TimeElapsed            int64 `json:"time_elapsed"`             // Torrent elapsed time (seconds)
		SeedingTime            int64 `json:"seeding_time"`             // Torrent elapsed time while complete (seconds)
		AdditionDate           int64 `json:"addition_date"`            // When this torrent was added (unix timestamp)
		CompletionDate         int64 `json:"completion_date"`          // Torrent completion date (unix timestamp), -1 if not completed
		DownloadSpeedAverage   int64 `json:"dl_speed_avg"`             // Torrent average download speed (bytes/second), -1 if not computable yet
		DownloadSpeed          int64 `json:"dl_speed"`                 // Torrent download speed (bytes/second)
		ETA                    int64 `json:"eta"`                      // Torrent ETA (seconds), 8640000 if infinite
		LastSeen               int64 `json:"last_seen"`                // Last seen complete date (unix timestamp), -1 if never
		Reannounce             int64 `json:"reannounce"`               // Number of seconds until the next announce
		TotalSize              int64 `json:"total_size"`               // Torrent total size (bytes), -1 while the metadata is missing
		UploadSpeedAverage     int64 `json:"up_speed_avg"`             // Torrent average upload speed (bytes/second), -1 if not computable yet
		UploadSpeed            int64 `json:"up_speed"`                 // Torrent upload speed (bytes/second)
		// `private` is preferred (null when metadata is missing), `is_private` (deprecated) and `isPrivate` (documented) are fallbacks.
		PrivateKey     *bool `json:"private"`
		IsPrivateDoc   bool  `json:"isPrivate"`
		IsPrivateSnake bool  `json:"is_private"`
	}{
		mask: (*mask)(tgp),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	if tmp.PrivateKey != nil {
		tgp.Private = *tmp.PrivateKey
	} else {
		tgp.Private = tmp.IsPrivateDoc || tmp.IsPrivateSnake
	}
	tgp.CreationDate = timeFromUnix(tmp.CreationDate)
	tgp.PieceSize = bitsFromBytes(tmp.PieceSize)
	tgp.TotalWasted = bitsFromBytes(tmp.TotalWasted)
	tgp.Uploaded = bitsFromBytes(tmp.TotalUploaded)
	tgp.UploadedSession = bitsFromBytes(tmp.TotalUploadedSession)
	tgp.Downloaded = bitsFromBytes(tmp.TotalDownloaded)
	tgp.DownloadedSession = bitsFromBytes(tmp.TotalDownloadedSession)
	tgp.UploadSpeedLimit = speedFromLimit(tmp.UploadLimit)
	tgp.DownloadSpeedLimit = speedFromLimit(tmp.DownloadLimit)
	tgp.TimeActive = time.Duration(tmp.TimeElapsed) * time.Second
	tgp.SeedingTime = time.Duration(tmp.SeedingTime) * time.Second
	tgp.AddedOn = timeFromUnix(tmp.AdditionDate)
	tgp.CompletionOn = timeFromUnix(tmp.CompletionDate)
	tgp.DownloadSpeedAverage = speedFromRate(tmp.DownloadSpeedAverage)
	tgp.DownloadSpeed = speedFromRate(tmp.DownloadSpeed)
	tgp.ETA = time.Duration(tmp.ETA) * time.Second
	tgp.SeenComplete = timeFromUnix(tmp.LastSeen)
	tgp.Reannounce = time.Duration(tmp.Reannounce) * time.Second
	tgp.TotalSize = bitsFromBytes(tmp.TotalSize)
	tgp.UploadSpeedAverage = speedFromRate(tmp.UploadSpeedAverage)
	tgp.UploadSpeed = speedFromRate(tmp.UploadSpeed)
	return
}

// MarshalJSON encodes TorrentGenericProperties back into the server wire format (the reverse of UnmarshalJSON).
func (tgp TorrentGenericProperties) MarshalJSON() ([]byte, error) {
	type mask TorrentGenericProperties
	tmp := struct {
		mask
		// Custom marshaling
		CreationDate           int64 `json:"creation_date"`            // Torrent creation date (Unix timestamp), -1 while the metadata is missing
		PieceSize              int64 `json:"piece_size"`               // Torrent piece size (bytes)
		TotalWasted            int64 `json:"total_wasted"`             // Total data wasted for torrent (bytes)
		TotalUploaded          int64 `json:"total_uploaded"`           // Total data uploaded for torrent (bytes)
		TotalUploadedSession   int64 `json:"total_uploaded_session"`   // Total data uploaded this session (bytes)
		TotalDownloaded        int64 `json:"total_downloaded"`         // Total data downloaded for torrent (bytes)
		TotalDownloadedSession int64 `json:"total_downloaded_session"` // Total data downloaded this session (bytes)
		UploadLimit            int64 `json:"up_limit"`                 // Torrent upload limit (bytes/s), -1 if unlimited
		DownloadLimit          int64 `json:"dl_limit"`                 // Torrent download limit (bytes/s), -1 if unlimited
		TimeElapsed            int64 `json:"time_elapsed"`             // Torrent elapsed time (seconds)
		SeedingTime            int64 `json:"seeding_time"`             // Torrent elapsed time while complete (seconds)
		AdditionDate           int64 `json:"addition_date"`            // When this torrent was added (unix timestamp)
		CompletionDate         int64 `json:"completion_date"`          // Torrent completion date (unix timestamp), -1 if not completed
		DownloadSpeedAverage   int64 `json:"dl_speed_avg"`             // Torrent average download speed (bytes/second)
		DownloadSpeed          int64 `json:"dl_speed"`                 // Torrent download speed (bytes/second)
		ETA                    int64 `json:"eta"`                      // Torrent ETA (seconds), 8640000 if infinite
		LastSeen               int64 `json:"last_seen"`                // Last seen complete date (unix timestamp), -1 if never
		Reannounce             int64 `json:"reannounce"`               // Number of seconds until the next announce
		TotalSize              int64 `json:"total_size"`               // Torrent total size (bytes)
		UploadSpeedAverage     int64 `json:"up_speed_avg"`             // Torrent average upload speed (bytes/second)
		UploadSpeed            int64 `json:"up_speed"`                 // Torrent upload speed (bytes/second)
		// Marshal both `private` (qBittorrent v5+) and the deprecated `is_private` (as the server does).
		Private   bool `json:"private"`
		IsPrivate bool `json:"is_private"`
	}{
		mask:                   mask(tgp),
		Private:                tgp.Private,
		IsPrivate:              tgp.Private,
		CreationDate:           timeToUnix(tgp.CreationDate, timeNeverWireValue),
		PieceSize:              bitsToBytes(tgp.PieceSize),
		TotalWasted:            bitsToBytes(tgp.TotalWasted),
		TotalUploaded:          bitsToBytes(tgp.Uploaded),
		TotalUploadedSession:   bitsToBytes(tgp.UploadedSession),
		TotalDownloaded:        bitsToBytes(tgp.Downloaded),
		TotalDownloadedSession: bitsToBytes(tgp.DownloadedSession),
		UploadLimit:            speedToLimit(tgp.UploadSpeedLimit, -1),
		DownloadLimit:          speedToLimit(tgp.DownloadSpeedLimit, -1),
		TimeElapsed:            int64(tgp.TimeActive / time.Second),
		SeedingTime:            int64(tgp.SeedingTime / time.Second),
		AdditionDate:           timeToUnix(tgp.AddedOn, timeNeverWireValue),
		CompletionDate:         timeToUnix(tgp.CompletionOn, timeNeverWireValue),
		DownloadSpeedAverage:   speedToRate(tgp.DownloadSpeedAverage),
		DownloadSpeed:          speedToRate(tgp.DownloadSpeed),
		ETA:                    int64(tgp.ETA / time.Second),
		LastSeen:               timeToUnix(tgp.SeenComplete, timeNeverWireValue),
		Reannounce:             int64(tgp.Reannounce / time.Second),
		TotalSize:              bitsToBytes(tgp.TotalSize),
		UploadSpeedAverage:     speedToRate(tgp.UploadSpeedAverage),
		UploadSpeed:            speedToRate(tgp.UploadSpeed),
	}
	return json.Marshal(tmp)
}

/*
	torrent trackers
*/

// GetTorrentTrackers returns the trackers for a given torrent.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-trackers
func (c *Client) GetTorrentTrackers(ctx context.Context, hash string) (trackers []TorrentTracker, err error) {
	// build request
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "trackers", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// execute request
	if err = c.requestExecute(req, &trackers, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// Pseudo tracker entries the server lists first for every torrent (their URL is not a URL).
const (
	TorrentTrackerDHT = "** [DHT] **" // Peers found through DHT
	TorrentTrackerPeX = "** [PeX] **" // Peers found through Peer Exchange
	TorrentTrackerLSD = "** [LSD] **" // Peers found through Local Service Discovery
)

// TorrentTracker represents a single tracker for a torrent.
// Announce timestamps the server reports as unknown (0) are the zero time.Time (use IsZero()).
type TorrentTracker struct {
	URL           string               `json:"url"`            // Tracker URL, or one of the TorrentTrackerDHT, TorrentTrackerPeX, TorrentTrackerLSD pseudo-entries
	Status        TorrentTrackerStatus `json:"status"`         // Tracker status. See the TorrentTrackerStatus constants below for possible values.
	Tier          int                  `json:"tier"`           // Tracker priority tier. Lower tier trackers are tried before higher tiers. Tier numbers are valid when >= 0, < 0 is used as placeholder when tier does not exist for special entries (such as DHT).
	NumPeers      int                  `json:"num_peers"`      // Number of peers the tracker returned in its last announce reply, -1 until it answered (and once the torrent is stopped); 0 for the pseudo-entries
	NumSeeds      int                  `json:"num_seeds"`      // Number of seeds of the swarm reported by the tracker, -1 until it sent one (and once the torrent is stopped); for the pseudo-entries, the connected seeds found that way
	NumLeeches    int                  `json:"num_leeches"`    // Number of leeches of the swarm reported by the tracker, -1 until it sent one (and once the torrent is stopped); for the pseudo-entries, the connected leeches found that way
	NumDownloaded int                  `json:"num_downloaded"` // Number of completed downloads reported by the tracker, -1 until it sent one (and once the torrent is stopped); 0 for the pseudo-entries
	Message       string               `json:"msg"`            // Tracker message (there is no way of knowing what this message is - it's up to tracker admins)
	// undocumented
	Updating bool `json:"updating"` // True while an announce is in progress (qBittorrent ≥ 5.2, which no longer reports TorrentTrackerUpdating; absent for pseudo-entries)
	// undocumented
	NextAnnounce time.Time `json:"-"` // Time of the next announce (qBittorrent ≥ 5.2, zero if unknown)
	// undocumented
	MinAnnounce time.Time `json:"-"` // Earliest time a manual announce is allowed (qBittorrent ≥ 5.2, zero if unknown)
	// undocumented
	Endpoints []TorrentTrackerEndpoint `json:"endpoints,omitempty"` // Per endpoint (local listening address and BitTorrent protocol version) announce status (qBittorrent ≥ 5.2, absent for pseudo-entries)
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentTracker (units, timestamps, sentinel values).
func (tt *TorrentTracker) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentTracker
	tmp := struct {
		*mask
		// Custom unmarshaling
		NextAnnounce int64 `json:"next_announce"` // Time of the next announce (Unix Epoch), 0 if unknown
		MinAnnounce  int64 `json:"min_announce"`  // Earliest time of a manual announce (Unix Epoch), 0 if unknown
	}{
		mask: (*mask)(tt),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	tt.NextAnnounce = timeFromUnix(tmp.NextAnnounce)
	tt.MinAnnounce = timeFromUnix(tmp.MinAnnounce)
	return
}

// MarshalJSON encodes TorrentTracker back into the server wire format (the reverse of UnmarshalJSON).
func (tt TorrentTracker) MarshalJSON() ([]byte, error) {
	type mask TorrentTracker
	tmp := struct {
		mask
		// Custom marshaling
		NextAnnounce int64 `json:"next_announce"` // Time of the next announce (Unix Epoch), 0 if unknown
		MinAnnounce  int64 `json:"min_announce"`  // Earliest time of a manual announce (Unix Epoch), 0 if unknown
	}{
		mask:         mask(tt),
		NextAnnounce: timeToUnix(tt.NextAnnounce, 0),
		MinAnnounce:  timeToUnix(tt.MinAnnounce, 0),
	}
	return json.Marshal(tmp)
}

// TorrentTrackerEndpoint is the announce status of a tracker for one local endpoint (qBittorrent ≥ 5.2).
// Announce timestamps the server reports as unknown (0) are the zero time.Time (use IsZero()).
type TorrentTrackerEndpoint struct {
	Name              string               `json:"name"`           // Endpoint name (local listening address)
	Updating          bool                 `json:"updating"`       // True while an announce is in progress on this endpoint
	Status            TorrentTrackerStatus `json:"status"`         // Endpoint announce status
	Message           string               `json:"msg"`            // Tracker message for this endpoint
	BitTorrentVersion int                  `json:"bt_version"`     // BitTorrent protocol version used to announce (1 or 2)
	NumPeers          int                  `json:"num_peers"`      // Number of peers, as reported by the tracker (-1 if unknown)
	NumSeeds          int                  `json:"num_seeds"`      // Number of seeds, as reported by the tracker (-1 if unknown)
	NumLeeches        int                  `json:"num_leeches"`    // Number of leeches, as reported by the tracker (-1 if unknown)
	NumDownloaded     int                  `json:"num_downloaded"` // Number of completed downloads, as reported by the tracker (-1 if unknown)
	NextAnnounce      time.Time            `json:"-"`              // Time of the next announce (zero if unknown)
	MinAnnounce       time.Time            `json:"-"`              // Earliest time a manual announce is allowed (zero if unknown)
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentTrackerEndpoint (units, timestamps, sentinel values).
func (tte *TorrentTrackerEndpoint) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentTrackerEndpoint
	tmp := struct {
		*mask
		// Custom unmarshaling
		NextAnnounce int64 `json:"next_announce"` // Time of the next announce (Unix Epoch), 0 if unknown
		MinAnnounce  int64 `json:"min_announce"`  // Earliest time of a manual announce (Unix Epoch), 0 if unknown
	}{
		mask: (*mask)(tte),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	tte.NextAnnounce = timeFromUnix(tmp.NextAnnounce)
	tte.MinAnnounce = timeFromUnix(tmp.MinAnnounce)
	return
}

// MarshalJSON encodes TorrentTrackerEndpoint back into the server wire format (the reverse of UnmarshalJSON).
func (tte TorrentTrackerEndpoint) MarshalJSON() ([]byte, error) {
	type mask TorrentTrackerEndpoint
	tmp := struct {
		mask
		// Custom marshaling
		NextAnnounce int64 `json:"next_announce"` // Time of the next announce (Unix Epoch), 0 if unknown
		MinAnnounce  int64 `json:"min_announce"`  // Earliest time of a manual announce (Unix Epoch), 0 if unknown
	}{
		mask:         mask(tte),
		NextAnnounce: timeToUnix(tte.NextAnnounce, 0),
		MinAnnounce:  timeToUnix(tte.MinAnnounce, 0),
	}
	return json.Marshal(tmp)
}

// TorrentTrackerStatus represents the status of a tracker
type TorrentTrackerStatus uint8

const (
	TorrentTrackerDisabled     TorrentTrackerStatus = 0 // Tracker is disabled (used for DHT, PeX, and LSD: when the feature is off or the torrent private, TorrentTrackerWorking otherwise)
	TorrentTrackerNotContacted TorrentTrackerStatus = 1 // Tracker has not been contacted yet
	TorrentTrackerWorking      TorrentTrackerStatus = 2 // Tracker has been contacted and is working
	TorrentTrackerUpdating     TorrentTrackerStatus = 3 // Tracker is updating (only sent by qBittorrent < 5.2, newer servers use TorrentTracker.Updating)
	TorrentTrackerNotWorking   TorrentTrackerStatus = 4 // Tracker has been contacted, but it is not working (or doesn't send proper replies)
	TorrentTrackerError        TorrentTrackerStatus = 5 // Tracker error (qBittorrent ≥ 5.2, reported as TorrentTrackerNotWorking before)
	TorrentTrackerUnreachable  TorrentTrackerStatus = 6 // Unreachable (qBittorrent ≥ 5.2, reported as TorrentTrackerNotWorking before)
)

// String returns a human readable description of the value.
func (tts TorrentTrackerStatus) String() string {
	switch tts {
	case TorrentTrackerDisabled:
		return "disabled"
	case TorrentTrackerNotContacted:
		return "not contacted"
	case TorrentTrackerWorking:
		return "working"
	case TorrentTrackerUpdating:
		return "updating"
	case TorrentTrackerNotWorking:
		return "not working"
	case TorrentTrackerError:
		return "tracker error"
	case TorrentTrackerUnreachable:
		return "unreachable"
	default:
		return unknownEnumString(int64(tts))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (tts TorrentTrackerStatus) Ptr() *TorrentTrackerStatus {
	return &tts
}

/*
	delete torrents
*/

// DeleteTorrents deletes one or more torrents (unknown hashes are ignored). With deleteFiles, the server then
// removes their content in the background as ApplicationPreferences.TorrentContentRemoveOption says: deleted
// (the default since qBittorrent 5.0.1) or moved to the trash (the default of 5.0.0). A failure (e.g. no
// usable trash, as in a container) is only logged by the server: the files stay in place.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#delete-torrents
func (c *Client) DeleteTorrents(ctx context.Context, hashes []string, deleteFiles bool) (err error) {
	// build request
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "delete", map[string]string{
		"hashes":      joinedHashes,
		"deleteFiles": strconv.FormatBool(deleteFiles),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// execute request
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	return
}

/*
	new torrents
*/

// ReadTorrentFiles reads the content of all files in the provided paths and returns a map of filename to content.
// The map is keyed by base name: two paths with the same base name (e.g. a/x.torrent and b/x.torrent) give an
// error instead of silently keeping only one of them.
// Helper function for AddNewTorrents().
func ReadTorrentFiles(paths []string) (content map[string][]byte, err error) {
	content = make(map[string][]byte, len(paths))
	pathOf := make(map[string]string, len(paths))
	for _, path := range paths {
		name := filepath.Base(path)
		if previous, duplicate := pathOf[name]; duplicate {
			content = nil
			err = fmt.Errorf("files %q and %q have the same name %q", previous, path, name)
			return
		}
		pathOf[name] = path
		var fileContent []byte
		if fileContent, err = os.ReadFile(path); err != nil {
			content = nil
			err = fmt.Errorf("reading file %q failed: %w", path, err)
			return
		}
		content[name] = fileContent
	}
	return
}

/*
	info hashes (helpers, computed locally)
*/

// Info hash forms (lengths in characters) and the magnet URI parameters carrying them.
const (
	infoHashV1HexLength    = 40 // SHA-1, hex
	infoHashV1Base32Length = 32 // SHA-1, base32 (accepted by the server for v1 hashes)
	infoHashV2HexLength    = 64 // SHA-256, hex
	magnetURIScheme        = "magnet"
	magnetURIPrefix        = "magnet:?"      // start of every magnet URI libtorrent parses (parse_magnet_uri)
	magnetV1Parameter      = "urn:btih:"     // xt value prefix of a v1 info hash
	magnetV2Prefix         = "urn:btmh:"     // xt value prefix of a multihash
	magnetV2Parameter      = "urn:btmh:1220" // xt value prefix of a v2 info hash: multihash SHA-256 (0x12), 32 bytes (0x20)
	magnetTopicKey         = "xt"
	bencodeMaxDepth        = 100 // nesting limit of the scanned bencoded values (the libtorrent default)
	torrentMetaVersionV2   = 2   // "meta version" of the BitTorrent v2 (and hybrid) info dictionaries
)

// InfoHashes are the info hashes of a torrent, as lower case hex strings: the form of the server
// (TorrentInfo.InfoHashV1 and InfoHashV2, the hashes of the sync states). A server built with libtorrent 1.2
// knows the v1 hash only.
type InfoHashes struct {
	V1 string // BitTorrent v1 info hash (SHA-1, 40 hex characters), empty for a v2-only torrent
	V2 string // BitTorrent v2 info hash (SHA-256, 64 hex characters), empty for a v1-only torrent
}

// TorrentID returns the hash a server built with libtorrent ≥ 2.0 (BuildInfo.LibTorrent) identifies the torrent
// with (TorrentInfo.Hash, the hashes the methods take) once it knows all its hashes: the v2 info hash truncated
// to 40 characters when there is one (v2-only and hybrid torrents), the v1 info hash otherwise. Two cases
// differ:
//   - A server built with libtorrent 1.2 knows no v2 hash: it lists a hybrid torrent under its v1 info hash
//     (InfoHashV2 empty) and refuses the v2-only torrents and magnet URIs. Use V1 there.
//   - A hybrid torrent added from its v1 info hash alone (a magnet URI without "urn:btmh:" topic, a bare v1
//     hash) is listed under its v1 hash until the server receives its metadata, then under its truncated v2
//     hash: the v1 hash no longer finds it (404 HTTPError), and AddNewTorrentsResult.AddedTorrentIDs, computed
//     from the source, goes stale. Once HasMetadata is true, find it again by its InfoHashV1 among the torrents
//     listed without hash filter (TorrentListFilters.Hashes compares the IDs, not the v1 hashes).
func (ih InfoHashes) TorrentID() string {
	if len(ih.V2) >= infoHashV1HexLength {
		return ih.V2[:infoHashV1HexLength]
	}
	return ih.V1
}

// isHexString reports whether s is made of length hex digits (either case).
func isHexString(s string, length int) bool {
	_, err := hex.DecodeString(s)
	return len(s) == length && err == nil
}

// isBase32InfoHash reports whether s is a v1 info hash in its base32 form, as the server checks it: 32
// characters among A-Z (either case) and 2-7.
func isBase32InfoHash(s string) bool {
	return len(s) == infoHashV1Base32Length && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '2' && r <= '7')
	})
}

// MagnetURIFromInfoHash returns the magnet URI the server builds from a bare info hash (TorrentDescriptor::parse):
// "magnet:?xt=urn:btmh:1220<hash>" for a v2 info hash (64 hex characters), "magnet:?xt=urn:btih:<hash>" for a
// v1 info hash (40 hex characters, or the 32 characters of its base32 form), the hash written as given. Pass
// it to AddNewTorrents to add a torrent by its info hash: the server then fetches the metadata from the peers.
func MagnetURIFromInfoHash(hash string) (magnet *url.URL, err error) {
	switch {
	case isHexString(hash, infoHashV2HexLength):
		magnet = &url.URL{Scheme: magnetURIScheme, RawQuery: magnetTopicKey + "=" + magnetV2Parameter + hash}
	case isHexString(hash, infoHashV1HexLength), isBase32InfoHash(hash):
		magnet = &url.URL{Scheme: magnetURIScheme, RawQuery: magnetTopicKey + "=" + magnetV1Parameter + hash}
	default:
		err = fmt.Errorf("%q is not an info hash (40 or 64 hex characters, or 32 base32 characters)", hash)
	}
	return
}

// MagnetURIInfoHashes returns the info hashes of a magnet URI as libtorrent reads them (parse_magnet_uri) from
// the text the server receives (magnet.String(), which must start with "magnet:?"): the parameters named "xt"
// (in any case, with an optional ".<digits>" suffix, e.g. "xt.1"), percent-decoded when they hold a "%",
// valued "urn:btih:" followed by a v1 info hash (40 hex characters, or 32 base32 characters, where libtorrent
// also reads "1" as "I") or "urn:btmh:1220" followed by a v2 info hash (64 hex characters). A "urn:btmh:" value
// of another hash function than SHA-256 (1220) is an error, as libtorrent 2 refuses the whole URI; the other
// topics are ignored. A magnet URI without an info hash, or with two different hashes of the same version
// (libtorrent keeps the last one), gives an error.
//
// A server built with libtorrent 1.2 ignores the "urn:btmh:" topics: it knows the v1 hash only (see
// InfoHashes.TorrentID), and refuses a magnet URI holding a v2 hash alone.
func MagnetURIInfoHashes(magnet *url.URL) (hashes InfoHashes, err error) {
	if magnet == nil {
		err = errors.New("not a magnet URI")
		return
	}
	topics, isMagnet := magnetTopics(magnet.String())
	if !isMagnet {
		err = fmt.Errorf("not a magnet URI (it must start with %q)", magnetURIPrefix)
		return
	}
	for _, topic := range topics {
		var v1, v2 string
		if v1, v2, err = decodeMagnetTopic(topic); err != nil {
			return
		}
		if (v1 != "" && hashes.V1 != "" && v1 != hashes.V1) || (v2 != "" && hashes.V2 != "" && v2 != hashes.V2) {
			err = errors.New("the magnet URI holds two different info hashes of the same version")
			return
		}
		hashes.V1, hashes.V2 = cmp.Or(v1, hashes.V1), cmp.Or(v2, hashes.V2)
	}
	if hashes.V1 == "" && hashes.V2 == "" {
		err = errors.New("the magnet URI holds no info hash (xt=urn:btih: or xt=urn:btmh:1220)")
	}
	return
}

// magnetTopics returns the raw values of the "xt" parameters of a magnet URI (the text sent to the server),
// split as libtorrent does (parse_magnet_uri): the name up to the next "=" and the value up to the next "&"
// (the fragment, if any, is part of the last value), a name matching "xt" in any case once its ".<digits>"
// suffix is stripped. isMagnet is false when the text does not start with "magnet:?" in lower case (libtorrent
// refuses the URI otherwise; url.Parse writes the scheme in lower case).
func magnetTopics(magnet string) (topics []string, isMagnet bool) {
	if !strings.HasPrefix(magnet, magnetURIPrefix) {
		return
	}
	isMagnet = true
	for rest := magnet[len(magnetURIPrefix):]; rest != ""; {
		var name, value string
		name, rest, _ = strings.Cut(rest, "=")
		value, rest, _ = strings.Cut(rest, "&")
		if base, number, found := strings.Cut(name, "."); found && !strings.ContainsFunc(number, func(r rune) bool { return r < '0' || r > '9' }) {
			name = base
		}
		if strings.EqualFold(name, magnetTopicKey) {
			topics = append(topics, value)
		}
	}
	return
}

// decodeMagnetTopic returns the info hash of an "xt" value of a magnet URI as libtorrent reads it (lower case
// hex), v1 or v2, none for another kind of topic.
func decodeMagnetTopic(topic string) (v1, v2 string, err error) {
	if strings.Contains(topic, "%") { // libtorrent decodes the escapes (and "+") only then
		if topic, err = url.QueryUnescape(topic); err != nil {
			err = fmt.Errorf("invalid escape in the topic %q: %w", topic, err)
			return
		}
	}
	switch {
	case strings.HasPrefix(topic, magnetV1Parameter):
		v1, err = decodeV1InfoHash(topic[len(magnetV1Parameter):])
	case strings.HasPrefix(topic, magnetV2Prefix):
		multihash := topic[len(magnetV2Prefix):]
		if !strings.HasPrefix(multihash, magnetV2Parameter[len(magnetV2Prefix):]) {
			err = fmt.Errorf("invalid v2 info hash %q: not a SHA-256 multihash (1220 prefix), refused by libtorrent 2", multihash)
			return
		}
		if v2 = multihash[len(magnetV2Parameter)-len(magnetV2Prefix):]; !isHexString(v2, infoHashV2HexLength) {
			err = fmt.Errorf("invalid v2 info hash %q (64 hex characters expected)", v2)
			return
		}
		v2 = strings.ToLower(v2)
	}
	return
}

// decodeV1InfoHash returns a v1 info hash given in hex or base32 as lower case hex, as libtorrent reads it: 40
// hex characters, or 32 characters of base32 (see base32DecodeLikeLibtorrent) decoding to 20 bytes.
func decodeV1InfoHash(hash string) (decoded string, err error) {
	switch {
	case isHexString(hash, infoHashV1HexLength):
		decoded = strings.ToLower(hash)
	case len(hash) == infoHashV1Base32Length:
		raw := base32DecodeLikeLibtorrent(hash)
		if len(raw) != sha1.Size {
			err = fmt.Errorf("invalid base32 v1 info hash %q (%d bytes decoded, %d expected)", hash, len(raw), sha1.Size)
			return
		}
		decoded = hex.EncodeToString(raw)
	default:
		err = fmt.Errorf("invalid v1 info hash %q (40 hex characters or 32 base32 characters expected)", hash)
	}
	return
}

// base32DecodeLikeLibtorrent decodes base32 as libtorrent does (escape_string.cpp base32decode, the same in 1.2
// and 2.x): by blocks of 8 characters, letters in either case, "1" read as "I", "=" read as a zero that cuts the
// output of its block (when it is not the first character of the block); nil for any other character.
func base32DecodeLikeLibtorrent(s string) (decoded []byte) {
	outputLengths := [9]int{5, 1, 1, 2, 2, 3, 4, 4, 5} // bytes out of a block, by the position of its first "="
	decoded = []byte{}
	for start := 0; start < len(s); start += 8 {
		block := s[start:min(start+8, len(s))]
		var in [8]byte
		padStart := 0
		if len(block) < 8 {
			padStart = len(block)
		}
		for index := range len(block) {
			char := block[index]
			if char >= 'a' && char <= 'z' {
				char -= 'a' - 'A'
			}
			switch {
			case char >= 'A' && char <= 'Z':
				in[index] = char - 'A'
			case char >= '2' && char <= '7':
				in[index] = char - '2' + 26
			case char == '=':
				if padStart == 0 {
					padStart = index
				}
			case char == '1':
				in[index] = 'I' - 'A'
			default:
				return nil
			}
		}
		out := [5]byte{
			in[0]<<3 | in[1]>>2,
			(in[1]&0x3)<<6 | in[2]<<1 | (in[3]&0x10)>>4,
			(in[3]&0x0f)<<4 | (in[4]&0x1e)>>1,
			(in[4]&0x01)<<7 | (in[5]&0x1f)<<2 | (in[6]&0x18)>>3,
			(in[6]&0x07)<<5 | in[7],
		}
		decoded = append(decoded, out[:outputLengths[padStart]]...)
	}
	return
}

// TorrentFileInfoHashes returns the info hashes of a .torrent file (e.g. read by ReadTorrentFiles), computed
// locally as libtorrent does from the raw bencoded info dictionary: the v2 info hash (SHA-256) of the v2 and
// hybrid torrents ("meta version" 2), and the v1 info hash (SHA-1) of every torrent but the v2-only ones (a
// v2 info dictionary without the v1 "files" list nor "length"). Only the bencoding up to the info dictionary
// is checked, not its content: the server may still refuse the file.
func TorrentFileInfoHashes(data []byte) (hashes InfoHashes, err error) {
	info, err := torrentInfoDictionary(data)
	if err != nil {
		return
	}
	var (
		metaVersion       int64
		hasFiles, hasSize bool
	)
	if err = bencodeDictionary(info, func(key string, value []byte) {
		switch key {
		case "meta version": // an integer, anything else is ignored (version 1)
			if len(value) > 2 && value[0] == 'i' {
				metaVersion, _ = strconv.ParseInt(string(value[1:len(value)-1]), 10, 64)
			}
		case "files":
			hasFiles = value[0] == 'l'
		case "length":
			hasSize = true
		}
	}); err != nil {
		err = fmt.Errorf("decoding the info dictionary failed: %w", err)
		return
	}
	if metaVersion > torrentMetaVersionV2 {
		err = fmt.Errorf("unsupported meta version %d", metaVersion)
		return
	}
	if metaVersion == torrentMetaVersionV2 {
		v2 := sha256.Sum256(info)
		hashes.V2 = hex.EncodeToString(v2[:])
		if !hasFiles && !hasSize {
			return // v2-only
		}
	}
	v1 := sha1.Sum(info)
	hashes.V1 = hex.EncodeToString(v1[:])
	return
}

// torrentInfoDictionary returns the raw info dictionary of a .torrent file: the bencoded dictionary starting
// data must be valid up to its end and hold an "info" key (the first one), itself a valid dictionary.
func torrentInfoDictionary(data []byte) (info []byte, err error) {
	if err = bencodeDictionary(data, func(key string, value []byte) {
		if key == "info" && info == nil {
			info = value
		}
	}); err != nil {
		err = fmt.Errorf("decoding the torrent file failed: %w", err)
		return
	}
	if info == nil {
		err = errors.New("the torrent file has no info dictionary")
		return
	}
	if info[0] != 'd' {
		err = errors.New("the info value of the torrent file is not a dictionary")
	}
	return
}

// bencodeDictionary calls entry with the key and the raw value of every entry of the bencoded dictionary
// starting data (what follows it is ignored).
func bencodeDictionary(data []byte, entry func(key string, value []byte)) (err error) {
	if len(data) == 0 || data[0] != 'd' {
		err = errors.New("not a bencoded dictionary")
		return
	}
	for offset := 1; ; {
		if offset >= len(data) {
			err = errors.New("unexpected end of the dictionary")
			return
		}
		if data[offset] == 'e' {
			return
		}
		if data[offset] < '0' || data[offset] > '9' {
			err = fmt.Errorf("dictionary key at offset %d is not a string", offset)
			return
		}
		var keyEnd, valueEnd int
		if keyEnd, err = bencodeValueEnd(data, offset, 1); err != nil {
			return
		}
		if valueEnd, err = bencodeValueEnd(data, keyEnd, 1); err != nil {
			return
		}
		key := data[offset:keyEnd]
		entry(string(key[bytes.IndexByte(key, ':')+1:]), data[keyEnd:valueEnd])
		offset = valueEnd
	}
}

// bencodeValueEnd returns the offset following the bencoded value starting at start: an integer
// (i<number>e), a string (<length>:<bytes>), a list (l<values>e) or a dictionary (d<string key><value>...e).
func bencodeValueEnd(data []byte, start, depth int) (end int, err error) {
	if start >= len(data) {
		err = errors.New("unexpected end of data")
		return
	}
	isDigit := func(offset int) bool { return offset < len(data) && data[offset] >= '0' && data[offset] <= '9' }
	switch kind := data[start]; {
	case kind == 'i':
		end = start + 1
		if end < len(data) && data[end] == '-' {
			end++
		}
		digits := end
		for isDigit(end) {
			end++
		}
		if end == digits || end >= len(data) || data[end] != 'e' {
			err = fmt.Errorf("invalid integer at offset %d", start)
			return
		}
		end++
	case isDigit(start):
		colon := start
		for isDigit(colon) {
			colon++
		}
		length, convErr := strconv.Atoi(string(data[start:colon]))
		if colon >= len(data) || data[colon] != ':' || convErr != nil || length > len(data)-colon-1 {
			err = fmt.Errorf("invalid string at offset %d", start)
			return
		}
		end = colon + 1 + length
	case kind == 'l' || kind == 'd':
		if depth >= bencodeMaxDepth {
			err = fmt.Errorf("values nested deeper than %d levels", bencodeMaxDepth)
			return
		}
		end = start + 1
		for {
			if end >= len(data) {
				err = fmt.Errorf("unexpected end of the list or dictionary at offset %d", start)
				return
			}
			if data[end] == 'e' {
				end++
				return
			}
			if kind == 'd' && !isDigit(end) {
				err = fmt.Errorf("dictionary key at offset %d is not a string", end)
				return
			}
			if end, err = bencodeValueEnd(data, end, depth+1); err != nil {
				return
			}
			if kind == 'd' { // the value of the key
				if end, err = bencodeValueEnd(data, end, depth+1); err != nil {
					return
				}
			}
		}
	default:
		err = fmt.Errorf("unexpected byte %q at offset %d", kind, start)
	}
	return
}

// AddNewTorrentsOptions holds options for adding new torrents. Every nil field is left to the server default.
type AddNewTorrentsOptions struct {
	SavePath                 *string           // Download folder (`savepath`)
	DownloadPath             *string           // Folder used while the torrent is incomplete (`downloadPath`)
	UseDownloadPath          *bool             // Whether DownloadPath (or the default incomplete folder) should be used (`useDownloadPath`)
	Category                 *string           // Category for the torrent, created if missing (a name with a "\n" is refused, see CreateCategory)
	Tags                     []string          // Tags for the torrent (a tag containing "," is refused: the server splits the list on it)
	SkipChecking             *bool             // Skip hash checking (sent as both `skip_checking`, read by qBittorrent < 5.3, and `seedMode`, read by qBittorrent ≥ 5.3)
	Stopped                  *bool             // Add torrents in the stopped state (`stopped`)
	AddToTopOfQueue          *bool             // Add torrents at the top of the queue (`addToTopOfQueue`)
	StopCondition            *StopCondition    // Condition that automatically stops the torrent (`stopCondition`)
	ContentLayout            *ContentLayout    // Filesystem structure of the content (`contentLayout`)
	Rename                   *string           // Rename torrent
	UploadSpeedLimit         *Speed            // Torrent upload speed limit (`upLimit`); UnlimitedSpeedLimit() or a zero Speed for no limit (sent as -1), at most 2147483647 bytes/s
	DownloadSpeedLimit       *Speed            // Torrent download speed limit (`dlLimit`); UnlimitedSpeedLimit() or a zero Speed for no limit (sent as -1), at most 2147483647 bytes/s
	RatioLimit               *float64          // Set torrent share ratio limit. NoRatioLimit and GlobalRatioLimit are accepted.
	SeedingTimeLimit         *time.Duration    // Set torrent seeding time limit (converted to whole minutes: below a minute is refused, 0 is reached at once). NoSeedingTimeLimit and GlobalSeedingTimeLimit are accepted.
	InactiveSeedingTimeLimit *time.Duration    // Set torrent inactive seeding time limit (converted to whole minutes: below a minute is refused, 0 is reached at once). NoSeedingTimeLimit and GlobalSeedingTimeLimit are accepted.
	ShareLimitAction         *ShareLimitAction // Action taken when a share limit is reached (`shareLimitAction`, read by every v5 server; TorrentInfo.ShareLimitAction only reports it on qBittorrent ≥ 5.2)
	ShareLimitsMode          *ShareLimitsMode  // How the share limits combine (`shareLimitsMode`, qBittorrent ≥ 5.3, ignored before)
	AutoTMM                  *bool             // Whether Automatic Torrent Management should be used
	SequentialDownload       *bool             // Enable sequential download
	FirstLastPiecePriority   *bool             // Prioritize download first last piece
	ForceStart               *bool             // Add torrents in the forced started state, ignoring the queue limits (`forced`, qBittorrent ≥ 5.1, ignored before)
	// undocumented
	FilePriorities []FilePriority // Priority of each file, in the file order of the metadata (`filePriorities`, qBittorrent ≥ 5.2, ignored before). Only for a single URL (no file) whose metadata the server already holds from FetchTorrentMetadata or ParseTorrentMetadata (see TorrentMetadata.MagnetURI); the length must match the number of files.
	// undocumented
	Downloader *string // Name of the search plugin that downloads the URLs (`downloader`, qBittorrent ≥ 5.2, ignored before; an unknown plugin is a 400 HTTPError)
	// undocumented
	SSLParameters *TorrentSSLParameters // SSL parameters of the torrents (`ssl_certificate`, `ssl_private_key`, `ssl_dh_params`), only used by SSL torrents
}

// AddNewTorrentsResult is the summary returned by qBittorrent ≥ 5.2 when adding torrents.
// Older servers only answer "Ok." (at least one torrent was added): the result then stays zero.
type AddNewTorrentsResult struct {
	SuccessCount    int      `json:"success_count"`     // Number of torrents added
	PendingCount    int      `json:"pending_count"`     // Number of torrents still being fetched (e.g. .torrent files behind http(s) URLs): their outcome is unknown yet
	FailureCount    int      `json:"failure_count"`     // Number of torrents that could not be added (e.g. already present)
	AddedTorrentIDs []string `json:"added_torrent_ids"` // IDs (hashes) of the added torrents, as computed from their sources (see InfoHashes.TorrentID for the ID a hybrid torrent added from its v1 hash gets later)
}

// ErrTorrentsNotAdded is returned by AddNewTorrents when the server added none of the torrents (e.g. they are
// all already present), on every qBittorrent v5 version: it wraps the 409 HTTPError of qBittorrent ≥ 5.2
// (reachable with errors.As) and reports the "Fails." answer of qBittorrent ≤ 5.1. Match it with errors.Is.
var ErrTorrentsNotAdded = errors.New("no torrent was added")

// AddNewTorrents adds new torrents. There must be at least one file content or URL: http(s) URLs of .torrent
// files and magnet URIs (build one from a bare info hash with MagnetURIFromInfoHash). Check the
// ReadTorrentFiles() helper for files content, and TorrentFileInfoHashes or MagnetURIInfoHashes for the hash
// the server will identify each torrent with. options can be nil.
// Each file must be a bencoded dictionary with an info dictionary, checked before any request (whatever its
// name: the server ignores the names). ErrTorrentsNotAdded is returned when nothing was added; a partial
// failure (e.g. some torrents already present) returns a nil error, exposed by result.FailureCount. result is
// only filled by qBittorrent ≥ 5.2 (older servers answer "Ok." and result stays zero). One case returns an
// error although torrents were added: a file the server cannot load (an invalid info dictionary, which the
// local check does not detect) makes it answer a 415 HTTPError after adding the URLs and the files it
// processed before that one. The server downloads the http(s) URLs after its answer: qBittorrent ≥ 5.2 counts
// them in result.PendingCount, older servers as added (a call adding only URLs succeeds once their downloads
// start); a download, or a downloaded file, that then fails is never reported (read the torrent list).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-new-torrent
func (c *Client) AddNewTorrents(ctx context.Context, files map[string][]byte, urls []*url.URL, options *AddNewTorrentsOptions) (result AddNewTorrentsResult, err error) {
	if len(files) == 0 && len(urls) == 0 {
		err = fmt.Errorf("no files or URLs provided")
		return
	}
	if options != nil && len(options.FilePriorities) > 0 && (len(files) != 0 || len(urls) != 1) {
		err = fmt.Errorf("FilePriorities requires a single URL and no file (got %d files and %d URLs)", len(files), len(urls))
		return
	}
	// build payload
	payload, contentType, err := torrentAddGeneratePayload(files, urls, options)
	if err != nil {
		err = fmt.Errorf("generating payload failed: %w", err)
		return
	}
	// build request
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "add", nil, &payload)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	req.Header.Set(contentTypeHeader, contentType)
	// execute request
	// the server response format varies across versions: qBittorrent < v5.2 answers
	// 200 with text/plain "Ok." or "Fails.", v5.2+ answers 200/202 with an application/json
	// summary or 409 when nothing could be added. Read the raw body to handle both.
	var body []byte
	if err = c.requestExecute(req, &body, true); err != nil {
		if conflict := (HTTPError{}); errors.As(err, &conflict) && conflict.StatusCode == http.StatusConflict {
			// the only 409 of torrents/add, named after the API method as the other request errors (and as the
			// "Fails." of older servers below: an outcome of the request, not a failure to execute it)
			err = fmt.Errorf("%s: %w: %w", apiMethod(req.URL), ErrTorrentsNotAdded, conflict)
			return
		}
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	switch trimmedBody := strings.TrimSpace(string(body)); trimmedBody {
	case torrentAddFailureResponse:
		err = fmt.Errorf("%s: %w (the server answered %q)", apiMethod(req.URL), ErrTorrentsNotAdded, torrentAddFailureResponse)
	case expectedSuccessResponse, "":
		// qBittorrent < v5.2: at least one torrent was added, no details available
	default:
		if err = json.Unmarshal(body, &result); err != nil {
			err = fmt.Errorf("decoding add summary %q failed: %w", trimmedBody, err)
		}
	}
	return
}

// quoteEscaper escapes a file name of a multipart form as the mime/multipart of the newer Go versions does
// (not Go 1.24): the quotes and backslashes, and the line breaks as percent-escapes (a raw CR or LF would end
// the part header, letting the file name inject headers or parts). The server also splits the
// Content-Disposition header on ";" (requestparser.cpp, every v5 version) and keys the files by name: a ";" is
// percent-escaped too (two names differing after it would collide, one file silently dropped), and so is "%",
// so that distinct names stay distinct.
var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "%0D", "\n", "%0A", ";", "%3B", "%", "%25")

func createBtFormFile(w *multipart.Writer, filename string) (io.Writer, error) {
	h := make(textproto.MIMEHeader, 2)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="torrents"; filename="%s"`, quoteEscaper.Replace(filename)))
	h.Set("Content-Type", "application/x-bittorrent")
	return w.CreatePart(h)
}

/*
	torrent web seeds
*/

// GetTorrentWebSeeds returns the list of web seeds for a torrent.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-web-seeds
func (c *Client) GetTorrentWebSeeds(ctx context.Context, hash string) (webSeeds []TorrentWebSeed, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "webseeds", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &webSeeds, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// TorrentWebSeed represents a single web seed for a torrent.
type TorrentWebSeed struct {
	URL *url.URL `json:"url"` // Web seed URL
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentWebSeed (units, timestamps, sentinel values).
func (tw *TorrentWebSeed) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentWebSeed
	tmp := struct {
		*mask
		URL string `json:"url"`
	}{
		mask: (*mask)(tw),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	tw.URL = nil // an empty url: no URL
	if tmp.URL == "" {
		return
	}
	// the server sends the URL "pretty decoded" (e.g. a raw space next to a %2B escape): escaping the characters
	// a URI cannot contain keeps the escapes, which url.Parse would otherwise drop
	if tw.URL, err = url.Parse(escapeURLInvalidCharacters(tmp.URL)); err != nil {
		err = fmt.Errorf("parsing web seed URL failed: %w", err)
		return
	}
	return
}

// MarshalJSON encodes TorrentWebSeed back into the server wire format (the reverse of UnmarshalJSON).
func (tw TorrentWebSeed) MarshalJSON() ([]byte, error) {
	type mask TorrentWebSeed
	tmp := struct {
		mask
		URL string `json:"url"`
	}{
		mask: mask(tw),
	}
	if tw.URL != nil {
		tmp.URL = tw.URL.String()
	}
	return json.Marshal(tmp)
}

/*
	torrent contents
*/

// GetTorrentContents returns the contents of a torrent.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-contents
func (c *Client) GetTorrentContents(ctx context.Context, hash string, indexes []int) (contents []TorrentContent, err error) {
	params := map[string]string{
		"hash": hash,
	}
	if len(indexes) > 0 {
		indexStrs := make([]string, len(indexes))
		for i, idx := range indexes {
			indexStrs[i] = strconv.Itoa(idx)
		}
		params["indexes"] = strings.Join(indexStrs, hashListSeparator)
	}
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "files", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &contents, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// TorrentContent represents a single file within a torrent.
type TorrentContent struct {
	Index        int          `json:"index"`        // File index
	Path         string       `json:"name"`         // File name (including relative path)
	Size         cunits.Bits  `json:"-"`            // File size
	Progress     float64      `json:"progress"`     // File progress (percentage/100)
	Priority     FilePriority `json:"priority"`     // File priority
	IsSeed       bool         `json:"is_seed"`      // True if the torrent (not this file) is finished, on one entry only: the file index 0 on qBittorrent ≤ 5.1, the first entry returned on ≥ 5.2; false on every other entry
	PieceRange   []int        `json:"piece_range"`  // First and last piece index (inclusive)
	Availability float64      `json:"availability"` // Fraction (0 to 1) of the pieces of the file held by at least one connected peer; -1 for every file once the torrent has all its pieces
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentContent (units, timestamps, sentinel values).
func (tc *TorrentContent) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentContent
	tmp := struct {
		*mask
		// Custom unmarshaling
		Size int64 `json:"size"` // File size (bytes)
	}{
		mask: (*mask)(tc),
	}
	// Unmarshall to tmp struct
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	// Adapt to golang types
	tc.Size = bitsFromBytes(tmp.Size)
	return
}

// MarshalJSON encodes TorrentContent back into the server wire format (the reverse of UnmarshalJSON).
func (tc TorrentContent) MarshalJSON() ([]byte, error) {
	type mask TorrentContent
	tmp := struct {
		mask
		// Custom marshaling
		Size int64 `json:"size"` // File size (bytes)
	}{
		mask: mask(tc),
		Size: bitsToBytes(tc.Size),
	}
	return json.Marshal(tmp)
}

// FilePriority is the download priority of a file within a torrent.
// The server never reports the "mixed" priority (-1) of its user interface for files: it only applies to folders.
type FilePriority int8

const (
	FilePriorityIgnored FilePriority = 0 // Do not download
	FilePriorityNormal  FilePriority = 1 // Normal priority
	FilePriorityHigh    FilePriority = 6 // High priority
	FilePriorityMaximum FilePriority = 7 // Maximal priority
)

// String returns a human readable description of the value.
func (fp FilePriority) String() string {
	switch fp {
	case FilePriorityIgnored:
		return "do not download"
	case FilePriorityNormal:
		return "normal"
	case FilePriorityHigh:
		return "high"
	case FilePriorityMaximum:
		return "maximal"
	default:
		return unknownEnumString(int64(fp))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (fp FilePriority) Ptr() *FilePriority {
	return &fp
}

// validate checks that fp is a priority the server accepts.
func (fp FilePriority) validate() (err error) {
	switch fp {
	case FilePriorityIgnored, FilePriorityNormal, FilePriorityHigh, FilePriorityMaximum:
	default:
		err = fmt.Errorf("file priority %d is not valid (allowed: %d, %d, %d, %d)", fp,
			FilePriorityIgnored, FilePriorityNormal, FilePriorityHigh, FilePriorityMaximum)
	}
	return
}

/*
	torrent pieces states
*/

// PieceState is the download state of a torrent piece. Its underlying type is int, not uint8: encoding/json
// would encode a []PieceState of uint8 as a base64 string instead of the array the server sends.
type PieceState int

const (
	PieceStateNotDownloaded PieceState = 0 // Not downloaded yet
	PieceStateDownloading   PieceState = 1 // Now downloading
	PieceStateDownloaded    PieceState = 2 // Already downloaded
)

// String returns a human readable description of the value.
func (ps PieceState) String() string {
	switch ps {
	case PieceStateNotDownloaded:
		return "not downloaded"
	case PieceStateDownloading:
		return "downloading"
	case PieceStateDownloaded:
		return "downloaded"
	default:
		return unknownEnumString(int64(ps))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (ps PieceState) Ptr() *PieceState {
	return &ps
}

// GetTorrentPiecesStates returns the state of every piece of a torrent, in piece order (empty while the
// metadata is missing).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-pieces-states
func (c *Client) GetTorrentPiecesStates(ctx context.Context, hash string) (states []PieceState, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "pieceStates", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &states, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	torrent pieces hashes
*/

// GetTorrentPiecesHashes returns the hashes of all pieces of a torrent.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-pieces-hashes
func (c *Client) GetTorrentPiecesHashes(ctx context.Context, hash string) (hashes []string, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "pieceHashes", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &hashes, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	pause torrents
*/

// StopTorrents stops (pauses) one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#pause-torrents
func (c *Client) StopTorrents(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "stop", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	resume torrents
*/

// StartTorrents starts (resumes) one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#resume-torrents
func (c *Client) StartTorrents(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "start", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	recheck torrents
*/

// RecheckTorrents rechecks one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#recheck-torrents
func (c *Client) RecheckTorrents(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "recheck", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	reannounce torrents
*/

// ReannounceTorrents reannounces one or more torrents. With a nil (or empty) trackerURLs, every tracker is
// announced to, and the DHT too on qBittorrent ≥ 5.2; otherwise only the listed trackers of each torrent are (`urls`,
// qBittorrent ≥ 5.2, not documented in the wiki: older servers ignore it and announce to every tracker;
// the WebAPI changelog names this parameter `trackers`, the server reads `urls`). The tracker URLs are the
// exact strings of GetTorrentTrackers (the library escapes them for the second decoding the server does). An
// empty tracker URL is refused: the server skips the empty ones, a list of them would announce to every tracker.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#reannounce-torrents
func (c *Client) ReannounceTorrents(ctx context.Context, hashes []string, trackerURLs []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	params := map[string]string{
		"hashes": joinedHashes,
	}
	if len(trackerURLs) > 0 {
		escaped := make([]string, len(trackerURLs))
		for index, trackerURL := range trackerURLs {
			if trackerURL == "" {
				err = fmt.Errorf("trackerURLs[%d] is empty (pass a nil list to announce to every tracker)", index)
				return
			}
			escaped[index] = escapeURLForDoubleDecoding(trackerURL)
		}
		params["urls"] = strings.Join(escaped, trackerURLListSeparator)
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "reannounce", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	increase torrent priority
*/

// IncreaseTorrentPriority increases the priority of one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#increase-torrent-priority
func (c *Client) IncreaseTorrentPriority(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "increasePrio", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	decrease torrent priority
*/

// DecreaseTorrentPriority decreases the priority of one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#decrease-torrent-priority
func (c *Client) DecreaseTorrentPriority(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "decreasePrio", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	maximal torrent priority
*/

// TopTorrentPriority sets the maximum priority for one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#maximal-torrent-priority
func (c *Client) TopTorrentPriority(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "topPrio", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	minimal torrent priority
*/

// BottomTorrentPriority sets the minimum priority for one or more torrents.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#minimal-torrent-priority
func (c *Client) BottomTorrentPriority(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "bottomPrio", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	toggle sequential download
*/

// ToggleTorrentSequentialDownload toggles sequential download for one or more torrents
// (torrents/toggleSequentialDownload).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#toggle-sequential-download
func (c *Client) ToggleTorrentSequentialDownload(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "toggleSequentialDownload", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	toggle first/last piece priority
*/

// ToggleTorrentFirstLastPiecePriority toggles the priority of the first and last pieces for one or more torrents
// (torrents/toggleFirstLastPiecePrio).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-firstlast-piece-priority
func (c *Client) ToggleTorrentFirstLastPiecePriority(ctx context.Context, hashes []string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "toggleFirstLastPiecePrio", map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set force start
*/

// SetTorrentForceStart enables (true) or disables (false) the force start of one or more torrents (forced
// torrents ignore the queueing limits) (torrents/setForceStart).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-force-start
func (c *Client) SetTorrentForceStart(ctx context.Context, hashes []string, enabled bool) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setForceStart", map[string]string{
		"hashes": joinedHashes,
		"value":  strconv.FormatBool(enabled),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set super seeding
*/

// SetTorrentSuperSeeding enables (true) or disables (false) super seeding for one or more torrents
// (torrents/setSuperSeeding).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-super-seeding
func (c *Client) SetTorrentSuperSeeding(ctx context.Context, hashes []string, enabled bool) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setSuperSeeding", map[string]string{
		"hashes": joinedHashes,
		"value":  strconv.FormatBool(enabled),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set automatic torrent management
*/

// SetTorrentAutoManagement enables (true) or disables (false) Automatic Torrent Management for one or more
// torrents (torrents/setAutoManagement).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-automatic-torrent-management
func (c *Client) SetTorrentAutoManagement(ctx context.Context, hashes []string, enabled bool) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setAutoManagement", map[string]string{
		"hashes": joinedHashes,
		"enable": strconv.FormatBool(enabled),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	add trackers
*/

// AddTorrentTrackers adds trackers to torrents, by tier: the URLs of tiers[i] get tier i (an empty tiers[i] only
// skips tier i), e.g. [][]string{{primary1, primary2}, {backup}}. A URL the torrent already has is ignored (its
// tier is unchanged, see EditTorrentTracker). Several hashes (or AllTorrents) require qBittorrent ≥ 5.2: older
// servers only accept a single hash (and answer a 404 HTTPError otherwise).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-trackers-to-torrent
func (c *Client) AddTorrentTrackers(ctx context.Context, hashes []string, tiers [][]string) (err error) {
	if len(hashes) == 0 {
		err = fmt.Errorf("no torrent hash provided")
		return
	}
	// one URL per line, each blank line moves to the next tier
	var lines []string
	urls := 0
	for tier, tierURLs := range tiers {
		if tier > 0 {
			lines = append(lines, "")
		}
		for _, trackerURL := range tierURLs {
			if strings.TrimSpace(trackerURL) == "" || strings.ContainsAny(trackerURL, "\r\n") {
				err = fmt.Errorf("invalid tracker URL %q in tier %d (empty or multi-line)", redactedURL(trackerURL), tier) // without its query (a passkey)
				return
			}
			lines = append(lines, trackerURL)
			urls++
		}
	}
	if urls == 0 {
		err = fmt.Errorf("no tracker URL provided")
		return
	}
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "addTrackers", map[string]string{
		"hash": joinedHashes,
		"urls": strings.Join(lines, trackerURLAddSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	edit trackers
*/

// TorrentTrackerEdit holds the changes EditTorrentTracker applies to a tracker. At least one field must be set.
type TorrentTrackerEdit struct {
	NewURL *string // New tracker URL (`newUrl`, required by qBittorrent < 5.2)
	// undocumented
	Tier *int // New tier of the tracker, from 0 to 255 (`tier`, qBittorrent ≥ 5.2, ignored before)
}

// maxTrackerTier is the highest tier the server accepts for a tracker.
const maxTrackerTier = 255

func (te TorrentTrackerEdit) validate() (err error) {
	if te.NewURL == nil && te.Tier == nil {
		err = fmt.Errorf("at least one of NewURL and Tier must be set")
		return
	}
	if te.Tier != nil && (*te.Tier < 0 || *te.Tier > maxTrackerTier) {
		err = fmt.Errorf("tier %d is out of range (0 to %d)", *te.Tier, maxTrackerTier)
	}
	return
}

// EditTorrentTracker changes the URL and/or the tier of the tracker trackerURL of a torrent (torrents/editTracker).
// The tracker URL is sent both as `origUrl` (qBittorrent < v5.2) and `url` (qBittorrent ≥ v5.2). The server
// compares the URLs as QUrl values (every tracker of the torrent equal to trackerURL is replaced, the
// replacements merged into one) and stores the new URL normalized by QUrl::toString (the percent-escapes
// of characters it can show are decoded, e.g. `my%20file` is stored as `my file`): read the trackers back for
// the exact stored URL. An unknown trackerURL gives a 409 HTTPError, a new URL the torrent already has too. A
// new URL equal to trackerURL (as QUrl values) changes nothing and succeeds, even for an unknown trackerURL
// (qBittorrent ≥ 5.2 still checks it exists when a Tier is given).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#edit-trackers
func (c *Client) EditTorrentTracker(ctx context.Context, hash string, trackerURL string, edit TorrentTrackerEdit) (err error) {
	if err = edit.validate(); err != nil {
		err = fmt.Errorf("invalid tracker edit: %w", err)
		return
	}
	params := map[string]string{
		"hash":    hash,
		"origUrl": trackerURL, // qBittorrent < v5.2
		"url":     trackerURL, // qBittorrent ≥ v5.2 (renamed from origUrl)
	}
	if edit.NewURL != nil {
		params["newUrl"] = *edit.NewURL
	}
	if edit.Tier != nil {
		params["tier"] = strconv.Itoa(*edit.Tier)
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "editTracker", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	remove trackers
*/

// RemoveTorrentTrackers removes trackers from torrents. AllTorrents requires qBittorrent ≥ 5.1 (sent as "*",
// which 5.1 reads as every torrent) and several hashes ≥ 5.2: older servers only accept a single hash (and
// answer a 404 HTTPError otherwise). There is no wildcard URL.
// The URLs are the exact strings of GetTorrentTrackers. qBittorrent ≥ 5.0.4 decodes the percent-escapes of
// the URLs a second time and qBittorrent 5.0.0 to 5.0.3 does not: the library escapes them for the former
// and, for a single torrent, sends again as is the URLs (with a percent-escape or a non ASCII character) the
// torrent still has afterwards (one more request to list its trackers). qBittorrent 5.0.0 to 5.0.3 cannot
// remove a URL containing "|", and the first, escaped, request also removes there a tracker of the torrent
// whose URL is that escaped text (e.g. `a%252Bb` when removing `a%2Bb`, `%C3%A9` when removing `é`).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#remove-trackers
func (c *Client) RemoveTorrentTrackers(ctx context.Context, hashes []string, trackerURLs []string) (err error) {
	if len(hashes) == 0 {
		err = fmt.Errorf("no torrent hash provided")
		return
	}
	escaped := make([]string, len(trackerURLs))
	var asIs []string // the URLs a server not decoding them (qBittorrent < 5.0.4) can still remove as is
	for index, trackerURL := range trackerURLs {
		if escaped[index] = escapeURLForDoubleDecoding(trackerURL); escaped[index] != trackerURL &&
			!strings.Contains(trackerURL, trackerURLListSeparator) {
			asIs = append(asIs, trackerURL)
		}
	}
	if err = c.removeTrackersRequest(ctx, hashes, escaped); err != nil {
		return
	}
	// several hashes need qBittorrent ≥ 5.2, which decodes the escapes: nothing more to do
	if len(asIs) == 0 || len(hashes) != 1 || hashes[0] == AllTorrents {
		return
	}
	trackers, err := c.GetTorrentTrackers(ctx, hashes[0])
	if err != nil {
		err = fmt.Errorf("listing the trackers left failed: %w", err)
		return
	}
	asIs = slices.DeleteFunc(asIs, func(trackerURL string) bool {
		return !slices.ContainsFunc(trackers, func(tracker TorrentTracker) bool { return tracker.URL == trackerURL })
	})
	if len(asIs) > 0 {
		err = c.removeTrackersRequest(ctx, hashes, asIs)
	}
	return
}

// removeTrackersAllTorrents is the hash of every torrent for torrents/removeTrackers: qBittorrent 5.1 reads "*"
// (not AllTorrents), and 5.2 maps it to AllTorrents.
const removeTrackersAllTorrents = "*"

// removeTrackersRequest sends torrents/removeTrackers with urls as they are given.
func (c *Client) removeTrackersRequest(ctx context.Context, hashes []string, urls []string) (err error) {
	hash, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	if hash == AllTorrents {
		hash = removeTrackersAllTorrents
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "removeTrackers", map[string]string{
		"hash": hash,
		"urls": strings.Join(urls, trackerURLListSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	add peers
*/

// AddTorrentPeersResult is the outcome of AddTorrentPeers for one torrent.
type AddTorrentPeersResult struct {
	Added  int `json:"added"`  // Number of peers the torrent accepted to connect to
	Failed int `json:"failed"` // Number of peers that were not added (invalid address or connection refused by the torrent)
}

// AddTorrentPeers adds peers to torrents and returns, for each torrent hash found, how many peers were added
// (torrents/addPeers). A peer is an IP literal and a port ("192.0.2.1:6881", "[2001:db8::1]:6881"): the server
// resolves no host name, an invalid peer counts as failed, and a list without any valid peer gives a 400
// HTTPError.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-peers
func (c *Client) AddTorrentPeers(ctx context.Context, hashes []string, peers []string) (results map[string]AddTorrentPeersResult, err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "addPeers", map[string]string{
		"hashes": joinedHashes,
		"peers":  strings.Join(peers, "|"),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &results, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	get torrent download limit
*/

// GetTorrentDownloadLimits returns the download limit of the given torrents, keyed by hash. Unlimited torrents
// report UnlimitedSpeedLimit() (0 on the wire). The hashes the server does not know are not in the map (the
// server sends -1 for them): test the presence of a hash to tell an unknown torrent from an unlimited one.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-download-limit
func (c *Client) GetTorrentDownloadLimits(ctx context.Context, hashes []string) (limits map[string]Speed, err error) {
	if limits, err = c.getTorrentsSpeedLimits(ctx, "downloadLimit", hashes); err != nil {
		err = fmt.Errorf("getting download limits failed: %w", err)
	}
	return
}

// unknownTorrentSpeedLimit is the limit the server sends for a hash it does not know (torrents/downloadLimit
// and torrents/uploadLimit; a known torrent reports 0 when unlimited).
const unknownTorrentSpeedLimit = -1

// getTorrentsSpeedLimits is the shared implementation of GetTorrentDownloadLimits and GetTorrentUploadLimits.
func (c *Client) getTorrentsSpeedLimits(ctx context.Context, methodName string, hashes []string) (limits map[string]Speed, err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, methodName, map[string]string{
		"hashes": joinedHashes,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// bytes/s, 0 when unlimited, -1 for an unknown hash
	var rawLimits map[string]int64
	if err = c.requestExecute(req, &rawLimits, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	limits = make(map[string]Speed, len(rawLimits))
	for hash, limit := range rawLimits {
		if limit == unknownTorrentSpeedLimit {
			continue
		}
		limits[hash] = speedFromLimit(limit)
	}
	return
}

/*
	set torrent download limit
*/

// SetTorrentDownloadLimit sets the download limit of the given torrents. UnlimitedSpeedLimit() (or a zero Speed)
// removes the limit. The server stores a limit in a 32 bits int: a limit above 2147483647 bytes/s is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-torrent-download-limit
func (c *Client) SetTorrentDownloadLimit(ctx context.Context, hashes []string, limit Speed) (err error) {
	err = c.setTorrentsSpeedLimit(ctx, "setDownloadLimit", hashes, limit)
	return
}

// setTorrentsSpeedLimit is the shared implementation of SetTorrentDownloadLimit and SetTorrentUploadLimit.
func (c *Client) setTorrentsSpeedLimit(ctx context.Context, methodName string, hashes []string, limit Speed) (err error) {
	limitParameter, err := speedLimitParameter(limit)
	if err != nil {
		err = fmt.Errorf("invalid limit: %w", err)
		return
	}
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, methodName, map[string]string{
		"hashes": joinedHashes,
		"limit":  limitParameter,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	get torrent upload limit
*/

// GetTorrentUploadLimits returns the upload limit of the given torrents, keyed by hash. Unlimited torrents report
// UnlimitedSpeedLimit() (0 on the wire). The hashes the server does not know are not in the map (the server
// sends -1 for them): test the presence of a hash to tell an unknown torrent from an unlimited one.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-torrent-upload-limit
func (c *Client) GetTorrentUploadLimits(ctx context.Context, hashes []string) (limits map[string]Speed, err error) {
	if limits, err = c.getTorrentsSpeedLimits(ctx, "uploadLimit", hashes); err != nil {
		err = fmt.Errorf("getting upload limits failed: %w", err)
	}
	return
}

/*
	set torrent upload limit
*/

// SetTorrentUploadLimit sets the upload limit of the given torrents. UnlimitedSpeedLimit() (or a zero Speed)
// removes the limit. The server stores a limit in a 32 bits int: a limit above 2147483647 bytes/s is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-torrent-upload-limit
func (c *Client) SetTorrentUploadLimit(ctx context.Context, hashes []string, limit Speed) (err error) {
	err = c.setTorrentsSpeedLimit(ctx, "setUploadLimit", hashes, limit)
	return
}

/*
	set torrent share limit
*/

// Share limits sentinel values, accepted by every share limit setter and reported by the getters.
const (
	NoRatioLimit           float64       = -1               // Ratio limit meaning "no limit"
	GlobalRatioLimit       float64       = -2               // Ratio limit meaning "use the global (or category) limit"
	NoSeedingTimeLimit     time.Duration = -1 * time.Minute // Seeding time (or inactive seeding time) limit meaning "no limit" (-1 minute on the wire)
	GlobalSeedingTimeLimit time.Duration = -2 * time.Minute // Seeding time (or inactive seeding time) limit meaning "use the global (or category) limit" (-2 minutes on the wire)
)

// ShareLimits holds the share limits SetTorrentShareLimits applies to torrents. Every nil field follows the
// global setting (or the one of the torrent category): the zero ShareLimits{} makes the torrents use the
// global limits for everything. TorrentInfo.ShareLimits returns the limits of a torrent in this form.
type ShareLimits struct {
	RatioLimit               *float64          // Share ratio limit. NoRatioLimit means no limit; nil (or GlobalRatioLimit) means use the global limit.
	SeedingTimeLimit         *time.Duration    // Seeding time limit (whole minutes on the wire, truncated: below a minute is refused, 0 is reached at once). NoSeedingTimeLimit means no limit; nil (or GlobalSeedingTimeLimit) means use the global limit.
	InactiveSeedingTimeLimit *time.Duration    // Inactive seeding time limit (whole minutes on the wire, truncated: below a minute is refused, 0 is reached at once). NoSeedingTimeLimit means no limit; nil (or GlobalSeedingTimeLimit) means use the global limit.
	ShareLimitAction         *ShareLimitAction // Action taken when a limit is reached (qBittorrent ≥ 5.2, ignored before); nil means ShareLimitActionDefault
	ShareLimitsMode          *ShareLimitsMode  // How the limits combine (qBittorrent ≥ 5.3, ignored before); nil means ShareLimitsModeDefault
}

func (sl ShareLimits) validate() (err error) {
	if sl.RatioLimit != nil {
		if err = validateRatioLimit(*sl.RatioLimit); err != nil {
			err = fmt.Errorf("invalid RatioLimit: %w", err)
			return
		}
	}
	if sl.SeedingTimeLimit != nil {
		if err = validateSeedingTimeLimit(*sl.SeedingTimeLimit); err != nil {
			err = fmt.Errorf("invalid SeedingTimeLimit: %w", err)
			return
		}
	}
	if sl.InactiveSeedingTimeLimit != nil {
		if err = validateSeedingTimeLimit(*sl.InactiveSeedingTimeLimit); err != nil {
			err = fmt.Errorf("invalid InactiveSeedingTimeLimit: %w", err)
			return
		}
	}
	return
}

func (sl ShareLimits) getLowLevelRepr() (params map[string]string) {
	ratioLimit := GlobalRatioLimit
	if sl.RatioLimit != nil {
		ratioLimit = *sl.RatioLimit
	}
	seedingTimeLimit := GlobalSeedingTimeLimit
	if sl.SeedingTimeLimit != nil {
		seedingTimeLimit = *sl.SeedingTimeLimit
	}
	inactiveSeedingTimeLimit := GlobalSeedingTimeLimit
	if sl.InactiveSeedingTimeLimit != nil {
		inactiveSeedingTimeLimit = *sl.InactiveSeedingTimeLimit
	}
	action := ShareLimitActionDefault
	if sl.ShareLimitAction != nil {
		action = *sl.ShareLimitAction
	}
	mode := ShareLimitsModeDefault
	if sl.ShareLimitsMode != nil {
		mode = *sl.ShareLimitsMode
	}
	// always send the five parameters (the nil fields as their "global" value): every server requires the three
	// limits, qBittorrent ≥ 5.2 shareLimitAction, ≥ 5.3 shareLimitsMode; older servers ignore the ones they do
	// not know
	return map[string]string{
		"ratioLimit":               strconv.FormatFloat(ratioLimit, 'f', -1, 64),
		"seedingTimeLimit":         strconv.FormatInt(durationToMinutes(seedingTimeLimit), 10),
		"inactiveSeedingTimeLimit": strconv.FormatInt(durationToMinutes(inactiveSeedingTimeLimit), 10),
		"shareLimitAction":         string(action),
		"shareLimitsMode":          string(mode),
	}
}

// validateRatioLimit checks a ratio limit: positive, NoRatioLimit or GlobalRatioLimit.
func validateRatioLimit(ratio float64) (err error) {
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		err = fmt.Errorf("ratio limit %v is not a finite number", ratio)
		return
	}
	if ratio < 0 && ratio != NoRatioLimit && ratio != GlobalRatioLimit {
		err = fmt.Errorf("ratio limit %v is negative (only NoRatioLimit and GlobalRatioLimit are allowed)", ratio)
	}
	return
}

// validateSeedingTimeLimit checks a (inactive) seeding time limit: 0, at least a minute, NoSeedingTimeLimit or
// GlobalSeedingTimeLimit. The server counts whole minutes: a limit below a minute would be sent as 0, a limit the
// torrents reach at once (its action applied as soon as they seed: stopped, removed, with their content maybe).
func validateSeedingTimeLimit(limit time.Duration) (err error) {
	switch {
	case limit < 0 && limit != NoSeedingTimeLimit && limit != GlobalSeedingTimeLimit:
		err = fmt.Errorf("seeding time limit %v is negative (only NoSeedingTimeLimit and GlobalSeedingTimeLimit are allowed)", limit)
	case limit > 0 && limit < time.Minute:
		err = fmt.Errorf("seeding time limit %v is below a minute: the server counts whole minutes, it would read 0 (reached at once)", limit)
	}
	return
}

// SetTorrentShareLimits sets the share limits of the given torrents. Every nil field of limits makes the
// torrents follow the global setting for it: SetTorrentShareLimits(ctx, hashes, ShareLimits{}) resets them to
// the global limits (read back as GlobalRatioLimit, GlobalSeedingTimeLimit, ShareLimitActionDefault and
// ShareLimitsModeDefault). All five parameters are always sent; servers older than qBittorrent 5.2 (Action)
// and 5.3 (Mode) ignore the ones they do not support.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-torrent-share-limit
func (c *Client) SetTorrentShareLimits(ctx context.Context, hashes []string, limits ShareLimits) (err error) {
	if err = limits.validate(); err != nil {
		err = fmt.Errorf("invalid share limits: %w", err)
		return
	}
	params := limits.getLowLevelRepr()
	if params["hashes"], err = joinHashes(hashes); err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setShareLimits", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set torrent location
*/

// SetTorrentLocation sets the download location for the given torrents (it also disables their Automatic
// Torrent Management). The server moves the content in the background: the torrents report the "moving" state
// meanwhile, and their new SavePath once the move is done (read it back).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-torrent-location
func (c *Client) SetTorrentLocation(ctx context.Context, hashes []string, location string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setLocation", map[string]string{
		"hashes":   joinedHashes,
		"location": location,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set torrent category
*/

// SetTorrentCategory sets the category for one or more torrents ("" removes it). The category must exist (a 409
// HTTPError otherwise); a name the server can not store (a backslash, a leading or trailing "/", "//") is refused
// before any request.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-torrent-category
func (c *Client) SetTorrentCategory(ctx context.Context, hashes []string, category string) (err error) {
	if err = validateCategoryNameRules(category); err != nil {
		return
	}
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setCategory", map[string]string{
		"hashes":   joinedHashes,
		"category": category,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	get all categories
*/

// Category represents a torrent category.
type Category struct {
	Name     string `json:"name"`     // Category name
	SavePath string `json:"savePath"` // Category save path
	// undocumented
	DownloadPath CategoryDownloadPath `json:"-"` // Download path setting (`download_path` on the wire: null for the global setting, false when disabled, the path when enabled; qBittorrent ≤ 5.1 omits the key instead of sending null)
	// undocumented
	RatioLimit float64 `json:"-"` // Category share ratio limit (qBittorrent ≥ 5.2, GlobalRatioLimit when absent). NoRatioLimit means no limit, GlobalRatioLimit means use the global limit.
	// undocumented
	SeedingTimeLimit time.Duration `json:"-"` // Category seeding time limit (qBittorrent ≥ 5.2, GlobalSeedingTimeLimit when absent, minutes on the wire)
	// undocumented
	InactiveSeedingTimeLimit time.Duration `json:"-"` // Category inactive seeding time limit (qBittorrent ≥ 5.2, GlobalSeedingTimeLimit when absent, minutes on the wire)
	// undocumented
	ShareLimitAction ShareLimitAction `json:"share_limit_action"` // Action taken when a share limit is reached (qBittorrent ≥ 5.2, empty before)
	// undocumented
	ShareLimitsMode ShareLimitsMode `json:"share_limits_mode"` // How the share limits combine (qBittorrent ≥ 5.3, empty before)
}

// newCategory returns the Category a decoding starts from: the share limits older servers (< 5.2) do not
// send default to "use the global limit".
func newCategory() Category {
	return Category{
		RatioLimit:               GlobalRatioLimit,
		SeedingTimeLimit:         GlobalSeedingTimeLimit,
		InactiveSeedingTimeLimit: GlobalSeedingTimeLimit,
	}
}

// UnmarshalJSON decodes through CategoryDelta, the single place where the category wire values are
// converted (shared with sync/maindata).
func (cat *Category) UnmarshalJSON(data []byte) (err error) {
	var delta CategoryDelta
	if err = json.Unmarshal(data, &delta); err != nil {
		return
	}
	*cat = newCategory()
	delta.ApplyTo(cat)
	return
}

// MarshalJSON encodes through CategoryDelta.
func (cat Category) MarshalJSON() ([]byte, error) {
	return json.Marshal(cat.delta())
}

// GetCategories returns every category, keyed by name (torrents/categories).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-all-categories
func (c *Client) GetCategories(ctx context.Context) (categories map[string]Category, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "categories", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &categories, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	add new category
*/

// CategoryOptions holds the settings of a category for CreateCategory and EditCategory.
// Every nil field is not sent: CreateCategory then uses the server default, EditCategory keeps the current
// value on qBittorrent ≥ 5.3 (older servers require SavePath, reset the download path setting to "follow the
// global setting" when DownloadPath is nil and ignore the share limits).
type CategoryOptions struct {
	SavePath *string // Category save path (`savePath`; required by EditCategory on qBittorrent < 5.3)
	// undocumented
	DownloadPath             *CategoryDownloadPath // Download path setting (`downloadPathEnabled` and `downloadPath`): &CategoryDownloadPath{} follows the global setting (also resets an edited category to it), Enabled false disables it, Enabled true uses Path
	RatioLimit               *float64              // Category share ratio limit (`ratioLimit`, qBittorrent ≥ 5.3, ignored before). NoRatioLimit and GlobalRatioLimit are accepted.
	SeedingTimeLimit         *time.Duration        // Category seeding time limit (`seedingTimeLimit`, converted to whole minutes: below a minute is refused, 0 is reached at once; qBittorrent ≥ 5.3, ignored before). NoSeedingTimeLimit and GlobalSeedingTimeLimit are accepted.
	InactiveSeedingTimeLimit *time.Duration        // Category inactive seeding time limit (`inactiveSeedingTimeLimit`, converted to whole minutes: below a minute is refused, 0 is reached at once; qBittorrent ≥ 5.3, ignored before). NoSeedingTimeLimit and GlobalSeedingTimeLimit are accepted.
	ShareLimitAction         *ShareLimitAction     // Action taken when a share limit is reached (`shareLimitAction`, qBittorrent ≥ 5.3, ignored before)
	ShareLimitsMode          *ShareLimitsMode      // How the share limits combine (`shareLimitsMode`, qBittorrent ≥ 5.3, ignored before)
}

// CategoryDownloadPath is the download path setting of a category: where its incomplete torrents are stored.
// Its three states: the zero value follows the global setting (ApplicationPreferences.TempPathEnabled and
// TempPath), Enabled false disables the download path, Enabled true stores the incomplete torrents in Path.
type CategoryDownloadPath struct {
	Enabled *bool  // nil: follow the global setting; false: no download path; true: use Path
	Path    string // Folder used while the torrents are incomplete, only with Enabled true (empty: a folder named after the category in the global download path)
}

// validate rejects a Path the server would not use (Enabled nil or false).
func (cdp CategoryDownloadPath) validate() (err error) {
	if cdp.Path != "" && (cdp.Enabled == nil || !*cdp.Enabled) {
		err = fmt.Errorf("download path %q requires Enabled to be true (the server ignores it otherwise)", cdp.Path)
	}
	return
}

func (co CategoryOptions) validate() (err error) {
	if co.DownloadPath != nil {
		if err = co.DownloadPath.validate(); err != nil {
			err = fmt.Errorf("invalid DownloadPath: %w", err)
			return
		}
	}
	if co.RatioLimit != nil {
		if err = validateRatioLimit(*co.RatioLimit); err != nil {
			err = fmt.Errorf("invalid RatioLimit: %w", err)
			return
		}
	}
	if co.SeedingTimeLimit != nil {
		if err = validateSeedingTimeLimit(*co.SeedingTimeLimit); err != nil {
			err = fmt.Errorf("invalid SeedingTimeLimit: %w", err)
			return
		}
	}
	if co.InactiveSeedingTimeLimit != nil {
		if err = validateSeedingTimeLimit(*co.InactiveSeedingTimeLimit); err != nil {
			err = fmt.Errorf("invalid InactiveSeedingTimeLimit: %w", err)
			return
		}
	}
	return
}

func (co CategoryOptions) getLowLevelRepr() (params map[string]string) {
	params = make(map[string]string, reflect.TypeOf(co).NumField())
	if co.SavePath != nil {
		params["savePath"] = *co.SavePath
	}
	if co.DownloadPath != nil {
		// an empty downloadPathEnabled means "follow the global setting" on every version: qBittorrent ≤ 5.2 reads
		// it as a missing value (no download path option), ≥ 5.3 resets the option when it is empty
		params["downloadPathEnabled"] = ""
		if co.DownloadPath.Enabled != nil {
			params["downloadPathEnabled"] = strconv.FormatBool(*co.DownloadPath.Enabled)
		}
		if co.DownloadPath.Enabled != nil && *co.DownloadPath.Enabled {
			params["downloadPath"] = co.DownloadPath.Path
		}
	}
	if co.RatioLimit != nil {
		params["ratioLimit"] = strconv.FormatFloat(*co.RatioLimit, 'f', -1, 64)
	}
	if co.SeedingTimeLimit != nil {
		params["seedingTimeLimit"] = strconv.FormatInt(durationToMinutes(*co.SeedingTimeLimit), 10)
	}
	if co.InactiveSeedingTimeLimit != nil {
		params["inactiveSeedingTimeLimit"] = strconv.FormatInt(durationToMinutes(*co.InactiveSeedingTimeLimit), 10)
	}
	if co.ShareLimitAction != nil {
		params["shareLimitAction"] = string(*co.ShareLimitAction)
	}
	if co.ShareLimitsMode != nil {
		params["shareLimitsMode"] = string(*co.ShareLimitsMode)
	}
	return
}

// validateCategoryName refuses a category name the server cannot store (validateCategoryNameRules), and a name
// with a "\n" (categoryListSeparator): the server accepts it, but splits the list of removeCategories on "\n"
// (such a category could never be deleted; a "\r" is not split, every v5 version). For the names that may create
// a category (CreateCategory, the category of the added torrents), and EditCategory.
func validateCategoryName(name string) (err error) {
	if strings.Contains(name, categoryListSeparator) {
		err = fmt.Errorf("category name %q cannot contain %q (the list separator of DeleteCategories)", name, categoryListSeparator)
		return
	}
	err = validateCategoryNameRules(name)
	return
}

// validateCategoryNameRules refuses a category name the server cannot store (Session::isValidCategoryName, every
// v5 version): a backslash, a leading or trailing "/", or "//" (the "/" separates the subcategories). Such a
// category can not exist: the server refuses it (CreateCategory, SetTorrentCategory) or silently adds the torrents
// without category (AddNewTorrentsOptions.Category, the RSS rules). The empty name means "no category".
func validateCategoryNameRules(name string) (err error) {
	if strings.Contains(name, `\`) || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		err = fmt.Errorf(`category name %q is invalid for the server (a "\", a leading or trailing "/", or "//")`, name)
	}
	return
}

// categoryRequest is the shared implementation of CreateCategory and EditCategory.
func (c *Client) categoryRequest(ctx context.Context, methodName, name string, options *CategoryOptions) (err error) {
	if name == "" {
		err = fmt.Errorf("category name cannot be empty")
		return
	}
	if err = validateCategoryName(name); err != nil {
		return
	}
	params := map[string]string{}
	if options != nil {
		if err = options.validate(); err != nil {
			err = fmt.Errorf("invalid options: %w", err)
			return
		}
		params = options.getLowLevelRepr()
	}
	params["category"] = name
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, methodName, params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// CreateCategory creates a new category ("a/b" is the subcategory b of a). The missing parent categories ("a")
// are created with it always on qBittorrent ≥ 5.2, only while subcategories are enabled
// (ServerState.UseSubcategories) on older servers. options can be nil. An empty name, a name the server can not store (a backslash, a leading or trailing "/", "//") and a
// name with a "\n" (it could not be deleted, see DeleteCategories) are refused before any request. The
// server answers a 409 HTTPError for an existing category.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-new-category
func (c *Client) CreateCategory(ctx context.Context, name string, options *CategoryOptions) (err error) {
	err = c.categoryRequest(ctx, "createCategory", name, options)
	return
}

/*
	edit category
*/

// EditCategory edits an existing category. On qBittorrent ≥ 5.3 only the non nil options are changed;
// older servers require options.SavePath and reset the download path setting to the global one when
// options.DownloadPath is nil (see CategoryOptions), and qBittorrent 5.2 resets the share limits of the category
// to the global ones (it reads none of them: set them again in its GUI). options.DownloadPath =
// &CategoryDownloadPath{} makes the category follow the global download path setting again, on every version.
// The names are checked as by CreateCategory. An unknown category gives a 409 HTTPError on qBittorrent ≤ 5.1
// and a 404 on ≥ 5.2; on ≤ 5.1 an edit that changes nothing gives a 409 HTTPError too (≥ 5.2 accepts it).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#edit-category
func (c *Client) EditCategory(ctx context.Context, name string, options *CategoryOptions) (err error) {
	err = c.categoryRequest(ctx, "editCategory", name, options)
	return
}

/*
	remove categories
*/

// DeleteCategories deletes one or more categories (torrents/removeCategories), with their subcategories ("a/b"
// for a): always on qBittorrent ≥ 5.2, only while subcategories are enabled (ServerState.UseSubcategories) on
// older servers. Their torrents (those of the subcategories included, under the same condition) move to the
// parent category of the deleted one on qBittorrent ≥ 5.2 (none for a top-level category), and are left without
// category on older servers. Unknown names are ignored. A name containing "\n" is refused: the server splits the
// list on it (it would delete the categories named after each line instead).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#remove-categories
func (c *Client) DeleteCategories(ctx context.Context, categories []string) (err error) {
	for _, category := range categories {
		if strings.Contains(category, categoryListSeparator) {
			err = fmt.Errorf("category name %q cannot contain %q (the list separator)", category, categoryListSeparator)
			return
		}
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "removeCategories", map[string]string{
		"categories": strings.Join(categories, categoryListSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	get all tags
*/

// GetTags returns every tag (torrents/tags).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-all-tags
func (c *Client) GetTags(ctx context.Context) (tags []string, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "tags", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &tags, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	create tags
*/

// validateTags refuses a tag containing tagListSeparator: a tag can not contain it (Tag::isValid) and the
// server splits every tag list on it, so "a,b" would silently act on the tags "a" and "b".
func validateTags(tags []string) (err error) {
	for _, tag := range tags {
		if strings.Contains(tag, tagListSeparator) {
			err = fmt.Errorf("tag %q cannot contain %q (the list separator)", tag, tagListSeparator)
			return
		}
	}
	return
}

// CreateTags creates new tags. A tag containing "," is refused (the server splits the list on it).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#create-tags
func (c *Client) CreateTags(ctx context.Context, tags []string) (err error) {
	if err = validateTags(tags); err != nil {
		err = fmt.Errorf("invalid tags: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "createTags", map[string]string{
		"tags": strings.Join(tags, tagListSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	delete tags
*/

// DeleteTags deletes one or more tags. A tag containing "," is refused (the server splits the list on it).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#delete-tags
func (c *Client) DeleteTags(ctx context.Context, tags []string) (err error) {
	if err = validateTags(tags); err != nil {
		err = fmt.Errorf("invalid tags: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "deleteTags", map[string]string{
		"tags": strings.Join(tags, tagListSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	add torrent tags
*/

// AddTorrentTags adds tags to one or more torrents. A tag containing "," is refused (the server splits the
// list on it).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#add-torrent-tags
func (c *Client) AddTorrentTags(ctx context.Context, hashes []string, tags []string) (err error) {
	if err = validateTags(tags); err != nil {
		err = fmt.Errorf("invalid tags: %w", err)
		return
	}
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "addTags", map[string]string{
		"hashes": joinedHashes,
		"tags":   strings.Join(tags, tagListSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	remove torrent tags
*/

// RemoveTorrentTags removes tags from one or more torrents (the tags stay defined on the server: see
// DeleteTags). A tag containing "," is refused (the server splits the list on it), and so is a list without
// any tag (nil, empty or only empty strings): the server skips the empty parts of the list and reads an empty
// list as "every tag" (every v5 version), use ClearTorrentTags for that. A blank tag (" ") reaches the server,
// which trims it: removing the empty tag changes nothing.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#remove-torrent-tags
func (c *Client) RemoveTorrentTags(ctx context.Context, hashes []string, tags []string) (err error) {
	if err = validateTags(tags); err != nil {
		err = fmt.Errorf("invalid tags: %w", err)
		return
	}
	if !slices.ContainsFunc(tags, func(tag string) bool { return tag != "" }) {
		err = errors.New("no tag to remove: the server would remove every tag of the torrents (use ClearTorrentTags for that)")
		return
	}
	err = c.removeTorrentTags(ctx, hashes, strings.Join(tags, tagListSeparator))
	return
}

// ClearTorrentTags removes every tag from one or more torrents (the tags stay defined on the server: see
// DeleteTags). It sends torrents/removeTags with an empty tag list on purpose (every v5 version).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#remove-torrent-tags
func (c *Client) ClearTorrentTags(ctx context.Context, hashes []string) (err error) {
	err = c.removeTorrentTags(ctx, hashes, "")
	return
}

// removeTorrentTags is the shared implementation of RemoveTorrentTags and ClearTorrentTags.
func (c *Client) removeTorrentTags(ctx context.Context, hashes []string, tags string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "removeTags", map[string]string{
		"hashes": joinedHashes,
		"tags":   tags,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set torrent name
*/

// RenameTorrent renames a torrent.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-torrent-name
func (c *Client) RenameTorrent(ctx context.Context, hash string, name string) (err error) {
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "rename", map[string]string{
		"hash": hash,
		"name": name,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	rename file
*/

// RenameTorrentFile renames (or moves) the file oldPath of a torrent to newPath (torrents/renameFile). The paths
// are the paths of the files within the torrent, root folder included, as TorrentContent.Path shows them (e.g.
// "Sintel/Sintel.mp4"). The server renames the file in the background (a libtorrent job, every v5 version):
// GetTorrentContents shows the new path once it is done, read it back.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#rename-file
func (c *Client) RenameTorrentFile(ctx context.Context, hash string, oldPath string, newPath string) (err error) {
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "renameFile", map[string]string{
		"hash":    hash,
		"oldPath": oldPath,
		"newPath": newPath,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	rename folder
*/

// RenameTorrentFolder renames (or moves) the folder oldPath of a torrent to newPath (torrents/renameFolder).
// The paths are folder paths within the torrent, root folder included, as in TorrentContent.Path (e.g.
// "Sintel" for the root folder of "Sintel/Sintel.mp4"). The server renames the files in the background, as
// for RenameTorrentFile: read the content back.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#rename-folder
func (c *Client) RenameTorrentFolder(ctx context.Context, hash string, oldPath string, newPath string) (err error) {
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "renameFolder", map[string]string{
		"hash":    hash,
		"oldPath": oldPath,
		"newPath": newPath,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set file priority
*/

// SetTorrentFilePriority sets the priority of the files indexes (TorrentContent.Index) of a torrent (torrents/filePrio).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-file-priority
func (c *Client) SetTorrentFilePriority(ctx context.Context, hash string, indexes []int, priority FilePriority) (err error) {
	idStrs := make([]string, len(indexes))
	for i, id := range indexes {
		idStrs[i] = strconv.Itoa(id)
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "filePrio", map[string]string{
		"hash":     hash,
		"id":       strings.Join(idStrs, hashListSeparator),
		"priority": strconv.Itoa(int(priority)),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	torrent count
	(not documented in the wiki)
*/

// GetTorrentCount returns the number of torrents of the server.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetTorrentCount(ctx context.Context) (count int, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "count", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// text/plain decimal number
	var body string
	if err = c.requestExecute(req, &body, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	if count, err = strconv.Atoi(strings.TrimSpace(body)); err != nil {
		err = fmt.Errorf("parsing torrent count %q failed: %w", body, err)
	}
	return
}

/*
	export torrent
	(not documented in the wiki)
*/

// ExportTorrent returns the .torrent file of a torrent. The server rebuilds the file from the torrent
// state: it is not byte-identical to the file the torrent was added from but has the same info hash.
// A torrent whose metadata is still missing gives a 409 HTTPError, an unknown hash a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) ExportTorrent(ctx context.Context, hash string) (torrentFile []byte, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "export", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// application/x-bittorrent
	if err = c.requestExecute(req, &torrentFile, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set torrent tags
	(not documented in the wiki)
*/

// SetTorrentTags replaces the tags of one or more torrents by tags: the tags the torrents do not have yet
// are added (and created if needed), the others are removed. An empty tags removes every tag, and so does a
// list of blank tags (" ", trimmed by the server). A tag containing "," is refused (the server splits the list
// on it).
// Not documented in the wiki (qBittorrent ≥ 5.1).
func (c *Client) SetTorrentTags(ctx context.Context, hashes []string, tags []string) (err error) {
	if err = validateTags(tags); err != nil {
		err = fmt.Errorf("invalid tags: %w", err)
		return
	}
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setTags", map[string]string{
		"hashes": joinedHashes,
		"tags":   strings.Join(tags, tagListSeparator),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set torrent comment
	(not documented in the wiki)
*/

// SetTorrentComment sets the comment of one or more torrents (the server trims it).
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23031).
func (c *Client) SetTorrentComment(ctx context.Context, hashes []string, comment string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setComment", map[string]string{
		"hashes":  joinedHashes,
		"comment": comment,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	edit torrent web seeds
	(not documented in the wiki)
*/

// webSeedSchemes are the URL schemes the server accepts for a web seed.
var webSeedSchemes = []string{"http", "https", "ftp"}

// encodeWebSeedURL checks a web seed URL as the server does and encodes it for a `urls` list: its text as written
// (urlTextAsGiven, as AddNewTorrents sends a URL: the server compares the web seeds as QUrl values, where "(" and
// %28 differ), the characters a URI cannot contain escaped (the server parses it in strict mode), then escaped for
// the second decoding the server does (a percent-escape such as %20 or %2B, or a non ASCII character, reaches it
// intact).
func encodeWebSeedURL(webSeed *url.URL) (encoded string, err error) {
	if webSeed == nil {
		err = fmt.Errorf("nil web seed URL")
		return
	}
	if !slices.Contains(webSeedSchemes, webSeed.Scheme) {
		err = fmt.Errorf("web seed URL %q: scheme must be one of %v", redactedURL(webSeed.String()), webSeedSchemes) // without its query
		return
	}
	if webSeed.Host == "" {
		err = fmt.Errorf("web seed URL %q: missing host", redactedURL(webSeed.String()))
		return
	}
	encoded = urlTextAsGiven(webSeed)
	if strings.Contains(encoded, webSeedURLListSeparator) {
		// a "|" written as is (RawQuery, Opaque): the server would decode it and reject the URL (not a valid URL)
		err = fmt.Errorf("web seed URL %q: contains %q (escape it as %%7C)", redactedURL(encoded), webSeedURLListSeparator)
		return
	}
	encoded = escapeURLForDoubleDecoding(escapeURLInvalidCharacters(encoded))
	return
}

// encodeWebSeedURLs checks and encodes a non empty list of web seed URLs.
func encodeWebSeedURLs(webSeeds []*url.URL) (encoded string, err error) {
	if len(webSeeds) == 0 {
		err = fmt.Errorf("no web seed URL provided")
		return
	}
	encodedURLs := make([]string, len(webSeeds))
	for index, webSeed := range webSeeds {
		if encodedURLs[index], err = encodeWebSeedURL(webSeed); err != nil {
			return
		}
	}
	encoded = strings.Join(encodedURLs, webSeedURLListSeparator)
	return
}

// AddTorrentWebSeeds adds web seeds (http, https or ftp URLs) to a torrent. The server compares the web seeds as
// QUrl values ("(" and %28 differ): every web seed method sends a URL as written (its path and fragment as given,
// RawPath and RawFragment, the characters a URI cannot contain escaped, as AddNewTorrents), not as url.URL.String
// rewrites it ("(", "!", "*", "'" as %28, %21, %2A, %27, %2F as "/", once the path holds a space or a non ASCII
// character); a "|" written as is (RawQuery) is refused. The web seeds of a .torrent file are held as libtorrent
// escaped them ("'" as %27, "%" as %25, "?" as %3F, a space as %20, ...): to find them, use the URLs
// GetTorrentWebSeeds returns rather than the text of the file.
// Not documented in the wiki (qBittorrent ≥ 5.1).
func (c *Client) AddTorrentWebSeeds(ctx context.Context, hash string, webSeeds []*url.URL) (err error) {
	err = c.torrentWebSeedsRequest(ctx, "addWebSeeds", hash, webSeeds)
	return
}

// RemoveTorrentWebSeeds removes web seeds from a torrent (unknown URLs are ignored; see AddTorrentWebSeeds for the
// URL text). A web seed of the .torrent file whose URL libtorrent escaped (a space, a non ASCII character, "'",
// ...) leaves the list of the server but stays in libtorrent (every v5 version: qBittorrent asks libtorrent to
// remove the decoded text): it is listed again at the next change of the web seeds of the torrent.
// Not documented in the wiki (qBittorrent ≥ 5.1).
func (c *Client) RemoveTorrentWebSeeds(ctx context.Context, hash string, webSeeds []*url.URL) (err error) {
	err = c.torrentWebSeedsRequest(ctx, "removeWebSeeds", hash, webSeeds)
	return
}

// torrentWebSeedsRequest is the shared implementation of AddTorrentWebSeeds and RemoveTorrentWebSeeds.
func (c *Client) torrentWebSeedsRequest(ctx context.Context, methodName, hash string, webSeeds []*url.URL) (err error) {
	encoded, err := encodeWebSeedURLs(webSeeds)
	if err != nil {
		err = fmt.Errorf("invalid web seeds: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, methodName, map[string]string{
		"hash": hash,
		"urls": encoded,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// EditTorrentWebSeed replaces the web seed origURL of a torrent by newURL (see AddTorrentWebSeeds for the URL text,
// and RemoveTorrentWebSeeds for the web seeds of the .torrent file that libtorrent escaped: origURL comes back).
// An origURL the torrent does not have gives a 409 HTTPError, unless newURL equals origURL (as QUrl values): the
// server then changes nothing and succeeds without checking it.
// Not documented in the wiki (qBittorrent ≥ 5.1).
func (c *Client) EditTorrentWebSeed(ctx context.Context, hash string, origURL, newURL *url.URL) (err error) {
	encodedOrig, err := encodeWebSeedURL(origURL)
	if err != nil {
		err = fmt.Errorf("invalid original web seed: %w", err)
		return
	}
	encodedNew, err := encodeWebSeedURL(newURL)
	if err != nil {
		err = fmt.Errorf("invalid new web seed: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "editWebSeed", map[string]string{
		"hash":    hash,
		"origUrl": encodedOrig,
		"newUrl":  encodedNew,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	set torrent save path / download path
	(not documented in the wiki)
*/

// SetTorrentSavePath sets the save path of one or more torrents, creating the folder if needed (the server
// answers a 409 HTTPError if it cannot, a 403 HTTPError if it cannot write to it). Unlike SetTorrentLocation,
// the torrents managed by Automatic Torrent Management are silently left untouched.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) SetTorrentSavePath(ctx context.Context, hashes []string, savePath string) (err error) {
	if savePath == "" {
		err = fmt.Errorf("save path cannot be empty")
		return
	}
	err = c.torrentPathRequest(ctx, "setSavePath", hashes, savePath)
	return
}

// SetTorrentDownloadPath sets the folder used while one or more torrents are incomplete, creating it if
// needed (the server answers a 409 HTTPError if it cannot, a 403 HTTPError if it cannot write to it).
// An empty downloadPath makes the torrents download straight into their save path (the server then
// reports their DownloadPath equal to their SavePath). The torrents managed by Automatic Torrent
// Management are silently left untouched. The new path of an incomplete torrent is reported once its
// storage has been moved (asynchronously). On every version, the server silently keeps the old path of an
// incomplete torrent whose data already is in the target folder (e.g. downloadPath is its save path).
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) SetTorrentDownloadPath(ctx context.Context, hashes []string, downloadPath string) (err error) {
	err = c.torrentPathRequest(ctx, "setDownloadPath", hashes, downloadPath)
	return
}

// torrentPathRequest is the shared implementation of SetTorrentSavePath and SetTorrentDownloadPath.
func (c *Client) torrentPathRequest(ctx context.Context, methodName string, hashes []string, path string) (err error) {
	joinedHashes, err := joinHashes(hashes)
	if err != nil {
		err = fmt.Errorf("invalid hashes: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, methodName, map[string]string{
		"id":   joinedHashes,
		"path": path,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	torrent SSL parameters
	(not documented in the wiki)
*/

// SSL parameters names, shared by torrents/SSLParameters, torrents/setSSLParameters and torrents/add.
const (
	sslCertificateParameter = "ssl_certificate"
	sslPrivateKeyParameter  = "ssl_private_key"
	sslDHParamsParameter    = "ssl_dh_params"
)

// TorrentSSLParameters holds the SSL parameters a torrent uses to connect to the peers of an SSL torrent
// (a torrent whose metadata carries an SSL root certificate). Every value is PEM encoded; a torrent without
// SSL parameters reports three empty strings. Printing it (String, GoString, any fmt verb but %p) prints the
// private key as "[redacted]", where fmt calls these methods: directly, in a slice, a map or an exported field.
// fmt does not call them for %p (and %#p), which it handles first: on a value (not a pointer) it reports a bad
// verb and prints the fields by reflection, the private key in clear. Nor for a value it reaches through an
// unexported struct field: it prints it by reflection there too (keep it out of the unexported fields of what
// you print). The JSON encoding is unchanged.
// Not documented in the wiki.
type TorrentSSLParameters struct {
	Certificate string `json:"ssl_certificate"` // PEM encoded certificate ("CERTIFICATE" block)
	PrivateKey  string `json:"ssl_private_key"` // PEM encoded private key of the certificate (the server sends RSA keys back as a PKCS #1 "RSA PRIVATE KEY" block, whatever format they were set in). This is a secret.
	DHParams    string `json:"ssl_dh_params"`   // PEM encoded Diffie-Hellman parameters ("DH PARAMETERS" or "X9.42 DH PARAMETERS" block), stored as is by the server
}

// String prints the parameters with the private key printed as "[redacted]" when not empty.
func (tsp TorrentSSLParameters) String() string {
	return fmt.Sprintf("{Certificate:%s PrivateKey:%s DHParams:%s}", tsp.Certificate, redactSecret(tsp.PrivateKey), tsp.DHParams)
}

// GoString prints the parameters (%#v) with the private key redacted as by String.
func (tsp TorrentSSLParameters) GoString() string {
	return fmt.Sprintf("qbtapi.TorrentSSLParameters{Certificate:%q, PrivateKey:%q, DHParams:%q}", tsp.Certificate, redactSecret(tsp.PrivateKey), tsp.DHParams)
}

// Format implements fmt.Formatter: every verb prints the redacted text of String (%#v the one of GoString),
// so that no verb prints the private key by reflection (but %p, see TorrentSSLParameters).
func (tsp TorrentSSLParameters) Format(state fmt.State, verb rune) {
	formatRedacted(state, verb, tsp.String(), tsp.GoString())
}

// validate checks that the three values are PEM encoded (the server requires all three and answers a 415
// HTTPError when one of them cannot be loaded).
func (tsp TorrentSSLParameters) validate() (err error) {
	for _, value := range []struct {
		name, pem  string
		blockTypes []string
	}{
		{"Certificate", tsp.Certificate, sslCertificateBlockTypes},
		{"PrivateKey", tsp.PrivateKey, nil},
		{"DHParams", tsp.DHParams, sslDHParamsBlockTypes},
	} {
		if err = validateSSLPEM(value.name, value.pem, value.blockTypes); err != nil {
			return
		}
	}
	return
}

// PEM block types of the SSL parameters of a torrent (a private key has several: "PRIVATE KEY", "RSA PRIVATE
// KEY", "EC PRIVATE KEY", ...). Diffie-Hellman parameters are "DH PARAMETERS" (PKCS #3, `openssl dhparam`) or
// "X9.42 DH PARAMETERS" (`openssl dhparam -dsaparam` of OpenSSL 3): the server stores them as is (it only requires
// them not empty) and OpenSSL loads both.
var (
	sslCertificateBlockTypes = []string{"CERTIFICATE"}
	sslDHParamsBlockTypes    = []string{"DH PARAMETERS", "X9.42 DH PARAMETERS"}
)

// validateSSLPEM checks that value, the SSL parameter name of a torrent, is a PEM block of one of blockTypes (any
// type when there is none).
func validateSSLPEM(name, value string, blockTypes []string) (err error) {
	block, _ := pem.Decode([]byte(value))
	if block == nil {
		err = fmt.Errorf("%s is not PEM encoded", name)
		return
	}
	if len(blockTypes) > 0 && !slices.Contains(blockTypes, block.Type) {
		err = fmt.Errorf("%s is a %q PEM block, expected %q", name, block.Type, strings.Join(blockTypes, `" or "`))
	}
	return
}

// GetTorrentSSLParameters returns the SSL parameters of a torrent.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) GetTorrentSSLParameters(ctx context.Context, hash string) (parameters TorrentSSLParameters, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "SSLParameters", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &parameters, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// SetTorrentSSLParameters sets the SSL parameters of a torrent (all three values are required).
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) SetTorrentSSLParameters(ctx context.Context, hash string, parameters TorrentSSLParameters) (err error) {
	if err = parameters.validate(); err != nil {
		err = fmt.Errorf("invalid SSL parameters: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "setSSLParameters", map[string]string{
		"hash":                  hash,
		sslCertificateParameter: parameters.Certificate,
		sslPrivateKeyParameter:  parameters.PrivateKey,
		sslDHParamsParameter:    parameters.DHParams,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	torrent metadata
	(not documented in the wiki)
*/

// TorrentMetadata is the metadata of a torrent as the server knows it before (or without) adding it,
// returned by FetchTorrentMetadata and ParseTorrentMetadata.
// While FetchTorrentMetadata is still retrieving it, Info is nil and only the hashes are known (they are
// empty too for an http(s) URL whose .torrent file is still being downloaded).
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/21015).
type TorrentMetadata struct {
	Hash         string                   `json:"hash"`        // Torrent ID (see InfoHashes.TorrentID)
	InfoHashV1   string                   `json:"infohash_v1"` // BitTorrent v1 info hash (empty for v2-only torrents)
	InfoHashV2   string                   `json:"infohash_v2"` // BitTorrent v2 info hash (empty for v1-only torrents, and for every torrent on a server built with libtorrent 1.2)
	Info         *TorrentMetadataInfo     `json:"info"`        // Content of the torrent (nil while the metadata is being retrieved)
	Trackers     []TorrentMetadataTracker `json:"trackers"`    // Trackers of the torrent
	WebSeeds     []*url.URL               `json:"-"`           // Web seed URLs of the torrent (nil for an empty one, as TorrentWebSeed.URL)
	CreatedBy    string                   `json:"created_by"`  // Torrent creator
	CreationDate time.Time                `json:"-"`           // Torrent creation date (zero if unknown)
	Comment      string                   `json:"comment"`     // Torrent comment
}

// MagnetURI returns a magnet URI made of the info hashes (and the name, once known) of the metadata. Pass it
// to AddNewTorrents to add the torrent from the metadata the server holds (AddNewTorrentsOptions.FilePriorities
// requires it). nil if no hash is known yet. One exception: on a server built with libtorrent ≥ 2.0, the
// metadata of a hybrid torrent FetchTorrentMetadata retrieved from its v1 hash alone is held under that v1
// hash, which this magnet URI (both hashes) and Hash do not match (AddNewTorrents then downloads the metadata
// again and refuses FilePriorities with a 400 HTTPError, SaveTorrentMetadata answers a 409): pass the source
// given to FetchTorrentMetadata again instead.
func (tm TorrentMetadata) MagnetURI() (magnet *url.URL) {
	query := make([]string, 0, 3)
	if tm.InfoHashV1 != "" {
		query = append(query, magnetTopicKey+"="+magnetV1Parameter+tm.InfoHashV1)
	}
	if tm.InfoHashV2 != "" {
		query = append(query, magnetTopicKey+"="+magnetV2Parameter+tm.InfoHashV2)
	}
	if len(query) == 0 {
		return
	}
	if tm.Info != nil && tm.Info.Name != "" {
		query = append(query, "dn="+url.QueryEscape(tm.Info.Name))
	}
	magnet = &url.URL{Scheme: magnetURIScheme, RawQuery: strings.Join(query, "&")}
	return
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentMetadata (units, timestamps, sentinel values).
func (tm *TorrentMetadata) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentMetadata
	tmp := struct {
		*mask
		// Custom unmarshaling
		WebSeeds     []string `json:"webseeds"`      // Web seed URLs
		CreationDate int64    `json:"creation_date"` // Torrent creation date (Unix timestamp), -1 if unknown
	}{
		mask: (*mask)(tm),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	tm.CreationDate = timeFromUnix(tmp.CreationDate)
	if tmp.WebSeeds != nil {
		tm.WebSeeds = make([]*url.URL, len(tmp.WebSeeds))
		for index, webSeed := range tmp.WebSeeds {
			if webSeed == "" {
				continue // no URL: nil, as TorrentWebSeed.URL
			}
			if tm.WebSeeds[index], err = url.Parse(escapeURLInvalidCharacters(webSeed)); err != nil { // see TorrentWebSeed
				err = fmt.Errorf("parsing web seed URL %q failed: %w", webSeed, err)
				return
			}
		}
	}
	return
}

// MarshalJSON writes the keys the server sends: none while an http(s) URL is being downloaded, only the
// hashes while the metadata is being retrieved, everything once it is known.
func (tm TorrentMetadata) MarshalJSON() ([]byte, error) {
	type hashes struct {
		Hash       string `json:"hash"`        // Torrent ID
		InfoHashV1 string `json:"infohash_v1"` // BitTorrent v1 info hash
		InfoHashV2 string `json:"infohash_v2"` // BitTorrent v2 info hash
	}
	switch {
	case tm.Info == nil && tm.Hash == "":
		return json.Marshal(struct{}{})
	case tm.Info == nil:
		return json.Marshal(hashes{Hash: tm.Hash, InfoHashV1: tm.InfoHashV1, InfoHashV2: tm.InfoHashV2})
	}
	type mask TorrentMetadata
	tmp := struct {
		mask
		// Custom marshaling
		WebSeeds     []string `json:"webseeds"`      // Web seed URLs
		CreationDate int64    `json:"creation_date"` // Torrent creation date (Unix timestamp), -1 if unknown
	}{
		mask:         mask(tm),
		WebSeeds:     make([]string, len(tm.WebSeeds)),
		CreationDate: timeToUnix(tm.CreationDate, timeNeverWireValue),
	}
	for index, webSeed := range tm.WebSeeds {
		if webSeed != nil {
			tmp.WebSeeds[index] = webSeed.String()
		}
	}
	return json.Marshal(tmp)
}

// TorrentMetadataInfo is the content of a torrent in its metadata.
// Not documented in the wiki.
type TorrentMetadataInfo struct {
	Name      string                `json:"name"`       // Torrent name
	Files     []TorrentMetadataFile `json:"files"`      // Files of the torrent, in metadata order (the order AddNewTorrentsOptions.FilePriorities follows)
	TotalSize cunits.Bits           `json:"-"`          // Total size of the files (`length` on the wire)
	PieceSize cunits.Bits           `json:"-"`          // Piece size (`piece_length` on the wire)
	PiecesNum int                   `json:"pieces_num"` // Number of pieces
	Private   bool                  `json:"private"`    // True if the torrent is private
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentMetadataInfo (units, timestamps, sentinel values).
func (tmi *TorrentMetadataInfo) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentMetadataInfo
	tmp := struct {
		*mask
		// Custom unmarshaling
		TotalSize int64 `json:"length"`       // Total size of the files (bytes)
		PieceSize int64 `json:"piece_length"` // Piece size (bytes)
	}{
		mask: (*mask)(tmi),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	tmi.TotalSize = bitsFromBytes(tmp.TotalSize)
	tmi.PieceSize = bitsFromBytes(tmp.PieceSize)
	return
}

// MarshalJSON encodes TorrentMetadataInfo back into the server wire format (the reverse of UnmarshalJSON).
func (tmi TorrentMetadataInfo) MarshalJSON() ([]byte, error) {
	type mask TorrentMetadataInfo
	tmp := struct {
		mask
		// Custom marshaling
		TotalSize int64 `json:"length"`       // Total size of the files (bytes)
		PieceSize int64 `json:"piece_length"` // Piece size (bytes)
	}{
		mask:      mask(tmi),
		TotalSize: bitsToBytes(tmi.TotalSize),
		PieceSize: bitsToBytes(tmi.PieceSize),
	}
	return json.Marshal(tmp)
}

// TorrentMetadataFile is a file of a torrent in its metadata.
// Not documented in the wiki.
type TorrentMetadataFile struct {
	Path     string        `json:"path"`               // Path of the file within the torrent ('/' separated, including the root folder if any)
	Size     cunits.Bits   `json:"-"`                  // File size (`length` on the wire)
	Priority *FilePriority `json:"priority,omitempty"` // Priority the excluded file names preference gives to the file (qBittorrent ≥ 5.3, only while that preference is enabled; nil otherwise)
}

// UnmarshalJSON decodes the server wire format into the Go types of TorrentMetadataFile (units, timestamps, sentinel values).
func (tmf *TorrentMetadataFile) UnmarshalJSON(data []byte) (err error) {
	type mask TorrentMetadataFile
	tmp := struct {
		*mask
		// Custom unmarshaling
		Size int64 `json:"length"` // File size (bytes)
	}{
		mask: (*mask)(tmf),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	tmf.Size = bitsFromBytes(tmp.Size)
	return
}

// MarshalJSON encodes TorrentMetadataFile back into the server wire format (the reverse of UnmarshalJSON).
func (tmf TorrentMetadataFile) MarshalJSON() ([]byte, error) {
	type mask TorrentMetadataFile
	tmp := struct {
		mask
		// Custom marshaling
		Size int64 `json:"length"` // File size (bytes)
	}{
		mask: mask(tmf),
		Size: bitsToBytes(tmf.Size),
	}
	return json.Marshal(tmp)
}

// TorrentMetadataTracker is a tracker of a torrent in its metadata.
// Not documented in the wiki.
type TorrentMetadataTracker struct {
	URL  string `json:"url"`  // Tracker URL
	Tier int    `json:"tier"` // Tracker tier (lower tiers are tried first)
}

// FetchTorrentMetadata asks the server for the metadata of a torrent without adding it. source is a magnet
// URI, an info hash or an http(s) URL of a .torrent file; downloader optionally names the search plugin that
// downloads an http(s) URL (empty for the built-in downloader, an unknown plugin is a 400 HTTPError).
// The server answers asynchronously: call it again with the same source until metadata.Info is not nil, and
// bound that polling with a deadline: the server reports no failed download (an unreachable or missing http(s)
// URL keeps answering without metadata, each call retrying it; so does a URL that is not a .torrent file on
// qBittorrent 5.2, which 5.3 answers with a 415 HTTPError), nor a magnet URI whose peers never answer. The
// metadata then stays on the server, held for the session of the client, ready for AddNewTorrents (with the
// same source or metadata.MagnetURI(), see there) or SaveTorrentMetadata, until an AddNewTorrents of that
// source, even a failed one (except one whose FilePriorities the server refuses with a 400 HTTPError). The
// library percent-encodes the characters a URI cannot contain (spaces, non ASCII characters, "|", ...), which
// gives the same magnet URI or URL; AddNewTorrents sends an http(s) URL parsed from source (url.Parse) as the
// same text, but for an upper case scheme (lowered by url.Parse), an empty fragment (dropped), a second "#" in
// the fragment (escaped as %23), spaces ending the source (trimmed by
// FetchTorrentMetadata, kept by url.Parse and sent as %20), lower case percent-escapes in the host (written in
// upper case) and the characters url.URL escapes in a user information ("'", "(", ...): for these, add
// metadata.MagnetURI() instead.
// qBittorrent 5.2.0 to 5.3.0 decodes the percent-escapes of source a second time (fixed in 5.3.1): there, an
// escape encoding a magnet or URL delimiter (%26 for "&", %2B for "+", %25 for "%", ...) is turned into that
// delimiter, and AddNewTorrents does not match an http(s) source holding a percent-escape (its own, or one the
// library adds) with the metadata held for it (the server downloads the .torrent file again, and refuses
// AddNewTorrentsOptions.FilePriorities with a 400 HTTPError): pass metadata.MagnetURI() to AddNewTorrents instead.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/21015;
// downloader: https://github.com/qbittorrent/qBittorrent/pull/23163).
func (c *Client) FetchTorrentMetadata(ctx context.Context, source string, downloader string) (metadata TorrentMetadata, err error) {
	if strings.TrimSpace(source) == "" {
		err = fmt.Errorf("source cannot be empty")
		return
	}
	params := map[string]string{
		"source": escapeURLInvalidCharacters(strings.TrimSpace(source)),
	}
	if downloader != "" {
		params["downloader"] = downloader
	}
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "fetchMetadata", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// 200 with the metadata once known, 202 while it is being retrieved
	if err = c.requestExecute(req, &metadata, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// ParseTorrentMetadata returns the metadata of .torrent files (keyed by file name, see ReadTorrentFiles)
// without adding them. The server keeps the metadata, ready for AddNewTorrents (with metadata.MagnetURI())
// or SaveTorrentMetadata, until the torrent is added. The order of the result is not the order of files
// (the server stores the files in a hash table): match the entries by Hash.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/21015).
func (c *Client) ParseTorrentMetadata(ctx context.Context, files map[string][]byte) (metadata []TorrentMetadata, err error) {
	if len(files) == 0 {
		err = fmt.Errorf("no files provided")
		return
	}
	// build payload
	var payload bytes.Buffer
	mp := multipart.NewWriter(&payload)
	if err = writeTorrentFormFiles(mp, files); err != nil {
		err = fmt.Errorf("generating payload failed: %w", err)
		return
	}
	if err = mp.Close(); err != nil {
		err = fmt.Errorf("closing multipart writer failed: %w", err)
		return
	}
	// build request
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "parseMetadata", nil, &payload)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	req.Header.Set(contentTypeHeader, mp.FormDataContentType())
	// execute request
	if err = c.requestExecute(req, &metadata, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// SaveTorrentMetadata returns the .torrent file built from the metadata the server holds for source (the
// source given to FetchTorrentMetadata, or the hash of a ParseTorrentMetadata result). A hash or magnet URI
// whose metadata the server does not hold (yet) gives a 409 HTTPError, a source that is neither a hash, a
// magnet URI nor a fetched URL a 404 HTTPError. source is encoded as by FetchTorrentMetadata.
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/21015).
func (c *Client) SaveTorrentMetadata(ctx context.Context, source string) (torrentFile []byte, err error) {
	if strings.TrimSpace(source) == "" {
		err = fmt.Errorf("source cannot be empty")
		return
	}
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "saveMetadata", map[string]string{
		"source": escapeURLInvalidCharacters(strings.TrimSpace(source)),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// application/x-bittorrent
	if err = c.requestExecute(req, &torrentFile, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	torrent pieces availability
	(not documented in the wiki)
*/

// GetTorrentPiecesAvailability returns, for each piece of a torrent, the number of connected peers that
// have it (empty while the metadata is missing, and once the torrent has all its pieces).
// Not documented in the wiki (qBittorrent ≥ 5.2, https://github.com/qbittorrent/qBittorrent/pull/23741).
func (c *Client) GetTorrentPiecesAvailability(ctx context.Context, hash string) (availability []int, err error) {
	req, err := c.requestBuild(ctx, "GET", torrentsAPIName, "pieceAvailability", map[string]string{
		"hash": hash,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &availability, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	download torrent file
	(not documented in the wiki)
*/

// DownloadTorrentContentFile streams the content of the file index (TorrentContent.Index) of a torrent (a file
// of its content, not its .torrent file: see ExportTorrent). The caller must close content; reading it stops
// when ctx is cancelled, and when the Timeout of an http.Client given to WithHTTPClient expires (it also bounds
// the reading of the body: bound the download with ctx instead). The file must be complete (progress 1, a 409
// HTTPError otherwise); an ignored file the server reports complete because it shares its pieces with
// downloaded files is not on disk and gives a 500 HTTPError. Right after RenameTorrentFile or
// RenameTorrentFolder, qBittorrent 5.3 built with libtorrent ≥ 2.1 still reads the old path of the file until its
// next refresh of the torrent status (about 1.5 s, the refresh interval): it answers a 500 HTTPError meanwhile.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24135).
func (c *Client) DownloadTorrentContentFile(ctx context.Context, hash string, index int) (content io.ReadCloser, err error) {
	if index < 0 {
		err = fmt.Errorf("file index %d is negative", index)
		return
	}
	content, err = c.downloadTorrentContentFile(ctx, hash, strconv.Itoa(index))
	return
}

// DownloadTorrentContentFileByPath is DownloadTorrentContentFile for the file whose path within the torrent is
// filePath (TorrentContent.Path). A path the server reads as a file index can not be used: a decimal number of
// 32 bits, surrounding spaces ignored (QString::toInt), e.g. "12" or " 1".
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24135).
func (c *Client) DownloadTorrentContentFileByPath(ctx context.Context, hash string, filePath string) (content io.ReadCloser, err error) {
	if filePath == "" {
		err = fmt.Errorf("file path cannot be empty")
		return
	}
	if _, isIndex := strconv.ParseInt(strings.TrimSpace(filePath), 10, 32); isIndex == nil {
		err = fmt.Errorf("file path %q would be read as a file index by the server: use DownloadTorrentContentFile", filePath)
		return
	}
	content, err = c.downloadTorrentContentFile(ctx, hash, filePath)
	return
}

// downloadTorrentContentFile is the shared implementation of DownloadTorrentContentFile and
// DownloadTorrentContentFileByPath.
func (c *Client) downloadTorrentContentFile(ctx context.Context, hash string, file string) (content io.ReadCloser, err error) {
	// POST: qBittorrent ≤ 5.3.0 turns the "+" of a query string into spaces (file names)
	req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "downloadFile", map[string]string{
		"hash": hash,
		"file": file,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// streamed: the body is handed over
	if err = c.requestExecute(req, &content, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	new torrents payload helper
*/

func torrentAddGeneratePayload(files map[string][]byte, urls []*url.URL, options *AddNewTorrentsOptions) (payload bytes.Buffer, contentType string, err error) {
	mp := multipart.NewWriter(&payload)
	defer func() {
		if err == nil {
			if err = mp.Close(); err != nil {
				err = fmt.Errorf("closing multipart writer failed: %w", err)
			}
		}
	}()
	contentType = mp.FormDataContentType()
	// Add raw files
	if err = writeTorrentFormFiles(mp, files); err != nil {
		return
	}
	// Add URLs
	strURLs := make([]string, len(urls))
	for index, tURL := range urls {
		// check URL (named in the errors by its index, without its query: a tracker passkey, a token)
		if tURL == nil {
			err = fmt.Errorf("nil URL #%d", index)
			return
		}
		named := fmt.Sprintf("#%d %q", index, redactedURL(tURL.String()))
		switch tURL.Scheme {
		case "http", "https": // the server downloads them as given (an empty path is the root of the host)
			if tURL.Host == "" {
				err = fmt.Errorf("invalid URL %s: missing host", named)
				return
			}
		case magnetURIScheme:
			if tURL.Host != "" {
				err = fmt.Errorf("invalid URL %s: magnet URL should not have a host", named)
				return
			}
			if tURL.Path != "" {
				err = fmt.Errorf("invalid URL %s: magnet URL should not have a path", named)
				return
			}
			// the xt parameters as libtorrent reads them ("xt.1", "XT", ...)
			if topics, _ := magnetTopics(tURL.String()); len(topics) == 0 {
				err = fmt.Errorf("invalid URI %s: magnet URI should have an xt parameter", named)
				return
			}
		default: // no v5 server handles another scheme (bc://bt/ included): it would be read as a local file path
			err = fmt.Errorf("invalid URL %s: unsupported protocol", named)
			return
		}
		// url.URL.String escapes the path but writes RawQuery and Opaque as they are: a line break there
		// (a hand-built URL) would split the URL into two for the server, which reads one URL per line
		encoded := tURL.String()
		if strings.ContainsFunc(encoded, isASCIIControl) {
			err = fmt.Errorf("invalid URL %s: contains a control character", named)
			return
		}
		if tURL.Scheme != magnetURIScheme {
			// sent as FetchTorrentMetadata sends it (the same URL): qBittorrent ≥ 5.3.1 finds the metadata it holds for
			// an http(s) source by the exact text (the spaces, non ASCII characters, "|", ... RawQuery holds as is),
			// the path and the fragment as given (see urlTextAsGiven)
			encoded = escapeURLInvalidCharacters(urlTextAsGiven(tURL))
		}
		strURLs[index] = encoded
	}
	if err = mp.WriteField("urls", strings.Join(strURLs, torrentAddURLSeparator)); err != nil {
		err = fmt.Errorf("writing urls to form field failed: %w", err)
		return
	}
	// Handles options
	if options == nil {
		return
	}
	if err = options.validate(); err != nil {
		err = fmt.Errorf("invalid options: %w", err)
		return
	}
	for _, field := range options.getFormFields() {
		if err = mp.WriteField(field[0], field[1]); err != nil {
			err = fmt.Errorf("writing %s to form field failed: %w", field[0], err)
			return
		}
	}
	return
}

// writeTorrentFormFiles validates the .torrent files and writes them as `torrents` form files. Each one must be
// a bencoded dictionary with an info dictionary (checked locally, as TorrentFileInfoHashes reads it: the server
// would refuse the file with a 415 only after adding what came before it); its name is free (the server only
// uses it to tell the files apart and in its error messages).
func writeTorrentFormFiles(mp *multipart.Writer, files map[string][]byte) (err error) {
	var mpw io.Writer
	for filename, content := range files {
		if len(content) == 0 {
			err = fmt.Errorf("file %q is empty", filename)
			return
		}
		if _, err = torrentInfoDictionary(content); err != nil {
			err = fmt.Errorf("file %q is not a torrent file: %w", filename, err)
			return
		}
		if mpw, err = createBtFormFile(mp, filename); err != nil {
			err = fmt.Errorf("creating form file %s failed: %w", filename, err)
			return
		}
		if _, err = mpw.Write(content); err != nil {
			err = fmt.Errorf("writing file %q content failed: %w", filename, err)
			return
		}
	}
	return
}

// validate checks the options values that the server would silently misinterpret.
func (options AddNewTorrentsOptions) validate() (err error) {
	for index, priority := range options.FilePriorities {
		if err = priority.validate(); err != nil {
			err = fmt.Errorf("invalid FilePriorities[%d]: %w", index, err)
			return
		}
	}
	if options.Downloader != nil && *options.Downloader == "" {
		err = fmt.Errorf("an empty Downloader is not valid (leave it nil to use the built-in downloader)")
		return
	}
	if err = validateTags(options.Tags); err != nil {
		err = fmt.Errorf("invalid Tags: %w", err)
		return
	}
	if options.Category != nil {
		if err = validateCategoryName(*options.Category); err != nil { // the server creates a missing category
			err = fmt.Errorf("invalid Category: %w", err)
			return
		}
	}
	if options.SSLParameters != nil {
		if err = options.SSLParameters.validate(); err != nil {
			err = fmt.Errorf("invalid SSLParameters: %w", err)
			return
		}
	}
	if options.UploadSpeedLimit != nil {
		if _, err = speedLimitParameter(*options.UploadSpeedLimit); err != nil {
			err = fmt.Errorf("invalid UploadSpeedLimit: %w", err)
			return
		}
	}
	if options.DownloadSpeedLimit != nil {
		if _, err = speedLimitParameter(*options.DownloadSpeedLimit); err != nil {
			err = fmt.Errorf("invalid DownloadSpeedLimit: %w", err)
			return
		}
	}
	if options.RatioLimit != nil {
		if err = validateRatioLimit(*options.RatioLimit); err != nil {
			err = fmt.Errorf("invalid RatioLimit: %w", err)
			return
		}
	}
	if options.SeedingTimeLimit != nil {
		if err = validateSeedingTimeLimit(*options.SeedingTimeLimit); err != nil {
			err = fmt.Errorf("invalid SeedingTimeLimit: %w", err)
			return
		}
	}
	if options.InactiveSeedingTimeLimit != nil {
		if err = validateSeedingTimeLimit(*options.InactiveSeedingTimeLimit); err != nil {
			err = fmt.Errorf("invalid InactiveSeedingTimeLimit: %w", err)
			return
		}
	}
	return
}

// getFormFields translates the options into ordered (name, value) form fields.
func (options AddNewTorrentsOptions) getFormFields() (fields [][2]string) {
	add := func(name, value string) {
		fields = append(fields, [2]string{name, value})
	}
	if options.SavePath != nil {
		add("savepath", *options.SavePath)
	}
	if options.DownloadPath != nil {
		add("downloadPath", *options.DownloadPath)
	}
	if options.UseDownloadPath != nil {
		add("useDownloadPath", strconv.FormatBool(*options.UseDownloadPath))
	}
	if options.Category != nil {
		add("category", *options.Category)
	}
	if options.Tags != nil {
		add("tags", strings.Join(options.Tags, tagListSeparator))
	}
	if options.SkipChecking != nil {
		// qBittorrent < v5.3 reads skip_checking, v5.3+ reads seedMode: send both
		add("skip_checking", strconv.FormatBool(*options.SkipChecking))
		add("seedMode", strconv.FormatBool(*options.SkipChecking))
	}
	if options.Stopped != nil {
		add("stopped", strconv.FormatBool(*options.Stopped))
	}
	if options.AddToTopOfQueue != nil {
		add("addToTopOfQueue", strconv.FormatBool(*options.AddToTopOfQueue))
	}
	if options.StopCondition != nil {
		add("stopCondition", string(*options.StopCondition))
	}
	if options.ContentLayout != nil {
		add("contentLayout", string(*options.ContentLayout))
	}
	if options.Rename != nil {
		add("rename", *options.Rename)
	}
	if options.UploadSpeedLimit != nil {
		add("upLimit", strconv.FormatInt(speedToLimit(*options.UploadSpeedLimit, speedLimitUnlimitedParameter), 10))
	}
	if options.DownloadSpeedLimit != nil {
		add("dlLimit", strconv.FormatInt(speedToLimit(*options.DownloadSpeedLimit, speedLimitUnlimitedParameter), 10))
	}
	if options.RatioLimit != nil {
		add("ratioLimit", strconv.FormatFloat(*options.RatioLimit, 'f', -1, 64))
	}
	if options.SeedingTimeLimit != nil {
		add("seedingTimeLimit", strconv.FormatInt(durationToMinutes(*options.SeedingTimeLimit), 10))
	}
	if options.InactiveSeedingTimeLimit != nil {
		add("inactiveSeedingTimeLimit", strconv.FormatInt(durationToMinutes(*options.InactiveSeedingTimeLimit), 10))
	}
	if options.ShareLimitAction != nil {
		add("shareLimitAction", string(*options.ShareLimitAction))
	}
	if options.ShareLimitsMode != nil {
		add("shareLimitsMode", string(*options.ShareLimitsMode))
	}
	if options.AutoTMM != nil {
		add("autoTMM", strconv.FormatBool(*options.AutoTMM))
	}
	if options.SequentialDownload != nil {
		add("sequentialDownload", strconv.FormatBool(*options.SequentialDownload))
	}
	if options.FirstLastPiecePriority != nil {
		add("firstLastPiecePrio", strconv.FormatBool(*options.FirstLastPiecePriority))
	}
	if options.ForceStart != nil {
		add("forced", strconv.FormatBool(*options.ForceStart))
	}
	if len(options.FilePriorities) > 0 {
		priorities := make([]string, len(options.FilePriorities))
		for index, priority := range options.FilePriorities {
			priorities[index] = strconv.Itoa(int(priority))
		}
		add("filePriorities", strings.Join(priorities, filePriorityListSeparator))
	}
	if options.Downloader != nil {
		add("downloader", *options.Downloader)
	}
	if options.SSLParameters != nil {
		add(sslCertificateParameter, options.SSLParameters.Certificate)
		add(sslPrivateKeyParameter, options.SSLParameters.PrivateKey)
		add(sslDHParamsParameter, options.SSLParameters.DHParams)
	}
	return
}
