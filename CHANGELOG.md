# Changelog

All notable changes to this library are documented in this file. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the library follows
[Semantic Versioning](https://semver.org/spec/v2.0.0.html) with Go [semantic import versioning](https://go.dev/ref/mod#major-version-suffixes)
(v2 and later live under a `/vN` module path).

## [2.0.0] - 2026-12-03

v2 fixes the v1 bugs against qBittorrent v5 servers, covers every endpoint of qBittorrent 5.0 to 5.3 (documented in
the wiki or not), adds the API key, Basic and no-auth modes, and decodes the API into Go types. It is a breaking
release: read the [migration guide](#migration-guide-v1--v2) below.

### Supported servers

| | qBittorrent | WebAPI | Constant (`Version`) |
|---|---|---|---|
| Minimum supported | 5.0.0 | 2.11.2 | `MinSupportedQBittorrentVersion`, `MinSupportedWebAPIVersion` |
| Newest tested | 5.3.1 | 2.16.2 | `LatestTestedQBittorrentVersion`, `LatestTestedWebAPIVersion` |

Compare them with the `Version` that `GetApplicationVersion` and `GetAPIVersion` return, through `Version.AtLeast` or
`Version.Compare` (numeric comparison: `"2.9"` is older than `"2.11"`).

- The test suite runs against **5.0.0, 5.1.2, 5.2.4 and 5.3.1** (one per v5 minor release) with
  [`scripts/test-matrix.sh`](scripts/test-matrix.sh): one official `qbittorrentofficial/qbittorrent-nox` Docker
  container per version, provisioned with the fixtures of `testdata/` (no test uses the internet: `--no-internet`
  runs the suite on an internal Docker network), then a per-version PASS/FAIL summary. Run
  `scripts/test-matrix.sh 5.2.4` for a single version, and `scripts/release-check.sh` for the offline release
  checks; see the README "Development and testing" section.
- Methods and fields added by a later release say so in their godoc ("qBittorrent ≥ 5.2"). The library never
  gates a method on the server version: an older server answers with a `404`, returned as an `HTTPError`. On
  qBittorrent ≤ 5.1 it is the bare `Not Found` of an unknown torrent hash too: compare the server version with the
  minimum version of the method to tell them apart (qBittorrent ≥ 5.2 answers `Endpoint does not exist`, in the
  language of the server).
- The endpoints and keys the wiki does not document were taken from the qBittorrent sources and their
  `WebAPI_Changelog.md`, which are authoritative where the wiki lags.

### Migration guide (v1 → v2)

Every breaking change of the exported API between v1.0.0 and v2.0.0, by domain. "Behaviour" rows keep their
signature but decode, encode or act differently. Where a v1 string or int field became a named type (enum), a
comparison with an untyped constant (`job.Status == "Running"`) still compiles; an assignment to a `string` or
`int` variable needs a conversion or the new constants.

v2 also renames methods and types after consistent rules (the methods acting on torrents carry `Torrent`, the RSS
ones `RSS`; `Get<Plural>` instead of `GetAll<Plural>`; `Delete` destroys a server object, `Remove` detaches something
from a torrent; no abbreviation; Go initialisms in upper case) and takes no pointer-to-primitive argument. The godoc
of a renamed method names the server action (e.g. `DeleteCategories` is `torrents/removeCategories`).

#### Module, client and authentication

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `import "github.com/hekmon/go-qbittorrent-webapi"` | `import qbtapi "github.com/hekmon/go-qbittorrent-webapi/v2"` | Go semantic import versioning: update every import path, then `go get github.com/hekmon/go-qbittorrent-webapi/v2`. |
| `New(endpoint, user, password, opts...)` | `New(endpoint, auth, opts...)` | Pass `qbtapi.PasswordAuth(user, password)` for the v1 behaviour, or `APIKeyAuth`, `BasicAuth`, `NoAuth`. |
| `New` accepted empty credentials | `PasswordAuth` / `BasicAuth` with an empty user or password make `New` fail | Behaviour. For a server that bypasses authentication (localhost or whitelisted subnet), use `qbtapi.NoAuth()`. |
| `APIReferenceVersion = "2.11.3"` | `MinSupportedQBittorrentVersion`, `MinSupportedWebAPIVersion`, `LatestTestedQBittorrentVersion`, `LatestTestedWebAPIVersion` (`Version` constants) | The old constant named a single wiki version; the library supports a range of servers. Compare them with `Version.AtLeast` / `Version.Compare`. |
| `GetApplicationVersion(ctx) (string, error)`: `"v5.3.1"` | `GetApplicationVersion(ctx) (Version, error)`: `"5.3.1"` | The `v` the server writes is dropped (`ParseVersion`), so that the result compares with the constants: `version.AtLeast("5.2")`. A `Version` converts to a `string` with `string(version)`. |
| `GetAPIVersion(ctx) (string, error)` | `GetAPIVersion(ctx) (Version, error)` | Canonical form: at least three numbers (`"2.12"` is `"2.12.0"`). Compare with `AtLeast` / `Compare`, not as strings (`"2.9"` < `"2.11"`). |
| `New` accepted any URL | `New` refuses an endpoint that is not `http` / `https`, has no host, carries user info (`http://user:pass@host`) or holds the API path (`/api/v2` ending its path, in any case, or followed by an API scope: `/api/v2/auth/login`) | Behaviour. User info was sent as Basic credentials with every request (each rejected attempt counts towards the server ban of the client IP): pass the credentials as the `Auth`. The endpoint is the WebUI URL, the client appends `/api/v2/...`. |
| `Login` with a valid session answered without checking the credentials | `Login` checks them (the login is sent without the session cookies, with the other cookies of the jar) | Behaviour: a changed WebUI password is detected (`ErrCredentialsRejected`). A successful `Login` replaces the session of the client and ends the replaced one (a best-effort `auth/logout` with its cookie): qBittorrent ≥ 5.3 keeps 15 sessions at most and drops the least recently used one, e.g. the session of a browser tab, when a login opens one more. A server bypassing authentication for the client still accepts any credentials. |
| No timeout by default | The default HTTP client waits at most 30 s for the response headers of each request, and closes the connections idle for 5 s | Behaviour: a frozen server fails the call instead of blocking it forever (uploads and streamed downloads are not cut), and no `POST` is sent on a connection the server is closing (it drops them after 7 s idle, the `POST` failed with an `EOF`). Use `WithHTTPClient` for other limits (keep its `IdleConnTimeout` below 7 s), and contexts with deadlines. |
| `Login` always logged in with the credentials | `Login` returns `ErrNoLoginSession` (no request) with `APIKeyAuth` and `NoAuth` | Behaviour. Only `PasswordAuth` needs `Login`; `BasicAuth` may call it to check the credentials. |
| `Logout` always sent `auth/logout` | `Logout` returns `ErrNoLoginSession` (no request) with `APIKeyAuth` | Behaviour. The server refuses `auth/*` requests carrying an API key. |
| `Logout` without a session (no request sent yet, an expired session, a second `Logout`) returned the `403` `HTTPError` of the server | `nil` | Behaviour: there is no session to end (the v1 README example panicked on it). The same when a reverse proxy replaces that `403` by its error page (a body that is not `text/plain`, as for the automatic login). |
| Automatic login on any `403` | Automatic login only with `PasswordAuth` and only on the `403` of a missing or expired session (body `Forbidden`, or a body that is not `text/plain`: the error page of a reverse proxy), serialized between goroutines | Behaviour. Any other `403` (e.g. `Cannot write to directory`, a banned IP) is returned as `HTTPError` without login nor replay of the request; with the other modes a `403` / `401` is returned as `HTTPError`; concurrent requests on an expired session trigger a single login. |
| `New(endpoint, ..., WithHTTPClient(nil))` panicked | `New` returns an error | Behaviour. A nil `ClientOption` is ignored. |
| `New` set its cookie jar on the `http.Client` of `WithHTTPClient`, and redirects were followed | `New` works on a shallow copy of it (never modified) and refuses the redirects unless it has its own `CheckRedirect` (a login is never redirected) | Behaviour. Use the URL the server redirects to as the endpoint. A jar set on the given client is used as is: the `Client`s sharing it share their server sessions. |
| Default `User-Agent: github.com/hekmon/go-qbittorrent-webapi` | `github.com/hekmon/go-qbittorrent-webapi/v2` | Behaviour, follows the module path. `WithUserAgent` still overrides it. |
| `202 Accepted` returned as `HTTPError(202)` | `202` is a success | Behaviour (qBittorrent ≥ 5.2 answers `202` to asynchronous operations, e.g. adding a torrent by URL). |
| `Client` comparable (`==`, map key) | `Client` not comparable | It holds locks and its mutable state: use it by pointer (`New` returns a `*Client`), compare the pointers. |

#### Errors

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `type HTTPError int` | `type HTTPError struct { StatusCode int; Message string }` | Carries the server message, which often explains the failure. Replace `int(httpErr)` / `httpErr == 409` with `httpErr.StatusCode`; keep `errors.As(err, &httpErr)` with a `HTTPError` value. |
| `HTTPError.Error()`: `"409 Conflict"` | `"409 Conflict: Incorrect torrent name"` | Behaviour: the trimmed server body is appended when it says more than the status text. Do not parse the error string, read `StatusCode`. |
| A `Content-Type` the library does not decode was an `InternalError`; a `200` web page succeeded for the calls without result | A plain error saying the answer is not a qBittorrent API response (a web page is refused for every call but the streamed downloads) | Behaviour: these answers come from a reverse proxy, an SSO portal or a wrong endpoint path, not from a library bug. |
| A rejected login: a `401` `HTTPError` (≥ 5.2) or a plain error reporting `"Fails."` (≤ 5.1) | `ErrCredentialsRejected` on every version, wrapping the `401` `HTTPError` when the server sent one | Match `errors.Is(err, qbtapi.ErrCredentialsRejected)` (also for the `401` of wrong `BasicAuth` credentials and the requests refused after a rejected automatic login); `errors.As` still finds the `HTTPError`. A `401` is a rejection only once confirmed: a request without credentials nor session (`app/webapiVersion`, never counted as a failed attempt) gets the `403` of a missing session. The `401` qBittorrent answers to a request failing its Host header validation or its CSRF protection, and the `401` of a reverse proxy requiring its own authentication, are a plain `HTTPError`. |
| `AddNewTorrents` adding nothing: a `409` `HTTPError` (≥ 5.2) or a plain error reporting `"Fails."` (≤ 5.1) | `ErrTorrentsNotAdded` on every version, wrapping the `409` `HTTPError` when the server sent one | Match `errors.Is(err, qbtapi.ErrTorrentsNotAdded)`. |
| Error messages: `executing request failed: 409 Conflict: ...`; transport errors carried the full URL | `executing request failed: torrents/rename: 409 Conflict: ...`; URLs without their query | Behaviour: every request error names the API method; the endpoint query (e.g. a proxy token) is never printed, nor in `Client.String`. Do not parse the error strings. |

`InternalError` is otherwise unchanged (kept for library bugs). `ErrNoLoginSession`, `ErrCredentialsRejected` and
`ErrTorrentsNotAdded` are new (see above).

#### Torrent management

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `AddNewTorrents(...) (err error)` | `AddNewTorrents(...) (result AddNewTorrentsResult, err error)` | qBittorrent ≥ 5.2 returns a summary (added, pending, failed counts and IDs); it stays zero on older servers. |
| `AddNewTorrents` returned nil when the server answered `"Fails."` | Returns an error when nothing was added (`"Fails."` on ≤ 5.1, a `409 HTTPError` on ≥ 5.2); a partial failure returns nil and `result.FailureCount > 0` | Behaviour: v1 reported failed adds as successes. |
| `AddNewTorrentsOptions.Paused` | `AddNewTorrentsOptions.Stopped` | v5 renamed the parameter to `stopped`: v1 sent `paused`, which v5 ignores. |
| `AddNewTorrentsOptions.RootFolder` | `AddNewTorrentsOptions.ContentLayout` (`ContentLayoutOriginal`, `ContentLayoutSubfolder`, `ContentLayoutNoSubfolder`) | `root_folder` is ignored by v5; `true` ≈ `ContentLayoutSubfolder`, `false` ≈ `ContentLayoutNoSubfolder`. |
| `AddNewTorrentsOptions.SkipChecking` sent `skip_checking` | Sent as both `skip_checking` and `seedMode` | Behaviour: qBittorrent ≥ 5.3 only reads `seedMode`. No code change. |
| `AddPeers(ctx, hashes, peers) (err error)` | `AddTorrentPeers(ctx, hashes, peers) (results map[string]AddTorrentPeersResult, err error)` | Renamed; the server reports, per torrent hash, how many peers were added or failed. |
| `AddTrackers(ctx, hash string, urls []string)` | `AddTorrentTrackers(ctx, hashes []string, tiers [][]string)` | Renamed. Several torrents (qBittorrent ≥ 5.2) and explicit tiers: `AddTorrentTrackers(ctx, []string{hash}, [][]string{urls})` sends the v1 request. |
| `RemoveTrackers(ctx, hash string, urls []string)` | `RemoveTorrentTrackers(ctx, hashes []string, trackerURLs []string)` | Renamed. Several torrents (qBittorrent ≥ 5.2): wrap the hash in a slice. `AllTorrents` is sent as `*`, which qBittorrent 5.1 reads as every torrent. |
| `EditTracker(ctx, hash, origUrl, newUrl string)` | `EditTorrentTracker(ctx, hash, trackerURL string, edit TorrentTrackerEdit)` | Renamed; also changes the tier (qBittorrent ≥ 5.2): `EditTorrentTracker(ctx, hash, old, TorrentTrackerEdit{NewURL: qbtapi.String(new)})`. Sends both `origUrl` and `url`, so it works on ≥ 5.2 (v1 failed there). |
| `RenameFile`, `RenameFolder` | `RenameTorrentFile`, `RenameTorrentFolder` | Renamed, same arguments. |
| `SetFilePriority(ctx, hash, ids, priority int)` | `SetTorrentFilePriority(ctx, hash, indexes, priority FilePriority)` | Renamed. Use `FilePriorityIgnored` (0), `FilePriorityNormal` (1), `FilePriorityHigh` (6), `FilePriorityMaximum` (7). The file indexes are `TorrentContent.Index`, as for `GetTorrentContents`. |
| `SetAutoManagement`, `SetForceStart`, `SetSuperSeeding` `(ctx, hashes, value bool)` | `SetTorrentAutoManagement`, `SetTorrentForceStart`, `SetTorrentSuperSeeding` `(ctx, hashes, enabled bool)` | Renamed, same behaviour. |
| `ToggleSequentialDownload`, `ToggleFirstLastPiecePrio` | `ToggleTorrentSequentialDownload`, `ToggleTorrentFirstLastPiecePriority` | Renamed, same arguments. |
| `GetAllCategories`, `GetAllTags` | `GetCategories`, `GetTags` | Renamed, same results. |
| A tag containing `,` was sent (the server split it: `"a,b"` acted on the tags `a` and `b`), a category name with a `\n` was created | Refused before any request (`CreateTags`, `DeleteTags`, `AddTorrentTags`, `RemoveTorrentTags`, `SetTorrentTags`, `AddNewTorrentsOptions.Tags`; `CreateCategory`, `EditCategory`, and `DeleteCategories` for a `\n`) | Behaviour: the server splits the tag lists on `,` (a tag can not contain one) and the category list of `DeleteCategories` on `\n` (such a category could never be deleted). |
| A category name the server can not store (a `\`, a leading or trailing `/`, `//`) was sent: `AddNewTorrents` added the torrents without category, silently | Refused before any request (`CreateCategory`, `EditCategory`, `SetTorrentCategory`, `AddNewTorrentsOptions.Category`, the RSS rule `TorrentParams.Category`) | Behaviour: the server checks the names (`Session::isValidCategoryName`) and drops an invalid category of the added torrents (also those of the RSS rules), refusing it elsewhere. |
| `RemoveCategories` | `DeleteCategories` | Renamed (`torrents/removeCategories`): the categories are deleted from the server. |
| The hash lists were joined as given | A hash that is empty or holds `\|` is refused before any request, by every method taking a list of hashes | Behaviour: the server splits the list on `\|`; `torrents/setTags` and `torrents/removeTrackers` skip its empty parts (`[]string{AllTorrents, ""}` acted on every torrent there), the other actions read them as no torrent. A nil or empty list is sent as before. |
| `ReannounceTorrents(ctx, hashes)` | `ReannounceTorrents(ctx, hashes, trackerURLs []string)` | Optionally only some trackers (qBittorrent ≥ 5.2): pass `nil` for the v1 behaviour. An empty tracker URL is refused (the server skips it: a list of them would announce to every tracker). |
| `CreateCategory(ctx, category, savePath string)` | `CreateCategory(ctx, name string, options *CategoryOptions)` | Also the download path (`CategoryDownloadPath`) and, on qBittorrent ≥ 5.3, the share limits: `&CategoryOptions{SavePath: qbtapi.String(savePath)}`. |
| `EditCategory(ctx, category, savePath string)` | `EditCategory(ctx, name string, options *CategoryOptions)` | Same; on qBittorrent ≥ 5.3 only the non nil options change, older servers still require `SavePath`. `DownloadPath: &qbtapi.CategoryDownloadPath{}` resets a category to the global download path setting. |
| `Category{Name, SavePath}` | Also `DownloadPath CategoryDownloadPath` and the share limits | `DownloadPath` holds the three states of the download path setting: zero value (follow the global setting), `Enabled` false (disabled), `Enabled` true with `Path`. |
| `SetTorrentShareLimits(ctx, hashes, ratioLimit float64, seedingTimeLimit, inactiveSeedingTimeLimit int)` | `SetTorrentShareLimits(ctx, hashes, limits ShareLimits)` | Optional (pointer) durations instead of minute integers, plus the action (≥ 5.2) and mode (≥ 5.3) newer servers require (v1 failed there). Every `nil` field follows the global setting: `ShareLimits{}` resets the torrents to the global limits. `-1` / `-2` are `NoRatioLimit` / `GlobalRatioLimit` and `NoSeedingTimeLimit` / `GlobalSeedingTimeLimit`; `TorrentInfo.ShareLimits()` reads the limits of a torrent back in this form. The server counts whole minutes: a duration below a minute is refused (it would be `0`, a limit reached at once), here and in `AddNewTorrentsOptions` and `CategoryOptions`. |
| `GetTorrentDownloadLimit` / `GetTorrentUploadLimit` → `map[string]int` | `GetTorrentDownloadLimits` / `GetTorrentUploadLimits` → `map[string]Speed` | Renamed (they return several limits), typed speeds: `0` (no limit) is `UnlimitedSpeedLimit()`; an unknown hash (`-1`) is left out of the map. |
| `ListFilters` | `TorrentListFilters` | Renamed. |
| `ListFilters.Sort *string` | `TorrentListFilters.Sort *TorrentSortKey` | Typed: `qbtapi.TorrentSortKeyAddedOn.Ptr()`, one constant per key of the torrent objects (version notes on the keys of later releases); `qbtapi.TorrentSortKey("key").Ptr()` for any other key. |
| `AddNewTorrents` sent the URLs as given | A URL holding a control character (a line break in a hand-built `RawQuery` or `Opaque`) is refused | Behaviour: the server reads one URL per line, a line break split the URL. Build magnet URIs of bare info hashes with `MagnetURIFromInfoHash`. |
| `AddNewTorrents` refused the files without a (lower case) `.torrent` extension | Any file name; each file must be a bencoded dictionary with an info dictionary, checked before any request | Behaviour: the server ignores the names; it refused an invalid file only after adding the URLs and the files before it (a `415` although torrents were added). File names with `;` or `%` are escaped (see Fixed). |
| `AddNewTorrents` refused an http(s) URL without a path, a magnet URI whose topic is not exactly `xt`, and accepted `bc://bt/...` URLs | An http(s) URL without a path is downloaded from the root of its host; the `xt` topics are read as libtorrent does (`xt.1=`, `XT=`); the `bc` scheme is refused | Behaviour: what the servers accept (no v5 server handles `bc://`: it was read as a local file path). |
| `RemoveTorrentTags(ctx, hashes, nil)`, with an empty list (or only empty strings), removed every tag of the torrents | `RemoveTorrentTags` refuses such a list before any request; `ClearTorrentTags(ctx, hashes)` removes every tag | Behaviour: the server skips the empty parts of the list and reads an empty list as "every tag". A blank tag (`" "`) is sent: the server trims it, removing nothing. |
| `ListFilters{Hashes: []string{}}` (or `[]string{""}`, e.g. the empty `InfoHashV2` of a v1 torrent) sent an empty `hashes`, which the server reads as "no filter" (every torrent) | `GetTorrentList` returns an empty list without any request | Behaviour: a non nil hash list without any hash (empty, or only empty strings: the server skips the empty parts of the list) matches no torrent; `nil` still means no filter. |
| `ReadTorrentsFiles` | `ReadTorrentFiles` | Renamed; it now returns an error when two files have the same base name (v1 kept one of them): the map is keyed by base name. |
| Tracker and web seed URLs sent as given | Escaped for the second percent-decoding the server does (`RemoveTorrentTrackers`, `ReannounceTorrents`, the web seed methods) | Behaviour: a URL with `%2B`, `%20`, a non ASCII character or `\|` now reaches the server intact (see Fixed). No code change. |
| `type TorrentInfos` | `type TorrentInfo` | Renamed (one torrent; `GetTorrentList` returns `[]TorrentInfo`). |
| `TorrentInfos.FirstLastPiecePrio`, `TorrentInfos.NumLeechs` | `TorrentInfo.FirstLastPiecePriority`, `TorrentInfo.NumLeeches` | Renamed (no abbreviation, spelling of `TorrentTracker.NumLeeches`). |
| `TorrentInfos.MagnetURI`, `TorrentWebSeed.URL`: an empty string decoded as an empty `*url.URL`; `TorrentInfos.Tags`: empty slice | `nil` | Behaviour: `nil` when the server sends none. |
| `TorrentGenericProperties.NbConnections`, `NbConnectionsLimit` | `ConnectionsCount`, `ConnectionsLimit` | Renamed after the `TorrentInfo` fields. |
| `TorrentGenericProperties.AdditionDate`, `CompletionDate`, `LastSeen`, `TimeElapsed`, `ShareRatio`, `TotalDownloaded`, `TotalDownloadedSession`, `TotalUploaded`, `TotalUploadedSession`, `Seeds`, `SeedsTotal`, `Peers`, `PeersTotal` | `AddedOn`, `CompletionOn`, `SeenComplete`, `TimeActive`, `Ratio`, `Downloaded`, `DownloadedSession`, `Uploaded`, `UploadedSession`, `NumSeeds`, `NumComplete`, `NumLeeches`, `NumIncomplete` | Renamed after the `TorrentInfo` fields carrying the same values (one name per value; `Peers` counted the connected leechers). Same wire keys. |
| `TorrentGenericProperties.UploadLimit`, `DownloadLimit`; `AddNewTorrentsOptions.UploadLimit`, `DownloadLimit` | `UploadSpeedLimit`, `DownloadSpeedLimit` | Renamed: one name per speed limit, as `TorrentInfo`, `GlobalTransferInfo`, `RSSTorrentParams` and `SpeedLimits` (`AlternativeUploadSpeedLimit`, ...). Same wire keys. |
| `TorrentContent.Name` | `TorrentContent.Path` | Renamed: the path of the file within the torrent (root folder included), as `TorrentMetadataFile.Path`, `RenameTorrentFile` and `DownloadTorrentContentFileByPath` call it. Same wire key (`name`). |
| `GetTorrentPiecesStates(...) (states []int, err error)` | `(states []PieceState, err error)` | Typed: `PieceStateNotDownloaded` (0), `PieceStateDownloading` (1), `PieceStateDownloaded` (2). |
| `TorrentContent.Priority int` | `TorrentContent.Priority FilePriority` | Same values, typed. |
| `TorrentContent.Size int64` | `TorrentContent.Size cunits.Bits` | Typed size: `int64(content.Size.Bytes())` is the byte count (`Bytes` returns a `float64`). |
| `TorrentTracker.URL *url.URL` | `TorrentTracker.URL string` | The DHT / PeX / LSD pseudo-entries are not URLs, and v1 re-encoded them (`%2A%2A%20%5BDHT%5D...`). Compare with `TorrentTrackerDHT`, `TorrentTrackerPeX`, `TorrentTrackerLSD`; `url.Parse` the others if needed. |
| `TorrentTracker` comparable (`==`, map key) | `TorrentTracker` not comparable | It holds the announce status of each endpoint (`Endpoints []TorrentTrackerEndpoint`, qBittorrent ≥ 5.2): compare the fields you need (e.g. `URL` and `Tier`), or use `reflect.DeepEqual`. |
| `TorrentStatePausedDownloading` (`pausedDL`), `TorrentStatePausedUploading` (`pausedUP`) | `TorrentStateStoppedDownloading` (`stoppedDL`), `TorrentStateStoppedUploading` (`stoppedUP`) | v5 renamed the states: v1 never matched a stopped torrent. |
| `TorrentStateAllocating` | removed | No v5 server sends `allocating`. |
| `TorrentInfos.MaxSeedingTime`, `TorrentInfos.SeedingTimeLimit` | `TorrentInfo` fields, decoded as minutes | Behaviour: the server sends minutes, v1 read seconds (limits 60x too short). `-1` / `-2` are `NoSeedingTimeLimit` / `GlobalSeedingTimeLimit` (minutes). |
| Timestamps of `TorrentInfos` / `TorrentGenericProperties` decoded with `time.Unix` | `-1` / `0` ("never", "unknown") decode to the zero `time.Time` | Behaviour: test `IsZero()` instead of comparing with 1970 (e.g. `CompletionOn`, `SeenComplete`, `CreationDate`). |
| Sizes `-1` (metadata missing) decoded as is | `0` | Behaviour (`TotalSize`, `PieceSize`, ... while a magnet fetches its metadata). |
| `TorrentInfos.DownloadSpeedLimit` / `UploadSpeedLimit`: `0` decoded as a 0 B/s `Speed` | `UnlimitedSpeedLimit()` | Behaviour: the torrent list sends `0` for "no limit"; test `IsUnlimited()`. |
| `TorrentGenericProperties.DownloadSpeedAvg` / `UploadSpeedAvg`: `-1` decoded as `UnlimitedSpeedLimit` | `DownloadSpeedAverage` / `UploadSpeedAverage`, `-1` decoded as `0` | Renamed (no abbreviation). Behaviour: `-1` means "not computable yet", not "unlimited". Every other rate decodes `-1` to `0` too. |
| `TorrentInfos.Private`, `TorrentGenericProperties.Private` read `isPrivate` | Read `private` (falls back to `is_private` / `isPrivate`) | Behaviour: v5 does not send `isPrivate`, v1 always reported `false`. |

#### Sync

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `GetMainData(ctx, rid) (SyncMainData, error)` | `GetMainDataDelta(ctx, rid) (MainDataDelta, error)` | v1 decoded the partial updates (`rid` > 0) into full structs: absent keys became zero values. A delta has pointer fields (`nil` = unchanged). To follow the server state, prefer `SyncMainData(ctx, &state)` with a `MainData` value, which merges the deltas. The request is a `POST` (v1: a `GET`, which the Go HTTP client may send again by itself when the answer is lost); after a failed call, ask for a full update (`rid` 0), as `SyncMainData` does. |
| `GetTorrentPeersData(ctx, hash, rid) (SyncTorrentPeersData, error)` | `GetTorrentPeersDelta(ctx, hash, rid) (TorrentPeersDelta, error)` | Same; prefer `SyncTorrentPeers(ctx, &peers)` with a `TorrentPeers` value (set its `Hash`). |
| `type SyncMainData` (`RID`, `FullUpdate`, `Torrents map[string]TorrentInfos`, `TorrentsRemoved`, `Categories map[string]Category`, `CategoriesRemoved`, `Tags`, `TagsRemoved`, `ServerState SyncServerState`) | `type MainDataDelta` (same keys, `Torrents map[string]TorrentInfoDelta`, `Categories map[string]CategoryDelta`, `ServerState *ServerStateDelta`, plus `Trackers`, `TrackersRemoved`) and the merged state `type MainData` | Read the merged objects from `MainData.Torrents` / `Categories` / `ServerState` (`Hash` and `Name` are filled from the map keys). |
| `type SyncServerState` (embedded `GlobalTransferInfo`, `Queueing`, `RefreshInterval int`, `UseAltSpeedLimits`) | `type ServerState` (flat fields, a superset of `GlobalTransferInfo`) and `type ServerStateDelta` | The transfer fields are renamed as in `GlobalTransferInfo` (see Transfer); `RefreshInterval` is a `time.Duration` (milliseconds on the wire). |
| `type SyncTorrentPeersData` (`RID`, `FullUpdate`, `Peers map[string]TorrentPeerData`, `PeersRemoved`) | `type TorrentPeersDelta` (`Peers map[string]TorrentPeerDelta`, plus `ShowFlags`) and the merged state `type TorrentPeers` | As above. |
| `type TorrentPeerData` | `type TorrentPeer` (and `TorrentPeerDelta`) | Renamed. `Client`, `Connection`, `Country`, `CountryCode`, `Flags`, `IP`, `Port`, `Progress` and `Relevance` keep their name and type; `FlagsDesc` is `FlagsDescription`; the others are typed, see the next rows. |
| `TorrentPeerData.DlSpeed int`, `UpSpeed int` | `TorrentPeer.DownloadSpeed Speed`, `UploadSpeed Speed` | Typed speeds. |
| `TorrentPeerData.Downloaded int`, `Uploaded int` | `TorrentPeer.Downloaded cunits.Bits`, `Uploaded cunits.Bits` | Typed sizes. |
| `TorrentPeerData.Files string` | `TorrentPeer.Files []string` | The server sends a newline-separated list; `nil` when empty. |
| Peer countries kept once the country resolution is turned off | `TorrentPeerDelta.Country` / `CountryCode` decode a `null` as an empty string (cleared, `nil` stays "unchanged") and `TorrentPeers.Apply` clears the countries while `ShowFlags` is false | Behaviour: qBittorrent ≥ 5.2 sends `null` countries, older servers stop sending them. |

#### Application and preferences

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `type ProxyType int8` with `ProxyDisabled`, `ProxyHTTPNoAuth`, `ProxyHTTPAuth`, `ProxySOCKS5NoAuth`, `ProxySOCKS5Auth`, `ProxySOCKS4NoAuth` | `type ProxyType string` with `ProxyTypeNone`, `ProxyTypeHTTP`, `ProxyTypeSOCKS5`, `ProxyTypeSOCKS4` | Every v5 server sends and accepts the type name; authentication is the separate `ProxyAuthEnabled` preference: `ProxyHTTPAuth` → `ProxyTypeHTTP` + `ProxyAuthEnabled: qbtapi.Bool(true)`. |
| `ProxyType.String`, `ProxyType.MarshalJSON`, `ProxyType.UnmarshalJSON` | removed | The string value is its own representation. |
| `type MaxRatioAct`, `MaxRatioActPauseTorrent`, `MaxRatioActRemoveTorrent` | `type MaxRatioAction`, `MaxRatioActionStop`, `MaxRatioActionRemove` (plus `MaxRatioActionEnableSuperSeeding`, `MaxRatioActionRemoveWithContent`) | Renamed after the v5 actions, same values (0, 1); the preference field stays `MaxRatioAct`. |
| `type DynDNSService uint8` with `DynDNS`, `NoIP` | `type DynDNSService int8` with `DynDNSServiceDynDNS`, `DynDNSServiceNoIP` (and `DynDNSServiceNone`) | Prefixed by the type name; the server uses `-1` (`DynDNSServiceNone`) for an invalid configuration. |
| `type EncryptionMode uint8`, `UploadChokingAlgorithm uint8`, `UploadSlotsBehavior uint8`, `UTPTCPMixedMode uint8` | `int` (as the new `DiskIOType`, `DiskIOReadMode`, `DiskIOWriteMode`) | The server stores any integer these preferences get: a negative value (set by another client) failed the decoding of `GetApplicationPreferences`. A conversion from or to `uint8` needs a cast. |
| `EncryptionPrefered` | `EncryptionPreferred` | Spelling. |
| `BuildInfo.QT` | `BuildInfo.Qt` | Spelling of the product name, as `LibTorrent`, `OpenSSL`, `Boost`. |
| `type BittorrentProtocol`, `BittorrentProtocolTCPAndUTP`, `BittorrentProtocolTCP`, `BittorrentProtocolUTP`, `ApplicationPreferences.BittorrentProtocol` | `BitTorrentProtocol`, `BitTorrentProtocolTCPAndUTP`, `BitTorrentProtocolTCP`, `BitTorrentProtocolUTP`, `ApplicationPreferences.BitTorrentProtocol` | Spelling (`BitTorrent`, as everywhere else). |
| `ApplicationPreferences.AlternativeWebuiEnabled`, `AlternativeWebuiPath`, `AsyncIoThreads`, `CategoryChangedTmmEnabled`, `SavePathChangedTmmEnabled`, `TorrentChangedTmmEnabled`, `LimitUtpRate`, `MailNotificationSslEnabled`, `WebUICsrfProtectionEnabled`, `WebUIUpnp` | `AlternativeWebUIEnabled`, `AlternativeWebUIPath`, `AsyncIOThreads`, `CategoryChangedTMMEnabled`, `SavePathChangedTMMEnabled`, `TorrentChangedTMMEnabled`, `LimitUTPRate`, `MailNotificationSSLEnabled`, `WebUICSRFProtectionEnabled`, `WebUIUPnP` | Go initialisms in upper case; same JSON keys. |
| Numeric enums `String()` of an unknown value: `"Unknown"` | `"Unknown (7)"` | Behaviour: every numeric enum renders an unknown value the same way, with its number. |
| `ApplicationPreferences.AutoDeleteMode *int` | `*TorrentFileAutoDeleteMode` | Typed: `TorrentFileAutoDeleteNever`, `TorrentFileAutoDeleteIfAdded`, `TorrentFileAutoDeleteAlways` (same values 0, 1, 2). |
| `ApplicationPreferences.ScanDirs map[string]any` | `*map[string]any` | `omitempty` dropped an empty map: a pointer to an empty map now removes every watched folder, `nil` leaves them unchanged. |
| `ApplicationPreferences.CreateSubfolderEnabled` | `TorrentContentLayout *ContentLayout` | Key removed from v5 (`create_subfolder_enabled`). |
| `ApplicationPreferences.StartPausedEnabled` | `AddStoppedEnabled *bool` | Key renamed in v5 (`add_stopped_enabled`). |
| `ApplicationPreferences.EnableOSCache` | `DiskIOReadMode *DiskIOReadMode`, `DiskIOWriteMode *DiskIOWriteMode` | Key removed from v5 (`enable_os_cache`). |
| `ApplicationPreferences.ProxyTorrentsOnly` | `ProxyBittorrent`, `ProxyPeerConnections`, `ProxyRSS`, `ProxyMisc` | Key removed from v5 (`proxy_torrents_only`). |
| `Cookie.ExpirationDate`: `-1` decoded as 1969-12-31 | Zero `time.Time` for a session cookie; a zero date is not sent | Behaviour: the server read v1's `-1` back as a 1969 (expired) date. |
| `SetCookies` sent any cookie | A name or a value with a non ASCII character is refused | Behaviour: the server stores the name in Latin-1, the value in UTF-8, and sends both back in Latin-1 (mangled). `SetCookies` replaces the whole list of the server, as before. |
| `SetCookies(ctx, nil)` sent `cookies=null`, refused by the server (`400`) | Sends `[]`: deletes every cookie of the server | Behaviour: nil is the empty list (the v1 call failed instead, leaving the cookies as they were): to keep them, do not call it. |
| `ApplicationPreferences.String` / `GoString` printed every value | The credentials (`WebUIPassword`, `WebUIAPIKey`, `ProxyPassword`, `MailNotificationPassword`, `DynDNSPassword`) print as `[redacted]`, with every `fmt` verb; unencodable preferences (a `NaN` `MaxRatio`) print a placeholder instead of panicking | Behaviour: printing the preferences no longer leaks secrets; the JSON encoding is unchanged. |
| `SetApplicationPreferences` sent any preferences | Refuses, before any request, a share limit enabled without its value (`MaxRatioEnabled: true` without `MaxRatio`, ...) and WebUI credentials qBittorrent ≥ 5.2 refuses (`WebUIUsername` shorter than 3 characters or with `:`, `WebUIPassword` shorter than 6), on every version | Behaviour: qBittorrent ≤ 5.1 read the absent limit as 0 (every seeding torrent stopped, or removed with `MaxRatioAct`); qBittorrent ≥ 5.2 refused the credentials in the middle of the update, the keys before them applied (qBittorrent ≤ 5.1 stores them: the preferences read back from such a server, with such a username, can not be sent back whole). Send the limit value with its `*Enabled` field. |

The numeric preferences keep their raw types; their comments now give the unit read in the server sources (e.g.
`DlLimit`, `UpLimit`, `AltDlLimit`, `AltUpLimit` are bytes/s and `0` means no limit, not KiB/s and `-1` as v1 said).

#### Transfer

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `GlobalTransferInfo.DlInfoSpeed int`, `UpInfoSpeed int` | `DownloadSpeed Speed`, `UploadSpeed Speed` | Typed speeds (`-1` decodes to `0`). |
| `GlobalTransferInfo.DlInfoData int`, `UpInfoData int` | `DownloadedSession cunits.Bits`, `UploadedSession cunits.Bits` | Typed sizes. |
| `GlobalTransferInfo.DlRateLimit int`, `UpRateLimit int` | `DownloadSpeedLimit Speed`, `UploadSpeedLimit Speed` | Typed limits: `0` (no limit) is `UnlimitedSpeedLimit()`. |
| `GlobalTransferInfo.ConnectionStatus string` | `ConnectionStatus ConnectionStatus` | `ConnectionStatusConnected`, `ConnectionStatusFirewalled`, `ConnectionStatusDisconnected`. |
| `GetGlobalDownloadLimit` / `GetGlobalUploadLimit` → `int` (0 if unlimited) | → `Speed` | `UnlimitedSpeedLimit()` when no limit is applied. |
| `SetGlobalDownloadLimit` / `SetGlobalUploadLimit(ctx, limit int)` | `(ctx, limit Speed)` | `qbtapi.SpeedFromBytes(n)` converts a byte count; `UnlimitedSpeedLimit()` (or a zero `Speed`) removes the limit; a limit above 2147483647 bytes/s (the server maximum) is refused. |
| `BanPeers` sent the peers as given | A peer containing `\|` is refused before any request | Behaviour: the server splits the list on `\|` and banned each part. |

#### Log

No signature change. Behaviour: a `Timestamp` of `0` or less decodes to the zero `time.Time` (and a zero `Timestamp`
encodes as `-1` in JSON, where v1 wrote `0`); `LogMessageType` has a
`String()` method, so `fmt` prints `normal`, `info`, `warning` or `critical` (`Unknown (n)` otherwise) where v1 printed
the number (use `int(entry.Type)` or `%d` for it; the JSON encoding is unchanged). A `LastKnownID` out of the 32 bits
range of the server is refused (it read it as `-1`, every entry), and so is one below `-1`, which v1 sent: the server
read `-2` as every entry, but computes an overflow from a value far below (no entry for `math.MinInt32`). Use `-1`
for every entry.

#### RSS

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `type RSSItems map[string]interface{}` and `GetAllRSSItems(ctx, withData *bool) (RSSItems, error)` | `type RSSFolder map[string]RSSItem` and `GetRSSItems(ctx, withData bool) (RSSFolder, error)` | Renamed, `false` for the v1 `nil`. A typed tree: each `RSSItem` is a feed (`Feed *RSSFeed`, test `IsFeed()`) or a folder (`Folder RSSFolder`). |
| `MarkRSSItemAsRead(ctx, itemPath string, articleID *string)` | `MarkRSSItemAsRead(ctx, itemPath, articleID string)` | `""` (the v1 `nil`) marks the whole item. |
| `RemoveRSSItem`, `RemoveRSSAutoDownloadingRule` | `DeleteRSSItem`, `DeleteRSSAutoDownloadingRule` | Renamed (`rss/removeItem`, `rss/removeRule`), same arguments. |
| `GetAllRSSAutoDownloadingRules`, `GetAllArticlesMatchingRule` | `GetRSSAutoDownloadingRules`, `GetRSSArticlesMatchingRule` | Renamed, same arguments and results. |
| `AddRSSFeed(ctx, url string, path *string)` | `AddRSSFeed(ctx, url string, options *AddRSSFeedOptions)` | `&AddRSSFeedOptions{Path: path}`; also `RefreshInterval` (qBittorrent ≥ 5.2). |
| `RSSAutoDownloadingRule.SavePath`, `AssignedCategory`, `AddPaused` | removed: `RSSAutoDownloadingRule.TorrentParams` (`SavePath`, `Category`, `Stopped`, `ContentLayout`, ...) | Every v5 server reads the options of the added torrents from `torrentParams` and ignores the legacy keys whenever it is sent. v1 sent the legacy keys alone, which the servers read, but no other torrent option: a rule read back and sent again lost its other options (content layout, tags, limits, ...). A rule payload without `torrentParams` (an old rules file) is decoded into `TorrentParams` as the server reads it; the encoding sends `torrentParams` only. |
| `RSSAutoDownloadingRule.LastMatch string` | `time.Time` | Parsed from RFC 2822, zero if never matched. |

#### Search

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `StartSearch(ctx, pattern, plugins, category string)` | `StartSearch(ctx, pattern string, plugins []string, category string)` | A list of plugin names, or `[]string{qbtapi.SearchPluginsAll}` / `SearchPluginsEnabled`; `SearchCategoryAll` for every category. |
| `SearchJob.Status string`, `SearchResults.Status string` | `SearchJobStatus` | `SearchJobStatusRunning`, `SearchJobStatusStopped`. |
| `SearchJob` comparable (`==`, map key) | `SearchJob` not comparable | It holds the plugins of the search (`Plugins []string`, qBittorrent ≥ 5.3): compare the fields you need (e.g. `ID`), or use `reflect.DeepEqual`. |
| `SearchResult.FileSize int64` | `cunits.Bits` | Typed size; `-1` (unknown) decodes to `0`. |
| `SearchResult.DescrLink`, `NbLeechers int`, `NbSeeders int` | `DescriptionURL`, `NumLeeches int64`, `NumSeeds int64` | Renamed (no abbreviation, the names of `TorrentInfo` and `TorrentTracker`); 64 bits counts: the server keeps any integer a plugin prints (a count above 2147483647 failed the decoding on 32-bit platforms). |
| `GetSearchStatus(ctx, id *int) ([]SearchJob, error)` | `GetSearchStatus(ctx, id int) (SearchJob, error)` and `GetSearchStatuses(ctx) ([]SearchJob, error)` | One method per case: `GetSearchStatuses` for the v1 `nil`; `GetSearchStatus` refuses an `id` ≤ 0 (the server reads 0 as every job) and checks the job the server returns. |
| Search job IDs, `limit` and `offset` sent as given | A value out of the 32 bits range of the server is refused (`StopSearch`, `GetSearchStatus`, `GetSearchResults`, `DeleteSearch`) | Behaviour: the server read such a value as 0 (`GetSearchStatus` returned another job, the results were not limited). |
| `GetSearchResults(ctx, id int, limit, offset *int)` | `GetSearchResults(ctx, id, limit, offset int)` | `0` for the v1 `nil` (no limit, from the first result); a negative offset counts from the end. |
| `EnableSearchPlugin(ctx, names, enable bool)` | `SetSearchPluginsEnabled(ctx, names, enabled bool)` | Renamed, same behaviour. |
| `InstallSearchPlugin`, `UninstallSearchPlugin` | `InstallSearchPlugins`, `UninstallSearchPlugins` | Renamed (they take a list), same arguments. |
| Plugin names and sources joined on `\|` as given | A plugin name or a plugin path containing `\|` is refused, a `\|` in a plugin URL is percent-encoded | Behaviour: the server splits these lists on `\|` (`StartSearch`, `InstallSearchPlugins`, `UninstallSearchPlugins`, `SetSearchPluginsEnabled`). |
| `UninstallSearchPlugin` sent any name | `UninstallSearchPlugins` refuses a name with `*`, `?`, `[` or `]` | Behaviour: the server deletes the files matching `<name>.*` in its plugins folder: such a name deleted other plugins. |

#### Helpers

| v1 | v2 | Why / how to migrate |
|---|---|---|
| `var UnlimitedSpeedLimit` | `func UnlimitedSpeedLimit() Speed` | A package variable could be overwritten: call it (`qbtapi.UnlimitedSpeedLimit()`). |
| `Speed.Unlimited()` | `Speed.IsUnlimited()` | Renamed. |
| `Speed.ToBytes() int` | `Speed.ToBytes() int64` | 64 bits on every platform (still `-1` for `UnlimitedSpeedLimit()`). |
| `GetSpeedFromBytes(bytes int)` | `SpeedFromBytes(bytes int64)` | Renamed; every negative value (not only `-1`) gives `UnlimitedSpeedLimit()`, `0` a zero `Speed`. As a limit, a zero `Speed` also means "no limit" (the server reads `0` so): the setters send it as no limit and the getters report `UnlimitedSpeedLimit()`. |

`String`, `Int` and `Bool` are unchanged. `Bits` and `Speed.Ptr` are new pointer helpers.

### Added

- **Authentication modes**: `PasswordAuth` (v1 behaviour), `APIKeyAuth` (WebUI API key, qBittorrent ≥ 5.2),
  `BasicAuth` (HTTP Basic, qBittorrent ≥ 5.2), `NoAuth` (server side bypass); `ErrNoLoginSession`. `Auth` and
  `*Client` print without secrets (`String`, `GoString`, and `Format` for every `fmt` verb). A `Client` is
  documented and tested as safe for concurrent use.
- **Sentinel errors**: `ErrCredentialsRejected` (the server rejected the credentials: a refused login, the requests
  refused after it, wrong `BasicAuth` credentials and the `BasicAuth` requests refused after them, not sent again
  until a `Login` succeeds: each rejected attempt counts towards the server ban of the client IP) and `ErrTorrentsNotAdded` (`AddNewTorrents` added nothing),
  matchable with `errors.Is` on every v5 version, the `HTTPError` of the server staying reachable with `errors.As`.
- **Versions**: `Version` (`Compare`, `AtLeast`, `Major`, `Minor`, `Patch`) and `ParseVersion`, returned by
  `GetApplicationVersion` / `GetAPIVersion` and typing the supported-version constants.
- **Info hashes** (computed locally, no request): `MagnetURIFromInfoHash` (the magnet URI the server builds from a
  bare v1 or v2 info hash, hex or base32), `MagnetURIInfoHashes` (the hashes of a magnet URI),
  `TorrentFileInfoHashes` (the hashes of a `.torrent` file: SHA-1 of the bencoded info dictionary for v1 and
  hybrid torrents, SHA-256 for v2 and hybrid ones) and `InfoHashes` with `TorrentID` (the hash the server lists the
  torrent under).
- **Torrent list sort keys**: `TorrentSortKey` and one `TorrentSortKey...` constant per key of the torrent objects
  (`TorrentListFilters.Sort`).
- **Endpoints** (none of them in the wiki; minimum qBittorrent version in parentheses):
  - Application: `GetDirectoryContent` (5.0) and `GetDirectoryContentWithMetadata` (5.2), `GetNetworkInterfaces`,
    `GetNetworkInterfaceAddresses`, `SendTestEmail` (5.0), `GetProcessInfo`, `RotateAPIKey`, `DeleteAPIKey` (5.2),
    `GetFreeSpaceAtPath` (5.3).
  - Transfer: `SetAlternativeSpeedLimitsState` (5.0), `GetSpeedLimits`, `SetSpeedLimits`, `PauseSession`,
    `ResumeSession` (5.3).
  - Torrents: `ClearTorrentTags` (every v5: the empty tag list of `torrents/removeTags`, which `RemoveTorrentTags`
    refuses); `GetTorrentCount`, `ExportTorrent`, `SetTorrentSavePath`, `SetTorrentDownloadPath`,
    `GetTorrentSSLParameters`, `SetTorrentSSLParameters` (5.0); `SetTorrentTags`, `AddTorrentWebSeeds`,
    `EditTorrentWebSeed`, `RemoveTorrentWebSeeds` (5.1); `SetTorrentComment`, `FetchTorrentMetadata`,
    `ParseTorrentMetadata`, `SaveTorrentMetadata`, `GetTorrentPiecesAvailability` (5.2); `DownloadTorrentContentFile`,
    `DownloadTorrentContentFileByPath` (5.3, streamed `io.ReadCloser`).
  - Sync: `SyncMainData` and `SyncTorrentPeers` (fetch and merge into a `MainData` / `TorrentPeers` state).
  - RSS: `SetRSSFeedURL` (5.0), `SetRSSFeedRefreshInterval` (5.2), `CloneRSSAutoDownloadingRule`,
    `ExportRSSAutoDownloadingRules`, `ImportRSSAutoDownloadingRules` (5.3).
  - Search: `DownloadSearchResult` (5.0); `GetSearchStatuses` (every job, split from `GetSearchStatus`).
  - Torrent creator domain (5.0): `AddTorrentCreatorTask`, `GetTorrentCreatorTasks`, `GetTorrentCreatorTask`,
    `GetTorrentCreatorTaskFile`, `DeleteTorrentCreatorTask`.
  - Client data domain (5.2): `LoadClientData`, `StoreClientData`.
- **Types and options**: `AddNewTorrentsResult`, `AddTorrentPeersResult`, `AddRSSFeedOptions`, `CategoryOptions`,
  `CategoryDownloadPath`, `TorrentTrackerEdit`, `ShareLimits` (with `TorrentInfo.ShareLimits()`); the sync deltas
  (`MainDataDelta`, `TorrentInfoDelta`,
  `CategoryDelta`, `ServerStateDelta`, `TorrentPeersDelta`, `TorrentPeerDelta`, each with
  `ApplyTo`) and states (`MainData`, `TorrentPeers`, with `Apply`); `ServerState`, `SpeedLimits`, `ProcessInfo`,
  `NetworkInterface`, `DirectoryEntry`, `TorrentMetadata` (+ `MagnetURI()`), `TorrentMetadataInfo`,
  `TorrentMetadataFile`, `TorrentMetadataTracker`, `TorrentSSLParameters`, `TorrentTrackerEndpoint`,
  `RSSFolder` / `RSSItem` / `RSSFeed` / `RSSArticle` / `RSSTorrentParams`, `TorrentCreatorTask`,
  `TorrentCreatorTaskOptions`.
- **Enums** (each with `Ptr()`, numeric ones with `String()`): `PieceState`, `ConnectionStatus`, `ContentLayout`,
  `DirectoryContentMode`, `DirectoryEntryType`, `DiskIOType`, `DiskIOReadMode`, `DiskIOWriteMode`, `FilePriority`,
  `ResumeDataStorageType`, `SMTPEncryptionType`, `SearchJobStatus`, `ShareLimitAction`, `ShareLimitsMode`,
  `StopCondition`, `TorrentContentRemoveOption`, `TorrentCreatorTaskStatus`, `TorrentFileAutoDeleteMode`,
  `TorrentFormat`, `TorrentOperatingMode`; new values `TorrentStateForcedMetadataDownloading`,
  `TorrentTrackerError`, `TorrentTrackerUnreachable`, `FilterStateChecking`, `FilterStateMoving`, `DynDNSServiceNone`;
  `Ptr()` on `TorrentState` and `TorrentTrackerStatus`; `String()` and `Ptr()` on `LogMessageType`.
- **Constants**: the supported-version constants, `AllTorrents` (every torrent), `InfiniteETA`, the share limit
  sentinels (`NoRatioLimit`, `GlobalRatioLimit`, `NoSeedingTimeLimit`, `GlobalSeedingTimeLimit`), the tracker
  pseudo-entries (`TorrentTrackerDHT`, `TorrentTrackerPeX`, `TorrentTrackerLSD`), `SearchPluginsAll`,
  `SearchPluginsEnabled`, `SearchCategoryAll`.
- **Helpers**: `Int64`, `Float64`, `Duration`, `Bits` (pointer helpers), `Speed.Ptr`; redacting `String`,
  `GoString` and `Format` on `Cookie`, `TorrentSSLParameters` and `RSSTorrentParams`, `Format` on
  `ApplicationPreferences`.
- **Fields**: every preference key sent by qBittorrent 5.0 to 5.3 (106 new `ApplicationPreferences` fields, with
  their version notes); new `AddNewTorrentsOptions` (`DownloadPath`, `UseDownloadPath`, `Stopped`, `AddToTopOfQueue`,
  `StopCondition`, `ContentLayout`, `InactiveSeedingTimeLimit`, `ShareLimitAction`, `ShareLimitsMode`, `ForceStart`,
  `FilePriorities`, `Downloader`, `SSLParameters`), `TorrentListFilters` (`Private`, `IncludeFiles`, `IncludeTrackers`),
  `Category` (download path and share limits), `TorrentInfo`, `TorrentGenericProperties`, `TorrentTracker`,
  `GlobalTransferInfo`, `SearchJob`, `SearchResult` and `RSSAutoDownloadingRule` fields sent by v5 servers.
- Package documentation (`doc.go`), compiled README examples (`example_test.go`), offline regression tests of
  captured payloads, golden tables of the request parameters, fuzz tests of the parsers (`fuzz_test.go`), and the
  Docker test matrix (`scripts/test-matrix.sh`, `testdata/`) with its release checks (`scripts/release-check.sh`).

### Fixed

Fixes of the v1 API, and of the APIs added in this release as they stood on the `v2` branch before it.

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
- `TorrentInfo.MaxSeedingTime` and `SeedingTimeLimit` were 60 times too short (minutes read as seconds).
- `EditTorrentTracker` failed on qBittorrent ≥ 5.2 (`url` parameter) and `SetTorrentShareLimits` on ≥ 5.2 / 5.3
  (required `shareLimitAction` / `shareLimitsMode`).
- Sentinel values: "never" timestamps decoded as 1969/1970 dates, sizes as `-1` bytes, "not computable" average
  speeds as unlimited, "no limit" limits (`0`) as 0 B/s, session cookies as expired.
- `TorrentTracker` URLs were re-encoded by `url.Parse` (the DHT / PeX / LSD pseudo-entries became
  `%2A%2A%20%5BDHT%5D...`).
- Marshaling: `json.Marshal` of a zero `TorrentInfo` / `TorrentTracker` / `TorrentWebSeed` panicked on the nil
  URL, and values (not pointers) of `TorrentInfo`, `TorrentGenericProperties`, `TorrentTracker` and
  `TorrentWebSeed` skipped the custom `MarshalJSON` (pointer receivers): every `MarshalJSON` now has a value
  receiver and handles zero values.
- Sync partial updates (`rid` > 0) were decoded into full structs, so absent keys looked like zero values.
- Concurrent requests on an expired session each triggered their own login.
- `PasswordAuth` with wrong credentials retried the login on every request (and every goroutine waiting for a
  login sent its own), quickly getting the client IP banned by the server (5 failures by default): concurrent
  requests now share the outcome of a single login and, once the server rejected the credentials (`401`, or
  `"Fails."` on qBittorrent ≤ 5.1), the automatic logins fail with that rejection without any request until an
  explicit `Login` succeeds. Network and context errors are not kept.
- The server state numbers sent as strings (`global_ratio`, `read_cache_hits`, `write_cache_overload`,
  `read_cache_overload`) are formatted with the server system locale (`1,00`, `1.234,56`, `1,234.56`,
  `1 234,56`): they failed the decoding of the whole sync update (`SyncMainData` / `GetMainDataDelta` failed on
  every poll). They are now parsed leniently, and a value that still cannot be parsed leaves the field unset.
- Responses whose `Content-Type` carries parameters other than the exact `text/plain; charset=UTF-8` (e.g.
  `application/json; charset=utf-8`, behind a reverse proxy) failed with an `InternalError`: the media type is
  now compared alone.
- `GetDirectoryContent` / `GetDirectoryContentWithMetadata` refused the Windows UNC paths (`\\server\share`) of a
  Windows server.
- Preference comments gave wrong units (e.g. speed limits in KiB/s instead of bytes/s); obsolete v4 keys were
  mapped and many v5 keys missing.
- URLs decoded twice by the server: `RemoveTorrentTrackers` (qBittorrent ≥ 5.0.4), `ReannounceTorrents` with tracker
  URLs (≥ 5.2) and the web seed methods (≥ 5.1) sent the URLs raw, but the server percent-decodes them once more
  after the form decoding (and loses the non Latin-1 characters): a URL with `%2B`, `%20` or `%2F` was not matched
  (tracker not removed or reannounced) or stored decoded (`a%2Bb` as `a+b`, `my%20file` refused with a 400), and
  non ASCII characters were mangled. The library now escapes them so that the server gets the exact URL; a `|`
  inside a tracker URL works too. `RemoveTorrentTrackers` also removes them on qBittorrent 5.0.0 to 5.0.3, which do not
  decode (for a single torrent, the URLs still there are sent again as is). Documented: on qBittorrent 5.0.0 to 5.0.3
  the first, escaped, request also removes a tracker of the torrent whose URL is that escaped text (`a%252Bb` when
  removing `a%2Bb`, `%C3%A9` when removing `é`).
- `AddTorrentCreatorTask` (trackers, URL seeds) and `FetchTorrentMetadata` / `SaveTorrentMetadata` (`source`) are
  decoded twice by some server versions only (creator ≥ 5.2, metadata 5.2.0 to 5.3.0): the library escapes the
  characters a URI cannot contain (non ASCII characters were mangled, a `|` was refused), which gives the same
  URL on every version; see their godoc for the escapes those versions still decode.
- The read endpoints taking free text (`GetTorrentList` category and tag filters, `GetFreeSpaceAtPath`,
  `GetDirectoryContent*`, `GetNetworkInterfaceAddresses`, `LoadClientData`, `GetRSSArticlesMatchingRule`,
  `SaveTorrentMetadata`, `DownloadTorrentContentFileByPath`) are sent as POST: qBittorrent ≤ 5.3.0 turns the `+` of a
  query string into a space (a category `c++` matched nothing, a file name with a `+` was not found).
- `Login` (`PasswordAuth`) always failed with a `401` on an IPv6 literal endpoint (`http://[::1]:8080`, the
  `Origin` header dropped the brackets) and behind a reverse proxy rewriting the `Host` header (e.g. nginx
  `proxy_set_header Host $proxy_host`, the `Origin` named the proxy): the login sends no `Origin` header any more,
  which every v5 server accepts (its CSRF protection passes a request with neither `Origin` nor `Referer`).
- Any `403`, including the `Cannot write to directory` of `SetTorrentSavePath` / `SetTorrentDownloadPath`,
  triggered a login and replayed the request: only the `403` of a missing session does now. Behind a reverse
  proxy replacing the error pages (nginx `error_page`, a WAF), the `403` of a missing session lost its `Forbidden`
  body and the automatic login never happened: a `403` whose body is not `text/plain` (qBittorrent sends every
  error as `text/plain`) is taken for a missing session too.
- `SyncTorrentPeers` merged wrong deltas when the peers of several torrents were polled (one `TorrentPeers` per
  torrent): the server keeps a single peers sync state per session, not per torrent, so a delta could be computed
  against the last response of another torrent (the peers that left stayed in the merged state). The client now
  asks for a full update whenever its previous `sync/torrentPeers` request was for another torrent, failed, or
  was a `GetTorrentPeersDelta` call, and serializes these requests. The documentation of `SyncMainData`,
  `SyncTorrentPeers` and `APIKeyAuth` tells that the sync states are per session (one state per session; the
  `Client`s sharing an API key share them; several `MainData` states on a session get a full update at each poll).
- `New` set its cookie jar on the `http.Client` given to `WithHTTPClient` (`http.DefaultClient` got a
  process-wide jar, two `Client`s on one `http.Client` shared their session): it works on a shallow copy, with its
  own jar unless the given client has one (used as is: the `Client`s sharing it share their sessions). The
  documentation of `WithHTTPClient` also tells that an `http.Client` `Timeout` cuts the streamed downloads.
- Redirects were followed: behind an http → https redirect, the login `POST` was replayed as a `GET` without its
  form (or, for a `307` / `308`, with the credentials to the redirect target) and the answer could be recorded as
  a rejection of the credentials, which stopped the automatic logins. The client refuses the redirects with an
  error naming the target, unless the `http.Client` of `WithHTTPClient` has its own `CheckRedirect` (applied to
  every request but the logins, which are never redirected).
- A `200` web page (a reverse proxy login page, an SSO portal, the WebUI of a wrong path) made the calls without
  result (`StopTorrents`, `DeleteTorrents`, ...) succeed silently: a non-empty `text/html` answer is an error for
  every call but the streamed downloads. A `Content-Type` the server never sends is a plain error saying the
  answer is not a qBittorrent API response, instead of an `InternalError`.
- A response body left partly unread (the end of a chunked JSON body after its decoding, a body the method does
  not read, the end of a long error message) made the Go HTTP client open a new connection for the next request
  (always with Go 1.24, sometimes with newer versions): the client reads up to 4 KiB of it before closing it.
- A query string in the API endpoint (e.g. a token required by a reverse proxy) was replaced by the parameters of
  the `GET` requests: it is sent with every request, before the API parameters.
- Category names with a `\n` and tags with a `,` were sent as is: the server splits the tag lists on `,`
  (`CreateTags(ctx, []string{"a,b"})` created the tags `a` and `b`, `DeleteTags` deleted them) and the list of
  `DeleteCategories` on `\n` (such a category could never be deleted). They are refused before any request.
- Concurrent `RotateAPIKey` calls with `APIKeyAuth` could leave the client with a key the server no longer
  accepts (keys swapped in response order) or fail with a `403`: rotations are serialized.
- `ReadTorrentFiles` (v1 `ReadTorrentsFiles`) silently dropped a file whose base name was already read; `New`
  panicked on a nil `WithHTTPClient`; `TorrentListFilters{Hashes: []string{}}` listed every torrent.
- A speed limit above 2147483647 bytes/s was silently truncated by the server (it stores limits in 32 bits ints):
  the limit setters refuse it.
- Sync: the peer countries stayed in the merged `TorrentPeers` once the country resolution was turned off.
- Go → wire → Go was not the identity for zero values (empty magnet URI, tags, web seed URL and peer files came
  back as empty non nil values); the web seed URLs the server sends "pretty decoded" (a raw space next to `%2B`)
  lost their escapes.
- `ApplicationPreferences.String` / `GoString` printed the credentials; the README example printed the
  preferences and deleted every torrent of the server (now only the ones it added).
- `GetCookies` / `SetCookies` need qBittorrent ≥ 5.1 (404 on 5.0): documented.
- The endpoint query (e.g. a token of a reverse proxy) leaked in the transport errors (the URL of a `*url.Error`,
  the `Location` of a refused redirect) and in `Client.String`: the URLs are printed without their query, user info
  and fragment.
- `fmt` verbs other than `%v`, `%s`, `%q` and `%x` (`%d`, `%t`, ...) printed the password, the API key and the
  other secrets of `Auth`, `*Client`, `ApplicationPreferences`, `Cookie` and `TorrentSSLParameters` by reflection;
  `Cookie` values and SSL private keys were printed in clear by every verb. They implement `fmt.Formatter` now.
- `ApplicationPreferences.String` / `GoString` panicked on preferences the JSON encoding refuses (a `NaN` or
  infinite `MaxRatio`, an unsupported `ScanDirs` value): they print a placeholder carrying the error.
- `SetApplicationPreferences` with `MaxRatioEnabled` (or `MaxSeedingTimeEnabled`, `MaxInactiveSeedingTimeEnabled`)
  true but no value made qBittorrent ≤ 5.1 set the global limit to 0: every seeding torrent reached it at once
  (stopped, or removed with `MaxRatioAct`). It is refused before any request (qBittorrent ≥ 5.2 ignores it).
- `SetApplicationPreferences` with a `WebUIUsername` shorter than 3 characters or containing `:`, or a
  `WebUIPassword` shorter than 6, got a `400` from qBittorrent ≥ 5.2 after the keys before them were applied: they
  are refused before any request (the rules of the server and of its WebUI, lengths in UTF-16 code units).
- `Login` did not check the credentials while the session was valid (the server accepts the login of a valid
  session without checking them): a changed WebUI password went unnoticed. The login is sent without the session
  cookie.
- A `.torrent` file name with a line break could end the part header of the multipart upload and inject headers or
  parts: `\r` and `\n` are percent-encoded (as the `mime/multipart` of newer Go versions does).
- List separators inside values: a search plugin name or path with `|` was split by the server (refused), a `|` in
  a plugin URL is percent-encoded; a hand-built `AddNewTorrents` URL with a line break was split into two URLs
  (a control character is refused).
- The default HTTP client had no timeout: a frozen server blocked every call forever (contexts without deadline).
  It waits at most 30 s for the response headers now.
- An endpoint with user info sent it as Basic credentials with every request (each rejected attempt counting
  towards the server ban of the client IP), and an endpoint ending with `/api/v2` failed with obscure `404`s: both
  are refused by `New`, as an endpoint that is not an http(s) URL.
- The request errors did not name the API method: they start with it now (`torrents/add: 409 Conflict`).
- `TorrentInfo.Hash` was documented as the v1 info hash for hybrid torrents: the server identifies them by their
  truncated v2 info hash (libtorrent `info_hash_t::get_best`, servers built with libtorrent 2.0).
- Documentation: the asynchronous `RenameTorrentFile` / `RenameTorrentFolder` (paths with the root folder) and
  `SetTorrentLocation`, the errors and silent no-ops of the RSS and search methods, the whole KiB/s storage of the
  preference speed limits, the server normalizations of `SetApplicationPreferences`, the source field of the
  torrent creator on qBittorrent 5.0.0 to 5.0.2, the unsigned `cunits.Bits` sizes, and the `cunits` methods of
  a `Speed` that do not know `UnlimitedSpeedLimit()` (check `IsUnlimited` first).
- `fmt` printed the secrets of an `Auth` it reached by reflection (a field of a struct of the caller, where it cannot
  call the methods of `Auth`), and those of a `Client` printed by value (the API key, the endpoint query, also
  through the bad verbs `%s`, `%q`, `%t` that print a pointer to a struct one level deep): they are kept behind
  pointers to strings, which `fmt` prints as addresses. `Cookie.Value` and `TorrentSSLParameters.PrivateKey`
  (exported fields) are printed in clear there: documented. After a failed login, a `Client` printed by value
  showed the cookies the login was sent with (the session ID, the cookies of a reverse proxy): they are no longer
  kept once the login ends.
- The default HTTP client kept the idle connections 90 s, the server drops them after 7 s: a `POST` sent on a
  connection the server was closing failed with an `EOF` (the Go HTTP client does not retry it). It closes them
  after 5 s; `WithHTTPClient` documents it.
- A goroutine waiting for the login, the `sync/torrentPeers` request or the `RotateAPIKey` of another one ignored its
  context (it waited for the other request to end): the waits end with the context of the caller.
- The logins were sent without any cookie of the jar: a reverse proxy requiring its own cookie refused them. They
  leave out the session cookies only (`SID`, `QBT_SID_<port>` and the names the earlier logins created).
- The `401` of a reverse proxy requiring its own authentication was taken for a rejection of the credentials, which
  stopped the automatic logins: only a `401` confirmed as a rejection is `ErrCredentialsRejected` (see below).
- `Logout` without a session returned the `403` of the server (the README example panicked on it): it succeeds.
- `AddNewTorrents` / `ParseTorrentMetadata`: two file names differing after a `;` reached the server as the same
  name (it splits the `Content-Disposition` header on `;` and keys the files by name): one torrent was silently
  dropped. `;` and `%` are percent-escaped. The `.torrent` extension check (case-sensitive) refused valid files,
  and an invalid file was only refused by the server after it added the URLs (a `415`): each file is checked as
  bencoded data with an info dictionary instead, whatever its name.
- Magnet URIs: `AddNewTorrents` and `MagnetURIInfoHashes` refused the `xt` topics libtorrent reads (`xt.1=`, `XT=`)
  and `MagnetURIInfoHashes` accepted a `urn:btmh:` hash of another function than SHA-256 (libtorrent 2 refuses the
  whole URI); it reads the text the server receives as libtorrent does (the fragment ends the last value, a base32
  `1` is an `I`). No v5 server handles `bc://bt/` URLs: they are refused; an http(s) URL without a path is accepted.
- `UninstallSearchPlugins` with a name holding `*`, `?`, `[` or `]` deleted other plugins (the server deletes the
  files matching `<name>.*`): refused.
- Search job IDs, search result `limit` / `offset`, `LogFilters` / `PeerLogFilters` `LastKnownID`,
  `TorrentListFilters` `Limit` / `Offset` and the torrent creator `PieceSize` / `PaddedFileSizeLimit` above the 32
  bits range of the server were read as 0 or as the default (`GetSearchStatus` returned another job): refused, and
  `GetSearchStatus` checks the job returned.
- `SetRSSAutoDownloadingRule` sent the `TorrentParams` tags with a `,` (dropped by the server when the rule adds a
  torrent) and categories with a `\n`, and `AddNewTorrentsOptions.Category` too (the server creates the
  missing category, which could then never be deleted): refused, as by the other methods.
- `SearchResult.NumLeeches` / `NumSeeds` above 2147483647 (a plugin prints any integer) failed the decoding of the
  results on 32-bit platforms: they are `int64`.
- `DownloadTorrentContentFileByPath(" 1")` downloaded the file of index 1 (the server trims the number), and a path such as
  `"99999999999"` (no 32 bits int) was refused.
- `RemoveTorrentTrackers(ctx, []string{AllTorrents}, ...)` failed on qBittorrent 5.1, which reads `*` as every
  torrent: it is sent as `*`.
- `TorrentCreatorTask.WebSeeds` was `[""]` for a task without web seed (now `nil`, as the trackers).
- `New` printed the query and the user info of an endpoint that does not parse back in its error, and panicked on a
  nil `ClientOption` (now ignored).
- Documentation, checked against the server sources: the torrent ID rules on libtorrent 1.2 servers and the ID
  change of a hybrid torrent added from its v1 hash (`InfoHashes.TorrentID`), the metadata `FetchTorrentMetadata`
  holds (and when `TorrentMetadata.MagnetURI` misses it), the polling of `FetchTorrentMetadata` that must be bounded,
  the content removal of `DeleteTorrents`, the tracker counts (`-1`), the category error codes, the translated
  `HTTPError.Message`, the session a `NoAuth` client keeps, `Login` under an authentication bypass,
  `GetRSSArticlesMatchingRule` (keyed by feed name), the empty RSS item path (the root folder), `TorrentContent.IsSeed`
  and the availabilities, `PaddedFileSizeLimit`, `SetTorrentDownloadPath`, `ScanDirs`, the peer countries (`null`
  since 5.2), `UseSubcategories`, `BuildInfo.Platform`, several preferences notes, the hidden entries of
  `GetDirectoryContent`, the ratio and popularity caps, `ReannounceTorrents` (DHT since 5.2), `AddTorrentPeers` (IP
  literals), the edits to the same URL, and the trimming of the RSS values by qBittorrent 5.0.0 to 5.0.3.
- `SyncMainData` after a failed poll asked for the changes since its last response: when the server had processed
  the request (its answer lost on the way), qBittorrent ≤ 5.2 computed the next deltas from the lost answer, and a
  torrent it added came back for good without its name, size or state. A failed poll now resets `state.RID` (the
  next poll is a full update), and the `sync/maindata` request is a `POST`, which the Go HTTP client does not send
  again by itself (it replayed the `GET` whose answer it lost on a reused connection, without any error).
- `GetTorrentList` with a `Hashes` filter holding only empty strings (e.g. the empty `InfoHashV2` of a v1 torrent)
  listed every torrent (the server skips the empty parts of the list): it returns an empty list without request.
- `Login` opened a new server session without ending the one it replaced, which the server kept until the WebUI
  session timeout: qBittorrent ≥ 5.3 keeps 15 sessions at most and dropped the least recently used one (a browser
  tab, another program) when a client logged in repeatedly. The replaced session is ended (a best-effort
  `auth/logout` carrying its cookie only), also by the automatic login that follows the error page of a reverse
  proxy (a `403` taken for a missing session, which may hide an `AccessDenied` error on a live session), not by the
  one that follows the `Forbidden` of an expired session. An answer to a request sent before the `Login` can no
  longer set the cookie of the ended session again (qBittorrent ≥ 5.2 refreshes it after a change of the WebUI
  settings): the jar drops it instead of replacing the session of the `Login` (the next request logged in again).
- A `text/plain` `401` answered to a login or to Basic credentials was taken for a rejection of the credentials,
  which stopped the automatic logins, although qBittorrent answers the same `401` to a request failing its Host
  header validation or its CSRF protection (e.g. behind a reverse proxy passing the client `Host`), and so do
  reverse proxies written in Go: the rejection is confirmed by a request without credentials nor session, which
  only a server that checked the credentials answers with the `403` of a missing session (whatever its body: the
  error page of a reverse proxy replacing it is taken for it, as for the automatic login, and the `401` is
  confirmed whatever its own body too: behind such a proxy a wrong password made every request send a new failed
  login, until the server banned the IP of the proxy).
- `Logout` returned the `403` of a missing session when a reverse proxy replaced it by its error page.
- The name of every cookie a login answer created was learnt as a session cookie (and left out of the next logins),
  e.g. the sticky cookie a load balancer sets: only a cookie a successful login created, shaped like a session ID
  of qBittorrent, is.
- A category name the server can not store (`\`, a leading or trailing `/`, `//`) was sent: `AddNewTorrents` and the
  RSS rules added the torrents without category, silently. It is refused (`CreateCategory`, `EditCategory`,
  `SetTorrentCategory` too).
- A seeding time limit below a minute was sent as `0` minutes, a limit reached at once (the torrents stopped or
  removed as soon as they seeded): it is refused, also in the `TorrentParams` of `SetRSSAutoDownloadingRule`, which
  now refuses a negative share limit other than the sentinels and a ratio limit that is not a finite number too.
- `RemoveTorrentTags` refused a list holding a blank tag (a no-op for the server, which trims it): only a list
  without any tag (nil, empty, empty strings), which the server reads as every tag, is refused.
- `ReannounceTorrents` with empty tracker URLs announced to every tracker (and the DHT): an empty URL is refused.
- `GetLog` / `GetPeerLog` with a `LastKnownID` below `-1` (e.g. `math.MinInt32`) made the server compute an overflow
  (no entry): refused, `-1` asks for every entry. `DownloadSearchResult` refused an empty plugin name for a magnet
  link, which the server does not use.
- `MagnetURIInfoHashes` accepted a `MAGNET:?` scheme that libtorrent refuses (a hand-built URL; `url.Parse` writes the
  scheme in lower case); `TorrentMetadata.WebSeeds` decoded an empty web seed as an empty URL (now nil, as
  `TorrentWebSeed.URL`).
- `New` accepted an endpoint holding the API path in another form than a `/api/v2` suffix (`/api/v2/.`, `/API/V2`,
  `/api/v2/auth/login`). A `200` answer whose body has no valid `Content-Type`, or is an XHTML page, made the calls
  without result succeed silently: refused, as an HTML page.
- Error messages: the validation errors quoted the URLs of the caller with their query (a tracker passkey, a token):
  they print them without it; the `"Fails."` answers of qBittorrent ≤ 5.1 now name the API method, and
  `ErrTorrentsNotAdded` follows it (`torrents/add: no torrent was added: 409 Conflict`); the automatic login no
  longer repeats `executing request failed` (nor does `ErrTorrentsNotAdded` for a `409`), an `HTTPError` no
  longer repeats a `401 Unauthorized` body, and a `Login` ended by its context before any wait says `login not
  sent`. A `text/plain` answer to a method returning a typed result was an `InternalError`: a plain error, as the
  other answers with an unexpected `Content-Type`.
- Documentation, checked against the server sources: the full updates of `SyncMainData`, `GetMainDataDelta`,
  `SyncTorrentPeers` and `GetTorrentPeersDelta` (when the server sends one, without removal list: the README loop
  finds the removed torrents), the subcategories `DeleteCategories` deletes and the parent category their torrents
  move to (qBittorrent ≥ 5.2), the http(s) URLs `AddNewTorrents` counts as added on qBittorrent ≤ 5.1 once their
  download starts, the share limits `EditCategory` resets on qBittorrent 5.2, the search jobs that belong to the
  WebUI session that started them on qBittorrent ≤ 5.2, the clone of `CloneRSSAutoDownloadingRule` (disabled,
  without matches), the RSS rules and preferences that can not be sent back whole, the peers `BanPeers` ignores, the
  `500` of `DownloadTorrentContentFile` right after a rename (qBittorrent 5.3), the `%p` verb that prints the
  `Cookie` value and the SSL private key, the ratio and popularity caps, the lookup of a hybrid torrent by its v1
  hash, the whole KiB/s of `SetSpeedLimits`, the Qt version of `BuildInfo`, `OptimizeAlignment`, the unparsable
  server state numbers, the parent categories `CreateCategory` creates (always on qBittorrent ≥ 5.2, only while
  subcategories are enabled before), the subcategories the `Category` filter of `GetTorrentList` matches too (same
  rule), the dotfiles the torrent creator always skips on qBittorrent < 5.3 (whatever `IgnoreDotfiles`), the
  trackers `EditTorrentTracker` replaces (every one equal to the given URL as QUrl values), the key a failed
  `RotateAPIKey` may still have rotated, the 256 tasks the torrent creator keeps (finished ones removed to make room, in no
  specified order: fetch and delete the tasks before adding more),
  the trackers methods supporting `AllTorrents`, the `User-Agent` of `WithUserAgent("")`, and the README `Usage`
  program, which restores the preference it changes.
- `AddRSSFeedOptions.RefreshInterval` / `SetRSSFeedRefreshInterval` above `math.MaxInt32` seconds (e.g.
  `math.MaxInt64` meant as "never") overflowed the next refresh time of the server (nanoseconds since 1970): the feed
  was refreshed at every refresh of the session. Refused, and so is an interval below a second (whole seconds on
  the wire: sent as 0, the global interval).
- `SetRSSAutoDownloadingRule` sent `TorrentParams` SSL parameters that are not PEM encoded (the server drops them
  when the rule adds a torrent) and a `Priority` / `IgnoreDays` beyond a 32 bits int (read as 0): refused, as by
  `AddNewTorrents` (`""`, no SSL parameters, the value the server sends back, is accepted). A `SeedMode` set alone
  (a rule read from qBittorrent ≥ 5.3) was lost by qBittorrent ≤ 5.2, which reads `skip_checking`: a
  `SkipChecking` or `SeedMode` set alone is sent in both keys, as by `AddNewTorrentsOptions.SkipChecking`.
- `AddNewTorrents` sent an http(s) URL as `url.URL.String` writes it: its query as it is (`RawQuery`), its path
  and fragment escaped again once decoded (`'`, `(`, `)`, `!`, `*`, `[`, `]` escaped as soon as they hold a space
  or a non ASCII character, an escaped `/` decoded: another URL), `FetchTorrentMetadata` the source with its
  spaces, non ASCII characters and `|` percent-encoded: qBittorrent ≥ 5.3.1, which finds the metadata it holds by
  the exact text, did not match them (the `.torrent` file downloaded again, `FilePriorities` refused with a `400`).
  The path and the fragment are now sent as given (`RawPath`, `RawFragment`), escaped as `FetchTorrentMetadata`
  escapes the source: both send the same text for a URL parsed from the source, but for an upper case scheme, an
  empty fragment, a second `#` in the fragment, spaces ending the source (trimmed by `FetchTorrentMetadata`), lower
  case percent-escapes in the host and the characters `url.URL` escapes in a user information (documented). On qBittorrent 5.2.0 to
  5.3.0, which decode the fetched source once more, such a URL still misses the metadata: add it with
  `TorrentMetadata.MagnetURI()` (documented).
- A category name holding a `\r` was refused: only the `\n` the server splits the `DeleteCategories` list on is.
  `CloneRSSAutoDownloadingRule` refused the empty rule names, which the server handles: accepted.
- `BasicAuth`: the rejection guard sent the requests concurrently after any answer but a `401`, the `403` of a
  banned client IP and the `5xx` or error page of a reverse proxy included, and kept them concurrent once the server
  session expired: a burst then sent rejected credentials once per request (a changed password got the IP banned,
  the IP of a proxy banning everyone behind it), each request opening its own session (qBittorrent ≥ 5.3 drops the
  least recently used one beyond 15, e.g. a browser tab). The requests are sent one at a time until an answer of
  the server proves that it accepted the credentials (a success or an error of the API itself, carrying the cookie
  of the session the server opened: the text or page of a reverse proxy, such as the "404 page not found" of a
  proxy written in Go while the server restarts, proves nothing), and again whenever the cookie jar no longer holds
  the session cookie (the server expires it with the session): the server checks the credentials of concurrent
  requests once. A rejection met by a concurrent request is no longer recorded once the credentials were accepted
  again since it was sent. Documented: the requests sent while the jar holds the cookie of a session the server
  ended (a restart, a WebUI session timeout lowered while the session was idle, a cookie jar given with
  `WithHTTPClient` that already holds such a cookie, a `Logout` answered by a reverse proxy page) each have their
  credentials checked (with such a cookie, a text answer of a reverse proxy, such as the "404 page not found" of a
  proxy written in Go, is taken for an answer of the server too),
  a reverse proxy removing the session cookie keeps the requests one at a time, and `NoAuth` opens one
  session per concurrent request without session.
- The web seed methods (`AddTorrentWebSeeds`, `RemoveTorrentWebSeeds`, `EditTorrentWebSeed`) sent a URL as
  `url.URL.String` writes it: once its path held a space or a non ASCII character, `(`, `)`, `!`, `*`, `'` were
  escaped and `%2F` decoded, another URL for the server, which compares the web seeds as QUrl values: a web seed
  written so (`Amélie(2001)`) was not removed (`nil` error) nor edited (`409`), and added a second time. They send
  it as written, as `AddNewTorrents` (the characters a URI cannot contain escaped: a space in the query is no
  longer refused with a `400`). Documented: the web seeds of a `.torrent` file are held as libtorrent escaped them
  (use the URLs `GetTorrentWebSeeds` returns), and those libtorrent escaped leave the list of the server but not
  libtorrent when removed (a server limitation: they come back at the next change of the web seeds).
- A hash list holding an empty hash (`[]string{AllTorrents, ""}`) acted on every torrent in `SetTorrentTags` and
  `RemoveTorrentTrackers` (the server skips the empty parts of the list) and on none elsewhere: an empty hash, or one
  holding `|`, is refused before any request by every method taking a list of hashes.
- X9.42 Diffie-Hellman parameters (`openssl dhparam -dsaparam`, OpenSSL 3) were refused (`SetTorrentSSLParameters`,
  `AddNewTorrentsOptions.SSLParameters`, the RSS rule `TorrentParams`): the server stores them as is. The RSS rule
  documentation said the server drops the SSL parameters it cannot load: only a certificate or a private key; a
  rule read back with Diffie-Hellman parameters that are not PEM encoded cannot be sent back unchanged
  (documented).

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
- `RSSAutoDownloadingRule.SavePath`, `AssignedCategory`, `AddPaused` (legacy keys the servers ignore whenever
  `torrentParams` is sent: use `TorrentParams`).
- The `github.com/hashicorp/go-cleanhttp` dependency: the library builds its default HTTP client itself (a transport
  of its own, configured as `http.DefaultTransport`, with the same limits as before: 30 s for the response headers,
  idle connections closed after 5 s), no change for the callers.
- The v1 names renamed after the v2 naming rules (methods, types, fields, constants: see the migration guide), and
  the `UnlimitedSpeedLimit` variable (now a function).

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
