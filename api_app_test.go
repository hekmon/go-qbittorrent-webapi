package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// getRawJSON fetches an endpoint and decodes its raw JSON body as a generic value.
func getRawJSON(t *testing.T, c *Client, ctx context.Context, apiName, methodName string, params map[string]string) (raw any) {
	t.Helper()
	req, err := c.requestBuild(ctx, "GET", apiName, methodName, params, nil)
	if err != nil {
		t.Fatalf("building %s/%s request: %v", apiName, methodName, err)
	}
	var body []byte
	if err = c.requestExecute(req, &body, true); err != nil {
		t.Fatalf("executing %s/%s request: %v", apiName, methodName, err)
	}
	if err = json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decoding %s/%s body: %v", apiName, methodName, err)
	}
	return
}

// getRawText fetches a text/plain endpoint (GET, no parameter) and returns its raw body.
func getRawText(t *testing.T, c *Client, ctx context.Context, apiName, methodName string) (raw string) {
	t.Helper()
	req, err := c.requestBuild(ctx, "GET", apiName, methodName, nil, nil)
	if err != nil {
		t.Fatalf("building %s/%s request: %v", apiName, methodName, err)
	}
	if err = c.requestExecute(req, &raw, true); err != nil {
		t.Fatalf("executing %s/%s request: %v", apiName, methodName, err)
	}
	return
}

// serverVersion returns the server application version.
func serverVersion(t *testing.T, c *Client, ctx context.Context) (version Version) {
	t.Helper()
	version, err := c.GetApplicationVersion(ctx)
	if err != nil {
		t.Fatalf("GetApplicationVersion: %v", err)
	}
	return
}

// jsonTagNames returns the JSON keys declared by the struct tags of a type (fields tagged "-" excluded).
func jsonTagNames(structType reflect.Type) (names []string) {
	for i := 0; i < structType.NumField(); i++ {
		name := strings.Split(structType.Field(i).Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return
}

// versionGate is the range of server versions sending a key: since is inclusive, before is exclusive
// (empty means unbounded).
type versionGate struct {
	since  Version
	before Version
}

// includes reports whether version is in the range of the gate.
func (vg versionGate) includes(version Version) bool {
	return version.AtLeast(vg.since) && (vg.before == "" || !version.AtLeast(vg.before))
}

// preferencesVersionGates lists the preferences not sent by every qBittorrent v5 server
// (derived from appcontroller.cpp of each release).
var preferencesVersionGates = map[string]versionGate{
	"ignore_ssl_errors":                          {since: "5.0.1"},
	"add_trackers_from_url_enabled":              {since: "5.1.0"},
	"add_trackers_url":                           {since: "5.1.0"},
	"add_trackers_url_list":                      {since: "5.1.0"},
	"announce_port":                              {since: "5.1.0"},
	"confirm_torrent_deletion":                   {since: "5.1.0"},
	"confirm_torrent_recheck":                    {since: "5.1.0"},
	"save_statistics_interval":                   {since: "5.1.0"},
	"status_bar_external_ip":                     {since: "5.1.0"},
	"hostname_cache_ttl":                         {since: "5.2.0"},
	"resolve_peer_host_names":                    {since: "5.2.0"},
	"web_ui_api_key":                             {since: "5.2.0"},
	"confirm_remove_all_tags":                    {since: "5.3.0"},
	"confirm_remove_tracker_from_all_torrents":   {since: "5.3.0"},
	"enable_multi_connections_from_same_peer_id": {since: "5.3.0"},
	"i2p_inbound_length_variance":                {since: "5.3.0"},
	"i2p_outbound_length_variance":               {since: "5.3.0"},
	"i2p_pex_enabled":                            {since: "5.3.0"},
	"mail_notification_encryption_type":          {since: "5.3.0"},
	"max_outstanding_block_requests":             {since: "5.3.0"},
	"remove_torrent_file_backup":                 {since: "5.3.0"},
	"seeding_outgoing_connections":               {since: "5.3.0"},
	"share_limits_mode":                          {since: "5.3.0"},
	"shutdown_timeout":                           {since: "5.3.0"},
	"start_paused":                               {since: "5.3.0"},
	"store_search_job_results":                   {since: "5.3.0"},
	"store_search_jobs":                          {since: "5.3.0"},
	"torrent_files_backup_dir":                   {since: "5.3.0"},
	"torrent_files_backup_enabled":               {since: "5.3.0"},
	"torrent_files_finished_backup_dir":          {since: "5.3.0"},
	"torrent_files_finished_backup_dir_enabled":  {since: "5.3.0"},
	"web_ui_sessions_count_limit":                {since: "5.3.0"},
	"webtorrent_stun_server":                     {since: "5.3.0"},
	"use_subcategories":                          {before: "5.2.0"},
	"export_dir":                                 {before: "5.3.0"},
	"export_dir_fin":                             {before: "5.3.0"},
	"mail_notification_ssl_enabled":              {before: "5.3.0"},
	"web_ui_password":                            {since: "99.0.0"}, // write-only: never sent
}

// diffKeys compares the keys a server sent with the struct tags of the type decoding them:
// serverOnly are unmapped keys, structOnly are tags the server did not send.
func diffKeys(raw map[string]any, structType reflect.Type) (serverOnly, structOnly []string) {
	tags := jsonTagNames(structType)
	for key := range raw {
		if !slices.Contains(tags, key) {
			serverOnly = append(serverOnly, key)
		}
	}
	for _, tag := range tags {
		if _, found := raw[tag]; !found {
			structOnly = append(structOnly, tag)
		}
	}
	sort.Strings(serverOnly)
	sort.Strings(structOnly)
	return
}

// specialCharsValue contains characters that are corrupted if a form value is not url encoded
// (`+` becomes a space, `%XX` is decoded, `&` and `=` split the form).
const specialCharsValue = `a+b %41 100% c&d=e;f "q" é`

func TestApplicationDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()

	// ── version (the raw answer "v5.3.1" parsed, the "v" dropped) ─
	ver, err := c.GetApplicationVersion(ctx)
	if err != nil {
		t.Fatalf("GetApplicationVersion: %v", err)
	}
	rawVersion := getRawText(t, c, ctx, applicationAPIName, "version")
	if canonical, err := ParseVersion(rawVersion); err != nil || ver != canonical || !strings.HasPrefix(rawVersion, "v") ||
		strings.HasPrefix(string(ver), "v") || ver.Major() != 5 {
		t.Fatalf("GetApplicationVersion: %q for the server answer %q (%v)", ver, rawVersion, err)
	}
	t.Logf("version: %s", ver)

	// ── api version ─────────────────────────────────────────
	apiVer, err := c.GetAPIVersion(ctx)
	if err != nil {
		t.Fatalf("GetAPIVersion: %v", err)
	}
	rawAPIVersion := getRawText(t, c, ctx, applicationAPIName, "webapiVersion")
	if canonical, err := ParseVersion(rawAPIVersion); err != nil || apiVer != canonical || apiVer.Major() != 2 {
		t.Fatalf("GetAPIVersion: %q for the server answer %q (%v)", apiVer, rawAPIVersion, err)
	}
	t.Logf("api version: %s", apiVer)

	// ── supported versions ──────────────────────────────────
	// the servers of the test matrix are within the supported range declared by the library constants,
	// compared numerically (the WebAPI 2.11 of qBittorrent 5.0 is older than its 2.16, unlike the strings "2.9"
	// and "2.11")
	if !ver.AtLeast(MinSupportedQBittorrentVersion) {
		t.Errorf("server version %s is older than MinSupportedQBittorrentVersion %s", ver, MinSupportedQBittorrentVersion)
	}
	if !apiVer.AtLeast(MinSupportedWebAPIVersion) {
		t.Errorf("server WebAPI version %s is older than MinSupportedWebAPIVersion %s", apiVer, MinSupportedWebAPIVersion)
	}
	if ver.Compare(LatestTestedQBittorrentVersion) > 0 || apiVer.Compare(LatestTestedWebAPIVersion) > 0 {
		t.Logf("server %s (WebAPI %s) is newer than the newest tested release %s (WebAPI %s)",
			ver, apiVer, LatestTestedQBittorrentVersion, LatestTestedWebAPIVersion)
	}
	if ver == LatestTestedQBittorrentVersion && apiVer != LatestTestedWebAPIVersion {
		t.Errorf("qBittorrent %s reports WebAPI %s, LatestTestedWebAPIVersion says %s", ver, apiVer, LatestTestedWebAPIVersion)
	}
	if ver == MinSupportedQBittorrentVersion && apiVer != MinSupportedWebAPIVersion {
		t.Errorf("qBittorrent %s reports WebAPI %s, MinSupportedWebAPIVersion says %s", ver, apiVer, MinSupportedWebAPIVersion)
	}
	// E11: the newest version of the test matrix (QBT_TEST_LATEST_VERSION, set by scripts/test-matrix.sh) is
	// LatestTestedQBittorrentVersion, and its oldest one (QBT_TEST_OLDEST_VERSION) MinSupportedQBittorrentVersion:
	// the constants follow the matrix (their WebAPI checked above on those servers)
	if latest := os.Getenv("QBT_TEST_LATEST_VERSION"); latest != "" && Version(latest) != LatestTestedQBittorrentVersion {
		t.Errorf("the newest version of the test matrix is %s, LatestTestedQBittorrentVersion says %s", latest, LatestTestedQBittorrentVersion)
	}
	if oldest := os.Getenv("QBT_TEST_OLDEST_VERSION"); oldest != "" && Version(oldest) != MinSupportedQBittorrentVersion {
		t.Errorf("the oldest version of the test matrix is %s, MinSupportedQBittorrentVersion says %s", oldest, MinSupportedQBittorrentVersion)
	}

	// ── build info ──────────────────────────────────────────
	buildInfo, err := c.GetBuildInfo(ctx)
	if err != nil {
		t.Fatalf("GetBuildInfo: %v", err)
	}
	validateBuildInfo(t, buildInfo)
	t.Logf("build info: %+v", buildInfo)

	// ── default save path ───────────────────────────────────
	savePath, err := c.GetDefaultSavePath(ctx)
	if err != nil {
		t.Fatalf("GetDefaultSavePath: %v", err)
	}
	if savePath == "" {
		t.Fatal("GetDefaultSavePath returned empty string")
	}
	t.Logf("default save path: %s", savePath)

	// ── preferences round-trip ──────────────────────────────
	t.Run("preferences_round_trip", func(t *testing.T) {
		// get current prefs
		prefsBefore, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if prefsBefore.WebUISessionTimeout == nil {
			t.Fatal("WebUISessionTimeout is nil in fetched preferences")
		}

		originalTimeout := *prefsBefore.WebUISessionTimeout
		testTimeout := originalTimeout + 1

		// set a new value
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{
			WebUISessionTimeout: Int(testTimeout),
		}); err != nil {
			t.Fatalf("SetApplicationPreferences: %v", err)
		}

		// verify the change stuck
		prefsAfter, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences (after set): %v", err)
		}
		if prefsAfter.WebUISessionTimeout == nil {
			t.Fatal("WebUISessionTimeout is nil after set")
		}
		if *prefsAfter.WebUISessionTimeout != testTimeout {
			t.Fatalf("expected WebUISessionTimeout=%d, got %d",
				testTimeout, *prefsAfter.WebUISessionTimeout)
		}

		// restore original value
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{
			WebUISessionTimeout: Int(originalTimeout),
		}); err != nil {
			t.Fatalf("restoring WebUISessionTimeout: %v", err)
		}
		prefsRestored, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences (after restore): %v", err)
		}
		if prefsRestored.WebUISessionTimeout == nil || *prefsRestored.WebUISessionTimeout != originalTimeout {
			t.Fatalf("WebUISessionTimeout not restored to %d", originalTimeout)
		}
	})

	// ── preferences special characters round-trip ──────────
	t.Run("preferences_special_characters", func(t *testing.T) {
		prefsBefore, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if prefsBefore.AutorunEnabled == nil || *prefsBefore.AutorunEnabled {
			t.Skip("autorun is enabled (or unknown) on the server: not touching autorun_program")
		}
		if prefsBefore.AutorunProgram == nil {
			t.Fatal("AutorunProgram is nil in fetched preferences")
		}
		originalProgram := *prefsBefore.AutorunProgram

		// set a value containing characters altered by a non encoded form body
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{
			AutorunProgram: String(specialCharsValue),
		}); err != nil {
			t.Fatalf("SetApplicationPreferences: %v", err)
		}
		prefsAfter, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences (after set): %v", err)
		}
		if prefsAfter.AutorunProgram == nil || *prefsAfter.AutorunProgram != specialCharsValue {
			t.Errorf("autorun_program mismatch: want %q, got %v", specialCharsValue, prefsAfter.AutorunProgram)
		}

		// restore original value
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{
			AutorunProgram: String(originalProgram),
		}); err != nil {
			t.Fatalf("restoring AutorunProgram: %v", err)
		}
		prefsRestored, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences (after restore): %v", err)
		}
		if prefsRestored.AutorunProgram == nil || *prefsRestored.AutorunProgram != originalProgram {
			t.Fatalf("autorun_program not restored: want %q, got %v", originalProgram, prefsRestored.AutorunProgram)
		}
	})

	// ── preferences keys: every key mapped, no dead field ───
	t.Run("preferences_keys", func(t *testing.T) {
		version := serverVersion(t, c, ctx)
		raw, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
		serverOnly, structOnly := diffKeys(raw, reflect.TypeOf(ApplicationPreferences{}))
		if len(serverOnly) > 0 {
			t.Errorf("preferences sent by the server but not mapped: %v", serverOnly)
		}
		for _, key := range structOnly {
			gate, gated := preferencesVersionGates[key]
			if !gated {
				t.Errorf("preference %q not sent by the server and not version gated", key)
			} else if gate.includes(version) {
				t.Errorf("preference %q should be sent by this server version (%v)", key, gate)
			}
		}
		for key, gate := range preferencesVersionGates {
			if _, sent := raw[key]; sent && !gate.includes(version) {
				t.Errorf("preference %q sent although its version gate is %v", key, gate)
			}
		}
		// every key decoded is encoded back with the same value
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		encoded := encodedKeys(t, prefs)
		for key, want := range raw {
			got, found := encoded[key]
			if !found {
				t.Errorf("preference %q not encoded back", key)
				continue
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("preference %q: encoded %v, server sent %v", key, got, want)
			}
		}
		t.Logf("%d preferences mapped, %d version gated fields absent on %v", len(raw), len(structOnly), version)
	})

	// ── preferences full round trip ─────────────────────────
	t.Run("preferences_full_round_trip", func(t *testing.T) {
		before, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if err = c.SetApplicationPreferences(ctx, prefs); err != nil {
			t.Fatalf("SetApplicationPreferences (all the preferences): %v", err)
		}
		after, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
		for key, want := range before {
			if got := after[key]; !reflect.DeepEqual(got, want) {
				t.Errorf("preference %q changed by the round trip: %v -> %v", key, want, got)
			}
		}
		if len(after) != len(before) {
			t.Errorf("preferences count changed by the round trip: %d -> %d", len(before), len(after))
		}
	})

	// ── preferences targeted changes ────────────────────────
	t.Run("preferences_targeted", func(t *testing.T) {
		version := serverVersion(t, c, ctx)
		atLeast52 := version.AtLeast("5.2")
		atLeast53 := version.AtLeast("5.3")
		original, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		before, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
		defer func() {
			if err := c.SetApplicationPreferences(ctx, original); err != nil {
				t.Fatalf("restoring the preferences: %v", err)
			}
			after, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
			for key, want := range before {
				if got := after[key]; !reflect.DeepEqual(got, want) {
					t.Errorf("preference %q not restored: %v instead of %v", key, got, want)
				}
			}
		}()
		get := func() (prefs ApplicationPreferences) {
			t.Helper()
			var err error
			if prefs, err = c.GetApplicationPreferences(ctx); err != nil {
				t.Fatalf("GetApplicationPreferences: %v", err)
			}
			return
		}
		set := func(prefs ApplicationPreferences) {
			t.Helper()
			if err := c.SetApplicationPreferences(ctx, prefs); err != nil {
				t.Fatalf("SetApplicationPreferences: %v", err)
			}
		}
		// replacement keys of the removed start_paused_enabled / create_subfolder_enabled
		layout := ContentLayoutSubfolder
		if *original.TorrentContentLayout == layout {
			layout = ContentLayoutNoSubfolder
		}
		condition := StopConditionMetadataReceived
		if *original.TorrentStopCondition == condition {
			condition = StopConditionFilesChecked
		}
		set(ApplicationPreferences{
			AddStoppedEnabled:    Bool(!*original.AddStoppedEnabled),
			TorrentContentLayout: layout.Ptr(),
			TorrentStopCondition: condition.Ptr(),
		})
		if prefs := get(); *prefs.AddStoppedEnabled == *original.AddStoppedEnabled || *prefs.TorrentContentLayout != layout || *prefs.TorrentStopCondition != condition {
			t.Errorf("add_stopped_enabled / torrent_content_layout / torrent_stop_condition not applied: %v %v %v",
				*prefs.AddStoppedEnabled, *prefs.TorrentContentLayout, *prefs.TorrentStopCondition)
		}
		// share ratio limit: enabled + value, then the value alone
		set(ApplicationPreferences{MaxRatioEnabled: Bool(true), MaxRatio: Float64(1.5)})
		if prefs := get(); !*prefs.MaxRatioEnabled || *prefs.MaxRatio != 1.5 {
			t.Errorf("max ratio enabled + value: got enabled=%v ratio=%v", *prefs.MaxRatioEnabled, *prefs.MaxRatio)
		}
		set(ApplicationPreferences{MaxRatio: Float64(2.5)})
		if prefs, want := get(), map[bool]float64{true: 2.5, false: 1.5}[atLeast52]; *prefs.MaxRatio != want {
			t.Errorf("max ratio value alone: got %v, want %v (applied alone only by qBittorrent ≥ 5.2)", *prefs.MaxRatio, want)
		}
		set(ApplicationPreferences{MaxRatioEnabled: Bool(false), MaxRatio: Float64(3)})
		if prefs := get(); *prefs.MaxRatioEnabled || *prefs.MaxRatio != NoRatioLimit {
			t.Errorf("max ratio disabled: got enabled=%v ratio=%v", *prefs.MaxRatioEnabled, *prefs.MaxRatio)
		}
		// seeding time limit (minutes on the wire)
		set(ApplicationPreferences{MaxSeedingTimeEnabled: Bool(true), MaxSeedingTime: Int(90)})
		if prefs := get(); !*prefs.MaxSeedingTimeEnabled || *prefs.MaxSeedingTime != 90 {
			t.Errorf("max seeding time: got enabled=%v minutes=%v", *prefs.MaxSeedingTimeEnabled, *prefs.MaxSeedingTime)
		}
		// action of the share limits
		set(ApplicationPreferences{MaxRatioAct: MaxRatioActionEnableSuperSeeding.Ptr()})
		if prefs := get(); *prefs.MaxRatioAct != MaxRatioActionEnableSuperSeeding {
			t.Errorf("max_ratio_act: got %v", *prefs.MaxRatioAct)
		}
		// global download limit: bytes/s on the wire, same value as the transfer getter
		set(ApplicationPreferences{DlLimit: Int(1048576)})
		if prefs := get(); *prefs.DlLimit != 1048576 {
			t.Errorf("dl_limit: got %v bytes/s", *prefs.DlLimit)
		} else if alternative, err := c.GetAlternativeSpeedLimitsState(ctx); err == nil && !alternative {
			if limit, err := c.GetGlobalDownloadLimit(ctx); err != nil || limit != SpeedFromBytes(1048576) {
				t.Errorf("dl_limit 1 MiB/s: global download limit %v (%v)", limit, err)
			}
		}
		// scheduler times: an hour is only applied together with its minute
		set(ApplicationPreferences{ScheduleFromHour: Int(3), ScheduleFromMin: Int(15)})
		if prefs := get(); *prefs.ScheduleFromHour != 3 || *prefs.ScheduleFromMin != 15 {
			t.Errorf("scheduler start time: got %v:%v", *prefs.ScheduleFromHour, *prefs.ScheduleFromMin)
		}
		set(ApplicationPreferences{ScheduleFromHour: Int(5)}) // C9: the hour alone is ignored
		if prefs := get(); *prefs.ScheduleFromHour != 3 || *prefs.ScheduleFromMin != 15 {
			t.Errorf("scheduler start hour alone: got %v:%v, want 3:15 (not applied without its minute)", *prefs.ScheduleFromHour, *prefs.ScheduleFromMin)
		}
		// enums serialized as strings
		removeOption := TorrentContentRemoveMoveToTrash
		if *original.TorrentContentRemoveOption == removeOption {
			removeOption = TorrentContentRemoveDelete
		}
		set(ApplicationPreferences{TorrentContentRemoveOption: removeOption.Ptr()})
		if prefs := get(); *prefs.TorrentContentRemoveOption != removeOption {
			t.Errorf("torrent_content_remove_option: got %v", *prefs.TorrentContentRemoveOption)
		}
		if atLeast53 {
			set(ApplicationPreferences{MailNotificationEncryptionType: SMTPEncryptionSTARTTLS.Ptr(), ShareLimitsMode: ShareLimitsModeMatchAll.Ptr()})
			if prefs := get(); *prefs.MailNotificationEncryptionType != SMTPEncryptionSTARTTLS || *prefs.ShareLimitsMode != ShareLimitsModeMatchAll {
				t.Errorf("mail_notification_encryption_type / share_limits_mode: got %v %v", *prefs.MailNotificationEncryptionType, *prefs.ShareLimitsMode)
			}
		} else if original.ExportDir == nil || original.MailNotificationSSLEnabled == nil {
			t.Errorf("export_dir / mail_notification_ssl_enabled missing before 5.3")
		}
	})

	// ── cookies round-trip ──────────────────────────────────
	t.Run("preferences_scan_dirs_clear", func(t *testing.T) {
		before, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if before.ScanDirs == nil {
			t.Fatalf("scan_dirs not sent by the server")
		}
		original := *before.ScanDirs
		defer func() {
			restore := original
			if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{ScanDirs: &restore}); err != nil {
				t.Errorf("restoring scan_dirs: %v", err)
			}
		}()
		// watch a folder (an existing one: /downloads)
		watched := map[string]any{"/downloads": float64(1)}
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{ScanDirs: &watched}); err != nil {
			t.Fatalf("SetApplicationPreferences (watch): %v", err)
		}
		after, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if after.ScanDirs == nil || len(*after.ScanDirs) != 1 || (*after.ScanDirs)["/downloads"] != float64(1) {
			t.Fatalf("scan_dirs after watch: %v", after.ScanDirs)
		}
		// an empty map clears every watched folder
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{ScanDirs: &map[string]any{}}); err != nil {
			t.Fatalf("SetApplicationPreferences (clear): %v", err)
		}
		cleared, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if cleared.ScanDirs == nil || len(*cleared.ScanDirs) != 0 {
			t.Fatalf("scan_dirs after clear: %v", cleared.ScanDirs)
		}
	})

	// ── preferences the server would apply wrongly, refused before any request ─
	// a share limit enabled without its value (qBittorrent ≤ 5.1 reads the absent value as 0, every seeding
	// torrent at its limit), WebUI credentials qBittorrent ≥ 5.2 refuses in the middle of the update (the keys it
	// applies before them, such as max_active_downloads, staying applied): nothing changes on the server
	t.Run("preferences_refused_client_side", func(t *testing.T) {
		watched := []string{"max_ratio_enabled", "max_ratio", "max_seeding_time_enabled", "max_seeding_time",
			"max_inactive_seeding_time_enabled", "max_inactive_seeding_time", "web_ui_username", "max_active_downloads"}
		before, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
		original, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		pass := os.Getenv("QBT_PASS")
		defer func() {
			// restore whatever an accepted update would have changed (the password only if it is known)
			restore := ApplicationPreferences{MaxRatioEnabled: original.MaxRatioEnabled, MaxRatio: original.MaxRatio,
				MaxSeedingTimeEnabled: original.MaxSeedingTimeEnabled, MaxSeedingTime: original.MaxSeedingTime,
				MaxInactiveSeedingTimeEnabled: original.MaxInactiveSeedingTimeEnabled, MaxInactiveSeedingTime: original.MaxInactiveSeedingTime,
				WebUIUsername: original.WebUIUsername, MaxActiveDownloads: original.MaxActiveDownloads}
			if pass != "" {
				restore.WebUIPassword = String(pass)
			}
			if err := c.SetApplicationPreferences(ctx, restore); err != nil {
				t.Errorf("restoring the preferences: %v", err)
			}
		}()
		changedDownloads := Int(*original.MaxActiveDownloads + 1)
		refused := map[string]ApplicationPreferences{
			"ratio limit without value":          {MaxRatioEnabled: Bool(true)},
			"seeding time limit without value":   {MaxSeedingTimeEnabled: Bool(true)},
			"inactive time limit without value":  {MaxInactiveSeedingTimeEnabled: Bool(true)},
			"short username after another key":   {MaxActiveDownloads: changedDownloads, WebUIUsername: String("ab")},
			"username with a colon":              {MaxActiveDownloads: changedDownloads, WebUIUsername: String("a:bc")},
			"short password (2 UTF-16 units x2)": {MaxActiveDownloads: changedDownloads, WebUIPassword: String("\U0001F600\U0001F600")},
		}
		for name, prefs := range refused {
			if prefs.WebUIPassword != nil && pass == "" {
				continue // the password could not be restored
			}
			err := c.SetApplicationPreferences(ctx, prefs)
			var httpErr HTTPError
			if err == nil || errors.As(err, &httpErr) {
				t.Errorf("%s: expected a client-side refusal, got %v", name, err)
			}
			after, _ := getRawJSON(t, c, ctx, applicationAPIName, "preferences", nil).(map[string]any)
			for _, key := range watched {
				if !reflect.DeepEqual(after[key], before[key]) {
					t.Errorf("%s: preference %q changed: %v -> %v", name, key, before[key], after[key])
				}
			}
		}
		// the password is unchanged: a fresh login still works
		if pass != "" {
			if err := newTestClientWithAuth(t, PasswordAuth(os.Getenv("QBT_USER"), pass)).Login(ctx); err != nil {
				t.Errorf("login after the refused password: %v", err)
			}
		}
	})

	// ── endpoints not documented in the wiki ────────────────
	t.Run("directory_content", func(t *testing.T) {
		paths, err := c.GetDirectoryContent(ctx, "/", DirectoryContentDirs)
		if err != nil {
			t.Fatalf("GetDirectoryContent: %v", err)
		}
		if !slices.Contains(paths, "/downloads") || !slices.Contains(paths, "/tmp") {
			t.Fatalf("GetDirectoryContent(/, dirs): %v", paths)
		}
		files, err := c.GetDirectoryContent(ctx, "/", DirectoryContentFiles)
		if err != nil || slices.Contains(files, "/downloads") {
			t.Fatalf("GetDirectoryContent(/, files): %v (%v)", files, err)
		}
		if _, err = c.GetDirectoryContent(ctx, "/qbtapi_no_such_dir", ""); !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("GetDirectoryContent on a missing directory: expected a 404 HTTPError, got %v", err)
		}
		if _, err = c.GetDirectoryContent(ctx, "relative", ""); err == nil {
			t.Fatal("GetDirectoryContent accepted a relative path")
		}
		entries, err := c.GetDirectoryContentWithMetadata(ctx, "/", "")
		if !serverVersionAtLeast(t, c, ctx, 5, 2) {
			if err == nil {
				t.Fatal("GetDirectoryContentWithMetadata before 5.2: expected an error")
			}
			return
		}
		if err != nil {
			t.Fatalf("GetDirectoryContentWithMetadata: %v", err)
		}
		var foundDir bool
		for _, entry := range entries {
			if entry.Name == "downloads" {
				foundDir = entry.Type == DirectoryEntryDir && !entry.LastModificationDate.IsZero()
			}
		}
		if !foundDir {
			t.Errorf("GetDirectoryContentWithMetadata: downloads dir not found in %+v", entries)
		}
		rawEntries, _ := getRawJSON(t, c, ctx, applicationAPIName, "getDirectoryContent", map[string]string{"dirPath": "/", "withMetadata": "true"}).([]any)
		if encoded := encodedKeys(t, map[string]any{"e": entries}); !reflect.DeepEqual(encoded["e"], rawEntries) {
			t.Errorf("directory entries: encoded %v, server sent %v", encoded["e"], rawEntries)
		}
	})

	t.Run("network_interfaces", func(t *testing.T) {
		interfaces, err := c.GetNetworkInterfaces(ctx)
		if err != nil || len(interfaces) == 0 {
			t.Fatalf("GetNetworkInterfaces: %v (%v)", interfaces, err)
		}
		all, err := c.GetNetworkInterfaceAddresses(ctx, "")
		if err != nil || len(all) == 0 {
			t.Fatalf("GetNetworkInterfaceAddresses (all): %v (%v)", all, err)
		}
		for _, iface := range interfaces {
			addresses, err := c.GetNetworkInterfaceAddresses(ctx, iface.ID)
			if err != nil || len(addresses) == 0 {
				t.Fatalf("GetNetworkInterfaceAddresses(%q): %v (%v)", iface.ID, addresses, err)
			}
			for _, address := range addresses {
				if !slices.Contains(all, address) {
					t.Errorf("address %v of %q not in the list of all addresses %v", address, iface.ID, all)
				}
			}
		}
		if addresses, err := c.GetNetworkInterfaceAddresses(ctx, "qbtapi_no_such_iface"); err != nil || len(addresses) != 0 {
			t.Errorf("GetNetworkInterfaceAddresses (unknown): %v (%v)", addresses, err)
		}
	})

	t.Run("process_info", func(t *testing.T) {
		info, err := c.GetProcessInfo(ctx)
		if !serverVersionAtLeast(t, c, ctx, 5, 2) {
			if !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("GetProcessInfo before 5.2: expected a 404 HTTPError, got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("GetProcessInfo: %v", err)
		}
		if info.LaunchTime.IsZero() || info.LaunchTime.After(time.Now().Add(time.Minute)) {
			t.Errorf("unexpected launch time %v", info.LaunchTime)
		}
		raw, _ := getRawJSON(t, c, ctx, applicationAPIName, "processInfo", nil).(map[string]any)
		if encoded := encodedKeys(t, info); !reflect.DeepEqual(encoded, raw) {
			t.Errorf("process info: encoded %v, server sent %v", encoded, raw)
		}
	})

	t.Run("free_space", func(t *testing.T) {
		free, err := c.GetFreeSpaceAtPath(ctx, "/downloads")
		if !serverVersionAtLeast(t, c, ctx, 5, 3) {
			if !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("GetFreeSpaceAtPath before 5.3: expected a 404 HTTPError, got %v", err)
			}
			return
		}
		if err != nil || free.Bytes() <= 0 {
			t.Fatalf("GetFreeSpaceAtPath: %v (%v)", free, err)
		}
		// the same figure as the sync main data free_space_on_disk (default save path /downloads)
		data, err := c.GetMainDataDelta(ctx, 0)
		if err != nil || data.ServerState == nil || data.ServerState.FreeSpaceOnDisk == nil {
			t.Fatalf("GetMainDataDelta: %v", err)
		}
		if diff := free.Bytes() - data.ServerState.FreeSpaceOnDisk.Bytes(); diff > 1<<30 || diff < -(1<<30) {
			t.Errorf("free space %v far from free_space_on_disk %v", free, *data.ServerState.FreeSpaceOnDisk)
		}
		if _, err = c.GetFreeSpaceAtPath(ctx, ""); err == nil {
			t.Error("GetFreeSpaceAtPath accepted an empty path")
		}
	})

	// ── test e-mail (never sent to a real server: notifications disabled, or the SMTP sink of the test setup) ─
	t.Run("send_test_email", func(t *testing.T) {
		mailPrefs := func() ApplicationPreferences {
			t.Helper()
			prefs, err := c.GetApplicationPreferences(ctx)
			if err != nil {
				t.Fatalf("GetApplicationPreferences: %v", err)
			}
			return ApplicationPreferences{
				MailNotificationEnabled:        prefs.MailNotificationEnabled,
				MailNotificationSender:         prefs.MailNotificationSender,
				MailNotificationEmail:          prefs.MailNotificationEmail,
				MailNotificationSMTP:           prefs.MailNotificationSMTP,
				MailNotificationSSLEnabled:     prefs.MailNotificationSSLEnabled,     // qBittorrent ≤ 5.2
				MailNotificationEncryptionType: prefs.MailNotificationEncryptionType, // qBittorrent ≥ 5.3
				MailNotificationAuthEnabled:    prefs.MailNotificationAuthEnabled,
			}
		}
		original := mailPrefs()
		defer func() {
			if err := c.SetApplicationPreferences(ctx, original); err != nil {
				t.Fatalf("restoring the e-mail preferences: %v", err)
			}
			if restored := mailPrefs(); !reflect.DeepEqual(restored, original) {
				t.Errorf("e-mail preferences not restored:\n got %v\nwant %v", restored, original)
			}
		}()
		// QBT_TEST_SMTP_SERVER (host:port as seen by the server) is an SMTP sink that drops each message as
		// <recipient>.eml in QBT_TEST_SMTP_SPOOL (a directory as seen by the server), see testdata/smtp_sink.py
		server, spool := os.Getenv("QBT_TEST_SMTP_SERVER"), os.Getenv("QBT_TEST_SMTP_SPOOL")
		if server == "" || spool == "" {
			// notifications disabled: the server accepts the call and sends nothing
			if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{MailNotificationEnabled: Bool(false)}); err != nil {
				t.Fatalf("disabling e-mail notifications: %v", err)
			}
			if err := c.SendTestEmail(ctx); err != nil {
				t.Fatalf("SendTestEmail (notifications disabled): %v", err)
			}
			t.Log("QBT_TEST_SMTP_SERVER / QBT_TEST_SMTP_SPOOL not set: e-mail delivery not checked")
			return
		}
		recipient := fmt.Sprintf("qbtapi-%d@example.invalid", time.Now().UnixNano())
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{
			MailNotificationEnabled:        Bool(true),
			MailNotificationSender:         String("qbtapi-sender@example.invalid"),
			MailNotificationEmail:          String(recipient),
			MailNotificationSMTP:           String(server),
			MailNotificationSSLEnabled:     Bool(false),
			MailNotificationEncryptionType: SMTPEncryptionNone.Ptr(),
			MailNotificationAuthEnabled:    Bool(false),
		}); err != nil {
			t.Fatalf("pointing e-mail notifications at the sink: %v", err)
		}
		if prefs := mailPrefs(); !*prefs.MailNotificationEnabled || *prefs.MailNotificationEmail != recipient || *prefs.MailNotificationSMTP != server {
			t.Fatalf("e-mail preferences not applied: %v", prefs)
		}
		if err := c.SendTestEmail(ctx); err != nil {
			t.Fatalf("SendTestEmail: %v", err)
		}
		message := path.Join(spool, recipient+".eml")
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			files, err := c.GetDirectoryContent(ctx, spool, DirectoryContentFiles)
			if err != nil {
				t.Fatalf("GetDirectoryContent(%s): %v", spool, err)
			}
			if slices.Contains(files, message) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("test e-mail to %s not received by the sink after 20s (spool: %v)", recipient, files)
			}
		}
	})

	t.Run("cookies_round_trip", func(t *testing.T) {
		// save original cookies
		if !serverVersionAtLeast(t, c, ctx, 5, 1) {
			if _, err := c.GetCookies(ctx); !isHTTPStatus(err, http.StatusNotFound) {
				t.Errorf("GetCookies before qBittorrent 5.1: expected a 404 HTTPError, got %v", err)
			}
			if err := c.SetCookies(ctx, nil); !isHTTPStatus(err, http.StatusNotFound) {
				t.Errorf("SetCookies before qBittorrent 5.1: expected a 404 HTTPError, got %v", err)
			}
			skipVersionGate(t, "the cookies endpoints need qBittorrent ≥ 5.1 (their 404 is checked)")
		}
		originalCookies, err := c.GetCookies(ctx)
		if err != nil {
			t.Fatalf("GetCookies (before): %v", err)
		}

		// set test cookies
		now := time.Now()
		testCookies := []Cookie{
			{
				Name:           "qbtapi_test_1",
				Domain:         "example.com",
				Path:           "/",
				Value:          "value1",
				ExpirationDate: now.Add(24 * time.Hour),
			},
			{
				Name:           "qbtapi_test_2",
				Domain:         "foo.bar",
				Path:           "/baz",
				Value:          "a+b %41 100% c&d=e",
				ExpirationDate: now.Add(48 * time.Hour),
			},
			{
				// session cookie: no expiration date (sent back as -1, decoded as the zero time)
				Name:   "qbtapi_test_session",
				Domain: "example.org",
				Path:   "/",
				Value:  "session",
			},
		}
		if err := c.SetCookies(ctx, testCookies); err != nil {
			t.Fatalf("SetCookies: %v", err)
		}

		// retrieve and verify
		cookies, err := c.GetCookies(ctx)
		if err != nil {
			t.Fatalf("GetCookies (after set): %v", err)
		}

		found := make(map[string]Cookie)
		for _, co := range cookies {
			found[co.Name] = co
		}

		for _, want := range testCookies {
			got, ok := found[want.Name]
			if !ok {
				t.Fatalf("cookie %q not found after SetCookies", want.Name)
			}
			if got.Domain != want.Domain {
				t.Errorf("cookie %q domain: want %q, got %q", want.Name, want.Domain, got.Domain)
			}
			if got.Path != want.Path {
				t.Errorf("cookie %q path: want %q, got %q", want.Name, want.Path, got.Path)
			}
			if got.Value != want.Value {
				t.Errorf("cookie %q value: want %q, got %q", want.Name, want.Value, got.Value)
			}
			// API stores seconds since epoch, truncate to 1s precision
			wantExp := want.ExpirationDate.Truncate(time.Second)
			gotExp := got.ExpirationDate.Truncate(time.Second)
			if !gotExp.Equal(wantExp) {
				t.Errorf("cookie %q expiration: want %v, got %v", want.Name, wantExp, gotExp)
			}
		}

		// E5: nil deletes every cookie (sent as an empty list: the server refuses null)
		if err := c.SetCookies(ctx, nil); err != nil {
			t.Fatalf("SetCookies(nil): %v", err)
		}
		if left, err := c.GetCookies(ctx); err != nil || len(left) != 0 {
			t.Errorf("cookies left after SetCookies(nil): %+v (%v)", left, err)
		}

		// restore original cookies
		if err := c.SetCookies(ctx, originalCookies); err != nil {
			t.Fatalf("restoring original cookies: %v", err)
		}

		// verify restoration
		restored, err := c.GetCookies(ctx)
		if err != nil {
			t.Fatalf("GetCookies (after restore): %v", err)
		}

		// build maps for comparison (name+domain+path as key)
		key := func(co Cookie) string {
			return fmt.Sprintf("%s|%s|%s", co.Name, co.Domain, co.Path)
		}
		origMap := make(map[string]Cookie)
		for _, co := range originalCookies {
			origMap[key(co)] = co
		}
		restMap := make(map[string]Cookie)
		for _, co := range restored {
			restMap[key(co)] = co
		}

		if len(origMap) != len(restMap) {
			t.Fatalf("cookie count mismatch after restore: want %d, got %d", len(origMap), len(restMap))
		}
		for k, want := range origMap {
			got, ok := restMap[k]
			if !ok {
				t.Fatalf("restored cookie %q missing", k)
			}
			if got.Value != want.Value {
				t.Errorf("restored cookie %q value: want %q, got %q", k, want.Value, got.Value)
			}
			wantExp := want.ExpirationDate.Truncate(time.Second)
			gotExp := got.ExpirationDate.Truncate(time.Second)
			if !gotExp.Equal(wantExp) {
				t.Errorf("restored cookie %q expiration: want %v, got %v", k, wantExp, gotExp)
			}
		}
	})
}

// validateBuildInfo checks that all version fields were unmarshaled correctly.
// A silent json tag typo would leave these empty.
func validateBuildInfo(t *testing.T, bi BuildInfo) {
	t.Helper()
	if bi.Qt == "" {
		t.Fatal("BuildInfo.Qt is empty")
	}
	if bi.LibTorrent == "" {
		t.Fatal("BuildInfo.LibTorrent is empty")
	}
	if bi.Boost == "" {
		t.Fatal("BuildInfo.Boost is empty")
	}
	if bi.OpenSSL == "" {
		t.Fatal("BuildInfo.OpenSSL is empty")
	}
	if bi.Bitness == 0 {
		t.Fatal("BuildInfo.Bitness is zero")
	}
	if bi.Platform == "" {
		t.Fatal("BuildInfo.Platform is empty")
	}
	if bi.Zlib == "" {
		t.Fatal("BuildInfo.Zlib is empty")
	}
}
