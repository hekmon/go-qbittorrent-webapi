# qBittorrent Web API

[![Go Reference](https://pkg.go.dev/badge/github.com/hekmon/go-qbittorrent-webapi.svg)](https://pkg.go.dev/github.com/hekmon/go-qbittorrent-webapi)

Golang bindings for [qBittorrent v5 Web API](https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)).

## Installation

```bash
go get -u github.com/hekmon/go-qbittorrent-webapi
```

## Usage

```go
package main

import (
	"context"
	"fmt"
	"net/url"
	"time"

	qbtapi "github.com/hekmon/go-qbittorrent-webapi"
)

func main() {
	// Parse endpoint
	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		panic(err)
	}
	client, err := qbtapi.New(endpoint, "admin", "password")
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
	fmt.Printf("qBittorrent API version: %s\n", apiVersion)
	buildInfos, err := client.GetBuildInfo(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent build info: %+v\n", buildInfos)

	// App prefs
	appPrefs, err := client.GetApplicationPreferences(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent application preferences:\n%s\n\n", appPrefs)
	prefs := qbtapi.ApplicationPreferences{
		AlternativeWebuiEnabled: qbtapi.Bool(true),
	}
	fmt.Println(prefs)
	err = client.SetApplicationPreferences(context.TODO(), prefs)
	if err != nil {
		panic(err)
	}
	fmt.Println("Prefs set.")
	appPrefs, err = client.GetApplicationPreferences(context.TODO())
	if err != nil {
		panic(err)
	}
	fmt.Printf("qBittorrent new application preferences:\n%s\n\n", appPrefs)

	// Torrents listing
	torrents, err := client.GetTorrentList(context.TODO(), &qbtapi.ListFilters{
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
	files, err := qbtapi.ReadTorrentsFiles([]string{"/mnt/d/Downloads/ubuntu-25.04-desktop-amd64.iso.torrent"})
	if err != nil {
		panic(err)
	}
	trURL, err := url.Parse("https://releases.ubuntu.com/25.04/ubuntu-25.04-live-server-amd64.iso.torrent")
	if err != nil {
		panic(err)
	}
	result, err := client.AddNewTorrents(context.TODO(), files, []*url.URL{trURL}, &qbtapi.AddNewTorrentsOptions{
		Stopped:       qbtapi.Bool(true),
		ContentLayout: qbtapi.ContentLayoutSubfolder.Ptr(),
	})
	if err != nil {
		panic(err)
	}
	// the summary is only filled by qBittorrent >= 5.2 (older servers stay at zero values)
	fmt.Printf("torrents added: %d added, %d pending, %d failed\n", result.SuccessCount, result.PendingCount, result.FailureCount)
	time.Sleep(3 * time.Second)

	// List all torrents for deletion
	torrents, err = client.GetTorrentList(context.TODO(), nil)
	if err != nil {
		panic(err)
	}
	hashes := make([]string, len(torrents))
	for index, torrent := range torrents {
		hashes[index] = torrent.Hash
	}
	if err = client.DeleteTorrents(context.TODO(), hashes, true); err != nil {
		panic(err)
	}
	fmt.Printf("Deleted %d torrents\n", len(hashes))

	// etc...
}
```

## Optional fields

Many API structs use pointers for optional fields. Use the provided helpers to create them:

```go
prefs := qbtapi.ApplicationPreferences{
    SavePath:        qbtapi.String("/downloads"),
    MaxActiveUploads: qbtapi.Int(3),
    QueueingEnabled: qbtapi.Bool(true),
}
```

## Share limits

A zero `qbtapi.ShareLimits` means "limits of 0" (the limit action triggers immediately). Start from `qbtapi.GlobalShareLimits` and override what you need; the `No*Limit` / `Global*Limit` constants express "no limit" and "use the global limit":

```go
limits := qbtapi.GlobalShareLimits
limits.RatioLimit = 2
limits.SeedingTimeLimit = 48 * time.Hour
limits.InactiveSeedingTimeLimit = qbtapi.NoSeedingTimeLimit
limits.Action = qbtapi.ShareLimitActionStop // qBittorrent >= 5.2
err = client.SetTorrentShareLimits(ctx, []string{hash}, limits)
```

## Incremental sync

`GetMainData` returns the raw delta of the `sync/maindata` endpoint: after the first (full) response, only the changed keys are sent and the absent ones are `nil` pointers. To follow the server state, keep a `qbtapi.MainData` value and call `SyncMainData` once per poll: it requests the changes since the last response and merges them (new, changed and removed torrents, categories, tags, trackers and the server state). The zero value is ready for the first call.

```go
var state qbtapi.MainData
for range time.Tick(2 * time.Second) {
	delta, err := client.SyncMainData(ctx, &state)
	if err != nil {
		panic(err)
	}
	for hash := range delta.Torrents {
		torrent := state.Torrents[hash] // complete, merged TorrentInfos
		fmt.Printf("%s: %s %.1f%% %v\n", torrent.Name, torrent.State, torrent.Progress*100, torrent.DownloadSpeed)
	}
	for _, hash := range delta.TorrentsRemoved {
		fmt.Println("removed:", hash)
	}
}
```

The peers of a torrent work the same way with `qbtapi.TorrentPeers` (set its `Hash`) and `SyncTorrentPeers`.

## Client options

You can customize the underlying HTTP client or the User-Agent:

```go
customHTTP := &http.Client{Timeout: 30 * time.Second}
client, err := qbtapi.New(endpoint, "admin", "password",
    qbtapi.WithHTTPClient(customHTTP),
    qbtapi.WithUserAgent("my-app/1.0"),
)
```

## Error handling

The library returns wrapped errors. You can match two specific error types with `errors.As()`:

- `qbtapi.HTTPError` — unexpected HTTP status code. `StatusCode` holds the code and `Message` the (trimmed) body returned by the server, which often explains the failure (e.g. `409 Conflict: Incorrect torrent name`).
- `qbtapi.InternalError(string)` — states that should never happen (unsupported content type, invalid output pointer kind, etc.).

```go
if err = client.RenameTorrent(ctx, hash, ""); err != nil {
	var httpErr qbtapi.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusConflict {
		fmt.Println("rename refused:", httpErr.Message)
	}
}
```

## Endpoints implementation

All documented endpoints of the qBittorrent v5 Web API are implemented, plus the torrent management endpoints the wiki does not document (marked below with the first qBittorrent version that has them).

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
- [x] Get cookies
- [x] Set cookies
- [x] Get directory content, with metadata on qBittorrent ≥ 5.2 (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get network interfaces (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get network interface addresses (not documented in the wiki, qBittorrent ≥ 5.0)
- [x] Get process info (not documented in the wiki, qBittorrent ≥ 5.2)
- [x] Get free space at path (not documented in the wiki, qBittorrent ≥ 5.3)
- [ ] Send test e-mail (not documented in the wiki, qBittorrent ≥ 5.0)
- [ ] Rotate API key (not documented in the wiki, qBittorrent ≥ 5.2)
- [ ] Delete API key (not documented in the wiki, qBittorrent ≥ 5.2)

### Log

- [x] Get log
- [x] Get peer log

### Sync

- [x] Get main data
- [x] Get torrent peers data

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
- [x] Pause torrents
- [x] Resume torrents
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
- [x] Remove categories
- [x] Add torrent tags
- [x] Remove torrent tags
- [x] Get all tags
- [x] Create tags
- [x] Delete tags
- [x] Set automatic torrent management
- [x] Toggle sequential download
- [x] Set first/last piece priority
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
- [x] Download torrent file (not documented in the wiki, qBittorrent ≥ 5.3)

### RSS (experimental)

- [x] Add folder
- [x] Add feed
- [x] Remove item
- [x] Move item
- [x] Get all items
- [x] Mark as read
- [x] Refresh item
- [x] Set auto-downloading rule
- [x] Rename auto-downloading rule
- [x] Remove auto-downloading rule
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
- [x] Get search status
- [x] Get search results
- [x] Delete search
- [x] Get search plugins
- [x] Install search plugin
- [x] Uninstall search plugin
- [x] Enable search plugin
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
