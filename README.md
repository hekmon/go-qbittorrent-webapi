# qBittorrent Web API

[![Go Reference](https://pkg.go.dev/badge/github.com/hekmon/go-qbittorrent-webapi/v2.svg)](https://pkg.go.dev/github.com/hekmon/go-qbittorrent-webapi/v2)

Golang bindings for [qBittorrent v5 Web API](https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)).

## Installation

```bash
go get github.com/hekmon/go-qbittorrent-webapi/v2
```

```go
import qbtapi "github.com/hekmon/go-qbittorrent-webapi/v2"
```

### Migrating from v1

v2 is a breaking release: the module path ends with `/v2`, `New` takes an authentication mode, `HTTPError` is a struct, the sync endpoints return deltas, and most values are typed (speeds, sizes, durations, enums). [`CHANGELOG.md`](CHANGELOG.md) lists every change with a `v1 → v2` migration guide per domain.

## Supported servers

Every qBittorrent v5 release from **5.0.0** (WebAPI 2.11.2) is supported, and the test suite runs against **5.0.0, 5.1.2, 5.2.4 and 5.3.1** (WebAPI 2.16.2). The library exports these bounds as `qbtapi.MinSupportedQBittorrentVersion`, `qbtapi.MinSupportedWebAPIVersion`, `qbtapi.LatestTestedQBittorrentVersion` and `qbtapi.LatestTestedWebAPIVersion`.

Methods and fields added by a later qBittorrent release say so in their documentation (e.g. "qBittorrent ≥ 5.2"). The library never checks the server version: an older server answers such a method with a `404`, returned as a `qbtapi.HTTPError`.

## Usage

```go
package main

import (
	"context"
	"fmt"
	"net/url"
	"time"

	qbtapi "github.com/hekmon/go-qbittorrent-webapi/v2"
)

func main() {
	// Parse endpoint
	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		panic(err)
	}
	client, err := qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password"))
	if err != nil {
		panic(err)
	}
	defer func() {
		// Logout when done to clear the session on the server side
		if err = client.Logout(context.TODO()); err != nil {
			panic(err)
		}
	}()

	// Get versions
	appVersion, err := client.GetApplicationVersion(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent application version: %s\n", appVersion)
	apiVersion, err := client.GetAPIVersion(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent API version: %s (supported: %s and newer, tested up to %s)\n",
		apiVersion, qbtapi.MinSupportedWebAPIVersion, qbtapi.LatestTestedWebAPIVersion)
	buildInfos, err := client.GetBuildInfo(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent build info: %+v\n", buildInfos)

	// App prefs (only the fields set are sent: the others keep their value)
	appPrefs, err := client.GetApplicationPreferences(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("default save path: %s, queueing: %t\n", *appPrefs.SavePath, *appPrefs.QueueingEnabled)
	err = client.SetApplicationPreferences(context.TODO(), qbtapi.ApplicationPreferences{
		QueueingEnabled: qbtapi.Bool(true),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("Prefs set.")

	// Torrents listing
	torrents, err := client.GetTorrentList(context.TODO(), &qbtapi.TorrentListFilters{
		State: qbtapi.FilterStateActive.Ptr(),
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d active torrents:\n", len(torrents))
	for _, torrent := range torrents {
		fmt.Printf("\t * %+v\n", torrent)
	}

	// Add torrents
	files, err := qbtapi.ReadTorrentFiles([]string{"/mnt/d/Downloads/ubuntu-25.04-desktop-amd64.iso.torrent"})
	if err != nil {
		panic(err)
	}
	trURL, err := url.Parse("https://releases.ubuntu.com/25.04/ubuntu-25.04-live-server-amd64.iso.torrent")
	if err != nil {
		panic(err)
	}
	const exampleTag = "qbtapi-example" // marks the torrents added here
	result, err := client.AddNewTorrents(context.TODO(), files, []*url.URL{trURL}, &qbtapi.AddNewTorrentsOptions{
		Stopped:       qbtapi.Bool(true),
		ContentLayout: qbtapi.ContentLayoutSubfolder.Ptr(),
		Tags:          []string{exampleTag},
	})
	if err != nil {
		panic(err)
	}
	// the summary is only filled by qBittorrent >= 5.2 (older servers stay at zero values)
	fmt.Printf("torrents added: %d added, %d pending, %d failed\n", result.SuccessCount, result.PendingCount, result.FailureCount)
	time.Sleep(3 * time.Second) // the torrent added by URL is downloaded asynchronously

	// Delete the torrents added above (and only them), with their files
	torrents, err = client.GetTorrentList(context.TODO(), &qbtapi.TorrentListFilters{Tag: qbtapi.String(exampleTag)})
	if err != nil {
		panic(err)
	}
	hashes := make([]string, len(torrents))
	for index, torrent := range torrents {
		hashes[index] = torrent.Hash
	}
	if len(hashes) > 0 {
		if err = client.DeleteTorrents(context.TODO(), hashes, true); err != nil {
			panic(err)
		}
	}
	if err = client.DeleteTags(context.TODO(), []string{exampleTag}); err != nil {
		panic(err)
	}
	fmt.Printf("Deleted %d torrents\n", len(hashes))

	// etc...
}
```

The snippets of this README are compiled as the examples of [`example_test.go`](example_test.go) (also shown on pkg.go.dev). The following ones assume `endpoint`, `ctx` and `client` from the program above (and a torrent `hash`).

## Authentication

`qbtapi.New` takes the authentication mode as its second argument (required):

| Mode | Constructor | qBittorrent | How it works |
|------|-------------|-------------|--------------|
| Password | `qbtapi.PasswordAuth(user, password)` | every v5 | Cookie session: the client logs in by itself on the first request and again when the session expires. |
| API key | `qbtapi.APIKeyAuth(key)` | ≥ 5.2 | Every request carries `Authorization: Bearer <key>`. No login. |
| Basic | `qbtapi.BasicAuth(user, password)` | ≥ 5.2 | Every request carries `Authorization: Basic ...`. No login. |
| None | `qbtapi.NoAuth()` | every v5 | No credentials, for servers that bypass authentication for the client (localhost or whitelisted subnet). |

```go
// pick one
auth := qbtapi.PasswordAuth("admin", "password") // password (cookie session, automatic login)
auth = qbtapi.APIKeyAuth("qbt_...")              // WebUI API key (qBittorrent >= 5.2)
auth = qbtapi.BasicAuth("admin", "password")     // HTTP Basic credentials (qBittorrent >= 5.2)
auth = qbtapi.NoAuth()                           // server side authentication bypass

client, err := qbtapi.New(endpoint, auth)
if err != nil {
	panic(err)
}
fmt.Println(client) // never prints the password or the key
```

- Rejected credentials surface as a `qbtapi.HTTPError`: `403` for a wrong or deleted API key and for an older server that ignores the API key or Basic header, `401` for wrong Basic credentials (and for a wrong password on qBittorrent ≥ 5.2). Every failed password or Basic attempt counts towards the server ban of your IP ("ban client after consecutive failures"). With `PasswordAuth`, once the server rejected the password the client stops logging in automatically: the requests fail with that rejection, without a new attempt, until an explicit `client.Login(ctx)` succeeds.
- `Login` and `Logout` are only needed with `PasswordAuth` (and `Logout` is still useful with `BasicAuth` or `NoAuth` to end the server session). With `APIKeyAuth` (both) and `NoAuth` (`Login`) they return `qbtapi.ErrNoLoginSession` without contacting the server.
- `RotateAPIKey` creates or replaces the API key and returns it; `DeleteAPIKey` removes it (qBittorrent ≥ 5.2, any mode). A client using `APIKeyAuth` switches to the new key after `RotateAPIKey`; after `DeleteAPIKey` its requests fail with a `403`.
- Printing an `Auth` or a `*Client` never reveals the password or the key.
- A `Client` is safe for concurrent use by multiple goroutines (an expired session triggers a single login).

## Optional fields

Many API structs use pointers for optional fields. Use the provided helpers (`String`, `Int`, `Int64`, `Bool`, `Float64`, `Duration`, and the `Ptr()` method of the enum types) to create them:

```go
prefs := qbtapi.ApplicationPreferences{
	SavePath:         qbtapi.String("/downloads"),
	MaxActiveUploads: qbtapi.Int(3),
	QueueingEnabled:  qbtapi.Bool(true),
}
if err := client.SetApplicationPreferences(ctx, prefs); err != nil {
	panic(err)
}
```

## Share limits

Every `nil` field of `qbtapi.ShareLimits` follows the global setting: `qbtapi.ShareLimits{}` resets a torrent to the global limits. Set only what you need; `NoRatioLimit` / `NoSeedingTimeLimit` mean "no limit":

```go
limits := qbtapi.ShareLimits{
	RatioLimit:               qbtapi.Float64(2),
	SeedingTimeLimit:         qbtapi.Duration(48 * time.Hour),
	InactiveSeedingTimeLimit: qbtapi.Duration(qbtapi.NoSeedingTimeLimit),
	Action:                   qbtapi.ShareLimitActionStop.Ptr(), // qBittorrent >= 5.2
}
if err := client.SetTorrentShareLimits(ctx, []string{hash}, limits); err != nil {
	panic(err)
}
```

## Incremental sync

`GetMainDataDelta` returns the raw delta of the `sync/maindata` endpoint: after the first (full) response, only the changed keys are sent and the absent ones are `nil` pointers. To follow the server state, keep a `qbtapi.MainData` value and call `SyncMainData` once per poll: it requests the changes since the last response and merges them (new, changed and removed torrents, categories, tags, trackers and the server state). The zero value is ready for the first call.

```go
var state qbtapi.MainData
for range time.Tick(2 * time.Second) {
	delta, err := client.SyncMainData(ctx, &state)
	if err != nil {
		panic(err)
	}
	for hash := range delta.Torrents {
		torrent := state.Torrents[hash] // complete, merged TorrentInfo
		fmt.Printf("%s: %s %.1f%% %v\n", torrent.Name, torrent.State, torrent.Progress*100, torrent.DownloadSpeed)
	}
	for _, hash := range delta.TorrentsRemoved {
		fmt.Println("removed:", hash)
	}
}
```

The peers of a torrent work the same way with `qbtapi.TorrentPeers` (set its `Hash`) and `SyncTorrentPeers`. The server keeps a single sync state per session: use one `MainData` per client, and one `TorrentPeers` per torrent (polling several torrents costs a full update at each switch from one to another).

## Client options

You can customize the underlying HTTP client or the User-Agent (`github.com/hekmon/go-qbittorrent-webapi/v2` by default):

```go
customHTTP := &http.Client{Timeout: 30 * time.Second}
client, err := qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password"),
	qbtapi.WithHTTPClient(customHTTP),
	qbtapi.WithUserAgent("my-app/1.0"),
)
if err != nil {
	panic(err)
}
fmt.Println(client)
```

The client uses a copy of your `http.Client` (never modified), with its own cookie jar unless yours has one, and refuses the redirects unless yours sets `CheckRedirect` (a login is never redirected): use the URL the server redirects to as the endpoint. A `Timeout` also cuts the streamed downloads (`DownloadTorrentFile`): bound those calls with their context instead.

## Error handling

The library returns wrapped errors. You can match two specific error types with `errors.As()`, and one sentinel with `errors.Is()`:

- `qbtapi.HTTPError` — unexpected HTTP status code. `StatusCode` holds the code and `Message` the (trimmed) body returned by the server, which often explains the failure (e.g. `409 Conflict: Incorrect torrent name`).
- `qbtapi.InternalError(string)` — states that should never happen, i.e. a library bug (e.g. an invalid output pointer kind). An answer that does not come from the qBittorrent API (a web page of a reverse proxy or an SSO portal, an unexpected content type) is a plain error.
- `qbtapi.ErrNoLoginSession` — `Login` or `Logout` called with an authentication mode that has no login session (see [Authentication](#authentication)).

```go
if err := client.RenameTorrent(ctx, hash, ""); err != nil {
	var httpErr qbtapi.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusConflict {
		fmt.Println("rename refused:", httpErr.Message)
	}
}
if err := client.Login(ctx); errors.Is(err, qbtapi.ErrNoLoginSession) {
	fmt.Println("this authentication mode has no login session")
}
```

## Development and testing

`go test ./...` without any environment variable only runs the offline tests (and compiles the examples). The integration tests run against a real server; `scripts/test-matrix.sh` (bash, Docker, curl and Go) starts one official `qbittorrentofficial/qbittorrent-nox` container per supported version, provisions it and runs the whole suite against each, then prints a PASS/FAIL summary:

```bash
scripts/test-matrix.sh                 # every supported version, one after the other
scripts/test-matrix.sh 5.2.4           # a single version (or several: 5.0.0 5.3.1)
scripts/test-matrix.sh -j              # every version in parallel
scripts/test-matrix.sh 5.3.1 -- -run TestTorrentsDomain   # extra `go test` arguments after --
scripts/test-matrix.sh -k 5.3.1        # keep the container afterwards (prints how to remove it)
scripts/test-matrix.sh --strict        # also fail on any skipped test that is not a version gate
```

The summary lists the skipped tests of each version: a "version gate" (the server version lacks the feature the test covers) or "unexpected" (anything else, e.g. a missing fixture); `--strict` fails a version on an unexpected skip. A test skips for a version gate with `skipVersionGate`; every other failure condition fails the test.

For each version the script sets the variables the tests read: `QBT_ADDR` (a localhost port from `QBT_MATRIX_BASE_PORT`, default 18480, +1 per version), `QBT_USER` / `QBT_PASS` (the temporary WebUI password of the container), and the optional fixtures `QBT_TEST_CREATOR_SOURCE` (a file for the torrent creator), `QBT_TEST_SEARCH_PLUGIN` (an offline search plugin from `testdata/`) `QBT_TEST_SMTP_SERVER` / `QBT_TEST_SMTP_SPOOL` (an SMTP sink from `testdata/`) and `QBT_TEST_TRACKER` / `QBT_TEST_TRACKER_SPOOL` (an HTTP tracker from `testdata/` recording the announces). Logs go to a new directory under `$TMPDIR` (printed at start), and the containers are removed on exit unless `-k` is given.

To test against your own server instead, set `QBT_ADDR` and either `QBT_USER` + `QBT_PASS` or `QBT_API_KEY` (qBittorrent ≥ 5.2) and run `go test ./...`. The integration tests change the server state (they add and remove torrents, categories, tags, RSS items, and change then restore preferences): use a disposable server.

## Endpoints implementation

Every endpoint of qBittorrent 5.0 to 5.3 is implemented: the ones documented in the wiki (listed under their wiki section titles) and the ones it does not document (marked below with the first qBittorrent version that has them).

### Authentication

- [x] Login
- [x] Logout

### Application

- [x] Get application version
- [x] Get API version
- [x] Get build info
- [x] Shutdown application
- [x] Get application preferences
- [x] Set application preferences
- [x] Get default save path
- [x] Get cookies (qBittorrent ≥ 5.1)
- [x] Set cookies (qBittorrent ≥ 5.1)
- [x] Get directory content, with metadata on qBittorrent ≥ 5.2 (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get network interfaces (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get network interface addresses (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get process info (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Get free space at path (not documented in the wiki, qBittorrent ≥ 5.3)
- [x] Send test e-mail (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Rotate API key (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Delete API key (not documented in the wiki, qBittorrent ≥ 5.2)

### Log

- [x] Get log
- [x] Get peer log

### Sync

- [x] Get main data (`GetMainDataDelta`; `SyncMainData` merges the deltas)
- [x] Get torrent peers data (`GetTorrentPeersDelta`; `SyncTorrentPeers` merges the deltas)

### Transfer info

- [x] Get global transfer info
- [x] Get alternative speed limits state
- [x] Toggle alternative speed limits
- [x] Get global download limit
- [x] Set global download limit
- [x] Get global upload limit
- [x] Set global upload limit
- [x] Ban peers
- [x] Set alternative speed limits state (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get speed limits (not documented in the wiki, qBittorrent ≥ 5.3)
- [x] Set speed limits (not documented in the wiki, qBittorrent ≥ 5.3)
- [x] Pause session (not documented in the wiki, qBittorrent ≥ 5.3)
- [x] Resume session (not documented in the wiki, qBittorrent ≥ 5.3)

### Torrent management

- [x] Get torrent list
- [x] Get torrent generic properties
- [x] Get torrent trackers
- [x] Get torrent web seeds
- [x] Get torrent contents
- [x] Get torrent pieces' states
- [x] Get torrent pieces' hashes
- [x] Pause torrents (`StopTorrents`: `torrents/stop` since qBittorrent 5.0)
- [x] Resume torrents (`StartTorrents`: `torrents/start` since qBittorrent 5.0)
- [x] Delete torrents
- [x] Recheck torrents
- [x] Reannounce torrents
- [x] Edit trackers
- [x] Remove trackers
- [x] Add peers
- [x] Add new torrent
- [x] Add trackers to torrent
- [x] Increase torrent priority
- [x] Decrease torrent priority
- [x] Maximal torrent priority
- [x] Minimal torrent priority
- [x] Set file priority
- [x] Get torrent download limit
- [x] Set torrent download limit
- [x] Set torrent share limit
- [x] Get torrent upload limit
- [x] Set torrent upload limit
- [x] Set torrent location
- [x] Set torrent name
- [x] Set torrent category
- [x] Get all categories
- [x] Add new category
- [x] Edit category
- [x] Remove categories (`DeleteCategories`)
- [x] Add torrent tags
- [x] Remove torrent tags
- [x] Get all tags
- [x] Create tags
- [x] Delete tags
- [x] Set automatic torrent management
- [x] Toggle sequential download
- [x] Set first/last piece priority (`ToggleTorrentFirstLastPiecePriority`: the endpoint toggles it)
- [x] Set force start
- [x] Set super seeding
- [x] Rename file
- [x] Rename folder
- [x] Get torrent count (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Export torrent (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Set torrent save path (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Set torrent download path (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get torrent SSL parameters (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Set torrent SSL parameters (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Set torrent tags (not documented in the wiki, qBittorrent ≥ 5.1)
- [x] Add torrent web seeds (not documented in the wiki, qBittorrent ≥ 5.1)
- [x] Edit torrent web seed (not documented in the wiki, qBittorrent ≥ 5.1)
- [x] Remove torrent web seeds (not documented in the wiki, qBittorrent ≥ 5.1)
- [x] Set torrent comment (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Fetch torrent metadata (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Parse torrent metadata (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Save torrent metadata (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Get torrent pieces' availability (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Download torrent file, by index or by path (not documented in the wiki, qBittorrent ≥ 5.3)

### RSS (experimental)

- [x] Add folder
- [x] Add feed
- [x] Remove item (`DeleteRSSItem`)
- [x] Move item
- [x] Get all items
- [x] Mark as read
- [x] Refresh item
- [x] Set auto-downloading rule
- [x] Rename auto-downloading rule
- [x] Remove auto-downloading rule (`DeleteRSSAutoDownloadingRule`)
- [x] Get all auto-downloading rules
- [x] Get all articles matching a rule
- [x] Set feed URL (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Set feed refresh interval (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Clone auto-downloading rule (not documented in the wiki, qBittorrent ≥ 5.3)
- [x] Export auto-downloading rules (not documented in the wiki, qBittorrent ≥ 5.3)
- [x] Import auto-downloading rules (not documented in the wiki, qBittorrent ≥ 5.3)

### Search

- [x] Start search
- [x] Stop search
- [x] Get search status (`GetSearchStatus` for one job, `GetSearchStatuses` for every job)
- [x] Get search results
- [x] Delete search
- [x] Get search plugins
- [x] Install search plugin
- [x] Uninstall search plugin
- [x] Enable search plugin (`SetSearchPluginsEnabled`)
- [x] Update search plugins
- [x] Download search result torrent (not documented in the wiki, qBittorrent ≥ 5.0)

### Torrent creator (not documented in the wiki, qBittorrent ≥ 5.0)

- [x] Add task
- [x] Get task status
- [x] Get task torrent file
- [x] Delete task

### Client data (not documented in the wiki, qBittorrent ≥ 5.2)

- [x] Load
- [x] Store

---

## A note on how this library was built

- **Hand-crafted foundation.** The core architecture and low-level HTTP plumbing (`client.go`, `request.go`) were written manually around a small set of initial endpoints to establish patterns for error handling, custom JSON marshaling, and data modeling.
- **HITL — Human In The Loop.** Validated patterns were codified into [`AGENTS.md`](AGENTS.md). Agentic engineering was introduced under close supervision: the first agent-driven endpoints were implemented to ensure the rules worked in practice.
- **HOTL — Human On The Loop.** Agents filled in the remaining endpoints autonomously, with human validation and adjustments to `AGENTS.md` when edge cases surfaced.
- **v2.** The v2 rework (v5 fixes, full WebAPI coverage, authentication modes) was agent-driven the same way, under human supervision, and verified against real qBittorrent servers with `scripts/test-matrix.sh`.
