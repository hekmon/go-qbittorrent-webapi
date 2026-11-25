# Changelog

All notable changes to this library are documented in this file. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the library follows
[Semantic Versioning](https://semver.org/spec/v2.0.0.html) with Go [semantic import versioning](https://go.dev/ref/mod#major-version-suffixes)
(v2 and later live under a `/vN` module path).

## [2.0.0] - Unreleased

v2 fixes the v1 bugs against qBittorrent v5 servers, covers every endpoint of qBittorrent 5.0 to 5.3 (documented in
the wiki or not), adds the API key, Basic and no-auth modes, and decodes the API into Go types. It is a breaking
release: read the [migration guide](#migration-guide-v1--v2) below.

### Supported servers

| | qBittorrent | WebAPI | Constant |
|---|---|---|---|
| Minimum supported | 5.0.0 | 2.11.2 | `MinSupportedQBittorrentVersion`, `MinSupportedWebAPIVersion` |
| Newest tested | 5.3.1 | 2.16.2 | `LatestTestedQBittorrentVersion`, `LatestTestedWebAPIVersion` |

- The test suite runs against **5.0.0, 5.1.2, 5.2.4 and 5.3.1** (one per v5 minor release) with
  [`scripts/test-matrix.sh`](scripts/test-matrix.sh): one official `qbittorrentofficial/qbittorrent-nox` Docker
  container per version, provisioned with the fixtures of `testdata/`, then a per-version PASS/FAIL summary. Run
  `scripts/test-matrix.sh 5.2.4` for a single version; see the README "Development and testing" section.
- Methods and fields added by a later release say so in their godoc ("qBittorrent ≥ 5.2"). The library never
  gates a method on the server version: an older server answers with a `404`, returned as an `HTTPError`.
- The endpoints and keys the wiki does not document were taken from the qBittorrent sources and their
  `WebAPI_Changelog.md`, which are authoritative where the wiki lags.

### Migration guide (v1 → v2)

Every breaking change of the exported API between v1.0.0 and v2.0.0, by domain. "Behaviour" rows keep their
signature but decode, encode or act differently. Where a v1 string or int field became a named type (enum), a
comparison with an untyped constant (`job.Status == "Running"`) still compiles; an assignment to a `string` or
`int` variable needs a conversion or the new constants.

#### Module, client and authentication

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `import "github.com/hekmon/go-qbittorrent-webapi"` | `import qbtapi "github.com/hekmon/go-qbittorrent-webapi/v2"` | Go semantic import versioning: update every import path, then `go get github.com/hekmon/go-qbittorrent-webapi/v2`. |
| `New(endpoint, user, password, opts...)` | `New(endpoint, auth, opts...)` | Pass `qbtapi.PasswordAuth(user, password)` for the v1 behaviour, or `APIKeyAuth`, `BasicAuth`, `NoAuth`. |
| `New` accepted empty credentials | `PasswordAuth` / `BasicAuth` with an empty user or password make `New` fail | Behaviour. For a server that bypasses authentication (localhost or whitelisted subnet), use `qbtapi.NoAuth()`. |
| `APIReferenceVersion = "2.11.3"` | `MinSupportedQBittorrentVersion`, `MinSupportedWebAPIVersion`, `LatestTestedQBittorrentVersion`, `LatestTestedWebAPIVersion` | The old constant named a single wiki version; the library supports a range of servers. |
| `Login` always logged in with the credentials | `Login` returns `ErrNoLoginSession` (no request) with `APIKeyAuth` and `NoAuth` | Behaviour. Only `PasswordAuth` needs `Login`; `BasicAuth` may call it to check the credentials. |
| `Logout` always sent `auth/logout` | `Logout` returns `ErrNoLoginSession` (no request) with `APIKeyAuth` | Behaviour. The server refuses `auth/*` requests carrying an API key. |
| Automatic login on any `403` | Automatic login on `403` only with `PasswordAuth`, serialized between goroutines | Behaviour. With the other modes a `403` / `401` is returned as `HTTPError`; concurrent requests on an expired session trigger a single login. |
| Default `User-Agent: github.com/hekmon/go-qbittorrent-webapi` | `github.com/hekmon/go-qbittorrent-webapi/v2` | Behaviour, follows the module path. `WithUserAgent` still overrides it. |
| `202 Accepted` returned as `HTTPError(202)` | `202` is a success | Behaviour (qBittorrent ≥ 5.2 answers `202` to asynchronous operations, e.g. adding a torrent by URL). |

#### Errors

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `type HTTPError int` | `type HTTPError struct { StatusCode int; Message string }` | Carries the server message, which often explains the failure. Replace `int(httpErr)` / `httpErr == 409` with `httpErr.StatusCode`; keep `errors.As(err, &httpErr)` with a `HTTPError` value. |
| `HTTPError.Error()`: `"409 Conflict"` | `"409 Conflict: Incorrect torrent name"` | Behaviour: the trimmed server body is appended when it says more than the status text. Do not parse the error string, read `StatusCode`. |

`InternalError` is unchanged. `ErrNoLoginSession` is new (see above).

#### Torrent management

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `AddNewTorrents(...) (err error)` | `AddNewTorrents(...) (result AddNewTorrentsResult, err error)` | qBittorrent ≥ 5.2 returns a summary (added, pending, failed counts and IDs); it stays zero on older servers. |
| `AddNewTorrents` returned nil when the server answered `"Fails."` | Returns an error when nothing was added (`"Fails."` on ≤ 5.1, a `409 HTTPError` on ≥ 5.2); a partial failure returns nil and `result.FailureCount > 0` | Behaviour: v1 reported failed adds as successes. |
| `AddNewTorrentsOptions.Paused` | `AddNewTorrentsOptions.Stopped` | v5 renamed the parameter to `stopped`: v1 sent `paused`, which v5 ignores. |
| `AddNewTorrentsOptions.RootFolder` | `AddNewTorrentsOptions.ContentLayout` (`ContentLayoutOriginal`, `ContentLayoutSubfolder`, `ContentLayoutNoSubfolder`) | `root_folder` is ignored by v5; `true` ≈ `ContentLayoutSubfolder`, `false` ≈ `ContentLayoutNoSubfolder`. |
| `AddNewTorrentsOptions.SkipChecking` sent `skip_checking` | Sent as both `skip_checking` and `seedMode` | Behaviour: qBittorrent ≥ 5.3 only reads `seedMode`. No code change. |
| `AddPeers(...) (err error)` | `AddPeers(...) (results map[string]AddPeersResult, err error)` | The server reports, per torrent hash, how many peers were added or failed. |
| `AddTrackers(ctx, hash string, urls []string)` | `AddTrackers(ctx, hashes []string, tiers [][]string)` | Several torrents (qBittorrent ≥ 5.2) and explicit tiers: `AddTrackers(ctx, []string{hash}, [][]string{urls})` sends the v1 request. |
| `RemoveTrackers(ctx, hash string, urls []string)` | `RemoveTrackers(ctx, hashes []string, urls []string)` | Several torrents (qBittorrent ≥ 5.2): wrap the hash in a slice. |
| `EditTracker(ctx, hash, origUrl, newUrl string)` | `EditTracker(ctx, hash, trackerURL string, edit TrackerEdit)` | Also changes the tier (qBittorrent ≥ 5.2): `EditTracker(ctx, hash, old, TrackerEdit{NewURL: qbtapi.String(new)})`. Sends both `origUrl` and `url`, so it works on ≥ 5.2 (v1 failed there). |
| `ReannounceTorrents(ctx, hashes)` | `ReannounceTorrents(ctx, hashes, trackerURLs []string)` | Optionally only some trackers (qBittorrent ≥ 5.2): pass `nil` for the v1 behaviour. |
| `CreateCategory(ctx, category, savePath string)` | `CreateCategory(ctx, name string, options *CategoryOptions)` | Also the download path and, on qBittorrent ≥ 5.3, the share limits: `&CategoryOptions{SavePath: qbtapi.String(savePath)}`. |
| `EditCategory(ctx, category, savePath string)` | `EditCategory(ctx, name string, options *CategoryOptions)` | Same; on qBittorrent ≥ 5.3 only the non nil options change, older servers still require `SavePath`. |
| `SetTorrentShareLimits(ctx, hashes, ratioLimit float64, seedingTimeLimit, inactiveSeedingTimeLimit int)` | `SetTorrentShareLimits(ctx, hashes, limits ShareLimits)` | Durations instead of minute integers, plus the action (≥ 5.2) and mode (≥ 5.3) newer servers require (v1 failed there). Start from `qbtapi.GlobalShareLimits`: a zero `ShareLimits` means limits of 0. `-1` / `-2` are `NoRatioLimit` / `GlobalRatioLimit` and `NoSeedingTimeLimit` / `GlobalSeedingTimeLimit`. |
| `GetTorrentDownloadLimit` / `GetTorrentUploadLimit` → `map[string]int` | → `map[string]Speed` | Typed speeds: `0` (no limit) and `-1` (unknown hash) are `UnlimitedSpeedLimit`. |
| `SetFilePriority(ctx, hash, ids, priority int)` | `SetFilePriority(ctx, hash, ids, priority FilePriority)` | Use `FilePriorityIgnored` (0), `FilePriorityNormal` (1), `FilePriorityHigh` (6), `FilePriorityMaximum` (7). |
| `TorrentContent.Priority int` | `TorrentContent.Priority FilePriority` | Same values, typed. |
| `TorrentContent.Size int64` | `TorrentContent.Size cunits.Bits` | Typed size: use `.Bytes()` for the byte count. |
| `TorrentTracker.URL *url.URL` | `TorrentTracker.URL string` | The DHT / PeX / LSD pseudo-entries are not URLs, and v1 re-encoded them (`%2A%2A%20%5BDHT%5D...`). Compare with `TorrentTrackerDHT`, `TorrentTrackerPeX`, `TorrentTrackerLSD`; `url.Parse` the others if needed. |
| `TorrentStatePausedDownloading` (`pausedDL`), `TorrentStatePausedUploading` (`pausedUP`) | `TorrentStateStoppedDownloading` (`stoppedDL`), `TorrentStateStoppedUploading` (`stoppedUP`) | v5 renamed the states: v1 never matched a stopped torrent. |
| `TorrentStateAllocating` | removed | No v5 server sends `allocating`. |
| `TorrentInfos.MaxSeedingTime`, `TorrentInfos.SeedingTimeLimit` | Same fields, decoded as minutes | Behaviour: the server sends minutes, v1 read seconds (limits 60x too short). `-1` / `-2` are `NoSeedingTimeLimit` / `GlobalSeedingTimeLimit` (minutes). |
| Timestamps of `TorrentInfos` / `TorrentGenericProperties` decoded with `time.Unix` | `-1` / `0` ("never", "unknown") decode to the zero `time.Time` | Behaviour: test `IsZero()` instead of comparing with 1970 (e.g. `CompletionOn`, `SeenComplete`, `LastSeen`, `CompletionDate`, `CreationDate`). |
| Sizes `-1` (metadata missing) decoded as is | `0` | Behaviour (`TotalSize`, `PieceSize`, ... while a magnet fetches its metadata). |
| `TorrentInfos.DownloadSpeedLimit` / `UploadSpeedLimit`: `0` decoded as a 0 B/s `Speed` | `UnlimitedSpeedLimit` | Behaviour: the torrent list sends `0` for "no limit"; test `Unlimited()`. |
| `TorrentGenericProperties.DownloadSpeedAvg` / `UploadSpeedAvg`: `-1` decoded as `UnlimitedSpeedLimit` | `0` | Behaviour: `-1` means "not computable yet", not "unlimited". Every other rate decodes `-1` to `0` too. |
| `TorrentInfos.Private`, `TorrentGenericProperties.Private` read `isPrivate` | Read `private` (falls back to `is_private` / `isPrivate`) | Behaviour: v5 does not send `isPrivate`, v1 always reported `false`. |

#### Sync

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `GetMainData(ctx, rid) (SyncMainData, error)` | `GetMainData(ctx, rid) (MainDataDelta, error)` | v1 decoded the partial updates (`rid` > 0) into full structs: absent keys became zero values. A delta has pointer fields (`nil` = unchanged). To follow the server state, prefer `SyncMainData(ctx, &state)` with a `MainData` value, which merges the deltas. |
| `GetTorrentPeersData(ctx, hash, rid) (SyncTorrentPeersData, error)` | `GetTorrentPeersData(ctx, hash, rid) (TorrentPeersDelta, error)` | Same; prefer `SyncTorrentPeers(ctx, &peers)` with a `TorrentPeers` value (set its `Hash`). |
| `type SyncMainData` (`RID`, `FullUpdate`, `Torrents map[string]TorrentInfos`, `TorrentsRemoved`, `Categories map[string]Category`, `CategoriesRemoved`, `Tags`, `TagsRemoved`, `ServerState SyncServerState`) | `type MainDataDelta` (same keys, `Torrents map[string]TorrentInfosDelta`, `Categories map[string]CategoryDelta`, `ServerState *ServerStateDelta`, plus `Trackers`, `TrackersRemoved`) and the merged state `type MainData` | Read the merged objects from `MainData.Torrents` / `Categories` / `ServerState` (`Hash` and `Name` are filled from the map keys). |
| `type SyncServerState` (embedded `GlobalTransferInfo`, `Queueing`, `RefreshInterval int`, `UseAltSpeedLimits`) | `type ServerState` (flat fields, a superset of `GlobalTransferInfo`) and `type ServerStateDelta` | The transfer fields are renamed as in `GlobalTransferInfo` (see Transfer); `RefreshInterval` is a `time.Duration` (milliseconds on the wire). |
| `type SyncTorrentPeersData` (`RID`, `FullUpdate`, `Peers map[string]TorrentPeerData`, `PeersRemoved`) | `type TorrentPeersDelta` (`Peers map[string]TorrentPeerDelta`, plus `ShowFlags`) and the merged state `type TorrentPeers` | As above. |
| `type TorrentPeerData` | `type TorrentPeer` (and `TorrentPeerDelta`) | Renamed. `Client`, `Connection`, `Country`, `CountryCode`, `Flags`, `FlagsDesc`, `IP`, `Port`, `Progress` and `Relevance` keep their name and type; the others are typed, see the next rows. |
| `TorrentPeerData.DlSpeed int`, `UpSpeed int` | `TorrentPeer.DownloadSpeed Speed`, `UploadSpeed Speed` | Typed speeds. |
| `TorrentPeerData.Downloaded int`, `Uploaded int` | `TorrentPeer.Downloaded cunits.Bits`, `Uploaded cunits.Bits` | Typed sizes. |
| `TorrentPeerData.Files string` | `TorrentPeer.Files []string` | The server sends a newline-separated list. |

#### Application and preferences

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `type ProxyType int8` with `ProxyDisabled`, `ProxyHTTPNoAuth`, `ProxyHTTPAuth`, `ProxySOCKS5NoAuth`, `ProxySOCKS5Auth`, `ProxySOCKS4NoAuth` | `type ProxyType string` with `ProxyTypeNone`, `ProxyTypeHTTP`, `ProxyTypeSOCKS5`, `ProxyTypeSOCKS4` | Every v5 server sends and accepts the type name; authentication is the separate `ProxyAuthEnabled` preference: `ProxyHTTPAuth` → `ProxyTypeHTTP` + `ProxyAuthEnabled: qbtapi.Bool(true)`. |
| `ProxyType.String`, `ProxyType.MarshalJSON`, `ProxyType.UnmarshalJSON` | removed | The string value is its own representation. |
| `MaxRatioActPauseTorrent`, `MaxRatioActRemoveTorrent` | `MaxRatioActStop`, `MaxRatioActRemove` (plus `MaxRatioActEnableSuperSeeding`, `MaxRatioActRemoveWithContent`) | Renamed after the v5 actions, same values (0, 1). |
| `type DynDNSService uint8` | `type DynDNSService int8` | The server uses `-1` (`DynDNSNone`) for an invalid configuration. |
| `ApplicationPreferences.AutoDeleteMode *int` | `*TorrentFileAutoDeleteMode` | Typed: `TorrentFileAutoDeleteNever`, `TorrentFileAutoDeleteIfAdded`, `TorrentFileAutoDeleteAlways` (same values 0, 1, 2). |
| `ApplicationPreferences.ScanDirs map[string]any` | `*map[string]any` | `omitempty` dropped an empty map: a pointer to an empty map now removes every watched folder, `nil` leaves them unchanged. |
| `ApplicationPreferences.CreateSubfolderEnabled` | `TorrentContentLayout *ContentLayout` | Key removed from v5 (`create_subfolder_enabled`). |
| `ApplicationPreferences.StartPausedEnabled` | `AddStoppedEnabled *bool` | Key renamed in v5 (`add_stopped_enabled`). |
| `ApplicationPreferences.EnableOSCache` | `DiskIOReadMode *DiskIOReadMode`, `DiskIOWriteMode *DiskIOWriteMode` | Key removed from v5 (`enable_os_cache`). |
| `ApplicationPreferences.ProxyTorrentsOnly` | `ProxyBittorrent`, `ProxyPeerConnections`, `ProxyRSS`, `ProxyMisc` | Key removed from v5 (`proxy_torrents_only`). |
| `Cookie.ExpirationDate`: `-1` decoded as 1969-12-31 | Zero `time.Time` for a session cookie; a zero date is not sent | Behaviour: the server read v1's `-1` back as a 1969 (expired) date. |

The numeric preferences keep their raw types; their comments now give the unit read in the server sources (e.g.
`DlLimit`, `UpLimit`, `AltDlLimit`, `AltUpLimit` are bytes/s and `0` means no limit, not KiB/s and `-1` as v1 said).

#### Transfer

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `GlobalTransferInfo.DlInfoSpeed int`, `UpInfoSpeed int` | `DownloadSpeed Speed`, `UploadSpeed Speed` | Typed speeds (`-1` decodes to `0`). |
| `GlobalTransferInfo.DlInfoData int`, `UpInfoData int` | `DownloadedSession cunits.Bits`, `UploadedSession cunits.Bits` | Typed sizes. |
| `GlobalTransferInfo.DlRateLimit int`, `UpRateLimit int` | `DownloadSpeedLimit Speed`, `UploadSpeedLimit Speed` | Typed limits: `0` (no limit) is `UnlimitedSpeedLimit`. |
| `GlobalTransferInfo.ConnectionStatus string` | `ConnectionStatus ConnectionStatus` | `ConnectionStatusConnected`, `ConnectionStatusFirewalled`, `ConnectionStatusDisconnected`. |
| `GetGlobalDownloadLimit` / `GetGlobalUploadLimit` → `int` (0 if unlimited) | → `Speed` | `UnlimitedSpeedLimit` when no limit is applied. |
| `SetGlobalDownloadLimit` / `SetGlobalUploadLimit(ctx, limit int)` | `(ctx, limit Speed)` | `qbtapi.GetSpeedFromBytes(n)` converts a byte count; `UnlimitedSpeedLimit` (or 0) removes the limit. |

#### Log

No signature change. Behaviour: a `Timestamp` of `0` or less decodes to the zero `time.Time`; `LogEntry` and
`PeerLogEntry` gained the `MarshalJSON` paired with their `UnmarshalJSON`.

#### RSS

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `type RSSItems map[string]interface{}` and `GetAllRSSItems(ctx, withData) (RSSItems, error)` | `type RSSFolder map[string]RSSItem` and `GetAllRSSItems(ctx, withData) (RSSFolder, error)` | A typed tree: each `RSSItem` is a feed (`Feed *RSSFeed`, test `IsFeed()`) or a folder (`Folder RSSFolder`). |
| `AddRSSFeed(ctx, url string, path *string)` | `AddRSSFeed(ctx, url string, options *AddRSSFeedOptions)` | `&AddRSSFeedOptions{Path: path}`; also `RefreshInterval` (qBittorrent ≥ 5.2). |
| `RSSAutoDownloadingRule.AddPaused bool` | `*bool` | `nil` means "use the global setting" (v1 always sent `false`). |
| `RSSAutoDownloadingRule.LastMatch string` | `time.Time` | Parsed from RFC 2822, zero if never matched. |
| `SetRSSAutoDownloadingRule` sent the legacy rule fields only | Rules carry `TorrentParams` (every rule read from the server has it) | Behaviour: when `TorrentParams` is non nil the server ignores the legacy `SavePath`, `AssignedCategory`, `AddPaused` and `TorrentContentLayout`: edit `TorrentParams`, or set it to `nil`. |

#### Search

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `StartSearch(ctx, pattern, plugins, category string)` | `StartSearch(ctx, pattern string, plugins []string, category string)` | A list of plugin names, or `[]string{qbtapi.SearchPluginsAll}` / `SearchPluginsEnabled`; `SearchCategoryAll` for every category. |
| `SearchJob.Status string`, `SearchResults.Status string` | `SearchJobStatus` | `SearchJobStatusRunning`, `SearchJobStatusStopped`. |
| `SearchResult.FileSize int64` | `cunits.Bits` | Typed size; `-1` (unknown) decodes to `0`. |

#### Helpers

No breaking change: `String`, `Int`, `Bool`, `Speed`, `UnlimitedSpeedLimit` and `GetSpeedFromBytes` are unchanged.

### Added

- **Authentication modes**: `PasswordAuth` (v1 behaviour), `APIKeyAuth` (WebUI API key, qBittorrent ≥ 5.2),
  `BasicAuth` (HTTP Basic, qBittorrent ≥ 5.2), `NoAuth` (server side bypass); `ErrNoLoginSession`. `Auth` and
  `*Client` print without secrets (`String`, `GoString`). A `Client` is documented and tested as safe for
  concurrent use.
- **Endpoints** (none of them in the wiki; minimum qBittorrent version in parentheses):
  - Application: `GetDirectoryContent` (5.0) and `GetDirectoryContentWithMetadata` (5.2), `GetNetworkInterfaces`,
    `GetNetworkInterfaceAddresses`, `SendTestEmail` (5.0), `GetProcessInfo`, `RotateAPIKey`, `DeleteAPIKey` (5.2),
    `GetFreeSpaceAtPath` (5.3).
  - Transfer: `SetAlternativeSpeedLimitsState` (5.0), `GetSpeedLimits`, `SetSpeedLimits`, `PauseSession`,
    `ResumeSession` (5.3).
  - Torrents: `GetTorrentCount`, `ExportTorrent`, `SetTorrentSavePath`, `SetTorrentDownloadPath`,
    `GetTorrentSSLParameters`, `SetTorrentSSLParameters` (5.0); `SetTorrentTags`, `AddTorrentWebSeeds`,
    `EditTorrentWebSeed`, `RemoveTorrentWebSeeds` (5.1); `SetTorrentComment`, `FetchTorrentMetadata`,
    `ParseTorrentMetadata`, `SaveTorrentMetadata`, `GetTorrentPiecesAvailability` (5.2); `DownloadTorrentFile`,
    `DownloadTorrentFileByPath` (5.3, streamed `io.ReadCloser`).
  - Sync: `SyncMainData` and `SyncTorrentPeers` (fetch and merge into a `MainData` / `TorrentPeers` state).
  - RSS: `SetRSSFeedURL` (5.0), `SetRSSFeedRefreshInterval` (5.2), `CloneRSSAutoDownloadingRule`,
    `ExportRSSAutoDownloadingRules`, `ImportRSSAutoDownloadingRules` (5.3).
  - Search: `DownloadSearchResult` (5.0).
  - Torrent creator domain (5.0): `AddTorrentCreatorTask`, `GetTorrentCreatorTasks`, `GetTorrentCreatorTask`,
    `GetTorrentCreatorTaskFile`, `DeleteTorrentCreatorTask`.
  - Client data domain (5.2): `LoadClientData`, `StoreClientData`.
- **Types and options**: `AddNewTorrentsResult`, `AddPeersResult`, `AddRSSFeedOptions`, `CategoryOptions`,
  `TrackerEdit`, `ShareLimits` and `GlobalShareLimits`; the sync deltas (`MainDataDelta`, `TorrentInfosDelta`,
  `CategoryDelta`, `CategoryDownloadPath`, `ServerStateDelta`, `TorrentPeersDelta`, `TorrentPeerDelta`, each with
  `ApplyTo`) and states (`MainData`, `TorrentPeers`, with `Apply`); `ServerState`, `SpeedLimits`, `ProcessInfo`,
  `NetworkInterface`, `DirectoryEntry`, `TorrentMetadata` (+ `MagnetURI()`), `TorrentMetadataInfo`,
  `TorrentMetadataFile`, `TorrentMetadataTracker`, `TorrentSSLParameters`, `TorrentTrackerEndpoint`,
  `RSSFolder` / `RSSItem` / `RSSFeed` / `RSSArticle` / `RSSTorrentParams`, `TorrentCreatorTask`,
  `TorrentCreatorTaskOptions`.
- **Enums** (each with `Ptr()`, numeric ones with `String()`): `ConnectionStatus`, `ContentLayout`,
  `DirectoryContentMode`, `DirectoryEntryType`, `DiskIOType`, `DiskIOReadMode`, `DiskIOWriteMode`, `FilePriority`,
  `ResumeDataStorageType`, `SMTPEncryptionType`, `SearchJobStatus`, `ShareLimitAction`, `ShareLimitsMode`,
  `StopCondition`, `TorrentContentRemoveOption`, `TorrentCreatorTaskStatus`, `TorrentFileAutoDeleteMode`,
  `TorrentFormat`, `TorrentOperatingMode`; new values `TorrentStateForcedMetadataDownloading`,
  `TorrentTrackerError`, `TorrentTrackerUnreachable`, `FilterStateChecking`, `FilterStateMoving`, `DynDNSNone`;
  `Ptr()` on `TorrentState` and `TorrentTrackerStatus`; `String()` and `Ptr()` on `LogMessageType`.
- **Constants**: the supported-version constants, `AllTorrents` (every torrent), `InfiniteETA`, the share limit
  sentinels (`NoRatioLimit`, `GlobalRatioLimit`, `NoSeedingTimeLimit`, `GlobalSeedingTimeLimit`), the tracker
  pseudo-entries (`TorrentTrackerDHT`, `TorrentTrackerPeX`, `TorrentTrackerLSD`), `SearchPluginsAll`,
  `SearchPluginsEnabled`, `SearchCategoryAll`.
- **Helpers**: `Int64`, `Float64`, `Duration` (pointer helpers).
- **Fields**: every preference key sent by qBittorrent 5.0 to 5.3 (106 new `ApplicationPreferences` fields, with
  their version notes); new `AddNewTorrentsOptions` (`DownloadPath`, `UseDownloadPath`, `Stopped`, `AddToTopOfQueue`,
  `StopCondition`, `ContentLayout`, `InactiveSeedingTimeLimit`, `ShareLimitAction`, `ShareLimitsMode`, `Forced`,
  `FilePriorities`, `Downloader`, `SSLParameters`), `ListFilters` (`Private`, `IncludeFiles`, `IncludeTrackers`),
  `Category` (download path and share limits), `TorrentInfos`, `TorrentGenericProperties`, `TorrentTracker`,
  `GlobalTransferInfo`, `SearchJob`, `SearchResult` and `RSSAutoDownloadingRule` fields sent by v5 servers.
- Package documentation (`doc.go`), compiled README examples (`example_test.go`), offline regression tests of
  captured payloads, and the Docker test matrix (`scripts/test-matrix.sh`, `testdata/`).

### Fixed

- `SetApplicationPreferences` and `SetCookies` sent their JSON payload without URL encoding: values containing
  `+`, `&` or `%` (passwords, paths, cookie values) reached the server corrupted.
- `AddNewTorrents` sent the pre-v5 parameter names: `Paused` (`paused`) and `RootFolder` (`root_folder`) were
  ignored by every v5 server, `SkipChecking` by qBittorrent ≥ 5.3 (`seedMode`).
- `AddNewTorrents` reported a refused add (`"Fails."`) as a success, and failed on the `202 Accepted` of
  qBittorrent ≥ 5.2.
- `Private` was always `false` (v5 sends `private` / `is_private`, not `isPrivate`; the `is_private` fallback
  committed after v1.0.0 was never released).
- Torrent states: the v5 `stoppedDL`, `stoppedUP` and `forcedMetaDL` states had no constant, while the
  `pausedDL` / `pausedUP` / `allocating` constants never matched.
- `TorrentInfos.MaxSeedingTime` and `SeedingTimeLimit` were 60 times too short (minutes read as seconds).
- `EditTracker` failed on qBittorrent ≥ 5.2 (`url` parameter) and `SetTorrentShareLimits` on ≥ 5.2 / 5.3
  (required `shareLimitAction` / `shareLimitsMode`).
- Sentinel values: "never" timestamps decoded as 1969/1970 dates, sizes as `-1` bytes, "not computable" average
  speeds as unlimited, "no limit" limits (`0`) as 0 B/s, session cookies as expired.
- `TorrentTracker` URLs were re-encoded by `url.Parse` (the DHT / PeX / LSD pseudo-entries became
  `%2A%2A%20%5BDHT%5D...`).
- Marshaling: `json.Marshal` of a zero `TorrentInfos` / `TorrentTracker` / `TorrentWebSeed` panicked on the nil
  URL, and values (not pointers) of `TorrentInfos`, `TorrentGenericProperties`, `TorrentTracker` and
  `TorrentWebSeed` skipped the custom `MarshalJSON` (pointer receivers): every `MarshalJSON` now has a value
  receiver and handles zero values.
- Sync partial updates (`rid` > 0) were decoded into full structs, so absent keys looked like zero values.
- Concurrent requests on an expired session each triggered their own login.
- Preference comments gave wrong units (e.g. speed limits in KiB/s instead of bytes/s); obsolete v4 keys were
  mapped and many v5 keys missing.

### Removed

- `APIReferenceVersion` (see the supported-version constants).
- `TorrentStateAllocating`, `TorrentStatePausedDownloading`, `TorrentStatePausedUploading`.
- `MaxRatioActPauseTorrent`, `MaxRatioActRemoveTorrent` (renamed).
- `ProxyDisabled`, `ProxyHTTPNoAuth`, `ProxyHTTPAuth`, `ProxySOCKS5NoAuth`, `ProxySOCKS5Auth`, `ProxySOCKS4NoAuth`,
  and the `String`, `MarshalJSON`, `UnmarshalJSON` methods of `ProxyType`.
- `AddNewTorrentsOptions.Paused`, `AddNewTorrentsOptions.RootFolder`.
- `ApplicationPreferences.CreateSubfolderEnabled`, `StartPausedEnabled`, `EnableOSCache`, `ProxyTorrentsOnly`.
- `GlobalTransferInfo.DlInfoSpeed`, `DlInfoData`, `DlRateLimit`, `UpInfoSpeed`, `UpInfoData`, `UpRateLimit`
  (renamed and typed).
- `SyncMainData`, `SyncServerState`, `SyncTorrentPeersData`, `TorrentPeerData` (replaced by the delta and state
  types).
- `RSSItems` (replaced by `RSSFolder`).

## [1.0.0] - 2026-06-05

### Added

- The remaining documented endpoints of the qBittorrent v5 WebAPI: the rest of torrent management and the
  transfer, log, sync, RSS and search domains.
- Functional options for `New`: `WithHTTPClient`, `WithUserAgent` (replacing the `customHTTPClient` argument).
- `Ptr()` helpers on the enum types (explicit values instead of `iota`); `ProxyType` accepts the integer and the
  string encodings.
- Integration tests and `AGENTS.md`.

### Fixed

- `SetCookies`, `204 No Content` responses, tag parsing, and the request body reset before the automatic re-login.

## [0.1.1] - 2025-10-01

### Changed

- `UnlimitedSpeedLimit` is exported.

## [0.1.0] - 2025-10-01

### Added

- First release: authentication, application (versions, build info, preferences, default save path, cookies,
  shutdown) and torrent management (list, generic properties, trackers, add, delete).

[2.0.0]: https://github.com/hekmon/go-qbittorrent-webapi/compare/v1.0.0...v2.0.0
[1.0.0]: https://github.com/hekmon/go-qbittorrent-webapi/compare/v0.1.1...v1.0.0
[0.1.1]: https://github.com/hekmon/go-qbittorrent-webapi/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/hekmon/go-qbittorrent-webapi/releases/tag/v0.1.0
