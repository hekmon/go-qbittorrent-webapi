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

func TestSearchDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)

	// Clean up any leftover search jobs from previous runs
	jobs, _ := c.GetSearchStatuses(ctx)
	for _, job := range jobs {
		_ = c.DeleteSearch(ctx, job.ID)
	}

	// ── input validation ────────────────────────────────────
	if _, err := c.StartSearch(ctx, "", []string{SearchPluginsAll}, SearchCategoryAll); err == nil {
		t.Error("StartSearch with an empty pattern: expected an error")
	}
	if _, err := c.StartSearch(ctx, "ubuntu", nil, SearchCategoryAll); err == nil {
		t.Error("StartSearch without plugins: expected an error")
	}
	if _, err := c.GetSearchStatus(ctx, 0); err == nil {
		t.Error("GetSearchStatus with job ID 0: expected an error (the server would list every job)")
	}
	if _, err := c.GetSearchStatus(ctx, 2147483647); !isHTTPStatus(err, 404) {
		t.Errorf("GetSearchStatus (unknown job): expected a 404 HTTPError, got %v", err)
	}

	// ── download a result given as a magnet link (no plugin involved) ─
	t.Run("download_magnet_result", func(t *testing.T) {
		const (
			magnet = "magnet:?xt=urn:btih:dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c&dn=Big+Buck+Bunny"
			hash   = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
		)
		_ = c.DeleteTorrents(ctx, []string{hash}, true)
		defer func() { _ = c.DeleteTorrents(ctx, []string{hash}, true) }()
		if err := c.DownloadSearchResult(ctx, "", "qbtapi"); err == nil {
			t.Error("DownloadSearchResult with an empty URL: expected an error")
		}
		if err := c.DownloadSearchResult(ctx, magnet, "qbtapi_unused_plugin"); err != nil {
			t.Fatalf("DownloadSearchResult: %v", err)
		}
		if _, found := waitTorrent(t, c, ctx, hash, nil, 10*time.Second); !found {
			t.Fatal("torrent of the downloaded search result not listed")
		}
	})

	// ── get search plugins ──────────────────────────────────
	plugins, err := c.GetSearchPlugins(ctx)
	if err != nil {
		t.Fatalf("GetSearchPlugins: %v", err)
	}
	t.Logf("search plugins: %d", len(plugins))

	// The server has no plugin by default. QBT_TEST_SEARCH_PLUGIN may name a plugin source (a path as seen
	// by the server, or a URL) to install for the duration of the test.
	if len(plugins) == 0 {
		source := os.Getenv("QBT_TEST_SEARCH_PLUGIN")
		if source == "" {
			t.Skip("no search plugins available (set QBT_TEST_SEARCH_PLUGIN to install one), skipping search job tests")
		}
		if err := c.InstallSearchPlugins(ctx, []string{source}); err != nil {
			t.Fatalf("InstallSearchPlugins: %v", err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for len(plugins) == 0 {
			if time.Now().After(deadline) {
				t.Fatalf("plugin %s not installed after 30s", source)
			}
			time.Sleep(time.Second)
			if plugins, err = c.GetSearchPlugins(ctx); err != nil {
				t.Fatalf("GetSearchPlugins (after install): %v", err)
			}
		}
		installed := plugins[0].Name
		defer func() {
			if err := c.UninstallSearchPlugins(ctx, []string{installed}); err != nil {
				t.Errorf("UninstallSearchPlugins: %v", err)
			}
			deadline := time.Now().Add(30 * time.Second)
			for {
				left, err := c.GetSearchPlugins(ctx)
				if err != nil {
					t.Fatalf("GetSearchPlugins (after uninstall): %v", err)
				}
				if len(left) == 0 {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("plugin %s still installed after 30s", installed)
				}
				time.Sleep(time.Second)
			}
		}()
	}
	for i, p := range plugins {
		if p.Name == "" || len(p.SupportedCategories) == 0 || p.SupportedCategories[0].ID != SearchCategoryAll {
			t.Errorf("plugin[%d] not decoded: %+v", i, p)
		}
		t.Logf("plugin[%d]: %s (%s) enabled=%v categories=%v", i, p.Name, p.FullName, p.Enabled, p.SupportedCategories)
	}
	plugin := plugins[0]

	// ── enable / disable a plugin ───────────────────────────
	if err := c.SetSearchPluginsEnabled(ctx, []string{plugin.Name}, !plugin.Enabled); err != nil {
		t.Fatalf("SetSearchPluginsEnabled: %v", err)
	}
	if plugins, err = c.GetSearchPlugins(ctx); err != nil || plugins[0].Enabled == plugin.Enabled {
		t.Errorf("SetSearchPluginsEnabled not applied: %+v (%v)", plugins, err)
	}
	if err := c.SetSearchPluginsEnabled(ctx, []string{plugin.Name}, true); err != nil {
		t.Fatalf("SetSearchPluginsEnabled (restore): %v", err)
	}

	// ── search job lifecycle (only with the first plugin: others may query real sites) ─
	selector := []string{plugin.Name}
	if len(plugins) == 1 {
		selector = []string{SearchPluginsEnabled}
	}
	jobID, err := c.StartSearch(ctx, "ubuntu", selector, SearchCategoryAll)
	if err != nil {
		t.Fatalf("StartSearch: %v", err)
	}
	t.Logf("started search job: %d", jobID)

	// Get status for specific job
	status, err := c.GetSearchStatus(ctx, jobID)
	if err != nil {
		t.Fatalf("GetSearchStatus: %v", err)
	}
	if status.ID != jobID || (status.Status != SearchJobStatusRunning && status.Status != SearchJobStatusStopped) {
		t.Fatalf("unexpected status entry %+v", status)
	}
	if atLeast53 && (status.Pattern != "ubuntu" || status.Category != SearchCategoryAll || !slices.Contains(status.Plugins, plugin.Name)) {
		t.Errorf("search status pattern / category / plugins not decoded: %+v", status)
	}
	t.Logf("search status: %+v", status)
	if rawStatus, _ := getRawJSON(t, c, ctx, searchAPIName, "status", map[string]string{"id": strconv.Itoa(jobID)}).([]any); len(rawStatus) == 1 {
		var decoded []SearchJob
		decodeRaw(t, rawStatus, &decoded)
		encoded := encodedKeys(t, map[string]any{"status": decoded})["status"].([]any)[0].(map[string]any)
		sent := rawStatus[0].(map[string]any)
		for key := range sent {
			if _, found := encoded[key]; !found {
				t.Errorf("search status key %q not mapped", key)
			}
		}
	}

	// Get all statuses (should include our job)
	allStatus, err := c.GetSearchStatuses(ctx)
	if err != nil {
		t.Fatalf("GetSearchStatuses: %v", err)
	}
	if !slices.ContainsFunc(allStatus, func(job SearchJob) bool { return job.ID == jobID }) {
		t.Fatalf("job %d not found in global status list", jobID)
	}

	// Wait for the results
	var results SearchResults
	deadline := time.Now().Add(30 * time.Second)
	for {
		if results, err = c.GetSearchResults(ctx, jobID, 0, 0); err != nil {
			t.Fatalf("GetSearchResults: %v", err)
		}
		if results.Status == SearchJobStatusStopped || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	t.Logf("search results: %d returned (status: %s, total: %d)", len(results.Results), results.Status, results.Total)
	for i, result := range results.Results {
		if result.FileName == "" || result.FileURL == "" || result.EngineName != plugin.Name || result.NumSeeders < -1 || result.NumLeechers < -1 {
			t.Errorf("result[%d] not decoded: %+v", i, result)
		}
		if i < 3 {
			t.Logf("result[%d]: %+v", i, result)
		}
	}
	if len(results.Results) > 0 {
		raw, _ := getRawJSON(t, c, ctx, searchAPIName, "results", map[string]string{"id": strconv.Itoa(jobID)}).(map[string]any)
		var decoded SearchResults
		decodeRaw(t, raw, &decoded)
		for _, result := range raw["results"].([]any) {
			if fields := result.(map[string]any); fields["fileSize"].(float64) < 0 {
				fields["fileSize"] = float64(0) // unknown sizes (-1) decode to 0
			}
		}
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw) {
			t.Errorf("search results not encoded back as sent:\n got %v\nwant %v", encoded, raw)
		}
		limited, err := c.GetSearchResults(ctx, jobID, 1, 0)
		if err != nil || len(limited.Results) != 1 || limited.Results[0] != results.Results[0] || limited.Total != results.Total {
			t.Errorf("GetSearchResults (limit 1): %+v (%v)", limited, err)
		}
		// a negative offset counts from the end, an offset beyond the results is a 409
		last, err := c.GetSearchResults(ctx, jobID, 0, -1)
		if err != nil || len(last.Results) != 1 || last.Results[0] != results.Results[len(results.Results)-1] {
			t.Errorf("GetSearchResults (offset -1): %+v (%v)", last, err)
		}
		if _, err = c.GetSearchResults(ctx, jobID, 0, results.Total+1); !isHTTPStatus(err, 409) {
			t.Errorf("GetSearchResults (offset beyond the results): expected a 409 HTTPError, got %v", err)
		}
	}

	// Stop search
	if err := c.StopSearch(ctx, jobID); err != nil && !isHTTPStatus(err, 404) {
		t.Fatalf("StopSearch: %v", err)
	}

	// Delete search
	if err := c.DeleteSearch(ctx, jobID); err != nil {
		t.Fatalf("DeleteSearch: %v", err)
	}

	// Verify deletion
	allStatus, err = c.GetSearchStatuses(ctx)
	if err != nil {
		t.Fatalf("GetSearchStatuses (after delete): %v", err)
	}
	for _, s := range allStatus {
		if s.ID == jobID {
			t.Fatalf("job %d still exists after deletion", jobID)
		}
	}

	// UpdateSearchPlugins is not called: it also installs every official plugin that is missing,
	// a side effect the test could not reliably undo.
}
