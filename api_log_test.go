package qbtapi

import (
	"context"
	"net/url"
	"reflect"
	"testing"
	"time"
)

func TestLogDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()

	// ── get log (no filters) ────────────────────────────────
	entries, err := c.GetLog(ctx, nil)
	if err != nil {
		t.Fatalf("GetLog: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("GetLog returned no entry (the server always logs its start)")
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

	// ── get log with filters ────────────────────────────────
	filtered, err := c.GetLog(ctx, &LogFilters{
		Normal:   Bool(true),
		Info:     Bool(false),
		Warning:  Bool(false),
		Critical: Bool(false),
	})
	if err != nil {
		t.Fatalf("GetLog (filtered): %v", err)
	}
	t.Logf("filtered log entries (normal only): %d", len(filtered))
	for _, e := range filtered {
		if e.Type != LogMessageTypeNormal {
			t.Fatalf("expected only normal messages, got type %s", e.Type)
		}
	}
	lastID := entries[len(entries)-1].ID
	newer, err := c.GetLog(ctx, &LogFilters{LastKnownID: Int(lastID)})
	if err != nil {
		t.Fatalf("GetLog (last known id): %v", err)
	}
	for _, e := range newer {
		if e.ID <= lastID {
			t.Errorf("GetLog (last known id %d): got entry %d", lastID, e.ID)
		}
	}

	// ── get peer log (a blocked peer produces an entry) ─────
	t.Run("peer_log", func(t *testing.T) {
		const (
			magnet    = "magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c&dn=Big+Buck+Bunny"
			hash      = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
			blockedIP = "192.0.2.77" // documentation range (RFC 5737)
		)
		before, err := c.GetPeerLog(ctx, nil)
		if err != nil {
			t.Fatalf("GetPeerLog: %v", err)
		}
		lastKnownID := -1
		if len(before) > 0 {
			lastKnownID = before[len(before)-1].ID
		}
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil || prefs.BannedIPs == nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		originalBanned := *prefs.BannedIPs
		_ = c.DeleteTorrents(ctx, []string{hash}, true)
		defer func() {
			_ = c.DeleteTorrents(ctx, []string{hash}, true)
			if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{BannedIPs: String(originalBanned)}); err != nil {
				t.Fatalf("restoring banned IPs: %v", err)
			}
		}()
		magnetURL, err := url.Parse(magnet)
		if err != nil {
			t.Fatalf("parsing magnet: %v", err)
		}
		if _, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnetURL}, &AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
			t.Fatal("magnet not listed")
		}
		if err := c.BanPeers(ctx, []string{blockedIP + ":6881"}); err != nil {
			t.Fatalf("BanPeers: %v", err)
		}
		if _, err := c.AddTorrentPeers(ctx, []string{hash}, []string{blockedIP + ":6881"}); err != nil {
			t.Fatalf("AddTorrentPeers: %v", err)
		}
		var found *PeerLogEntry
		deadline := time.Now().Add(10 * time.Second)
		for found == nil && time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			peerEntries, err := c.GetPeerLog(ctx, &PeerLogFilters{LastKnownID: Int(lastKnownID)})
			if err != nil {
				t.Fatalf("GetPeerLog (last known id): %v", err)
			}
			for i, entry := range peerEntries {
				if entry.ID <= lastKnownID {
					t.Errorf("GetPeerLog (last known id %d): got entry %d", lastKnownID, entry.ID)
				}
				if entry.IP == blockedIP {
					found = &peerEntries[i]
				}
			}
		}
		if found == nil {
			t.Fatalf("no peer log entry for the blocked peer %s (the server did not report the block)", blockedIP)
		}
		t.Logf("peer log entry: %+v", *found)
		if !found.Blocked || found.Reason == "" || found.Timestamp.IsZero() || time.Since(found.Timestamp) > time.Minute {
			t.Errorf("unexpected peer log entry %+v", *found)
		}
		raw, _ := getRawJSON(t, c, ctx, logAPIName, "peers", map[string]string{"last_known_id": "-1"}).([]any)
		var decoded PeerLogEntry
		decodeRaw(t, raw[len(raw)-1], &decoded)
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw[len(raw)-1]) {
			t.Errorf("peer log entry not encoded back as sent:\n got %v\nwant %v", encoded, raw[len(raw)-1])
		}
	})
}
