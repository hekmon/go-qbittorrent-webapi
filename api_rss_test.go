package qbtapi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// rssPlaceholderFeedURL is the URL of the feed of the RSS tree tests without the fixture server: a closed local
// port (the feeds are only fetched by feed_data and rule_downloads_new_article, which need the fixture server).
const rssPlaceholderFeedURL = "http://127.0.0.1:1/qbtapi/feed.xml"

// rssStaticFeedArticles are the articles of the static feed of testdata/fixture_server.py (base: the fixture
// server URL as seen by the server), as decoded: the third item has an <isRead>yes</isRead> element, which the
// server keeps as the text "yes" (read as true, as the server reads it).
func rssStaticFeedArticles(base string) []RSSArticle {
	const date = 1795600000 // the pubDate of the first item, the next ones a day earlier each
	articles := make([]RSSArticle, 3)
	for index, name := range []string{"one", "two", "three"} {
		id := fmt.Sprintf("qbtapi-static-%d", index+1)
		articles[index] = RSSArticle{ID: id, Date: time.Unix(date-int64(index)*86400, 0), Title: "qbtapi static item " + name,
			Description: []string{"first item", "second item", "third item, with an isRead element"}[index],
			TorrentURL:  base + "/generated/" + id + ".torrent", Link: base + "/" + id, IsRead: index == 2}
	}
	articles[0].Extra = map[string]string{"creator": "qbtapi creator"}
	return articles
}

func TestRSSDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)
	// the feed of the RSS tree: the static feed of the fixture server (fetched by feed_data) when it is set
	testRSSFeedURL := rssPlaceholderFeedURL
	if base := os.Getenv("QBT_TEST_FIXTURES_URL"); base != "" {
		testRSSFeedURL = strings.TrimSuffix(base, "/") + "/feeds/static.xml"
	}

	// Cleanup leftovers from previous runs
	_ = c.DeleteRSSItem(ctx, "test-folder")
	_ = c.DeleteRSSItem(ctx, "test-folder-moved")
	_ = c.DeleteRSSItem(ctx, "test-feed")
	_ = c.DeleteRSSAutoDownloadingRule(ctx, "test-rule")
	_ = c.DeleteRSSAutoDownloadingRule(ctx, "test-rule-renamed")
	_ = c.DeleteRSSAutoDownloadingRule(ctx, "test-rule-params")

	// ── add folder ──────────────────────────────────────────
	if err := c.AddRSSFolder(ctx, "test-folder"); err != nil {
		t.Fatalf("AddRSSFolder: %v", err)
	}

	// ── get all items (verify folder exists) ────────────────
	items, err := c.GetRSSItems(ctx, false)
	if err != nil {
		t.Fatalf("GetRSSItems: %v", err)
	}
	if item, ok := items["test-folder"]; !ok || item.IsFeed() || item.Folder == nil || len(item.Folder) != 0 {
		t.Fatalf("empty folder 'test-folder' not found in RSS items: %+v", item)
	}
	t.Logf("RSS items count: %d", len(items))

	// ── move folder ─────────────────────────────────────────
	if err := c.MoveRSSItem(ctx, "test-folder", "test-folder-moved"); err != nil {
		t.Fatalf("MoveRSSItem: %v", err)
	}
	items, err = c.GetRSSItems(ctx, false)
	if err != nil {
		t.Fatalf("GetRSSItems (after move): %v", err)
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
	items, err = c.GetRSSItems(ctx, false)
	if err != nil {
		t.Fatalf("GetRSSItems (feed added): %v", err)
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
			if err := c.DeleteRSSItem(ctx, rootURL); err != nil {
				t.Errorf("DeleteRSSItem (root feed): %v", err)
			}
		}()
		items, err := c.GetRSSItems(ctx, false)
		if err != nil {
			t.Fatalf("GetRSSItems: %v", err)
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
			items, err := c.GetRSSItems(ctx, false)
			if err != nil {
				t.Fatalf("GetRSSItems: %v", err)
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

	// ── feed data (needs RSS processing and the fixture server) ─
	t.Run("feed_data", func(t *testing.T) {
		base := fixturesURL(t)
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
			items, err := c.GetRSSItems(ctx, true)
			if err != nil {
				t.Fatalf("GetRSSItems (with data): %v", err)
			}
			feed = items["test-folder-moved"].Folder["test-feed"].Feed
			if feed == nil {
				t.Fatal("feed not found in the RSS tree")
			}
			if !feed.IsLoading && (feed.HasError || len(feed.Articles) > 0) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("feed still loading or empty after 30s: %+v", *feed)
			}
			time.Sleep(time.Second)
		}
		if feed.HasError {
			t.Fatalf("feed %s could not be downloaded or parsed", testRSSFeedURL)
		}
		t.Logf("feed %q: %d articles, last build date %q", feed.Title, len(feed.Articles), feed.LastBuildDate)
		if feed.Title != "qbtapi static feed" || feed.LastBuildDate != "Wed, 25 Nov 2026 10:00:00 +0000" || !feed.HasData {
			t.Errorf("feed data not decoded: %+v", *feed)
		}
		// articles by ID (the server lists them in its own order)
		articlesByID := func(articles []RSSArticle) map[string]RSSArticle {
			byID := make(map[string]RSSArticle, len(articles))
			for _, article := range articles {
				byID[article.ID] = article
			}
			return byID
		}
		wantArticles := rssStaticFeedArticles(base)
		checkArticles := func(label string, articles []RSSArticle, read func(id string) bool) {
			t.Helper()
			got := articlesByID(articles)
			if len(got) != len(wantArticles) {
				t.Errorf("%s: articles %v, want %d", label, slices.Sorted(maps.Keys(got)), len(wantArticles))
			}
			for _, want := range wantArticles {
				want.IsRead = read(want.ID)
				article, wantDate := got[want.ID], want.Date
				sameDate := article.Date.Equal(wantDate) // the zone of the dates differs (the server writes +0000)
				article.Date, want.Date = time.Time{}, time.Time{}
				if !sameDate || !reflect.DeepEqual(article, want) {
					t.Errorf("%s: article %s\n got %+v (date %v)\nwant %+v (date %v)", label, want.ID, article, got[want.ID].Date, want, wantDate)
				}
			}
		}
		checkArticles("articles", feed.Articles, func(id string) bool { return id == "qbtapi-static-3" })
		// every key is encoded back as sent, but the isRead text: encoded as the boolean the server reads
		raw := getRawJSON(t, c, ctx, rssAPIName, "items", map[string]string{"withData": "true"})
		var decoded RSSFolder
		decodeRaw(t, raw, &decoded)
		sent := raw.(map[string]any)["test-folder-moved"].(map[string]any)["test-feed"].(map[string]any)
		readTexts := 0
		for _, article := range sent["articles"].([]any) {
			if fields := article.(map[string]any); fields["isRead"] == "yes" {
				fields["isRead"] = true
				readTexts++
			}
		}
		if readTexts != 1 {
			t.Errorf("the server sent %d isRead texts, want 1 (the <isRead> element of the third item)", readTexts)
		}
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, raw) {
			t.Errorf("RSS tree with data not encoded back as sent:\n got %v\nwant %v", encoded, raw)
		}

		// mark one article, then the whole feed, as read
		if err = c.MarkRSSItemAsRead(ctx, feedPath, "qbtapi-static-1"); err != nil {
			t.Fatalf("MarkRSSItemAsRead (article): %v", err)
		}
		items, err := c.GetRSSItems(ctx, true)
		if err != nil {
			t.Fatalf("GetRSSItems (after mark article): %v", err)
		}
		checkArticles("after marking an article", items["test-folder-moved"].Folder["test-feed"].Feed.Articles, func(id string) bool {
			return id == "qbtapi-static-1" || id == "qbtapi-static-3"
		})
		if err = c.MarkRSSItemAsRead(ctx, feedPath, ""); err != nil {
			t.Fatalf("MarkRSSItemAsRead (feed): %v", err)
		}
		if items, err = c.GetRSSItems(ctx, true); err != nil {
			t.Fatalf("GetRSSItems (after mark feed): %v", err)
		}
		checkArticles("after marking the feed", items["test-folder-moved"].Folder["test-feed"].Feed.Articles, func(string) bool { return true })

		// matching articles of a rule
		if err = c.SetRSSAutoDownloadingRule(ctx, "test-rule", RSSAutoDownloadingRule{
			Enabled:       false,
			MustContain:   "item two",
			AffectedFeeds: []string{testRSSFeedURL},
		}); err != nil {
			t.Fatalf("SetRSSAutoDownloadingRule: %v", err)
		}
		defer func() { _ = c.DeleteRSSAutoDownloadingRule(ctx, "test-rule") }()
		matching, err := c.GetRSSArticlesMatchingRule(ctx, "test-rule")
		if err != nil {
			t.Fatalf("GetRSSArticlesMatchingRule: %v", err)
		}
		if want := map[string][]string{"test-feed": {"qbtapi static item two"}}; !reflect.DeepEqual(matching, want) {
			t.Errorf("articles matching the rule: %v, want %v", matching, want)
		}
	})

	// ── an auto-downloading rule adds the torrent of a new article, with its torrent params ─
	t.Run("rule_downloads_new_article", func(t *testing.T) {
		testRSSRuleDownload(t, c, ctx, fixturesURL(t))
	})

	// ── remove folder (and the feed it contains) ────────────
	if err := c.DeleteRSSItem(ctx, "test-folder-moved"); err != nil {
		t.Fatalf("DeleteRSSItem: %v", err)
	}
	items, err = c.GetRSSItems(ctx, false)
	if err != nil {
		t.Fatalf("GetRSSItems (after remove): %v", err)
	}
	if _, ok := items["test-folder-moved"]; ok {
		t.Fatalf("folder 'test-folder-moved' still exists after removal")
	}

	// ── auto-downloading rules: legacy keys only (an old rules file) ─
	// a rule without torrentParams: the server reads its legacy keys into its torrent options, which the
	// library decodes the same way (the rule read back carries the TorrentParams fields the payload decodes to)
	ruleName := "test-rule"
	lastMatch := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.FixedZone("", 3600))
	legacyDefinition, err := json.Marshal(map[string]any{
		"enabled": true, "priority": 3, "mustContain": "test", "mustNotContain": "nope", "affectedFeeds": []string{testRSSFeedURL},
		"ignoreDays": 2, "lastMatch": formatRSSDate(lastMatch),
		"addPaused": true, "assignedCategory": "rss-legacy", "savePath": "/downloads/rss", "torrentContentLayout": "Subfolder",
	})
	if err != nil {
		t.Fatalf("encoding the legacy rule: %v", err)
	}
	var legacyRule RSSAutoDownloadingRule
	if err = json.Unmarshal(legacyDefinition, &legacyRule); err != nil {
		t.Fatalf("decoding the legacy rule: %v", err)
	}
	wantParams := RSSTorrentParams{SavePath: String("/downloads/rss"), Category: String("rss-legacy"), Stopped: Bool(true),
		AutoTMM: Bool(false), ContentLayout: ContentLayoutSubfolder.Ptr()}
	if !reflect.DeepEqual(legacyRule.TorrentParams, &wantParams) {
		t.Fatalf("legacy keys decoded into %+v, want %+v", legacyRule.TorrentParams, wantParams)
	}
	setRule, err := c.requestBuild(ctx, "POST", rssAPIName, "setRule", map[string]string{"ruleName": ruleName, "ruleDef": string(legacyDefinition)}, nil)
	if err != nil {
		t.Fatalf("building rss/setRule: %v", err)
	}
	if err = c.requestExecute(setRule, nil, true); err != nil {
		t.Fatalf("rss/setRule (legacy keys): %v", err)
	}
	rules, err := c.GetRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetRSSAutoDownloadingRules: %v", err)
	}
	got, ok := rules[ruleName]
	if !ok {
		t.Fatalf("rule %q not found after creation", ruleName)
	}
	if !got.Enabled || got.Priority != 3 || got.MustContain != "test" || got.MustNotContain != "nope" || got.IgnoreDays != 2 ||
		!got.LastMatch.Equal(lastMatch) || got.TorrentParams == nil {
		t.Fatalf("rule not stored as set: %+v (torrent params %+v)", got, got.TorrentParams)
	}
	stored := *got.TorrentParams
	if !reflect.DeepEqual(stored.SavePath, wantParams.SavePath) || !reflect.DeepEqual(stored.Category, wantParams.Category) ||
		!reflect.DeepEqual(stored.Stopped, wantParams.Stopped) || !reflect.DeepEqual(stored.AutoTMM, wantParams.AutoTMM) ||
		!reflect.DeepEqual(stored.ContentLayout, wantParams.ContentLayout) {
		t.Errorf("the server read the legacy keys into %+v, the library into %+v", stored, wantParams)
	}
	// the rule sent back (torrentParams only) changes nothing
	if err = c.SetRSSAutoDownloadingRule(ctx, ruleName, got); err != nil {
		t.Fatalf("SetRSSAutoDownloadingRule (legacy rule read back): %v", err)
	}
	if again, err := c.GetRSSAutoDownloadingRules(ctx); err != nil || !reflect.DeepEqual(encodedKeys(t, again[ruleName]), encodedKeys(t, got)) {
		t.Errorf("rule changed by sending it back: %+v (%v)", again[ruleName], err)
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
			UploadSpeedLimit: SpeedFromBytes(1048576).Ptr(),
			RatioLimit:       Float64(2),
			SeedingTimeLimit: Duration(90 * time.Minute),
			OperatingMode:    TorrentOperatingModeForced.Ptr(),
			ShareLimitAction: ShareLimitActionStop.Ptr(),
		},
	}
	if err := c.SetRSSAutoDownloadingRule(ctx, "test-rule-params", paramsRule); err != nil {
		t.Fatalf("SetRSSAutoDownloadingRule (torrent params): %v", err)
	}
	if rules, err = c.GetRSSAutoDownloadingRules(ctx); err != nil {
		t.Fatalf("GetRSSAutoDownloadingRules (torrent params): %v", err)
	}
	params := rules["test-rule-params"].TorrentParams
	if params == nil || !reflect.DeepEqual(params.Tags, []string{"rss-a", "rss-b"}) || params.Stopped == nil || !*params.Stopped ||
		params.ContentLayout == nil || *params.ContentLayout != ContentLayoutNoSubfolder || params.UploadSpeedLimit == nil ||
		*params.UploadSpeedLimit != SpeedFromBytes(1048576) || params.DownloadSpeedLimit == nil || !params.DownloadSpeedLimit.IsUnlimited() ||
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
		// the legacy keys repeat a part of torrentParams: not mapped, not encoded
		sent := maps.Clone(raw.(map[string]any))
		for _, legacyKey := range []string{"savePath", "assignedCategory", "addPaused", "torrentContentLayout"} {
			if _, found := sent[legacyKey]; !found {
				t.Errorf("rule %q: legacy key %q not sent by the server", name, legacyKey)
			}
			delete(sent, legacyKey)
		}
		if encoded := encodedKeys(t, decoded); !reflect.DeepEqual(encoded, sent) {
			t.Errorf("rule %q not encoded back as sent:\n got %v\nwant %v", name, encoded, sent)
		}
	}

	// ── rename and remove ───────────────────────────────────
	newRuleName := "test-rule-renamed"
	if err := c.RenameRSSAutoDownloadingRule(ctx, ruleName, newRuleName); err != nil {
		t.Fatalf("RenameRSSAutoDownloadingRule: %v", err)
	}
	rules, err = c.GetRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetRSSAutoDownloadingRules (after rename): %v", err)
	}
	if _, ok := rules[ruleName]; ok {
		t.Fatalf("old rule name %q still exists", ruleName)
	}
	if _, ok := rules[newRuleName]; !ok {
		t.Fatalf("new rule name %q not found after rename", newRuleName)
	}
	// ── clone rule (not documented in the wiki, qBittorrent ≥ 5.3) ─
	_ = c.DeleteRSSAutoDownloadingRule(ctx, "test-rule-clone")
	if err := c.CloneRSSAutoDownloadingRule(ctx, "test-rule-params", "test-rule-clone"); !serverVersionAtLeast(t, c, ctx, 5, 3) {
		if !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("CloneRSSAutoDownloadingRule before 5.3: expected a 404 HTTPError, got %v", err)
		}
	} else {
		if err != nil {
			t.Fatalf("CloneRSSAutoDownloadingRule: %v", err)
		}
		cloned, err := c.GetRSSAutoDownloadingRules(ctx)
		if err != nil {
			t.Fatalf("GetRSSAutoDownloadingRules (after clone): %v", err)
		}
		source, clone := cloned["test-rule-params"], cloned["test-rule-clone"]
		if !reflect.DeepEqual(encodedKeys(t, source), encodedKeys(t, clone)) {
			t.Errorf("cloned rule differs: %+v vs %+v", clone, source)
		}
		if err := c.CloneRSSAutoDownloadingRule(ctx, "qbtapi-no-such-rule", "qbtapi-clone-of-nothing"); err != nil {
			t.Errorf("CloneRSSAutoDownloadingRule of an unknown rule: %v", err)
		}
		if after, _ := c.GetRSSAutoDownloadingRules(ctx); after["qbtapi-clone-of-nothing"].Enabled || len(after) != len(cloned) {
			t.Errorf("cloning an unknown rule created something: %v", after)
		}
		// C3: the clone of an enabled rule that matched is disabled and forgets the matches (the rest is copied)
		matched := RSSAutoDownloadingRule{Enabled: true, MustContain: "qbtapi-never-matches", IgnoreDays: 2,
			PreviouslyMatchedEpisodes: []string{"1x01", "1x02"}, LastMatch: time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)}
		if err := c.SetRSSAutoDownloadingRule(ctx, "test-rule-matched", matched); err != nil {
			t.Fatalf("SetRSSAutoDownloadingRule (matched): %v", err)
		}
		if err := c.CloneRSSAutoDownloadingRule(ctx, "test-rule-matched", "test-rule-matched-clone"); err != nil {
			t.Fatalf("CloneRSSAutoDownloadingRule (matched): %v", err)
		}
		withMatches, err := c.GetRSSAutoDownloadingRules(ctx)
		if err != nil {
			t.Fatalf("GetRSSAutoDownloadingRules (matched clone): %v", err)
		}
		matchedSource, matchedClone := withMatches["test-rule-matched"], withMatches["test-rule-matched-clone"]
		if !matchedSource.Enabled || matchedSource.LastMatch.IsZero() || len(matchedSource.PreviouslyMatchedEpisodes) != 2 {
			t.Fatalf("matched rule not stored as set: %+v", matchedSource)
		}
		if matchedClone.Enabled || !matchedClone.LastMatch.IsZero() || len(matchedClone.PreviouslyMatchedEpisodes) != 0 {
			t.Errorf("clone of a matched rule: enabled %v, last match %v, episodes %q (want disabled, no match)",
				matchedClone.Enabled, matchedClone.LastMatch, matchedClone.PreviouslyMatchedEpisodes)
		}
		matchedClone.Enabled, matchedClone.LastMatch, matchedClone.PreviouslyMatchedEpisodes = true, matchedSource.LastMatch, matchedSource.PreviouslyMatchedEpisodes
		if !reflect.DeepEqual(encodedKeys(t, matchedSource), encodedKeys(t, matchedClone)) {
			t.Errorf("clone of a matched rule differs beyond its matches:\n got %+v\nwant %+v", matchedClone, matchedSource)
		}
		for _, name := range []string{"test-rule-matched", "test-rule-matched-clone"} {
			if err := c.DeleteRSSAutoDownloadingRule(ctx, name); err != nil {
				t.Errorf("DeleteRSSAutoDownloadingRule (%s): %v", name, err)
			}
		}
		if err := c.DeleteRSSAutoDownloadingRule(ctx, "test-rule-clone"); err != nil {
			t.Fatalf("DeleteRSSAutoDownloadingRule (clone): %v", err)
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
		if err := c.DeleteRSSAutoDownloadingRule(ctx, "test-rule-params"); err != nil {
			t.Fatalf("DeleteRSSAutoDownloadingRule (before import): %v", err)
		}
		if err := c.ImportRSSAutoDownloadingRules(ctx, rulesFile); err != nil {
			t.Fatalf("ImportRSSAutoDownloadingRules: %v", err)
		}
		imported, err := c.GetRSSAutoDownloadingRules(ctx)
		if err != nil {
			t.Fatalf("GetRSSAutoDownloadingRules (after import): %v", err)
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
		if err := c.DeleteRSSAutoDownloadingRule(ctx, name); err != nil {
			t.Fatalf("DeleteRSSAutoDownloadingRule (%s): %v", name, err)
		}
	}
	rules, err = c.GetRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetRSSAutoDownloadingRules (after remove): %v", err)
	}
	for _, name := range []string{newRuleName, "test-rule-params"} {
		if _, ok := rules[name]; ok {
			t.Fatalf("rule %q still exists after removal", name)
		}
	}
}

// testRSSRuleDownload adds a growing feed of the fixture server (one more item each time it is fetched), sets an
// auto-downloading rule matching only the item the next refresh brings, refreshes the feed, then checks that the
// server downloaded the torrent of that article (from the fixture server) and added it with the torrent params of
// the rule.
func testRSSRuleDownload(t *testing.T, c *Client, ctx context.Context, base string) {
	atLeast52 := serverVersionAtLeast(t, c, ctx, 5, 2)
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)
	prefs, err := c.GetApplicationPreferences(ctx)
	if err != nil {
		t.Fatalf("GetApplicationPreferences: %v", err)
	}
	restore := ApplicationPreferences{RSSProcessingEnabled: prefs.RSSProcessingEnabled, RSSAutoDownloadingEnabled: prefs.RSSAutoDownloadingEnabled}
	defer func() {
		if err := c.SetApplicationPreferences(ctx, restore); err != nil {
			t.Errorf("restoring the RSS preferences: %v", err)
		}
	}()
	if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{RSSProcessingEnabled: Bool(true), RSSAutoDownloadingEnabled: Bool(true)}); err != nil {
		t.Fatalf("enabling RSS processing and auto-downloading: %v", err)
	}
	token := "t" + strconv.FormatInt(time.Now().UnixNano(), 36)
	feedURL, feedName, ruleName := base+"/feeds/growing/"+token+".xml", "qbtapi-growing-"+token, "qbtapi-rule-"+token
	const category, tag = "qbtapi-rss-category", "qbtapi-rss-tag"
	savePath := serverScratchDir // not the default save path (the torrent has no data: no folder is created)
	var addedHash string
	defer func() {
		if addedHash != "" {
			_ = c.DeleteTorrents(ctx, []string{addedHash}, true)
		}
		_ = c.DeleteRSSAutoDownloadingRule(ctx, ruleName)
		_ = c.DeleteRSSItem(ctx, feedName)
		_ = c.DeleteCategories(ctx, []string{category})
		_ = c.DeleteTags(ctx, []string{tag})
	}()
	// articles returns the articles of the feed once it is loaded
	articles := func() []RSSArticle {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			items, err := c.GetRSSItems(ctx, true)
			if err != nil {
				t.Fatalf("GetRSSItems: %v", err)
			}
			if feed := items[feedName].Feed; feed != nil && !feed.IsLoading && len(feed.Articles) > 0 {
				if feed.HasError {
					t.Fatalf("feed %s could not be downloaded or parsed", feedURL)
				}
				return feed.Articles
			}
			if time.Now().After(deadline) {
				t.Fatalf("feed %s not loaded after 30s: %+v", feedURL, items[feedName])
			}
		}
	}
	// RSS processing is enabled: the feed is fetched when added
	if err = c.AddRSSFeed(ctx, feedURL, &AddRSSFeedOptions{Path: String(feedName)}); err != nil {
		t.Fatalf("AddRSSFeed: %v", err)
	}
	before := articles()
	// the rule matches the article of the next refresh only (the fetches add items 1, 2, ...)
	next := len(before) + 1
	title := fmt.Sprintf("qbtapi growing %s item %04d", token, next)
	_, addedHash = generatedTorrentFile(fmt.Sprintf("qbtapi-rss-%s-%d", token, next))
	params := RSSTorrentParams{
		Category:                 String(category),
		Tags:                     []string{tag},
		SavePath:                 String(savePath),
		AutoTMM:                  Bool(false),
		Stopped:                  Bool(true),
		ContentLayout:            ContentLayoutSubfolder.Ptr(),
		UploadSpeedLimit:         SpeedFromBytes(1048576).Ptr(),
		DownloadSpeedLimit:       SpeedFromBytes(2097152).Ptr(),
		RatioLimit:               Float64(1.5),
		SeedingTimeLimit:         Duration(90 * time.Minute),
		InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit),
		ShareLimitAction:         ShareLimitActionStop.Ptr(),
		ShareLimitsMode:          ShareLimitsModeMatchAll.Ptr(),
	}
	if err = c.SetRSSAutoDownloadingRule(ctx, ruleName, RSSAutoDownloadingRule{
		Enabled: true, MustContain: title, AffectedFeeds: []string{feedURL}, TorrentParams: &params,
	}); err != nil {
		t.Fatalf("SetRSSAutoDownloadingRule: %v", err)
	}
	if err = c.RefreshRSSItem(ctx, feedName); err != nil {
		t.Fatalf("RefreshRSSItem: %v", err)
	}
	ti, found := waitTorrent(t, c, ctx, addedHash, func(ti TorrentInfo) bool { return isTorrentStopped(ti.State) }, 60*time.Second)
	if ti == nil {
		t.Fatalf("the torrent of the new article %q was not added (%d articles now)", title, len(articles()))
	}
	if !found {
		t.Errorf("the torrent of the new article is not stopped: %q", ti.State)
	}
	// the torrent params of the rule, read back on the added torrent
	if ti.Category != category || !slices.Equal(ti.Tags, []string{tag}) || ti.SavePath != savePath || ti.AutoTMM || !isTorrentStopped(ti.State) {
		t.Errorf("added torrent: category %q, tags %v, save path %q, auto TMM %v, state %q; want %q, [%s], %q, false, stopped",
			ti.Category, ti.Tags, ti.SavePath, ti.AutoTMM, ti.State, category, tag, savePath)
	}
	if ti.UploadSpeedLimit != *params.UploadSpeedLimit || ti.DownloadSpeedLimit != *params.DownloadSpeedLimit {
		t.Errorf("added torrent: speed limits up %v, down %v; want %v, %v", ti.UploadSpeedLimit, ti.DownloadSpeedLimit, *params.UploadSpeedLimit, *params.DownloadSpeedLimit)
	}
	if ti.RatioLimit != 1.5 || ti.SeedingTimeLimit != 90*time.Minute || ti.InactiveSeedingTimeLimit != NoSeedingTimeLimit {
		t.Errorf("added torrent: share limits ratio %v, seeding %v, inactive %v", ti.RatioLimit, ti.SeedingTimeLimit, ti.InactiveSeedingTimeLimit)
	}
	if atLeast52 && ti.ShareLimitAction != ShareLimitActionStop {
		t.Errorf("added torrent: share limit action %q, want %q", ti.ShareLimitAction, ShareLimitActionStop)
	}
	if atLeast53 && ti.ShareLimitsMode != ShareLimitsModeMatchAll {
		t.Errorf("added torrent: share limits mode %q, want %q", ti.ShareLimitsMode, ShareLimitsModeMatchAll)
	}
	// the Subfolder content layout gives the single file a folder named after it
	name := fmt.Sprintf("qbtapi-rss-%s-%d", token, next)
	if contents := fileContents(t, c, ctx, addedHash); len(contents) != 1 || contents[name+"/"+name].Path == "" {
		t.Errorf("added torrent: files %v, want %s/%s", slices.Sorted(maps.Keys(contents)), name, name)
	}
	// only that article was downloaded, and the rule records its match
	for _, article := range before {
		_, otherHash := generatedTorrentFile(strings.TrimSuffix(strings.TrimPrefix(article.TorrentURL, base+"/generated/"), ".torrent"))
		if _, present := waitTorrent(t, c, ctx, otherHash, nil, 0); present {
			t.Errorf("the torrent of the article %q was added too", article.Title)
			_ = c.DeleteTorrents(ctx, []string{otherHash}, true)
		}
	}
	// the rule records the date of the article it matched (rss_autodownloadrule.cpp, AutoDownloadRule::accepts)
	rules, err := c.GetRSSAutoDownloadingRules(ctx)
	if err != nil {
		t.Fatalf("GetRSSAutoDownloadingRules: %v", err)
	}
	if rule, published := rules[ruleName], time.Unix(1795600000+int64(next)*3600, 0); !rule.LastMatch.Equal(published) {
		t.Errorf("rule last match %v, want the date of the article %v", rule.LastMatch, published)
	}
	// the downloaded article is marked as read once its torrent is added, the others are not
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		var read []string
		for _, article := range articles() {
			if article.IsRead {
				read = append(read, article.Title)
			}
		}
		if slices.Equal(read, []string{title}) {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("articles read %q, want only %q", read, title)
			break
		}
	}
}
