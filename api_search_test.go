package qbtapi

import (
	"context"
	"maps"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
		// a magnet without tracker of a torrent nobody has (it never gets its metadata)
		_, hash := generatedTorrentFile("qbtapi-search-result")
		magnet := "magnet:?xt=urn:btih:" + hash + "&dn=qbtapi+search+result"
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

	// ── search plugins: the offline plugins of the test setup, installed, enabled, disabled and uninstalled
	// together (the lists are joined on "|") ─
	plugins, err := c.GetSearchPlugins(ctx)
	if err != nil {
		t.Fatalf("GetSearchPlugins: %v", err)
	}
	t.Logf("search plugins: %d", len(plugins))
	pluginNames := func() (names []string) {
		t.Helper()
		listed, err := c.GetSearchPlugins(ctx)
		if err != nil {
			t.Fatalf("GetSearchPlugins: %v", err)
		}
		for _, plugin := range listed {
			names = append(names, plugin.Name)
		}
		return
	}
	waitPlugins := func(label string, accept func(names []string) bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !accept(pluginNames()); time.Sleep(500 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: plugins %v after 30s", label, pluginNames())
			}
		}
	}
	// QBT_TEST_SEARCH_PLUGIN and QBT_TEST_SEARCH_PLUGIN_2 name offline plugins (sources as seen by the server:
	// paths or URLs) installed for the duration of the test; the server has no plugin by default
	var sources, ours []string
	for _, key := range []string{"QBT_TEST_SEARCH_PLUGIN", "QBT_TEST_SEARCH_PLUGIN_2"} {
		if source := os.Getenv(key); source != "" {
			sources = append(sources, source)
			ours = append(ours, strings.TrimSuffix(path.Base(source), ".py"))
		}
	}
	if len(sources) == 0 {
		if len(plugins) == 0 {
			t.Skip("no search plugins available (set QBT_TEST_SEARCH_PLUGIN to install one), skipping search job tests")
		}
		ours = []string{plugins[0].Name} // others may query real sites
	} else {
		if slices.ContainsFunc(ours, func(name string) bool { return slices.Contains(pluginNames(), name) }) {
			t.Fatalf("the test plugins %v are already installed (left by a previous run? use a disposable server)", ours)
		}
		if err := c.InstallSearchPlugins(ctx, sources); err != nil {
			t.Fatalf("InstallSearchPlugins: %v", err)
		}
		waitPlugins("InstallSearchPlugins", func(names []string) bool {
			return !slices.ContainsFunc(ours, func(name string) bool { return !slices.Contains(names, name) })
		})
		defer func() {
			if err := c.UninstallSearchPlugins(ctx, ours); err != nil {
				t.Errorf("UninstallSearchPlugins: %v", err)
			}
			waitPlugins("UninstallSearchPlugins", func(names []string) bool {
				return !slices.ContainsFunc(ours, func(name string) bool { return slices.Contains(names, name) })
			})
		}()
		if plugins, err = c.GetSearchPlugins(ctx); err != nil {
			t.Fatalf("GetSearchPlugins (after install): %v", err)
		}
	}
	plugins = slices.DeleteFunc(plugins, func(p SearchPlugin) bool { return !slices.Contains(ours, p.Name) })
	if len(plugins) != len(ours) {
		t.Fatalf("plugins %+v, want %v", plugins, ours)
	}
	for i, p := range plugins {
		if p.Name == "" || len(p.SupportedCategories) == 0 || p.SupportedCategories[0].ID != SearchCategoryAll {
			t.Errorf("plugin[%d] not decoded: %+v", i, p)
		}
		t.Logf("plugin[%d]: %s (%s) enabled=%v categories=%v", i, p.Name, p.FullName, p.Enabled, p.SupportedCategories)
	}
	plugin := plugins[0]

	// ── disable then enable the two test plugins in one call (the names are joined on "|") ─
	t.Run("plugins_in_one_call", func(t *testing.T) {
		if len(ours) < 2 {
			t.Skip("set QBT_TEST_SEARCH_PLUGIN and QBT_TEST_SEARCH_PLUGIN_2 (two offline plugins) to change two plugins in one call")
		}
		enabled := func() map[string]bool {
			t.Helper()
			listed, err := c.GetSearchPlugins(ctx)
			if err != nil {
				t.Fatalf("GetSearchPlugins: %v", err)
			}
			states := map[string]bool{}
			for _, p := range listed {
				if slices.Contains(ours, p.Name) {
					states[p.Name] = p.Enabled
				}
			}
			return states
		}
		for _, state := range []bool{false, true} {
			if err := c.SetSearchPluginsEnabled(ctx, ours, state); err != nil {
				t.Fatalf("SetSearchPluginsEnabled(%v, %v): %v", ours, state, err)
			}
			if states := enabled(); len(states) != len(ours) || slices.Contains(slices.Collect(maps.Values(states)), !state) {
				t.Errorf("SetSearchPluginsEnabled(%v, %v): %v", ours, state, states)
			}
		}
	})

	// ── search job lifecycle (only with the test plugins: others may query real sites) ─
	selector := ours
	if len(ours) == 1 && len(pluginNames()) == 1 {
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
	engines := map[string]int{}
	for i, result := range results.Results {
		if result.FileName == "" || result.FileURL == "" || !slices.Contains(ours, result.EngineName) || result.NumSeeds < -1 || result.NumLeeches < -1 {
			t.Errorf("result[%d] not decoded: %+v", i, result)
		}
		engines[result.EngineName]++
		if i < 3 {
			t.Logf("result[%d]: %+v", i, result)
		}
	}
	if len(sources) > 0 && results.Status == SearchJobStatusStopped && len(engines) != len(ours) {
		t.Errorf("search results by engine %v, want results of each plugin %v", engines, ours)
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

	// Stop search: a finished job is still known, stopping it succeeds (C8: no 404 accepted)
	if err := c.StopSearch(ctx, jobID); err != nil {
		t.Fatalf("StopSearch (finished job): %v", err)
	}

	// C8: stop a running job (the slow offline plugin of the setup, next to QBT_TEST_SEARCH_PLUGIN)
	t.Run("stop_running_search", func(t *testing.T) {
		source := os.Getenv("QBT_TEST_SEARCH_PLUGIN")
		if source == "" {
			t.Skip("set QBT_TEST_SEARCH_PLUGIN (testdata/qbtapi_dummy.py as seen by the server, next to qbtapi_slow.py) to stop a running search")
		}
		const slowName = "qbtapi_slow"
		slowSource := source[:strings.LastIndex(source, "/")+1] + slowName + ".py"
		if err := c.InstallSearchPlugins(ctx, []string{slowSource}); err != nil {
			t.Fatalf("InstallSearchPlugins(%s): %v", slowSource, err)
		}
		defer func() {
			if err := c.UninstallSearchPlugins(ctx, []string{slowName}); err != nil {
				t.Errorf("UninstallSearchPlugins: %v", err)
			}
		}()
		for deadline := time.Now().Add(30 * time.Second); !slices.Contains(pluginNames(), slowName); time.Sleep(500 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Skipf("the plugin %s was not installed (no qbtapi_slow.py next to QBT_TEST_SEARCH_PLUGIN?)", slowSource)
			}
		}
		running, err := c.StartSearch(ctx, "qbtapi", []string{slowName}, SearchCategoryAll)
		if err != nil {
			t.Fatalf("StartSearch (slow plugin): %v", err)
		}
		defer func() { _ = c.DeleteSearch(ctx, running) }()
		if job, err := c.GetSearchStatus(ctx, running); err != nil || job.Status != SearchJobStatusRunning {
			t.Fatalf("slow search job: %+v (%v), want it running", job, err)
		}
		if err = c.StopSearch(ctx, running); err != nil {
			t.Fatalf("StopSearch (running job): %v", err)
		}
		var job SearchJob
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if job, err = c.GetSearchStatus(ctx, running); err != nil {
				t.Fatalf("GetSearchStatus (stopped job): %v", err)
			}
			if job.Status == SearchJobStatusStopped || time.Now().After(deadline) {
				break
			}
		}
		if job.Status != SearchJobStatusStopped || job.Total != 0 {
			t.Errorf("stopped search job: %+v, want stopped before its result", job)
		}
		if err = c.StopSearch(ctx, running); err != nil {
			t.Errorf("StopSearch (job already stopped): %v", err)
		}
		if err = c.DeleteSearch(ctx, running); err != nil {
			t.Fatalf("DeleteSearch: %v", err)
		}
		if err = c.StopSearch(ctx, running); !isHTTPStatus(err, 404) {
			t.Errorf("StopSearch (deleted job): expected a 404 HTTPError, got %v", err)
		}
	})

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
