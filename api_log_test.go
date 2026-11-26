package qbtapi

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

// logEntryIDs returns the IDs of log entries.
func logEntryIDs(entries []LogEntry) (ids []int) {
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return
}

// peerLogEntryIDs returns the IDs of peer log entries.
func peerLogEntryIDs(entries []PeerLogEntry) (ids []int) {
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return
}

func TestLogDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()

	// ── get log (no filters) ────────────────────────────────
	entries, err := c.GetLog(ctx, nil)
	if err != nil {
		t.Fatalf("GetLog: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("GetLog returned %d entries (the server always logs its start)", len(entries))
	}
	t.Logf("log entries: %d", len(entries))
	for i, e := range entries {
		if e.Timestamp.IsZero() || e.Timestamp.After(time.Now().Add(time.Minute)) {
			t.Errorf("log[%d]: unexpected timestamp %v", i, e.Timestamp)
		}
		if e.Type.String() == "" || e.Type.String()[0] >= '0' && e.Type.String()[0] <= '9' {
			t.Errorf("log[%d]: unknown message type %d", i, e.Type)
		}
		if i < 3 {
			t.Logf("log[%d]: id=%d type=%s ts=%v msg=%q", i, e.ID, e.Type, e.Timestamp, e.Message)
		}
	}
	raw, _ := getRawJSON(t, c, ctx, logAPIName, "main", map[string]string{"last_known_id": "-1"}).([]any)
	if len(raw) > 0 {
		var decoded LogEntry
		decodeRaw(t, raw[0], &decoded)
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw[0]) {
			t.Errorf("log entry not encoded back as sent:\n got %v\nwant %v", encoded, raw[0])
		}
	}

	// ── last known ID: exactly the entries after it ─────────
	middle := entries[len(entries)/2-1].ID
	newer, err := c.GetLog(ctx, &LogFilters{LastKnownID: Int(middle)})
	if err != nil {
		t.Fatalf("GetLog (last known id): %v", err)
	}
	wantNewer := logEntryIDs(entries[len(entries)/2:])
	if got := logEntryIDs(newer); len(got) < len(wantNewer) || !slices.Equal(got[:len(wantNewer)], wantNewer) || slices.Contains(got, middle) {
		t.Errorf("GetLog (last known id %d): entries %v, want %v (and the ones logged since)", middle, got, wantNewer)
	}

	// ── filters by message type (a critical message produced by an invalid IP filter file) ─
	t.Run("type_filters", func(t *testing.T) {
		filterFile := os.Getenv("QBT_TEST_INVALID_IP_FILTER")
		if filterFile == "" {
			t.Skip("set QBT_TEST_INVALID_IP_FILTER (a .p2b file, as seen by the server, that is not an IP filter) to produce a critical log message")
		}
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil || prefs.IPFilterEnabled == nil || prefs.IPFilterPath == nil {
			t.Fatalf("GetApplicationPreferences (IP filter): %v", err)
		}
		restore := ApplicationPreferences{IPFilterEnabled: prefs.IPFilterEnabled, IPFilterPath: prefs.IPFilterPath}
		defer func() {
			if err := c.SetApplicationPreferences(ctx, restore); err != nil {
				t.Fatalf("restoring the IP filter: %v", err)
			}
			if after, err := c.GetApplicationPreferences(ctx); err != nil || *after.IPFilterEnabled != *restore.IPFilterEnabled || *after.IPFilterPath != *restore.IPFilterPath {
				t.Errorf("IP filter not restored (%v)", err)
			}
		}()
		// the server fails to parse it: "Parsing Error: The filter file is not a valid PeerGuardian P2B file."
		if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{IPFilterEnabled: Bool(true), IPFilterPath: String(filterFile)}); err != nil {
			t.Fatalf("SetApplicationPreferences (invalid IP filter): %v", err)
		}
		var all []LogEntry
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if all, err = c.GetLog(ctx, nil); err != nil {
				t.Fatalf("GetLog: %v", err)
			}
			if slices.ContainsFunc(all, func(e LogEntry) bool { return e.Type == LogMessageTypeCritical }) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no critical message logged after loading the invalid IP filter %s", filterFile)
			}
		}
		lastID := all[len(all)-1].ID
		byType := map[LogMessageType][]int{}
		for _, entry := range all {
			byType[entry.Type] = append(byType[entry.Type], entry.ID)
		}
		types := []LogMessageType{LogMessageTypeNormal, LogMessageTypeInfo, LogMessageTypeWarning, LogMessageTypeCritical}
		// filtered returns the IDs of the entries GetLog returns with the types of wanted only (up to lastID)
		filtered := func(wanted func(LogMessageType) bool) (ids []int, logTypes []LogMessageType) {
			t.Helper()
			entries, err := c.GetLog(ctx, &LogFilters{Normal: Bool(wanted(LogMessageTypeNormal)), Info: Bool(wanted(LogMessageTypeInfo)),
				Warning: Bool(wanted(LogMessageTypeWarning)), Critical: Bool(wanted(LogMessageTypeCritical))})
			if err != nil {
				t.Fatalf("GetLog (filtered): %v", err)
			}
			for _, entry := range entries {
				if entry.ID <= lastID {
					ids, logTypes = append(ids, entry.ID), append(logTypes, entry.Type)
				}
			}
			return
		}
		for _, only := range types {
			ids, _ := filtered(func(logType LogMessageType) bool { return logType == only })
			if !slices.Equal(ids, byType[only]) {
				t.Errorf("GetLog with only the %s messages: %v, want %v", only, ids, byType[only])
			}
			ids, gotTypes := filtered(func(logType LogMessageType) bool { return logType != only })
			var want []int
			for _, entry := range all {
				if entry.Type != only {
					want = append(want, entry.ID)
				}
			}
			if !slices.Equal(ids, want) || slices.Contains(gotTypes, only) {
				t.Errorf("GetLog without the %s messages: %v, want %v", only, ids, want)
			}
		}
		t.Logf("log entries by type: %d normal, %d info, %d warning, %d critical", len(byType[LogMessageTypeNormal]),
			len(byType[LogMessageTypeInfo]), len(byType[LogMessageTypeWarning]), len(byType[LogMessageTypeCritical]))
	})

	// ── get peer log (blocked peers produce entries) ────────
	t.Run("peer_log", func(t *testing.T) {
		// a torrent nobody has, stopped: the server only blocks the peers added to it
		data, hash := generatedTorrentFile("qbtapi-peer-log-" + strconv.FormatInt(time.Now().UnixNano(), 10))
		blockedIPs := []string{"192.0.2.77", "192.0.2.78"} // documentation range (RFC 5737)
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil || prefs.BannedIPs == nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		originalBanned := *prefs.BannedIPs
		defer func() {
			_ = c.DeleteTorrents(ctx, []string{hash}, true)
			if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{BannedIPs: String(originalBanned)}); err != nil {
				t.Fatalf("restoring banned IPs: %v", err)
			}
		}()
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{"peer-log.torrent": data}, nil, &AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
			t.Fatal("torrent not listed")
		}
		var banned []string
		for _, ip := range blockedIPs {
			banned = append(banned, ip+":6881")
		}
		if err := c.BanPeers(ctx, banned); err != nil {
			t.Fatalf("BanPeers: %v", err)
		}
		// one blocked peer after the other: their entries, in that order
		var blocked []PeerLogEntry
		for _, ip := range blockedIPs {
			if _, err := c.AddTorrentPeers(ctx, []string{hash}, []string{ip + ":6881"}); err != nil {
				t.Fatalf("AddTorrentPeers(%s): %v", ip, err)
			}
			var found *PeerLogEntry
			for deadline := time.Now().Add(10 * time.Second); found == nil && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				peerEntries, err := c.GetPeerLog(ctx, nil)
				if err != nil {
					t.Fatalf("GetPeerLog: %v", err)
				}
				for i := len(peerEntries) - 1; i >= 0; i-- {
					if peerEntries[i].IP == ip {
						found = &peerEntries[i]
						break
					}
				}
			}
			if found == nil {
				t.Fatalf("no peer log entry for the blocked peer %s (the server did not report the block)", ip)
			}
			t.Logf("peer log entry: %+v", *found)
			if !found.Blocked || found.Reason == "" || found.Timestamp.IsZero() || time.Since(found.Timestamp) > time.Minute {
				t.Errorf("unexpected peer log entry %+v", *found)
			}
			blocked = append(blocked, *found)
		}
		if blocked[1].ID <= blocked[0].ID {
			t.Fatalf("peer log entries out of order: %+v", blocked)
		}
		// last known ID: only the entries after it
		after, err := c.GetPeerLog(ctx, &PeerLogFilters{LastKnownID: Int(blocked[0].ID)})
		if err != nil {
			t.Fatalf("GetPeerLog (last known id): %v", err)
		}
		ids := peerLogEntryIDs(after)
		if !slices.Contains(ids, blocked[1].ID) || slices.ContainsFunc(ids, func(id int) bool { return id <= blocked[0].ID }) {
			t.Errorf("GetPeerLog (last known id %d): entries %v, want the ones after it (%d among them)", blocked[0].ID, ids, blocked[1].ID)
		}
		if after, err = c.GetPeerLog(ctx, &PeerLogFilters{LastKnownID: Int(blocked[1].ID)}); err != nil ||
			slices.ContainsFunc(after, func(e PeerLogEntry) bool { return e.ID <= blocked[1].ID }) {
			t.Errorf("GetPeerLog (last known id %d): entries %v (%v)", blocked[1].ID, peerLogEntryIDs(after), err)
		}
		raw, _ := getRawJSON(t, c, ctx, logAPIName, "peers", map[string]string{"last_known_id": "-1"}).([]any)
		var decoded PeerLogEntry
		decodeRaw(t, raw[len(raw)-1], &decoded)
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw[len(raw)-1]) {
			t.Errorf("peer log entry not encoded back as sent:\n got %v\nwant %v", encoded, raw[len(raw)-1])
		}
	})
}
