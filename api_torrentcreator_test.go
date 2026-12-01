package qbtapi

import (
	"context"
	"net/http"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hekmon/cunits/v3"
)

func TestTorrentCreatorDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	atLeast52 := serverVersionAtLeast(t, c, ctx, 5, 2)
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)

	waitTask := func(t *testing.T, taskID string) (task TorrentCreatorTask) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var err error
			if task, err = c.GetTorrentCreatorTask(ctx, taskID); err != nil {
				t.Fatalf("GetTorrentCreatorTask: %v", err)
			}
			if task.Status == TorrentCreatorTaskFinished || task.Status == TorrentCreatorTaskFailed {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("task %s not finished after 30s: %+v", taskID, task)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// every key decoded is encoded back (times only in the qBittorrent ≥ 5.3 Unix format)
	checkWire := func(t *testing.T, taskID string) {
		t.Helper()
		raw, _ := getRawJSON(t, c, ctx, torrentCreatorAPIName, "status", map[string]string{"taskID": taskID}).([]any)
		task, err := c.GetTorrentCreatorTask(ctx, taskID)
		if err != nil || len(raw) != 1 {
			t.Fatalf("GetTorrentCreatorTask: %v (raw %v)", err, raw)
		}
		encoded := encodedKeys(t, task)
		want := raw[0].(map[string]any)
		for _, key := range []string{"trackers", "urlSeeds"} {
			if urls, _ := want[key].([]any); len(urls) == 1 && urls[0] == "" {
				delete(want, key) // the server sends [""] for no tracker (no web seed): decoded as nil, not encoded
			}
		}
		if !atLeast53 {
			for _, key := range []string{"timeAdded", "timeStarted", "timeFinished"} {
				if text, isText := want[key].(string); isText {
					parsed, err := time.Parse(torrentCreatorTextDateLayout, text)
					if err != nil {
						t.Fatalf("%s %q: %v", key, text, err)
					}
					want[key] = float64(parsed.Unix())
				}
			}
		}
		if !reflect.DeepEqual(encoded, want) {
			t.Errorf("task: encoded %v, server sent %v", encoded, want)
		}
	}

	// ── input validation and unknown tasks ──────────────────
	if _, err := c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{}); err == nil {
		t.Error("AddTorrentCreatorTask without SourcePath: expected an error")
	}
	if _, err := c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/src", Trackers: [][]string{{"http://a.example/announce", " "}}}); err == nil {
		t.Error("AddTorrentCreatorTask with a blank tracker URL: expected an error")
	}
	if _, err := c.GetTorrentCreatorTask(ctx, "qbtapi-no-such-task"); !isHTTPStatus(err, http.StatusNotFound) {
		t.Errorf("GetTorrentCreatorTask (unknown): expected a 404 HTTPError, got %v", err)
	}
	if _, err := c.GetTorrentCreatorTaskFile(ctx, "qbtapi-no-such-task"); !isHTTPStatus(err, http.StatusNotFound) {
		t.Errorf("GetTorrentCreatorTaskFile (unknown): expected a 404 HTTPError, got %v", err)
	}
	if err := c.DeleteTorrentCreatorTask(ctx, "qbtapi-no-such-task"); !isHTTPStatus(err, http.StatusNotFound) {
		t.Errorf("DeleteTorrentCreatorTask (unknown): expected a 404 HTTPError, got %v", err)
	}

	// ── a missing source makes the task fail ────────────────
	t.Run("failed_task", func(t *testing.T) {
		taskID, err := c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: "/qbtapi_no_such_source", StartSeeding: Bool(false)})
		if err != nil {
			t.Fatalf("AddTorrentCreatorTask: %v", err)
		}
		defer func() { _ = c.DeleteTorrentCreatorTask(ctx, taskID) }()
		task := waitTask(t, taskID)
		if task.Status != TorrentCreatorTaskFailed || task.ErrorMessage == "" || task.TimeAdded.IsZero() {
			t.Fatalf("task with a missing source: %+v", task)
		}
		checkWire(t, taskID)
		if _, err = c.GetTorrentCreatorTaskFile(ctx, taskID); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("GetTorrentCreatorTaskFile (failed task): expected a 409 HTTPError, got %v", err)
		}
	})

	// ── create a real torrent (needs a source file on the server) ─
	t.Run("created_torrent", func(t *testing.T) {
		source := os.Getenv("QBT_TEST_CREATOR_SOURCE")
		if source == "" {
			t.Skip("set QBT_TEST_CREATOR_SOURCE to a small file as seen by the server to create a torrent from it")
		}
		// a piece size other than the automatic one (16 KiB for this source): 32 KiB, sent in bytes
		const pieceSize = 32768
		options := TorrentCreatorTaskOptions{
			SourcePath:   source,
			PieceSize:    Bits(cunits.ImportInBytes(pieceSize)),
			StartSeeding: Bool(false),
			Private:      Bool(true),
			Comment:      String("qbtapi comment"),
			Source:       String("qbtapi-source"),
			Trackers: [][]string{{"http://tracker1.example/announce"}, {"http://tracker2.example/announce",
				"http://tracker3.example/caf\u00e9/announce?x=1|2", "http://tracker4.example/a%2Bb/announce"}},
			WebSeeds: []string{"http://seed.example/file", "http://seed.example/my file"},
		}
		// the URLs the server stores: qBittorrent ≥ 5.2 decodes their percent-escapes once more (the library
		// escapes the characters a URI cannot contain, the given "%2B" is decoded), 5.0 and 5.1 do not
		storedTrackers := [][]string{{"http://tracker1.example/announce"}, {"http://tracker2.example/announce",
			"http://tracker3.example/caf\u00e9/announce?x=1|2", "http://tracker4.example/a+b/announce"}}
		storedSeeds := []string{"http://seed.example/file", "http://seed.example/my file"}
		if !atLeast52 {
			storedTrackers[1][1], storedTrackers[1][2] = "http://tracker3.example/caf%C3%A9/announce?x=1%7C2", "http://tracker4.example/a%2Bb/announce"
			storedSeeds[1] = "http://seed.example/my%20file"
		}
		taskID, err := c.AddTorrentCreatorTask(ctx, options)
		if err != nil {
			t.Fatalf("AddTorrentCreatorTask: %v", err)
		}
		deleted := false
		defer func() {
			if !deleted {
				_ = c.DeleteTorrentCreatorTask(ctx, taskID)
			}
		}()
		task := waitTask(t, taskID)
		if task.Status != TorrentCreatorTaskFinished || task.ID != taskID || task.SourcePath != source || !task.Private ||
			task.Comment != "qbtapi comment" || task.PieceSize.Bytes() != pieceSize || task.TimeFinished.Before(task.TimeAdded) ||
			!reflect.DeepEqual(task.Trackers, storedTrackers) || !reflect.DeepEqual(task.WebSeeds, storedSeeds) {
			t.Fatalf("finished task: %+v", task)
		}
		if atLeast53 != (task.IgnoreDotfiles != nil) {
			t.Errorf("ignoreDotfiles presence: %v", task.IgnoreDotfiles)
		}
		t.Logf("task: status=%s piece size=%v source=%q added=%v finished=%v", task.Status, task.PieceSize, task.Source, task.TimeAdded, task.TimeFinished)
		checkWire(t, taskID)
		tasks, err := c.GetTorrentCreatorTasks(ctx)
		if err != nil {
			t.Fatalf("GetTorrentCreatorTasks: %v", err)
		}
		found := false
		for _, listed := range tasks {
			found = found || listed.ID == taskID
		}
		if !found {
			t.Errorf("task %s not listed in %+v", taskID, tasks)
		}
		// the .torrent file holds the source file, the piece size, the source, the trackers, the web seeds and
		// the private flag (decoded independently of the library)
		torrentFile, err := c.GetTorrentCreatorTaskFile(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTorrentCreatorTaskFile: %v", err)
		}
		decoded, err := decodeBencode(torrentFile)
		if err != nil {
			t.Fatalf("decoding the created torrent: %v (%.300q)", err, torrentFile)
		}
		metainfo, _ := decoded.(map[string]any)
		info, _ := metainfo["info"].(map[string]any)
		var announceList []string
		tiers, _ := metainfo["announce-list"].([]any)
		for _, tier := range tiers {
			urls, _ := tier.([]any)
			for _, item := range urls {
				trackerURL, _ := item.(string)
				announceList = append(announceList, trackerURL)
			}
		}
		var webSeeds []string
		urlList, _ := metainfo["url-list"].([]any)
		for _, item := range urlList {
			webSeed, _ := item.(string)
			webSeeds = append(webSeeds, webSeed)
		}
		if info["name"] != path.Base(source) || info["piece length"] != int64(pieceSize) || info["length"] != int64(262144) ||
			info["private"] != int64(1) || metainfo["comment"] != "qbtapi comment" {
			t.Errorf("created torrent: name %v, piece length %v, length %v, private %v, comment %v", info["name"], info["piece length"],
				info["length"], info["private"], metainfo["comment"])
		}
		if !slices.Equal(announceList, slices.Concat(storedTrackers...)) || !slices.Equal(webSeeds, storedSeeds) {
			t.Errorf("created torrent: trackers %q, web seeds %q; want %q, %q", announceList, webSeeds, slices.Concat(storedTrackers...), storedSeeds)
		}
		// the source field (qBittorrent 5.0.0 to 5.0.2 write the comment in it instead)
		wantSource := "qbtapi-source"
		if !serverVersion(t, c, ctx).AtLeast("5.0.3") {
			wantSource = "qbtapi comment"
		}
		if info["source"] != wantSource {
			t.Errorf("created torrent: source %v, want %q", info["source"], wantSource)
		}
		// delete the task: it is gone
		if err = c.DeleteTorrentCreatorTask(ctx, taskID); err != nil {
			t.Fatalf("DeleteTorrentCreatorTask: %v", err)
		}
		deleted = true
		if _, err = c.GetTorrentCreatorTask(ctx, taskID); !isHTTPStatus(err, http.StatusNotFound) {
			t.Errorf("GetTorrentCreatorTask after delete: expected a 404 HTTPError, got %v", err)
		}
	})

	// ── the info hashes of created v1, v2 and hybrid torrents, computed locally, are the server ones ─
	t.Run("created_torrent_info_hashes", func(t *testing.T) {
		source := os.Getenv("QBT_TEST_CREATOR_SOURCE")
		if source == "" {
			t.Skip("set QBT_TEST_CREATOR_SOURCE to a small file as seen by the server to create a torrent from it")
		}
		build, err := c.GetBuildInfo(ctx)
		if err != nil {
			t.Fatalf("GetBuildInfo: %v", err)
		}
		// a server built with libtorrent 1.2 ignores the format and only creates v1 torrents
		formats := []TorrentFormat{TorrentFormatV1}
		if strings.HasPrefix(build.LibTorrent, "2.") {
			formats = append(formats, TorrentFormatV2, TorrentFormatHybrid)
		}
		t.Logf("libtorrent %s: formats %v", build.LibTorrent, formats)
		for _, format := range formats {
			taskID, err := c.AddTorrentCreatorTask(ctx, TorrentCreatorTaskOptions{SourcePath: source, StartSeeding: Bool(false), Format: format.Ptr()})
			if err != nil {
				t.Fatalf("%s: AddTorrentCreatorTask: %v", format, err)
			}
			if task := waitTask(t, taskID); task.Status != TorrentCreatorTaskFinished {
				t.Fatalf("%s: task not finished: %+v", format, task)
			}
			torrentFile, err := c.GetTorrentCreatorTaskFile(ctx, taskID)
			if err != nil {
				t.Fatalf("%s: GetTorrentCreatorTaskFile: %v", format, err)
			}
			if err = c.DeleteTorrentCreatorTask(ctx, taskID); err != nil {
				t.Errorf("%s: DeleteTorrentCreatorTask: %v", format, err)
			}
			hashes, err := TorrentFileInfoHashes(torrentFile)
			if err != nil {
				t.Fatalf("%s: TorrentFileInfoHashes: %v", format, err)
			}
			if (hashes.V1 != "") != (format != TorrentFormatV2) || (hashes.V2 != "") != (format != TorrentFormatV1) {
				t.Errorf("%s: info hashes %+v", format, hashes)
			}
			// add it (stopped, its data is not in the default save path) and compare with the server hashes
			id := hashes.TorrentID()
			_ = c.DeleteTorrents(ctx, []string{id}, false) // a leftover of an earlier run
			result, err := c.AddNewTorrents(ctx, map[string][]byte{"qbtapi-" + string(format) + ".torrent": torrentFile}, nil, &AddNewTorrentsOptions{Stopped: Bool(true)})
			if err != nil {
				t.Fatalf("%s: AddNewTorrents: %v", format, err)
			}
			if atLeast52 && !slices.Equal(result.AddedTorrentIDs, []string{id}) {
				t.Errorf("%s: added torrent IDs %v, want [%s]", format, result.AddedTorrentIDs, id)
			}
			torrent, found := waitTorrent(t, c, ctx, id, nil, torrentStateTimeout)
			if !found || torrent.Hash != id || torrent.InfoHashV1 != hashes.V1 || torrent.InfoHashV2 != hashes.V2 {
				t.Errorf("%s: the server identifies the torrent %+v as %+v", format, hashes, torrent)
			} else if magnetHashes, err := MagnetURIInfoHashes(torrent.MagnetURI); err != nil || magnetHashes != hashes {
				t.Errorf("%s: info hashes of the magnet URI %s: %+v (%v), want %+v", format, torrent.MagnetURI, magnetHashes, err, hashes)
			}
			if err = c.DeleteTorrents(ctx, []string{id}, false); err != nil {
				t.Fatalf("%s: DeleteTorrents: %v", format, err)
			}
			if list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{id}}); err != nil || len(list) != 0 {
				t.Errorf("%s: torrent still listed after its deletion: %v (%v)", format, list, err)
			}
		}
	})
}
