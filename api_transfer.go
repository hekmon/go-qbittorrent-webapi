package qbtapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/hekmon/cunits/v3"
)

/*
	Transfer info
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#transfer-info
*/

const (
	transferAPIName = "transfer"
	// separator of the peers list of the ban peers endpoint
	peerListSeparator = "|"
)

/*
	Get global transfer info
*/

// ConnectionStatus is the connection status of the server.
type ConnectionStatus string

const (
	ConnectionStatusConnected    ConnectionStatus = "connected"    // Listening and incoming connections were received
	ConnectionStatusFirewalled   ConnectionStatus = "firewalled"   // Listening but no incoming connection was received yet
	ConnectionStatusDisconnected ConnectionStatus = "disconnected" // Not listening
)

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (cs ConnectionStatus) Ptr() *ConnectionStatus {
	return &cs
}

// GlobalTransferInfo contains the global transfer information.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-global-transfer-info
type GlobalTransferInfo struct {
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
}

// UnmarshalJSON decodes through ServerStateDelta, the single place where the transfer info wire values are
// converted (shared with the sync/maindata server state).
func (gti *GlobalTransferInfo) UnmarshalJSON(data []byte) (err error) {
	var delta ServerStateDelta
	if err = json.Unmarshal(data, &delta); err != nil {
		return
	}
	var state ServerState
	delta.ApplyTo(&state)
	*gti = GlobalTransferInfo{
		DownloadSpeed:         state.DownloadSpeed,
		DownloadedSession:     state.DownloadedSession,
		UploadSpeed:           state.UploadSpeed,
		UploadedSession:       state.UploadedSession,
		DownloadSpeedLimit:    state.DownloadSpeedLimit,
		UploadSpeedLimit:      state.UploadSpeedLimit,
		DHTNodes:              state.DHTNodes,
		ConnectionStatus:      state.ConnectionStatus,
		LastExternalAddressV4: state.LastExternalAddressV4,
		LastExternalAddressV6: state.LastExternalAddressV6,
	}
	return
}

// MarshalJSON encodes through ServerStateDelta.
func (gti GlobalTransferInfo) MarshalJSON() ([]byte, error) {
	return json.Marshal(ServerStateDelta{
		DownloadSpeed:         &gti.DownloadSpeed,
		DownloadedSession:     &gti.DownloadedSession,
		UploadSpeed:           &gti.UploadSpeed,
		UploadedSession:       &gti.UploadedSession,
		DownloadSpeedLimit:    &gti.DownloadSpeedLimit,
		UploadSpeedLimit:      &gti.UploadSpeedLimit,
		DHTNodes:              &gti.DHTNodes,
		ConnectionStatus:      &gti.ConnectionStatus,
		LastExternalAddressV4: &gti.LastExternalAddressV4,
		LastExternalAddressV6: &gti.LastExternalAddressV6,
	})
}

// GetGlobalTransferInfo returns info you usually see in qBt status bar.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-global-transfer-info
func (c *Client) GetGlobalTransferInfo(ctx context.Context) (info GlobalTransferInfo, err error) {
	req, err := c.requestBuild(ctx, "GET", transferAPIName, "info", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &info, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Get alternative speed limits state
*/

// GetAlternativeSpeedLimitsState returns true if alternative speed limits are enabled.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-alternative-speed-limits-state
func (c *Client) GetAlternativeSpeedLimitsState(ctx context.Context) (enabled bool, err error) {
	req, err := c.requestBuild(ctx, "GET", transferAPIName, "speedLimitsMode", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var raw string
	if err = c.requestExecute(req, &raw, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	switch raw {
	case "1":
		enabled = true
	case "0":
		enabled = false
	default:
		err = fmt.Errorf("unexpected speed limits mode value: %q", raw)
	}
	return
}

/*
	Toggle alternative speed limits
*/

// ToggleAlternativeSpeedLimits toggles the alternative speed limits.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#toggle-alternative-speed-limits
func (c *Client) ToggleAlternativeSpeedLimits(ctx context.Context) (err error) {
	req, err := c.requestBuild(ctx, "POST", transferAPIName, "toggleSpeedLimitsMode", nil, nil)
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
	Global speed limits
*/

// GetGlobalDownloadLimit returns the current global download speed limit: the alternative limit when the
// alternative speed limits are enabled, the regular one otherwise. UnlimitedSpeedLimit() if no limit is applied.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-global-download-limit
func (c *Client) GetGlobalDownloadLimit(ctx context.Context) (limit Speed, err error) {
	if limit, err = c.getGlobalSpeedLimit(ctx, "downloadLimit"); err != nil {
		err = fmt.Errorf("getting download limit failed: %w", err)
	}
	return
}

// SetGlobalDownloadLimit sets the current global download speed limit (the alternative limit when the
// alternative speed limits are enabled, the regular one otherwise). UnlimitedSpeedLimit() (or a zero Speed)
// removes the limit. The server stores limits in whole KiB/s: the value is truncated to a multiple of 1024
// bytes/s (a value of 1024 bytes/s or less becomes 1024 bytes/s); a limit above 2147483647 bytes/s is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-global-download-limit
func (c *Client) SetGlobalDownloadLimit(ctx context.Context, limit Speed) (err error) {
	if err = c.setGlobalSpeedLimit(ctx, "setDownloadLimit", limit); err != nil {
		err = fmt.Errorf("setting download limit failed: %w", err)
	}
	return
}

// GetGlobalUploadLimit returns the current global upload speed limit: the alternative limit when the
// alternative speed limits are enabled, the regular one otherwise. UnlimitedSpeedLimit() if no limit is applied.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-global-upload-limit
func (c *Client) GetGlobalUploadLimit(ctx context.Context) (limit Speed, err error) {
	if limit, err = c.getGlobalSpeedLimit(ctx, "uploadLimit"); err != nil {
		err = fmt.Errorf("getting upload limit failed: %w", err)
	}
	return
}

// SetGlobalUploadLimit sets the current global upload speed limit (the alternative limit when the
// alternative speed limits are enabled, the regular one otherwise). UnlimitedSpeedLimit() (or a zero Speed)
// removes the limit. The server stores limits in whole KiB/s: the value is truncated to a multiple of 1024
// bytes/s (a value of 1024 bytes/s or less becomes 1024 bytes/s); a limit above 2147483647 bytes/s is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#set-global-upload-limit
func (c *Client) SetGlobalUploadLimit(ctx context.Context, limit Speed) (err error) {
	if err = c.setGlobalSpeedLimit(ctx, "setUploadLimit", limit); err != nil {
		err = fmt.Errorf("setting upload limit failed: %w", err)
	}
	return
}

// getGlobalSpeedLimit reads a text/plain limit (bytes/s, 0 if unlimited).
func (c *Client) getGlobalSpeedLimit(ctx context.Context, methodName string) (limit Speed, err error) {
	req, err := c.requestBuild(ctx, "GET", transferAPIName, methodName, nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	var raw string
	if err = c.requestExecute(req, &raw, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	bytesPerSecond, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		err = fmt.Errorf("parsing limit %q failed: %w", raw, err)
		return
	}
	limit = speedFromLimit(bytesPerSecond)
	return
}

// setGlobalSpeedLimit sends a limit in bytes/s (speedLimitUnlimitedParameter for no limit).
func (c *Client) setGlobalSpeedLimit(ctx context.Context, methodName string, limit Speed) (err error) {
	limitParameter, err := speedLimitParameter(limit)
	if err != nil {
		err = fmt.Errorf("invalid limit: %w", err)
		return
	}
	req, err := c.requestBuild(ctx, "POST", transferAPIName, methodName, map[string]string{
		"limit": limitParameter,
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
	Ban peers
*/

// BanPeers bans the given peers. Each peer must be "ip:port", an IP address (not a host name) and a port from 1
// to 65535, an IPv6 address in brackets ("[2001:db8::1]:6881"): the server silently ignores an entry it cannot
// read this way (no port, port 0, a host name). The whole IP address is banned, whatever the port (added to the
// banned_IPs preference, see ApplicationPreferences.BannedIPs). Multiple peers can be banned at once. A peer
// containing "|" is refused (the server splits the list on it).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#ban-peers
func (c *Client) BanPeers(ctx context.Context, peers []string) (err error) {
	for _, peer := range peers {
		if strings.Contains(peer, peerListSeparator) {
			err = fmt.Errorf("peer %q contains %q, the separator of the list", peer, peerListSeparator)
			return
		}
	}
	req, err := c.requestBuild(ctx, "POST", transferAPIName, "banPeers", map[string]string{
		"peers": strings.Join(peers, peerListSeparator),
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
	Set alternative speed limits state (not documented in the wiki)
*/

// SetAlternativeSpeedLimitsState enables (true) or disables (false) the alternative speed limits. Unlike
// ToggleAlternativeSpeedLimits, the result does not depend on the current state.
// Not documented in the wiki (qBittorrent ≥ 5.0).
func (c *Client) SetAlternativeSpeedLimitsState(ctx context.Context, enabled bool) (err error) {
	mode := "0"
	if enabled {
		mode = "1"
	}
	req, err := c.requestBuild(ctx, "POST", transferAPIName, "setSpeedLimitsMode", map[string]string{
		"mode": mode,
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
	Speed limits (not documented in the wiki)
*/

// SpeedLimits contains the regular and the alternative global speed limits, whichever is currently applied
// (not documented in the wiki, qBittorrent ≥ 5.3). UnlimitedSpeedLimit() means no limit (0 on the wire).
type SpeedLimits struct {
	UploadSpeedLimit              Speed `json:"-"` // Regular global upload speed limit
	DownloadSpeedLimit            Speed `json:"-"` // Regular global download speed limit
	AlternativeUploadSpeedLimit   Speed `json:"-"` // Alternative global upload speed limit
	AlternativeDownloadSpeedLimit Speed `json:"-"` // Alternative global download speed limit
}

// UnmarshalJSON implements json.Unmarshaler (limits in bytes/s, 0 for no limit).
func (sl *SpeedLimits) UnmarshalJSON(data []byte) (err error) {
	var tmp struct {
		UpLimit    int64 `json:"up_limit"`     // bytes/s, 0 if unlimited
		DlLimit    int64 `json:"dl_limit"`     // bytes/s, 0 if unlimited
		AltUpLimit int64 `json:"alt_up_limit"` // bytes/s, 0 if unlimited
		AltDlLimit int64 `json:"alt_dl_limit"` // bytes/s, 0 if unlimited
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	sl.UploadSpeedLimit = speedFromLimit(tmp.UpLimit)
	sl.DownloadSpeedLimit = speedFromLimit(tmp.DlLimit)
	sl.AlternativeUploadSpeedLimit = speedFromLimit(tmp.AltUpLimit)
	sl.AlternativeDownloadSpeedLimit = speedFromLimit(tmp.AltDlLimit)
	return
}

// MarshalJSON implements json.Marshaler (the reverse of UnmarshalJSON).
func (sl SpeedLimits) MarshalJSON() ([]byte, error) {
	return json.Marshal(sl.wireValues())
}

func (sl SpeedLimits) wireValues() map[string]int64 {
	return map[string]int64{
		"up_limit":     speedToLimit(sl.UploadSpeedLimit, 0),
		"dl_limit":     speedToLimit(sl.DownloadSpeedLimit, 0),
		"alt_up_limit": speedToLimit(sl.AlternativeUploadSpeedLimit, 0),
		"alt_dl_limit": speedToLimit(sl.AlternativeDownloadSpeedLimit, 0),
	}
}

// GetSpeedLimits returns the regular and the alternative global speed limits.
// Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24134).
func (c *Client) GetSpeedLimits(ctx context.Context) (limits SpeedLimits, err error) {
	req, err := c.requestBuild(ctx, "GET", transferAPIName, "getSpeedLimits", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &limits, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

// SetSpeedLimits sets the four global speed limits at once (the server requires all of them).
// UnlimitedSpeedLimit() (or a zero Speed) removes a limit; a limit above 2147483647 bytes/s is refused (the
// server stores limits in 32 bits ints). The server stores the limits in whole KiB/s, as SetGlobalDownloadLimit:
// 1 to 1024 bytes/s become 1024, a larger value is truncated to a multiple of 1024 (read them back for the exact
// values). Older servers answer with a 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24134).
func (c *Client) SetSpeedLimits(ctx context.Context, limits SpeedLimits) (err error) {
	parameters := make(map[string]string, 4)
	for key, limit := range map[string]Speed{
		"up_limit":     limits.UploadSpeedLimit,
		"dl_limit":     limits.DownloadSpeedLimit,
		"alt_up_limit": limits.AlternativeUploadSpeedLimit,
		"alt_dl_limit": limits.AlternativeDownloadSpeedLimit,
	} {
		if parameters[key], err = speedLimitParameter(limit); err != nil {
			err = fmt.Errorf("invalid %s: %w", key, err)
			return
		}
	}
	req, err := c.requestBuild(ctx, "POST", transferAPIName, "setSpeedLimits", parameters, nil)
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
	Session state (not documented in the wiki)
*/

// PauseSession pauses the whole BitTorrent session (every torrent stops transferring, their own state is
// kept). The state is reported by ServerState.SessionPaused (sync main data). Older servers answer with a
// 404 HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24269).
func (c *Client) PauseSession(ctx context.Context) (err error) {
	return c.sessionStateAction(ctx, "pauseSession")
}

// ResumeSession resumes the BitTorrent session paused by PauseSession. Older servers answer with a 404
// HTTPError.
// Not documented in the wiki (qBittorrent ≥ 5.3, https://github.com/qbittorrent/qBittorrent/pull/24269).
func (c *Client) ResumeSession(ctx context.Context) (err error) {
	return c.sessionStateAction(ctx, "resumeSession")
}

func (c *Client) sessionStateAction(ctx context.Context, methodName string) (err error) {
	req, err := c.requestBuild(ctx, "POST", transferAPIName, methodName, nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, nil, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
