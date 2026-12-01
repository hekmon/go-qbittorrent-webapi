package qbtapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

/*
	Reference merge: the sync responses are merged as raw JSON maps (plain dictionary updates, the way the
	WebUI does it) and the result is decoded with the full types, to check MainData.Apply / TorrentPeers.Apply.
*/

// rawMergeMap applies a partial object to dst (key by key).
func rawMergeMap(dst map[string]any, delta map[string]any) {
	for key, value := range delta {
		dst[key] = value
	}
}

// rawMergeItems merges a map of partial objects (torrents, categories, peers) into dst.
func rawMergeItems(dst map[string]map[string]any, delta any, removed any) {
	if items, isMap := delta.(map[string]any); isMap {
		for key, item := range items {
			if dst[key] == nil {
				dst[key] = map[string]any{}
			}
			rawMergeMap(dst[key], item.(map[string]any))
		}
	}
	if list, isList := removed.([]any); isList {
		for _, key := range list {
			delete(dst, key.(string))
		}
	}
}

// rawMainData is the reference state of sync/maindata built from the raw responses.
type rawMainData struct {
	torrents    map[string]map[string]any
	categories  map[string]map[string]any
	tags        []string
	trackers    map[string]any
	serverState map[string]any
}

func (rmd *rawMainData) apply(t *testing.T, body []byte) {
	t.Helper()
	var delta map[string]any
	if err := json.Unmarshal(body, &delta); err != nil {
		t.Fatalf("decoding raw maindata: %v", err)
	}
	if full, _ := delta["full_update"].(bool); full || rmd.torrents == nil {
		*rmd = rawMainData{
			torrents:    map[string]map[string]any{},
			categories:  map[string]map[string]any{},
			trackers:    map[string]any{},
			serverState: map[string]any{},
		}
	}
	rawMergeItems(rmd.torrents, delta["torrents"], delta["torrents_removed"])
	rawMergeItems(rmd.categories, delta["categories"], delta["categories_removed"])
	if tags, isList := delta["tags"].([]any); isList {
		for _, tag := range tags {
			if !slices.Contains(rmd.tags, tag.(string)) {
				rmd.tags = append(rmd.tags, tag.(string))
			}
		}
	}
	if tags, isList := delta["tags_removed"].([]any); isList {
		for _, tag := range tags {
			rmd.tags = slices.DeleteFunc(rmd.tags, func(known string) bool { return known == tag.(string) })
		}
	}
	if trackers, isMap := delta["trackers"].(map[string]any); isMap {
		rawMergeMap(rmd.trackers, trackers)
	}
	if removed, isList := delta["trackers_removed"].([]any); isList {
		for _, tracker := range removed {
			delete(rmd.trackers, tracker.(string))
		}
	}
	if serverState, isMap := delta["server_state"].(map[string]any); isMap {
		rawMergeMap(rmd.serverState, serverState)
	}
}

// decodeRaw re-encodes a raw object and decodes it into out.
func decodeRaw(t *testing.T, raw any, out any) {
	t.Helper()
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encoding raw object: %v", err)
	}
	if err = json.Unmarshal(data, out); err != nil {
		t.Fatalf("decoding raw object into %T: %v (%s)", out, err, data)
	}
}

// checkMainData compares the state merged by MainData.Apply with the reference raw merge.
func checkMainData(t *testing.T, label string, md MainData, ref rawMainData) (ok bool) {
	t.Helper()
	ok = true
	if len(md.Torrents) != len(ref.torrents) {
		t.Errorf("%s: %d torrents in state, %d in the reference", label, len(md.Torrents), len(ref.torrents))
		ok = false
	}
	for hash, raw := range ref.torrents {
		var want TorrentInfo
		decodeRaw(t, raw, &want)
		want.Hash = hash
		if got := md.Torrents[hash]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: torrent %s differs from the reference merge:\n got %+v\nwant %+v", label, hash, got, want)
			ok = false
		}
	}
	if len(md.Categories) != len(ref.categories) {
		t.Errorf("%s: %d categories in state, %d in the reference", label, len(md.Categories), len(ref.categories))
		ok = false
	}
	for name, raw := range ref.categories {
		var want Category
		decodeRaw(t, raw, &want)
		want.Name = name
		if got := md.Categories[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: category %s differs from the reference merge:\n got %+v\nwant %+v", label, name, got, want)
			ok = false
		}
	}
	gotTags, wantTags := slices.Clone(md.Tags), slices.Clone(ref.tags)
	slices.Sort(gotTags)
	slices.Sort(wantTags)
	if !slices.Equal(gotTags, wantTags) {
		t.Errorf("%s: tags %v, reference %v", label, gotTags, wantTags)
		ok = false
	}
	var wantTrackers map[string][]string
	decodeRaw(t, ref.trackers, &wantTrackers)
	if len(wantTrackers) != len(md.Trackers) || (len(wantTrackers) > 0 && !reflect.DeepEqual(md.Trackers, wantTrackers)) {
		t.Errorf("%s: trackers %v, reference %v", label, md.Trackers, wantTrackers)
		ok = false
	}
	var wantState ServerState
	decodeRaw(t, ref.serverState, &wantState)
	if !reflect.DeepEqual(md.ServerState, wantState) {
		t.Errorf("%s: server state differs from the reference merge:\n got %+v\nwant %+v", label, md.ServerState, wantState)
		ok = false
	}
	return
}

// rawTorrentPeers is the reference state of sync/torrentPeers built from the raw responses.
type rawTorrentPeers struct {
	showFlags bool
	peers     map[string]map[string]any
}

func (rtp *rawTorrentPeers) apply(t *testing.T, body []byte) {
	t.Helper()
	var delta map[string]any
	if err := json.Unmarshal(body, &delta); err != nil {
		t.Fatalf("decoding raw torrent peers: %v", err)
	}
	if full, _ := delta["full_update"].(bool); full || rtp.peers == nil {
		*rtp = rawTorrentPeers{peers: map[string]map[string]any{}}
	}
	if showFlags, isBool := delta["show_flags"].(bool); isBool {
		rtp.showFlags = showFlags
	}
	rawMergeItems(rtp.peers, delta["peers"], delta["peers_removed"])
	if !rtp.showFlags { // no country while the countries are not resolved (TorrentPeers.Apply)
		for _, peer := range rtp.peers {
			delete(peer, "country")
			delete(peer, "country_code")
		}
	}
}

func checkTorrentPeers(t *testing.T, label string, tp TorrentPeers, ref rawTorrentPeers) {
	t.Helper()
	if tp.ShowFlags != ref.showFlags {
		t.Errorf("%s: show flags %v, reference %v", label, tp.ShowFlags, ref.showFlags)
	}
	if len(tp.Peers) != len(ref.peers) {
		t.Errorf("%s: %d peers in state, %d in the reference", label, len(tp.Peers), len(ref.peers))
	}
	for address, raw := range ref.peers {
		// null countries (qBittorrent ≥ 5.3 without country resolution) mean "not resolved": empty strings
		var want TorrentPeer
		decodeRaw(t, raw, &want)
		if got := tp.Peers[address]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: peer %s differs from the reference merge:\n got %+v\nwant %+v", label, address, got, want)
		}
	}
}

// syncRecorder records the bodies of the sync responses.
type syncRecorder struct {
	transport http.RoundTripper
	mutex     sync.Mutex
	bodies    map[string][][]byte // by endpoint (maindata, torrentPeers)
}

func (sr *syncRecorder) RoundTrip(req *http.Request) (resp *http.Response, err error) {
	if resp, err = sr.transport.RoundTrip(req); err != nil || resp.StatusCode != http.StatusOK || !strings.HasPrefix(req.URL.Path, "/api/v2/sync/") {
		return
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	sr.mutex.Lock()
	defer sr.mutex.Unlock()
	endpoint := strings.TrimPrefix(req.URL.Path, "/api/v2/sync/")
	sr.bodies[endpoint] = append(sr.bodies[endpoint], body)
	return
}

func (sr *syncRecorder) last(t *testing.T, endpoint string) []byte {
	t.Helper()
	sr.mutex.Lock()
	defer sr.mutex.Unlock()
	if len(sr.bodies[endpoint]) == 0 {
		t.Fatalf("no %s response recorded", endpoint)
	}
	return sr.bodies[endpoint][len(sr.bodies[endpoint])-1]
}

// volatileTorrentFields are the TorrentInfo fields that can change between a sync/maindata poll and the
// torrent list request that follows it (transfer counters, swarm and activity data, state).
var volatileTorrentFields = []string{
	"AmountLeft", "Availability", "Completed", "CompletionOn", "ConnectionsCount", "DownloadSpeed", "Downloaded",
	"DownloadedSession", "ETA", "LastActivity", "NumComplete", "NumIncomplete", "NumLeeches", "NumSeeds",
	"PiecesHave", "Popularity", "Progress", "Ratio", "Reannounce", "SeedingTime", "SeenComplete", "State",
	"TimeActive", "TotalWasted", "Tracker", "Uploaded", "UploadedSession", "UploadSpeed",
	// only sent by sync/maindata
	"HasTrackerWarning", "HasTrackerError", "HasOtherAnnounceError",
}

// diffTorrentInfos returns the non volatile fields that differ between two TorrentInfo.
func diffTorrentInfos(got, want TorrentInfo) (diffs []string) {
	gotValue, wantValue := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := 0; i < gotValue.NumField(); i++ {
		name := gotValue.Type().Field(i).Name
		if slices.Contains(volatileTorrentFields, name) {
			continue
		}
		if !reflect.DeepEqual(gotValue.Field(i).Interface(), wantValue.Field(i).Interface()) {
			diffs = append(diffs, name)
		}
	}
	return
}

func TestSyncDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	// leave nothing on the server: the content of the deleted test torrent must really be deleted ("move to
	// trash", the qBittorrent 5.0 default, keeps it on servers without a trash folder), and it is downloaded
	// to serverScratchDir without the incomplete folder (enabled by default on 5.3: /downloads/temp)
	if prefs, err := c.GetApplicationPreferences(ctx); err != nil {
		t.Fatalf("GetApplicationPreferences: %v", err)
	} else if prefs.TorrentContentRemoveOption != nil && *prefs.TorrentContentRemoveOption != TorrentContentRemoveDelete {
		original := *prefs.TorrentContentRemoveOption
		if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{TorrentContentRemoveOption: TorrentContentRemoveDelete.Ptr()}); err != nil {
			t.Fatalf("SetApplicationPreferences (content remove option): %v", err)
		}
		t.Cleanup(func() {
			_ = c.SetApplicationPreferences(ctx, ApplicationPreferences{TorrentContentRemoveOption: original.Ptr()})
		})
	}
	// record the raw sync responses to compare the merged states with a reference merge
	recorder := &syncRecorder{transport: c.client.Transport, bodies: map[string][][]byte{}}
	if recorder.transport == nil {
		recorder.transport = http.DefaultTransport
	}
	c.client.Transport = recorder
	defer func() { c.client.Transport = recorder.transport }()

	// ── get main data (full update) ─────────────────────────
	full, err := c.GetMainDataDelta(ctx, 0)
	if err != nil {
		t.Fatalf("GetMainDataDelta: %v", err)
	}
	if !full.FullUpdate || full.ServerState == nil || full.ServerState.ConnectionStatus == nil || *full.ServerState.ConnectionStatus == "" {
		t.Fatalf("GetMainDataDelta full update: unexpected %+v", full)
	}
	t.Logf("main data: rid=%d torrents=%d categories=%d tags=%d", full.RID, len(full.Torrents), len(full.Categories), len(full.Tags))
	if raw := recorder.last(t, "maindata"); !bytes.Contains(raw, []byte(`"free_space_on_disk"`)) {
		t.Errorf("full update without free_space_on_disk: %.200s", raw)
	}

	// ── incremental main data ───────────────────────────────
	incremental, err := c.GetMainDataDelta(ctx, full.RID)
	if err != nil {
		t.Fatalf("GetMainDataDelta (incremental): %v", err)
	}
	if incremental.FullUpdate || incremental.RID == full.RID {
		t.Errorf("incremental main data: full_update=%v rid=%d (previous %d)", incremental.FullUpdate, incremental.RID, full.RID)
	}

	// ── merged state over a running torrent ─────────────────
	t.Run("main_data_state", func(t *testing.T) {
		// the seeder never completes fixturePartial: the torrent downloads what it has, then stays connected to it
		seeder := requireSeeder(t)
		hash := fixturePartial.hash
		const (
			tag      = "qbtapi-sync-tag"
			category = "qbtapi-sync-cat"
		)
		// cleanup leftovers, then add the torrent (started)
		_ = c.DeleteTorrents(ctx, []string{hash}, true)
		_ = c.DeleteCategories(ctx, []string{category})
		_ = c.DeleteTags(ctx, []string{tag})
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{fixturePartial.fileName(): fixturePartial.data(t)}, nil, &AddNewTorrentsOptions{
			SavePath:        String(serverScratchDir),
			UseDownloadPath: Bool(false),
		}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		defer func() {
			_ = c.DeleteTorrents(ctx, []string{hash}, true)
			_ = c.DeleteCategories(ctx, []string{category})
			_ = c.DeleteTags(ctx, []string{tag})
		}()
		if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
			t.Fatal("added torrent not listed")
		}

		var (
			state     MainData // zero value: the first call gets a full update
			reference rawMainData
			polls     int
			start     = time.Now()
		)
		poll := func(label string) {
			t.Helper()
			delta, err := c.SyncMainData(ctx, &state)
			if err != nil {
				t.Fatalf("%s: SyncMainData: %v", label, err)
			}
			polls++
			raw := recorder.last(t, "maindata")
			// every key sent is mapped: the delta is encoded back with the same keys and values
			var sent map[string]any
			if err = json.Unmarshal(raw, &sent); err != nil {
				t.Fatalf("%s: decoding raw maindata: %v", label, err)
			}
			if serverState, isMap := sent["server_state"].(map[string]any); isMap && serverState["free_space_on_disk"] == float64(-1) {
				serverState["free_space_on_disk"] = float64(0) // not computed yet (fresh server): decoded to 0
			}
			compareWireMaps(t, label, encodedKeys(t, delta), sent)
			reference.apply(t, raw)
			if !checkMainData(t, label, state, reference) {
				t.FailNow()
			}
		}
		// converge polls until the merged torrent matches a fresh torrent list entry (the server publishes
		// the changes at its refresh interval, so the first poll after an action may still lag behind)
		converge := func(label string, accept func(TorrentInfo) bool) {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second)
			for {
				poll(label)
				list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{hash}})
				if err != nil {
					t.Fatalf("%s: GetTorrentList: %v", label, err)
				}
				if len(list) != 1 {
					t.Fatalf("%s: torrent not listed", label)
				}
				merged, found := state.Torrents[hash]
				var diffs []string
				if found {
					diffs = diffTorrentInfos(merged, list[0])
				}
				if found && len(diffs) == 0 && (accept == nil || accept(merged)) {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: merged torrent never matched the torrent list (found=%v, differing fields %v):\nmerged %+v\nlisted %+v", label, found, diffs, merged, list[0])
				}
				time.Sleep(time.Second)
			}
		}

		converge("initial", nil)
		for i := 0; i < 3; i++ {
			time.Sleep(2 * time.Second)
			converge("running", nil)
		}
		// ── torrent peers state (while the torrent runs, connected to the seeder, before it is ever stopped: the
		// server waits a minute before reconnecting to a peer) ─────
		// the peer countries stay unresolved: resolving them makes the server download its GeoIP database from
		// the internet (and a local peer has no country). qBittorrent ≥ 5.2 then sends null countries, older
		// servers no country keys: TorrentPeers.Apply leaves them empty (both shapes, and the change from
		// resolved countries, are checked offline by peers_country_null).
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil || prefs.ResolvePeerCountries == nil {
			t.Fatalf("GetApplicationPreferences (resolve_peer_countries): %v", err)
		}
		if *prefs.ResolvePeerCountries {
			t.Fatal("resolve_peer_countries is enabled on the server: the test would make it download its GeoIP database")
		}
		peers := TorrentPeers{Hash: hash}
		var peersReference rawTorrentPeers
		seenSeeder := false
		for i := 0; i < 4 || (!seenSeeder && i < 30); i++ {
			delta, err := c.SyncTorrentPeers(ctx, &peers)
			if err != nil {
				t.Fatalf("SyncTorrentPeers: %v", err)
			}
			raw := recorder.last(t, "torrentPeers")
			var sent map[string]any
			if err = json.Unmarshal(raw, &sent); err != nil {
				t.Fatalf("decoding raw torrent peers: %v", err)
			}
			compareWireMaps(t, "peers", encodedKeys(t, delta), sent)
			peersReference.apply(t, raw)
			checkTorrentPeers(t, "peers", peers, peersReference)
			if _, found := peers.Peers[seeder]; found {
				seenSeeder = true
			}
			time.Sleep(time.Second)
		}
		t.Logf("torrent peers: rid=%d peers=%d show_flags=%v", peers.RID, len(peers.Peers), peers.ShowFlags)
		if !seenSeeder {
			t.Errorf("the seeder %s never listed among the peers of the running torrent: %v", seeder, slices.Sorted(maps.Keys(peers.Peers)))
		}
		if peers.ShowFlags {
			t.Error("countries not resolved: ShowFlags true")
		}
		for address, peer := range peers.Peers {
			if peer.Country != "" || peer.CountryCode != "" {
				t.Errorf("countries not resolved: peer %s has the country %q (%q)", address, peer.Country, peer.CountryCode)
			}
		}

		// ── torrent peers of two torrents polled alternately ─
		// the server keeps a single peers sync state per session: each switch to the other torrent gets a full
		// update. Here every peer of the running torrent leaves between its two polls, with a poll of a torrent
		// without peers in between: a delta computed against the response of the other torrent would keep them
		t.Run("torrent_peers_switch", func(t *testing.T) {
			testTorrentPeersSwitch(t, c, ctx, hash)
		})
		if err := c.StartTorrents(ctx, []string{hash}); err != nil {
			t.Fatalf("StartTorrents: %v", err)
		}
		converge("started (peers switch)", func(ti TorrentInfo) bool { return !isTorrentStopped(ti.State) })
		limit := SpeedFromBytes(1048576)
		if err := c.SetTorrentDownloadLimit(ctx, []string{hash}, limit); err != nil {
			t.Fatalf("SetTorrentDownloadLimit: %v", err)
		}
		converge("download limit", func(ti TorrentInfo) bool { return ti.DownloadSpeedLimit == limit })
		if err := c.CreateTags(ctx, []string{tag}); err != nil {
			t.Fatalf("CreateTags: %v", err)
		}
		if err := c.AddTorrentTags(ctx, []string{hash}, []string{tag}); err != nil {
			t.Fatalf("AddTorrentTags: %v", err)
		}
		converge("tag", func(ti TorrentInfo) bool { return slices.Contains(ti.Tags, tag) })
		if !slices.Contains(state.Tags, tag) {
			t.Errorf("tag %q not in the merged tags %v", tag, state.Tags)
		}
		if err := c.CreateCategory(ctx, category, &CategoryOptions{SavePath: String("/downloads/sync")}); err != nil {
			t.Fatalf("CreateCategory: %v", err)
		}
		if err := c.SetTorrentCategory(ctx, []string{hash}, category); err != nil {
			t.Fatalf("SetTorrentCategory: %v", err)
		}
		converge("category", func(ti TorrentInfo) bool { return ti.Category == category })
		if cat, found := state.Categories[category]; !found || cat.Name != category || cat.SavePath != "/downloads/sync" {
			t.Errorf("category %q not merged: %+v", category, state.Categories[category])
		}
		if err := c.EditCategory(ctx, category, &CategoryOptions{SavePath: String("/downloads/sync2")}); err != nil {
			t.Fatalf("EditCategory: %v", err)
		}
		converge("category edit", func(TorrentInfo) bool { return state.Categories[category].SavePath == "/downloads/sync2" })
		if err := c.StopTorrents(ctx, []string{hash}); err != nil {
			t.Fatalf("StopTorrents: %v", err)
		}
		converge("stopped", func(ti TorrentInfo) bool { return isTorrentStopped(ti.State) })
		if err := c.StartTorrents(ctx, []string{hash}); err != nil {
			t.Fatalf("StartTorrents: %v", err)
		}
		converge("started", func(ti TorrentInfo) bool { return !isTorrentStopped(ti.State) })
		if err := c.SetTorrentDownloadLimit(ctx, []string{hash}, UnlimitedSpeedLimit()); err != nil {
			t.Fatalf("SetTorrentDownloadLimit (unlimited): %v", err)
		}
		converge("unlimited", func(ti TorrentInfo) bool { return ti.DownloadSpeedLimit.IsUnlimited() })

		if err := c.RemoveTorrentTags(ctx, []string{hash}, []string{tag}); err != nil {
			t.Fatalf("RemoveTorrentTags: %v", err)
		}
		if err := c.DeleteTags(ctx, []string{tag}); err != nil {
			t.Fatalf("DeleteTags: %v", err)
		}
		converge("untag", func(ti TorrentInfo) bool { return len(ti.Tags) == 0 && !slices.Contains(state.Tags, tag) })
		for polls < 10 || time.Since(start) < 20*time.Second {
			time.Sleep(2 * time.Second)
			converge("idle", nil)
		}

		// ── removal ─────────────────────────────────────────
		if err := c.DeleteTorrents(ctx, []string{hash}, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}
		if err := c.DeleteCategories(ctx, []string{category}); err != nil {
			t.Fatalf("DeleteCategories: %v", err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			poll("removal")
			_, torrentFound := state.Torrents[hash]
			_, categoryFound := state.Categories[category]
			trackerUsed := false
			for _, hashes := range state.Trackers {
				trackerUsed = trackerUsed || slices.Contains(hashes, hash)
			}
			if !torrentFound && !categoryFound && !trackerUsed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("removed items still in the state: torrent=%v category=%v tracker=%v", torrentFound, categoryFound, trackerUsed)
			}
			time.Sleep(time.Second)
		}
		t.Logf("main data state: %d polls in %v, final rid=%d", polls, time.Since(start).Round(time.Second), state.RID)
	})

	// ── a poll whose answer is lost ─────────────────────────
	// (B1) the server processed the request, the client did not get the answer: qBittorrent ≤ 5.2 computes the next
	// deltas from that answer, a torrent it added came back with only its later changes (no name, no size). The poll
	// after a failed one gets a full update
	t.Run("main_data_lost_answer", func(t *testing.T) {
		data, hash := generatedTorrentFile("qbtapi-sync-lost")
		const tag = "qbtapi-sync-lost"
		_ = c.DeleteTorrents(ctx, []string{hash}, true)
		defer func() {
			_ = c.DeleteTorrents(ctx, []string{hash}, true)
			_ = c.DeleteTags(ctx, []string{tag})
		}()
		endpoint, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		dropper := &answerDropper{transport: http.DefaultTransport}
		lossy, err := New(endpoint, c.auth, WithHTTPClient(&http.Client{Transport: dropper}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		var state MainData
		for range 2 {
			if _, err = lossy.SyncMainData(ctx, &state); err != nil {
				t.Fatalf("SyncMainData: %v", err)
			}
		}
		if _, err = c.AddNewTorrents(ctx, map[string][]byte{"lost.torrent": data}, nil, &AddNewTorrentsOptions{
			Stopped:         Bool(true),
			SavePath:        String(serverScratchDir),
			UseDownloadPath: Bool(false),
		}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
			t.Fatal("added torrent not listed")
		}
		time.Sleep(2 * time.Second) // the server publishes the new torrent at its refresh interval
		dropper.armed.Store(true)
		if _, err = lossy.SyncMainData(ctx, &state); err == nil {
			t.Fatal("the poll whose answer was dropped succeeded")
		}
		// a later change of the torrent, then the next poll
		if err = c.AddTorrentTags(ctx, []string{hash}, []string{tag}); err != nil {
			t.Fatalf("AddTorrentTags: %v", err)
		}
		time.Sleep(2 * time.Second)
		delta, err := lossy.SyncMainData(ctx, &state)
		if err != nil {
			t.Fatalf("SyncMainData after the lost answer: %v", err)
		}
		merged := state.Torrents[hash]
		if !delta.FullUpdate || merged.Name != "qbtapi-sync-lost" || merged.TotalSize.Bytes() != 16 || merged.SavePath != serverScratchDir {
			t.Errorf("torrent merged after the lost answer (full update %v): name %q, size %v, save path %q", delta.FullUpdate, merged.Name, merged.TotalSize, merged.SavePath)
		}
	})

	// ── torrent peers of an unknown torrent ─────────────────
	if _, err := c.GetTorrentPeersDelta(ctx, "0000000000000000000000000000000000000000", 0); !isHTTPStatus(err, http.StatusNotFound) {
		t.Errorf("GetTorrentPeersDelta (unknown torrent): expected a 404 HTTPError, got %v", err)
	}
}

// answerDropper is a transport losing, once armed, the answer of the next sync/maindata request: the server
// processed it, the client gets an error (a connection broken after the server answered).
type answerDropper struct {
	transport http.RoundTripper
	armed     atomic.Bool
}

func (ad *answerDropper) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := ad.transport.RoundTrip(req)
	if err == nil && strings.HasSuffix(req.URL.Path, "/sync/maindata") && ad.armed.CompareAndSwap(true, false) {
		drainAndClose(response.Body)
		return nil, errors.New("connection reset after the server answered (simulated)")
	}
	return response, err
}

// testTorrentPeersSwitch polls the peers of the running torrent hash (connected to the seeder) and of another
// torrent without peers alternately, the running torrent being stopped (every peer leaves) between its two polls:
// the switches get full updates, the merged states match fresh full updates, and a torrent polled again gets
// deltas. It leaves the torrent hash stopped.
func testTorrentPeersSwitch(t *testing.T, c *Client, ctx context.Context, hash string) {
	t.Helper()
	other, otherHash := generatedTorrentFile("qbtapi-sync-peers-other")
	if _, err := c.AddNewTorrents(ctx, map[string][]byte{"other.torrent": other}, nil, &AddNewTorrentsOptions{
		Stopped:         Bool(true),
		SavePath:        String(serverScratchDir),
		UseDownloadPath: Bool(false),
	}); err != nil {
		t.Fatalf("AddNewTorrents (peers switch): %v", err)
	}
	defer func() {
		if err := c.DeleteTorrents(ctx, []string{otherHash}, true); err != nil {
			t.Errorf("DeleteTorrents (peers switch): %v", err)
		}
	}()
	if _, found := waitTorrent(t, c, ctx, otherHash, nil, torrentStateTimeout); !found {
		t.Fatal("torrent without peers not listed")
	}
	poll := func(label string, state *TorrentPeers, wantFull bool) {
		t.Helper()
		delta, err := c.SyncTorrentPeers(ctx, state)
		if err != nil {
			t.Fatalf("%s: SyncTorrentPeers: %v", label, err)
		}
		if delta.FullUpdate != wantFull {
			t.Errorf("%s: full update %v, want %v (rid %d, %d peers merged)", label, delta.FullUpdate, wantFull, state.RID, len(state.Peers))
		}
	}
	// a fresh state of the running torrent, once it has peers: its only poll gets the rid 1
	var running TorrentPeers
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
		running = TorrentPeers{Hash: hash}
		poll("running torrent", &running, true)
		if len(running.Peers) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the running torrent never got a peer (the seeder of the setup)")
		}
	}
	t.Logf("peers switch: %d peers on the running torrent (rid %d)", len(running.Peers), running.RID)
	idle := TorrentPeers{Hash: otherHash}
	poll("torrent without peers", &idle, true) // rid 0: restarts the response IDs of the session (rid 1 again)
	// every peer of the running torrent leaves
	if err := c.StopTorrents(ctx, []string{hash}); err != nil {
		t.Fatalf("StopTorrents (peers switch): %v", err)
	}
	if _, stopped := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool {
		return isTorrentStopped(ti.State) && ti.NumSeeds == 0 && ti.NumLeeches == 0
	}, torrentStateTimeout); !stopped {
		t.Fatal("stopped torrent still connected to peers")
	}
	time.Sleep(2 * time.Second)
	poll("running torrent after the other one", &running, true)
	poll("same torrent again", &running, false)
	poll("torrent without peers after the other one", &idle, true)
	// the merged states match fresh full updates (GetTorrentPeersDelta: the next SyncTorrentPeers of the client
	// gets a full update, the states are not polled again)
	for _, state := range []TorrentPeers{running, idle} {
		fresh, err := c.GetTorrentPeersDelta(ctx, state.Hash, 0)
		if err != nil {
			t.Fatalf("GetTorrentPeersDelta (fresh %s): %v", state.Hash, err)
		}
		reference := TorrentPeers{Hash: state.Hash}
		reference.Apply(fresh)
		if !fresh.FullUpdate || !reflect.DeepEqual(state.Peers, reference.Peers) || state.ShowFlags != reference.ShowFlags {
			t.Errorf("merged peers of %s differ from a fresh full update:\n merged %v\n  fresh %v", state.Hash,
				slices.Sorted(maps.Keys(state.Peers)), slices.Sorted(maps.Keys(reference.Peers)))
		}
	}
}
