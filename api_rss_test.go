package qbtapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testRSSFeedURL is a stable public RSS 2.0 feed (Arch Linux news).
const testRSSFeedURL = "https://archlinux.org/feeds/news/"

func TestRSSDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)

	// Cleanup leftovers from previous runs
	_ = c.RemoveRSSItem(ctx, "test-folder")
	_ = c.RemoveRSSItem(ctx, "test-folder-moved")
	_ = c.RemoveRSSItem(ctx, "test-feed")
	_ = c.RemoveRSSAutoDownloadingRule(ctx, "test-rule")
	_ = c.RemoveRSSAutoDownloadingRule(ctx, "test-rule-renamed")
	_ = c.RemoveRSSAutoDownloadingRule(ctx, "test-rule-params")

	// ── add folder ──────────────────────────────────────────
	if err := c.AddRSSFolder(ctx, "test-folder"); err != nil {
		t.Fatalf("AddRSSFolder: %v", err)
	}

	// ── get all items (verify folder exists) ────────────────
	items, err := c.GetAllRSSItems(ctx, nil)
	if err != nil {
		t.Fatalf("GetAllRSSItems: %v", err)
	}
	if item, ok := items["test-folder"]; !ok || item.IsFeed() || item.Folder == nil || len(item.Folder) != 0 {
		t.Fatalf("empty folder 'test-folder' not found in RSS items: %+v", item)
	}
	t.Logf("RSS items count: %d", len(items))

	// ── move folder ─────────────────────────────────────────
	if err := c.MoveRSSItem(ctx, "test-folder", "test-folder-moved"); err != nil {
		t.Fatalf("MoveRSSItem: %v", err)
	}
	items, err = c.GetAllRSSItems(ctx, nil)
	if err != nil {
		t.Fatalf("GetAllRSSItems (after move): %v", err)
	}
	if _, ok := items["test-folder"]; ok {
		t.Fatalf("old folder 'test-folder' still exists after move")
	}
	if _, ok := items["test-folder-moved"]; !ok {
		t.Fatalf("new folder 'test-folder-moved' not found after move")
	}

	// ── feed in a sub folder (typed tree) ───────────────────
	feedPath := `test-folder-moved\test-feed`
	if err := c.AddRSSFeed(ctx, testRSSFeedURL, &AddRSSFeedOptions{Path: &feedPath}); err != nil {
		t.Fatalf("AddRSSFeed: %v", err)
	}
	items, err = c.GetAllRSSItems(ctx, Bool(false))
	if err != nil {
		t.Fatalf("GetAllRSSItems (feed added): %v", err)
	}
	feed := items["test-folder-moved"].Folder["test-feed"].Feed
	if feed == nil || feed.URL != testRSSFeedURL || !strings.HasPrefix(feed.UID, "{") || feed.HasData || feed.Title != "" || feed.Articles != nil {
		t.Fatalf("feed not found in the RSS tree (or carries data without withData): %+v", items["test-folder-moved"])
	}
	if encoded := encodedKeys(t, items); !reflect.DeepEqual(encoded, getRawJSON(t, c, ctx, rssAPIName, "items", nil)) {
		t.Errorf("RSS tree not encoded back as sent: %v", encoded)
	}

	// ── feed added at the root (no path) with its own refresh interval ─
	t.Run("feed_add_options", func(t *testing.T) {
		rootURL := testRSSFeedURL + "?qbtapi=root"
		if err := c.AddRSSFeed(ctx, rootURL, &AddRSSFeedOptions{RefreshInterval: Duration(45 * time.Minute)}); err != nil {
			t.Fatalf("AddRSSFeed (root, refresh interval): %v", err)
		}
		defer func() {
			if err := c.RemoveRSSItem(ctx, rootURL); err != nil {
				t.Errorf("RemoveRSSItem (root feed): %v", err)
			}
		}()
		items, err := c.GetAllRSSItems(ctx, Bool(false))
		if err != nil {
			t.Fatalf("GetAllRSSItems: %v", err)
		}
		feed := items[rootURL].Feed
		wantInterval := time.Duration(0) // ignored before qBittorrent 5.2
		if serverVersionAtLeast(t, c, ctx, 5, 2) {
			wantInterval = 45 * time.Minute
		}
		if feed == nil || feed.URL != rootURL || feed.RefreshInterval != wantInterval {
			t.Fatalf("root feed not added as requested (want refresh interval %v): %+v", wantInterval, items[rootURL])
		}
		if err := c.AddRSSFeed(ctx, rootURL, nil); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("AddRSSFeed (existing feed): expected a 409 HTTPError, got %v", err)
		}
		if err := c.AddRSSFeed(ctx, rootURL+"x", &AddRSSFeedOptions{RefreshInterval: Duration(-time.Second)}); err == nil {
			t.Error("AddRSSFeed with a negative refresh interval: expected an error")
		}
	})

	// ── feed URL and refresh interval (not documented in the wiki) ─
	t.Run("feed_settings", func(t *testing.T) {
		readFeed := func() *RSSFeed {
			items, err := c.GetAllRSSItems(ctx, Bool(false))
			if err != nil {
				t.Fatalf("GetAllRSSItems: %v", err)
			}
			return items["test-folder-moved"].Folder["test-feed"].Feed
		}
		otherURL := testRSSFeedURL + "?qbtapi=1"
		if err := c.SetRSSFeedURL(ctx, feedPath, otherURL); err != nil {
			t.Fatalf("SetRSSFeedURL: %v", err)
		}
		if feed := readFeed(); feed == nil || feed.URL != otherURL {
			t.Fatalf("feed URL not changed: %+v", feed)
		}
		if err := c.SetRSSFeedURL(ctx, feedPath, testRSSFeedURL); err != nil {
			t.Fatalf("SetRSSFeedURL (restore): %v", err)
		}
		if feed := readFeed(); feed == nil || feed.URL != testRSSFeedURL {
			t.Fatalf("feed URL not restored: %+v", feed)
		}
		if err := c.SetRSSFeedURL(ctx, `qbtapi\no-such-feed`, otherURL); !isHTTPStatus(err, http.StatusConflict) {
			t.Fatalf("SetRSSFeedURL on an unknown feed: expected a 409 HTTPError, got %v", err)
		}
		err := c.SetRSSFeedRefreshInterval(ctx, feedPath, 90*time.Minute)
		if !serverVersionAtLeast(t, c, ctx, 5, 2) {
			if !isHTTPStatus(err, http.StatusNotFound) {
				t.Fatalf("SetRSSFeedRefreshInterval before 5.2: expected a 404 HTTPError, got %v", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("SetRSSFeedRefreshInterval: %v", err)
		}
		if feed := readFeed(); feed == nil || feed.RefreshInterval != 90*time.Minute {
			t.Fatalf("feed refresh interval not set: %+v", feed)
		}
		if err := c.SetRSSFeedRefreshInterval(ctx, feedPath, 0); err != nil {
			t.Fatalf("SetRSSFeedRefreshInterval (reset): %v", err)
		}
		if feed := readFeed(); feed == nil || feed.RefreshInterval != 0 {
			t.Fatalf("feed refresh interval not reset: %+v", feed)
		}
	})

	// ── feed data (needs RSS processing, network dependent) ─
	t.Run("feed_data", func(t *testing.T) {
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if !*prefs.RSSProcessingEnabled {
			if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{RSSProcessingEnabled: Bool(true)}); err != nil {
				t.Fatalf("enabling RSS processing: %v", err)
			}
			defer func() {
				if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{RSSProcessingEnabled: Bool(false)}); err != nil {
					t.Fatalf("restoring RSS processing: %v", err)
				}
			}()
		}
		if err = c.RefreshRSSItem(ctx, feedPath); err != nil {
			t.Fatalf("RefreshRSSItem: %v", err)
		}
		var feed *RSSFeed
		deadline := time.Now().Add(30 * time.Second)
		for {
			items, err := c.GetAllRSSItems(ctx, Bool(true))
			if err != nil {
				t.Fatalf("GetAllRSSItems (with data): %v", err)
			}
			feed = items["test-folder-moved"].Folder["test-feed"].Feed
			if feed == nil {
				t.Fatal("feed not found in the RSS tree")
			}
			if !feed.IsLoading && (feed.HasError || len(feed.Articles) > 0) {
				break
			}
			if time.Now().After(deadline) {
				t.Skipf("feed still loading or empty after 30s: %+v", *feed)
			}
			time.Sleep(time.Second)
		}
		if feed.HasError {
			t.Skipf("feed %s could not be downloaded or parsed (network?)", testRSSFeedURL)
		}
		t.Logf("feed %q: %d articles, last build date %q", feed.Title, len(feed.Articles), feed.LastBuildDate)
		if feed.Title == "" {
			t.Error("feed title is empty")
		}
		for i, article := range feed.Articles {
			if article.ID == "" || article.Title == "" || article.TorrentURL == "" || article.Date.IsZero() || article.IsRead {
				t.Errorf("article %d not decoded: %+v", i, article)
			}
		}
		raw := getRawJSON(t, c, ctx, rssAPIName, "items", map[string]string{"withData": "true"})
		var decoded RSSFolder
		decodeRaw(t, raw, &decoded)
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw) {
			t.Errorf("RSS tree with data not encoded back as sent")
		}

		// mark one article, then the whole feed, as read
		articleID := feed.Articles[0].ID
		if err = c.MarkRSSItemAsRead(ctx, feedPath, &articleID); err != nil {
			t.Fatalf("MarkRSSItemAsRead (article): %v", err)
		}
		items, err := c.GetAllRSSItems(ctx, Bool(true))
		if err != nil {
			t.Fatalf("GetAllRSSItems (after mark article): %v", err)
		}
		for _, article := range items["test-folder-moved"].Folder["test-feed"].Feed.Articles {
			if article.IsRead != (article.ID == articleID) {
				t.Errorf("article %q: read=%v after marking %q as read", article.ID, article.IsRead, articleID)
			}
		}
		if err = c.MarkRSSItemAsRead(ctx, feedPath, nil); err != nil {
			t.Fatalf("MarkRSSItemAsRead (feed): %v", err)
		}
		if items, err = c.GetAllRSSItems(ctx, Bool(true)); err != nil {
			t.Fatalf("GetAllRSSItems (after mark feed): %v", err)
		}
		for _, article := range items["test-folder-moved"].Folder["test-feed"].Feed.Articles {
			if !article.IsRead {
				t.Errorf("article %q not read after marking the feed as read", article.ID)
			}
		}

		// matching articles of a rule
		if err = c.SetRSSAutoDownloadingRule(ctx, "test-rule", RSSAutoDownloadingRule{
			Enabled:       false,
			MustContain:   "*",
			AffectedFeeds: []string{testRSSFeedURL},
		}); err != nil {
			t.Fatalf("SetRSSAutoDownloadingRule: %v", err)
		}
		defer func() { _ = c.RemoveRSSAutoDownloadingRule(ctx, "test-rule") }()
		matching, err := c.GetAllArticlesMatchingRule(ctx, "test-rule")
		if err != nil {
			t.Fatalf("GetAllArticlesMatchingRule: %v", err)
		}
		t.Logf("articles matching the rule: %v feeds", len(matching))
		if len(matching) == 0 {
			t.Error("no article matches a rule accepting everything")
		}
	})

	// ── remove folder (and the feed it contains) ────────────
	if err := c.RemoveRSSItem(ctx, "test-folder-moved"); err != nil {
		t.Fatalf("RemoveRSSItem: %v", err)
	}
	items, err = c.GetAllRSSItems(ctx, nil)
	if err != nil {
		t.Fatalf("GetAllRSSItems (after remove): %v", err)
	}
	if _, ok := items["test-folder-moved"]; ok {
		t.Fatalf("folder 'test-folder-moved' still exists after removal")
	}

	// ── auto-downloading rules: legacy fields ───────────────
	ruleName := "test-rule"
	lastMatch := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.FixedZone("", 3600))
	rule := RSSAutoDownloadingRule{
		Enabled:          true,
		Priority:         3,
		MustContain:      "test",
		MustNotContain:   "nope",
		AffectedFeeds:    []string{testRSSFeedURL},
		IgnoreDays:       2,
		LastMatch:        lastMatch,
		AddPaused:        Bool(true),
		AssignedCategory: "",
		SavePath:         "/downloads/rss",
	}
	if err := c.SetRSSAutoDownloadingRule(ctx, ruleName, rule); err != nil {
		t.Fatalf("SetRSSAutoDownloadingRule: %v", err)
	}
	rules, err := c.GetAllRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetAllRSSAutoDownloadingRules: %v", err)
	}
	got, ok := rules[ruleName]
	if !ok {
		t.Fatalf("rule %q not found after creation", ruleName)
	}
	if !got.Enabled || got.Priority != 3 || got.MustContain != "test" || got.MustNotContain != "nope" || got.IgnoreDays != 2 ||
		!got.LastMatch.Equal(lastMatch) || got.AddPaused == nil || !*got.AddPaused || got.SavePath != "/downloads/rss" ||
		got.TorrentParams == nil || got.TorrentParams.Stopped == nil || !*got.TorrentParams.Stopped ||
		got.TorrentParams.SavePath == nil || *got.TorrentParams.SavePath != "/downloads/rss" {
		t.Errorf("rule not stored as set: %+v (torrent params %+v)", got, got.TorrentParams)
	}

	// ── auto-downloading rules: typed torrent params ────────
	paramsRule := RSSAutoDownloadingRule{
		Enabled:       false,
		MustContain:   "params",
		AffectedFeeds: []string{testRSSFeedURL},
		TorrentParams: &RSSTorrentParams{
			Category:         String(""),
			Tags:             []string{"rss-a", "rss-b"},
			Stopped:          Bool(true),
			ContentLayout:    ContentLayoutNoSubfolder.Ptr(),
			UploadLimit:      func() *Speed { s := GetSpeedFromBytes(1048576); return &s }(),
			RatioLimit:       Float64(2),
			SeedingTimeLimit: Duration(90 * time.Minute),
			OperatingMode:    TorrentOperatingModeForced.Ptr(),
			ShareLimitAction: ShareLimitActionStop.Ptr(),
		},
	}
	if err := c.SetRSSAutoDownloadingRule(ctx, "test-rule-params", paramsRule); err != nil {
		t.Fatalf("SetRSSAutoDownloadingRule (torrent params): %v", err)
	}
	if rules, err = c.GetAllRSSAutoDownloadingRules(ctx); err != nil {
		t.Fatalf("GetAllRSSAutoDownloadingRules (torrent params): %v", err)
	}
	params := rules["test-rule-params"].TorrentParams
	if params == nil || !reflect.DeepEqual(params.Tags, []string{"rss-a", "rss-b"}) || params.Stopped == nil || !*params.Stopped ||
		params.ContentLayout == nil || *params.ContentLayout != ContentLayoutNoSubfolder || params.UploadLimit == nil ||
		*params.UploadLimit != GetSpeedFromBytes(1048576) || params.DownloadLimit == nil || !params.DownloadLimit.Unlimited() ||
		params.RatioLimit == nil || *params.RatioLimit != 2 || params.SeedingTimeLimit == nil || *params.SeedingTimeLimit != 90*time.Minute ||
		params.InactiveSeedingTimeLimit == nil || *params.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit ||
		params.OperatingMode == nil || *params.OperatingMode != TorrentOperatingModeForced ||
		params.ShareLimitAction == nil || *params.ShareLimitAction != ShareLimitActionStop || (atLeast53 && params.SeedMode == nil) || (!atLeast53 && params.SkipChecking == nil) {
		t.Errorf("torrent params not stored as set: %+v", params)
	}

	// ── auto-downloading rules: unchanged round trip ────────
	before, _ := getRawJSON(t, c, ctx, rssAPIName, "rules", nil).(map[string]any)
	for name, rule := range rules {
		if !strings.HasPrefix(name, "test-rule") {
			continue
		}
		if err := c.SetRSSAutoDownloadingRule(ctx, name, rule); err != nil {
			t.Fatalf("SetRSSAutoDownloadingRule (round trip of %q): %v", name, err)
		}
	}
	after, _ := getRawJSON(t, c, ctx, rssAPIName, "rules", nil).(map[string]any)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("rules changed by the round trip:\nbefore %v\n after %v", before, after)
	}
	for name, raw := range before {
		var decoded RSSAutoDownloadingRule
		decodeRaw(t, raw, &decoded)
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw) {
			t.Errorf("rule %q not encoded back as sent:\n got %v\nwant %v", name, encoded, raw)
		}
	}

	// ── rename and remove ───────────────────────────────────
	newRuleName := "test-rule-renamed"
	if err := c.RenameRSSAutoDownloadingRule(ctx, ruleName, newRuleName); err != nil {
		t.Fatalf("RenameRSSAutoDownloadingRule: %v", err)
	}
	rules, err = c.GetAllRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetAllRSSAutoDownloadingRules (after rename): %v", err)
	}
	if _, ok := rules[ruleName]; ok {
		t.Fatalf("old rule name %q still exists", ruleName)
	}
	if _, ok := rules[newRuleName]; !ok {
		t.Fatalf("new rule name %q not found after rename", newRuleName)
	}
	// ── clone rule (not documented in the wiki, qBittorrent ≥ 5.3) ─
	_ = c.RemoveRSSAutoDownloadingRule(ctx, "test-rule-clone")
	if err := c.CloneRSSAutoDownloadingRule(ctx, "test-rule-params", "test-rule-clone"); !serverVersionAtLeast(t, c, ctx, 5, 3) {
		if !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("CloneRSSAutoDownloadingRule before 5.3: expected a 404 HTTPError, got %v", err)
		}
	} else {
		if err != nil {
			t.Fatalf("CloneRSSAutoDownloadingRule: %v", err)
		}
		cloned, err := c.GetAllRSSAutoDownloadingRules(ctx)
		if err != nil {
			t.Fatalf("GetAllRSSAutoDownloadingRules (after clone): %v", err)
		}
		source, clone := cloned["test-rule-params"], cloned["test-rule-clone"]
		if !reflect.DeepEqual(encodedKeys(t, source), encodedKeys(t, clone)) {
			t.Errorf("cloned rule differs: %+v vs %+v", clone, source)
		}
		if err := c.CloneRSSAutoDownloadingRule(ctx, "qbtapi-no-such-rule", "qbtapi-clone-of-nothing"); err != nil {
			t.Errorf("CloneRSSAutoDownloadingRule of an unknown rule: %v", err)
		}
		if after, _ := c.GetAllRSSAutoDownloadingRules(ctx); after["qbtapi-clone-of-nothing"].Enabled || len(after) != len(cloned) {
			t.Errorf("cloning an unknown rule created something: %v", after)
		}
		if err := c.RemoveRSSAutoDownloadingRule(ctx, "test-rule-clone"); err != nil {
			t.Fatalf("RemoveRSSAutoDownloadingRule (clone): %v", err)
		}
		// export, remove, import back
		rulesFile, err := c.ExportRSSAutoDownloadingRules(ctx)
		if err != nil {
			t.Fatalf("ExportRSSAutoDownloadingRules: %v", err)
		}
		var exported map[string]RSSAutoDownloadingRule
		if err := json.Unmarshal(rulesFile, &exported); err != nil || !reflect.DeepEqual(encodedKeys(t, exported["test-rule-params"]), encodedKeys(t, source)) {
			t.Fatalf("exported rules file does not hold the rule: %v (%.300s)", err, rulesFile)
		}
		if err := c.RemoveRSSAutoDownloadingRule(ctx, "test-rule-params"); err != nil {
			t.Fatalf("RemoveRSSAutoDownloadingRule (before import): %v", err)
		}
		if err := c.ImportRSSAutoDownloadingRules(ctx, rulesFile); err != nil {
			t.Fatalf("ImportRSSAutoDownloadingRules: %v", err)
		}
		imported, err := c.GetAllRSSAutoDownloadingRules(ctx)
		if err != nil {
			t.Fatalf("GetAllRSSAutoDownloadingRules (after import): %v", err)
		}
		if !reflect.DeepEqual(encodedKeys(t, imported["test-rule-params"]), encodedKeys(t, source)) {
			t.Errorf("imported rule differs: %+v vs %+v", imported["test-rule-params"], source)
		}
		if err := c.ImportRSSAutoDownloadingRules(ctx, []byte(`[1]`)); !isHTTPStatus(err, http.StatusBadRequest) {
			t.Errorf("ImportRSSAutoDownloadingRules of a bad file: expected a 400 HTTPError, got %v", err)
		}
	}
	if !serverVersionAtLeast(t, c, ctx, 5, 3) {
		if _, err := c.ExportRSSAutoDownloadingRules(ctx); !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("ExportRSSAutoDownloadingRules before 5.3: expected a 404 HTTPError, got %v", err)
		}
		if err := c.ImportRSSAutoDownloadingRules(ctx, []byte(`{}`)); !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("ImportRSSAutoDownloadingRules before 5.3: expected a 404 HTTPError, got %v", err)
		}
	}
	for _, name := range []string{newRuleName, "test-rule-params"} {
		if err := c.RemoveRSSAutoDownloadingRule(ctx, name); err != nil {
			t.Fatalf("RemoveRSSAutoDownloadingRule (%s): %v", name, err)
		}
	}
	rules, err = c.GetAllRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetAllRSSAutoDownloadingRules (after remove): %v", err)
	}
	for _, name := range []string{newRuleName, "test-rule-params"} {
		if _, ok := rules[name]; ok {
			t.Fatalf("rule %q still exists after removal", name)
		}
	}
}
