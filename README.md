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

Every qBittorrent v5 release from **5.0.0** (WebAPI 2.11.2) is supported, and the test suite runs against **5.0.0, 5.1.2, 5.2.4 and 5.3.1** (WebAPI 2.16.2). The library exports these bounds as the `qbtapi.Version` constants `qbtapi.MinSupportedQBittorrentVersion`, `qbtapi.MinSupportedWebAPIVersion`, `qbtapi.LatestTestedQBittorrentVersion` and `qbtapi.LatestTestedWebAPIVersion`.

`GetApplicationVersion` and `GetAPIVersion` return a `qbtapi.Version` (`"5.3.1"`, without the `v` the server writes): compare versions with `AtLeast` or `Compare`, which compare the numbers (`"2.9"` is older than `"2.11"`, which a string comparison gets wrong), e.g. `version.AtLeast("5.2")` or `version.AtLeast(qbtapi.MinSupportedQBittorrentVersion)`.

Methods and fields added by a later qBittorrent release say so in their documentation (e.g. "qBittorrent ≥ 5.2"). The library never checks the server version: an older server answers such a method with a `404`, returned as a `qbtapi.HTTPError`. On qBittorrent ≤ 5.1 that `404` is the bare `Not Found` the server also answers for an unknown torrent hash, search job or task: compare the server version with the minimum version of the method to tell them apart (qBittorrent ≥ 5.2 answers `Endpoint does not exist`, translated in the language of the server).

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
	ctx := context.Background() // bound the calls of a long running program with deadlines (context.WithTimeout)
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
		// Logout when done to clear the session on the server side (no error without a session)
		if err = client.Logout(ctx); err != nil {
			panic(err)
		}
	}()

	// Get versions
	appVersion, err := client.GetApplicationVersion(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent application version: %s\n", appVersion)
	apiVersion, err := client.GetAPIVersion(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent API version: %s (supported: %s and newer, tested up to %s)\n",
		apiVersion, qbtapi.MinSupportedWebAPIVersion, qbtapi.LatestTestedWebAPIVersion)
	if !appVersion.AtLeast(qbtapi.MinSupportedQBittorrentVersion) { // compares the numbers, not the strings
		fmt.Println("this qBittorrent is older than the oldest supported release")
	}
	buildInfos, err := client.GetBuildInfo(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent build info: %+v\n", buildInfos)

	// App prefs (only the fields set are sent: the others keep their value)
	appPrefs, err := client.GetApplicationPreferences(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Printf("default save path: %s, queueing: %t\n", *appPrefs.SavePath, *appPrefs.QueueingEnabled)
	err = client.SetApplicationPreferences(ctx, qbtapi.ApplicationPreferences{
		QueueingEnabled: qbtapi.Bool(true),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("Prefs set.")
	defer func() {
		// Restore the preference changed above (before the deferred Logout)
		err = client.SetApplicationPreferences(ctx, qbtapi.ApplicationPreferences{QueueingEnabled: appPrefs.QueueingEnabled})
		if err != nil {
			panic(err)
		}
	}()

	// Torrents listing
	torrents, err := client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{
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
	result, err := client.AddNewTorrents(ctx, files, []*url.URL{trURL}, &qbtapi.AddNewTorrentsOptions{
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
	torrents, err = client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{Tag: qbtapi.String(exampleTag)})
	if err != nil {
		panic(err)
	}
	hashes := make([]string, len(torrents))
	for index, torrent := range torrents {
		hashes[index] = torrent.Hash
	}
	if len(hashes) > 0 {
		if err = client.DeleteTorrents(ctx, hashes, true); err != nil {
			panic(err)
		}
	}
	if err = client.DeleteTags(ctx, []string{exampleTag}); err != nil {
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
| None | `qbtapi.NoAuth()` | every v5 | No credentials, for servers that bypass authentication for the client (localhost or whitelisted subnet). The server still opens a session for it: once the bypass is removed, its requests keep working until that session ends. |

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

- A wrong password or wrong Basic credentials fail with `qbtapi.ErrCredentialsRejected` on every version (match it with `errors.Is`; on qBittorrent ≥ 5.2 it wraps the `401` `qbtapi.HTTPError` of the server, older servers answer the login with `Fails.`). A `401` is a rejection only once confirmed: the client then sends a request without credentials nor session (`app/webapiVersion`, never counted as a failed attempt), which a server that checked the credentials answers with the `403` of a missing session (or a reverse proxy replacing the error pages, with its `403` page). The `401` qBittorrent answers to a request failing its Host header validation or its CSRF protection (e.g. behind a reverse proxy passing the client `Host`), and the `401` of a reverse proxy requiring its own authentication, stay a plain `HTTPError`. A wrong or deleted API key, and an older server that ignores the API key or Basic header, give a `403` `qbtapi.HTTPError`. Every failed password or Basic attempt counts towards the server ban of your IP ("ban client after consecutive failures"). With `PasswordAuth`, once the server rejected the password the client stops logging in automatically: the requests fail with that rejection (`ErrCredentialsRejected`), without a new attempt, until an explicit `client.Login(ctx)` succeeds. With `BasicAuth` likewise, once the server rejected the Basic credentials the requests fail with that rejection without being sent, until an explicit `client.Login(ctx)` succeeds. While the client holds no session the server opened for the credentials (until an answer of the server carrying the session cookie proves that it accepted them, after a rejection or a `Logout`, and once the session cookie expired with the session), its requests are sent one at a time: the server checks the credentials of concurrent requests once (behind a reverse proxy, its own answers, such as a `404` or a `502` while the server restarts, prove nothing; a proxy removing the session cookie keeps the requests one at a time). Concurrent requests sent while the client still holds the cookie of a session the server ended (a server restart, a session qBittorrent ≥ 5.3 dropped beyond its 15 sessions, a WebUI session timeout lowered while the session was idle, a cookie jar given with `WithHTTPClient` that already holds such a cookie, a `Logout` answered by a reverse proxy page) each have their credentials checked, each counting towards the ban if the password changed (with such a cookie, a text answer of a reverse proxy, such as the `404 page not found` of a proxy written in Go, is taken for an answer of the server too): prefer `PasswordAuth` (a single login) for long-running concurrent programs. With `NoAuth`, concurrent requests without a session each open one on the server (qBittorrent ≥ 5.3 drops the least recently used beyond 15): send one request first.
- `Login` checks the credentials, even while the session is valid (the server would accept the login of a valid session without checking them): call it to find out whether the server still accepts them, e.g. after a change of the WebUI password. A successful `Login` opens a new session and ends the one it replaces (a best-effort `auth/logout` with the old session cookie): the server would keep it until the WebUI session timeout, and qBittorrent ≥ 5.3 keeps 15 sessions at most, dropping the least recently used one (a browser tab, another program) when a login opens one more. A server that bypasses authentication for your address (localhost or whitelisted subnet) checks nothing: it accepts any credentials. Changing `WebUIUsername` or `WebUIPassword` through the preferences does not change the `Auth` of a client: its next login is rejected.
- `Login` and `Logout` are only needed with `PasswordAuth` (and `Logout` is still useful with `BasicAuth` or `NoAuth` to end the server session). With `APIKeyAuth` (both) and `NoAuth` (`Login`) they return `qbtapi.ErrNoLoginSession` without contacting the server. `Logout` without a session (no request sent yet, an expired session, a second `Logout`) succeeds.
- The logins carry the cookies of the cookie jar but the session ones: a reverse proxy requiring its own cookie (put in the jar of the `http.Client` given to `WithHTTPClient`) keeps working. Give each `Client` its own `http.Client` jar (or an `http.Client` without jar, `New` then adds one): `Client`s sharing a jar share their server session, and with it the sync states of `SyncMainData` and `SyncTorrentPeers`.
- The endpoint is the WebUI URL (`http` or `https`, without `/api/v2`). Credentials in it (`http://user:password@host`) are refused: pass them as the authentication mode.
- `RotateAPIKey` creates or replaces the API key and returns it; `DeleteAPIKey` removes it (qBittorrent ≥ 5.2, any mode). A client using `APIKeyAuth` switches to the new key after `RotateAPIKey`; after `DeleteAPIKey` its requests fail with a `403`.
- Printing an `Auth` or a `*Client` with `fmt` (any verb, also as a field of your own structs) never reveals the password, the key or the query of the endpoint; neither do the errors. `ApplicationPreferences`, `Cookie`, `TorrentSSLParameters` and `RSSTorrentParams` print their secrets as `[redacted]` (their JSON encoding is unchanged), with two exceptions for a `Cookie` or `TorrentSSLParameters` value, where `fmt` does not call their methods and prints the cookie `Value` or the `PrivateKey` in clear: reached through an unexported field of a struct you print, and printed with `%p` (or `%#p`, a bad verb for a value, which `fmt` handles before the methods).
- A `Client` is safe for concurrent use by multiple goroutines (an expired session triggers a single login). A goroutine waiting for the login (or the key rotation, the peers poll) of another one gives up when its context ends.

## Optional fields

Many API structs use pointers for optional fields. Use the provided helpers (`String`, `Int`, `Int64`, `Bool`, `Float64`, `Duration`, `Bits`, and the `Ptr()` method of the enum types and of `Speed`) to create them:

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
	ShareLimitAction:         qbtapi.ShareLimitActionStop.Ptr(), // qBittorrent >= 5.2
}
if err := client.SetTorrentShareLimits(ctx, []string{hash}, limits); err != nil {
	panic(err)
}
```

## Adding torrents

`AddNewTorrents` takes `.torrent` file contents (`qbtapi.ReadTorrentFiles`, whatever the file names) and URLs: http(s) URLs of `.torrent` files and magnet URIs. A file that is not a torrent (a bencoded dictionary with an info dictionary) is refused before any request. It returns `qbtapi.ErrTorrentsNotAdded` when nothing was added, and nil for a partial failure (`result.FailureCount`, qBittorrent ≥ 5.2), with one exception: a file that passes the local check but that the server cannot load gives a `415` `HTTPError` after the URLs and the files before it were added.

`qbtapi.MagnetURIFromInfoHash` builds the magnet URI of a bare info hash (v1 in hex or base32, v2 in hex), as the server does; `qbtapi.TorrentFileInfoHashes` and `qbtapi.MagnetURIInfoHashes` compute locally the info hashes of a `.torrent` file or a magnet URI (as libtorrent reads it), and their `TorrentID()` is the hash a server built with libtorrent ≥ 2.0 lists the torrent under. A server built with libtorrent 1.2 (`GetBuildInfo`) knows no v2 hash: it lists a hybrid torrent under its v1 hash and refuses the v2-only ones. A hybrid torrent added from its v1 hash alone is listed under that hash until its metadata arrives, then under its truncated v2 hash (see `InfoHashes.TorrentID`):

```go
magnet, err := qbtapi.MagnetURIFromInfoHash("dd8255ecdc7ca55fb0bbf81323d87062db1f6d1c")
if err != nil {
	panic(err)
}
_, err = client.AddNewTorrents(ctx, nil, []*url.URL{magnet}, &qbtapi.AddNewTorrentsOptions{Stopped: qbtapi.Bool(true)})
switch {
case errors.Is(err, qbtapi.ErrTorrentsNotAdded):
	fmt.Println("already there")
case err != nil:
	panic(err)
}
hashes, err := qbtapi.MagnetURIInfoHashes(magnet)
if err != nil {
	panic(err)
}
torrents, err := client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{
	Hashes: []string{hashes.TorrentID()},
	Sort:   qbtapi.TorrentSortKeyAddedOn.Ptr(),
})
if err != nil {
	panic(err)
}
fmt.Println(len(torrents), "torrent listed")
```

## Incremental sync

`GetMainDataDelta` returns the raw delta of the `sync/maindata` endpoint: after the first (full) response, only the changed keys are sent and the absent ones are `nil` pointers. To follow the server state, keep a `qbtapi.MainData` value and call `SyncMainData` once per poll: it requests the changes since the last response and merges them (new, changed and removed torrents, categories, tags, trackers and the server state). The zero value is ready for the first call.

A full update (`delta.FullUpdate`) replaces the whole state: the server sends one for the first poll, the poll after a failed one, and a new server session (an explicit `Login`, the automatic login after the session expired, a server restart). It lists every item again (as new) and carries no removal list: the items it no longer has are gone, found in the maps of the state before the poll (a full update installs new maps).

```go
var state qbtapi.MainData
ticker := time.NewTicker(2 * time.Second)
defer ticker.Stop()
for {
	select {
	case <-ctx.Done(): // the program stops polling
		return
	case <-ticker.C:
	}
	// a full update replaces the map of the torrents: the ones it no longer has stay in this one
	previous := state.Torrents
	pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second) // a frozen server fails the poll
	delta, err := client.SyncMainData(pollCtx, &state)
	cancel()
	if err != nil {
		// the merged items are kept, the next poll gets a full update (the server may have sent an answer the
		// client did not get)
		fmt.Println("poll failed:", err)
		continue
	}
	for hash := range delta.Torrents { // the new and changed torrents (every torrent in a full update)
		torrent := state.Torrents[hash] // complete, merged TorrentInfo
		fmt.Printf("%s: %s %.1f%% %v\n", torrent.Name, torrent.State, torrent.Progress*100, torrent.DownloadSpeed)
	}
	removed := delta.TorrentsRemoved
	if delta.FullUpdate { // no removal list: the torrents it no longer has are gone
		for hash := range previous {
			if _, found := state.Torrents[hash]; !found {
				removed = append(removed, hash)
			}
		}
	}
	for _, hash := range removed {
		fmt.Println("removed:", hash)
	}
}
```

The peers of a torrent work the same way with `qbtapi.TorrentPeers` (set its `Hash`) and `SyncTorrentPeers`, full updates included. The server keeps a single sync state per session: use one `MainData` per client, and one `TorrentPeers` per torrent (polling several torrents costs a full update at each switch from one to another). The clients using the same API key share a single session, so a single sync state: poll from one of them only.

## Client options

You can customize the underlying HTTP client or the User-Agent (`github.com/hekmon/go-qbittorrent-webapi/v2` by default):

```go
transport := http.DefaultTransport.(*http.Transport).Clone()
transport.ResponseHeaderTimeout = 30 * time.Second // a frozen server fails the call (a streamed download is not cut)
transport.IdleConnTimeout = 5 * time.Second        // the server closes the connections idle for 7 seconds
customHTTP := &http.Client{Transport: transport}
client, err := qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password"),
	qbtapi.WithHTTPClient(customHTTP),
	qbtapi.WithUserAgent("my-app/1.0"),
)
if err != nil {
	panic(err)
}
fmt.Println(client)
```

The client uses a copy of your `http.Client` (never modified), with its own cookie jar unless yours has one, and refuses the redirects unless yours sets `CheckRedirect` (a login is never redirected): use the URL the server redirects to as the endpoint. Prefer the timeouts of the `http.Transport` (as above) to an `http.Client` `Timeout`, which also cuts the streamed downloads (`DownloadTorrentContentFile`). Keep its `IdleConnTimeout` below 7 seconds (`http.DefaultTransport` keeps the idle connections 90 seconds): every v5 server closes the connections idle for 7 seconds, and a `POST` sent on a connection the server is closing fails with an `EOF`.

The default HTTP client waits at most 30 seconds for the response headers of each request (`http.Transport.ResponseHeaderTimeout`), so a frozen server fails a call instead of blocking it forever; it bounds neither the upload of large `.torrent` files nor the reading of a streamed download. It closes the connections idle for 5 seconds. Bound every call with a context deadline anyway (`context.WithTimeout`). A context bounds the time of a call, not the size of its answer: the answers are read whole into memory (the streamed downloads excepted), however large the server sends them.

## Error handling

The library returns wrapped errors, whose message names the API method of the failed request (e.g. `torrents/rename: 409 Conflict: Incorrect torrent name`, never the endpoint query). You can match two specific error types with `errors.As()`, and three sentinels with `errors.Is()`:

- `qbtapi.HTTPError` — unexpected HTTP status code. `StatusCode` holds the code and `Message` the (trimmed) body returned by the server, which often explains the failure (e.g. `409 Conflict: Incorrect torrent name`): translated in the language of the server, so match `StatusCode`, not `Message` (an answer without message carries the English status text, e.g. `Not Found`). A `404` is either an unknown object (torrent hash, job, task) or a method the server version does not have (see [Supported servers](#supported-servers)). On qBittorrent ≤ 5.2 a search job only exists in the WebUI session that started it: after a new login (an expired session, another client) its ID gives a `404` (see `StartSearch`).
- `qbtapi.InternalError(string)` — states that should never happen, i.e. a library bug (e.g. an invalid output pointer kind). An answer that does not come from the qBittorrent API (a web page of a reverse proxy or an SSO portal, an unexpected content type) is a plain error.
- `qbtapi.ErrCredentialsRejected` — the server rejected the credentials (see [Authentication](#authentication)), on every version.
- `qbtapi.ErrTorrentsNotAdded` — `AddNewTorrents` added none of the torrents (e.g. all of them are already there), on every version (the `409` `HTTPError` of qBittorrent ≥ 5.2 stays reachable with `errors.As`).
- `qbtapi.ErrNoLoginSession` — `Login` or `Logout` called with an authentication mode that has no login session (see [Authentication](#authentication)).

```go
if err := client.RenameTorrent(ctx, hash, ""); err != nil {
	var httpErr qbtapi.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusConflict {
		fmt.Println("rename refused:", httpErr.Message)
	}
}
switch err := client.Login(ctx); {
case errors.Is(err, qbtapi.ErrCredentialsRejected):
	fmt.Println("the server no longer accepts these credentials")
case errors.Is(err, qbtapi.ErrNoLoginSession):
	fmt.Println("this authentication mode has no login session")
}
```

## Development and testing

`go test ./...` without any environment variable only runs the offline tests (and the seed corpora of the fuzz tests, and compiles the examples). The integration tests run against a real server; `scripts/test-matrix.sh` (bash, Docker, curl and Go) starts one official `qbittorrentofficial/qbittorrent-nox` container per supported version, provisions it and runs the whole suite against each, with the race detector, then prints a PASS/FAIL summary:

```bash
scripts/test-matrix.sh                 # every supported version, one after the other
scripts/test-matrix.sh 5.2.4           # a single version (or several: 5.0.0 5.3.1)
scripts/test-matrix.sh -j              # every version in parallel
scripts/test-matrix.sh 5.3.1 -- -run TestTorrentsDomain   # extra `go test` arguments after --
scripts/test-matrix.sh -k 5.3.1        # keep the container afterwards (prints how to remove it)
scripts/test-matrix.sh --strict        # also fail on any skipped test that is not a version gate
scripts/test-matrix.sh --no-internet   # without internet access: the servers on an internal Docker network (see -h)
scripts/release-check.sh               # the offline release checks: gofmt, vet (also 32-bit), -race, linux/amd64 and linux/386 runs
```

The suite needs no internet access: each server starts without DHT, LSD, PeX, port forwarding nor peer country resolution, and its container holds every fixture the tests use (from `testdata/`): an SMTP sink, an HTTP tracker, an HTTP server of `.torrent` files and RSS feeds, and a second qBittorrent instance seeding the test torrents of `testdata/torrents/`.

The summary lists the skipped tests of each version: a "version gate" (the server version lacks the feature the test covers) or "unexpected" (anything else, e.g. a missing fixture); `--strict` fails a version on an unexpected skip. A test skips for a version gate with `skipVersionGate`; every other failure condition fails the test.

For each version the script sets the variables the tests read: `QBT_ADDR` (a localhost port from `QBT_MATRIX_BASE_PORT`, default 18480, +1 per version), `QBT_USER` / `QBT_PASS` (the temporary WebUI password of the container), and the optional fixtures `QBT_TEST_CREATOR_SOURCE` (a file for the torrent creator), `QBT_TEST_SEARCH_PLUGIN` / `QBT_TEST_SEARCH_PLUGIN_2` (two offline search plugins; the slow one of the setup, `qbtapi_slow.py`, is installed from the folder of the first to stop a running search), `QBT_TEST_SMTP_SERVER` / `QBT_TEST_SMTP_SPOOL` (the SMTP sink), `QBT_TEST_TRACKER` / `QBT_TEST_TRACKER_SPOOL` (the HTTP tracker, recording the announces), `QBT_TEST_FIXTURES_URL` (the HTTP server of `.torrent` files and RSS feeds), `QBT_TEST_SEEDER` (the seeding qBittorrent instance) and `QBT_TEST_INVALID_IP_FILTER` (a file the server fails to load as an IP filter), and `QBT_TEST_LATEST_VERSION` (the newest version of the matrix, which must be `LatestTestedQBittorrentVersion`). Logs go to a new directory under `$TMPDIR` (printed at start), and the containers are removed on exit unless `-k` is given.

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
- [x] Remove torrent tags (`RemoveTorrentTags`; `ClearTorrentTags` removes every tag)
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
- [x] Download torrent file, by index or by path (`DownloadTorrentContentFile`, `DownloadTorrentContentFileByPath`: a file of the torrent content; not documented in the wiki, qBittorrent ≥ 5.3)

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
