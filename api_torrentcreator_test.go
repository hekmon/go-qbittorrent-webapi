package qbtapi

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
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
		if trackers, _ := want["trackers"].([]any); len(trackers) == 1 && trackers[0] == "" {
			delete(want, "trackers") // the server sends [""] for no tracker: decoded as nil, not encoded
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
		options := TorrentCreatorTaskOptions{
			SourcePath:   source,
			StartSeeding: Bool(false),
			Private:      Bool(true),
			Comment:      String("qbtapi comment"),
			Source:       String("qbtapi-source"),
			Trackers: [][]string{{"http://tracker1.example/announce"}, {"http://tracker2.example/announce",
				"http://tracker3.example/caf\u00e9/announce?x=1|2", "http://tracker4.example/a%2Bb/announce"}},
			URLSeeds: []string{"http://seed.example/file", "http://seed.example/my file"},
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
			task.Comment != "qbtapi comment" || task.PieceSize.Bytes() <= 0 || task.TimeFinished.Before(task.TimeAdded) ||
			!reflect.DeepEqual(task.Trackers, storedTrackers) || !reflect.DeepEqual(task.URLSeeds, storedSeeds) {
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
		// the .torrent file holds the source file, the trackers, the web seed and the private flag
		torrentFile, err := c.GetTorrentCreatorTaskFile(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTorrentCreatorTaskFile: %v", err)
		}
		name := path.Base(source)
		wanted := []string{"d", "4:infod", strconv.Itoa(len(name)) + ":" + name, "7:privatei1e", "14:qbtapi comment",
			"32:http://tracker1.example/announce", "24:http://seed.example/file", "12:piece lengthi" + strconv.FormatInt(int64(task.PieceSize.Bytes()), 10) + "e"}
		for _, stored := range append(slices.Clone(storedTrackers[1][1:]), storedSeeds[1]) {
			wanted = append(wanted, strconv.Itoa(len(stored))+":"+stored)
		}
		for _, want := range wanted {
			if !bytes.Contains(torrentFile, []byte(want)) {
				t.Errorf("created torrent without %q: %.300q", want, torrentFile)
			}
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
}
