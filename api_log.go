package qbtapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

/*
	Log
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#log
*/

const (
	logAPIName = "log"
)

/*
	Get log
*/

// LogMessageType represents the type of a log message.
type LogMessageType int

const (
	LogMessageTypeNormal   LogMessageType = 1 // Log::NORMAL
	LogMessageTypeInfo     LogMessageType = 2 // Log::INFO
	LogMessageTypeWarning  LogMessageType = 4 // Log::WARNING
	LogMessageTypeCritical LogMessageType = 8 // Log::CRITICAL
)

// String returns a human readable description of the value.
func (lmt LogMessageType) String() string {
	switch lmt {
	case LogMessageTypeNormal:
		return "normal"
	case LogMessageTypeInfo:
		return "info"
	case LogMessageTypeWarning:
		return "warning"
	case LogMessageTypeCritical:
		return "critical"
	default:
		return unknownEnumString(int64(lmt))
	}
}

// Ptr returns a pointer to a copy of the value, for the optional (pointer) fields of the API model.
func (lmt LogMessageType) Ptr() *LogMessageType {
	return &lmt
}

// LogEntry represents a single entry in the qBittorrent log.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-log
type LogEntry struct {
	ID        int            `json:"id"`      // ID of the message
	Message   string         `json:"message"` // Text of the message
	Timestamp time.Time      `json:"-"`       // Time of the message (seconds since epoch on the wire)
	Type      LogMessageType `json:"type"`    // Type of the message
}

// UnmarshalJSON implements json.Unmarshaler to convert the Unix timestamp into a time.Time.
func (le *LogEntry) UnmarshalJSON(data []byte) (err error) {
	type mask LogEntry
	tmp := struct {
		*mask
		Timestamp int64 `json:"timestamp"` // Seconds since epoch
	}{
		mask: (*mask)(le),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	le.Timestamp = timeFromUnix(tmp.Timestamp)
	return
}

// MarshalJSON implements json.Marshaler to convert the time.Time into a Unix timestamp.
func (le LogEntry) MarshalJSON() ([]byte, error) {
	type mask LogEntry
	tmp := struct {
		mask
		Timestamp int64 `json:"timestamp"` // Seconds since epoch
	}{
		mask:      mask(le),
		Timestamp: timeToUnix(le.Timestamp, timeNeverWireValue),
	}
	return json.Marshal(tmp)
}

// LogFilters contains optional filters for the GetLog request.
type LogFilters struct {
	Normal      *bool // Include normal messages (default: true)
	Info        *bool // Include info messages (default: true)
	Warning     *bool // Include warning messages (default: true)
	Critical    *bool // Include critical messages (default: true)
	LastKnownID *int  // Exclude messages with "message id" <= last_known_id (default: -1; a 32 bits int for the server)
}

func (lf LogFilters) getLowLevelRepr() (params map[string]string) {
	params = make(map[string]string, 5)
	if lf.Normal != nil {
		params["normal"] = strconv.FormatBool(*lf.Normal)
	}
	if lf.Info != nil {
		params["info"] = strconv.FormatBool(*lf.Info)
	}
	if lf.Warning != nil {
		params["warning"] = strconv.FormatBool(*lf.Warning)
	}
	if lf.Critical != nil {
		params["critical"] = strconv.FormatBool(*lf.Critical)
	}
	if lf.LastKnownID != nil {
		params["last_known_id"] = strconv.Itoa(*lf.LastKnownID)
	}
	return
}

// GetLog returns the qBittorrent log entries. filters are optional and can be nil. The server reads
// LastKnownID as a 32 bits int (a bigger one as -1, every entry): a value out of that range is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-log
func (c *Client) GetLog(ctx context.Context, filters *LogFilters) (entries []LogEntry, err error) {
	var params map[string]string
	if filters != nil {
		if filters.LastKnownID != nil {
			if err = checkInt32Parameter("LastKnownID", int64(*filters.LastKnownID)); err != nil {
				return
			}
		}
		params = filters.getLowLevelRepr()
	}
	req, err := c.requestBuild(ctx, "GET", logAPIName, "main", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &entries, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}

/*
	Get peer log
*/

// PeerLogEntry represents a single entry in the peer log: a peer that was blocked (IP filter, which
// includes the IPs banned with BanPeers, filtered or privileged port, ...) or a peer that libtorrent
// banned (e.g. for sending corrupt data).
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-peer-log
type PeerLogEntry struct {
	ID        int       `json:"id"`      // ID of the entry
	IP        string    `json:"ip"`      // IP of the peer
	Timestamp time.Time `json:"-"`       // Time of the entry (seconds since epoch on the wire)
	Blocked   bool      `json:"blocked"` // Whether or not the peer was blocked (false when libtorrent banned the peer)
	Reason    string    `json:"reason"`  // Reason of the block (e.g. "IP filter"), empty for a ban
}

// UnmarshalJSON implements json.Unmarshaler to convert the Unix timestamp into a time.Time.
func (ple *PeerLogEntry) UnmarshalJSON(data []byte) (err error) {
	type mask PeerLogEntry
	tmp := struct {
		*mask
		Timestamp int64 `json:"timestamp"` // Seconds since epoch
	}{
		mask: (*mask)(ple),
	}
	if err = json.Unmarshal(data, &tmp); err != nil {
		return
	}
	ple.Timestamp = timeFromUnix(tmp.Timestamp)
	return
}

// MarshalJSON implements json.Marshaler to convert the time.Time into a Unix timestamp.
func (ple PeerLogEntry) MarshalJSON() ([]byte, error) {
	type mask PeerLogEntry
	tmp := struct {
		mask
		Timestamp int64 `json:"timestamp"` // Seconds since epoch
	}{
		mask:      mask(ple),
		Timestamp: timeToUnix(ple.Timestamp, timeNeverWireValue),
	}
	return json.Marshal(tmp)
}

// PeerLogFilters contains optional filters for the GetPeerLog request.
type PeerLogFilters struct {
	LastKnownID *int // Exclude messages with "message id" <= last_known_id (default: -1; a 32 bits int for the server)
}

func (plf PeerLogFilters) getLowLevelRepr() (params map[string]string) {
	params = make(map[string]string, 1)
	if plf.LastKnownID != nil {
		params["last_known_id"] = strconv.Itoa(*plf.LastKnownID)
	}
	return
}

// GetPeerLog returns the peer log entries. filters are optional and can be nil. The server reads LastKnownID
// as a 32 bits int (a bigger one as -1, every entry): a value out of that range is refused.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-peer-log
func (c *Client) GetPeerLog(ctx context.Context, filters *PeerLogFilters) (entries []PeerLogEntry, err error) {
	var params map[string]string
	if filters != nil {
		if filters.LastKnownID != nil {
			if err = checkInt32Parameter("LastKnownID", int64(*filters.LastKnownID)); err != nil {
				return
			}
		}
		params = filters.getLowLevelRepr()
	}
	req, err := c.requestBuild(ctx, "GET", logAPIName, "peers", params, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	if err = c.requestExecute(req, &entries, true); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
