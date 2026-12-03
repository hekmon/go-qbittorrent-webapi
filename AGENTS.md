# Agent Guidelines — go-qbittorrent-webapi

> **Audience**: This document is for **developers and agents** who write or modify code in this repository. It contains global architectural rules, coding patterns, and conventions. It is **not** end-user documentation.
>
> **Scope**: `AGENTS.md` defines **how to code** (structure, patterns, naming). `README.md` defines **how to use** the library (installation, examples, API surface). Keep these concerns separate: never explain implementation details in `README.md`, and never add usage tutorials in `AGENTS.md`.

## Table of Contents

- [Interaction Rules (Critical)](#interaction-rules-critical)
- [Project Overview](#project-overview)
- [File Layout & Naming](#file-layout--naming)
- [Go Style, Idioms, and Error Handling](#go-style-idioms-and-error-handling)
- [Data Types and Structs](#data-types-and-structs)
  - [Optional Fields](#optional-fields)
  - [Enum-like Types](#enum-like-types)
  - [Undocumented Fields](#undocumented-fields)
  - [Large Flat Structs](#large-flat-structs)
- [Custom JSON Marshaling](#custom-json-marshaling)
- [Partial Objects: Deltas and States](#partial-objects-deltas-and-states)
- [Implementing a New Endpoint](#implementing-a-new-endpoint)
- [HTTP Internals (request.go)](#http-internals-requestgo)
- [Authentication and Concurrency](#authentication-and-concurrency)
- [Running the Integration Tests](#running-the-integration-tests)
- [Dependencies](#dependencies)

## Interaction Rules (Critical)

- **Never** write, edit, delete, or create any file in the repository unless the user **explicitly** asks for it.
- If the user says "propose me something", "what do you think", "suggest", etc., respond **in the conversation only**.
- An action on the repository (write, edit, delete, move, git commit, etc.) must **always** be preceded by an explicit request from the user.
- When in doubt, ask for confirmation before modifying anything.

## Project Overview

This is a **Go client library** for the [qBittorrent v5 Web API](https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)), module `github.com/hekmon/go-qbittorrent-webapi/v2` (package `qbtapi`).

It targets **every qBittorrent v5 release**, from the minimum supported one to the newest tested one (the `MinSupported*` / `LatestTested*` `Version` constants of `client.go`, kept in sync with `scripts/test-matrix.sh`). The wiki documents the 5.0 API only and lags behind the server: the qBittorrent sources (`src/webui/api/*.cpp`, `webapplication.h`) and their `WebAPI_Changelog.md` are authoritative for the wire format, for the endpoints and keys the wiki does not document, and for the version that introduced them. Never gate a method on the server version: document the minimum version instead (an older server answers with its own `404`: the bare `Not Found` on qBittorrent ≤ 5.1, which callers tell from an unknown object by comparing the `Version` of the server with the documented minimum). Versions are compared with `Version.Compare` / `AtLeast` (numeric), never as strings.

It exposes a stateful `Client` object, safe for concurrent use, that authenticates with one of four modes (`PasswordAuth` cookie session with automatic re-login, `APIKeyAuth`, `BasicAuth`, `NoAuth`). It is **not** an application or a service: there is no `main`, no CLI flags, and no internal logging.

## File Layout & Naming

### Directory & File Layout

| File | Role |
|------|------|
| `doc.go` | Package documentation (overview, minimal example, authentication modes, supported servers, links to the wiki and `CHANGELOG.md`). No code. |
| `client.go` | Constructor (`New(endpoint, auth, opts...)`, which validates the endpoint: http(s), a host, no user info, no API path (`/api/v2` ending its path, in any case, or followed by an API scope); the default client waits 30 s at most for the response headers and closes the connections idle for 5 s, before the server drops them after 7 s; a nil option is ignored), `Client` struct definition (its mutable state, the endpoint query kept apart from its URL, and the locks guarding it: `semaphore`, a 1-slot channel whose wait ends with the context), HTTP client setup (`newDefaultHTTPClient`: a transport of its own, configured as `http.DefaultTransport`, never shared with the rest of the program; a shallow copy of the client of `WithHTTPClient`, which is never modified, its cookie jar wrapped by `sessionJar`, which drops the cookies of the ended sessions, and the redirect policy `redirectPolicy`), the `Auth` type (private fields, the secret behind a pointer to a string, built only by `PasswordAuth` / `APIKeyAuth` / `BasicAuth` / `NoAuth`, validated by `New`) and the `String` / `GoString` / `Format` methods that keep secrets out of printed values. Also contains the `Version` type (`ParseVersion`, numeric `Compare` / `AtLeast`) and the supported-server `Version` constants `MinSupportedQBittorrentVersion` / `MinSupportedWebAPIVersion` (oldest supported release) and `LatestTestedQBittorrentVersion` / `LatestTestedWebAPIVersion` (newest release of the test matrix): update them, with the values of the server `webapplication.h`, when the matrix changes. |
| `request.go` | **Internal** HTTP plumbing: `requestBuild`, `requestExecute` (and its retry body `requestAttempt`, behind the rejection guard of `BasicAuth`, `basicAuthAttempt`), `requestSend` (and `addJarCookies`), `credentialsRefused` (the confirmation of a `401`), `requestExtract`, `isHTTPStatus`. These must never be exposed publicly. |
| `api_auth.go` | Authentication domain (`Login`, `Logout`, `ErrNoLoginSession`, `ErrCredentialsRejected`) and the serialized login used by the automatic re-login (`renewLogin`, `loginLocked`, then `adoptLoginSession` / `endSession`, which take the new session over). |
| `api_app.go` | Application domain (`GetApplicationVersion`, `SetApplicationPreferences`, etc.). |
| `api_torrents.go` | Torrents domain (`GetTorrentList`, `AddNewTorrents`, etc.). |
| `api_<domain>.go` | Other API domains: `api_transfer.go`, `api_sync.go`, `api_log.go`, `api_rss.go`, `api_search.go`, and the two domains the wiki does not document, `api_clientdata.go` (client data) and `api_torrentcreator.go` (torrent creator). One file per domain. |
| `helpers.go` | Public helpers (`String`, `Int`, `Int64`, `Bool`, `Float64`, `Duration`, `Bits`), domain-specific value types (e.g. `Speed`), the private printing helpers of the types holding a secret (`redactSecret`, `formatRedacted`), the private wire format helpers (`timeFromUnix`, `bitsFromBytes`, `speedFromRate`, `speedFromLimit`, `durationToMinutes`, ...), their `optional*` variants for pointer fields (`optionalSpeedFromLimit`, `optionalBitsFromBytes`, ...) and `optionalJSONValue` (tells a JSON `null` from an absent key). |
| `go.mod` / `go.sum` | Go module definitions (module path ending with `/v2`: every import of the package, in examples and docs, uses it). Keep external dependencies to a minimum. |
| `api_<domain>_test.go` | Integration scenario of the domain, run against a real server (see [Running the Integration Tests](#running-the-integration-tests)). `integration_test.go` holds the shared `newTestClient` / `newTestClientWithAuth` and the fixture helpers (`fixtureTorrent` and its `fixtureMultiFile` / `fixtureSeeded` / `fixturePartial` / `fixtureSingleFile` values, `fixtureContent`, `decodeBencode`, `generatedTorrentFile`, `fixturesURL`, `requireSeeder`). |
| `offline_test.go` | The server-less tests (see the bounded exception in [Running the Integration Tests](#running-the-integration-tests)), among them the golden tables of the parameter builders (`parameter_golden_tables`). |
| `fuzz_test.go` | Fuzz tests of the parsers of untrusted input (`TorrentFileInfoHashes`, `ParseVersion` / `Version.Compare`, `parseWireFloat`, `MagnetURIInfoHashes` / `MagnetURIFromInfoHash`): server-less too, they check properties (no panic, agreement with an independent reference or with themselves). `go test` runs their seed corpus (`f.Add` and `testdata/fuzz/<name>`, where `go test -fuzz` records a failing input: keep it, as a regression case). |
| `example_test.go` | Documentation examples, not tests: package `qbtapi_test`, one `Example…` function per `README.md` snippet, **without** `// Output:` comments, so `go test` / `go vet` compile them but never run them (no server needed). Keep each one identical in substance to its README snippet. |
| `README.md` / `CHANGELOG.md` | User documentation (see the scope note at the top) and the release notes ([Keep a Changelog](https://keepachangelog.com/en/1.1.0/), with a `v1 → v2` migration guide). |
| `scripts/test-matrix.sh` | Runs the whole test suite (with `-race`) against one Docker container per supported qBittorrent version (pinned image tags), provisioned with the fixtures of `testdata/`; `-n` / `--no-internet` runs it without internet access. |
| `scripts/release-check.sh` | The offline checks of a release: `gofmt`, `go vet` (native and `GOOS=linux GOARCH=386`), `go test -race`, and the offline tests built for linux/amd64 and linux/386, run in a Docker container. |
| `testdata/` | Fixtures copied into the test servers by the matrix script, all local (no test uses the internet): `qbtapi_dummy.py` (offline search plugin, copied as `qbtapi_dummy2.py` under another name), `qbtapi_slow.py` (offline search plugin whose search runs for a minute, to stop a running job), `smtp_sink.py` (SMTP sink), `tracker.py` (HTTP tracker recording the announces and answering them with the other peers of the torrent), `fixtures.py` (the deterministic content of the test torrents and their `.torrent` files, committed in `testdata/torrents/`: regenerate both together), `fixture_server.py` (HTTP server of the `.torrent` files, generated `.torrent` files and RSS feeds), `tcp_relay.py` (the WebUI relay of `--no-internet`). The script also starts a second qBittorrent instance in each container, seeding the fixtures. |

**Rule**: when adding a new endpoint, identify its qBittorrent API domain and place it in the corresponding `api_<domain>.go` file. Create a new file only for a domain that does not exist yet.

### Naming Conventions

- **Package name**: `qbtapi`.
- **API domain constant** (private): `<domain>APIName` (e.g. `torrentsAPIName = "torrents"`).
- **Public methods** on `*Client`: use descriptive action names matching the API operation, e.g. `GetTorrentList`, `SetApplicationPreferences`, `DeleteTorrents`. The rules below apply to every exported name; when a name departs from the server action, the godoc names the action (e.g. `DeleteCategories` says "(torrents/removeCategories)") and the README checklist gives the method next to the wiki title.
  - **Domain infix**: a method acting on torrents (taking `hash` or `hashes`) carries `Torrent` (`AddTorrentTrackers`, `SetTorrentForceStart`, `RenameTorrentFile`, `ToggleTorrentSequentialDownload`); an RSS method carries `RSS` (`GetRSSArticlesMatchingRule`); a search one `Search` (`SetSearchPluginsEnabled`). Types follow their method (`TorrentTrackerEdit` for `EditTorrentTracker`, `AddTorrentPeersResult` for `AddTorrentPeers`, `TorrentListFilters` for `GetTorrentList`).
  - **Getters**: `Get<Plural>` for a collection, never `GetAll<Plural>` (`GetCategories`, `GetTags`, `GetRSSItems`); the plural follows the slice argument or the returned collection (`InstallSearchPlugins(sources []string)`, `GetTorrentDownloadLimits` returning a map). A getter is named after what it returns: `GetMainDataDelta` returns a `MainDataDelta`; when a server action serves one item or all of them, provide one method each (`GetSearchStatus(id)`, `GetSearchStatuses()`).
  - **Verbs**: `Delete` destroys a server object (`DeleteCategories`, `DeleteRSSItem`, `DeleteTags`), `Remove` detaches something from a torrent (`RemoveTorrentTags`, `RemoveTorrentTrackers`, `RemoveTorrentWebSeeds`). A boolean parameter is named after what it sets (`enabled`, `deleteFiles`), never `value` or `enable` (`SetSearchPluginsEnabled(ctx, names, enabled)`, `SetTorrentForceStart(ctx, hashes, enabled)`).
  - **No abbreviation** in exported names (`FirstLastPiecePriority`, not `Prio`; `ConnectionsCount`, not `NbConnections`; `DescriptionURL`, not `DescrLink`), and Go initialisms in upper case (`WebUI`, `SSL`, `CSRF`, `UTP`, `TMM`, `UPnP`, `IO`, `BitTorrent`). Exception: the `ApplicationPreferences` fields keep the abbreviations of their wire keys (`DlLimit`, `MaxConnec`, `MaxRatioAct`), only with Go initialism casing.
  - **Types**: singular nouns for one object (`TorrentInfo`, `TorrentInfoDelta`); enum constants are prefixed by their type name, or by the type name without a trailing `Mode` / `Type` / `Status` / `Option` (`DynDNSServiceNoIP`, `EncryptionPreferred`, `TorrentTrackerWorking`).
- **Context first**: every public method that performs an HTTP call must take `ctx context.Context` as its first argument.
- **Parameter styles**: no pointer-to-primitive argument. An optional scalar takes its zero value as "not sent / server default" and the godoc says so (`GetRSSItems(ctx, withData bool)`, `MarkRSSItemAsRead(ctx, itemPath, articleID string)` with `""` for the whole item, `GetSearchResults(ctx, id, limit, offset int)` with `0` for the server default). Several optional inputs go in a `*XxxOptions` (or `*XxxFilters`) struct argument, `nil` meaning "server defaults" (`AddNewTorrentsOptions`, `CategoryOptions`, `AddRSSFeedOptions`, `TorrentListFilters`); a required settings struct is passed by value and its zero value must be safe (`ShareLimits{}` means "global limits", never "limits of 0").

## Go Style, Idioms, and Error Handling

### Named Return Values

Use **named return values**: `(result SomeType, err error)`. Use bare `return` when populating them; do **not** write `return nil, err`. Named returns may be omitted for trivial helpers (e.g. `String()`, `Int()`, `Bool()`) and standard-library interface implementations (e.g. `json.Unmarshaler`, `fmt.Stringer`) where the return values are self-evident.

### Error Wrapping

Wrap every error with `%w` before returning it. The error prefix should describe the **intended action** that failed (e.g. `"building request failed"`, `"executing request failed"`, `"reading file %q failed"`), not the name of the function returning the error.

```go
if err != nil {
    err = fmt.Errorf("building request failed: %w", err)
    return
}
```

In private helpers with many sub-actions, wrap each sub-action individually so the caller knows exactly which step failed:

```go
for _, field := range options.getFormFields() {
    if err = mp.WriteField(field[0], field[1]); err != nil {
        err = fmt.Errorf("writing %s to form field failed: %w", field[0], err)
        return
    }
}
```

### Logging and Panic

- **No logging** inside the library. Errors are always returned to the caller.
- Avoid `panic` for external or runtime errors. Validate inputs explicitly and return errors.
- `panic` is acceptable only for internal "should never happen" invariants that no caller value can trigger, to signal a bug in the library itself, not the remote server. A value built by the caller is not such an invariant, even in a `String()`: return an error, or print a placeholder (see [Large Flat Structs](#large-flat-structs)).
- Do not use generics or overly abstract helpers unless the existing codebase already uses them for the same pattern.

### Error Types

- `HTTPError{StatusCode, Message}` — for unexpected HTTP status codes. Built by `requestExecute` (never construct it in domain files); `Message` is the trimmed, size-bounded response body. Callers match it with `errors.As(err, &httpErr)` on a `HTTPError` value.
- `InternalError(string)` — for states that should never happen, i.e. library bugs (e.g. an output that is not a pointer). A successful answer that does not come from the qBittorrent API (a web page, a `Content-Type` the server never sends, a `text/plain` answer to a typed output) is a plain error (`foreignResponseError`), not an `InternalError`.
- Sentinel errors (`var ErrX = errors.New(...)`, matched with `errors.Is`) exist for the outcomes a caller must tell apart **whatever the server version**, when the versions report them differently, and for the client-side refusals of the same kind:
  - `ErrNoLoginSession` — `Login` / `Logout` called with an authentication mode that has no login session (returned without any request).
  - `ErrCredentialsRejected` — the server rejected the credentials: a refused login (`401` on qBittorrent ≥ 5.2, wrapped by `requestAttempt` for any `401` of a login or of a `BasicAuth` request, whatever its body, once `credentialsRefused` confirmed it; `"Fails."` on ≤ 5.1, built by `loginLocked`), and the requests refused by the rejected-login guards (`renewLogin` for the automatic logins of `PasswordAuth`, `basicAuthAttempt` for every `BasicAuth` request but the logins). The confirmation: qBittorrent answers the same `text/plain` `401` to a request failing its Host header validation or its CSRF protection (every version), and so do reverse proxies requiring their own authentication (`text/plain` for those written in Go, a page for the others); a request without credentials nor session cookie (`app/webapiVersion`, through `loginClient`, never counted as a failed attempt) gets the `403` of a missing session, as `requestAttempt` classifies it (`isMissingSessionResponse`: the bare `Forbidden`, or the error page of a reverse proxy replacing it), only from a server that checked the credentials; a proxy requiring its own authentication answers its `401` again.
  - `ErrTorrentsNotAdded` — `AddNewTorrents` added nothing (`409` on ≥ 5.2, `"Fails."` on ≤ 5.1).

  When the server sent an `HTTPError`, wrap both (`fmt.Errorf("%w: %w", ErrX, err)`) so that `errors.As` still finds it. Do not add other sentinels without a reason of the same kind; plain input validation errors stay plain errors.
- Every error of `requestExecute` starts with the API method of the request (`torrents/add: 409 Conflict`, see [HTTP Internals](#http-internals-requestgo)): the domain files do not repeat it, and no error ever holds a URL with its query (the endpoint query may carry a token).
- Always wrap the underlying error with context. Never discard it.

## Data Types and Structs

### Optional Fields

qBittorrent uses sparse JSON objects for updates. Represent optional fields as **pointers** with `omitempty`:

```go
type SomePreferences struct {
    SavePath *string `json:"save_path,omitempty"`
    Paused   *bool   `json:"paused,omitempty"`
}
```

**Exception**: slices and maps do **not** need pointer wrapping because they are already reference types with a native `nil` value (e.g. `Tags []string`, `Hashes []string`). When an **empty** slice or map must be sendable on purpose (it means something to the server, e.g. `ApplicationPreferences.ScanDirs`: `{}` removes every watched folder), use a pointer (`*map[string]any`): `omitempty` drops empty maps and slices, but not a non nil pointer to one.

**Exception**: structs used exclusively for multipart/form-data serialization (e.g. `AddNewTorrentsOptions`) do **not** need `json` tags at all, since they are manually translated into form fields rather than JSON-encoded.

Provide the existing helpers so callers can easily create pointers:
- `String(v string) *string`
- `Int(v int) *int`
- `Int64(v int64) *int64`
- `Bool(v bool) *bool`
- `Float64(v float64) *float64`
- `Duration(v time.Duration) *time.Duration`
- `Bits(v cunits.Bits) *cunits.Bits`
- `Speed.Ptr()` (like the `Ptr()` of the enum types)

### Enum-like Types

Use a dedicated type with typed constants and a `String()` method.

The qBittorrent API uses both string-encoded and integer-encoded enums. The underlying type is dictated by the API documentation — do not choose based on preference.

**String enums** represent API values verbatim. They do **not** need a `String()` method because their raw value is already meaningful. Every constant should have a trailing `//` comment describing what the value represents; the text should be copied straight from the official qBittorrent wiki documentation for that endpoint.

```go
type FilterState string

const (
    FilterStateAll    FilterState = "all"    // Every torrent (no filtering)
    FilterStateActive FilterState = "active" // Torrents transferring data
    // ...
)
```

**Numeric enums** represent API values as integers. They **must** implement `String()` to return a human-readable description. Hardcode the exact integer values from the official qBittorrent wiki documentation — **do not use `iota`**. Explicit values prevent silent bugs if the API changes or if a value is skipped (e.g. `0` is absent or a negative value is required). Constant comments should likewise be copied from the wiki:

```go
type TorrentTrackerStatus uint8

const (
    TorrentTrackerDisabled TorrentTrackerStatus = 0 // Tracker is disabled (used for DHT, PeX, and LSD)
    TorrentTrackerWorking  TorrentTrackerStatus = 2 // Tracker has been contacted and is working
    // ...
)

func (tts TorrentTrackerStatus) String() string { ... }
```

Every numeric enum `String()` renders a value without a known meaning with `unknownEnumString` (`"Unknown (7)"`), the same for every enum.

Every enum-like type must also implement a `Ptr()` method with a **value receiver**, so it can be used in optional struct fields (see [Optional Fields](#optional-fields)). Do not make this conditional — always provide it:

```go
func (fs FilterState) Ptr() *FilterState {
    return &fs
}
```

#### When the server behaves differently from the documented API

The official qBittorrent wiki documents the API for a specific version. Newer qBittorrent releases may change field serializations without updating the wiki. For example, `proxy_type` is documented as an integer, yet every qBittorrent v5 server sends and accepts a **string** (`"None"`, `"SOCKS4"`, etc.): the server sources are the reference, so `ProxyType` is a string enum.

The underlying type follows the server serialization: a string enum when the source uses `Utils::String::fromEnum` / `toEnum`, a numeric enum when it uses `static_cast<int>`. Complete the constants with every value the server can send today, not only the documented ones.

If a field ever changes its wire format between two supported server versions, add custom `UnmarshalJSON` / `MarshalJSON` methods that accept **both** representations (`UnmarshalJSON` tries the old format first, then the new one; `MarshalJSON` writes the new one). Only apply this pattern when a test or user report proves the discrepancy — do not add it speculatively to other enums.

### Undocumented Fields

If a field exists in the API response but is absent from the official qBittorrent wiki, mark it with a `// undocumented` comment on the line immediately above the field:

```go
// undocumented
Platform string `json:"platform"` // Platform (e.g. Linux)
```

This signals that the field was discovered empirically and may not be stable.

**Development workflow**: when adding a new endpoint, unmarshal the response into a `map[string]any` first to inspect the actual payload. Use `reflect.TypeOf()` on each value to determine its JSON type. Compare every key against the wiki documentation. Any key present in the response but missing from the wiki becomes an `// undocumented` field in the final struct.

**Probing with `json.RawMessage`**: it is acceptable to decode an endpoint into `json.RawMessage` during active development to capture the raw payload and inspect its shape. This is a temporary measure only — before the code is finalized, the `json.RawMessage` indirection must be replaced with the definitive struct or map type. `json.RawMessage` must never remain in committed code.

### Large Flat Structs

Very large flat preference structs (e.g. `ApplicationPreferences`) may implement `String()` and `GoString()` for human-readable output. Raw struct formatting is useless for 100+ fields, so round-tripping through JSON to `map[string]any` is acceptable. The encoding fails on some caller values (a `NaN` float, an unsupported `ScanDirs` value): a printing method never panics, it prints a placeholder carrying the error:

```go
func (ap ApplicationPreferences) getMap() (data map[string]any, err error) {
    payload, err := json.Marshal(ap)
    if err != nil {
        err = fmt.Errorf("encoding the preferences failed: %w", err)
        return
    }
    if err = json.Unmarshal(payload, &data); err != nil {
        err = fmt.Errorf("decoding the encoded preferences failed: %w", err)
    }
    return
}

func (ap ApplicationPreferences) printMap(format string) string {
    data, err := ap.getMap()
    if err != nil {
        return fmt.Sprintf("qbtapi.ApplicationPreferences{unprintable: %v}", err)
    }
    return fmt.Sprintf(format, data)
}

func (ap ApplicationPreferences) String() string   { return ap.printMap("%v") }
func (ap ApplicationPreferences) GoString() string { return ap.printMap("%+v") }
```

**Types holding a secret** (`Auth`, `*Client`, `ApplicationPreferences`, `Cookie`, `TorrentSSLParameters`, `RSSTorrentParams`, and any new one) implement `String()` and `GoString()` without the secret (`redactSecret` prints `[redacted]`) **and** `fmt.Formatter` through `formatRedacted`: without `Format`, the verbs other than `%v` / `%s` (`%d`, `%t`, `%x` of a struct, ...) print the fields by reflection. Their JSON encoding is unchanged. fmt cannot call these methods on a value it reaches through an unexported struct field (or a `Client` printed by value): it prints the fields by reflection there, a pointer to a string as an address whatever the verb (a pointer to a struct is printed one level deep by the bad verbs `%s`, `%q`, `%t`). So a type with private fields keeps each secret behind a pointer to a string (`Auth.secret`, `Client.apiKey`, `Client.endpointQuery`); the exported string fields (`Cookie.Value`, `TorrentSSLParameters.PrivateKey`) are printed in clear there, a limit their godoc states, and so are they by `%p` / `%#p` of a value (fmt handles `%p` before calling `Format`, reports a bad verb and prints the fields by reflection). The offline tests check every verb (`auth_validation_and_printing`, `printing_secrets` with a holder struct and a `reflect.Value` of a `Client`, `preferences_redaction`).

**Exception — raw wire types in `ApplicationPreferences`**: the preferences struct (200+ sparse fields) deliberately keeps the raw wire scalar types (`*int`, `*int64`, `*bool`, `*string`, `*float64`): no `Speed`, `time.Duration` or `cunits.Bits` conversion, and no custom JSON methods. In exchange:
- every numeric field comment states the **true unit** taken from the server sources (`appcontroller.cpp`, `session.h`, ...), even when the wiki says otherwise (e.g. `dl_limit` is bytes/s, not KiB/s);
- enum-valued preferences still use enum types (reuse the shared ones such as `ContentLayout`, `StopCondition`, `ShareLimitsMode`);
- use `*int64` for the keys the server reads with `toLongLong` (byte sizes that can exceed 32 bits);
- every key sent by any v5 release is mapped, with a version note ("qBittorrent ≥ 5.2", "qBittorrent ≤ 5.2") when it is not sent by all of them; the `preferences_keys` integration test checks the mapping against the version gates it lists.

## Custom JSON Marshaling

When the API returns a value that does not map directly to a Go type (Unix timestamps, raw strings that need parsing, etc.), **do not** expose the raw form in public structs. Use the established `mask` pattern in custom `UnmarshalJSON` / `MarshalJSON` to convert to the proper Go type.

`UnmarshalJSON` and `MarshalJSON` must always be implemented as a **paired set** so that round-tripping through JSON does not corrupt data.

Fields that are transformed by custom JSON methods should carry a `json:"-"` tag as a **visual indicator** that they are not serialized as-is.

### The Mask Pattern

The `mask` alias avoids infinite recursion when calling `json.Unmarshal` / `json.Marshal` inside the custom methods. There are two variants:

1. **Standalone `mask` struct** — use when the transformed field has a different Go type but the same JSON key as the public field. Because the names clash, you cannot embed `mask`; instead declare a fresh struct that lists every raw field and copy them manually.
2. **Embedded `type mask MyStruct`** — use when you only need to override a subset of fields. Embed `*mask` (pointer) in `UnmarshalJSON` so writes go directly into the receiver, and embed `mask` (value) in `MarshalJSON` to avoid mutating the receiver during serialization.

### Example 1 — Unix timestamp → `time.Time` (standalone mask)

```go
func (t *MyStruct) UnmarshalJSON(data []byte) error {
    type mask struct {
        CreatedAt int64 `json:"created_at"`
        // ... other raw fields
    }
    var m mask
    if err := json.Unmarshal(data, &m); err != nil {
        return err
    }
    t.CreatedAt = timeFromUnix(m.CreatedAt) // -1 / 0 ("never") become the zero time.Time
    // ...
    return nil
}
```

### Example 2 — raw string → `*url.URL` (embedded mask)

```go
func (t *MyStruct) UnmarshalJSON(data []byte) (err error) {
    type mask MyStruct
    tmp := struct {
        *mask
        URL string `json:"url"`
    }{
        mask: (*mask)(t),
    }
    if err = json.Unmarshal(data, &tmp); err != nil {
        return
    }
    if t.URL, err = url.Parse(tmp.URL); err != nil {
        err = fmt.Errorf("parsing URL failed: %w", err)
        return
    }
    return
}

func (t MyStruct) MarshalJSON() ([]byte, error) {
    type mask MyStruct
    tmp := struct {
        mask
        URL string `json:"url"`
    }{
        mask: mask(t),
    }
    if t.URL != nil { // a zero value must marshal without panicking
        tmp.URL = t.URL.String()
    }
    return json.Marshal(tmp)
}
```

### Example 3 — raw integer seconds → `time.Duration` (embedded mask)

```go
func (t *MyStruct) UnmarshalJSON(data []byte) (err error) {
    type mask MyStruct
    tmp := struct {
        *mask
        ETA int64 `json:"eta"` // seconds
    }{
        mask: (*mask)(t),
    }
    if err = json.Unmarshal(data, &tmp); err != nil {
        return
    }
    t.ETA = time.Duration(tmp.ETA) * time.Second
    return
}

func (t MyStruct) MarshalJSON() ([]byte, error) {
    type mask MyStruct
    tmp := struct {
        mask
        ETA int64 `json:"eta"` // seconds
    }{
        mask: mask(t),
        ETA:  int64(t.ETA / time.Second),
    }
    return json.Marshal(tmp)
}
```

### Example 4 — raw bytes / bytes-per-second → `cunits.Bits` and `Speed` (embedded mask)

The API returns sizes as raw bytes and speeds as bytes/second. Use `cunits.Bits` for sizes and the wrapper `Speed` type for speeds, and always convert through the `helpers.go` wire helpers so that sentinel values decode the same way in every domain (see [Wire Sentinel Values](#wire-sentinel-values)). Decode the raw values as `int64` (never `int`, which is 32 bits on some platforms).

```go
func (t *MyStruct) UnmarshalJSON(data []byte) (err error) {
    type mask MyStruct
    tmp := struct {
        *mask
        TotalSize  int64 `json:"total_size"`  // bytes, -1 while unknown
        SpeedLimit int64 `json:"speed_limit"` // bytes/s, 0 if unlimited
        Speed      int64 `json:"speed"`       // bytes/s
    }{
        mask: (*mask)(t),
    }
    if err = json.Unmarshal(data, &tmp); err != nil {
        return
    }
    t.TotalSize = bitsFromBytes(tmp.TotalSize)    // negative -> 0
    t.SpeedLimit = speedFromLimit(tmp.SpeedLimit) // 0 or -1 -> UnlimitedSpeedLimit()
    t.Speed = speedFromRate(tmp.Speed)            // negative -> 0 (a rate is never "unlimited")
    return
}

func (t MyStruct) MarshalJSON() ([]byte, error) {
    type mask MyStruct
    tmp := struct {
        mask
        TotalSize  int64 `json:"total_size"`  // bytes
        SpeedLimit int64 `json:"speed_limit"` // bytes/s, 0 if unlimited
        Speed      int64 `json:"speed"`       // bytes/s
    }{
        mask:       mask(t),
        TotalSize:  bitsToBytes(t.TotalSize),
        SpeedLimit: speedToLimit(t.SpeedLimit, 0), // the value this field uses on the wire for "unlimited"
        Speed:      speedToRate(t.Speed),
    }
    return json.Marshal(tmp)
}
```

### Wire Sentinel Values

The server encodes "never", "unknown" and "unlimited" with magic numbers that differ between fields. Normalize them at the JSON boundary with the private helpers of `helpers.go`, and marshal them back to the exact value the newest server sends for that field:

| Wire value | Go value | Helpers |
|------------|----------|---------|
| Timestamp `-1` / `0` ("never", "unknown") | zero `time.Time` (`IsZero()`) | `timeFromUnix` / `timeToUnix(t, neverWireValue)` |
| Size `-1` (metadata missing) | `0` | `bitsFromBytes` / `bitsToBytes` |
| Speed limit `0` or `-1` | `UnlimitedSpeedLimit()` | `speedFromLimit` / `speedToLimit(s, unlimitedWireValue)`; setters: `speedLimitParameter` |
| Speed (rate) `-1` (not computable yet) | `0` | `speedFromRate` / `speedToRate` |
| Share limits `-1` / `-2` (minutes or ratio) | `NoSeedingTimeLimit` / `GlobalSeedingTimeLimit`, `NoRatioLimit` / `GlobalRatioLimit` | `minutesToDuration` / `durationToMinutes` |

Every method **setting** a speed limit encodes it with `speedLimitParameter`: "no limit" (`UnlimitedSpeedLimit()` or a zero `Speed`) is sent as `-1`, the value every endpoint of every v5 server reads as no limit (`torrents/set*Limit` and `transfer/set*Limit` turn `0` into `-1`, `transfer/setSpeedLimits` stores any value ≤ 0 as no limit, `-1` is the unset default of `torrents/add` and of the RSS rule torrent parameters), and a limit above `math.MaxInt32` bytes/s is refused (the server stores limits in 32 bits ints). A getter omits the entries the server marks as unknown rather than decoding them as a limit (`GetTorrentDownloadLimits` drops the `-1` of an unknown hash).

Counts that use `-1` for "unknown" (e.g. `pieces_num`, tracker `num_peers`) stay plain `int` and keep `-1`; say so in the field comment.

Numbers the server sends as strings (server state `global_ratio` and cache percentages) are `float64`, parsed with `parseOptionalWireFloat` and written back with `formatOptionalWireFloat` (2 decimals, C locale); `global_ratio` `"-"` (not computable yet) is `-1`. The server formats them with its system locale (`Utils::String::fromDouble`): `parseWireFloat` accepts `,` or `.` as the decimal mark and strips the group separators (`1,00`, `1.234,56`, `1 234,56`), and a value that still cannot be parsed leaves the delta field `nil` instead of failing the decoding of the whole object.

### Example 5 — comma-separated string ↔ `[]string` (embedded mask)

Some API fields return tags or lists as a comma-separated string. Convert them to a `[]string` on unmarshal and join them back on marshal. Extract the separator as an unexported constant so that split and join remain perfectly symmetric.

```go
const tagListSeparator = ","

func (t *MyStruct) UnmarshalJSON(data []byte) (err error) {
    type mask MyStruct
    tmp := struct {
        *mask
        Tags string `json:"tags"` // Comma-separated tag list
    }{
        mask: (*mask)(t),
    }
    if err = json.Unmarshal(data, &tmp); err != nil {
        return
    }
    if tmp.Tags != "" {
        t.Tags = strings.Split(tmp.Tags, tagListSeparator)
        for i := range t.Tags {
            t.Tags[i] = strings.TrimSpace(t.Tags[i])
        }
    }
    return
}

func (t MyStruct) MarshalJSON() ([]byte, error) {
    type mask MyStruct
    tmp := struct {
        mask
        Tags string `json:"tags"` // Comma-separated tag list
    }{
        mask: mask(t),
        Tags:  strings.Join(t.Tags, tagListSeparator),
    }
    return json.Marshal(tmp)
}
```

## Partial Objects: Deltas and States

The sync endpoints (`sync/maindata`, `sync/torrentPeers`) send complete objects in a full update, then **only the changed keys** (`rid` > 0). Decoding such a partial object into a full struct would turn every absent key into a zero value (and some zero values into sentinels: an absent `dl_limit` would read as "unlimited"). Use this pattern for any endpoint that sends partial objects:

- **Delta type** (`TorrentInfoDelta`, `CategoryDelta`, `ServerStateDelta`, `TorrentPeerDelta`): the same fields as the full type, each one a pointer to the full field type (`nil` = key absent from this update, the [Optional Fields](#optional-fields) convention). Slices are pointers too (`*[]string`) because an empty list (e.g. every tag removed) must be told from an absent key; fields that are already pointers (`*url.URL`) keep their type. When `null` and "absent" mean different things (category `download_path`), decode through `optionalJSONValue` and expose a dedicated pointer type (`*CategoryDownloadPath`).
- **Shared decoding**: the delta `UnmarshalJSON` / `MarshalJSON` pair is the **only** place where the wire values of the object are converted (units, sentinels, separators), through the `optional*` helpers of `helpers.go`. The full type decodes through its delta (`json.Unmarshal` into the delta, reset the receiver, `ApplyTo`) and encodes through it (a private `delta()` method returning a delta with every field set). Never duplicate a conversion between the full and the delta type.
- **`ApplyTo(*Full)`** (value receiver) copies the non nil fields. Write the copies explicitly (`if d.X != nil { full.X = *d.X }`), no generic helper; the offline test `delta_fields_complete` checks that every full field has a delta counterpart and that `ApplyTo(full.delta())` reproduces the full value.
- **State type** (`MainData`, `TorrentPeers`) with an `Apply(delta)` method (pointer receiver): reset on `full_update`, merge the changed items (start a new item from the zero value, or from the decoding defaults such as `newCategory()`), drop the `*_removed` lists, fill the identifiers the server only sends as map keys (`TorrentInfo.Hash`, `Category.Name`) and store the `rid`. The zero value must be usable for the first call. Provide a client method that fetches with the state `rid` and applies (`SyncMainData`, `SyncTorrentPeers`), returning the delta too. The server keeps one sync state per session and endpoint, not one per state (nor per torrent for `sync/torrentPeers`, whose `rid=0` also restarts the response IDs): document it on the method, and send `rid=0` whenever the last response of the session may not be the one the state applied: after any failed call (`SyncMainData` resets the state `RID`: the server may have processed the request whose answer was lost, and qBittorrent ≤ 5.2 computes the next deltas from it) and on a torrent switch (`SyncTorrentPeers` and `peersHash`, see [Authentication and Concurrency](#authentication-and-concurrency)). Send a poll whose replay would corrupt the state as a `POST` (`sync/maindata`): the Go HTTP client replays a `GET` whose answer it lost on a reused connection, silently. A full update carries every current item and no removal list: document it, with the cases the server sends one (rid 0, a failed call, a new session, a server restart).
- **Tests**: feed captured real delta sequences through `Apply` offline and compare with a reference merge of the raw JSON maps (`rawMainData` in `api_sync_test.go`); the integration test does the same live and also compares the merged objects with fresh full objects (excluding an explicit list of volatile fields). The per-session state of `sync/torrentPeers` is emulated offline (`fakePeersSession`, a port of the server `generateSyncData`) and checked live by polling two torrents alternately (`testTorrentPeersSwitch`).

## Implementing a New Endpoint

The official API specification lives at: https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)

Follow this exact flow when adding a public API method:

1. **Add the domain header and constant** if the domain file is new.
   The first comment line must be the **exact section title** from the qBittorrent wiki documentation. The constant value must be the corresponding **URL path segment** used in the API route (`/api/v2/<segment>/methodName`).

   ```go
   /*
   	Transfer info
   	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#transfer-info
   */

   const (
   	transferAPIName = "transfer"
   )
   ```

   | Wiki Section Title | URL Segment | Constant |
   |--------------------|-------------|----------|
   | Application | `app` | `applicationAPIName = "app"` |
   | Authentication | `auth` | `authenticationAPIName = "auth"` |
   | Torrent management | `torrents` | `torrentsAPIName = "torrents"` |
   | Client data (not in the wiki: the header says `(not documented in the wiki)` and links the changelog PR when `WebAPI_Changelog.md` gives one) | `clientdata` | `clientDataAPIName = "clientdata"` |
   | Torrent creator (not in the wiki, same header rule; the changelog gives no PR for it) | `torrentcreator` | `torrentCreatorAPIName = "torrentcreator"` |

2. **Define request/response structs** if needed. Use pointers for optional fields. Every exported struct field should have a trailing `//` comment explaining its purpose and units where applicable.
   Within a domain file, group related methods and types with a block comment sub-section header matching the qBittorrent wiki sub-section name:
   ```go
   /*
   	Listing
   */
   ```

3. **Implement the method** on `*Client`:
   - Validate method inputs **before** calling `requestBuild`. Return an error early for invalid arguments.
   - If the endpoint has no query parameters or form data, pass `nil` for `parameters` (not an empty map).
   - If the endpoint returns no meaningful body, pass `nil` as the `output` argument to `requestExecute`.
   - If the endpoint returns `text/plain` with a known success marker (e.g. `"Ok."`), validate against the `expectedSuccessResponse` constant.
   - If an endpoint requires complex input preparation (e.g. reading files from disk), provide a dedicated exported helper function and reference it in the method's godoc.
   - If an endpoint requires headers or a body format that `requestBuild` does not produce by default (e.g. multipart uploads), mutate the `*http.Request` after `requestBuild` and before `requestExecute`.
   - If a list parameter joins names on a separator a name could contain and the server cannot represent such a name, refuse it before building the request (`validateTags` for `,`, `validateCategoryName` for the `\n` of the category names, wherever a tag or a category is sent: methods, options, RSS rule parameters): the server would silently split it. A name the server cannot store is refused the same way, as the server checks it (`validateCategoryNameRules`: `Session::isValidCategoryName`, silently dropped by `torrents/add` and the RSS rules). A name the server reads as a pattern is refused when it holds a wildcard (the plugin names of `search/uninstallPlugin`, a `QDirIterator` name filter: `*`, `?`, `[`, `]`).
   - An integer the server reads as a 32 bits int (`QString::toInt`, `Utils::String::parseInt`: IDs, limits, offsets, sizes) is checked with `checkInt32Parameter`: out of that range the server silently reads 0 or its default.
   - A list of torrent hashes is joined by `joinHashes`, which refuses an empty hash or one holding `|`: `torrents/setTags` and `torrents/removeTrackers` skip the empty parts of the list (`["all", ""]` is every torrent there), the other actions read them as no torrent.
   - A `*url.URL` of the caller is sent as written: `urlTextAsGiven` (its `RawPath` / `RawFragment`, escaped by `escapeURLInvalidCharacters`; `url.URL.String` rewrites the decoded path otherwise, `(` as `%28`, `%2F` as `/`), then `escapeURLInvalidCharacters` (`AddNewTorrents`, the web seed methods, the server comparing QUrl values or the exact text). A URL the caller gives as a string is sent as given.
   - If the endpoint accepts files, URLs, or other complex payloads, validate format, scheme and non-emptiness **before** building the request body, the way the server reads them (see `torrentAddGeneratePayload` in `api_torrents.go`: the `.torrent` files are checked as bencoded data with an info dictionary, not by name, which the server ignores; the magnet URIs as libtorrent reads them, `magnetTopics`), so that the server never refuses a part after acting on the others.
   - If the API expresses a duration as an integer with an implicit unit (seconds, minutes, etc.), expose `time.Duration` in the public struct and convert to the API unit at the serialization boundary.

   ```go
   // GetGlobalTransferInfo returns ...
   // https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#get-global-transfer-info
   func (c *Client) GetGlobalTransferInfo(ctx context.Context) (info GlobalTransferInfo, err error) {
       req, err := c.requestBuild(ctx, "GET", transferAPIName, "info", nil, nil)
       if err != nil {
           err = fmt.Errorf("building request failed: %w", err)
           return
       }
       if err = c.requestExecute(req, &info, true); err != nil {
           err = fmt.Errorf("executing request failed: %w", err)
       }
       return
   }
   ```

4. **Parameters / filters**: if the endpoint accepts query parameters or form data, build a `map[string]string`. For complex filters, define a struct with a private `getLowLevelRepr() map[string]string` method that translates typed fields into the flat string map (see `TorrentListFilters` in `api_torrents.go`).
   - When an endpoint accepts multiple values in a single field, extract the separator as a named constant from the wiki documentation (e.g. `hashListSeparator = "|"`). Do not reuse separators across unrelated endpoints unless the wiki explicitly confirms they are the same.
   - A value containing the separator of its list would be split by the server: refuse it before any request (tags with `,`, plugin names and paths with `|`), unless the server reads an escape of the separator as the same value, then escape it (a `|` is `%7C` in the plugin URLs QUrl reads, see `searchPluginSourceParameter`, and in the URLs the server decodes twice, see `escapeURLForDoubleDecoding`). In the lists split on lines (`torrents/add` URLs, categories), refuse the control characters: a hand-built `*url.URL` writes its `RawQuery` and `Opaque` as they are.
   - If a JSON field also uses the same separator encoding (e.g. comma-separated tags), use the same named constant in both `getLowLevelRepr()` and custom `MarshalJSON` / `UnmarshalJSON` methods so split and join stay perfectly symmetric.

5. **Documentation**: every exported method must have a godoc comment ending with the link to the official qBittorrent wiki anchor.
   - **Endpoints missing from the wiki** (found in the server sources, e.g. `torrents/export`) have no anchor: the godoc ends instead with `Not documented in the wiki (qBittorrent ≥ X.Y, <changelog PR link>).`, the PR link being the one `WebAPI_Changelog.md` gives for the endpoint when there is one. Their sub-section header says `(not documented in the wiki)`. Their request/response types state it once in their own godoc instead of a `// undocumented` marker on every field; parameters and fields missing from the wiki on a documented endpoint keep the `// undocumented` marker.
   - In `README.md`, such an endpoint is ticked with `(not documented in the wiki, qBittorrent ≥ X.Y)`.
   - If a field's purpose is unclear from the wiki (or differs from it), use a `// TODO` comment explaining the open question.
   - If an endpoint is implemented but known not to work (e.g. due to unclear upstream requirements), add a `// NOT WORKING FOR NOW.` comment at the method level with a brief explanation.

6. **Update `README.md` and `CHANGELOG.md`**: tick the endpoint in the implementation checklist, and add the change to the `Unreleased` section of the changelog (`Added`, `Fixed`, ...; a change of the exported API also gets a migration row). When a README snippet is added or changed, mirror it in `example_test.go`.

7. **Add integration tests** in the domain's `_test.go` file:
   - Tests must be part of the existing domain-scoped scenario function (e.g. `TestTorrentsDomain`), not a new top-level `TestXxx` function.
   - Every mutating action must be followed by a read-back that verifies the change was actually applied on the server (state verification, not just "no error").
   - Use `t.Skipf` for transient failures (network issues, server config dependencies like queueing disabled).
   - Clean up any side effects (categories, tags, added torrents) within the same scenario flow.
   - Prove the mapping of every key: decode the raw payload (`getRawJSON` / the sync recorder), encode the decoded value back and compare the keys and values (`encodedKeys`, `compareWireMaps`, `diffKeys`).
   - Optional server-side fixtures come from environment variables (e.g. `QBT_TEST_SEARCH_PLUGIN`, a search plugin source as seen by the server, installed and removed by the search scenario).
   - Never use the internet (a public tracker, swarm, feed, web seed or download URL): use the fixtures of the setup (see [Running the Integration Tests](#running-the-integration-tests)), or extend them.
   - A new option struct, or a new field of one (`*Options`, `*Filters`, any struct turned into request parameters), gets its case in the golden table of `offline_test.go` (`parameter_golden_tables`: the exact form the public method sends, the server source of each key cited): its reflection check fails on a field no case sets.

## HTTP Internals (request.go)

- `requestBuild(ctx, method, apiName, methodName, parameters, body)` — builds the `*http.Request`. `parameters` is always `map[string]string` (use `nil` when there are no parameters). `body` can be `nil`.
  - The query string of the endpoint (e.g. a token a reverse proxy requires) is kept on every request: the parameters sent in the query (`GET`, or `POST` with an explicit body) are appended to it (`joinQuery`).
  - Every parameter is URL-encoded through `url.Values`, including JSON payloads such as `parameters["json"]` (set preferences) and `parameters["cookies"]` (set cookies): the server decodes form bodies normally (`+` → space, `%XX` decoded), so sending JSON unencoded would corrupt it. There is no special raw encoding.
  - When `parameters` are encoded as a POST body (i.e. method is `POST` and no explicit `body` was provided), `requestBuild` automatically sets `Content-Type: application/x-www-form-urlencoded` and `Content-Length` on the returned request.
  - For multipart uploads (e.g. file upload), build the payload locally into a `bytes.Buffer`, obtain the `Content-Type` from the multipart writer, pass the buffer as `body` to `requestBuild` with `nil` parameters, then manually set `req.Header.Set(contentTypeHeader, contentType)` before calling `requestExecute`. The file names go through `quoteEscaper`: the server splits the `Content-Disposition` line on `;` and keys the files by name (`;`, `%` and the line breaks are percent-escaped so that distinct names stay distinct).
- `requestExecute(req, output, autoAuth)` — executes the request (`requestAttempt`, the body the retry after an automatic login calls again; with `BasicAuth`, every request but a login goes through `basicAuthAttempt`, see [Authentication and Concurrency](#authentication-and-concurrency)) and prefixes every error with the API method of the request (`apiMethod`: `torrents/add: `), once. A transport error is a `*url.Error` whose `URL` (or the `Location` of a refused redirect) is rewritten to scheme, host and path (`redactedURL`): the endpoint query may carry a token. `requestAttempt` sends through `requestSend`, which sends a **clone** of the request per attempt carrying the credentials of the auth mode (`Authorization: Bearer` with the current API key, or Basic credentials): the `http.Client` adds the jar cookies to the request it is given, so a retry must never reuse a mutated request. A login (`isLoginRequest`) goes through `loginClient`, the same client without its jar, which never follows a redirect: `requestSend` adds the cookies of the jar but the session cookies (`addJarCookies`, `isSessionCookie`: `SID`, `QBT_SID_*` and the names `sessionCookieNames` learnt from the successful logins), so that a reverse proxy cookie is kept, stores the cookies of its answer in the jar and records them with the cookies the jar held (`lastLogin`): the server accepts the login of a valid session without checking the credentials, so a login never carries the session cookie. Once the login succeeded, `loginLocked` takes the session over (`adoptLoginSession`): it learns the name of a cookie the login created when its value is shaped like a session ID of qBittorrent (`isSessionID`: never a proxy cookie set on a failed login or refreshed on every answer), and, after an explicit `Login` or an automatic login triggered by a `403` that is not the bare `Forbidden` (a proxy error page: the session may be alive), ends the session the login replaced (`endSession`: a best-effort `auth/logout` through `loginClient` with the old cookie only, its answer, which expires the session cookie, not stored; the ended cookie is remembered, `endedSessions`, and the jar of the client, `sessionJar`, drops it when a late answer sets it again). Any `401` of a login, or of a `BasicAuth` request, is wrapped with `ErrCredentialsRejected` once `credentialsRefused` confirms it (see Error Types; an unconfirmed `401` is a plain `HTTPError`, never recorded as a rejection). `200 OK` and `202 Accepted` (asynchronous operations on qBittorrent ≥ 5.2, WebAPI 2.14.0) are both treated as success and their body is extracted; `204 No Content` is success with no body. `output` can be `nil` when the caller does not need to read the response body. If `autoAuth` is `true`, the client uses `PasswordAuth` and the response is the `403` of a missing or expired session (`isMissingSessionResponse`: body exactly `Forbidden`, see `HTTPError.isMissingSession`, or a body that is not `text/plain`, which qBittorrent never sends for an error: a reverse proxy replacing the error pages hides the server message), it closes the response body, logs in again through `renewLogin` (skipped when another goroutine logged in since the request was sent), resets the request body via `request.GetBody()`, and retries once with `autoAuth = false`. Any other `403` (a `text/plain` message: an `AccessDenied` API error such as `Cannot write to directory`, a banned client IP) is returned as `HTTPError` without login nor replay. The other auth modes never log in: their `403` / `401` surface as `HTTPError`. Use `autoAuth = true` for all endpoints except auth-lifecycle methods (e.g. `Logout`) that must not trigger a recursive login. `Logout` returns no error for the `403` of a missing session (nothing to end): `requestAttempt` marks it (`missingSessionError`, same classification as the automatic login) when `autoAuth` is `false`.
  - **Closing bodies**: every response body the library closes goes through `drainAndClose`, which first reads what is left of it (up to `bodyDrainMaxSize`): the Go HTTP client of older Go versions (go.mod allows Go 1.24) drops the connection of a body closed before its end (the end of a chunked body after `json.Decoder`, a body without output, the end of an error longer than its `HTTPError` message) instead of reusing it. Never call `response.Body.Close()` directly; only the `*io.ReadCloser` handover leaves the body to the caller. The offline test `connection_reuse` counts the connections.
  - **Redirects**: the HTTP client of a `Client` refuses them with an error naming the target (`redirectPolicy`, set by `New` on its shallow copy of the client), unless the client given to `WithHTTPClient` has its own `CheckRedirect`, which then applies to every request but the logins: a login is never redirected (the Go HTTP client turns a redirected `POST` into a `GET` without its form for a `301` / `302`, and sends the credentials again to the target for a `307` / `308`), so its answer always comes from the URL the credentials were sent to and a rejection is never recorded for another request.
- `requestExtract(response, output)` — unmarshals the body based on `Content-Type`:
  - `text/plain` → `*string`
  - `application/json` → struct pointer, slice pointer, or `*string` (some endpoints return a JSON-encoded string such as `"Ok."`)
  - `*[]byte` → the raw body, whatever its `Content-Type`. Use it for endpoints whose body format varies across server versions and must still be inspected (e.g. `AddNewTorrents`: `text/plain` `"Ok."` / `"Fails."` on v5.0/v5.1, an `application/json` summary on v5.2+), and for binary responses that fit in memory (e.g. `ExportTorrent`, `SaveTorrentMetadata`: an `application/x-bittorrent` .torrent file).
  - `*io.ReadCloser` (handled by `requestExecute`, `requestExtract` is not called) → the body is not read: `requestExecute` hands it over (unclosed) to the caller, whatever its `Content-Type` (`http.NoBody` on a `204`). Use it for downloads that must be streamed (e.g. `DownloadTorrentContentFile`, a torrent content file); the exported method returns the `io.ReadCloser` and its godoc tells the caller to close it. Only the success path hands the body over: error statuses still close it and produce a `HTTPError`.
  - A non-empty body that is a web page (`text/html`, `application/xhtml+xml`) or has no valid `Content-Type` is refused for every other output, `nil` and `*[]byte` included: no endpoint of any v5 server answers a web page (their results are `application/json`, `text/plain` or `application/x-bittorrent`, always with their `Content-Type`; only the streamed downloads, not extracted, can be a web page), so it comes from a reverse proxy login page, an SSO portal or a wrong endpoint path, and would make a call without output succeed silently.
  - A `Content-Type` the server never sends (missing or malformed, or anything but `text/plain` and `application/json` for a typed output) produces a plain error (`foreignResponseError`, which names the request path, never its query), not an `InternalError`.

  **Text/plain numeric or boolean responses**: some endpoints return `text/plain` with structured data (e.g. `"102400"` for a byte limit, `"1"`/`"0"` for a boolean state). Decode into `*string` via `requestExecute`, then parse with `strconv.ParseInt(strings.TrimSpace(raw), 10, 64)` (never `int`, which is 32 bits on some platforms) or string comparison, and convert through the wire helpers (`speedFromLimit`, ...). See `getGlobalSpeedLimit` (behind `GetGlobalDownloadLimit`) and `GetAlternativeSpeedLimitsState` in `api_transfer.go` for reference.

**Do not** modify the core retry or auto-auth logic without a strong reason. If you add an endpoint that behaves differently (e.g. file upload), handle the special body/header logic locally in the domain file (see `AddNewTorrents` as an example).

Some endpoints historically returned `text/plain` (e.g. `"Ok."`) but newer qBittorrent versions may return `application/json` instead. For write operations where the response body carries no meaningful data, pass `nil` for `output` and rely on the HTTP status code. When the body must still be checked although its format varies (e.g. `AddNewTorrents` detecting `"Fails."`), pass a `*[]byte` to get it raw.

The `Login` request carries no `Origin` (nor `Referer`) header, on purpose: the CSRF protection of every v5 server (`WebApplication::isCrossSiteRequest`) accepts a request with neither, while an `Origin` must match the `Host` header the server receives, which a reverse proxy may rewrite (the server then answers `401` to valid credentials). Never add one.

## Authentication and Concurrency

- **Modes** (`Auth`, built by its constructors only): `PasswordAuth` (cookie session opened by `auth/login`, every v5), `APIKeyAuth` (`Authorization: Bearer <key>`, qBittorrent ≥ 5.2), `BasicAuth` (`Authorization: Basic`, qBittorrent ≥ 5.2, the server opens a cookie session for it), `NoAuth` (server side bypass). Never gate a mode on the server version: an older server's `403` surfaces as `HTTPError`.
- **Login / Logout**: `Login` works with `PasswordAuth` and `BasicAuth` (form credentials plus the Basic header), `Logout` with every mode but `APIKeyAuth`; the other combinations return `ErrNoLoginSession` without a request (the server answers `403` to `auth/*` requests carrying an API key). Document the behaviour per mode on any method whose semantics depend on it (e.g. `RotateAPIKey` switches the client key when it uses `APIKeyAuth`).
- **BasicAuth rejection guard**: every `BasicAuth` request carries the credentials, which the server checks (and counts towards its ban) whenever the request has no valid session. `basicAuthAttempt` records a confirmed rejection in `loginRejection`, as a rejected login, and refuses every later request but a login without sending it until a `Login` succeeds. Unless the client holds a session the server opened for the credentials (`basicSessionHeld`: `basicSession`, atomic, and a session cookie in the jar, `jarHoldsSessionCookie`, which the jar drops once the session expired), the requests are sent one at a time under `loginLock`, so that the server checks the credentials of concurrent requests once (a single rejection, or a single new session: the `http.Client` stores the cookie of the answer before returning it). Only an answer proving that the server accepted the credentials opens the session (`openBasicSession`, counted by `basicOpenings`): a success or an error of the API itself (`acceptedCredentialsError`: a `text/plain` `400`, `404`, `405`, `409` or `415`, which qBittorrent ≥ 5.2 answers only once the request has a session), either one leaving a session cookie in the jar (qBittorrent sets it on every answer of a new session: without it, the answer comes from a reverse proxy, e.g. the text/plain `404` of a proxy written in Go), and a successful `Login`; never a `401`, a `403` (the ban of the client IP, a missing session and `AccessDenied` share it), a `5xx`, a page or a network error, nor the answer to `auth/logout`. Behind a reverse proxy removing the session cookie, the requests stay one at a time (no fallback: each one opens a session anyway). `Logout` clears `basicSession` (the next request opens a new session, checking the credentials). A rejection met by a concurrent request (its session ended) clears `basicSession` and records the rejection under `loginLock`, unless the session was opened again since the request was sent (`basicOpenings`: a `Login` or an accepting answer, the password changed back). Documented residuals: a cookie the jar holds for a session the server ended (a restart, the 15 sessions limit of qBittorrent ≥ 5.3, a WebUI session timeout lowered while the session was idle) lets the server check the credentials of each concurrent request; `NoAuth` has no guard (concurrent requests without a session each open one).
- **Secrets**: `Auth` and `*Client` implement `String` / `GoString` / `Format` without secrets (the endpoint without its query, `redactedURL`). Never add a field that holds a secret without keeping these methods secret-free (see the types holding a secret in [Large Flat Structs](#large-flat-structs)), never put a secret or a URL query in an error message. `New` refuses an endpoint with user info (the Go HTTP client would send it as Basic credentials with every request).
- **Logins**: `Login` always sends a login, without the session cookies (`requestSend`), so it checks the credentials even while the session is valid (a server bypassing authentication for the client checks nothing); its success replaces the session cookie in the jar and ends the replaced session (`endSession`, see HTTP Internals: qBittorrent ≥ 5.3 keeps 15 sessions at most and drops the least recently used one); the automatic login of an expired session (the bare `Forbidden`) does not (it is dead), the one following the error page of a reverse proxy does (`renewLogin`'s `endReplaced`: the page may hide an `AccessDenied` error on a live session). The jar drops the cookie of an ended session that a late answer (a request sent before the login, qBittorrent ≥ 5.2 refreshing the cookie) sets again (`sessionJar`).
- **Concurrency**: a `Client` is safe for concurrent use. Its configuration (`url`, `client`, `loginClient`, `userAgent`, `auth`) is written only by `New`; every field changed afterwards is guarded (`apiKeyLock` for the API key in use; `rotationLock` serializes `RotateAPIKey`, request and key swap; `loginLock` serializes the logins, `loginCount`, atomic, counts the successful ones, `loginRejection`, under `loginLock`, keeps the last credentials rejection (of a login or a `BasicAuth` request), `basicSession` and `basicOpenings`, atomic, whether `BasicAuth` requests may run concurrently (see the guard above), `lastLogin`, under `loginLock`, the cookies of the login in progress, and `sessionCookieNames`, under `sessionCookieLock`, a `sync.Mutex` held for a map access only, the learnt session cookie names, written by the successful logins and read by every request sent without session, a Basic credentials confirmation included; `endedSessions`, behind its own `sync.Mutex`, the last session cookies `endSession` ended, read by the jar on every answer setting cookies). `rotationLock`, `loginLock` and `peersLock` are `semaphore`s: a waiter gives up when its context ends (`acquire(ctx)`), never a `sync.Mutex` the caller's context cannot interrupt. Logins are serialized and counted: a goroutine that hits a `403` only logs in if no login succeeded since its request was sent, so concurrent requests on an expired session trigger a single login. Once the server rejected the credentials (`401`, or `"Fails."` on qBittorrent ≤ 5.1), the automatic logins (`renewLogin`) return that rejection without any request until an explicit `Login` succeeds: the goroutines that waited on `loginLock` get the outcome of the attempt they waited for, and the server ban counter is never fed by retries of the same credentials. Network and context errors are never kept. `peersLock` serializes the `sync/torrentPeers` requests (`SyncTorrentPeers`, `GetTorrentPeersDelta`) and guards `peersHash`, the torrent of the last one when it was a successful `SyncTorrentPeers` (`""` after a failure or a `GetTorrentPeersDelta` call): the server keeps a single peers sync state per session, whatever the torrent, so `SyncTorrentPeers` sends `rid=0` (a full update) unless its torrent is `peersHash`, and the requests must not overlap for that decision to hold. Any new mutable state must follow the same rule and be covered by the `-race` offline tests (`concurrent_client`, `rejected_login`, `basic_credentials_rejection_guard`, `basic_session_opening_and_end`, `basic_session_behind_reverse_proxies`, `torrent_peers_session_state`, `lock_waits_end_with_context`, `late_cookie_of_an_ended_session`).

## Running the Integration Tests

- `scripts/test-matrix.sh [-k] [-j] [-s] [-n] [version...] [-- go test args]` (bash + docker) starts one `qbittorrentofficial/qbittorrent-nox` container per supported version (pinned image tags), provisions it, runs `go test -race -count=1 ./...` against each version and prints a PASS/FAIL summary listing the skipped tests of each version. `-s` / `--strict` also fails a version on any skip that is not a version gate. Containers are always removed on exit unless `-k` keeps them (their passwords are written next to the logs): the cleanup ignores the signals, and a run leaving a container or the network of its run ID (`<PID>-<random>`, in their names and their `qbtapi-matrix` label) fails. Run it before considering a change done; when adding a supported version, add its pinned tag to the script.
- **Hermetic setup**: each server starts from a `qBittorrent.conf` without DHT, LSD, PeX, port forwarding nor peer country resolution (no GeoIP download), so that it never contacts the public network, even at startup; its container holds every fixture the tests use (default save path `/downloads`, a torrent creator source file, the two offline search plugins, an invalid IP filter file, an SMTP sink, the HTTP tracker, the HTTP fixture server and a second qBittorrent instance, the seeder, which seeds `fixtureSeeded`, `fixtureSingleFile` and `fixturePartial` without its last file, announced to the tracker: the test torrents download from it). `-n` / `--no-internet` proves it: the servers run on an internal Docker network (no route out, checked in each container before the tests; a relay container forwards the WebUI ports) and the tests run with HTTP(S) proxies refusing every non-local request (`GOPROXY=off`). The test process runs on the host: the proxies only stop the HTTP clients that honour them (the default client of the library, `http.DefaultTransport`); a raw dial, a DNS lookup or an `http.Transport` without `Proxy` would still reach the internet from it (no test does: they only reach the local fixtures). Release: `scripts/release-check.sh` (offline, other architectures) and the strict matrix.
- The tests read: `QBT_ADDR`, `QBT_USER` / `QBT_PASS` (`PasswordAuth`) or `QBT_API_KEY` (`APIKeyAuth`, the auth scenario then skips what would lock the suite out), and the optional fixtures (each one as seen by the server) `QBT_TEST_CREATOR_SOURCE` (a file), `QBT_TEST_SEARCH_PLUGIN` and `QBT_TEST_SEARCH_PLUGIN_2` (two plugin sources, of plugins with distinct names and site URLs), `QBT_TEST_SMTP_SERVER` / `QBT_TEST_SMTP_SPOOL` (an SMTP sink and the directory where it drops each message as `<recipient>.eml`), `QBT_TEST_TRACKER` / `QBT_TEST_TRACKER_SPOOL` (an HTTP tracker `host:port` and the directory, readable by the server, where it records each announce, see `testdata/tracker.py`; the fixture torrents announce to it at `127.0.0.1:6970`), `QBT_TEST_FIXTURES_URL` (the base URL of `testdata/fixture_server.py`), `QBT_TEST_SEEDER` (the `host:port` of the seeding peer: set, it means that the seeded fixtures download from it) and `QBT_TEST_INVALID_IP_FILTER` (a `.p2b` file that is not an IP filter: loading it logs a critical message); the matrix also sets `QBT_TEST_LATEST_VERSION` and `QBT_TEST_OLDEST_VERSION`, its newest and oldest versions, which the application scenario compares with `LatestTestedQBittorrentVersion` and `MinSupportedQBittorrentVersion`. Without the variables, `go test ./...` only runs the offline tests (and the fuzz seed corpora, and compiles the examples of `example_test.go`).
- **Version gates**: a test skipped because the server version lacks the feature it covers calls `skipVersionGate(t, format, args...)` (`integration_test.go`), never a plain `t.Skip`: its message starts with `versionGateMarker` (`[version gate] <test name>:`), which the matrix summary reports as a version gate (accepted by `--strict`). A missing optional fixture or environment variable is a plain `t.Skip` (an unexpected skip, failed by `--strict`). The gate itself compares the server version (`serverVersionAtLeast`), the library code never does.
- Integration tests that change server-wide settings (preferences, API key, auth whitelist) restore them and verify the restoration with a read-back. Tests that make the server count failed logins (wrong password or Basic credentials) reset the counter with a successful login right after, so the test client IP is never banned.
- **Bounded exception — `offline_test.go` and `fuzz_test.go`**: the domain scenarios are the rule; these two files are the only places for server-less tests, and only for (1) wire shapes a live server cannot produce on demand (captured payloads of other versions, sentinels such as a fresh server's `-1` values, partial sync sequences), (2) client behaviour that needs a controlled fake server (`httptest`): concurrency under `-race`, retries, secrets never printed, input validation done before any request, the exact parameters of the golden tables, and (3) properties of the parsers of untrusted input (`fuzz_test.go`). Anything a live server can prove belongs in the domain scenario.

## Dependencies

Keep the dependency tree small. Current allowed dependencies:
- `github.com/hekmon/cunits/v3`
- `golang.org/x/net/publicsuffix`

Do not add new external libraries unless the user explicitly validates the choice. Prefer a few lines of standard library code to a dependency (the default HTTP client is built by `newDefaultHTTPClient`, not by a helper library).
