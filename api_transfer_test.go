package qbtapi

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hekmon/cunits/v3"
)

func TestTransferDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	atLeast51 := serverVersionAtLeast(t, c, ctx, 5, 1)
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)

	// ── global transfer info ────────────────────────────────
	info, err := c.GetGlobalTransferInfo(ctx)
	if err != nil {
		t.Fatalf("GetGlobalTransferInfo: %v", err)
	}
	if !slices.Contains([]ConnectionStatus{ConnectionStatusConnected, ConnectionStatusFirewalled, ConnectionStatusDisconnected}, info.ConnectionStatus) {
		t.Fatalf("GetGlobalTransferInfo returned an unexpected connection status %q", info.ConnectionStatus)
	}
	t.Logf("transfer info: dl=%v (limit %v), ul=%v (limit %v), session dl=%v ul=%v, dht=%d, status=%s",
		info.DownloadSpeed, info.DownloadSpeedLimit, info.UploadSpeed, info.UploadSpeedLimit, info.DownloadedSession, info.UploadedSession, info.DHTNodes, info.ConnectionStatus)
	raw, _ := getRawJSON(t, c, ctx, transferAPIName, "info", nil).(map[string]any)
	serverOnly, structOnly := diffKeys(raw, reflect.TypeOf(GlobalTransferInfo{}))
	expectedOnly := map[string]bool{"dl_info_speed": true, "dl_info_data": true, "up_info_speed": true, "up_info_data": true, "dl_rate_limit": true, "up_rate_limit": true}
	for _, key := range serverOnly {
		if !expectedOnly[key] { // the converted keys have no struct tag
			t.Errorf("transfer info key %q not mapped", key)
		}
	}
	for _, key := range structOnly {
		if atLeast51 || !strings.HasPrefix(key, "last_external_address_") {
			t.Errorf("transfer info field %q not sent by the server", key)
		}
	}
	var decoded GlobalTransferInfo
	decodeRaw(t, raw, &decoded)
	encoded := encodedKeys(t, decoded)
	if !atLeast51 { // keys added by qBittorrent 5.1, encoded as empty strings
		delete(encoded, "last_external_address_v4")
		delete(encoded, "last_external_address_v6")
	}
	if !reflect.DeepEqual(encoded, raw) {
		t.Errorf("transfer info not encoded back as sent:\n got %v\nwant %v", encoded, raw)
	}

	// ── alternative speed limits toggle round-trip ──────────
	originalAltState, err := c.GetAlternativeSpeedLimitsState(ctx)
	if err != nil {
		t.Fatalf("GetAlternativeSpeedLimitsState: %v", err)
	}
	t.Logf("alternative speed limits original state: %v", originalAltState)

	if err := c.ToggleAlternativeSpeedLimits(ctx); err != nil {
		t.Fatalf("ToggleAlternativeSpeedLimits: %v", err)
	}

	altStateAfterToggle, err := c.GetAlternativeSpeedLimitsState(ctx)
	if err != nil {
		t.Fatalf("GetAlternativeSpeedLimitsState (after toggle): %v", err)
	}
	if altStateAfterToggle == originalAltState {
		t.Fatalf("alternative speed limits state did not toggle: expected %v, got %v",
			!originalAltState, altStateAfterToggle)
	}

	// restore
	if err := c.ToggleAlternativeSpeedLimits(ctx); err != nil {
		t.Fatalf("ToggleAlternativeSpeedLimits (restore): %v", err)
	}
	altStateRestored, err := c.GetAlternativeSpeedLimitsState(ctx)
	if err != nil {
		t.Fatalf("GetAlternativeSpeedLimitsState (after restore): %v", err)
	}
	if altStateRestored != originalAltState {
		t.Fatalf("alternative speed limits state not restored: expected %v, got %v",
			originalAltState, altStateRestored)
	}

	// ── global speed limits round-trips ─────────────────────
	for _, tc := range []struct {
		name string
		get  func(context.Context) (Speed, error)
		set  func(context.Context, Speed) error
	}{
		{"download", c.GetGlobalDownloadLimit, c.SetGlobalDownloadLimit},
		{"upload", c.GetGlobalUploadLimit, c.SetGlobalUploadLimit},
	} {
		original, err := tc.get(ctx)
		if err != nil {
			t.Fatalf("global %s limit (original): %v", tc.name, err)
		}
		t.Logf("global %s limit original: %v", tc.name, original)
		for _, step := range []struct {
			set  Speed
			want Speed
		}{
			{SpeedFromBytes(102400), SpeedFromBytes(102400)}, // 100 KiB/s
			{SpeedFromBytes(1500), SpeedFromBytes(1024)},     // the server stores whole KiB/s
			{SpeedFromBytes(512), SpeedFromBytes(1024)},      // 1 KiB/s minimum
			{UnlimitedSpeedLimit(), UnlimitedSpeedLimit()},
			{Speed{}, UnlimitedSpeedLimit()}, // 0 means no limit
		} {
			if err := tc.set(ctx, step.set); err != nil {
				t.Fatalf("setting global %s limit to %v: %v", tc.name, step.set, err)
			}
			got, err := tc.get(ctx)
			if err != nil {
				t.Fatalf("global %s limit (after set): %v", tc.name, err)
			}
			if got != step.want {
				t.Errorf("global %s limit: set %v, got %v, want %v", tc.name, step.set, got, step.want)
			}
		}
		// restore
		if err := tc.set(ctx, original); err != nil {
			t.Fatalf("restoring global %s limit: %v", tc.name, err)
		}
		if restored, err := tc.get(ctx); err != nil || restored != original {
			t.Fatalf("global %s limit not restored: expected %v, got %v (%v)", tc.name, original, restored, err)
		}
	}

	// ── set alternative speed limits state (then restore) ───
	t.Run("set_speed_limits_mode", func(t *testing.T) {
		original, err := c.GetAlternativeSpeedLimitsState(ctx)
		if err != nil {
			t.Fatalf("GetAlternativeSpeedLimitsState: %v", err)
		}
		defer func() {
			if err := c.SetAlternativeSpeedLimitsState(ctx, original); err != nil {
				t.Errorf("restoring alternative speed limits state: %v", err)
			}
		}()
		for _, want := range []bool{!original, original, !original} {
			if err := c.SetAlternativeSpeedLimitsState(ctx, want); err != nil {
				t.Fatalf("SetAlternativeSpeedLimitsState(%v): %v", want, err)
			}
			if got, err := c.GetAlternativeSpeedLimitsState(ctx); err != nil || got != want {
				t.Fatalf("alternative speed limits state: want %v, got %v (%v)", want, got, err)
			}
		}
	})

	// ── get / set the four speed limits (qBittorrent ≥ 5.3) ─
	t.Run("speed_limits", func(t *testing.T) {
		original, err := c.GetSpeedLimits(ctx)
		if !atLeast53 {
			if !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("GetSpeedLimits before 5.3: expected a 404 HTTPError, got %v", err)
			}
			if err = c.SetSpeedLimits(ctx, original); !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("SetSpeedLimits before 5.3: expected a 404 HTTPError, got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("GetSpeedLimits: %v", err)
		}
		raw, _ := getRawJSON(t, c, ctx, transferAPIName, "getSpeedLimits", nil).(map[string]any)
		if encoded := encodedKeys(t, original); !reflect.DeepEqual(encoded, raw) {
			t.Errorf("speed limits: encoded %v, server sent %v", encoded, raw)
		}
		defer func() {
			if err := c.SetSpeedLimits(ctx, original); err != nil {
				t.Errorf("restoring speed limits: %v", err)
			}
			if restored, err := c.GetSpeedLimits(ctx); err != nil || restored != original {
				t.Errorf("speed limits not restored: %+v (%v)", restored, err)
			}
		}()
		kib := func(n float64) Speed { return Speed{cunits.Speed{Bits: cunits.ImportInBytes(n * 1024)}} }
		want := SpeedLimits{UploadSpeedLimit: kib(100), DownloadSpeedLimit: UnlimitedSpeedLimit(), AlternativeUploadSpeedLimit: kib(30), AlternativeDownloadSpeedLimit: kib(40)}
		if err := c.SetSpeedLimits(ctx, want); err != nil {
			t.Fatalf("SetSpeedLimits: %v", err)
		}
		got, err := c.GetSpeedLimits(ctx)
		if err != nil {
			t.Fatalf("GetSpeedLimits (after set): %v", err)
		}
		if got != want {
			t.Errorf("speed limits: want %+v, got %+v", want, got)
		}
		if prefs, err := c.GetApplicationPreferences(ctx); err != nil || *prefs.UpLimit != 100*1024 || *prefs.AltDlLimit != 40*1024 {
			t.Errorf("speed limits not reflected in the preferences (%v)", err)
		}
	})

	// ── pause / resume the session (qBittorrent ≥ 5.3) ──────
	t.Run("session_pause_resume", func(t *testing.T) {
		if !atLeast53 {
			if err := c.PauseSession(ctx); !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("PauseSession before 5.3: expected a 404 HTTPError, got %v", err)
			}
			if err := c.ResumeSession(ctx); !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("ResumeSession before 5.3: expected a 404 HTTPError, got %v", err)
			}
			return
		}
		sessionPaused := func() bool {
			data, err := c.GetMainDataDelta(ctx, 0)
			if err != nil || data.ServerState == nil || data.ServerState.SessionPaused == nil {
				t.Fatalf("GetMainDataDelta (session state): %v", err)
			}
			return *data.ServerState.SessionPaused
		}
		if sessionPaused() {
			t.Fatal("session already paused")
		}
		defer func() { _ = c.ResumeSession(ctx) }()
		if err := c.PauseSession(ctx); err != nil {
			t.Fatalf("PauseSession: %v", err)
		}
		if !sessionPaused() {
			t.Error("session not paused after PauseSession")
		}
		if err := c.ResumeSession(ctx); err != nil {
			t.Fatalf("ResumeSession: %v", err)
		}
		if sessionPaused() {
			t.Error("session still paused after ResumeSession")
		}
	})

	// ── ban peers (then restore the banned IPs) ─────────────
	prefs, err := c.GetApplicationPreferences(ctx)
	if err != nil || prefs.BannedIPs == nil {
		t.Fatalf("GetApplicationPreferences (banned IPs): %v", err)
	}
	originalBanned := *prefs.BannedIPs
	defer func() {
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{BannedIPs: String(originalBanned)}); err != nil {
			t.Fatalf("restoring banned IPs: %v", err)
		}
		if prefs, err := c.GetApplicationPreferences(ctx); err != nil || *prefs.BannedIPs != originalBanned {
			t.Fatalf("banned IPs not restored: %q (%v)", *prefs.BannedIPs, err)
		}
	}()
	if err := c.BanPeers(ctx, []string{"192.0.2.10:5678", "[2001:db8::10]:6881"}); err != nil {
		t.Fatalf("BanPeers: %v", err)
	}
	if prefs, err = c.GetApplicationPreferences(ctx); err != nil {
		t.Fatalf("GetApplicationPreferences (after ban): %v", err)
	}
	banned := strings.Split(*prefs.BannedIPs, "\n")
	if !slices.Contains(banned, "192.0.2.10") || !slices.Contains(banned, "2001:db8::10") {
		t.Errorf("banned peers not in banned_IPs: %q", *prefs.BannedIPs)
	}
}
