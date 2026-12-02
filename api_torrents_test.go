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
	"encoding/base32"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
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

// torrentSortKeys lists every TorrentSortKey constant (the torrent_sort_keys offline test checks it against the
// wire keys of TorrentInfo); torrentSortKeysSince gives the first version sending the keys of later releases.
var torrentSortKeys = []TorrentSortKey{
	TorrentSortKeyAddedOn, TorrentSortKeyAmountLeft, TorrentSortKeyAutoTMM, TorrentSortKeyAvailability, TorrentSortKeyCategory,
	TorrentSortKeyComment, TorrentSortKeyCompleted, TorrentSortKeyCompletionOn, TorrentSortKeyConnectionsCount,
	TorrentSortKeyConnectionsLimit, TorrentSortKeyContentPath, TorrentSortKeyCreatedBy, TorrentSortKeyCreationDate,
	TorrentSortKeyDownloadPath, TorrentSortKeyDownloadSpeedLimit, TorrentSortKeyDownloadSpeed, TorrentSortKeyDownloaded,
	TorrentSortKeyDownloadedSession, TorrentSortKeyETA, TorrentSortKeyFirstLastPiecePriority, TorrentSortKeyForceStart,
	TorrentSortKeyHasMetadata, TorrentSortKeyHash, TorrentSortKeyInfoHashV1, TorrentSortKeyInfoHashV2, TorrentSortKeyPrivate,
	TorrentSortKeyLastActivity, TorrentSortKeyMagnetURI, TorrentSortKeyMaxRatio, TorrentSortKeyMaxSeedingTime,
	TorrentSortKeyMaxInactiveSeedingTime, TorrentSortKeyName, TorrentSortKeyNumComplete, TorrentSortKeyNumIncomplete,
	TorrentSortKeyNumLeeches, TorrentSortKeyNumSeeds, TorrentSortKeyPieceSize, TorrentSortKeyPiecesHave, TorrentSortKeyPiecesNum,
	TorrentSortKeyPopularity, TorrentSortKeyPriority, TorrentSortKeyProgress, TorrentSortKeyRatio, TorrentSortKeyRatioLimit,
	TorrentSortKeyReannounce, TorrentSortKeyRootPath, TorrentSortKeySavePath, TorrentSortKeySeedingTime,
	TorrentSortKeySeedingTimeLimit, TorrentSortKeyInactiveSeedingTimeLimit, TorrentSortKeySeenComplete,
	TorrentSortKeySequentialDownload, TorrentSortKeyShareLimitAction, TorrentSortKeyShareLimitsMode, TorrentSortKeySize,
	TorrentSortKeyState, TorrentSortKeySuperSeeding, TorrentSortKeyTags, TorrentSortKeyTimeActive, TorrentSortKeyTotalSize,
	TorrentSortKeyTotalWasted, TorrentSortKeyTracker, TorrentSortKeyTrackersCount, TorrentSortKeyUploadSpeedLimit,
	TorrentSortKeyUploaded, TorrentSortKeyUploadedSession, TorrentSortKeyUploadSpeed,
}

var torrentSortKeysSince = map[TorrentSortKey]Version{
	TorrentSortKeyConnectionsCount: "5.2", TorrentSortKeyConnectionsLimit: "5.2", TorrentSortKeyCreatedBy: "5.2",
	TorrentSortKeyCreationDate: "5.2", TorrentSortKeyPieceSize: "5.2", TorrentSortKeyPiecesHave: "5.2", TorrentSortKeyPiecesNum: "5.2",
	TorrentSortKeyShareLimitAction: "5.2", TorrentSortKeyTotalWasted: "5.2", TorrentSortKeyShareLimitsMode: "5.3",
}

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
	return serverVersion(t, c, ctx).AtLeast(Version(fmt.Sprintf("%d.%d", major, minor)))
}

// waitTorrent polls the torrent list until the torrent identified by hash exists and
// accept returns true for it (accept may be nil), or until timeout. The last seen entry
// is returned (nil if the torrent never appeared).
func waitTorrent(t *testing.T, c *Client, ctx context.Context, hash string, accept func(TorrentInfo) bool, timeout time.Duration) (ti *TorrentInfo, ok bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{hash}})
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
func waitNewTorrent(t *testing.T, c *Client, ctx context.Context, before []TorrentInfo, timeout time.Duration) (hash string) {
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

// isTorrentChecking returns true for every state of a torrent checking its files.
func isTorrentChecking(state TorrentState) bool {
	switch state {
	case TorrentStateCheckingDownloading, TorrentStateCheckingUploading, TorrentStateCheckingResumeData:
		return true
	default:
		return false
	}
}

// fileContents returns the contents of a torrent by path.
func fileContents(t *testing.T, c *Client, ctx context.Context, hash string) (byPath map[string]TorrentContent) {
	t.Helper()
	contents, err := c.GetTorrentContents(ctx, hash, nil)
	if err != nil {
		t.Fatalf("GetTorrentContents(%s): %v", hash, err)
	}
	byPath = make(map[string]TorrentContent, len(contents))
	for _, content := range contents {
		byPath[content.Path] = content
	}
	return
}

// filesOnDisk returns the files of a folder of the server (an absent folder has none).
func filesOnDisk(t *testing.T, c *Client, ctx context.Context, folder string) []string {
	t.Helper()
	files, err := c.GetDirectoryContent(ctx, folder, DirectoryContentFiles)
	if isHTTPStatus(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("GetDirectoryContent(%s): %v", folder, err)
	}
	slices.Sort(files)
	return files
}

// waitTorrentGone polls the torrent list until the torrent identified by hash is no longer listed, or until
// timeout (false then).
func waitTorrentGone(t *testing.T, c *Client, ctx context.Context, hash string, timeout time.Duration) (gone bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); ; time.Sleep(200 * time.Millisecond) {
		if _, present := waitTorrent(t, c, ctx, hash, nil, 0); !present {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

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
	listFiltered, err := c.GetTorrentList(ctx, &TorrentListFilters{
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
		byHash, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{hash}})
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
		// a magnet without tracker of a torrent nobody has: it never gets its metadata (DHT, LSD and PeX are off)
		_, knownHash := generatedTorrentFile("qbtapi-magnet-without-peers")
		magnet, err := url.Parse("magnet:?xt=urn:btih:" + knownHash + "&dn=qbtapi+magnet")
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
			t.Fatalf("AddNewTorrents: %v", err)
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
		if ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); !ok {
			t.Fatalf("expected magnet torrent added with Stopped=true to be stopped, got %+v", ti)
		}

		// adding the same torrent again must report an error (nothing was added): ErrTorrentsNotAdded on every
		// version, the 409 HTTPError on qBittorrent ≥ 5.2; the magnet URIs built from the bare info hash (hex and
		// base32) are the same torrent for the server
		hexMagnet, err := MagnetURIFromInfoHash(knownHash)
		if err != nil {
			t.Fatalf("MagnetURIFromInfoHash: %v", err)
		}
		rawHash, err := hex.DecodeString(knownHash)
		if err != nil {
			t.Fatalf("decoding the hash: %v", err)
		}
		base32Magnet, err := MagnetURIFromInfoHash(base32.StdEncoding.EncodeToString(rawHash))
		if err != nil {
			t.Fatalf("MagnetURIFromInfoHash (base32): %v", err)
		}
		for _, duplicate := range []*url.URL{magnet, hexMagnet, base32Magnet} {
			_, err := c.AddNewTorrents(ctx, nil, []*url.URL{duplicate}, &AddNewTorrentsOptions{Stopped: Bool(true)})
			if !errors.Is(err, ErrTorrentsNotAdded) || (atLeast52 && !isHTTPStatus(err, http.StatusConflict)) {
				t.Fatalf("adding the duplicate %s: expected ErrTorrentsNotAdded (a 409 HTTPError on qBittorrent ≥ 5.2), got %v", duplicate, err)
			}
			t.Logf("duplicate add error (expected): %v", err)
		}
		if listed, _ := waitTorrent(t, c, ctx, testHash, nil, 0); listed == nil || listed.MagnetURI == nil {
			t.Errorf("magnet torrent without magnet URI: %+v", listed)
		} else if hashes, err := MagnetURIInfoHashes(listed.MagnetURI); err != nil || hashes != (InfoHashes{V1: knownHash}) || hashes.TorrentID() != testHash {
			t.Errorf("info hashes of the magnet URI the server sends (%s): %+v, %v", listed.MagnetURI, hashes, err)
		}

		// sorted by every key of the torrent objects the server version sends (a 400 HTTPError for the others)
		for _, key := range torrentSortKeys {
			sorted, err := c.GetTorrentList(ctx, &TorrentListFilters{Sort: key.Ptr(), ReverseSort: Bool(true)})
			if since, gated := torrentSortKeysSince[key]; gated && !serverVersion(t, c, ctx).AtLeast(since) {
				if !isHTTPStatus(err, http.StatusBadRequest) {
					t.Errorf("sorting by %q before qBittorrent %s: expected a 400 HTTPError, got %v", key, since, err)
				}
				continue
			}
			if err != nil || len(sorted) == 0 {
				t.Errorf("sorting by %q: %d torrents, %v", key, len(sorted), err)
			}
		}
		if _, err := c.GetTorrentList(ctx, &TorrentListFilters{Sort: TorrentSortKey("qbtapi_no_such_key").Ptr()}); !isHTTPStatus(err, http.StatusBadRequest) {
			t.Errorf("sorting by an unknown key: expected a 400 HTTPError, got %v", err)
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
			if !ti.DownloadSpeedLimit.IsUnlimited() || !ti.UploadSpeedLimit.IsUnlimited() {
				t.Errorf("magnet: speed limits should be unlimited: dl=%v up=%v", ti.DownloadSpeedLimit, ti.UploadSpeedLimit)
			}
			if ti.ETA != InfiniteETA {
				t.Errorf("magnet: expected infinite ETA for a stopped torrent, got %v", ti.ETA)
			}
			if ti.InfoHashV1 != knownHash {
				t.Errorf("magnet: infohash_v1 = %q", ti.InfoHashV1)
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
		if props.AddedOn.IsZero() {
			t.Fatal("GetTorrentGenericProperties (magnet) returned zero addition date")
		}
		if props.Hash != testHash || props.Name == "" || props.InfoHashV1 != testHash {
			t.Errorf("magnet properties identity not decoded: hash=%q name=%q infohash_v1=%q", props.Hash, props.Name, props.InfoHashV1)
		}
		if !props.DownloadSpeedLimit.IsUnlimited() || !props.UploadSpeedLimit.IsUnlimited() {
			t.Errorf("magnet properties: limits should be unlimited (-1 on the wire): dl=%v up=%v", props.DownloadSpeedLimit, props.UploadSpeedLimit)
		}
		if props.DownloadSpeedAverage.IsUnlimited() || props.DownloadSpeedAverage.Bytes() != 0 || props.UploadSpeedAverage.IsUnlimited() || props.UploadSpeedAverage.Bytes() != 0 {
			t.Errorf("magnet properties: average speeds should be 0 (-1 on the wire): dl=%v up=%v", props.DownloadSpeedAverage, props.UploadSpeedAverage)
		}
		if !props.CompletionOn.IsZero() || !props.SeenComplete.IsZero() {
			t.Errorf("magnet properties: never timestamps should be zero: completion=%v last_seen=%v", props.CompletionOn, props.SeenComplete)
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
		// a multi-file torrent nobody has the data of: it stays without data, even started
		data := fixtureMultiFile.data(t)

		// write to a temporary file so we can exercise ReadTorrentFiles
		tmpDir := t.TempDir()
		tmpPath := filepath.Join(tmpDir, fixtureMultiFile.fileName())
		if err := os.WriteFile(tmpPath, data, 0644); err != nil {
			t.Fatalf("writing temp torrent file: %v", err)
		}

		files, err := ReadTorrentFiles([]string{tmpPath})
		if err != nil {
			t.Fatalf("ReadTorrentFiles: %v", err)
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
			t.Fatalf("AddNewTorrents: %v", err)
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
		if testHash != fixtureMultiFile.hash {
			t.Fatalf("added torrent %s, want the fixture %s", testHash, fixtureMultiFile.hash)
		}

		// Stopped option must give a stopped torrent
		if ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); !ok {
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
			if !ti.HasMetadata || ti.InfoHashV1 != testHash || ti.TrackersCount == 0 || ti.Comment == "" {
				t.Errorf("new list fields not decoded: has_metadata=%v infohash_v1=%q trackers_count=%d comment=%q", ti.HasMetadata, ti.InfoHashV1, ti.TrackersCount, ti.Comment)
			}
			// the info hashes computed locally from the .torrent file are the ones the server reports
			if hashes, err := TorrentFileInfoHashes(data); err != nil || hashes.V1 != ti.InfoHashV1 || hashes.V2 != ti.InfoHashV2 || hashes.TorrentID() != ti.Hash {
				t.Errorf("TorrentFileInfoHashes: %+v (%v), the server reports %q / %q / %q", hashes, err, ti.InfoHashV1, ti.InfoHashV2, ti.Hash)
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
		findTorrent := func(list []TorrentInfo, h string) *TorrentInfo {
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
			if f.Path == "" {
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
		for index, state := range states {
			switch state {
			case PieceStateNotDownloaded, PieceStateDownloading, PieceStateDownloaded:
			default:
				t.Fatalf("piece %d: unknown state %v", index, state)
			}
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
		if err := c.CreateCategory(ctx, atmCategory, &CategoryOptions{SavePath: String(serverScratchDir), DownloadPath: &CategoryDownloadPath{Enabled: Bool(false)}}); err != nil {
			t.Fatalf("CreateCategory (auto TMM): %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteCategories(ctx, []string{atmCategory}) }) // no-op if already removed

		// endpoints and parameters not documented in the wiki (torrent still stopped, without data)
		testUndocumentedTorrentEndpoints(t, c, ctx, testHash, atmCategory, contents, trackers, sslParams)

		// start torrent (currently paused) and verify state changed
		if err := c.StartTorrents(ctx, []string{testHash}); err != nil {
			t.Fatalf("StartTorrents: %v", err)
		}
		ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return !isTorrentStopped(ti.State) }, torrentStateTimeout)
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
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); ti == nil {
			t.Fatal("torrent not found after stop")
		}
		if !ok {
			t.Fatalf("expected torrent to be stopped after StopTorrents, got state %q", ti.State)
		}

		// download / upload limits (set, verify, reset)
		limit := SpeedFromBytes(1024 * 1024) // 1 MiB/s
		if err := c.SetTorrentDownloadLimit(ctx, []string{testHash}, limit); err != nil {
			t.Fatalf("SetTorrentDownloadLimit: %v", err)
		}
		// an unknown hash (-1 on the wire) is left out of the map, a known one is there
		const unknownLimitHash = "0000000000000000000000000000000000000001"
		dlLimits, err := c.GetTorrentDownloadLimits(ctx, []string{testHash, unknownLimitHash})
		if err != nil {
			t.Fatalf("GetTorrentDownloadLimits: %v", err)
		}
		if _, found := dlLimits[unknownLimitHash]; found || len(dlLimits) != 1 || dlLimits[testHash] != limit {
			t.Fatalf("download limits: expected only %s with %v, got %v", testHash, limit, dlLimits)
		}
		if raw, _ := getRawJSON(t, c, ctx, torrentsAPIName, "downloadLimit", map[string]string{"hashes": testHash + "|" + unknownLimitHash}).(map[string]any); raw[unknownLimitHash] != float64(-1) {
			t.Errorf("unknown hash download limit on the wire: expected -1, got %v", raw)
		}
		if err := c.SetTorrentUploadLimit(ctx, []string{testHash}, limit); err != nil {
			t.Fatalf("SetTorrentUploadLimit: %v", err)
		}
		ulLimits, err := c.GetTorrentUploadLimits(ctx, []string{testHash, unknownLimitHash})
		if err != nil {
			t.Fatalf("GetTorrentUploadLimits: %v", err)
		}
		if _, found := ulLimits[unknownLimitHash]; found || len(ulLimits) != 1 || ulLimits[testHash] != limit {
			t.Fatalf("upload limits: expected only %s with %v, got %v", testHash, limit, ulLimits)
		}
		// reset to unlimited (a zero Speed means no limit too)
		if err := c.SetTorrentDownloadLimit(ctx, []string{testHash}, UnlimitedSpeedLimit()); err != nil {
			t.Fatalf("SetTorrentDownloadLimit (reset): %v", err)
		}
		if err := c.SetTorrentUploadLimit(ctx, []string{testHash}, Speed{}); err != nil {
			t.Fatalf("SetTorrentUploadLimit (reset): %v", err)
		}
		if err := c.SetTorrentUploadLimit(ctx, []string{testHash}, SpeedFromBytes(maxSpeedLimitBytes+1)); err == nil {
			t.Error("SetTorrentUploadLimit above the server maximum: expected an error")
		}
		// unlimited is 0 in the getters and the list, -1 in the properties: all decode to UnlimitedSpeedLimit()
		if dlLimits, err = c.GetTorrentDownloadLimits(ctx, []string{testHash}); err != nil || !dlLimits[testHash].IsUnlimited() {
			t.Fatalf("GetTorrentDownloadLimits (after reset): expected unlimited, got %v (err: %v)", dlLimits[testHash], err)
		}
		if ulLimits, err = c.GetTorrentUploadLimits(ctx, []string{testHash}); err != nil || !ulLimits[testHash].IsUnlimited() {
			t.Fatalf("GetTorrentUploadLimits (after reset): expected unlimited, got %v (err: %v)", ulLimits[testHash], err)
		}
		if ti, _ := waitTorrent(t, c, ctx, testHash, nil, 0); ti == nil || !ti.DownloadSpeedLimit.IsUnlimited() || !ti.UploadSpeedLimit.IsUnlimited() {
			t.Fatalf("list speed limits (after reset): expected unlimited, got %+v", ti)
		}
		if propsLimits, err := c.GetTorrentGenericProperties(ctx, testHash); err != nil || !propsLimits.DownloadSpeedLimit.IsUnlimited() || !propsLimits.UploadSpeedLimit.IsUnlimited() {
			t.Fatalf("properties speed limits (after reset): expected unlimited, got %v / %v (err: %v)", propsLimits.DownloadSpeedLimit, propsLimits.UploadSpeedLimit, err)
		}

		// share limits (set, read back, reset to global)
		limits := ShareLimits{
			RatioLimit:               Float64(2),
			SeedingTimeLimit:         Duration(time.Hour),
			InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit),
			ShareLimitAction:         ShareLimitActionEnableSuperSeeding.Ptr(),
			ShareLimitsMode:          ShareLimitsModeMatchAll.Ptr(),
		}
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
			// TorrentInfo.ShareLimits gives back what was set (the action and mode only where the server has them)
			wantLimits := limits
			if !atLeast52 {
				wantLimits.ShareLimitAction = nil
			}
			if !atLeast53 {
				wantLimits.ShareLimitsMode = nil
			}
			if got := ti.ShareLimits(); !reflect.DeepEqual(got, wantLimits) {
				t.Errorf("TorrentInfo.ShareLimits: got %+v, want %+v", got, wantLimits)
			}
		}
		// the zero ShareLimits means "global limits" for every field
		if err := c.SetTorrentShareLimits(ctx, []string{testHash}, ShareLimits{}); err != nil {
			t.Fatalf("SetTorrentShareLimits (zero value): %v", err)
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
		if err := c.SetTorrentShareLimits(ctx, []string{testHash}, ShareLimits{RatioLimit: Float64(-3)}); err == nil {
			t.Error("SetTorrentShareLimits: expected an error for a ratio limit of -3")
		}

		// category lifecycle
		catName := "testcat_" + testHash[:8]
		catPath := "/downloads/qbtapi_cat"
		catDownloadPath := "/downloads/qbtapi_cat_incomplete"
		if err := c.CreateCategory(ctx, catName, &CategoryOptions{
			SavePath:                 String(catPath),
			DownloadPath:             &CategoryDownloadPath{Enabled: Bool(true), Path: catDownloadPath},
			RatioLimit:               Float64(1.5),
			SeedingTimeLimit:         Duration(3 * time.Hour),
			InactiveSeedingTimeLimit: Duration(NoSeedingTimeLimit),
			ShareLimitAction:         ShareLimitActionStop.Ptr(),
			ShareLimitsMode:          ShareLimitsModeMatchAll.Ptr(),
		}); err != nil {
			t.Fatalf("CreateCategory: %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteCategories(ctx, []string{catName}) }) // no-op if already removed
		getCategory := func(label string) Category {
			t.Helper()
			cats, err := c.GetCategories(ctx)
			if err != nil {
				t.Fatalf("GetCategories (%s): %v", label, err)
			}
			cat, found := cats[catName]
			if !found {
				t.Fatalf("category %q not found (%s)", catName, label)
			}
			return cat
		}
		cat := getCategory("after create")
		enabledDownloadPath := CategoryDownloadPath{Enabled: Bool(true), Path: catDownloadPath}
		if cat.Name != catName || cat.SavePath != catPath || !reflect.DeepEqual(cat.DownloadPath, enabledDownloadPath) {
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
		listByCat, err := c.GetTorrentList(ctx, &TorrentListFilters{Category: &catName})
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
			if !reflect.DeepEqual(cat.DownloadPath, enabledDownloadPath) || cat.RatioLimit != 1.5 || cat.ShareLimitAction != ShareLimitActionStop {
				t.Fatalf("omitted category options should be left untouched on qBittorrent ≥ 5.3: %+v", cat)
			}
		} else if cat.DownloadPath != (CategoryDownloadPath{}) {
			t.Fatalf("download path setting expected to be reset by an edit without DownloadPath before qBittorrent 5.3: %+v", cat)
		}
		// the three download path states, each read back: disabled, a specific path, then the global setting again
		for _, state := range []CategoryDownloadPath{{Enabled: Bool(false)}, enabledDownloadPath, {}} {
			if err := c.EditCategory(ctx, catName, &CategoryOptions{SavePath: String(newCatPath), DownloadPath: &state}); err != nil {
				t.Fatalf("EditCategory (download path %+v): %v", state, err)
			}
			if cat = getCategory("after download path edit"); !reflect.DeepEqual(cat.DownloadPath, state) || cat.SavePath != newCatPath {
				t.Fatalf("download path %+v not reflected: %+v", state, cat)
			}
		}
		if err := c.EditCategory(ctx, catName, &CategoryOptions{SavePath: String(newCatPath), DownloadPath: &CategoryDownloadPath{Path: "/x"}}); err == nil {
			t.Error("EditCategory with a download path not enabled: expected an error")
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
		if err := c.DeleteCategories(ctx, []string{catName}); err != nil {
			t.Fatalf("DeleteCategories: %v", err)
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
		listWithTag, err := c.GetTorrentList(ctx, &TorrentListFilters{Tag: &tagName})
		if err != nil {
			t.Fatalf("GetTorrentList (by tag): %v", err)
		}
		if len(listWithTag) != 1 || listWithTag[0].Hash != testHash {
			t.Fatalf("tag filter: expected 1 torrent with hash %s, got %+v", testHash, listWithTag)
		}
		if err := c.RemoveTorrentTags(ctx, []string{testHash}, []string{tagName}); err != nil {
			t.Fatalf("RemoveTorrentTags: %v", err)
		}
		listWithoutTag, err := c.GetTorrentList(ctx, &TorrentListFilters{Tag: &tagName})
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
			if err.Error() != "executing request failed: torrents/rename: 409 Conflict: Incorrect torrent name" {
				t.Errorf("unexpected error string (the API method then the server answer): %q", err.Error())
			}
		}

		// rename torrent and verify
		if err := c.RenameTorrent(ctx, testHash, "qbtapi_renamed"); err != nil {
			t.Fatalf("RenameTorrent: %v", err)
		}
		listAfterRename, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after rename): %v", err)
		}
		ti = findTorrent(listAfterRename, testHash)
		if ti == nil || ti.Name != "qbtapi_renamed" {
			t.Fatalf("rename not reflected: expected Name=%q, got %+v", "qbtapi_renamed", ti)
		}

		// toggles with verification
		// sequential download
		origSeq := ti.SequentialDownload
		if err := c.ToggleTorrentSequentialDownload(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleTorrentSequentialDownload: %v", err)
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
		if err := c.ToggleTorrentSequentialDownload(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleTorrentSequentialDownload (back): %v", err)
		}

		// first/last piece priority
		origFL := ti.FirstLastPiecePriority
		if err := c.ToggleTorrentFirstLastPiecePriority(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleTorrentFirstLastPiecePriority: %v", err)
		}
		listAfterFL, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after fl toggle): %v", err)
		}
		ti = findTorrent(listAfterFL, testHash)
		if ti.FirstLastPiecePriority == origFL {
			t.Fatalf("first/last piece prio toggle not reflected")
		}
		// toggle back
		if err := c.ToggleTorrentFirstLastPiecePriority(ctx, []string{testHash}); err != nil {
			t.Fatalf("ToggleTorrentFirstLastPiecePriority (back): %v", err)
		}

		// force start
		if err := c.SetTorrentForceStart(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("SetTorrentForceStart: %v", err)
		}
		listAfterFS, err := c.GetTorrentList(ctx, nil)
		if err != nil {
			t.Fatalf("GetTorrentList (after force start): %v", err)
		}
		ti = findTorrent(listAfterFS, testHash)
		if !ti.ForceStart {
			t.Fatalf("force start not reflected")
		}
		if err := c.SetTorrentForceStart(ctx, []string{testHash}, false); err != nil {
			t.Fatalf("SetTorrentForceStart (reset): %v", err)
		}

		// auto management
		if err := c.SetTorrentAutoManagement(ctx, []string{testHash}, false); err != nil {
			t.Fatalf("SetTorrentAutoManagement: %v", err)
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
		if err := c.SetTorrentAutoManagement(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("SetTorrentAutoManagement (enable): %v", err)
		}
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool {
			return ti.AutoTMM && ti.SavePath == serverScratchDir && ti.State != TorrentStateMoving
		}, torrentStateTimeout); !ok {
			t.Fatalf("auto management enable not reflected (category save path %s): %+v", serverScratchDir, ti)
		}

		// super seeding: libtorrent clears it when a check of the files of a torrent that is not a seed ends
		// (torrent::files_checked), and a storage move onto files already at the destination starts a check
		// (move_storage need_full_check): set it once the torrent has neither moved nor checked for two refresh
		// intervals of the server (its cached state may lag behind libtorrent by one)
		for stable, deadline := 0, time.Now().Add(torrentStateTimeout); stable < 3; time.Sleep(time.Second) {
			if ti, _ = waitTorrent(t, c, ctx, testHash, nil, 0); ti == nil || ti.State == TorrentStateMoving || isTorrentChecking(ti.State) {
				stable = 0
			} else {
				stable++
			}
			if time.Now().After(deadline) {
				t.Fatalf("torrent still moving or checking before super seeding: %+v", ti)
			}
		}
		if err := c.SetTorrentSuperSeeding(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("SetTorrentSuperSeeding: %v", err)
		}
		// the server refreshes the torrent status asynchronously: poll
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return ti.SuperSeeding }, torrentStateTimeout); !ok {
			t.Fatalf("super seeding not reflected (state %q, progress %v)", ti.State, ti.Progress)
		}
		if err := c.SetTorrentSuperSeeding(ctx, []string{testHash}, false); err != nil {
			t.Fatalf("SetTorrentSuperSeeding (reset): %v", err)
		}

		// location
		// the location must exist (or be creatable) on the server side, not on the test host
		newLoc := serverScratchDir
		if err := c.SetTorrentLocation(ctx, []string{testHash}, newLoc); err != nil {
			t.Fatalf("SetTorrentLocation: %v", err)
		}
		// wait for the end of the move too: a torrent deleted while moving leaves its files behind
		if ti, ok = waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return ti.SavePath == newLoc && ti.State != TorrentStateMoving }, torrentStateTimeout); !ok {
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
			if err := c.SetTorrentFilePriority(ctx, testHash, []int{firstID}, FilePriorityMaximum); err != nil {
				t.Fatalf("SetTorrentFilePriority: %v", err)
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
			if err := c.SetTorrentFilePriority(ctx, testHash, []int{firstID}, FilePriorityIgnored); err != nil {
				t.Fatalf("SetTorrentFilePriority (ignored): %v", err)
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
		if err := c.AddTorrentTrackers(ctx, []string{testHash}, [][]string{{dummy}}); err != nil {
			t.Fatalf("AddTorrentTrackers: %v", err)
		}
		trackersAfterAdd, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (after add): %v", err)
		}
		if len(trackersAfterAdd) != len(origTrackers)+1 {
			t.Fatalf("expected %d trackers after add, got %d", len(origTrackers)+1, len(trackersAfterAdd))
		}
		newDummy := "http://127.0.0.1:9998/announce"
		if err := c.EditTorrentTracker(ctx, testHash, dummy, TorrentTrackerEdit{NewURL: String(newDummy)}); err != nil {
			t.Fatalf("EditTorrentTracker: %v", err)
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
		err = c.EditTorrentTracker(ctx, testHash, newDummy, TorrentTrackerEdit{Tier: Int(42)})
		switch {
		case atLeast52 && err != nil:
			t.Fatalf("EditTorrentTracker (tier): %v", err)
		case atLeast52:
			if trackersAfterTier, err := c.GetTorrentTrackers(ctx, testHash); err != nil {
				t.Fatalf("GetTorrentTrackers (after tier edit): %v", err)
			} else if tr := findTracker(trackersAfterTier, newDummy); tr == nil || tr.Tier != 42 {
				t.Fatalf("tracker tier edit not reflected: %+v", tr)
			}
		case !isHTTPStatus(err, http.StatusBadRequest):
			t.Fatalf("EditTorrentTracker (tier only): expected a 400 HTTPError before qBittorrent 5.2, got %v", err)
		}
		if err := c.EditTorrentTracker(ctx, testHash, newDummy, TorrentTrackerEdit{}); err == nil {
			t.Error("EditTorrentTracker without any change: expected an error")
		}
		if err := c.EditTorrentTracker(ctx, testHash, newDummy, TorrentTrackerEdit{Tier: Int(256)}); err == nil {
			t.Error("EditTorrentTracker with tier 256: expected an error")
		}
		if err := c.RemoveTorrentTrackers(ctx, []string{testHash}, []string{newDummy}); err != nil {
			t.Fatalf("RemoveTorrentTrackers: %v", err)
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
		err = c.AddTorrentTrackers(ctx, []string{testHash, unknownHash}, [][]string{{multiDummy}})
		switch {
		case atLeast52 && err != nil:
			t.Fatalf("AddTorrentTrackers (several hashes): %v", err)
		case atLeast52:
			if trackersMulti, err := c.GetTorrentTrackers(ctx, testHash); err != nil || findTracker(trackersMulti, multiDummy) == nil {
				t.Fatalf("AddTorrentTrackers (several hashes) not reflected: %v (err: %v)", trackersMulti, err)
			}
			if err = c.RemoveTorrentTrackers(ctx, []string{AllTorrents}, []string{multiDummy}); err != nil {
				t.Fatalf("RemoveTorrentTrackers (AllTorrents): %v", err)
			}
			if trackersMulti, err := c.GetTorrentTrackers(ctx, testHash); err != nil || findTracker(trackersMulti, multiDummy) != nil {
				t.Fatalf("RemoveTorrentTrackers (AllTorrents) not reflected: %v (err: %v)", trackersMulti, err)
			}
		case !isHTTPStatus(err, http.StatusNotFound):
			t.Fatalf("AddTorrentTrackers (several hashes): expected a 404 HTTPError before qBittorrent 5.2, got %v", err)
		}
		if err := c.AddTorrentTrackers(ctx, nil, [][]string{{multiDummy}}); err == nil {
			t.Error("AddTorrentTrackers without hash: expected an error")
		}
		for label, invalid := range map[string][][]string{"no URL": {{}, {}}, "empty URL": {{" "}}, "multi-line URL": {{"http://a\nhttp://b"}}} {
			if err := c.AddTorrentTrackers(ctx, []string{testHash}, invalid); err == nil {
				t.Errorf("AddTorrentTrackers with %s: expected an error", label)
			}
		}
		// tiers: tiers[i] get tier i, an empty tier is skipped (tier numbers above the torrent ones: the
		// fixture trackers use tiers 0 and 1)
		tierURLs := [][]string{{"http://127.0.0.1:9991/announce", "http://127.0.0.1:9992/announce"}, {"http://127.0.0.1:9993/announce"}, {}, {"http://127.0.0.1:9994/announce"}}
		base := 0
		for _, tr := range origTrackers {
			base = max(base, tr.Tier+1)
		}
		padded := append(make([][]string, base), tierURLs...)
		if err := c.AddTorrentTrackers(ctx, []string{testHash}, padded); err != nil {
			t.Fatalf("AddTorrentTrackers (tiers): %v", err)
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
		if err = c.RemoveTorrentTrackers(ctx, []string{testHash}, added); err != nil {
			t.Fatalf("RemoveTorrentTrackers (tiers): %v", err)
		}
		if trackersTiers, err = c.GetTorrentTrackers(ctx, testHash); err != nil || len(trackersTiers) != len(origTrackers) {
			t.Fatalf("tier trackers not removed: %d trackers, want %d (%v)", len(trackersTiers), len(origTrackers), err)
		}
		// URLs with percent-escapes, "+", non ASCII characters and "|": stored as given, removed exactly
		// (qBittorrent ≥ 5.0.4 decodes the URLs of removeTrackers a second time, 5.0.0 to 5.0.3 do not and
		// cannot remove a URL containing "|"), without removing the decoded variant of a URL
		escapedTrackers := []string{"http://127.0.0.1:9981/a%2Bb/announce?pk=x%2Fy", "http://127.0.0.1:9982/my%20file/announce",
			"http://127.0.0.1:9983/a+b/announce", "http://127.0.0.1:9984/café€/announce"}
		if serverVersion(t, c, ctx).AtLeast("5.0.4") {
			escapedTrackers = append(escapedTrackers, "http://127.0.0.1:9985/announce?x=1|2")
		}
		decodedVariant := "http://127.0.0.1:9981/a+b/announce?pk=x/y"
		if err = c.AddTorrentTrackers(ctx, []string{testHash}, [][]string{append(slices.Clone(escapedTrackers), decodedVariant)}); err != nil {
			t.Fatalf("AddTorrentTrackers (escaped URLs): %v", err)
		}
		trackersEscaped, err := c.GetTorrentTrackers(ctx, testHash)
		if err != nil {
			t.Fatalf("GetTorrentTrackers (escaped URLs): %v", err)
		}
		for _, trackerURL := range append(slices.Clone(escapedTrackers), decodedVariant) {
			if findTracker(trackersEscaped, trackerURL) == nil {
				t.Errorf("AddTorrentTrackers: %q not stored as given (%d trackers)", trackerURL, len(trackersEscaped))
			}
		}
		if err = c.RemoveTorrentTrackers(ctx, []string{testHash}, escapedTrackers); err != nil {
			t.Fatalf("RemoveTorrentTrackers (escaped URLs): %v", err)
		}
		if trackersEscaped, err = c.GetTorrentTrackers(ctx, testHash); err != nil || len(trackersEscaped) != len(origTrackers)+1 ||
			findTracker(trackersEscaped, decodedVariant) == nil {
			t.Fatalf("RemoveTorrentTrackers (escaped URLs): %d trackers left, want %d with %s (%v)", len(trackersEscaped), len(origTrackers)+1, decodedVariant, err)
		}
		if err = c.RemoveTorrentTrackers(ctx, []string{testHash}, []string{decodedVariant}); err != nil {
			t.Fatalf("RemoveTorrentTrackers (decoded variant): %v", err)
		}
		if trackersEscaped, err = c.GetTorrentTrackers(ctx, testHash); err != nil || len(trackersEscaped) != len(origTrackers) {
			t.Fatalf("RemoveTorrentTrackers (decoded variant): %d trackers left, want %d (%v)", len(trackersEscaped), len(origTrackers), err)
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

		// add peers: two valid peers, each one counted added (libtorrent took it, a stopped torrent connects once
		// started) or failed (libtorrent refused it); a 400 (no valid peer) would be a bug
		peersResults, err := c.AddTorrentPeers(ctx, []string{testHash}, []string{"127.0.0.1:12345", "127.0.0.2:12346"})
		if err != nil {
			t.Fatalf("AddTorrentPeers: %v", err)
		}
		if result, found := peersResults[testHash]; !found || len(peersResults) != 1 || result.Added+result.Failed != 2 {
			t.Fatalf("AddTorrentPeers: unexpected results %+v", peersResults)
		} else {
			t.Logf("AddTorrentPeers results: %+v", result)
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

	// ── content layout (multi-file torrent with a root folder, single-file torrent) ──
	t.Run("add_file_content_layout", func(t *testing.T) {
		for _, fixture := range []fixtureTorrent{fixtureMultiFile, fixtureSingleFile} {
			meta := fixture.metainfo(t)
			isSingleFile := len(meta.files) == 1 && meta.files[0].path == meta.name
			for _, layout := range []ContentLayout{ContentLayoutNoSubfolder, ContentLayoutSubfolder, ContentLayoutOriginal} {
				if _, present := waitTorrent(t, c, ctx, fixture.hash, nil, 0); present {
					t.Fatalf("fixture %s already present on the server (left by a previous run? use a disposable server)", fixture.name)
				}
				if _, err := c.AddNewTorrents(ctx, map[string][]byte{fixture.fileName(): fixture.data(t)}, nil, &AddNewTorrentsOptions{
					Stopped:       Bool(true),
					ContentLayout: layout.Ptr(),
				}); err != nil {
					t.Fatalf("AddNewTorrents (%s, ContentLayout=%s): %v", fixture.name, layout, err)
				}
				t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{fixture.hash}, true) }) // no-op if already deleted
				if _, found := waitTorrent(t, c, ctx, fixture.hash, nil, torrentStateTimeout); !found {
					t.Fatalf("added torrent %s not listed (ContentLayout=%s)", fixture.name, layout)
				}
				contents, err := c.GetTorrentContents(ctx, fixture.hash, nil)
				if err != nil {
					t.Fatalf("GetTorrentContents (%s, ContentLayout=%s): %v", fixture.name, layout, err)
				}
				// the paths the layout gives: NoSubfolder strips the root folder of a multi-file torrent,
				// Subfolder adds one to a single-file torrent (named after the file, without its extension)
				var want []string
				for _, file := range meta.files {
					switch {
					case layout == ContentLayoutNoSubfolder && !isSingleFile:
						want = append(want, strings.TrimPrefix(file.path, meta.name+"/"))
					case layout == ContentLayoutSubfolder && isSingleFile:
						want = append(want, strings.TrimSuffix(meta.name, path.Ext(meta.name))+"/"+file.path)
					default:
						want = append(want, file.path)
					}
				}
				var got []string
				for _, content := range contents {
					got = append(got, content.Path)
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s, ContentLayout=%s: files %q, want %q", fixture.name, layout, got, want)
				}
				if err := c.DeleteTorrents(ctx, []string{fixture.hash}, true); err != nil {
					t.Fatalf("DeleteTorrents (%s, ContentLayout=%s): %v", fixture.name, layout, err)
				}
				if _, stillThere := waitTorrent(t, c, ctx, fixture.hash, nil, 0); stillThere {
					t.Fatalf("torrent %s still present after deletion (ContentLayout=%s)", fixture.name, layout)
				}
			}
		}
	})

	// ── partial failure: one new torrent and one duplicate in the same call ──
	t.Run("add_partial_failure_forced", func(t *testing.T) {
		// a magnet without tracker of a torrent nobody has (it never gets its metadata)
		_, magnetHash := generatedTorrentFile("qbtapi-magnet-partial-failure")
		fileHash := fixtureMultiFile.hash
		if _, present := waitTorrent(t, c, ctx, magnetHash, nil, 0); present {
			t.Fatalf("test magnet %s already present on the server (left by a previous run? use a disposable server)", magnetHash)
		}
		if _, present := waitTorrent(t, c, ctx, fileHash, nil, 0); present {
			t.Fatalf("test torrent %s already present on the server (left by a previous run? use a disposable server)", fileHash)
		}
		magnet, err := url.Parse("magnet:?xt=urn:btih:" + magnetHash + "&dn=qbtapi+magnet")
		if err != nil {
			t.Fatalf("parsing magnet link: %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{magnetHash, fileHash}, true) })
		// ForceStart (qBittorrent ≥ 5.1) starts the magnet ignoring the queue: it only looks for metadata
		if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &AddNewTorrentsOptions{ForceStart: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents (forced magnet): %v", err)
		}
		ti, ok := waitTorrent(t, c, ctx, magnetHash, func(ti TorrentInfo) bool { return ti.ForceStart == atLeast51 }, torrentStateTimeout)
		if !ok {
			t.Fatalf("ForceStart option: expected ForceStart=%v, got %+v", atLeast51, ti)
		}
		if err = c.StopTorrents(ctx, []string{magnetHash}); err != nil {
			t.Fatalf("StopTorrents (magnet): %v", err)
		}
		// duplicate magnet + new file in the same call
		result, err := c.AddNewTorrents(ctx, map[string][]byte{fixtureMultiFile.fileName(): fixtureMultiFile.data(t)}, []*url.URL{magnet}, &AddNewTorrentsOptions{Stopped: Bool(true)})
		if err != nil {
			t.Fatalf("AddNewTorrents (partial failure): expected no error, got %v", err)
		}
		if atLeast52 {
			if result.SuccessCount != 1 || result.FailureCount != 1 || result.PendingCount != 0 ||
				len(result.AddedTorrentIDs) != 1 || result.AddedTorrentIDs[0] != fileHash {
				t.Fatalf("AddNewTorrents (partial failure): unexpected result %+v", result)
			}
		} else if result.SuccessCount != 0 || result.FailureCount != 0 || result.AddedTorrentIDs != nil {
			t.Fatalf("AddNewTorrents (partial failure): expected a zero result before qBittorrent 5.2, got %+v", result)
		}
		t.Logf("partial failure result: %+v", result)
		if _, ok = waitTorrent(t, c, ctx, fileHash, nil, torrentStateTimeout); !ok {
			t.Fatal("new torrent of the partial failure call not found")
		}
		if err = c.DeleteTorrents(ctx, []string{magnetHash, fileHash}, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}
	})

	// ── add via an http URL (the fixture server; asynchronous on v5.2+: pending) ──
	t.Run("add_url_delete", func(t *testing.T) {
		name := "qbtapi-url-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		_, testHash := generatedTorrentFile(name)
		torrentURL, err := url.Parse(fixturesURL(t) + "/generated/" + name + ".torrent")
		if err != nil {
			t.Fatalf("parsing torrent URL: %v", err)
		}
		result, err := c.AddNewTorrents(ctx, nil, []*url.URL{torrentURL}, &AddNewTorrentsOptions{
			Stopped: Bool(true),
		})
		if err != nil {
			t.Fatalf("AddNewTorrents (URL): %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{testHash}, true) }) // no-op if already deleted
		// qBittorrent ≥ 5.2 fetches http(s) URLs asynchronously: the torrent is pending
		if atLeast52 && (result.PendingCount != 1 || result.SuccessCount != 0) {
			t.Errorf("AddNewTorrents (URL): expected 1 pending torrent, got %+v", result)
		}
		if ti, ok := waitTorrent(t, c, ctx, testHash, func(ti TorrentInfo) bool { return isTorrentStopped(ti.State) }, torrentStateTimeout); !ok {
			t.Fatalf("torrent added by URL (%s) not listed stopped (the server failed to download it?): %+v", torrentURL, ti)
		} else if ti.Name != name {
			t.Errorf("torrent added by URL: name %q, want %q", ti.Name, name)
		}
		if err := c.DeleteTorrents(ctx, []string{testHash}, true); err != nil {
			t.Fatalf("DeleteTorrents (URL): %v", err)
		}
		if _, stillThere := waitTorrent(t, c, ctx, testHash, nil, 0); stillThere {
			t.Fatal("URL torrent still present after deletion")
		}
	})

	// ── file names, invalid files and magnet forms ──────────
	t.Run("add_file_names_and_sources", func(t *testing.T) {
		suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
		var hashes []string
		files := map[string][]byte{}
		// T1 / B1: names the server splits on ";" (two of them collided, one torrent dropped); B5 / D-1: the
		// server ignores the names (no extension, an upper case one)
		for index, name := range []string{"show; part 1.torrent", "show; part 2.torrent", "UPPER.TORRENT", "no extension"} {
			data, hash := generatedTorrentFile("qbtapi-names-" + strconv.Itoa(index) + "-" + suffix)
			files[name] = data
			hashes = append(hashes, hash)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, hashes, true) })
		if _, err := c.AddNewTorrents(ctx, files, nil, &AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents (file names): %v", err)
		}
		for _, hash := range hashes {
			if _, ok := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !ok {
				t.Errorf("torrent %s of the files %q not added", hash, slices.Sorted(maps.Keys(files)))
			}
		}
		// B2 / D-3: a file that is not a torrent is refused before any request: the server would add the magnet
		// before answering a 415 for the file
		_, magnetHash := generatedTorrentFile("qbtapi-invalid-file-" + suffix)
		magnet, _ := url.Parse("magnet:?xt=urn:btih:" + magnetHash)
		hashes = append(hashes, magnetHash)
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{"garbage.torrent": []byte("this is not a torrent")}, []*url.URL{magnet},
			&AddNewTorrentsOptions{Stopped: Bool(true)}); err == nil || isHTTPStatus(err, http.StatusUnsupportedMediaType) {
			t.Errorf("AddNewTorrents with an invalid file: %v, want a local error", err)
		}
		time.Sleep(time.Second) // the magnet would be listed at once
		if _, added := waitTorrent(t, c, ctx, magnetHash, nil, 0); added {
			t.Error("the magnet sent with an invalid file was added")
		}
		// B3: the forms of the xt parameter libtorrent reads (a numbered and an upper case name)
		for index, form := range []string{"xt.1", "XT"} {
			_, hash := generatedTorrentFile("qbtapi-magnet-form-" + strconv.Itoa(index) + "-" + suffix)
			hashes = append(hashes, hash)
			formMagnet, err := url.Parse("magnet:?" + form + "=urn:btih:" + hash)
			if err != nil {
				t.Fatalf("parsing the magnet: %v", err)
			}
			if ids, err := MagnetURIInfoHashes(formMagnet); err != nil || ids.TorrentID() != hash {
				t.Errorf("MagnetURIInfoHashes(%s) = %+v, %v", formMagnet, ids, err)
			}
			if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{formMagnet}, &AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
				t.Errorf("AddNewTorrents (%s): %v", formMagnet, err)
			} else if _, ok := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !ok {
				t.Errorf("magnet %s not added", formMagnet)
			}
		}
		if err := c.DeleteTorrents(ctx, hashes, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}
	})

	// ── v2 and hybrid torrents: the ID rules (T2, D-2) ──────
	t.Run("hybrid_torrent_ids", func(t *testing.T) {
		build, err := c.GetBuildInfo(ctx)
		if err != nil {
			t.Fatalf("GetBuildInfo: %v", err)
		}
		libtorrent2 := !strings.HasPrefix(build.LibTorrent, "1.")
		suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
		hybrid, hybridHashes := generatedBitTorrentV2File("qbtapi-hybrid-"+suffix, true)
		v2Only, v2Hashes := generatedBitTorrentV2File("qbtapi-v2-"+suffix, false)
		if local, err := TorrentFileInfoHashes(hybrid); err != nil || local != hybridHashes {
			t.Fatalf("TorrentFileInfoHashes of the hybrid torrent: %+v, %v; want %+v", local, err, hybridHashes)
		}
		t.Cleanup(func() {
			_ = c.DeleteTorrents(ctx, []string{hybridHashes.V1, hybridHashes.TorrentID(), v2Hashes.TorrentID()}, true)
		})
		result, err := c.AddNewTorrents(ctx, map[string][]byte{"hybrid.torrent": hybrid}, nil, &AddNewTorrentsOptions{Stopped: Bool(true)})
		if err != nil {
			t.Fatalf("AddNewTorrents (hybrid): %v", err)
		}
		// libtorrent ≥ 2.0: the truncated v2 hash; libtorrent 1.2: the v1 hash, no v2 hash at all
		wantID, wantV2 := hybridHashes.TorrentID(), hybridHashes.V2
		if !libtorrent2 {
			wantID, wantV2 = hybridHashes.V1, ""
		}
		ti, ok := waitTorrent(t, c, ctx, wantID, nil, torrentStateTimeout)
		if !ok {
			t.Fatalf("hybrid torrent not listed under %s (libtorrent %s)", wantID, build.LibTorrent)
		}
		if ti.Hash != wantID || ti.InfoHashV1 != hybridHashes.V1 || ti.InfoHashV2 != wantV2 {
			t.Errorf("hybrid torrent on libtorrent %s: hash %s, v1 %q, v2 %q; want %s, %q, %q", build.LibTorrent, ti.Hash, ti.InfoHashV1, ti.InfoHashV2,
				wantID, hybridHashes.V1, wantV2)
		}
		if atLeast52 && !slices.Equal(result.AddedTorrentIDs, []string{wantID}) {
			t.Errorf("AddedTorrentIDs of the hybrid torrent: %q, want %q", result.AddedTorrentIDs, wantID)
		}
		// a v2-only torrent: refused by libtorrent 1.2 (a 415 after the local check)
		_, err = c.AddNewTorrents(ctx, map[string][]byte{"v2.torrent": v2Only}, nil, &AddNewTorrentsOptions{Stopped: Bool(true)})
		switch {
		case libtorrent2 && err != nil:
			t.Errorf("AddNewTorrents (v2 only, libtorrent %s): %v", build.LibTorrent, err)
		case libtorrent2:
			if ti, ok := waitTorrent(t, c, ctx, v2Hashes.TorrentID(), nil, torrentStateTimeout); !ok || ti.InfoHashV1 != "" || ti.InfoHashV2 != v2Hashes.V2 {
				t.Errorf("v2-only torrent not listed under %s with its v2 hash only: %+v", v2Hashes.TorrentID(), ti)
			}
		case !isHTTPStatus(err, http.StatusUnsupportedMediaType):
			t.Errorf("AddNewTorrents (v2 only, libtorrent %s): %v, want a 415 HTTPError", build.LibTorrent, err)
		}
		if err = c.DeleteTorrents(ctx, []string{wantID, v2Hashes.TorrentID()}, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}
	})

	// ── tags: removing none is refused, clearing removes them all (the tags stay defined) ──
	t.Run("tags_remove_and_clear", func(t *testing.T) {
		data, hash := generatedTorrentFile("qbtapi-tags-clear-" + strconv.FormatInt(time.Now().UnixNano(), 10))
		tags := []string{"qbtapi-clear-1", "qbtapi-clear-2"}
		t.Cleanup(func() {
			_ = c.DeleteTorrents(ctx, []string{hash}, true)
			_ = c.DeleteTags(ctx, tags)
		})
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{"tags.torrent": data}, nil, &AddNewTorrentsOptions{Stopped: Bool(true), Tags: tags}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		hasTags := func(want []string) func(TorrentInfo) bool {
			return func(ti TorrentInfo) bool { return slices.Equal(slices.Sorted(slices.Values(ti.Tags)), want) }
		}
		if ti, ok := waitTorrent(t, c, ctx, hash, hasTags(tags), torrentStateTimeout); !ok {
			t.Fatalf("torrent without its tags: %+v", ti)
		}
		// an empty list would remove every tag (the server reads it so): refused
		for _, none := range [][]string{nil, {}, {""}, {"", ""}} {
			if err := c.RemoveTorrentTags(ctx, []string{hash}, none); err == nil {
				t.Errorf("RemoveTorrentTags(%q): expected an error", none)
			}
		}
		// a blank tag is sent: the server trims it, removing the empty tag changes nothing
		if err := c.RemoveTorrentTags(ctx, []string{hash}, []string{" ", ""}); err != nil {
			t.Errorf("RemoveTorrentTags with a blank tag: %v", err)
		}
		time.Sleep(time.Second) // the tags removed asynchronously would be gone by now
		if ti, ok := waitTorrent(t, c, ctx, hash, hasTags(tags), 0); !ok {
			t.Errorf("tags removed by a refused RemoveTorrentTags or a blank tag: %+v", ti)
		}
		if err := c.RemoveTorrentTags(ctx, []string{hash}, tags[:1]); err != nil {
			t.Fatalf("RemoveTorrentTags: %v", err)
		}
		if ti, ok := waitTorrent(t, c, ctx, hash, hasTags(tags[1:]), torrentStateTimeout); !ok {
			t.Errorf("RemoveTorrentTags(%q): tags %q", tags[:1], ti.Tags)
		}
		if err := c.ClearTorrentTags(ctx, []string{hash}); err != nil {
			t.Fatalf("ClearTorrentTags: %v", err)
		}
		if ti, ok := waitTorrent(t, c, ctx, hash, hasTags(nil), torrentStateTimeout); !ok {
			t.Errorf("ClearTorrentTags: tags %q left", ti.Tags)
		}
		if defined, err := c.GetTags(ctx); err != nil || !slices.Contains(defined, tags[0]) || !slices.Contains(defined, tags[1]) {
			t.Errorf("tags no longer defined after ClearTorrentTags: %q (%v)", defined, err)
		}
	})

	// ── removing a tracker from every torrent: "*" (N4) ─────
	t.Run("remove_trackers_all_torrents", func(t *testing.T) {
		data, hash := generatedTorrentFile("qbtapi-trackers-all-" + strconv.FormatInt(time.Now().UnixNano(), 10))
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{hash}, true) })
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{"trackers.torrent": data}, nil, &AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		if _, ok := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !ok {
			t.Fatal("torrent not added")
		}
		const extra = "http://127.0.0.1:1/qbtapi-all-torrents/announce"
		if err := c.AddTorrentTrackers(ctx, []string{hash}, [][]string{{extra}}); err != nil {
			t.Fatalf("AddTorrentTrackers: %v", err)
		}
		hasTracker := func() bool {
			trackers, err := c.GetTorrentTrackers(ctx, hash)
			if err != nil {
				t.Fatalf("GetTorrentTrackers: %v", err)
			}
			return slices.ContainsFunc(trackers, func(tracker TorrentTracker) bool { return tracker.URL == extra })
		}
		for deadline := time.Now().Add(torrentStateTimeout); !hasTracker(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("tracker not added")
			}
		}
		err := c.RemoveTorrentTrackers(ctx, []string{AllTorrents}, []string{extra})
		if !atLeast51 {
			if !isHTTPStatus(err, http.StatusNotFound) {
				t.Errorf("RemoveTorrentTrackers(AllTorrents) on qBittorrent 5.0: %v, want a 404 HTTPError", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("RemoveTorrentTrackers(AllTorrents): %v", err)
		}
		for deadline := time.Now().Add(torrentStateTimeout); hasTracker(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("RemoveTorrentTrackers(AllTorrents): the tracker is still there")
			}
		}
	})

	// ── torrent list order: sort key, reversed ──────────────
	t.Run("list_reverse_sort", func(t *testing.T) {
		suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
		var hashes, names []string
		files := map[string][]byte{}
		for _, prefix := range []string{"qbtapi-sort-a-", "qbtapi-sort-b-", "qbtapi-sort-c-"} {
			data, hash := generatedTorrentFile(prefix + suffix)
			files[prefix+".torrent"] = data
			hashes, names = append(hashes, hash), append(names, prefix+suffix)
		}
		if _, err := c.AddNewTorrents(ctx, files, nil, &AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, hashes, true) })
		for _, hash := range hashes {
			if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
				t.Fatalf("torrent %s not listed", hash)
			}
		}
		listNames := func(filters TorrentListFilters) (listed []string) {
			t.Helper()
			filters.Hashes = hashes
			list, err := c.GetTorrentList(ctx, &filters)
			if err != nil {
				t.Fatalf("GetTorrentList(%+v): %v", filters, err)
			}
			for _, ti := range list {
				listed = append(listed, ti.Name)
			}
			return
		}
		reversed := slices.Clone(names)
		slices.Reverse(reversed)
		for label, tc := range map[string]struct {
			filters TorrentListFilters
			want    []string
		}{
			"by name":                    {TorrentListFilters{Sort: TorrentSortKeyName.Ptr()}, names},
			"by name, reversed":          {TorrentListFilters{Sort: TorrentSortKeyName.Ptr(), ReverseSort: Bool(true)}, reversed},
			"by name, not reversed":      {TorrentListFilters{Sort: TorrentSortKeyName.Ptr(), ReverseSort: Bool(false)}, names},
			"by name, reversed, limit 2": {TorrentListFilters{Sort: TorrentSortKeyName.Ptr(), ReverseSort: Bool(true), Limit: Int(2)}, reversed[:2]},
			"by name, offset 1":          {TorrentListFilters{Sort: TorrentSortKeyName.Ptr(), Offset: Int(1)}, names[1:]},
			"by name, offset -1":         {TorrentListFilters{Sort: TorrentSortKeyName.Ptr(), Offset: Int(-1)}, names[2:]},
		} {
			if got := listNames(tc.filters); !slices.Equal(got, tc.want) {
				t.Errorf("GetTorrentList %s: %q, want %q", label, got, tc.want)
			}
		}
	})

	// ── Rename option of the add, then file and folder renames (asynchronous: polled) ──
	t.Run("renames", func(t *testing.T) {
		hash := fixtureMultiFile.hash
		if _, present := waitTorrent(t, c, ctx, hash, nil, 0); present {
			t.Fatalf("fixture %s already present on the server (left by a previous run? use a disposable server)", fixtureMultiFile.name)
		}
		const newName = "qbtapi renamed on add"
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{fixtureMultiFile.fileName(): fixtureMultiFile.data(t)}, nil, &AddNewTorrentsOptions{
			Stopped: Bool(true), Rename: String(newName),
		}); err != nil {
			t.Fatalf("AddNewTorrents (Rename): %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{hash}, true) })
		if ti, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found || ti.Name != newName {
			t.Fatalf("Rename option: got %+v, want the name %q", ti, newName)
		}
		// waitFiles polls the file list until it is want (path -> size)
		waitFiles := func(label string, want map[string]int) {
			t.Helper()
			var got map[string]TorrentContent
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
				got = fileContents(t, c, ctx, hash)
				same := len(got) == len(want)
				for name, size := range want {
					same = same && got[name].Size.Bytes() == float64(size)
				}
				if same {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: files %v, want %v", label, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
				}
			}
		}
		files := map[string]int{}
		for _, file := range fixtureMultiFile.metainfo(t).files {
			files[file.path] = file.size
		}
		waitFiles("before the renames", files)
		root := fixtureMultiFile.name
		rename := func(from, to string) {
			files[to] = files[from]
			delete(files, from)
		}
		if err := c.RenameTorrentFile(ctx, hash, root+"/a.txt", root+"/a renamed.txt"); err != nil {
			t.Fatalf("RenameTorrentFile: %v", err)
		}
		rename(root+"/a.txt", root+"/a renamed.txt")
		waitFiles("RenameTorrentFile", files)
		if err := c.RenameTorrentFolder(ctx, hash, root+"/sub", root+"/sub renamed"); err != nil {
			t.Fatalf("RenameTorrentFolder: %v", err)
		}
		rename(root+"/sub/c.bin", root+"/sub renamed/c.bin")
		rename(root+"/sub/d.bin", root+"/sub renamed/d.bin")
		waitFiles("RenameTorrentFolder", files)
		// unknown sources and existing targets are refused
		if err := c.RenameTorrentFile(ctx, hash, root+"/a.txt", root+"/x.txt"); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("RenameTorrentFile of a renamed file: expected a 409 HTTPError, got %v", err)
		}
		if err := c.RenameTorrentFile(ctx, hash, root+"/b.txt", root+"/a renamed.txt"); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("RenameTorrentFile onto an existing file: expected a 409 HTTPError, got %v", err)
		}
		if err := c.RenameTorrentFolder(ctx, hash, root+"/sub", root+"/y"); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("RenameTorrentFolder of a renamed folder: expected a 409 HTTPError, got %v", err)
		}
		waitFiles("after the refused renames", files)
	})

	// ── stop condition of a magnet: stopped once its metadata is received from the seeder ──
	t.Run("add_magnet_stop_condition", func(t *testing.T) {
		requireSeeder(t)
		hash := fixtureSeeded.hash
		if _, present := waitTorrent(t, c, ctx, hash, nil, 0); present {
			t.Fatalf("fixture %s already present on the server (left by a previous run? use a disposable server)", fixtureSeeded.name)
		}
		if _, err := c.AddNewTorrents(ctx, nil, []*url.URL{fixtureSeeded.magnet()}, &AddNewTorrentsOptions{
			StopCondition: StopConditionMetadataReceived.Ptr(), SavePath: String(serverScratchDir), UseDownloadPath: Bool(false),
		}); err != nil {
			t.Fatalf("AddNewTorrents (magnet, stop condition): %v", err)
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{hash}, true) })
		ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool { return ti.HasMetadata && isTorrentStopped(ti.State) }, 60*time.Second)
		if !ok {
			t.Fatalf("magnet with StopCondition=MetadataReceived not stopped with its metadata: %+v", ti)
		}
		if ti.Name != fixtureSeeded.name || ti.Progress != 0 || ti.TotalSize.Bytes() != float64(fixtureSeeded.metainfo(t).totalSize()) {
			t.Errorf("stopped at its metadata: name %q, progress %v, size %v", ti.Name, ti.Progress, ti.TotalSize)
		}
		if err := c.DeleteTorrents(ctx, []string{hash}, true); err != nil {
			t.Fatalf("DeleteTorrents: %v", err)
		}
	})

	// ── the content of a deleted torrent: kept (deleteFiles false) or removed from the disk (true) ──
	t.Run("delete_files_on_disk", func(t *testing.T) {
		requireSeeder(t)
		hash := fixtureSeeded.hash
		if _, present := waitTorrent(t, c, ctx, hash, nil, 0); present {
			t.Fatalf("fixture %s already present on the server (left by a previous run? use a disposable server)", fixtureSeeded.name)
		}
		// the server removes the root folder of the content with it (the API can not remove the save path folder)
		savePath := serverScratchDir
		folder := savePath + "/" + fixtureSeeded.name
		wantFiles := []string{folder + "/01.txt", folder + "/02.txt", folder + "/05.bin"} // the files of the root folder
		add := func(label string) {
			t.Helper()
			if _, err := c.AddNewTorrents(ctx, map[string][]byte{fixtureSeeded.fileName(): fixtureSeeded.data(t)}, nil, &AddNewTorrentsOptions{
				SavePath: String(savePath), UseDownloadPath: Bool(false),
			}); err != nil {
				t.Fatalf("AddNewTorrents (%s): %v", label, err)
			}
			if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool { return ti.Progress == 1 && !isTorrentChecking(ti.State) }, 60*time.Second); !ok {
				t.Fatalf("%s: torrent not complete (downloaded from the seeder): %+v", label, ti)
			}
			if got := filesOnDisk(t, c, ctx, folder); !slices.Equal(got, wantFiles) {
				t.Fatalf("%s: files on disk %v, want %v", label, got, wantFiles)
			}
		}
		t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{hash}, true) })
		add("download")
		if err := c.DeleteTorrents(ctx, []string{hash}, false); err != nil {
			t.Fatalf("DeleteTorrents (keep the files): %v", err)
		}
		if !waitTorrentGone(t, c, ctx, hash, 10*time.Second) {
			t.Fatal("torrent still listed after DeleteTorrents (keep the files)")
		}
		time.Sleep(2 * time.Second) // the server removes the content asynchronously: give it the time to do it wrongly
		if got := filesOnDisk(t, c, ctx, folder); !slices.Equal(got, wantFiles) {
			t.Fatalf("DeleteTorrents(deleteFiles=false): files on disk %v, want %v", got, wantFiles)
		}
		add("again, from the files on disk")
		if err := c.DeleteTorrents(ctx, []string{hash}, true); err != nil {
			t.Fatalf("DeleteTorrents (with the files): %v", err)
		}
		for deadline := time.Now().Add(10 * time.Second); len(filesOnDisk(t, c, ctx, folder)) > 0; time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("DeleteTorrents(deleteFiles=true): files left on disk %v", filesOnDisk(t, c, ctx, folder))
			}
		}
	})

	// ── queue positions and recheck, read back (E7) ────────
	t.Run("queue_and_recheck", func(t *testing.T) {
		stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
		// the queue positions need the torrent queueing (enabled by default)
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil || prefs.QueueingEnabled == nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if !*prefs.QueueingEnabled {
			if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{QueueingEnabled: Bool(true)}); err != nil {
				t.Fatalf("enabling the queueing: %v", err)
			}
			defer func() {
				if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{QueueingEnabled: Bool(false)}); err != nil {
					t.Errorf("restoring the queueing: %v", err)
				}
			}()
		}
		// three incomplete torrents (stopped ones keep a queue position): moves of the last one
		var hashes []string
		defer func() { _ = c.DeleteTorrents(ctx, hashes, true) }()
		for _, name := range []string{"a", "b", "c"} {
			data, hash := generatedTorrentFile("qbtapi-queue-" + name + "-" + stamp)
			if _, err := c.AddNewTorrents(ctx, map[string][]byte{name + ".torrent": data}, nil, &AddNewTorrentsOptions{
				Stopped: Bool(true), SavePath: String(serverScratchDir),
			}); err != nil {
				t.Fatalf("AddNewTorrents (%s): %v", name, err)
			}
			hashes = append(hashes, hash)
		}
		positions := func() map[string]int {
			t.Helper()
			list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: hashes})
			if err != nil {
				t.Fatalf("GetTorrentList: %v", err)
			}
			listed := make(map[string]int, len(list))
			for _, ti := range list {
				listed[ti.Hash] = ti.Priority
			}
			return listed
		}
		// waitPositions polls the positions (the server applies the moves asynchronously) until accept holds
		waitPositions := func(label string, accept func(map[string]int) bool) map[string]int {
			t.Helper()
			for deadline := time.Now().Add(torrentStateTimeout); ; time.Sleep(200 * time.Millisecond) {
				if current := positions(); accept(current) {
					return current
				} else if time.Now().After(deadline) {
					t.Fatalf("%s: queue positions %v", label, current)
				}
			}
		}
		first, second, last := hashes[0], hashes[1], hashes[2]
		start := waitPositions("added", func(p map[string]int) bool { return len(p) == 3 && p[first] > 0 && p[second] > 0 && p[last] > 0 })
		if err := c.TopTorrentPriority(ctx, []string{last}); err != nil {
			t.Fatalf("TopTorrentPriority: %v", err)
		}
		waitPositions("TopTorrentPriority", func(p map[string]int) bool { return p[last] == 1 && p[first] > 1 && p[second] > 1 })
		if err := c.BottomTorrentPriority(ctx, []string{last}); err != nil {
			t.Fatalf("BottomTorrentPriority: %v", err)
		}
		bottom := waitPositions("BottomTorrentPriority", func(p map[string]int) bool {
			return p[last] >= start[last] && p[last] > p[first] && p[last] > p[second]
		})
		if err := c.IncreaseTorrentPriority(ctx, []string{last}); err != nil {
			t.Fatalf("IncreaseTorrentPriority: %v", err)
		}
		waitPositions("IncreaseTorrentPriority", func(p map[string]int) bool { return p[last] == bottom[last]-1 })
		if err := c.DecreaseTorrentPriority(ctx, []string{last}); err != nil {
			t.Fatalf("DecreaseTorrentPriority: %v", err)
		}
		waitPositions("DecreaseTorrentPriority", func(p map[string]int) bool { return p[last] == bottom[last] })
		// a torrent added in seed mode without its files is in error (missingFiles) until a recheck finds out
		// that it has nothing
		data, rechecked := generatedTorrentFile("qbtapi-recheck-" + stamp)
		hashes = append(hashes, rechecked)
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{"recheck.torrent": data}, nil, &AddNewTorrentsOptions{
			Stopped: Bool(true), SkipChecking: Bool(true), SavePath: String(serverScratchDir),
		}); err != nil {
			t.Fatalf("AddNewTorrents (seed mode): %v", err)
		}
		if ti, ok := waitTorrent(t, c, ctx, rechecked, func(ti TorrentInfo) bool { return ti.State == TorrentStateMissingFiles }, torrentStateTimeout); !ok {
			t.Fatalf("torrent added in seed mode without files: %+v, want missingFiles", ti)
		}
		if err := c.RecheckTorrents(ctx, []string{rechecked}); err != nil {
			t.Fatalf("RecheckTorrents: %v", err)
		}
		if ti, ok := waitTorrent(t, c, ctx, rechecked, func(ti TorrentInfo) bool {
			return ti.State != TorrentStateMissingFiles && !isTorrentChecking(ti.State) && ti.Progress == 0
		}, torrentStateTimeout); !ok {
			t.Errorf("RecheckTorrents: %+v, want checked (no file: no progress, no missingFiles error)", ti)
		}
	})

	// ── names with "+" (read endpoints are POST: qBittorrent ≤ 5.3.0 turns the "+" of a query into spaces) ──
	t.Run("plus_in_filters", func(t *testing.T) {
		data, hash := generatedTorrentFile("qbtapi-plus-" + strconv.FormatInt(time.Now().UnixNano(), 10))
		const category, tag = "qbtapi c++", "qbtapi t+u"
		if _, err := c.AddNewTorrents(ctx, map[string][]byte{"plus.torrent": data}, nil, &AddNewTorrentsOptions{
			Stopped: Bool(true), SavePath: String("/downloads"), Tags: []string{tag},
		}); err != nil {
			t.Fatalf("AddNewTorrents: %v", err)
		}
		defer func() {
			_ = c.DeleteTorrents(ctx, []string{hash}, true)
			_ = c.DeleteCategories(ctx, []string{category})
			_ = c.DeleteTags(ctx, []string{tag})
		}()
		if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
			t.Fatal("generated torrent not listed")
		}
		if err := c.CreateCategory(ctx, category, nil); err != nil {
			t.Fatalf("CreateCategory: %v", err)
		}
		if err := c.SetTorrentCategory(ctx, []string{hash}, category); err != nil {
			t.Fatalf("SetTorrentCategory: %v", err)
		}
		for label, filters := range map[string]TorrentListFilters{"category": {Category: String(category)}, "tag": {Tag: String(tag)}} {
			list, err := c.GetTorrentList(ctx, &filters)
			if err != nil || len(list) != 1 || list[0].Hash != hash {
				t.Errorf("GetTorrentList by %s with a +: %d torrents (%v)", label, len(list), err)
			}
		}
		// a hash filter without any hash matches no torrent (the server would list them all), e.g. the empty
		// InfoHashV2 of a v1 torrent (the server splits the list on "|" and skips the empty parts)
		listed, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{hash}})
		if err != nil || len(listed) != 1 || listed[0].InfoHashV2 != "" {
			t.Fatalf("GetTorrentList (v1 torrent): %v (%v)", listed, err)
		}
		for _, hashes := range [][]string{{}, {listed[0].InfoHashV2}, {"", "|"}} {
			if list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: hashes}); err != nil || list == nil || len(list) != 0 {
				t.Errorf("GetTorrentList with the hash filter %q: %d torrents (%v)", hashes, len(list), err)
			}
		}
	})

	// ── tracker URLs the server decodes once more, as announced to a tracker (QBT_TEST_TRACKER) ──
	t.Run("escaped_tracker_urls_announced", func(t *testing.T) {
		testEscapedTrackerURLsAnnounced(t, c, ctx, atLeast52)
	})

	// ── metadata, adding from metadata, running torrent endpoints (qBittorrent ≥ 5.2) ──
	t.Run("metadata_and_file_download", func(t *testing.T) {
		if !atLeast52 {
			skipVersionGate(t, "the metadata endpoints need qBittorrent ≥ 5.2 (their 404 is checked by add_file_inspect_delete)")
		}
		testTorrentMetadataScenario(t, c, ctx, atLeast53)
	})
}

// validateTorrentInfo checks that key fields on a TorrentInfo entry were actually
// unmarshaled (non-zero). A silent json tag typo would leave these empty.
func validateTorrentInfo(t *testing.T, ti TorrentInfo, label string) {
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
	if props.AddedOn.IsZero() {
		t.Fatalf("%s: AddedOn is zero", label)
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
	getTorrent := func(label string) TorrentInfo {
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
		list, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{hash}, Private: Bool(private)})
		if err != nil {
			t.Fatalf("GetTorrentList (private=%v): %v", private, err)
		}
		if found := len(list) == 1; found == private { // the test torrent is public
			t.Fatalf("GetTorrentList (private=%v): got %d torrents", private, len(list))
		}
	}
	withDetails, err := c.GetTorrentList(ctx, &TorrentListFilters{Hashes: []string{hash}, IncludeFiles: Bool(true), IncludeTrackers: Bool(true)})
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
		t.Error("TorrentInfo without files should not encode a files key")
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
	setPaths := func(label string, set func() error, accept func(ti TorrentInfo) bool) {
		t.Helper()
		if err := set(); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool { return accept(ti) && ti.State != TorrentStateMoving }, torrentStateTimeout); !ok {
			t.Fatalf("%s not reflected: save path %q, download path %q, root path %q", label, ti.SavePath, ti.DownloadPath, ti.RootPath)
		}
	}
	target := otherFolder(path.Dir(getTorrent("storage").RootPath))
	setPaths("SetTorrentSavePath", func() error { return c.SetTorrentSavePath(ctx, []string{hash}, target) },
		func(ti TorrentInfo) bool { return ti.SavePath == target && !ti.AutoTMM })
	setPaths("SetTorrentDownloadPath (empty)", func() error { return c.SetTorrentDownloadPath(ctx, []string{hash}, "") },
		func(ti TorrentInfo) bool { return ti.DownloadPath == target })
	setPaths("SetTorrentDownloadPath", func() error { return c.SetTorrentDownloadPath(ctx, []string{hash}, otherFolder(target)) },
		func(ti TorrentInfo) bool { return ti.DownloadPath == otherFolder(target) })
	setPaths("SetTorrentSavePath (back)", func() error { return c.SetTorrentSavePath(ctx, []string{hash}, defaultSavePath) },
		func(ti TorrentInfo) bool { return ti.SavePath == defaultSavePath })
	// a torrent managed by Automatic Torrent Management is left untouched (unlike SetTorrentLocation)
	if err := c.SetTorrentCategory(ctx, []string{hash}, atmCategory); err != nil {
		t.Fatalf("SetTorrentCategory (auto TMM): %v", err)
	}
	if err := c.SetTorrentAutoManagement(ctx, []string{hash}, true); err != nil {
		t.Fatalf("SetTorrentAutoManagement: %v", err)
	}
	if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool { return ti.AutoTMM && ti.SavePath == serverScratchDir }, torrentStateTimeout); !ok {
		t.Fatalf("auto TMM in category %s: %+v", atmCategory, ti)
	}
	if err := c.SetTorrentSavePath(ctx, []string{hash}, defaultSavePath); err != nil {
		t.Fatalf("SetTorrentSavePath (auto TMM): %v", err)
	}
	time.Sleep(time.Second)
	if ti := getTorrent("after save path with auto TMM"); ti.SavePath != serverScratchDir {
		t.Fatalf("SetTorrentSavePath should ignore a torrent managed by Automatic Torrent Management, got %q", ti.SavePath)
	}
	if err := c.SetTorrentAutoManagement(ctx, []string{hash}, false); err != nil {
		t.Fatalf("SetTorrentAutoManagement (reset): %v", err)
	}
	if err := c.SetTorrentCategory(ctx, []string{hash}, ""); err != nil {
		t.Fatalf("SetTorrentCategory (reset): %v", err)
	}
	if err := c.SetTorrentSavePath(ctx, []string{hash}, defaultSavePath); err != nil {
		t.Fatalf("SetTorrentSavePath (after auto TMM): %v", err)
	}
	if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool { return ti.SavePath == defaultSavePath && !ti.AutoTMM }, torrentStateTimeout); !ok {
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
	// expectWebSeeds waits for the web seeds of the torrent to become want (the server changes them
	// asynchronously) and fails the test otherwise
	expectWebSeeds := func(label string, want []string) {
		t.Helper()
		want = slices.Sorted(slices.Values(want))
		got := webSeedsOf(label)
		for deadline := time.Now().Add(5 * time.Second); !slices.Equal(got, want) && time.Now().Before(deadline); got = webSeedsOf(label) {
			time.Sleep(200 * time.Millisecond)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s not reflected: %v, want %v", label, got, want)
		}
	}
	origSeeds := webSeedsOf("before")
	seedA, seedB, seedC := mustParse("http://127.0.0.1:1/qbtapi_a"), mustParse("ftp://127.0.0.1/qbtapi_b"), mustParse("https://127.0.0.1:2/qbtapi_c")
	err = c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seedA, seedB})
	if atLeast51 {
		if err != nil {
			t.Fatalf("AddTorrentWebSeeds: %v", err)
		}
		expectWebSeeds("AddTorrentWebSeeds", append(slices.Clone(origSeeds), seedA.String(), seedB.String()))
		if err = c.EditTorrentWebSeed(ctx, hash, seedA, seedC); err != nil {
			t.Fatalf("EditTorrentWebSeed: %v", err)
		}
		expectWebSeeds("EditTorrentWebSeed", append(slices.Clone(origSeeds), seedB.String(), seedC.String()))
		if err = c.EditTorrentWebSeed(ctx, hash, seedA, seedC); !isHTTPStatus(err, http.StatusConflict) {
			t.Fatalf("EditTorrentWebSeed (unknown original URL): expected a 409 HTTPError, got %v", err)
		}
		if err = c.RemoveTorrentWebSeeds(ctx, hash, []*url.URL{seedB, seedC}); err != nil {
			t.Fatalf("RemoveTorrentWebSeeds: %v", err)
		}
		expectWebSeeds("RemoveTorrentWebSeeds", origSeeds)
		// URLs with percent-escapes and non ASCII characters (the server decodes them a second time): added,
		// edited and removed as given
		seedD, seedE, seedF := mustParse("http://127.0.0.1:1/qbtapi%20d/a%2Bb"), mustParse("http://127.0.0.1:1/qbtapi_café€?q=a%26b"),
			mustParse("http://127.0.0.1:1/qbtapi_x%2Fy+z%2B")
		if err = c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seedD, seedE}); err != nil {
			t.Fatalf("AddTorrentWebSeeds (escaped URLs): %v", err)
		}
		expectWebSeeds("AddTorrentWebSeeds (escaped URLs)", append(slices.Clone(origSeeds), seedD.String(), seedE.String()))
		if err = c.EditTorrentWebSeed(ctx, hash, seedD, seedF); err != nil {
			t.Fatalf("EditTorrentWebSeed (escaped URLs): %v", err)
		}
		expectWebSeeds("EditTorrentWebSeed (escaped URLs)", append(slices.Clone(origSeeds), seedE.String(), seedF.String()))
		if err = c.RemoveTorrentWebSeeds(ctx, hash, []*url.URL{seedE, seedF}); err != nil {
			t.Fatalf("RemoveTorrentWebSeeds (escaped URLs): %v", err)
		}
		expectWebSeeds("RemoveTorrentWebSeeds (escaped URLs)", origSeeds)
		// B1 (round 9): URLs url.URL.String writes otherwise once their path holds a non ASCII character ("(" as
		// %28, "!" as %21, "*" as %2A) are sent as written: the server compares QUrl values. Web seeds added as
		// written (here as the WebUI sends them) are found (not added twice, removed: gone from libtorrent too, the
		// next change of the web seeds rereads them from it), and so are the web seeds of a .torrent file
		typed := []string{"http://127.0.0.1:1/qbtapi_Amélie(2001)/", "http://127.0.0.1:1/qbtapi_Misérables!*/"}
		written, asWebUI := make([]*url.URL, len(typed)), make([]string, len(typed))
		for index, seed := range typed {
			written[index], asWebUI[index] = mustParse(seed), escapeURLForDoubleDecoding(seed)
		}
		req, err := c.requestBuild(ctx, "POST", torrentsAPIName, "addWebSeeds", map[string]string{"hash": hash, "urls": strings.Join(asWebUI, "|")}, nil)
		if err != nil {
			t.Fatalf("building addWebSeeds: %v", err)
		}
		if err = c.requestExecute(req, nil, true); err != nil {
			t.Fatalf("addWebSeeds (as the WebUI sends them): %v", err)
		}
		expectWebSeeds("addWebSeeds (as the WebUI sends them)", append(slices.Clone(origSeeds), "http://127.0.0.1:1/qbtapi_Am%C3%A9lie(2001)/",
			"http://127.0.0.1:1/qbtapi_Mis%C3%A9rables!*/"))
		if err = c.AddTorrentWebSeeds(ctx, hash, written); err != nil {
			t.Fatalf("AddTorrentWebSeeds (web seeds as written): %v", err)
		}
		time.Sleep(500 * time.Millisecond) // the server changes them asynchronously
		expectWebSeeds("AddTorrentWebSeeds (web seeds as written, already there)", append(slices.Clone(origSeeds), "http://127.0.0.1:1/qbtapi_Am%C3%A9lie(2001)/",
			"http://127.0.0.1:1/qbtapi_Mis%C3%A9rables!*/"))
		if err = c.RemoveTorrentWebSeeds(ctx, hash, written); err != nil {
			t.Fatalf("RemoveTorrentWebSeeds (web seeds as written): %v", err)
		}
		expectWebSeeds("RemoveTorrentWebSeeds (web seeds as written)", origSeeds)
		if err = c.AddTorrentWebSeeds(ctx, hash, []*url.URL{seedA}); err != nil {
			t.Fatalf("AddTorrentWebSeeds: %v", err)
		}
		expectWebSeeds("AddTorrentWebSeeds (after removing the web seeds as written)", append(slices.Clone(origSeeds), seedA.String()))
		if err = c.RemoveTorrentWebSeeds(ctx, hash, []*url.URL{seedA}); err != nil {
			t.Fatalf("RemoveTorrentWebSeeds: %v", err)
		}
		expectWebSeeds("RemoveTorrentWebSeeds", origSeeds)
		// the web seed of a .torrent file, given as written: not added twice
		info := fmt.Sprintf("d6:lengthi16e4:name%d:%s12:piece lengthi16384e6:pieces20:%se", len("qbtapi_written_seed"), "qbtapi_written_seed", strings.Repeat("w", 20))
		infoSum := sha1.Sum([]byte(info))
		fileHash := hex.EncodeToString(infoSum[:])
		fileSeed := typed[0]
		if _, err = c.AddNewTorrents(ctx, map[string][]byte{"written_seed.torrent": []byte(fmt.Sprintf("d4:info%s8:url-listl%d:%see", info, len(fileSeed), fileSeed))}, nil,
			&AddNewTorrentsOptions{Stopped: Bool(true)}); err != nil {
			t.Fatalf("AddNewTorrents (a web seed in the .torrent file): %v", err)
		}
		defer func() { _ = c.DeleteTorrents(ctx, []string{fileHash}, true) }()
		fileSeeds := func(label string) (count int) {
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(200 * time.Millisecond) {
				seeds, err := c.GetTorrentWebSeeds(ctx, fileHash)
				if err == nil && len(seeds) > 0 || time.Now().After(deadline) {
					if err != nil {
						t.Fatalf("GetTorrentWebSeeds (%s): %v", label, err)
					}
					return len(seeds)
				}
			}
		}
		if count := fileSeeds("torrent added"); count != 1 {
			t.Fatalf("web seeds of the .torrent file: %d, want 1", count)
		}
		if err = c.AddTorrentWebSeeds(ctx, fileHash, written[:1]); err != nil {
			t.Fatalf("AddTorrentWebSeeds (the web seed of the .torrent file, as written): %v", err)
		}
		time.Sleep(time.Second) // the server changes them asynchronously
		if count := fileSeeds("AddTorrentWebSeeds"); count != 1 {
			t.Errorf("AddTorrentWebSeeds (the web seed of the .torrent file, as written): %d web seeds, want 1 (not added twice)", count)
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
	content, err := c.DownloadTorrentContentFile(ctx, hash, 0)
	if content != nil {
		content.Close()
	}
	switch {
	case atLeast53 && !isHTTPStatus(err, http.StatusConflict):
		t.Fatalf("DownloadTorrentContentFile (incomplete file): expected a 409 HTTPError, got %v", err)
	case !atLeast53:
		expectMissing("DownloadTorrentContentFile", err)
	}

	// metadata endpoints (qBittorrent ≥ 5.2, see the metadata scenario)
	if !atLeast52 {
		_, err = c.FetchTorrentMetadata(ctx, "magnet:?xt=urn:btih:"+hash, "")
		expectMissing("FetchTorrentMetadata", err)
		parsed, _ := generatedTorrentFile("qbtapi-parse-missing") // a valid file: the library checks it before sending
		_, err = c.ParseTorrentMetadata(ctx, map[string][]byte{"test.torrent": parsed})
		expectMissing("ParseTorrentMetadata", err)
		_, err = c.SaveTorrentMetadata(ctx, hash)
		expectMissing("SaveTorrentMetadata", err)
	}
}

// testTorrentMetadataScenario parses, saves and fetches the metadata of the fixture torrents, adds the seeded one
// from that metadata (file priorities, SSL parameters), then downloads its first files from the seeder of the
// setup to exercise the endpoints of a running torrent (qBittorrent ≥ 5.2; file download ≥ 5.3).
func testTorrentMetadataScenario(t *testing.T, c *Client, ctx context.Context, atLeast53 bool) {
	requireSeeder(t)
	hash := fixtureSeeded.hash
	if _, present := waitTorrent(t, c, ctx, hash, nil, 0); present {
		t.Fatalf("test torrent %s already present on the server (left by a previous run? use a disposable server)", hash)
	}
	data := fixtureSeeded.data(t)
	t.Cleanup(func() { _ = c.DeleteTorrents(ctx, []string{hash}, true) }) // no-op if already deleted

	// parse: the server reads from the fixture .torrent files what the tests decode from them
	checkMetadata := func(label string, meta TorrentMetadata, fixture fixtureTorrent) {
		t.Helper()
		want := fixture.metainfo(t)
		if meta.Hash != fixture.hash || meta.InfoHashV1 != fixture.hash || meta.InfoHashV2 != "" || meta.Info == nil {
			t.Fatalf("%s: unexpected metadata %+v (want the fixture %s)", label, meta, fixture.name)
		}
		info := meta.Info
		if info.Name != want.name || info.PieceSize.Bytes() != float64(want.pieceLength) || info.PiecesNum != len(want.pieces) ||
			info.TotalSize.Bytes() != float64(want.totalSize()) || info.Private != want.private || len(info.Files) != len(want.files) {
			t.Errorf("%s: info %+v, the fixture has %+v", label, *info, want)
		}
		for i, file := range info.Files {
			if i < len(want.files) && (file.Path != want.files[i].path || file.Size.Bytes() != float64(want.files[i].size) || file.Priority != nil) {
				t.Errorf("%s: file %d %+v, the fixture has %+v", label, i, file, want.files[i])
			}
		}
		var trackers []TorrentMetadataTracker
		for tier, urls := range want.trackers {
			for _, trackerURL := range urls {
				trackers = append(trackers, TorrentMetadataTracker{URL: trackerURL, Tier: tier})
			}
		}
		var webSeeds []string
		for _, webSeed := range meta.WebSeeds {
			webSeeds = append(webSeeds, webSeed.String())
		}
		if !slices.Equal(meta.Trackers, trackers) || !slices.Equal(webSeeds, want.webSeeds) {
			t.Errorf("%s: trackers %+v and web seeds %q, the fixture has %+v and %q", label, meta.Trackers, webSeeds, trackers, want.webSeeds)
		}
		if !meta.CreationDate.Equal(time.Unix(want.creationDate, 0)) || meta.CreatedBy != want.createdBy || meta.Comment != want.comment {
			t.Errorf("%s: created %v by %q, comment %q; the fixture has %v, %q, %q", label, meta.CreationDate, meta.CreatedBy, meta.Comment,
				time.Unix(want.creationDate, 0), want.createdBy, want.comment)
		}
	}
	parsed, err := c.ParseTorrentMetadata(ctx, map[string][]byte{fixtureSeeded.fileName(): data, fixtureMultiFile.fileName(): fixtureMultiFile.data(t)})
	if err != nil {
		t.Fatalf("ParseTorrentMetadata: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("ParseTorrentMetadata: %d results, want 2", len(parsed))
	}
	var meta TorrentMetadata
	for _, metadata := range parsed {
		switch metadata.Hash {
		case fixtureSeeded.hash:
			meta = metadata
			checkMetadata("ParseTorrentMetadata", metadata, fixtureSeeded)
		default:
			checkMetadata("ParseTorrentMetadata", metadata, fixtureMultiFile)
		}
	}
	if meta.Info == nil {
		t.Fatalf("ParseTorrentMetadata: no metadata of %s in %+v", hash, parsed)
	}
	if magnet := meta.MagnetURI(); magnet == nil || magnet.String() != "magnet:?xt=urn:btih:"+hash+"&dn="+fixtureSeeded.name {
		t.Errorf("MagnetURI: %v", magnet)
	}

	// save: the .torrent file rebuilt from the metadata the server holds
	saved, err := c.SaveTorrentMetadata(ctx, hash)
	if err != nil {
		t.Fatalf("SaveTorrentMetadata: %v", err)
	}
	if savedHash := bencodeInfoHash(t, saved); savedHash != hash {
		t.Fatalf("SaveTorrentMetadata: info hash %s, want %s", savedHash, hash)
	}

	// excluded file names (qBittorrent ≥ 5.3): the parsed files carry the priority the filter gives them
	if atLeast53 {
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		restore := ApplicationPreferences{ExcludedFileNamesEnabled: prefs.ExcludedFileNamesEnabled, ExcludedFileNames: prefs.ExcludedFileNames}
		t.Cleanup(func() { _ = c.SetApplicationPreferences(ctx, restore) })
		if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{ExcludedFileNamesEnabled: Bool(true), ExcludedFileNames: String("*.txt")}); err != nil {
			t.Fatalf("SetApplicationPreferences (excluded file names): %v", err)
		}
		filtered, err := c.ParseTorrentMetadata(ctx, map[string][]byte{fixtureSeeded.fileName(): data})
		if err != nil || len(filtered) != 1 || filtered[0].Info == nil {
			t.Fatalf("ParseTorrentMetadata (excluded file names): %+v (err: %v)", filtered, err)
		}
		for _, file := range filtered[0].Info.Files {
			want := FilePriorityNormal
			if strings.HasSuffix(file.Path, ".txt") {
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

	// add from the held metadata: per file priorities (only the first two files, which share the first piece) and SSL parameters
	priorities := make([]FilePriority, len(meta.Info.Files))
	priorities[0], priorities[1] = FilePriorityMaximum, FilePriorityHigh
	sslParams := generateTestSSLParameters(t)
	if _, err = c.AddNewTorrents(ctx, map[string][]byte{fixtureSeeded.fileName(): data}, nil, &AddNewTorrentsOptions{FilePriorities: priorities}); err == nil {
		t.Error("AddNewTorrents with files and FilePriorities: expected an error")
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{meta.MagnetURI()}, &AddNewTorrentsOptions{FilePriorities: []FilePriority{3}}); err == nil {
		t.Error("AddNewTorrents with an invalid file priority: expected an error")
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{meta.MagnetURI()}, &AddNewTorrentsOptions{FilePriorities: priorities[:2], Stopped: Bool(true)}); !isHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("AddNewTorrents with too few file priorities: expected a 400 HTTPError, got %v", err)
	}
	// the server-side search plugin downloader: an unknown plugin is rejected (the parameter is read) before
	// the URL is downloaded
	httpSource, err := url.Parse(fixturesURL(t) + "/torrents/" + fixtureSeeded.fileName())
	if err != nil {
		t.Fatalf("parsing the fixture URL: %v", err)
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{httpSource}, &AddNewTorrentsOptions{Downloader: String("qbtapi_no_such_plugin")}); !isHTTPStatus(err, http.StatusBadRequest) {
		t.Fatalf("AddNewTorrents with an unknown downloader: expected a 400 HTTPError, got %v", err)
	}
	if _, err = c.FetchTorrentMetadata(ctx, httpSource.String(), "qbtapi_no_such_plugin"); !isHTTPStatus(err, http.StatusBadRequest) {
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
	if result.SuccessCount != 1 || len(result.AddedTorrentIDs) != 1 || result.AddedTorrentIDs[0] != hash {
		t.Fatalf("AddNewTorrents (from metadata): unexpected result %+v", result)
	}
	if ti, ok := waitTorrent(t, c, ctx, hash, func(ti TorrentInfo) bool { return ti.HasMetadata }, torrentStateTimeout); !ok {
		t.Fatalf("torrent added from metadata: %+v", ti)
	}
	contents, err := c.GetTorrentContents(ctx, hash, nil)
	if err != nil {
		t.Fatalf("GetTorrentContents: %v", err)
	}
	for i, file := range contents {
		if file.Priority != priorities[i] {
			t.Errorf("FilePriorities: file %d %s has priority %v, want %v", i, file.Path, file.Priority, priorities[i])
		}
	}
	if got, err := c.GetTorrentSSLParameters(ctx, hash); err != nil || !sameSSLParameters(got, sslParams) {
		t.Errorf("SSLParameters option not reflected: %+v (err: %v)", got, err)
	}
	// adding consumed the held metadata, fetching now reads the transfer list
	if _, err = c.SaveTorrentMetadata(ctx, hash); !isHTTPStatus(err, http.StatusConflict) {
		t.Errorf("SaveTorrentMetadata after the add: expected a 409 HTTPError, got %v", err)
	}
	fetched, err := c.FetchTorrentMetadata(ctx, "magnet:?xt=urn:btih:"+hash, "")
	if err != nil {
		t.Fatalf("FetchTorrentMetadata (torrent in the transfer list): %v", err)
	}
	checkMetadata("FetchTorrentMetadata (torrent in the transfer list)", fetched, fixtureSeeded)

	// running torrent: only the first files are downloaded, from the seeder
	if err = c.StartTorrents(ctx, []string{hash}); err != nil {
		t.Fatalf("StartTorrents: %v", err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		if contents, err = c.GetTorrentContents(ctx, hash, []int{0, 1}); err != nil {
			t.Fatalf("GetTorrentContents (download): %v", err)
		}
		if contents[0].Progress == 1 && contents[1].Progress == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the first files were not downloaded from the seeder in 60s: %+v", contents)
		}
		time.Sleep(time.Second)
	}
	availability, err := c.GetTorrentPiecesAvailability(ctx, hash)
	if err != nil || len(availability) != meta.Info.PiecesNum {
		t.Errorf("GetTorrentPiecesAvailability (running): %d values (err: %v), want %d", len(availability), err, meta.Info.PiecesNum)
	}

	// file download (qBittorrent ≥ 5.3), streamed: the content the seeder has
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
	files := fixtureSeeded.metainfo(t).files
	if atLeast53 {
		byIndex := readFile("DownloadTorrentContentFile", func() (io.ReadCloser, error) { return c.DownloadTorrentContentFile(ctx, hash, 0) })
		if want := fixtureContent(files[0].path, files[0].size); !bytes.Equal(byIndex, want) {
			t.Fatalf("DownloadTorrentContentFile: %d bytes starting with %x, want the %d bytes of %s", len(byIndex), byIndex[:min(len(byIndex), 8)], len(want), files[0].path)
		}
		byPath := readFile("DownloadTorrentContentFileByPath", func() (io.ReadCloser, error) {
			return c.DownloadTorrentContentFileByPath(ctx, hash, contents[1].Path)
		})
		if want := fixtureContent(files[1].path, files[1].size); contents[1].Path != files[1].path || !bytes.Equal(byPath, want) {
			t.Fatalf("DownloadTorrentContentFileByPath(%s): %d bytes, want the %d bytes of %s", contents[1].Path, len(byPath), len(want), files[1].path)
		}
		if _, err = c.DownloadTorrentContentFile(ctx, hash, 99); !isHTTPStatus(err, http.StatusConflict) {
			t.Errorf("DownloadTorrentContentFile (out of bounds): expected a 409 HTTPError, got %v", err)
		}
		if _, err = c.DownloadTorrentContentFileByPath(ctx, hash, "12"); err == nil {
			t.Error("DownloadTorrentContentFileByPath with a numeric path: expected an error")
		}
	} else {
		_, err = c.DownloadTorrentContentFile(ctx, hash, 0)
		if !isHTTPStatus(err, http.StatusNotFound) {
			t.Fatalf("DownloadTorrentContentFile: expected a 404 HTTPError before qBittorrent 5.3, got %v", err)
		}
	}

	// delete with the downloaded content
	if err = c.DeleteTorrents(ctx, []string{hash}, true); err != nil {
		t.Fatalf("DeleteTorrents: %v", err)
	}
	if !waitTorrentGone(t, c, ctx, hash, 10*time.Second) {
		t.Fatal("torrent still present after deletion")
	}

	// fetch from a magnet URI (the tracker of the setup): asynchronous (202 with the hashes only) until the
	// server gets the metadata from the seeder, then adding it from the fetched metadata gives a torrent with its
	// metadata at once
	magnet := fixtureSeeded.magnet().String()
	deadline = time.Now().Add(60 * time.Second)
	for {
		if fetched, err = c.FetchTorrentMetadata(ctx, magnet, ""); err != nil {
			t.Fatalf("FetchTorrentMetadata (magnet): %v", err)
		}
		if fetched.Hash != hash || fetched.InfoHashV1 != hash {
			t.Fatalf("FetchTorrentMetadata (magnet): unexpected hashes %+v", fetched)
		}
		if fetched.Info != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metadata of %s not retrieved from the seeder in 60s", hash)
		}
		time.Sleep(time.Second)
	}
	if fetched.Info.Name != meta.Info.Name || len(fetched.Info.Files) != len(meta.Info.Files) || fetched.Info.TotalSize != meta.Info.TotalSize ||
		fetched.Info.PiecesNum != meta.Info.PiecesNum {
		t.Errorf("FetchTorrentMetadata (magnet): info %+v, want %+v", *fetched.Info, *meta.Info)
	}
	if saved, err = c.SaveTorrentMetadata(ctx, magnet); err != nil || bencodeInfoHash(t, saved) != hash {
		t.Fatalf("SaveTorrentMetadata (fetched): err %v", err)
	}
	if _, err = c.AddNewTorrents(ctx, nil, []*url.URL{fetched.MagnetURI()}, &AddNewTorrentsOptions{Stopped: Bool(true), SavePath: String(serverScratchDir), UseDownloadPath: Bool(false)}); err != nil {
		t.Fatalf("AddNewTorrents (from fetched metadata): %v", err)
	}
	if ti, ok := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !ok || !ti.HasMetadata || ti.PiecesNum != meta.Info.PiecesNum {
		t.Fatalf("torrent added from fetched metadata: %+v", ti)
	}
	if err = c.DeleteTorrents(ctx, []string{hash}, true); err != nil {
		t.Fatalf("DeleteTorrents (fetched): %v", err)
	}
}

// testEscapedTrackerURLsAnnounced checks, through the announces a tracker records (QBT_TEST_TRACKER, a
// host:port as seen by the server, recording each announce in QBT_TEST_TRACKER_SPOOL, see testdata/tracker.py),
// that ReannounceTorrents (qBittorrent ≥ 5.2) and FetchTorrentMetadata (magnet trackers) reach the exact tracker
// URLs although the server decodes them a second time.
func testEscapedTrackerURLsAnnounced(t *testing.T, c *Client, ctx context.Context, atLeast52 bool) {
	tracker, spool := os.Getenv("QBT_TEST_TRACKER"), os.Getenv("QBT_TEST_TRACKER_SPOOL")
	if tracker == "" || spool == "" {
		t.Skip("set QBT_TEST_TRACKER / QBT_TEST_TRACKER_SPOOL (a tracker recording the announces, testdata/tracker.py) to check the announced URLs")
	}
	// announces returns the number of announces of torrent hash per request target (path and query before
	// info_hash)
	var hash string
	announces := func() map[string]int {
		t.Helper()
		files, err := c.GetDirectoryContent(ctx, spool, DirectoryContentFiles)
		if err != nil {
			t.Fatalf("GetDirectoryContent(%s): %v", spool, err)
		}
		counts := make(map[string]int, len(files))
		for _, file := range files {
			// <hex target>.<hex info hash>.<counter>: only the announces of the torrent count
			if fields := strings.Split(path.Base(file), "."); len(fields) == 3 && fields[1] == hash {
				target, err := hex.DecodeString(fields[0])
				if err != nil {
					t.Fatalf("tracker spool entry %q: %v", file, err)
				}
				counts[string(target)]++
			}
		}
		return counts
	}
	waitAnnounces := func(label string, accept func(counts map[string]int) bool) (counts map[string]int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			if counts = announces(); accept(counts) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: announces not seen in 20s: %v", label, counts)
			}
		}
	}
	// the SSRF mitigation of the server (enabled by default) only lets it announce to a loopback tracker whose
	// path is /announce: the URLs differ by their query
	base := "http://" + tracker
	targets := []string{"/announce?r=1&pk=a%2Bb%2Fc", "/announce?r=2&f=my%20file", "/announce?r=3&a=a+b", "/announce?r=4&n=café",
		"/announce?r=5&x=1|2"}
	// a running torrent (no data anywhere) announces to its trackers, one per tier
	data, torrentHash := generatedTorrentFile("qbtapi-announce-" + strconv.FormatInt(time.Now().UnixNano(), 10))
	hash = torrentHash
	if _, err := c.AddNewTorrents(ctx, map[string][]byte{"announce.torrent": data}, nil, &AddNewTorrentsOptions{SavePath: String("/downloads")}); err != nil {
		t.Fatalf("AddNewTorrents: %v", err)
	}
	defer func() { _ = c.DeleteTorrents(ctx, []string{torrentHash}, true) }()
	if _, found := waitTorrent(t, c, ctx, hash, nil, torrentStateTimeout); !found {
		t.Fatal("generated torrent not listed")
	}
	tiers := make([][]string, len(targets))
	for index, target := range targets {
		tiers[index] = []string{base + target}
	}
	if err := c.AddTorrentTrackers(ctx, []string{hash}, tiers); err != nil {
		t.Fatalf("AddTorrentTrackers: %v", err)
	}
	counts := waitAnnounces("first announces", func(counts map[string]int) bool {
		for _, target := range targets {
			if counts[target] == 0 {
				return false
			}
		}
		return true
	})
	for settled := false; !settled; counts = announces() { // the start may announce more than once
		time.Sleep(2 * time.Second)
		settled = maps.Equal(counts, announces())
	}
	if !atLeast52 {
		// older servers ignore the URLs (and reannounce to every tracker): the call only has to succeed
		if err := c.ReannounceTorrents(ctx, []string{hash}, []string{base + targets[0]}); err != nil {
			t.Fatalf("ReannounceTorrents: %v", err)
		}
		return // the metadata endpoints need qBittorrent ≥ 5.2 too
	}
	// reannounce to a single tracker: only it is announced to. qBittorrent 5.2 keeps the minimum interval
	// between two announces (5 minutes, ignored from 5.3 on): there, the announce is deferred and only the
	// next announce time of that tracker moves (by a few seconds: checked for it, the moves of the others, if
	// any, are within the one second precision of the times)
	if !serverVersionAtLeast(t, c, ctx, 5, 3) {
		nextAnnounces := func() map[string]time.Time {
			t.Helper()
			trackers, err := c.GetTorrentTrackers(ctx, hash)
			if err != nil {
				t.Fatalf("GetTorrentTrackers: %v", err)
			}
			next := make(map[string]time.Time, len(trackers))
			for _, tracker := range trackers {
				next[strings.TrimPrefix(tracker.URL, base)] = tracker.NextAnnounce
			}
			return next
		}
		for _, target := range targets {
			before := nextAnnounces()
			if err := c.ReannounceTorrents(ctx, []string{hash}, []string{base + target}); err != nil {
				t.Fatalf("ReannounceTorrents(%s): %v", target, err)
			}
			time.Sleep(time.Second)
			after := nextAnnounces()
			moves := make([]string, 0, len(targets))
			for _, other := range targets {
				moves = append(moves, fmt.Sprintf("%s %+ds", other, int(after[other].Sub(before[other]).Seconds())))
			}
			t.Logf("ReannounceTorrents(%s): next announce moves: %s", target, strings.Join(moves, ", "))
			if after[target].Sub(before[target]) < 2*time.Second {
				t.Errorf("ReannounceTorrents(%s): the next announce of the tracker did not move", target)
			}
		}
	}
	for _, target := range targets {
		if !serverVersionAtLeast(t, c, ctx, 5, 3) {
			break
		}
		before := counts
		if err := c.ReannounceTorrents(ctx, []string{hash}, []string{base + target}); err != nil {
			t.Fatalf("ReannounceTorrents(%s): %v", target, err)
		}
		waitAnnounces("reannounce "+target, func(counts map[string]int) bool { return counts[target] > before[target] })
		time.Sleep(time.Second) // the other trackers would have been announced to by now
		counts = announces()
		for _, other := range targets {
			if other != target && counts[other] != before[other] {
				t.Errorf("ReannounceTorrents(%s): tracker %s announced to too (%v, before: %v)", target, other, counts, before)
			}
		}
	}
	// E7: without tracker URLs, every tracker is announced to (at once from qBittorrent 5.3 on, older servers keep
	// the minimum interval between two announces of a tracker: 5 minutes)
	if serverVersionAtLeast(t, c, ctx, 5, 3) {
		before := counts
		if err := c.ReannounceTorrents(ctx, []string{hash}, nil); err != nil {
			t.Fatalf("ReannounceTorrents (every tracker): %v", err)
		}
		waitAnnounces("reannounce every tracker", func(counts map[string]int) bool {
			for _, target := range targets {
				if counts[target] <= before[target] {
					return false
				}
			}
			return true
		})
	}
	// the trackers of a magnet fetched for its metadata: a percent-encoded tracker URL with "&" and "+" in its
	// query, and a tracker URL with a raw non ASCII character (the library escapes it; no "&" in it, it is not
	// encoded in the magnet)
	_, fakeHash := generatedTorrentFile("qbtapi-metadata-" + strconv.FormatInt(time.Now().UnixNano(), 10))
	hash = fakeHash // the announces of the metadata download
	encodedTracker, rawTracker := "/announce?m=1&j=a+b", "/announce?m2=café"
	magnet := "magnet:?xt=urn:btih:" + fakeHash + "&dn=qbtapi%20a%2Bb&tr=" + url.QueryEscape(base+encodedTracker) + "&tr=" + base + rawTracker
	fetched, err := c.FetchTorrentMetadata(ctx, magnet, "")
	if err != nil || fetched.Hash != fakeHash {
		t.Fatalf("FetchTorrentMetadata: %+v, %v", fetched, err)
	}
	// qBittorrent 5.2.0 to 5.3.0 decodes the source a second time: "&" ends the tracker URL there
	version := serverVersion(t, c, ctx)
	if !version.AtLeast("5.3.1") {
		encodedTracker = "/announce?m=1"
	}
	waitAnnounces("metadata trackers", func(counts map[string]int) bool { return counts[encodedTracker] > 0 && counts[rawTracker] > 0 })
}
