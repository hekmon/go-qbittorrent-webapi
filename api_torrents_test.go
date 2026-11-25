package qbtapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const torrentStateTimeout = 30 * time.Second

// serverScratchDir is an existing folder the server can write to (on any Linux or macOS server) used as
// save / download path target: the API can not remove folders, so the scenario never makes the server
// create one (the content written there is removed with the torrents).
const serverScratchDir = "/tmp"

// isTorrentStopped returns true for every state a stopped torrent can report.
func isTorrentStopped(state TorrentState) bool {
	switch state {
	case TorrentStateStoppedDownloading, TorrentStateStoppedUploading:
		return true
	default:
		return false
	}
}

// serverVersionAtLeast reports whether the server application version is at least major.minor.
func serverVersionAtLeast(t *testing.T, c *Client, ctx context.Context, major, minor int) bool {
	t.Helper()
	version, err := c.GetApplicationVersion(ctx)
	if err != nil {
		t.Fatalf("GetApplicationVersion: %v", err)
	}
	var gotMajor, gotMinor int
	if _, err = fmt.Sscanf(version, "v%d.%d", &gotMajor, &gotMinor); err != nil {
		t.Fatalf("parsing application version %q: %v", version, err)
	}
	return gotMajor > major || (gotMajor == major && gotMinor >= minor)
}

// isHTTPStatus reports whether err wraps a HTTPError with the given status code.
func isHTTPStatus(err error, statusCode int) bool {
	var httpErr HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == statusCode
}

// waitTorrent polls the torrent list until the torrent identified by hash exists and
// accept returns true for it (accept may be nil), or until timeout. The last seen entry
// is returned (nil if the torrent never appeared).
func waitTorrent(t *testing.T, c *Client, ctx context.Context, hash string, accept func(TorrentInfos) bool, timeout time.Duration) (ti *TorrentInfos, ok bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		list, err := c.GetTorrentList(ctx, &ListFilters{Hashes: []string{hash}})
		if err != nil {
			t.Fatalf("GetTorrentList (waiting for %s): %v", hash, err)
		}
		if len(list) == 1 {
			ti = &list[0]
			if accept == nil || accept(*ti) {
				return ti, true
			}
		}
		if time.Now().After(deadline) {
			return ti, false
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// waitNewTorrent polls the torrent list until a torrent whose hash is not in before appears.
func waitNewTorrent(t *testing.T, c *Client, ctx context.Context, before []TorrentInfos, timeout time.Duration) (hash string) {
	t.Helper()
	known := make(map[string]struct{}, len(before))
	for _, ti := range before {
		known[ti.Hash] = struct{}{}
	}
	deadline := time.Now().Add(timeout)
	for {
		list, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (waiting for new torrent): %v", err)
		}
		for _, ti := range list {
			if _, isKnown := known[ti.Hash]; !isKnown {
				return ti.Hash
			}
		}
		if time.Now().After(deadline) {
			return ""
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// downloadTestTorrentFile downloads the sintel test .torrent file (skips the test on failure).
func downloadTestTorrentFile(t *testing.T) (data []byte) {
	t.Helper()
	resp, err := http.Get(testTorrentFileURL)
	if err != nil {
		t.Skipf("downloading torrent file failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Skipf("downloading torrent file returned status %d", resp.StatusCode)
	}
	if data, err = io.ReadAll(resp.Body); err != nil {
		t.Fatalf("reading torrent file body: %v", err)
	}
	return
}

const testTorrentFileURL = "https://webtorrent.io/torrents/sintel.torrent"

func TestTorrentsDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	atLeast51 := serverVersionAtLeast(t, c, ctx, 5, 1)
	atLeast52 := serverVersionAtLeast(t, c, ctx, 5, 2)
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)

	// the content of the deleted test torrents must really be deleted: "move to trash" (the qBittorrent 5.0
	// default) silently keeps it on servers without a trash folder (e.g. the official docker image)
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

	// ── list all torrents ───────────────────────────────────
	list, err := c.GetTorrentList(ctx, nil)
	if err != nil {
		t.Fatalf("GetTorrentList (no filters): %v", err)
	}
	t.Logf("torrent count (no filters): %d", len(list))

	for i, ti := range list {
		validateTorrentInfo(t, ti, "list["+string(rune('0'+i))+"]")
	}

	// ── list with filters ───────────────────────────────────
	listFiltered, err := c.GetTorrentList(ctx, &ListFilters{
		State: FilterStateAll.Ptr(),
	})
	if err != nil {
		t.Fatalf("GetTorrentList (with filters): %v", err)
	}
	if len(listFiltered) != len(list) {
		t.Fatalf("filtered list length mismatch: expected %d, got %d", len(list), len(listFiltered))
	}

	// ── hash filter ─────────────────────────────────────────
	if len(list) > 0 {
		hash := list[0].Hash
		byHash, err := c.GetTorrentList(ctx, &ListFilters{Hashes: []string{hash}})
		if err != nil {
			t.Fatalf("GetTorrentList (hash filter): %v", err)
		}
		if len(byHash) != 1 {
			t.Fatalf("hash filter: expected 1 result, got %d", len(byHash))
		}
		if byHash[0].Hash != hash {
			t.Fatalf("hash filter: expected hash %s, got %s", hash, byHash[0].Hash)
		}
	}

	// ── generic properties & trackers (existing torrents) ───
	if len(list) > 0 {
		hash := list[0].Hash

		t.Run("generic_properties_existing", func(t *testing.T) {
			props, err := c.GetTorrentGenericProperties(ctx, hash)
			if err != nil {
				t.Fatalf("GetTorrentGenericProperties: %v", err)
			}
			validateTorrentGenericProperties(t, props, "existing")
			t.Logf("properties for %s: save_path=%s total_size=%s", hash, props.SavePath, props.TotalSize)
		})

		t.Run("trackers_existing", func(t *testing.T) {
			trackers, err := c.GetTorrentTrackers(ctx, hash)
			if err != nil {
				t.Fatalf("GetTorrentTrackers: %v", err)
			}
			if len(trackers) == 0 {
				t.Fatal("expected at least one tracker")
			}
			for i, tr := range trackers {
				validateTorrentTracker(t, tr, "existing["+string(rune('0'+i))+"]")
			}
			t.Logf("trackers for %s: %d", hash, len(trackers))
		})
	}

	// ── add via magnet, inspect, and delete ─────────────────
	t.Run("add_magnet_inspect_delete", func(t *testing.T) {
		const knownHash = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
		magnet, err := url.Parse("magnet:?xt=urn:btih:" + knownHash + "&dn=Big+Buck+Bunny")
		if err != nil {
			t.Fatalf("parsing magnet link: %v", err)
		}

		// check if the test torrent is already present
		wasPreExisting := false
		for _, ti := range list {
			if ti.Hash == knownHash {
				wasPreExisting = true
				break
			}
		}

		// if pre-existing, remove it so we can test the full lifecycle
		if wasPreExisting {
			if err := c.DeleteTorrents(ctx, []string{knownHash}, false); err != nil {
				t.Fatalf("pre-test cleanup delete failed: %v", err)
			}
		}

		// add stopped so we don't actually download anything
		addResult, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{
			Stopped: Bool(true),
		})
		if err != nil {
			if isHTTPStatus(err, http.StatusConflict) {
				t.Skipf("AddNewTorrents returned 409 (torrent may already exist despite cleanup): %v", err)
			}
			t.Skipf("AddNewTorrents failed (magnet may be unavailable): %v", err)
		}
		// qBittorrent ≥ 5.2 sends a summary, older servers only "Ok."
		if atLeast52 {
			if addResult.SuccessCount != 1 || addResult.FailureCount != 0 || addResult.PendingCount != 0 ||
				len(addResult.AddedTorrentIDs) != 1 || addResult.AddedTorrentIDs[0] != knownHash {
				t.Fatalf("unexpected add result: %+v", addResult)
			}
		} else if addResult.SuccessCount != 0 || addResult.AddedTorrentIDs != nil {
			t.Fatalf("expected a zero add result on qBittorrent < 5.2, got %+v", addResult)
		}

		// find the newly added torrent
		listAfterAdd, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after add): %v", err)
		}

		var testHash string
		for _, ti := range listAfterAdd {
			if ti.Hash == knownHash {
				testHash = ti.Hash
				break
			}
		}
		if testHash == "" {
			t.Fatal("could not find added torrent in list")
		}
		t.Logf("magnet torrent hash: %s", testHash)
		if !wasPreExisting {
			t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{testHash}, true) }) // no-op if already deleted
		}

		// Stopped option must give a stopped torrent
		if ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); !ok {
			t.Fatalf("expected magnet torrent added with Stopped=true to be stopped, got %+v", ti)
		}

		// adding the same torrent again must report an error (nothing was added)
		if _, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{
			Stopped: Bool(true),
		}); err == nil {
			t.Fatal("expected an error when adding a duplicate torrent")
		} else {
			if atLeast52 && !isHTTPStatus(err, http.StatusConflict) {
				t.Fatalf("expected a 409 HTTPError on qBittorrent ≥ 5.2, got %v", err)
			}
			t.Logf("duplicate add error (expected): %v", err)
		}

		// sentinels of a magnet without metadata
		for _, ti := range listAfterAdd {
			if ti.Hash != testHash {
				continue
			}
			if !ti.CompletionOn.IsZero() || !ti.SeenComplete.IsZero() || !ti.CreationDate.IsZero() {
				t.Errorf("magnet: never/unknown timestamps should be zero: completion_on=%v seen_complete=%v creation_date=%v", ti.CompletionOn, ti.SeenComplete, ti.CreationDate)
			}
			if ti.HasMetadata {
				t.Logf("magnet already has its metadata, skipping metadata-less sentinel checks")
				break
			}
			if ti.TotalSize != 0 || ti.PieceSize != 0 {
				t.Errorf("magnet: sizes should be 0 while metadata is missing: total_size=%v piece_size=%v", ti.TotalSize, ti.PieceSize)
			}
			if !ti.DownloadSpeedLimit.Unlimited() || !ti.UploadSpeedLimit.Unlimited() {
				t.Errorf("magnet: speed limits should be unlimited: dl=%v up=%v", ti.DownloadSpeedLimit, ti.UploadSpeedLimit)
			}
			if ti.ETA != InfiniteETA {
				t.Errorf("magnet: expected infinite ETA for a stopped torrent, got %v", ti.ETA)
			}
			if ti.InfohashV1 != knownHash {
				t.Errorf("magnet: infohash_v1 = %q", ti.InfohashV1)
			}
			if ti.TrackersCount != 0 {
				t.Errorf("magnet: trackers_count = %d, want 0", ti.TrackersCount)
			}
		}

		// validate list entry
		for _, ti := range listAfterAdd {
			if ti.Hash == testHash {
				validateTorrentInfo(t, ti, "magnet")
				break
			}
		}

		// inspect generic properties
		props, err := c.GetTorrentGenericProperties(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentGenericProperties (magnet): %v", err)
		}
		// magnet may not have metadata yet, so only validate core fields
		if props.SavePath == "" {
			t.Fatal("GetTorrentGenericProperties (magnet) returned empty save path")
		}
		if props.AdditionDate.IsZero() {
			t.Fatal("GetTorrentGenericProperties (magnet) returned zero addition date")
		}
		if props.Hash != testHash || props.Name == "" || props.InfohashV1 != testHash {
			t.Errorf("magnet properties identity not decoded: hash=%q name=%q infohash_v1=%q", props.Hash, props.Name, props.InfohashV1)
		}
		if !props.DownloadLimit.Unlimited() || !props.UploadLimit.Unlimited() {
			t.Errorf("magnet properties: limits should be unlimited (-1 on the wire): dl=%v up=%v", props.DownloadLimit, props.UploadLimit)
		}
		if props.DownloadSpeedAvg.Unlimited() || props.DownloadSpeedAvg.Bytes() != 0 || props.UploadSpeedAvg.Unlimited() || props.UploadSpeedAvg.Bytes() != 0 {
			t.Errorf("magnet properties: average speeds should be 0 (-1 on the wire): dl=%v up=%v", props.DownloadSpeedAvg, props.UploadSpeedAvg)
		}
		if !props.CompletionDate.IsZero() || !props.LastSeen.IsZero() {
			t.Errorf("magnet properties: never timestamps should be zero: completion=%v last_seen=%v", props.CompletionDate, props.LastSeen)
		}
		if !props.HasMetadata && (props.TotalSize != 0 || props.PieceSize != 0 || !props.CreationDate.IsZero()) {
			t.Errorf("magnet properties: metadata-less sentinels: total_size=%v piece_size=%v creation_date=%v", props.TotalSize, props.PieceSize, props.CreationDate)
		}
		t.Logf("magnet torrent save path: %s", props.SavePath)

		// inspect trackers
		trackers, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (magnet): %v", err)
		}
		if len(trackers) == 0 {
			t.Fatal("expected at least one tracker for magnet torrent")
		}
		for i, tr := range trackers {
			validateTorrentTracker(t, tr, "magnet["+string(rune('0'+i))+"]")
		}
		validatePseudoTrackers(t, trackers, "magnet")
		t.Logf("magnet torrent trackers: %d", len(trackers))

		// delete
		if err := c.DeleteTorrents(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}

		// verify deletion
		listAfterDelete, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after delete): %v", err)
		}
		for _, ti := range listAfterDelete {
			if ti.Hash == testHash {
				t.Fatal("torrent still present after deletion")
			}
		}

		// restore the torrent if it was pre-existing
		if wasPreExisting {
			if _, err := c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{
				Stopped: Bool(true),
			}); err != nil {
				t.Logf("restoring pre-existing torrent failed: %v", err)
			}
		}
	})

	// ── add via file, inspect, and delete ───────────────────
	t.Run("add_file_inspect_delete", func(t *testing.T) {
		data := downloadTestTorrentFile(t)

		// write to a temporary file so we can exercise ReadTorrentsFiles
		tmpDir := t.TempDir()
		tmpPath := filepath.Join(tmpDir, "sintel.torrent")
		if err := os.WriteFile(tmpPath, data, 0644); err != nil {
			t.Fatalf("writing temp torrent file: %v", err)
		}

		files, err := ReadTorrentsFiles([]string{tmpPath})
		if err != nil {
			t.Fatalf("ReadTorrentsFiles: %v", err)
		}
		if len(files) != 1 {
			t.Fatalf("expected 1 file, got %d", len(files))
		}

		// capture list before add
		listBefore, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (before): %v", err)
		}

		// add stopped, with share limits, an incomplete folder and SSL parameters (read back below)
		downloadPath := serverScratchDir
		sslParams := generateTestSSLParameters(t)
		if _, err := c.AddNewTorrents(ctx, files, nil, &AddNewTorrentsOptions{
			SSLParameters:            &sslParams,
			Stopped:                  Bool(true),
			DownloadPath:             String(downloadPath),
			UseDownloadPath:          Bool(true),
			AddToTopOfQueue:          Bool(true),
			StopCondition:            StopConditionNone.Ptr(),
			RatioLimit:               Float64(3),
			SeedingTimeLimit:         Duration(2 * time.Hour),
			InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit),
			ShareLimitAction:         ShareLimitActionStop.Ptr(),
			ShareLimitsMode:          ShareLimitsModeMatchAny.Ptr(),
		}); err != nil {
			if isHTTPStatus(err, http.StatusConflict) {
				t.Skipf("AddNewTorrents returned 409 (torrent may already exist): %v", err)
			}
			t.Skipf("AddNewTorrents failed: %v", err)
		}

		// find the newly added torrent
		listAfter, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after): %v", err)
		}

		beforeHashes := make(map[string]struct{}, len(listBefore))
		for _, ti := range listBefore {
			beforeHashes[ti.Hash] = struct{}{}
		}

		var testHash string
		for _, ti := range listAfter {
			if _, ok := beforeHashes[ti.Hash]; !ok {
				testHash = ti.Hash
				break
			}
		}
		if testHash == "" {
			t.Fatal("could not find added torrent in list")
		}
		t.Logf("file-added torrent hash: %s", testHash)
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{testHash}, true) }) // no-op if already deleted

		// Stopped option must give a stopped torrent
		if ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); !ok {
			t.Fatalf("expected file torrent added with Stopped=true to be stopped, got %+v", ti)
		}

		// add options read back
		if ti, _ := waitTorrent(t, c, ctx, testHash, nil, 0); ti != nil {
			if ti.DownloadPath != downloadPath {
				t.Errorf("DownloadPath option: got %q, want %q", ti.DownloadPath, downloadPath)
			}
			if ti.RatioLimit != 3 || ti.SeedingTimeLimit != 2*time.Hour || ti.InactiveSeedingTimeLimit != NoSeedingTimeLimit {
				t.Errorf("share limit options: got ratio=%v seeding=%v inactive=%v", ti.RatioLimit, ti.SeedingTimeLimit, ti.InactiveSeedingTimeLimit)
			}
			if atLeast52 && ti.ShareLimitAction != ShareLimitActionStop {
				t.Errorf("ShareLimitAction option: got %q, want %q", ti.ShareLimitAction, ShareLimitActionStop)
			}
			if !atLeast52 && ti.ShareLimitAction != "" {
				t.Errorf("ShareLimitAction should be absent before qBittorrent 5.2, got %q", ti.ShareLimitAction)
			}
			if atLeast53 && ti.ShareLimitsMode != ShareLimitsModeMatchAny {
				t.Errorf("ShareLimitsMode option: got %q, want %q", ti.ShareLimitsMode, ShareLimitsModeMatchAny)
			}
			if !ti.HasMetadata || ti.InfohashV1 != testHash || ti.TrackersCount == 0 || ti.Comment == "" {
				t.Errorf("new list fields not decoded: has_metadata=%v infohash_v1=%q trackers_count=%d comment=%q", ti.HasMetadata, ti.InfohashV1, ti.TrackersCount, ti.Comment)
			}
			if atLeast52 && (ti.PieceSize == 0 || ti.PiecesNum <= 0 || ti.CreatedBy == "" || ti.CreationDate.IsZero() || ti.ConnectionsLimit == 0) {
				t.Errorf("qBittorrent ≥ 5.2 list fields not decoded: piece_size=%v pieces_num=%d created_by=%q creation_date=%v connections_limit=%d",
					ti.PieceSize, ti.PiecesNum, ti.CreatedBy, ti.CreationDate, ti.ConnectionsLimit)
			}
		}

		// validate list entry (file torrents have metadata immediately)
		for _, ti := range listAfter {
			if ti.Hash == testHash {
				validateTorrentInfo(t, ti, "file")
				// file torrent should have known size
				if ti.TotalSize.Bytes() <= 0 {
					t.Fatalf("file torrent TotalSize is zero: %v", ti.TotalSize)
				}
				break
			}
		}

		// inspect generic properties
		props, err := c.GetTorrentGenericProperties(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentGenericProperties (file): %v", err)
		}
		validateTorrentGenericProperties(t, props, "file")
		// file torrent must have metadata
		if props.TotalSize.Bytes() <= 0 {
			t.Fatalf("file torrent generic TotalSize is zero: %v", props.TotalSize)
		}
		if props.PiecesNum <= 0 {
			t.Fatalf("file torrent PiecesNum is zero: %d", props.PiecesNum)
		}
		if props.PieceSize.Bytes() <= 0 {
			t.Fatalf("file torrent PieceSize is zero: %v", props.PieceSize)
		}
		t.Logf("file-added torrent save path: %s size: %s pieces: %d", props.SavePath, props.TotalSize, props.PiecesNum)

		// inspect trackers
		trackers, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (file): %v", err)
		}
		if len(trackers) == 0 {
			t.Fatal("expected at least one tracker for file torrent")
		}
		for i, tr := range trackers {
			validateTorrentTracker(t, tr, "file["+string(rune('0'+i))+"]")
		}
		validatePseudoTrackers(t, trackers, "file")
		for _, tr := range trackers[3:] {
			switch tr.Status {
			case TorrentTrackerNotContacted, TorrentTrackerWorking, TorrentTrackerUpdating, TorrentTrackerNotWorking, TorrentTrackerError, TorrentTrackerUnreachable:
			default:
				t.Errorf("tracker %q: unexpected status %v", tr.URL, tr.Status)
			}
			if atLeast52 && tr.Endpoints == nil {
				t.Errorf("tracker %q: endpoints expected on qBittorrent ≥ 5.2", tr.URL)
			}
			if !atLeast52 && (tr.Endpoints != nil || !tr.NextAnnounce.IsZero()) {
				t.Errorf("tracker %q: endpoints/next_announce not expected before qBittorrent 5.2: %+v", tr.URL, tr)
			}
		}
		t.Logf("file-added torrent trackers: %d", len(trackers))

		// ── extended endpoint tests ─────────────────────────────
		findTorrent := func(list []TorrentInfos, h string) *TorrentInfos {
			for i := range list {
				if list[i].Hash == h {
					return &list[i]
				}
			}
			return nil
		}

		// web seeds
		if seeds, err := c.GetTorrentWebSeeds(ctx, testHash); err != nil {
			t.Fatalf("GetTorrentWebSeeds: %v", err)
		} else {
			t.Logf("web seeds: %d", len(seeds))
		}

		// contents
		contents, err := c.GetTorrentContents(ctx, testHash, nil)
		if err != nil {
			t.Fatalf("GetTorrentContents: %v", err)
		}
		if len(contents) == 0 {
			t.Fatal("expected at least one file in torrent contents")
		}
		for i, f := range contents {
			if f.Name == "" {
				t.Fatalf("content[%d]: Name is empty", i)
			}
			if f.Size.Bytes() <= 0 {
				t.Fatalf("content[%d]: Size is zero", i)
			}
			if f.Priority != FilePriorityNormal {
				t.Errorf("content[%d]: expected default priority %v, got %v", i, FilePriorityNormal, f.Priority)
			}
		}
		t.Logf("torrent contents: %d files", len(contents))

		// pieces states & hashes
		states, err := c.GetTorrentPiecesStates(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentPiecesStates: %v", err)
		}
		if len(states) == 0 {
			t.Fatal("expected at least one piece state")
		}
		pieceHashes, err := c.GetTorrentPiecesHashes(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentPiecesHashes: %v", err)
		}
		if len(pieceHashes) == 0 {
			t.Fatal("expected at least one piece hash")
		}
		if len(pieceHashes) != len(states) {
			t.Fatalf("piece hashes count (%d) != piece states count (%d)", len(pieceHashes), len(states))
		}
		t.Logf("pieces: %d states, %d hashes", len(states), len(pieceHashes))

		// Automatic Torrent Management moves a torrent to the paths of its category (or the default ones, which
		// may include an incomplete folder the server would create): it is only enabled within this category
		atmCategory := "qbtapi_atm_" + testHash[:8]
		if err := c.CreateCategory(ctx, atmCategory, &CategoryOptions{SavePath: String(serverScratchDir), DownloadPathEnabled: Bool(false)}); err != nil {
			t.Fatalf("CreateCategory (auto TMM): %v", err)
		}
		t.Cleanup(func() { _ = c.RemoveCategories(ctx, []string{atmCategory}) }) // no-op if already removed

		// endpoints and parameters not documented in the wiki (torrent still stopped, without data)
		testUndocumentedTorrentEndpoints(t, c, ctx, testHash, atmCategory, contents, trackers, sslParams)

		// start torrent (currently paused) and verify state changed
		if err := c.StartTorrents(ctx, []string{testHash}); err != nil {
			t.Fatalf("StartTorrents: %v", err)
		}
		ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return !isTorrentStopped(ti.State) }, torrentStateTimeout)
		if ti == nil {
			t.Fatal("torrent not found after start")
		}
		if !ok {
			t.Fatalf("expected torrent to be running after StartTorrents, got state %q", ti.State)
		}

		// stop torrent and verify state is stopped
		if err := c.StopTorrents(ctx, []string{testHash}); err != nil {
			t.Fatalf("StopTorrents: %v", err)
		}
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); ti == nil {
			t.Fatal("torrent not found after stop")
		}
		if !ok {
			t.Fatalf("expected torrent to be stopped after StopTorrents, got state %q", ti.State)
		}

		// download / upload limits (set, verify, reset)
		limit := GetSpeedFromBytes(1024 * 1024) // 1 MiB/s
		if err := c.SetTorrentDownloadLimit(ctx, []string{testHash}, limit); err != nil {
			t.Fatalf("SetTorrentDownloadLimit: %v", err)
		}
		dlLimits, err := c.GetTorrentDownloadLimit(ctx, []string{testHash})
		if err != nil {
			t.Fatalf("GetTorrentDownloadLimit: %v", err)
		}
		if dlLimits[testHash] != limit {
			t.Fatalf("download limit mismatch: expected %v, got %v", limit, dlLimits[testHash])
		}
		if err := c.SetTorrentUploadLimit(ctx, []string{testHash}, limit); err != nil {
			t.Fatalf("SetTorrentUploadLimit: %v", err)
		}
		ulLimits, err := c.GetTorrentUploadLimit(ctx, []string{testHash})
		if err != nil {
			t.Fatalf("GetTorrentUploadLimit: %v", err)
		}
		if ulLimits[testHash] != limit {
			t.Fatalf("upload limit mismatch: expected %v, got %v", limit, ulLimits[testHash])
		}
		// reset to unlimited
		if err := c.SetTorrentDownloadLimit(ctx, []string{testHash}, UnlimitedSpeedLimit); err != nil {
			t.Fatalf("SetTorrentDownloadLimit (reset): %v", err)
		}
		if err := c.SetTorrentUploadLimit(ctx, []string{testHash}, UnlimitedSpeedLimit); err != nil {
			t.Fatalf("SetTorrentUploadLimit (reset): %v", err)
		}
		// unlimited is 0 in the getters and the list, -1 in the properties: all decode to UnlimitedSpeedLimit
		if dlLimits, err = c.GetTorrentDownloadLimit(ctx, []string{testHash}); err != nil || !dlLimits[testHash].Unlimited() {
			t.Fatalf("GetTorrentDownloadLimit (after reset): expected unlimited, got %v (err: %v)", dlLimits[testHash], err)
		}
		if ulLimits, err = c.GetTorrentUploadLimit(ctx, []string{testHash}); err != nil || !ulLimits[testHash].Unlimited() {
			t.Fatalf("GetTorrentUploadLimit (after reset): expected unlimited, got %v (err: %v)", ulLimits[testHash], err)
		}
		if ti, _ := waitTorrent(t, c, ctx, testHash, nil, 0); ti == nil || !ti.DownloadSpeedLimit.Unlimited() || !ti.UploadSpeedLimit.Unlimited() {
			t.Fatalf("list speed limits (after reset): expected unlimited, got %+v", ti)
		}
		if propsLimits, err := c.GetTorrentGenericProperties(ctx, testHash); err != nil || !propsLimits.DownloadLimit.Unlimited() || !propsLimits.UploadLimit.Unlimited() {
			t.Fatalf("properties speed limits (after reset): expected unlimited, got %v / %v (err: %v)", propsLimits.DownloadLimit, propsLimits.UploadLimit, err)
		}

		// share limits (set, read back, reset to global)
		limits := GlobalShareLimits
		limits.RatioLimit = 2
		limits.SeedingTimeLimit = time.Hour
		limits.InactiveSeedingTimeLimit = NoSeedingTimeLimit
		limits.Action = ShareLimitActionEnableSuperSeeding
		limits.Mode = ShareLimitsModeMatchAll
		if err := c.SetTorrentShareLimits(ctx, []string{testHash}, limits); err != nil {
			t.Fatalf("SetTorrentShareLimits: %v", err)
		}
		if ti, _ := waitTorrent(t, c, ctx, testHash, nil, 0); ti == nil {
			t.Fatal("torrent not found after SetTorrentShareLimits")
		} else {
			if ti.RatioLimit != 2 || ti.SeedingTimeLimit != time.Hour || ti.InactiveSeedingTimeLimit != NoSeedingTimeLimit {
				t.Errorf("share limits not reflected: ratio=%v seeding=%v inactive=%v", ti.RatioLimit, ti.SeedingTimeLimit, ti.InactiveSeedingTimeLimit)
			}
			if ti.MaxRatio != 2 || ti.MaxSeedingTime != time.Hour || ti.MaxInactiveSeedingTime != NoSeedingTimeLimit {
				t.Errorf("effective share limits not reflected: max_ratio=%v max_seeding=%v max_inactive=%v", ti.MaxRatio, ti.MaxSeedingTime, ti.MaxInactiveSeedingTime)
			}
			if atLeast52 && ti.ShareLimitAction != ShareLimitActionEnableSuperSeeding {
				t.Errorf("share limit action not reflected: %q", ti.ShareLimitAction)
			}
			if atLeast53 && ti.ShareLimitsMode != ShareLimitsModeMatchAll {
				t.Errorf("share limits mode not reflected: %q", ti.ShareLimitsMode)
			}
		}
		if err := c.SetTorrentShareLimits(ctx, []string{testHash}, GlobalShareLimits); err != nil {
			t.Fatalf("SetTorrentShareLimits (global): %v", err)
		}
		if ti, _ := waitTorrent(t, c, ctx, testHash, nil, 0); ti == nil {
			t.Fatal("torrent not found after SetTorrentShareLimits (global)")
		} else {
			if ti.RatioLimit != GlobalRatioLimit || ti.SeedingTimeLimit != GlobalSeedingTimeLimit || ti.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit {
				t.Errorf("global share limits not reflected: ratio=%v seeding=%v inactive=%v", ti.RatioLimit, ti.SeedingTimeLimit, ti.InactiveSeedingTimeLimit)
			}
			if atLeast52 && ti.ShareLimitAction != ShareLimitActionDefault {
				t.Errorf("share limit action not reset: %q", ti.ShareLimitAction)
			}
			if atLeast53 && ti.ShareLimitsMode != ShareLimitsModeDefault {
				t.Errorf("share limits mode not reset: %q", ti.ShareLimitsMode)
			}
		}
		// invalid values are rejected before reaching the server
		invalidLimits := GlobalShareLimits
		invalidLimits.RatioLimit = -3
		if err := c.SetTorrentShareLimits(ctx, []string{testHash}, invalidLimits); err == nil {
			t.Error("SetTorrentShareLimits: expected an error for a ratio limit of -3")
		}

		// category lifecycle
		catName := "testcat_" + testHash[:8]
		catPath := "/downloads/qbtapi_cat"
		catDownloadPath := "/downloads/qbtapi_cat_incomplete"
		if err := c.CreateCategory(ctx, catName, &CategoryOptions{
			SavePath:                 String(catPath),
			DownloadPathEnabled:      Bool(true),
			DownloadPath:             String(catDownloadPath),
			RatioLimit:               Float64(1.5),
			SeedingTimeLimit:         Duration(3 * time.Hour),
			InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit),
			ShareLimitAction:         ShareLimitActionStop.Ptr(),
			ShareLimitsMode:          ShareLimitsModeMatchAll.Ptr(),
		}); err != nil {
			t.Fatalf("CreateCategory: %v", err)
		}
		t.Cleanup(func() { _ = c.RemoveCategories(ctx, []string{catName}) }) // no-op if already removed
		getCategory := func(label string) Category {
			t.Helper()
			cats, err := c.GetAllCategories(ctx)
			if err != nil {
				t.Fatalf("GetAllCategories (%s): %v", label, err)
			}
			cat, found := cats[catName]
			if !found {
				t.Fatalf("category %q not found (%s)", catName, label)
			}
			return cat
		}
		cat := getCategory("after create")
		if cat.Name != catName || cat.SavePath != catPath || cat.DownloadPathEnabled == nil || !*cat.DownloadPathEnabled || cat.DownloadPath != catDownloadPath {
			t.Fatalf("category create not reflected: %+v", cat)
		}
		if atLeast53 {
			if cat.RatioLimit != 1.5 || cat.SeedingTimeLimit != 3*time.Hour || cat.InactiveSeedingTimeLimit != NoSeedingTimeLimit ||
				cat.ShareLimitAction != ShareLimitActionStop || cat.ShareLimitsMode != ShareLimitsModeMatchAll {
				t.Fatalf("category share limits not reflected: %+v", cat)
			}
		} else if cat.RatioLimit != GlobalRatioLimit || cat.SeedingTimeLimit != GlobalSeedingTimeLimit || cat.InactiveSeedingTimeLimit != GlobalSeedingTimeLimit ||
			(!atLeast52 && cat.ShareLimitAction != "") || (atLeast52 && cat.ShareLimitAction != ShareLimitActionDefault) {
			// qBittorrent 5.2 sends the share limits of a category (Default action) but ignores them on creation
			t.Fatalf("category share limits should be absent (global) before qBittorrent 5.3: %+v", cat)
		}
		if err := c.SetTorrentCategory(ctx, []string{testHash}, catName); err != nil {
			t.Fatalf("SetTorrentCategory: %v", err)
		}
		listByCat, err := c.GetTorrentList(ctx, &ListFilters{Category: &catName})
		if err != nil {
			t.Fatalf("GetTorrentList (by category): %v", err)
		}
		if len(listByCat) != 1 || listByCat[0].Hash != testHash {
			t.Fatalf("category filter: expected 1 torrent with hash %s, got %+v", testHash, listByCat)
		}
		// edit with only the save path: qBittorrent ≥ 5.3 keeps the other settings, older servers reset the download path
		newCatPath := "/downloads/qbtapi_cat_edited"
		if err := c.EditCategory(ctx, catName, &CategoryOptions{SavePath: String(newCatPath)}); err != nil {
			t.Fatalf("EditCategory (save path only): %v", err)
		}
		cat = getCategory("after save path edit")
		if cat.SavePath != newCatPath {
			t.Fatalf("category edit not reflected: got %+v", cat)
		}
		if atLeast53 {
			if cat.DownloadPathEnabled == nil || !*cat.DownloadPathEnabled || cat.DownloadPath != catDownloadPath || cat.RatioLimit != 1.5 || cat.ShareLimitAction != ShareLimitActionStop {
				t.Fatalf("omitted category options should be left untouched on qBittorrent ≥ 5.3: %+v", cat)
			}
		} else if cat.DownloadPathEnabled != nil {
			t.Fatalf("download path setting expected to be reset by an edit without DownloadPathEnabled before qBittorrent 5.3: %+v", cat)
		}
		// disable the download path
		if err := c.EditCategory(ctx, catName, &CategoryOptions{SavePath: String(newCatPath), DownloadPathEnabled: Bool(false)}); err != nil {
			t.Fatalf("EditCategory (disable download path): %v", err)
		}
		if cat = getCategory("after download path disable"); cat.DownloadPathEnabled == nil || *cat.DownloadPathEnabled {
			t.Fatalf("download path disable not reflected: %+v", cat)
		}
		// edit without any option: only valid on qBittorrent ≥ 5.3 (savePath is required before)
		if err := c.EditCategory(ctx, catName, nil); atLeast53 && err != nil {
			t.Fatalf("EditCategory (no options): %v", err)
		} else if !atLeast53 {
			var httpErr HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest {
				t.Fatalf("EditCategory (no options): expected a 400 HTTPError before qBittorrent 5.3, got %v", err)
			}
			t.Logf("EditCategory without savePath (expected error): %v", err)
		}
		if err := c.RemoveCategories(ctx, []string{catName}); err != nil {
			t.Fatalf("RemoveCategories: %v", err)
		}

		// tags lifecycle
		tagName := "testtag_" + testHash[:8]
		if err := c.CreateTags(ctx, []string{tagName}); err != nil {
			t.Fatalf("CreateTags: %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTags(ctx, []string{tagName}) }) // no-op if already deleted
		if err := c.AddTorrentTags(ctx, []string{testHash}, []string{tagName}); err != nil {
			t.Fatalf("AddTorrentTags: %v", err)
		}
		listWithTag, err := c.GetTorrentList(ctx, &ListFilters{Tag: &tagName})
		if err != nil {
			t.Fatalf("GetTorrentList (by tag): %v", err)
		}
		if len(listWithTag) != 1 || listWithTag[0].Hash != testHash {
			t.Fatalf("tag filter: expected 1 torrent with hash %s, got %+v", testHash, listWithTag)
		}
		if err := c.RemoveTorrentTags(ctx, []string{testHash}, []string{tagName}); err != nil {
			t.Fatalf("RemoveTorrentTags: %v", err)
		}
		listWithoutTag, err := c.GetTorrentList(ctx, &ListFilters{Tag: &tagName})
		if err != nil {
			t.Fatalf("GetTorrentList (after tag removal): %v", err)
		}
		if len(listWithoutTag) != 0 {
			t.Fatalf("expected 0 torrents with tag %q after removal, got %d", tagName, len(listWithoutTag))
		}
		if err := c.DeleteTags(ctx, []string{tagName}); err != nil {
			t.Fatalf("DeleteTags: %v", err)
		}

		// a server side error carries the server message
		if err := c.RenameTorrent(ctx, testHash, ""); err == nil {
			t.Fatal("RenameTorrent with an empty name: expected an error")
		} else {
			var httpErr HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict || httpErr.Message != "Incorrect torrent name" {
				t.Fatalf("RenameTorrent with an empty name: expected HTTPError{409, \"Incorrect torrent name\"}, got %#v (%v)", httpErr, err)
			}
			if !strings.HasSuffix(err.Error(), "409 Conflict: Incorrect torrent name") {
				t.Errorf("unexpected error string: %q", err.Error())
			}
		}

		// rename torrent and verify
		if err := c.RenameTorrent(ctx, testHash, "sintel_test"); err != nil {
			t.Fatalf("RenameTorrent: %v", err)
		}
		listAfterRename, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after rename): %v", err)
		}
		ti = findTorrent(listAfterRename, testHash)
		if ti == nil || ti.Name != "sintel_test" {
			t.Fatalf("rename not reflected: expected Name=%q, got %q", "sintel_test", ti.Name)
		}

		// toggles with verification
		// sequential download
		origSeq := ti.SequentialDownload
		if err := c.ToggleSequentialDownload(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleSequentialDownload: %v", err)
		}
		listAfterToggle, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after seq toggle): %v", err)
		}
		ti = findTorrent(listAfterToggle, testHash)
		if ti.SequentialDownload == origSeq {
			t.Fatalf("sequential download toggle not reflected")
		}
		// toggle back
		if err := c.ToggleSequentialDownload(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleSequentialDownload (back): %v", err)
		}

		// first/last piece priority
		origFL := ti.FirstLastPiecePrio
		if err := c.ToggleFirstLastPiecePrio(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleFirstLastPiecePrio: %v", err)
		}
		listAfterFL, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after fl toggle): %v", err)
		}
		ti = findTorrent(listAfterFL, testHash)
		if ti.FirstLastPiecePrio == origFL {
			t.Fatalf("first/last piece prio toggle not reflected")
		}
		// toggle back
		if err := c.ToggleFirstLastPiecePrio(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleFirstLastPiecePrio (back): %v", err)
		}

		// force start
		if err := c.SetForceStart(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("SetForceStart: %v", err)
		}
		listAfterFS, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after force start): %v", err)
		}
		ti = findTorrent(listAfterFS, testHash)
		if !ti.ForceStart {
			t.Fatalf("force start not reflected")
		}
		if err := c.SetForceStart(ctx, []string{testHash}, false); err != nil {
			t.Fatalf("SetForceStart (reset): %v", err)
		}

		// auto management
		if err := c.SetAutoManagement(ctx, []string{testHash}, false); err != nil {
			t.Fatalf("SetAutoManagement: %v", err)
		}
		listAfterAM, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after auto mgmt): %v", err)
		}
		ti = findTorrent(listAfterAM, testHash)
		if ti.AutoTMM {
			t.Fatalf("auto management disable not reflected")
		}
		if err := c.SetTorrentCategory(ctx, []string{testHash}, atmCategory); err != nil {
			t.Fatalf("SetTorrentCategory (auto TMM): %v", err)
		}
		if err := c.SetAutoManagement(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("SetAutoManagement (enable): %v", err)
		}
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool {
			return ti.AutoTMM && ti.SavePath == serverScratchDir && ti.State != TorrentStateMoving
		}, torrentStateTimeout); !ok {
			t.Fatalf("auto management enable not reflected (category save path %s): %+v", serverScratchDir, ti)
		}

		// super seeding
		if err := c.SetSuperSeeding(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("SetSuperSeeding: %v", err)
		}
		// the server refreshes the torrent status asynchronously: poll
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return ti.SuperSeeding }, torrentStateTimeout); !ok {
			t.Fatalf("super seeding not reflected")
		}
		if err := c.SetSuperSeeding(ctx, []string{testHash}, false); err != nil {
			t.Fatalf("SetSuperSeeding (reset): %v", err)
		}

		// location
		// the location must exist (or be creatable) on the server side, not on the test host
		newLoc := serverScratchDir
		if err := c.SetTorrentLocation(ctx, []string{testHash}, newLoc); err != nil {
			t.Fatalf("SetTorrentLocation: %v", err)
		}
		// wait for the end of the move too: a torrent deleted while moving leaves its files behind
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return ti.SavePath == newLoc && ti.State != TorrentStateMoving }, torrentStateTimeout); !ok {
			t.Fatalf("location not reflected: expected SavePath=%q, got %q (state %q)", newLoc, ti.SavePath, ti.State)
		}

		// recheck / reannounce
		if err := c.RecheckTorrents(ctx, []string{testHash}); err != nil {
			t.Fatalf("RecheckTorrents: %v", err)
		}
		if err := c.ReannounceTorrents(ctx, []string{testHash}, nil); err != nil {
			t.Fatalf("ReannounceTorrents: %v", err)
		}

		// file priority
		if len(contents) > 0 {
			firstID := contents[0].Index
			if err := c.SetFilePriority(ctx, testHash, []int{firstID}, FilePriorityMaximum); err != nil {
				t.Fatalf("SetFilePriority: %v", err)
			}
			contentsAfter, err := c.GetTorrentContents(ctx, testHash, nil)
			if err != nil {
				t.Fatalf("GetTorrentContents (after prio): %v", err)
			}
			var found bool
			for _, f := range contentsAfter {
				if f.Index == firstID {
					found = true
					if f.Priority != FilePriorityMaximum {
						t.Fatalf("file priority not reflected: expected %v, got %v", FilePriorityMaximum, f.Priority)
					}
					break
				}
			}
			if !found {
				t.Fatalf("file with index %d not found after priority change", firstID)
			}
			if err := c.SetFilePriority(ctx, testHash, []int{firstID}, FilePriorityIgnored); err != nil {
				t.Fatalf("SetFilePriority (ignored): %v", err)
			}
			if contentsAfter, err = c.GetTorrentContents(ctx, testHash, []int{firstID}); err != nil {
				t.Fatalf("GetTorrentContents (after ignored prio): %v", err)
			}
			if len(contentsAfter) != 1 || contentsAfter[0].Priority != FilePriorityIgnored {
				t.Fatalf("ignored file priority not reflected: %+v", contentsAfter)
			}
		}

		// trackers add / edit / remove
		origTrackers, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (before): %v", err)
		}
		dummy := "http://127.0.0.1:9999/announce"
		if err := c.AddTrackers(ctx, []string{testHash}, [][]string{{dummy}}); err != nil {
			t.Fatalf("AddTrackers: %v", err)
		}
		trackersAfterAdd, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (after add): %v", err)
		}
		if len(trackersAfterAdd) != len(origTrackers)+1 {
			t.Fatalf("expected %d trackers after add, got %d", len(origTrackers)+1, len(trackersAfterAdd))
		}
		newDummy := "http://127.0.0.1:9998/announce"
		if err := c.EditTracker(ctx, testHash, dummy, TrackerEdit{NewURL: String(newDummy)}); err != nil {
			t.Fatalf("EditTracker: %v", err)
		}
		trackersAfterEdit, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (after edit): %v", err)
		}
		foundEdited, foundOriginal := false, false
		for _, tr := range trackersAfterEdit {
			switch tr.URL {
			case newDummy:
				foundEdited = true
			case dummy:
				foundOriginal = true
			}
		}
		if !foundEdited {
			t.Fatalf("edited tracker %q not found", newDummy)
		}
		if foundOriginal {
			t.Fatalf("original tracker %q still present after edit", dummy)
		}
		// tier (qBittorrent ≥ 5.2; older servers require newUrl and answer a 400)
		findTracker := func(trackers []TorrentTracker, trackerURL string) *TorrentTracker {
			for i := range trackers {
				if trackers[i].URL == trackerURL {
					return &trackers[i]
				}
			}
			return nil
		}
		err = c.EditTracker(ctx, testHash, newDummy, TrackerEdit{Tier: Int(42)})
		switch {
		case atLeast52 && err != nil:
			t.Fatalf("EditTracker (tier): %v", err)
		case atLeast52:
			if trackersAfterTier, err := c.GetTorrentTrackers(ctx, testHash); err != nil {
				t.Fatalf("GetTorrentTrackers (after tier edit): %v", err)
			} else if tr := findTracker(trackersAfterTier, newDummy); tr == nil || tr.Tier != 42 {
				t.Fatalf("tracker tier edit not reflected: %+v", tr)
			}
		case !isHTTPStatus(err, http.StatusBadRequest):
			t.Fatalf("EditTracker (tier only): expected a 400 HTTPError before qBittorrent 5.2, got %v", err)
		}
		if err := c.EditTracker(ctx, testHash, newDummy, TrackerEdit{}); err == nil {
			t.Error("EditTracker without any change: expected an error")
		}
		if err := c.EditTracker(ctx, testHash, newDummy, TrackerEdit{Tier: Int(256)}); err == nil {
			t.Error("EditTracker with tier 256: expected an error")
		}
		if err := c.RemoveTrackers(ctx, []string{testHash}, []string{newDummy}); err != nil {
			t.Fatalf("RemoveTrackers: %v", err)
		}
		trackersAfterRemove, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (after remove): %v", err)
		}
		if len(trackersAfterRemove) != len(origTrackers) {
			t.Fatalf("expected %d trackers after remove, got %d", len(origTrackers), len(trackersAfterRemove))
		}
		// several hashes and AllTorrents (qBittorrent ≥ 5.2; older servers read a single hash and answer a 404).
		// The second hash is unknown and AllTorrents only removes a URL no other torrent has: nothing else changes.
		const unknownHash = "0000000000000000000000000000000000000000"
		multiDummy := "http://127.0.0.1:9997/announce"
		err = c.AddTrackers(ctx, []string{testHash, unknownHash}, [][]string{{multiDummy}})
		switch {
		case atLeast52 && err != nil:
			t.Fatalf("AddTrackers (several hashes): %v", err)
		case atLeast52:
			if trackersMulti, err := c.GetTorrentTrackers(ctx, testHash); err != nil || findTracker(trackersMulti, multiDummy) == nil {
				t.Fatalf("AddTrackers (several hashes) not reflected: %v (err: %v)", trackersMulti, err)
			}
			if err = c.RemoveTrackers(ctx, []string{AllTorrents}, []string{multiDummy}); err != nil {
				t.Fatalf("RemoveTrackers (AllTorrents): %v", err)
			}
			if trackersMulti, err := c.GetTorrentTrackers(ctx, testHash); err != nil || findTracker(trackersMulti, multiDummy) != nil {
				t.Fatalf("RemoveTrackers (AllTorrents) not reflected: %v (err: %v)", trackersMulti, err)
			}
		case !isHTTPStatus(err, http.StatusNotFound):
			t.Fatalf("AddTrackers (several hashes): expected a 404 HTTPError before qBittorrent 5.2, got %v", err)
		}
		if err := c.AddTrackers(ctx, nil, [][]string{{multiDummy}}); err == nil {
			t.Error("AddTrackers without hash: expected an error")
		}
		for label, invalid := range map[string][][]string{"no URL": {{}, {}}, "empty URL": {{" "}}, "multi-line URL": {{"http://a\nhttp://b"}}} {
			if err := c.AddTrackers(ctx, []string{testHash}, invalid); err == nil {
				t.Errorf("AddTrackers with %s: expected an error", label)
			}
		}
		// tiers: tiers[i] get tier i, an empty tier is skipped (tier numbers above the torrent ones: the
		// sintel trackers use tiers 0 to 7)
		tierURLs := [][]string{{"http://127.0.0.1:9991/announce", "http://127.0.0.1:9992/announce"}, {"http://127.0.0.1:9993/announce"}, {}, {"http://127.0.0.1:9994/announce"}}
		base := 0
		for _, tr := range origTrackers {
			base = max(base, tr.Tier+1)
		}
		padded := append(make([][]string, base), tierURLs...)
		if err := c.AddTrackers(ctx, []string{testHash}, padded); err != nil {
			t.Fatalf("AddTrackers (tiers): %v", err)
		}
		trackersTiers, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (tiers): %v", err)
		}
		var added []string
		for tier, urls := range tierURLs {
			for _, trackerURL := range urls {
				added = append(added, trackerURL)
				if tr := findTracker(trackersTiers, trackerURL); tr == nil || tr.Tier != base+tier {
					t.Errorf("tracker %s: want tier %d, got %+v", trackerURL, base+tier, tr)
				}
			}
		}
		if err = c.RemoveTrackers(ctx, []string{testHash}, added); err != nil {
			t.Fatalf("RemoveTrackers (tiers): %v", err)
		}
		if trackersTiers, err = c.GetTorrentTrackers(ctx, testHash); err != nil || len(trackersTiers) != len(origTrackers) {
			t.Fatalf("tier trackers not removed: %d trackers, want %d (%v)", len(trackersTiers), len(origTrackers), err)
		}

		// queue priority
		if err := c.IncreaseTorrentPriority(ctx, []string{testHash}); err != nil {
			if isHTTPStatus(err, http.StatusConflict) {
				t.Logf("torrent queueing not enabled, skipping priority tests")
			} else {
				t.Fatalf("IncreaseTorrentPriority: %v", err)
			}
		} else {
			if err := c.DecreaseTorrentPriority(ctx, []string{testHash}); err != nil {
				t.Fatalf("DecreaseTorrentPriority: %v", err)
			}
			if err := c.TopTorrentPriority(ctx, []string{testHash}); err != nil {
				t.Fatalf("TopTorrentPriority: %v", err)
			}
			if err := c.BottomTorrentPriority(ctx, []string{testHash}); err != nil {
				t.Fatalf("BottomTorrentPriority: %v", err)
			}
		}

		// add peers (the torrent is stopped: the server refuses to connect, which shows up as failed)
		peersResults, err := c.AddPeers(ctx, []string{testHash}, []string{"127.0.0.1:12345", "127.0.0.2:12346"})
		if err != nil {
			if isHTTPStatus(err, http.StatusBadRequest) {
				t.Logf("fake peers rejected by server, skipping: %v", err)
			} else {
				t.Fatalf("AddPeers: %v", err)
			}
		} else {
			result, found := peersResults[testHash]
			if !found || len(peersResults) != 1 || result.Added+result.Failed != 2 {
				t.Fatalf("AddPeers: unexpected results %+v", peersResults)
			}
			t.Logf("AddPeers results: %+v", result)
		}

		// delete (with files: no data must be left on the server)
		if err := c.DeleteTorrents(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("DeleteTorrents (file): %v", err)
		}

		// verify deletion
		listFinal, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (final): %v", err)
		}
		for _, ti := range listFinal {
			if ti.Hash == testHash {
				t.Fatal("file-added torrent still present after deletion")
			}
		}
	})

	// ── content layout ──────────────────────────────────────
	t.Run("add_file_content_layout", func(t *testing.T) {
		data := downloadTestTorrentFile(t)
		files := map[string][]byte{"sintel.torrent": data}
		for _, layout := range []ContentLayout{ContentLayoutNoSubfolder, ContentLayoutSubfolder, ContentLayoutOriginal} {
			listBefore, err := c.GetTorrentList(ctx, nil)
			if err != nil {
				t.Fatalf("GetTorrentList (before): %v", err)
			}
			if _, err := c.AddNewTorrents(ctx, files, nil, &AddNewTorrentsOptions{
				Stopped:       Bool(true),
				ContentLayout: layout.Ptr(),
			}); err != nil {
				t.Fatalf("AddNewTorrents (ContentLayout=%s): %v", layout, err)
			}
			testHash := waitNewTorrent(t, c, ctx, listBefore, torrentStateTimeout)
			if testHash == "" {
				t.Fatalf("could not find added torrent (ContentLayout=%s)", layout)
			}
			t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{testHash}, true) }) // no-op if already deleted
			contents, err := c.GetTorrentContents(ctx, testHash, nil)
			if err != nil {
				t.Fatalf("GetTorrentContents (ContentLayout=%s): %v", layout, err)
			}
			if len(contents) < 2 {
				t.Fatalf("expected a multi-file torrent, got %d files", len(contents))
			}
			// sintel.torrent has a root folder: only NoSubfolder removes it
			wantFolder := layout != ContentLayoutNoSubfolder
			for _, f := range contents {
				if hasFolder := strings.Contains(f.Name, "/"); hasFolder != wantFolder {
					t.Errorf("ContentLayout=%s: unexpected file path %q", layout, f.Name)
				}
			}
			if err := c.DeleteTorrents(ctx, []string{testHash}, true); err != nil {
				t.Fatalf("DeleteTorrents (ContentLayout=%s): %v", layout, err)
			}
			if _, stillThere := waitTorrent(t, c, ctx, testHash, nil, 0); stillThere {
				t.Fatalf("torrent still present after deletion (ContentLayout=%s)", layout)
			}
		}
	})

	// ── partial failure: one new torrent and one duplicate in the same call ──
	t.Run("add_partial_failure_forced", func(t *testing.T) {
		const magnetHash = "dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c"
		const sintelHash = "08ada5a7a6183aae1e09d831df6748d566095a10"
		if _, present := waitTorrent(t, c, ctx, magnetHash, nil, 0); present {
			t.Skipf("test magnet %s already present on the server", magnetHash)
		}
		if _, present := waitTorrent(t, c, ctx, sintelHash, nil, 0); present {
			t.Skipf("test torrent %s already present on the server", sintelHash)
		}
		data := downloadTestTorrentFile(t)
		magnet, err := url.Parse("magnet:?xt=urn:btih:" + magnetHash + "&dn=Big+Buck+Bunny")
		if err != nil {
			t.Fatalf("parsing magnet link: %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{magnetHash, sintelHash}, true) })
		// Forced (qBittorrent ≥ 5.1) starts the magnet ignoring the queue: it only fetches metadata
		if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{Forced: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents (forced magnet): %v", err)
		}
		ti, ok := waitTorrent(t, c, ctx, magnetHash, func(ti TorrentInfos) bool { return ti.ForceStart == atLeast51 }, torrentStateTimeout)
		if !ok {
			t.Fatalf("Forced option: expected ForceStart=%v, got %+v", atLeast51, ti)
		}
		if err = c.StopTorrents(ctx, []string{magnetHash}); err != nil {
			t.Fatalf("StopTorrents (magnet): %v", err)
		}
		// duplicate magnet + new file in the same call
		result, err := c.AddNewTorrents(ctx, map[string][]byte{"sintel.torrent": data}, []*url.URL{magnet}, &AddNewTorrentsOptions{Stopped: Bool(true)})
		if err != nil {
			t.Fatalf("AddNewTorrents (partial failure): expected no error, got %v", err)
		}
		if atLeast52 {
			if result.SuccessCount != 1 || result.FailureCount != 1 || result.PendingCount != 0 ||
				len(result.AddedTorrentIDs) != 1 || result.AddedTorrentIDs[0] != sintelHash {
				t.Fatalf("AddNewTorrents (partial failure): unexpected result %+v", result)
			}
		} else if result.SuccessCount != 0 || result.FailureCount != 0 || result.AddedTorrentIDs != nil {
			t.Fatalf("AddNewTorrents (partial failure): expected a zero result before qBittorrent 5.2, got %+v", result)
		}
		t.Logf("partial failure result: %+v", result)
		if _, ok = waitTorrent(t, c, ctx, sintelHash, nil, torrentStateTimeout); !ok {
			t.Fatal("new torrent of the partial failure call not found")
		}
		if err = c.DeleteTorrents(ctx, []string{magnetHash, sintelHash}, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}
	})

	// ── add via https URL (asynchronous on v5.3+: 202) ──────
	t.Run("add_url_delete", func(t *testing.T) {
		torrentURL, err := url.Parse(testTorrentFileURL)
		if err != nil {
			t.Fatalf("parsing torrent URL: %v", err)
		}
		listBefore, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (before): %v", err)
		}
		result, err := c.AddNewTorrents(ctx, nil, []*url.URL{torrentURL}, &AddNewTorrentsOptions{
			Stopped: Bool(true),
		})
		if err != nil {
			t.Fatalf("AddNewTorrents (URL): %v", err)
		}
		// qBittorrent ≥ 5.2 fetches http(s) URLs asynchronously: the torrent is pending
		if atLeast52 && (result.PendingCount != 1 || result.SuccessCount != 0) {
			t.Errorf("AddNewTorrents (URL): expected 1 pending torrent, got %+v", result)
		}
		testHash := waitNewTorrent(t, c, ctx, listBefore, torrentStateTimeout)
		if testHash == "" {
			t.Skip("torrent added by URL did not appear (server may have failed to download it)")
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{testHash}, true) }) // no-op if already deleted
		if ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfos) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); !ok {
			t.Errorf("expected URL torrent added with Stopped=true to be stopped, got %+v", ti)
		}
		if err := c.DeleteTorrents(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("DeleteTorrents (URL): %v", err)
		}
		if _, stillThere := waitTorrent(t, c, ctx, testHash, nil, 0); stillThere {
			t.Fatal("URL torrent still present after deletion")
		}
	})

	// ── metadata, adding from metadata, running torrent endpoints (qBittorrent ≥ 5.2) ──
	t.Run("metadata_and_file_download", func(t *testing.T) {
		if !atLeast52 {
			t.Skip("the metadata endpoints need qBittorrent ≥ 5.2 (their 404 is checked by add_file_inspect_delete)")
		}
		testTorrentMetadataScenario(t, c, ctx, atLeast53)
	})
}

// validateTorrentInfo checks that key fields on a TorrentInfos entry were actually
// unmarshaled (non-zero). A silent json tag typo would leave these empty.
func validateTorrentInfo(t *testing.T, ti TorrentInfos, label string) {
	t.Helper()
	if ti.Hash == "" {
		t.Fatalf("%s: Hash is empty", label)
	}
	if ti.Name == "" {
		t.Fatalf("%s: Name is empty", label)
	}
	if string(ti.State) == "" {
		t.Fatalf("%s: State is empty", label)
	}
	if ti.SavePath == "" {
		t.Fatalf("%s: SavePath is empty", label)
	}
	if ti.AddedOn.IsZero() {
		t.Fatalf("%s: AddedOn is zero", label)
	}
}

// validateTorrentGenericProperties checks core fields that should always be populated.
func validateTorrentGenericProperties(t *testing.T, props TorrentGenericProperties, label string) {
	t.Helper()
	if props.SavePath == "" {
		t.Fatalf("%s: SavePath is empty", label)
	}
	if props.AdditionDate.IsZero() {
		t.Fatalf("%s: AdditionDate is zero", label)
	}
	if props.CreationDate.IsZero() {
		t.Fatalf("%s: CreationDate is zero", label)
	}
}

// validateTorrentTracker checks that tracker fields were unmarshaled correctly.
func validateTorrentTracker(t *testing.T, tr TorrentTracker, label string) {
	t.Helper()
	if tr.URL == "" {
		t.Fatalf("%s: URL is empty", label)
	}
}

// validatePseudoTrackers checks the DHT / PeX / LSD pseudo-entries the server lists first.
func validatePseudoTrackers(t *testing.T, trackers []TorrentTracker, label string) {
	t.Helper()
	if len(trackers) < 3 {
		t.Fatalf("%s: expected at least the 3 pseudo trackers, got %d entries", label, len(trackers))
	}
	for i, want := range []string{TorrentTrackerDHT, TorrentTrackerPeX, TorrentTrackerLSD} {
		tr := trackers[i]
		if tr.URL != want || tr.Tier >= 0 || (tr.Status != TorrentTrackerDisabled && tr.Status != TorrentTrackerWorking) || tr.Endpoints != nil {
			t.Errorf("%s: unexpected pseudo tracker #%d: %+v", label, i, tr)
		}
	}
}

// generateTestSSLParameters builds throwaway SSL parameters: a self-signed RSA certificate, its PKCS #1 key
// (the format the server sends back) and syntactically valid Diffie-Hellman parameters (the server stores
// them as is).
func generateTestSSLParameters(t *testing.T) (parameters TorrentSSLParameters) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating RSA key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "qbtapi-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	certificate, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating certificate: %v", err)
	}
	prime, err := rand.Prime(rand.Reader, 512)
	if err != nil {
		t.Fatalf("generating DH prime: %v", err)
	}
	dhParams, err := asn1.Marshal(struct{ P, G *big.Int }{prime, big.NewInt(2)})
	if err != nil {
		t.Fatalf("encoding DH parameters: %v", err)
	}
	parameters = TorrentSSLParameters{
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate})),
		PrivateKey:  string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		DHParams:    string(pem.EncodeToMemory(&pem.Block{Type: "DH PARAMETERS", Bytes: dhParams})),
	}
	return
}

// sameSSLParameters compares SSL parameters by their decoded PEM blocks (the server re-encodes them).
func sameSSLParameters(a, b TorrentSSLParameters) bool {
	samePEM := func(x, y string) bool {
		blockX, _ := pem.Decode([]byte(x))
		blockY, _ := pem.Decode([]byte(y))
		return blockX != nil && blockY != nil && blockX.Type == blockY.Type && bytes.Equal(blockX.Bytes, blockY.Bytes)
	}
	return samePEM(a.Certificate, b.Certificate) && samePEM(a.PrivateKey, b.PrivateKey) && samePEM(a.DHParams, b.DHParams)
}

// bencodeInfoHash returns the v1 info hash (hex SHA-1 of the bencoded `info` dictionary) of a .torrent file.
func bencodeInfoHash(t *testing.T, data []byte) string {
	t.Helper()
	// skip returns the index following the bencoded value starting at index
	var skip func(index int) int
	skip = func(index int) int {
		if index >= len(data) {
			t.Fatalf("bencode: truncated data at %d", index)
		}
		switch char := data[index]; {
		case char == 'i':
			end := bytes.IndexByte(data[index:], 'e')
			if end < 0 {
				t.Fatalf("bencode: unterminated integer at %d", index)
			}
			return index + end + 1
		case char == 'l' || char == 'd':
			index++
			for index < len(data) && data[index] != 'e' {
				index = skip(index)
			}
			return index + 1
		case char >= '0' && char <= '9':
			colon := bytes.IndexByte(data[index:], ':')
			length, err := strconv.Atoi(string(data[index : index+max(colon, 0)]))
			if colon < 0 || err != nil {
				t.Fatalf("bencode: invalid string length at %d", index)
			}
			return index + colon + 1 + length
		default:
			t.Fatalf("bencode: unexpected %q at %d", char, index)
			return 0
		}
	}
	if len(data) == 0 || data[0] != 'd' {
		t.Fatal("bencode: a .torrent file is a dictionary")
	}
	for index := 1; index < len(data) && data[index] != 'e'; {
		keyStart := index
		index = skip(index)
		valueStart := index
		index = skip(index)
		if string(data[keyStart:valueStart]) == "4:info" {
			sum := sha1.Sum(data[valueStart:index])
			return hex.EncodeToString(sum[:])
		}
	}
	t.Fatal("bencode: no info dictionary")
	return ""
}

// testUndocumentedTorrentEndpoints exercises, on a stopped torrent without data (added with sslParams),
// the endpoints and parameters missing from the wiki. On servers that lack an endpoint, its 404 is checked.
// atmCategory (save path serverScratchDir, no download path) holds the torrent while it is managed by
// Automatic Torrent Management.
func testUndocumentedTorrentEndpoints(t *testing.T, c *Client, ctx context.Context, hash, atmCategory string, contents []TorrentContent, trackers []TorrentTracker, sslParams TorrentSSLParameters) {
	t.Helper()
	atLeast51 := serverVersionAtLeast(t, c, ctx, 5, 1)
	atLeast52 := serverVersionAtLeast(t, c, ctx, 5, 2)
	atLeast53 := serverVersionAtLeast(t, c, ctx, 5, 3)
	expectMissing := func(label string, err error) {
		t.Helper()
		if !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("%s: expected a 404 HTTPError (endpoint missing on this version), got %v", label, err)
		}
	}
	getTorrent := func(label string) TorrentInfos {
		t.Helper()
		ti, found := waitTorrent(t, c, ctx, hash, nil, 0)
		if !found {
			t.Fatalf("torrent not found (%s)", label)
		}
		return *ti
	}

	// count
	all, err := c.GetTorrentList(ctx, nil)
	if err != nil {
		t.Fatalf("GetTorrentList: %v", err)
	}
	if count, err := c.GetTorrentCount(ctx); err != nil || count != len(all) {
		t.Fatalf("GetTorrentCount: got %d (err: %v), the list has %d torrents", count, err, len(all))
	}

	// export: a rebuilt .torrent file with the same info hash
	if exported, err := c.ExportTorrent(ctx, hash); err != nil {
		t.Fatalf("ExportTorrent: %v", err)
	} else if exportedHash := bencodeInfoHash(t, exported); exportedHash != hash {
		t.Fatalf("ExportTorrent: info hash %s, want %s", exportedHash, hash)
	}
	if _, err := c.ExportTorrent(ctx, "0000000000000000000000000000000000000000"); !isHTTPStatus(err, http.StatusNotFound) {
		t.Fatalf("ExportTorrent (unknown hash): expected a 404 HTTPError, got %v", err)
	}

	// list filters: private, includeFiles (≥ 5.2), includeTrackers (≥ 5.1)
	for _, private := range []bool{true, false} {
		list, err := c.GetTorrentList(ctx, &ListFilters{Hashes: []string{hash}, Private: Bool(private)})
		if err != nil {
			t.Fatalf("GetTorrentList (private=%v): %v", private, err)
		}
		if found := len(list) == 1; found == private { // the test torrent is public
			t.Fatalf("GetTorrentList (private=%v): got %d torrents", private, len(list))
		}
	}
	withDetails, err := c.GetTorrentList(ctx, &ListFilters{Hashes: []string{hash}, IncludeFiles: Bool(true), IncludeTrackers: Bool(true)})
	if err != nil || len(withDetails) != 1 {
		t.Fatalf("GetTorrentList (includeFiles, includeTrackers): %d torrents (err: %v)", len(withDetails), err)
	}
	if atLeast52 {
		if len(withDetails[0].Files) != len(contents) {
			t.Fatalf("includeFiles: %d files, want %d", len(withDetails[0].Files), len(contents))
		}
		for i, file := range withDetails[0].Files {
			want := contents[i]
			want.IsSeed = false // only the files endpoint sets is_seed (on its first entry)
			if !reflect.DeepEqual(file, want) {
				t.Errorf("includeFiles[%d]: got %+v, want %+v", i, file, want)
			}
		}
	} else if withDetails[0].Files != nil {
		t.Fatalf("includeFiles is not supported before qBittorrent 5.2, got %+v", withDetails[0].Files)
	}
	if atLeast51 {
		if len(withDetails[0].Trackers) != len(trackers)-3 {
			t.Fatalf("includeTrackers: %d trackers, want %d (pseudo-entries excluded)", len(withDetails[0].Trackers), len(trackers)-3)
		}
		for i, tracker := range withDetails[0].Trackers {
			if tracker.URL != trackers[i+3].URL || tracker.Tier != trackers[i+3].Tier {
				t.Errorf("includeTrackers[%d]: got %+v, want %+v", i, tracker, trackers[i+3])
			}
		}
	} else if withDetails[0].Trackers != nil {
		t.Fatalf("includeTrackers is not supported before qBittorrent 5.1, got %+v", withDetails[0].Trackers)
	}
	raw := getRawJSON(t, c, ctx, torrentsAPIName, "info", map[string]string{"hashes": hash, "includeFiles": "true", "includeTrackers": "true"})
	rawTorrent := raw.([]any)[0].(map[string]any)
	if _, hasFiles := rawTorrent["files"]; hasFiles != atLeast52 {
		t.Errorf("raw list: files key present=%v on a qBittorrent ≥ 5.2=%v server", hasFiles, atLeast52)
	}
	if _, hasTrackers := rawTorrent["trackers"]; hasTrackers != atLeast51 {
		t.Errorf("raw list: trackers key present=%v on a qBittorrent ≥ 5.1=%v server", hasTrackers, atLeast51)
	}
	// without the parameters, the keys stay absent and the encoded value has no files / trackers keys
	plain := encodedKeys(t, getTorrent("plain list"))
	if _, hasFiles := plain["files"]; hasFiles {
		t.Error("TorrentInfos without files should not encode a files key")
	}

	// SSL parameters: set on add, then replaced
	if got, err := c.GetTorrentSSLParameters(ctx, hash); err != nil || !sameSSLParameters(got, sslParams) {
		t.Fatalf("GetTorrentSSLParameters (set on add): got %+v (err: %v)", got, err)
	}
	newSSLParams := generateTestSSLParameters(t)
	if err := c.SetTorrentSSLParameters(ctx, hash, newSSLParams); err != nil {
		t.Fatalf("SetTorrentSSLParameters: %v", err)
	}
	if got, err := c.GetTorrentSSLParameters(ctx, hash); err != nil || !sameSSLParameters(got, newSSLParams) {
		t.Fatalf("GetTorrentSSLParameters (after set): got %+v (err: %v)", got, err)
	}
	rawSSL := getRawJSON(t, c, ctx, torrentsAPIName, "SSLParameters", map[string]string{"hash": hash})
	var decodedSSL TorrentSSLParameters
	if decodedSSL, err = c.GetTorrentSSLParameters(ctx, hash); err != nil {
		t.Fatalf("GetTorrentSSLParameters: %v", err)
	}
	compareWireMaps(t, "SSLParameters", encodedKeys(t, decodedSSL), rawSSL.(map[string]any))
	if err := c.SetTorrentSSLParameters(ctx, hash, TorrentSSLParameters{Certificate: newSSLParams.Certificate}); err == nil {
		t.Error("SetTorrentSSLParameters with a missing key: expected an error")
	}

	// save path and download path (the torrent is not managed by Automatic Torrent Management). The download
	// path of an incomplete torrent changes by moving its storage, which the server skips (and the change with
	// it) when the storage already is in the target folder: always target the folder the storage is not in.
	defaultSavePath := getTorrent("before save path").SavePath
	otherFolder := func(folder string) string {
		if folder == serverScratchDir {
			return defaultSavePath
		}
		return serverScratchDir
	}
	setPaths := func(label string, set func() error, accept func(ti TorrentInfos) bool) {
		t.Helper()
		if err := set(); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfos) bool { return accept(ti) && ti.State != TorrentStateMoving }, torrentStateTimeout); !ok {
			t.Fatalf("%s not reflected: save path %q, download path %q, root path %q", label, ti.SavePath, ti.DownloadPath, ti.RootPath)
		}
	}
	target := otherFolder(path.Dir(getTorrent("storage").RootPath))
	setPaths("SetTorrentSavePath", func() error { return c.SetTorrentSavePath(ctx, []string{hash}, target) },
		func(ti TorrentInfos) bool { return ti.SavePath == target && !ti.AutoTMM })
	setPaths("SetTorrentDownloadPath (empty)", func() error { return c.SetTorrentDownloadPath(ctx, []string{hash}, "") },
		func(ti TorrentInfos) bool { return ti.DownloadPath == target })
	setPaths("SetTorrentDownloadPath", func() error { return c.SetTorrentDownloadPath(ctx, []string{hash}, otherFolder(target)) },
		func(ti TorrentInfos) bool { return ti.DownloadPath == otherFolder(target) })
	setPaths("SetTorrentSavePath (back)", func() error { return c.SetTorrentSavePath(ctx, []string{hash}, defaultSavePath) },
		func(ti TorrentInfos) bool { return ti.SavePath == defaultSavePath })
	// a torrent managed by Automatic Torrent Management is left untouched (unlike SetTorrentLocation)
	if err := c.SetTorrentCategory(ctx, []string{hash}, atmCategory); err != nil {
		t.Fatalf("SetTorrentCategory (auto TMM): %v", err)
	}
	if err := c.SetAutoManagement(ctx, []string{hash}, true); err != nil {
		t.Fatalf("SetAutoManagement: %v", err)
	}
	if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfos) bool { return ti.AutoTMM && ti.SavePath == serverScratchDir }, torrentStateTimeout); !ok {
		t.Fatalf("auto TMM in category %s: %+v", atmCategory, ti)
	}
	if err := c.SetTorrentSavePath(ctx, []string{hash}, defaultSavePath); err != nil {
		t.Fatalf("SetTorrentSavePath (auto TMM): %v", err)
	}
	time.Sleep(time.Second)
	if ti := getTorrent("after save path with auto TMM"); ti.SavePath != serverScratchDir {
		t.Fatalf("SetTorrentSavePath should ignore a torrent managed by Automatic Torrent Management, got %q", ti.SavePath)
	}
	if err := c.SetAutoManagement(ctx, []string{hash}, false); err != nil {
		t.Fatalf("SetAutoManagement (reset): %v", err)
	}
	if err := c.SetTorrentCategory(ctx, []string{hash}, ""); err != nil {
		t.Fatalf("SetTorrentCategory (reset): %v", err)
	}
	if err := c.SetTorrentSavePath(ctx, []string{hash}, defaultSavePath); err != nil {
		t.Fatalf("SetTorrentSavePath (after auto TMM): %v", err)
	}
	if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfos) bool { return ti.SavePath == defaultSavePath && !ti.AutoTMM }, torrentStateTimeout); !ok {
		t.Fatalf("SetTorrentSavePath (after auto TMM) not reflected: %+v", ti)
	}
	if err := c.SetTorrentSavePath(ctx, []string{hash}, ""); err == nil {
		t.Error("SetTorrentSavePath with an empty path: expected an error")
	}

	// tags (qBittorrent ≥ 5.1)
	setTags := []string{"qbtapi_set_a", "qbtapi_set_b"}
	t.Cleanup(func() { _ = c.DeleteTags(ctx, setTags) }) // setTags creates the tags
	err = c.SetTorrentTags(ctx, []string{hash}, setTags)
	if atLeast51 {
		if err != nil {
			t.Fatalf("SetTorrentTags: %v", err)
		}
		if ti := getTorrent("after set tags"); !slices.Equal(ti.Tags, setTags) {
			t.Fatalf("SetTorrentTags not reflected: %v", ti.Tags)
		}
		if err = c.SetTorrentTags(ctx, []string{hash}, setTags[1:]); err != nil {
			t.Fatalf("SetTorrentTags (subset): %v", err)
		}
		if ti := getTorrent("after set tags subset"); !slices.Equal(ti.Tags, setTags[1:]) {
			t.Fatalf("SetTorrentTags (subset) not reflected: %v", ti.Tags)
		}
		if err = c.SetTorrentTags(ctx, []string{hash}, nil); err != nil {
			t.Fatalf("SetTorrentTags (none): %v", err)
		}
		if ti := getTorrent("after set no tags"); len(ti.Tags) != 0 {
			t.Fatalf("SetTorrentTags (none) not reflected: %v", ti.Tags)
		}
		if err = c.DeleteTags(ctx, setTags); err != nil {
			t.Fatalf("DeleteTags (set tags): %v", err)
		}
	} else {
		expectMissing("SetTorrentTags", err)
	}

	// comment (qBittorrent ≥ 5.2)
	err = c.SetTorrentComment(ctx, []string{hash}, "  qbtapi comment  ")
	if atLeast52 {
		if err != nil {
			t.Fatalf("SetTorrentComment: %v", err)
		}
		if props, err := c.GetTorrentGenericProperties(ctx, hash); err != nil || props.Comment != "qbtapi comment" {
			t.Fatalf("SetTorrentComment not reflected (trimmed): %q (err: %v)", props.Comment, err)
		}
		if ti := getTorrent("after set comment"); ti.Comment != "qbtapi comment" {
			t.Fatalf("SetTorrentComment not reflected in the list: %q", ti.Comment)
		}
	} else {
		expectMissing("SetTorrentComment", err)
	}

	// web seeds (qBittorrent ≥ 5.1)
	webSeedsOf := func(label string) (urls []string) {
		t.Helper()
		seeds, err := c.GetTorrentWebSeeds(ctx, hash)
		if err != nil {
			t.Fatalf("GetTorrentWebSeeds (%s): %v", label, err)
		}
		for _, seed := range seeds {
			urls = append(urls, seed.URL.String())
		}
		slices.Sort(urls)
		return
	}
	mustParse := func(raw string) *url.URL {
		t.Helper()
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parsing %q: %v", raw, err)
		}
		return parsed
	}
	origSeeds := webSeedsOf("before")
	seedA, seedB, seedC := mustParse("http://127.0.0.1:1/qbtapi_a"), mustParse("ftp://127.0.0.1/qbtapi_b"), mustParse("https://127.0.0.1:2/qbtapi_c")
	err = c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seedA, seedB})
	if atLeast51 {
		if err != nil {
			t.Fatalf("AddTorrentWebSeeds: %v", err)
		}
		if got, want := webSeedsOf("after add"), slices.Sorted(slices.Values(append(slices.Clone(origSeeds), seedA.String(), seedB.String()))); !slices.Equal(got, want) {
			t.Fatalf("AddTorrentWebSeeds not reflected: %v, want %v", got, want)
		}
		if err = c.EditTorrentWebSeed(ctx, hash, seedA, seedC); err != nil {
			t.Fatalf("EditTorrentWebSeed: %v", err)
		}
		if got, want := webSeedsOf("after edit"), slices.Sorted(slices.Values(append(slices.Clone(origSeeds), seedB.String(), seedC.String()))); !slices.Equal(got, want) {
			t.Fatalf("EditTorrentWebSeed not reflected: %v, want %v", got, want)
		}
		if err = c.EditTorrentWebSeed(ctx, hash, seedA, seedC); !isHTTPStatus(err, http.StatusConflict) {
			t.Fatalf("EditTorrentWebSeed (unknown original URL): expected a 409 HTTPError, got %v", err)
		}
		if err = c.RemoveTorrentWebSeeds(ctx, hash, []*url.URL{seedB, seedC}); err != nil {
			t.Fatalf("RemoveTorrentWebSeeds: %v", err)
		}
		if got := webSeedsOf("after remove"); !slices.Equal(got, origSeeds) {
			t.Fatalf("RemoveTorrentWebSeeds not reflected: %v, want %v", got, origSeeds)
		}
	} else {
		expectMissing("AddTorrentWebSeeds", err)
	}
	if err := c.AddTorrentWebSeeds(ctx, hash, []*url.URL{mustParse("magnet:?xt=urn:btih:" + hash)}); err == nil {
		t.Error("AddTorrentWebSeeds with a magnet URI: expected an error")
	}

	// pieces availability (qBittorrent ≥ 5.2): one count per piece
	availability, err := c.GetTorrentPiecesAvailability(ctx, hash)
	if atLeast52 {
		if err != nil {
			t.Fatalf("GetTorrentPiecesAvailability: %v", err)
		}
		if ti := getTorrent("pieces availability"); len(availability) != ti.PiecesNum {
			t.Fatalf("GetTorrentPiecesAvailability: %d values for %d pieces", len(availability), ti.PiecesNum)
		}
	} else {
		expectMissing("GetTorrentPiecesAvailability", err)
	}

	// download file (qBittorrent ≥ 5.3): the stopped torrent has no data
	content, err := c.DownloadTorrentFile(ctx, hash, 0)
	if content != nil {
		content.Close()
	}
	switch {
	case atLeast53 && !isHTTPStatus(err, http.StatusConflict):
		t.Fatalf("DownloadTorrentFile (incomplete file): expected a 409 HTTPError, got %v", err)
	case !atLeast53:
		expectMissing("DownloadTorrentFile", err)
	}

	// metadata endpoints (qBittorrent ≥ 5.2, see the metadata scenario)
	if !atLeast52 {
		_, err = c.FetchTorrentMetadata(ctx, "magnet:?xt=urn:btih:"+hash, "")
		expectMissing("FetchTorrentMetadata", err)
		_, err = c.ParseTorrentMetadata(ctx, map[string][]byte{"test.torrent": []byte("d4:infode")})
		expectMissing("ParseTorrentMetadata", err)
		_, err = c.SaveTorrentMetadata(ctx, hash)
		expectMissing("SaveTorrentMetadata", err)
	}
}

// testTorrentMetadataScenario parses, saves and fetches the metadata of the sintel test torrent, adds it
// from that metadata (file priorities, SSL parameters), then downloads its first files to exercise the
// endpoints of a running torrent (qBittorrent ≥ 5.2; file download ≥ 5.3).
func testTorrentMetadataScenario(t *testing.T, c *Client, ctx context.Context, atLeast53 bool) {
	const sintelHash = "08ada5a7a6183aae1e09d831df6748d566095a10"
	if _, present := waitTorrent(t, c, ctx, sintelHash, nil, 0); present {
		t.Skipf("test torrent %s already present on the server", sintelHash)
	}
	data := downloadTestTorrentFile(t)
	t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{sintelHash}, true) }) // no-op if already deleted

	// parse
	parsed, err := c.ParseTorrentMetadata(ctx, map[string][]byte{"sintel.torrent": data})
	if err != nil {
		t.Fatalf("ParseTorrentMetadata: %v", err)
	}
	if len(parsed) != 1 {
		t.Fatalf("ParseTorrentMetadata: %d results, want 1", len(parsed))
	}
	meta := parsed[0]
	if meta.Hash != sintelHash || meta.InfohashV1 != sintelHash || meta.InfohashV2 != "" || meta.Info == nil ||
		meta.Info.Name != "Sintel" || len(meta.Info.Files) != 11 || meta.Info.PieceSize.Bytes() != 131072 || meta.Info.PiecesNum != 987 ||
		meta.Info.TotalSize.Bytes() != 129302391 || meta.Info.Private || len(meta.Trackers) != 8 || len(meta.WebSeeds) != 1 ||
		meta.CreationDate != time.Unix(1490916637, 0) || meta.CreatedBy == "" || meta.Comment == "" {
		t.Fatalf("ParseTorrentMetadata: unexpected metadata %+v (info %+v)", meta, meta.Info)
	}
	var filesSize float64
	for i, file := range meta.Info.Files {
		if file.Path == "" || file.Size == 0 || file.Priority != nil {
			t.Errorf("ParseTorrentMetadata: file %d %+v", i, file)
		}
		filesSize += file.Size.Bytes()
	}
	if filesSize != meta.Info.TotalSize.Bytes() || meta.Trackers[0].Tier != 0 || meta.Trackers[7].Tier != 7 || meta.WebSeeds[0].Scheme != "https" {
		t.Errorf("ParseTorrentMetadata: files size %v (total %v), trackers %+v, web seeds %v", filesSize, meta.Info.TotalSize, meta.Trackers, meta.WebSeeds)
	}
	if magnet := meta.MagnetURI(); magnet == nil || magnet.String() != "magnet:?xt=urn:btih:"+sintelHash+"&dn=Sintel" {
		t.Errorf("MagnetURI: %v", magnet)
	}

	// save: the .torrent file rebuilt from the metadata the server holds
	saved, err := c.SaveTorrentMetadata(ctx, sintelHash)
	if err != nil {
		t.Fatalf("SaveTorrentMetadata: %v", err)
	}
	if savedHash := bencodeInfoHash(t, saved); savedHash != sintelHash {
		t.Fatalf("SaveTorrentMetadata: info hash %s, want %s", savedHash, sintelHash)
	}

	// excluded file names (qBittorrent ≥ 5.3): the parsed files carry the priority the filter gives them
	if atLeast53 {
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		restore := ApplicationPreferences{ExcludedFileNamesEnabled: prefs.ExcludedFileNamesEnabled, ExcludedFileNames: prefs.ExcludedFileNames}
		t.Cleanup(func() { _ = c.SetApplicationPreferences(ctx, restore) })
		if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{ExcludedFileNamesEnabled: Bool(true), ExcludedFileNames: String("*.srt")}); err != nil {
			t.Fatalf("SetApplicationPreferences (excluded file names): %v", err)
		}
		filtered, err := c.ParseTorrentMetadata(ctx, map[string][]byte{"sintel.torrent": data})
		if err != nil || len(filtered) != 1 || filtered[0].Info == nil {
			t.Fatalf("ParseTorrentMetadata (excluded file names): %+v (err: %v)", filtered, err)
		}
		for _, file := range filtered[0].Info.Files {
			want := FilePriorityNormal
			if strings.HasSuffix(file.Path, ".srt") {
				want = FilePriorityIgnored
			}
			if file.Priority == nil || *file.Priority != want {
				t.Errorf("ParseTorrentMetadata (excluded file names): %s priority %v, want %v", file.Path, file.Priority, want)
			}
		}
		if err = c.SetApplicationPreferences(ctx, restore); err != nil {
			t.Fatalf("SetApplicationPreferences (restore): %v", err)
		}
	}

	// add from the held metadata: per file priorities (only the first two subtitles, which share the first piece) and SSL parameters
	priorities := make([]FilePriority, len(meta.Info.Files))
	priorities[0], priorities[1] = FilePriorityMaximum, FilePriorityHigh
	sslParams := generateTestSSLParameters(t)
	if _, err = c.AddNewTorrents(ctx, map[string][]byte{"sintel.torrent": data}, nil, &AddNewTorrentsOptions{FilePriorities: priorities}); err == nil {
		t.Error("AddNewTorrents with files and FilePriorities: expected an error")
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{meta.MagnetURI()}, &AddNewTorrentsOptions{FilePriorities: []FilePriority{3}}); err == nil {
		t.Error("AddNewTorrents with an invalid file priority: expected an error")
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{meta.MagnetURI()}, &AddNewTorrentsOptions{FilePriorities: priorities[:2], Stopped: Bool(true)}); !isHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("AddNewTorrents with too few file priorities: expected a 400 HTTPError, got %v", err)
	}
	// the server-side search plugin downloader: an unknown plugin is rejected (the parameter is read)
	httpSource, _ := url.Parse(testTorrentFileURL)
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{httpSource}, &AddNewTorrentsOptions{Downloader: String("qbtapi_no_such_plugin")}); !isHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("AddNewTorrents with an unknown downloader: expected a 400 HTTPError, got %v", err)
	}
	if _, err = c.FetchTorrentMetadata(ctx, testTorrentFileURL, "qbtapi_no_such_plugin"); !isHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("FetchTorrentMetadata with an unknown downloader: expected a 400 HTTPError, got %v", err)
	}
	result, err := c.AddNewTorrents(ctx, nil, []*url.URL{meta.MagnetURI()}, &AddNewTorrentsOptions{
		Stopped:         Bool(true),
		SavePath:        String(serverScratchDir),
		UseDownloadPath: Bool(false),
		FilePriorities:  priorities,
		SSLParameters:   &sslParams,
	})
	if err != nil {
		t.Fatalf("AddNewTorrents (from metadata): %v", err)
	}
	if result.SuccessCount != 1 || len(result.AddedTorrentIDs) != 1 || result.AddedTorrentIDs[0] != sintelHash {
		t.Fatalf("AddNewTorrents (from metadata): unexpected result %+v", result)
	}
	if ti, ok := waitTorrent(t, c, ctx, sintelHash, func(ti TorrentInfos) bool { return ti.HasMetadata }, torrentStateTimeout); !ok {
		t.Fatalf("torrent added from metadata: %+v", ti)
	}
	contents, err := c.GetTorrentContents(ctx, sintelHash, nil)
	if err != nil {
		t.Fatalf("GetTorrentContents: %v", err)
	}
	for i, file := range contents {
		if file.Priority != priorities[i] {
			t.Errorf("FilePriorities: file %d %s has priority %v, want %v", i, file.Name, file.Priority, priorities[i])
		}
	}
	if got, err := c.GetTorrentSSLParameters(ctx, sintelHash); err != nil || !sameSSLParameters(got, sslParams) {
		t.Errorf("SSLParameters option not reflected: %+v (err: %v)", got, err)
	}
	// adding consumed the held metadata, fetching now reads the transfer list
	if _, err = c.SaveTorrentMetadata(ctx, sintelHash); !isHTTPStatus(err, http.StatusConflict) {
		t.Errorf("SaveTorrentMetadata after the add: expected a 409 HTTPError, got %v", err)
	}
	fetched, err := c.FetchTorrentMetadata(ctx, "magnet:?xt=urn:btih:"+sintelHash, "")
	if err != nil {
		t.Fatalf("FetchTorrentMetadata (torrent in the transfer list): %v", err)
	}
	if fetched.Hash != sintelHash || fetched.Info == nil || fetched.Info.Name != meta.Info.Name || len(fetched.Info.Files) != len(meta.Info.Files) ||
		fetched.Info.TotalSize != meta.Info.TotalSize || len(fetched.Trackers) != len(meta.Trackers) {
		t.Errorf("FetchTorrentMetadata (torrent in the transfer list): %+v", fetched)
	}

	// running torrent: only the first files are downloaded
	if err = c.StartTorrents(ctx, []string{sintelHash}); err != nil {
		t.Fatalf("StartTorrents: %v", err)
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		if contents, err = c.GetTorrentContents(ctx, sintelHash, []int{0, 1}); err != nil {
			t.Fatalf("GetTorrentContents (download): %v", err)
		}
		if contents[0].Progress == 1 && contents[1].Progress == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Skipf("the first files were not downloaded in time (no peer or web seed reachable?): %+v", contents)
		}
		time.Sleep(time.Second)
	}
	availability, err := c.GetTorrentPiecesAvailability(ctx, sintelHash)
	if err != nil || len(availability) != meta.Info.PiecesNum {
		t.Errorf("GetTorrentPiecesAvailability (running): %d values (err: %v), want %d", len(availability), err, meta.Info.PiecesNum)
	}

	// reannounce a single tracker: it starts announcing (or reschedules its next announce), best effort as
	// the outcome depends on the network
	trackers, err := c.GetTorrentTrackers(ctx, sintelHash)
	if err != nil {
		t.Fatalf("GetTorrentTrackers: %v", err)
	}
	var target *TorrentTracker
	for i := 3; i < len(trackers); i++ {
		if !trackers[i].Updating && strings.HasPrefix(trackers[i].URL, "udp://") {
			target = &trackers[i]
			break
		}
	}
	if target == nil {
		t.Logf("no idle tracker to reannounce to, skipping the single tracker reannounce check")
	} else {
		if err = c.ReannounceTorrents(ctx, []string{sintelHash}, []string{target.URL}); err != nil {
			t.Fatalf("ReannounceTorrents (single tracker): %v", err)
		}
		reannounced := false
		for attempt := 0; attempt < 10 && !reannounced; attempt++ {
			time.Sleep(200 * time.Millisecond)
			after, err := c.GetTorrentTrackers(ctx, sintelHash)
			if err != nil {
				t.Fatalf("GetTorrentTrackers (after reannounce): %v", err)
			}
			for _, tracker := range after {
				if tracker.URL == target.URL && (tracker.Updating || !tracker.NextAnnounce.Equal(target.NextAnnounce)) {
					reannounced = true
				}
			}
		}
		if !reannounced {
			t.Logf("ReannounceTorrents (single tracker): no visible change on %s (network dependent)", target.URL)
		}
	}

	// file download (qBittorrent ≥ 5.3), streamed
	readFile := func(label string, open func() (io.ReadCloser, error)) []byte {
		t.Helper()
		content, err := open()
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		defer content.Close()
		data, err := io.ReadAll(content)
		if err != nil {
			t.Fatalf("%s: reading content: %v", label, err)
		}
		return data
	}
	if atLeast53 {
		byIndex := readFile("DownloadTorrentFile", func() (io.ReadCloser, error) { return c.DownloadTorrentFile(ctx, sintelHash, 0) })
		if float64(len(byIndex)) != contents[0].Size.Bytes() || !bytes.Contains(byIndex, []byte(" --> ")) {
			t.Fatalf("DownloadTorrentFile: %d bytes (want %v) starting with %q", len(byIndex), contents[0].Size.Bytes(), byIndex[:min(len(byIndex), 16)])
		}
		byPath := readFile("DownloadTorrentFileByPath", func() (io.ReadCloser, error) {
			return c.DownloadTorrentFileByPath(ctx, sintelHash, contents[1].Name)
		})
		if float64(len(byPath)) != contents[1].Size.Bytes() || bytes.Equal(byPath, byIndex) {
			t.Fatalf("DownloadTorrentFileByPath: %d bytes (want %v)", len(byPath), contents[1].Size.Bytes())
		}
		if _, err = c.DownloadTorrentFile(ctx, sintelHash, 99); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("DownloadTorrentFile (out of bounds): expected a 409 HTTPError, got %v", err)
		}
		if _, err = c.DownloadTorrentFileByPath(ctx, sintelHash, "12"); err == nil {
			t.Error("DownloadTorrentFileByPath with a numeric path: expected an error")
		}
	} else {
		_, err = c.DownloadTorrentFile(ctx, sintelHash, 0)
		if !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("DownloadTorrentFile: expected a 404 HTTPError before qBittorrent 5.3, got %v", err)
		}
	}

	// delete with the downloaded content
	if err = c.DeleteTorrents(ctx, []string{sintelHash}, true); err != nil {
		t.Fatalf("DeleteTorrents: %v", err)
	}
	if _, stillThere := waitTorrent(t, c, ctx, sintelHash, nil, 0); stillThere {
		t.Fatal("torrent still present after deletion")
	}

	// fetch from a magnet URI: asynchronous (202 with the hashes only) until the server gets the metadata
	// from peers, then adding it from the fetched metadata gives a torrent with its metadata at once
	magnet := "magnet:?xt=urn:btih:" + sintelHash + "&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337"
	deadline = time.Now().Add(60 * time.Second)
	for {
		if fetched, err = c.FetchTorrentMetadata(ctx, magnet, ""); err != nil {
			t.Fatalf("FetchTorrentMetadata (magnet): %v", err)
		}
		if fetched.Hash != sintelHash || fetched.InfohashV1 != sintelHash {
			t.Fatalf("FetchTorrentMetadata (magnet): unexpected hashes %+v", fetched)
		}
		if fetched.Info != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Skipf("metadata of %s not retrieved from peers in time", sintelHash)
		}
		time.Sleep(time.Second)
	}
	if saved, err = c.SaveTorrentMetadata(ctx, magnet); err != nil || bencodeInfoHash(t, saved) != sintelHash {
		t.Fatalf("SaveTorrentMetadata (fetched): err %v", err)
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{fetched.MagnetURI()}, &AddNewTorrentsOptions{Stopped: Bool(true), SavePath: String(serverScratchDir), UseDownloadPath: Bool(false)}); err != nil {
		t.Fatalf("AddNewTorrents (from fetched metadata): %v", err)
	}
	if ti, ok := waitTorrent(t, c, ctx, sintelHash, nil, torrentStateTimeout); !ok || !ti.HasMetadata || ti.PiecesNum != meta.Info.PiecesNum {
		t.Fatalf("torrent added from fetched metadata: %+v", ti)
	}
	if err = c.DeleteTorrents(ctx, []string{sintelHash}, true); err != nil {
		t.Fatalf("DeleteTorrents (fetched): %v", err)
	}
}
