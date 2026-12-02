/*
Package qbtapi is a client for the WebUI API of qBittorrent v5 (the API of the qBittorrent WebUI and of
qbittorrent-nox).

A Client is created with New for one server endpoint and an authentication mode, then exposes one method per
API endpoint, grouped like the official documentation: authentication, application (version, preferences,
cookies, API key), log, sync (incremental updates), transfer (speed limits), torrent management, RSS, search,
torrent creator and client data. Every method that sends a request takes a context.Context first. A Client is
safe for concurrent use by multiple goroutines.

	endpoint, err := url.Parse("http://127.0.0.1:8080")
	if err != nil {
		return err
	}
	client, err := qbtapi.New(endpoint, qbtapi.PasswordAuth("admin", "password"))
	if err != nil {
		return err
	}
	torrents, err := client.GetTorrentList(ctx, &qbtapi.TorrentListFilters{State: qbtapi.FilterStateActive.Ptr()})
	if err != nil {
		return err
	}
	for _, torrent := range torrents {
		fmt.Println(torrent.Name, torrent.State, torrent.DownloadSpeed)
	}

# Authentication

The second argument of New selects how the client authenticates:

  - PasswordAuth: cookie session opened by auth/login (every qBittorrent v5). The client logs in by itself on
    the first request and again when the session expires. Login checks the credentials (unless the server
    bypasses authentication for the client: it then accepts any).
  - APIKeyAuth: the WebUI API key, sent with every request (qBittorrent ≥ 5.2). No login.
  - BasicAuth: HTTP Basic credentials, sent with every request (qBittorrent ≥ 5.2). No login. Once the server
    rejected them, they are not sent again until Login succeeds; without a session, concurrent requests send them
    once (see BasicAuth for the requests on a session the server ended).
  - NoAuth: no credentials, for servers that bypass authentication for the client (localhost or whitelisted
    subnets).

Printing an Auth or a Client with fmt never reveals the password, the key or the query of the endpoint, whatever
the verb, even as a field of another struct, and neither do the errors (see Cookie and TorrentSSLParameters for
the limit of their redaction). Rejected credentials are ErrCredentialsRejected, on every server version.

# Supported servers

Every qBittorrent v5 release from MinSupportedQBittorrentVersion on is supported, and the test suite runs
against every v5 minor release up to LatestTestedQBittorrentVersion. Methods and fields added by later releases
say so in their documentation ("qBittorrent ≥ 5.2"): older servers answer those methods with a 404, returned as
an HTTPError (qBittorrent ≤ 5.1 answers it with the bare "Not Found" of an unknown torrent hash too).
GetApplicationVersion and GetAPIVersion return a Version: compare it with Version.AtLeast, e.g.
version.AtLeast("5.2"), not with the string operators.

# Types and errors

The API values are decoded into Go types: sizes are cunits.Bits (unsigned: subtracting a larger size wraps
around), rates and limits are Speed (UnlimitedSpeedLimit() for "no limit", which only the methods of Speed
know), timestamps are time.Time (the zero time for "never") and durations are time.Duration. Optional fields are
pointers: build them with String, Int, Int64, Bool, Float64, Duration, Bits or the Ptr method of the enum types
and of Speed. ApplicationPreferences is the exception: it keeps the raw wire types, with the unit of every field
in its documentation; so do a few values the conversion would lose (TorrentCreatorTaskOptions.PaddedFileSizeLimit,
an int of bytes where -1 means none, and RSSFeed.LastBuildDate, the date as the feed writes it).

An unexpected HTTP status code is returned as an HTTPError (match it with errors.As), which carries the server
message; the error messages name the API method ("torrents/add: 409 Conflict"). The sentinels, matched with
errors.Is, report the same outcome on every server version: ErrCredentialsRejected (the server rejected the
credentials), ErrTorrentsNotAdded (AddNewTorrents added nothing) and ErrNoLoginSession (a Login or Logout that
the authentication mode does not allow).

The default HTTP client waits at most 30 seconds for the response headers of a request (a frozen server fails
the call) and closes the connections idle for 5 seconds (the server drops them after 7); bound every call with a
context deadline anyway. The answers are read whole into memory, except the streamed downloads.

The endpoints follow the qBittorrent WebUI API documentation:
https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0). The endpoints and keys it does
not document come from the qBittorrent sources and their WebAPI changelog. The changes between versions of this
library, with a migration guide from v1, are listed in CHANGELOG.md:
https://github.com/hekmon/go-qbittorrent-webapi/blob/v2.0.0/CHANGELOG.md
*/
package qbtapi
