package qbtapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Supported servers. The library supports every qBittorrent v5 release from MinSupportedQBittorrentVersion
// (WebAPI MinSupportedWebAPIVersion) on, and its test suite runs against every v5 minor release up to
// LatestTestedQBittorrentVersion (WebAPI LatestTestedWebAPIVersion). Compare them with the versions
// GetApplicationVersion and GetAPIVersion return, through Version.AtLeast or Version.Compare (not as strings).
//
// "Supported" means that every method works against every supported server, except the methods whose godoc
// names a later minimum version ("qBittorrent ≥ 5.2"): older servers answer them with their own 404, returned
// as an HTTPError (the library never gates a method on the server version). qBittorrent ≤ 5.1 answers a
// missing endpoint with the bare "Not Found" it also sends for an unknown torrent hash, job or task: compare
// the server version with the minimum version of the method to tell them apart (qBittorrent ≥ 5.2 answers
// "Endpoint does not exist", translated in the language of the server). The same version notes on fields and
// options tell what older servers do not send (the field keeps its zero value, nil for a pointer) or do not
// read. Newer servers are expected to work, but the keys they add are not decoded until the library maps
// them.
const (
	MinSupportedQBittorrentVersion Version = "5.0.0"  // Oldest supported qBittorrent release
	MinSupportedWebAPIVersion      Version = "2.11.2" // WebAPI version of MinSupportedQBittorrentVersion (app/webapiVersion)
	LatestTestedQBittorrentVersion Version = "5.3.1"  // Newest qBittorrent release the test suite runs against
	LatestTestedWebAPIVersion      Version = "2.16.2" // WebAPI version of LatestTestedQBittorrentVersion (app/webapiVersion)
)

// defaultResponseHeaderTimeout bounds the wait for the response headers of each request with the default
// HTTP client (see New): a frozen server fails the call instead of blocking it forever.
const defaultResponseHeaderTimeout = 30 * time.Second

// defaultIdleConnTimeout closes the idle connections of the default HTTP client before the server does: every
// v5 server drops a connection idle for 7 seconds (base/http/server.cpp KEEP_ALIVE_DURATION), and a POST sent on
// a connection the server is closing fails with an EOF (the Go HTTP client only retries the idempotent requests).
const defaultIdleConnTimeout = 5 * time.Second

// newDefaultHTTPClient returns the HTTP client of a Client created without WithHTTPClient: a transport of its own,
// shared with no other client of the program (unlike http.DefaultTransport, which any package may use or modify),
// configured as http.DefaultTransport (proxies from the environment, dial and TLS handshake timeouts, HTTP/2), with
// the response header and idle connection limits of this library, and an idle connection per concurrent request
// up to GOMAXPROCS + 1 (http.DefaultTransport keeps 2 per host, closing the others after each burst).
func newDefaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   runtime.GOMAXPROCS(0) + 1,
			IdleConnTimeout:       defaultIdleConnTimeout,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ResponseHeaderTimeout: defaultResponseHeaderTimeout,
		},
	}
}

// New returns an initialized and ready to use Client.
// auth is required: build it with PasswordAuth, APIKeyAuth, BasicAuth or NoAuth.
// Use opts to customize the client behavior, e.g. WithHTTPClient or WithUserAgent (a nil option is ignored).
// New sends no request: the first request authenticates (PasswordAuth logs in then).
//
// apiEndpoint is the URL the WebUI is served at (e.g. http://127.0.0.1:8080, or https://example.com/qbittorrent
// behind a reverse proxy): an http or https URL, without the "/api/v2" of the API paths, which the client
// appends to its path. Its query string, if any (e.g. a token a proxy requires), is sent with every request,
// before the API parameters, and is never printed (errors, Client.String). User info ("user:password@") is
// refused: the Go HTTP client would send it as Basic credentials with every request, each rejected attempt
// counting towards the server ban of the client IP; pass the credentials as auth. The client refuses the
// redirects (see WithHTTPClient): a redirected POST loses its form, use the URL the server redirects to as
// apiEndpoint.
//
// The default HTTP client waits at most 30 seconds for the response headers of each request
// (http.Transport.ResponseHeaderTimeout): a frozen server makes the call fail instead of blocking forever. It
// does not bound the upload of a request body (e.g. large .torrent files) nor the reading of a response body
// (the streamed downloads are not cut). It closes the connections idle for 5 seconds, before the server drops
// them (7 seconds). Bound every call with a context deadline anyway, and use WithHTTPClient to choose other
// limits.
func New(apiEndpoint *url.URL, auth Auth, opts ...ClientOption) (c *Client, err error) {
	// handle url
	if apiEndpoint == nil {
		err = errors.New("apiEndpoint can't be nil")
		return
	}
	copiedURL, err := url.Parse(apiEndpoint.String())
	if err != nil {
		// the error of url.Parse quotes the URL, whose query or user info may carry a secret: keep its cause only
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		err = fmt.Errorf("parsing API endpoint URL failed: %w", err)
		return
	}
	if err = validateEndpoint(copiedURL); err != nil {
		err = fmt.Errorf("invalid API endpoint: %w", err)
		return
	}
	// handle auth
	if err = auth.validate(); err != nil {
		err = fmt.Errorf("validating auth failed: %w", err)
		return
	}
	// spawn the client with defaults
	defaultClient := newDefaultHTTPClient()
	apiKey := auth.apiKey()
	endpointQuery := copiedURL.RawQuery
	copiedURL.RawQuery = ""
	c = &Client{
		url:                copiedURL,
		endpointQuery:      &endpointQuery,
		client:             defaultClient,
		userAgent:          userAgentValue,
		auth:               auth,
		apiKey:             &apiKey,
		rotationLock:       newSemaphore(),
		loginLock:          newSemaphore(),
		sessionCookieNames: map[string]bool{},
		endedSessions:      &endedSessions{},
		peersLock:          newSemaphore(),
	}
	// apply options
	for _, opt := range opts {
		if opt != nil { // e.g. an option variable set only in some configurations
			opt(c)
		}
	}
	if c.client == nil {
		c = nil
		err = errors.New("the HTTP client can't be nil (WithHTTPClient)")
		return
	}
	// work on a shallow copy: the HTTP client of WithHTTPClient is never modified (e.g. http.DefaultClient)
	httpClient := *c.client
	if httpClient.Jar == nil {
		if httpClient.Jar, err = cookiejar.New(&cookiejar.Options{
			PublicSuffixList: publicsuffix.List,
		}); err != nil {
			c = nil
			err = fmt.Errorf("creating cookie jar failed: %w", err)
			return
		}
	}
	httpClient.Jar = sessionJar{CookieJar: httpClient.Jar, ended: c.endedSessions}
	httpClient.CheckRedirect = redirectPolicy(httpClient.CheckRedirect)
	c.client = &httpClient
	// the logins (and the requests sent without session with them: credentialsRefused, endSession) are sent without
	// the session cookies (see requestSend): the same client, without its jar, never redirected (see redirectPolicy)
	loginClient := httpClient
	loginClient.Jar = nil
	loginClient.CheckRedirect = redirectPolicy(nil)
	c.loginClient = &loginClient
	return
}

// apiPathSuffix is what an endpoint must not end with: the API paths are appended to the endpoint path.
const apiPathSuffix = "/" + apiPrefix

// validateEndpoint checks the API endpoint given to New.
func validateEndpoint(endpoint *url.URL) (err error) {
	if endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		err = fmt.Errorf("the scheme must be http or https (got %q)", endpoint.Scheme)
		return
	}
	if endpoint.Host == "" {
		err = errors.New("the host can't be empty")
		return
	}
	if endpoint.User != nil {
		err = errors.New("user info is refused (the HTTP client would send it as Basic credentials with every request): pass the credentials as the auth argument")
		return
	}
	// the API path ending the endpoint path, or followed by an API scope, in any case ("/api/v2/.", "/API/V2",
	// "/api/v2/auth/login"); a reverse proxy may serve the WebUI under another path starting with it ("/api/v2/qbt")
	cleaned := strings.ToLower(path.Clean("/"+endpoint.Path)) + "/"
	if strings.HasSuffix(cleaned, apiPathSuffix+"/") || slices.ContainsFunc(apiScopes, func(scope string) bool {
		return strings.Contains(cleaned, apiPathSuffix+"/"+scope+"/")
	}) {
		err = fmt.Errorf("the endpoint is the URL of the WebUI, without %q (the client appends the API paths to it)", apiPathSuffix)
		return
	}
	return
}

// apiScopes are the scopes of the API paths ("/api/v2/<scope>/<action>").
var apiScopes = []string{applicationAPIName, authenticationAPIName, clientDataAPIName, logAPIName, rssAPIName,
	searchAPIName, syncAPIName, torrentCreatorAPIName, torrentsAPIName, transferAPIName}

// redactedURL returns rawURL without its user info, query and fragment (they may carry a token): scheme,
// host and path only. A URL that does not parse is cut before its query.
func redactedURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		if index := strings.IndexAny(rawURL, "?#"); index >= 0 {
			rawURL = rawURL[:index]
		}
		return rawURL
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: parsed.Path}).String()
}

// redirectPolicy returns the CheckRedirect of the HTTP client of a Client: the redirects are refused, unless the
// client given to WithHTTPClient has its own policy (userPolicy), which then applies to every request but the
// logins. A login is never redirected: it goes through the client of the logins (requestSend), which refuses every
// redirect (redirectPolicy(nil)), as for the other requests it sends: the Go HTTP client turns a redirected POST
// into a GET without its form (a 301 or 302 answered by an http → https proxy) or sends the credentials again to
// the redirect target (307, 308), and a refusal of that other request must not be taken for a rejection of the
// credentials.
func redirectPolicy(userPolicy func(*http.Request, []*http.Request) error) (policy func(*http.Request, []*http.Request) error) {
	policy = func(req *http.Request, via []*http.Request) error {
		if userPolicy != nil {
			return userPolicy(req, via)
		}
		// the target without its query (it may carry a token)
		target := url.URL{Scheme: req.URL.Scheme, Host: req.URL.Host, Path: req.URL.Path}
		return fmt.Errorf("redirect to %s refused (use the URL the server redirects to as the API endpoint)", target.String())
	}
	return
}

// ClientOption configures a Client (New ignores a nil one).
type ClientOption func(*Client)

// WithHTTPClient replaces the default HTTP client with a custom one (New returns an error for a nil one).
// New keeps a shallow copy of httpClient (it is never modified, its later changes are not seen) and adapts it:
//   - Cookie jar: when httpClient has none, the copy gets its own. A jar set on httpClient is used as is: the
//     Clients sharing a jar share their server sessions (and with them the sync states of SyncMainData and
//     SyncTorrentPeers, see their documentation). Its other cookies (e.g. the access cookie of a reverse proxy)
//     are sent with every request, the logins included (they only leave out the session cookies of qBittorrent).
//   - Redirects: when httpClient has no CheckRedirect, the redirects are refused with an error naming the target.
//     Its own CheckRedirect applies to every request but the logins, which are never redirected.
//   - Timeout: an http.Client Timeout also bounds the reading of the body, which the streamed downloads
//     (DownloadTorrentContentFile, DownloadTorrentContentFileByPath) leave to the caller: a download lasting
//     longer is cut. Prefer bounding each call with its context, and the wait for the answer with the
//     ResponseHeaderTimeout of an http.Transport.
//   - Idle connections: every v5 server closes a connection idle for 7 seconds, and a POST sent on a connection
//     the server is closing fails with an EOF (the Go HTTP client does not retry it). Set the IdleConnTimeout of
//     its http.Transport below 7 seconds (the default client uses 5; http.DefaultTransport keeps them 90).
func WithHTTPClient(httpClient *http.Client) ClientOption {
	return func(c *Client) {
		c.client = httpClient
	}
}

// WithUserAgent sets a custom User-Agent header for all requests.
// If not used, the default "github.com/hekmon/go-qbittorrent-webapi/v2" is sent; an empty value leaves the
// header to the Go HTTP client, which sends its own default ("Go-http-client/1.1", or "Go-http-client/2.0" over
// HTTP/2).
func WithUserAgent(userAgent string) ClientOption {
	return func(c *Client) {
		c.userAgent = userAgent
	}
}

// Client is a stateful object giving access to the qBittorrent Web API of one server endpoint.
// It must be created with New. It is safe for concurrent use by multiple goroutines.
type Client struct {
	url *url.URL // the endpoint, without its query
	// the query of the endpoint (it may carry a token): a pointer to a string, which fmt prints as an address
	// when it reaches a Client by reflection (a Client printed by value, as a field of another struct), whatever
	// the verb (a bad verb such as %s prints a pointer to a struct, the URL, one level deep)
	endpointQuery *string
	client        *http.Client
	loginClient   *http.Client // client without cookie jar of the logins (see requestSend)
	userAgent     string
	auth          Auth // never modified after New (the API key in use is apiKey)
	// API key in use (APIKeyAuth): replaced by RotateAPIKey. A pointer to a string, as the endpoint query
	apiKeyLock sync.RWMutex
	apiKey     *string
	// rotationLock serializes RotateAPIKey (request and key swap): the client ends up with the key of the
	// last rotation the server performed, and each rotation authenticates with the key of the previous one
	rotationLock semaphore
	// cookie logins (PasswordAuth): loginLock serializes them, loginCount counts the successful ones (read
	// without the lock, incremented with it) so that the goroutines hitting a 403 at the same time trigger a
	// single login
	loginLock  semaphore
	loginCount atomic.Uint64
	// loginRejection (guarded by loginLock) is the error of the last login (or BasicAuth request) whose credentials
	// the server rejected, nil once a login succeeds: while it is set, the automatic logins and the BasicAuth
	// requests return it without a request
	loginRejection error
	// basicSession (BasicAuth) reports whether the server accepted the credentials of the client (set by an answer
	// proving it and by a successful Login, counted by basicOpenings; cleared by a rejection and by Logout): unless
	// it is set and the jar holds a session cookie, the requests carrying them are sent one at a time under
	// loginLock (see basicAuthAttempt)
	basicSession  atomic.Bool
	basicOpenings atomic.Uint64
	// lastLogin (guarded by loginLock) holds the cookies of the login in progress (see requestSend)
	lastLogin loginCookies
	// sessionCookieNames (guarded by sessionCookieLock: written by the successful logins, read by every request
	// sent without session, see isSessionCookie) are the names of the session cookies the logins created, when the
	// server names them otherwise than isSessionCookie expects
	sessionCookieLock  sync.Mutex
	sessionCookieNames map[string]bool
	// endedSessions are the last sessions endSession ended, whose cookies the jar of client drops (sessionJar)
	endedSessions *endedSessions
	// sync/torrentPeers: the server keeps a single peers sync state per session, whatever the torrent. peersLock
	// serializes the requests; peersHash (guarded by it) is the torrent of the last one, when it was a successful
	// SyncTorrentPeers ("" otherwise: none yet, failed, or a GetTorrentPeersDelta call): SyncTorrentPeers asks
	// for a full update unless its torrent is peersHash
	peersLock semaphore
	peersHash string
}

// sessionJar is the cookie jar of the HTTP client of a Client (the jar of WithHTTPClient, or its own): it drops the
// cookies of the sessions the client ended (endSession). An answer to a request sent with the cookie of a session
// before a Login replaced it can set that cookie again (qBittorrent ≥ 5.2 refreshes the session cookie after a
// change of the WebUI settings), after the Login stored the new one: the jar would hold an ended session (the next
// request logging in again, the session of the Login left open on the server).
type sessionJar struct {
	http.CookieJar
	ended *endedSessions
}

// SetCookies stores the cookies of an answer but the ones of an ended session.
func (sj sessionJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	kept := slices.DeleteFunc(slices.Clone(cookies), func(cookie *http.Cookie) bool {
		return sj.ended.has(cookie.Name, cookie.Value)
	})
	if len(kept) > 0 {
		sj.CookieJar.SetCookies(u, kept)
	}
}

// endedSessionsKept is the number of ended sessions endedSessions remembers: a cookie refresh comes with the answer
// of a request sent before the Login that ended its session.
const endedSessionsKept = 16

// endedSessions are the cookies ("name=value") of the last sessions the client ended, safe for concurrent use.
type endedSessions struct {
	lock    sync.Mutex
	cookies []string
}

// add remembers the session cookie name=value as ended (the oldest one is forgotten beyond endedSessionsKept).
func (es *endedSessions) add(name, value string) {
	es.lock.Lock()
	defer es.lock.Unlock()
	if len(es.cookies) == endedSessionsKept {
		es.cookies = slices.Delete(es.cookies, 0, 1)
	}
	es.cookies = append(es.cookies, name+"="+value)
}

// has reports whether name=value is the cookie of an ended session.
func (es *endedSessions) has(name, value string) bool {
	es.lock.Lock()
	defer es.lock.Unlock()
	return slices.Contains(es.cookies, name+"="+value)
}

// semaphore is a lock whose wait ends with the context of the caller (a sync.Mutex waits forever): a 1-slot
// channel, holding the token while the lock is held. Create it with newSemaphore.
type semaphore chan struct{}

func newSemaphore() semaphore {
	return make(semaphore, 1)
}

// acquire takes the lock, or returns the error of ctx (wrapping context.Canceled or
// context.DeadlineExceeded) when ctx ends first.
func (s semaphore) acquire(ctx context.Context) (err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		err = ctx.Err()
	}
	return
}

// release gives the lock back (it must be held).
func (s semaphore) release() {
	<-s
}

// String describes the client without revealing any secret: the endpoint without its query, and the
// authentication mode (Auth.String).
func (c *Client) String() string {
	return fmt.Sprintf("qbtapi.Client{URL: %s, Auth: %s}", redactedURL(c.url.String()), c.auth)
}

// GoString describes the client without revealing any secret (%#v).
func (c *Client) GoString() string {
	return c.String()
}

// Format implements fmt.Formatter: every verb prints the description of String (%x hex-encodes it, %q quotes
// it, ...), so that no verb prints the credentials by reflection.
func (c *Client) Format(state fmt.State, verb rune) {
	formatRedacted(state, verb, c.String(), c.GoString())
}

func (c *Client) currentAPIKey() string {
	c.apiKeyLock.RLock()
	defer c.apiKeyLock.RUnlock()
	return *c.apiKey
}

func (c *Client) setAPIKey(key string) {
	c.apiKeyLock.Lock()
	defer c.apiKeyLock.Unlock()
	c.apiKey = &key
}

/*
	Authentication modes
*/

type authMode uint8

const (
	authModeUnset    authMode = 0 // zero value: Auth{} not built by a constructor
	authModePassword authMode = 1
	authModeAPIKey   authMode = 2
	authModeBasic    authMode = 3
	authModeNone     authMode = 4
)

// Auth selects how a Client authenticates against the server. Its content is private: build it with
// PasswordAuth, APIKeyAuth, BasicAuth or NoAuth. Printing it with fmt never reveals the secrets, whatever the
// verb, also as a field of another struct (String and GoString print the mode and the user name only).
type Auth struct {
	mode authMode
	user string
	// secret is the password (PasswordAuth, BasicAuth) or the API key (APIKeyAuth), nil for NoAuth. fmt cannot
	// call the methods of an Auth it reaches by reflection (an unexported field of the caller's struct): it then
	// prints the address of a pointer to a string, never the string, whatever the verb (unlike a pointer to a
	// struct, which a bad verb such as %s prints one level deep)
	secret *string
}

// password returns the password of PasswordAuth and BasicAuth ("" otherwise).
func (a Auth) password() string {
	if a.secret == nil || (a.mode != authModePassword && a.mode != authModeBasic) {
		return ""
	}
	return *a.secret
}

// apiKey returns the API key of APIKeyAuth ("" otherwise).
func (a Auth) apiKey() string {
	if a.secret == nil || a.mode != authModeAPIKey {
		return ""
	}
	return *a.secret
}

// PasswordAuth authenticates with a cookie session opened by auth/login (every qBittorrent v5 version).
// The client logs in automatically on the first request and again whenever the server answers the 403 of a
// missing or expired session (body "Forbidden"), then retries the request once. The other 403 of the server
// (e.g. "Cannot write to directory") are returned as HTTPError without any login. A 403 whose body does not come
// from qBittorrent (not text/plain: a reverse proxy replacing the error pages) is taken for a missing session;
// such a page may hide another 403 on a live session, which the login then ends (as Login does, see there).
//
// Concurrent requests hitting the 403 trigger a single login and share its outcome. Once the server rejected
// the credentials (ErrCredentialsRejected: the 401 HTTPError of qBittorrent ≥ 5.2 once confirmed, or the
// "Fails." answer of qBittorrent ≤ 5.1; another 401, e.g. of a reverse proxy or of the Host header validation of
// the server, is a plain HTTPError, see ErrCredentialsRejected), the automatic logins stop: every request
// needing one fails with that rejection (ErrCredentialsRejected too) without sending a login, since each failed
// login counts towards the server ban of the client IP (WebUI "ban client after consecutive failures", 5 failures
// by default). An explicit Login call always sends a login and, if it succeeds, resumes the automatic logins.
// Network and context errors of a login are not kept: the next request logs in again.
func PasswordAuth(user, password string) Auth {
	return Auth{mode: authModePassword, user: user, secret: &password}
}

// APIKeyAuth authenticates every request with the WebUI API key (`Authorization: Bearer <key>`, qBittorrent ≥ 5.2).
// There is no cookie login: a wrong or deleted key makes every request fail with a 403 HTTPError, and older
// servers (which ignore the header) answer 403 too. The key is the one shown in the WebUI options or returned
// by RotateAPIKey. The server keeps one session per key: the Clients sharing a key share its sync states, so
// poll SyncMainData and SyncTorrentPeers from one of them only (the merged states of the others can miss
// changes, see SyncMainData and SyncTorrentPeers).
func APIKeyAuth(key string) Auth {
	return Auth{mode: authModeAPIKey, secret: &key}
}

// BasicAuth sends the WebUI credentials with every request (`Authorization: Basic ...`, qBittorrent ≥ 5.2).
// The server opens a cookie session for them, reused by the following requests while it is valid (the server
// does not check the credentials again then: Login does). There is no automatic login: wrong credentials fail
// with ErrCredentialsRejected, wrapping the 401 HTTPError of the server once confirmed (another 401, e.g. of a
// reverse proxy, is a plain HTTPError, see ErrCredentialsRejected), and older servers (which ignore the header)
// answer 403. A server bypassing authentication for the client (see NoAuth) accepts any credentials.
//
// Each rejected attempt counts towards the server ban of the client IP (WebUI "ban client after consecutive
// failures", 5 failures by default): once the server rejected the credentials, the client sends them no more,
// every request (Logout included) failing with that rejection (ErrCredentialsRejected too) without being sent,
// until an explicit Login call succeeds, as the automatic logins of PasswordAuth. While the client holds no session
// the server opened for the credentials, the requests are sent one at a time, so that the server checks the
// credentials of concurrent requests once (rejected credentials once, a single new session otherwise): until an
// answer of the server proves that it accepted them (a success or an error of the API itself such as a 404 or a 409,
// after which the cookie jar holds a session cookie: the server sets the cookie of the session it opened; a Login),
// again after a rejection or a Logout, and whenever the cookie jar no longer holds the session cookie (the server
// expires it with the session, after the WebUI session timeout without request). An answer leaving no session
// cookie in the jar proves nothing: not a 403 (which may be the ban of the client IP), a 5xx, the page or the text
// of a reverse proxy (e.g. the "404 page not found" of a proxy written in Go while the server restarts). Behind a
// reverse proxy removing the session cookie, the requests stay one at a time (each one opens a session on the
// server: qBittorrent ≥ 5.3 keeps 15 at most, dropping the least recently used one, e.g. the session of a browser
// tab). Network and context errors are not kept.
//
// The requests sent while the jar still holds the cookie of a session the server ended (a server restart, a
// session qBittorrent ≥ 5.3 dropped beyond its 15 sessions limit, a WebUI session timeout lowered while the
// session was idle, the cookie keeping the expiry of the former one, clocks of the client and the server apart, a
// cookie jar given with WithHTTPClient that already holds such a cookie, a Logout answered by a reverse proxy page
// that could not end the session) run concurrently: the server checks the credentials of each one, opening a
// session for each, and with a changed password each in-flight one counts towards the ban (the later ones are
// refused). With such a cookie in the jar, a text answer of a reverse proxy (a success or a 4xx, such as the
// "404 page not found" above; not a page) is taken for an answer of the server too. A rejected request whose ctx ends while
// it waits to record the rejection does not record it: the next request sends the credentials once more.
// PasswordAuth sends a single login whatever the number of concurrent requests: prefer it for long-running
// concurrent programs.
func BasicAuth(user, password string) Auth {
	return Auth{mode: authModeBasic, user: user, secret: &password}
}

// NoAuth sends no credentials, for servers that bypass authentication for the client (WebUI options
// "bypass authentication for clients on localhost" or "in whitelisted IP subnets"). If the server does
// require authentication, requests fail with a 403 HTTPError. The server still opens a session for the client
// and sets its cookie, which the client keeps: once the bypass is turned off, the requests keep working until
// that session ends (after the WebUI session timeout without any request, a Logout or a server restart), then
// fail with a 403 HTTPError. The requests sent concurrently without a session (the first ones of the client, or
// once its session ended) each open a session on the server: qBittorrent ≥ 5.3 keeps 15 at most, dropping the
// least recently used one (e.g. the session of a browser tab or of another program); send one request first.
func NoAuth() Auth {
	return Auth{mode: authModeNone}
}

// validate checks the content of the auth (called by New).
func (a Auth) validate() (err error) {
	switch a.mode {
	case authModePassword, authModeBasic:
		if a.user == "" {
			return errors.New("user can't be empty")
		}
		if a.password() == "" {
			return errors.New("password can't be empty")
		}
		if a.mode == authModeBasic && strings.Contains(a.user, ":") {
			return errors.New("user can't contain ':' with basic auth")
		}
	case authModeAPIKey:
		if a.apiKey() == "" {
			return errors.New("API key can't be empty")
		}
		if strings.ContainsFunc(a.apiKey(), func(r rune) bool { return r == ' ' || isASCIIControl(r) }) {
			return errors.New("API key can't contain spaces or control characters")
		}
	case authModeNone:
	default:
		return errors.New("auth must be built with PasswordAuth, APIKeyAuth, BasicAuth or NoAuth")
	}
	return
}

// String describes the authentication mode without revealing any secret (the user name is shown).
func (a Auth) String() string {
	switch a.mode {
	case authModePassword:
		return fmt.Sprintf("PasswordAuth(user %q)", a.user)
	case authModeAPIKey:
		return "APIKeyAuth"
	case authModeBasic:
		return fmt.Sprintf("BasicAuth(user %q)", a.user)
	case authModeNone:
		return "NoAuth"
	default:
		return "Auth(unset)"
	}
}

// GoString describes the authentication mode without revealing any secret (%#v).
func (a Auth) GoString() string {
	return a.String()
}

// Format implements fmt.Formatter: every verb prints the description of String (%x hex-encodes it, %q quotes
// it, ...), so that no verb prints the secrets by reflection.
func (a Auth) Format(state fmt.State, verb rune) {
	formatRedacted(state, verb, a.String(), a.GoString())
}

/*
	Versions
*/

// Version is a qBittorrent application version (e.g. "5.3.1", returned by GetApplicationVersion) or WebAPI
// version (e.g. "2.11.4", returned by GetAPIVersion), in the canonical form of ParseVersion. Compare versions
// with Compare or AtLeast, which compare their numbers ("2.9" is older than "2.11", "5.2" is "5.2.0"), not
// with the string operators. A string literal works where a Version is expected (Version(s) converts a
// string variable):
//
//	if version.AtLeast("5.2") { // API keys, Basic credentials, ...
//
// The text after the numbers, if any (e.g. "beta1" of 5.1.0beta1, the status of a test release), makes the
// version older than the same numbers without it. An invalid version (one ParseVersion refuses, only built by
// a conversion) is older than every valid version and equal to every other invalid one.
type Version string

// versionMaxNumbers is the number of dot-separated numbers of a version at most: major, minor, patch and the
// build number some builds add (qBittorrent PROJECT_VERSION).
const versionMaxNumbers = 4

// versionCanonicalNumbers is the number of numbers of a canonical version at least (missing ones are 0).
const versionCanonicalNumbers = 3

// ParseVersion parses a version as the server writes it ("v5.3.1" for the application, "2.11.4" or "2.12"
// for the WebAPI): surrounding spaces and a leading "v" are dropped, then 1 to 4 dot-separated numbers are
// required, optionally followed by a status text ("5.1.0beta1"). The result is canonical: at least three
// numbers ("2.12" gives "2.12.0"), without leading zeros nor a zero fourth number, the status text kept as is.
func ParseVersion(version string) (parsed Version, err error) {
	numbers, count, suffix, ok := splitVersion(version)
	if !ok {
		err = fmt.Errorf("%q is not a version (1 to %d dot-separated numbers, optionally followed by a status such as \"beta1\")", version, versionMaxNumbers)
		return
	}
	count = max(count, versionCanonicalNumbers)
	if count == versionMaxNumbers && numbers[versionMaxNumbers-1] == 0 {
		count = versionCanonicalNumbers
	}
	parts := make([]string, count)
	for index := range parts {
		parts[index] = strconv.Itoa(numbers[index])
	}
	parsed = Version(strings.Join(parts, ".") + suffix)
	return
}

// splitVersion splits a version into its numbers (count of them written in it, the others 0) and the text
// following them; ok is false when it is not a version.
func splitVersion(version string) (numbers [versionMaxNumbers]int, count int, suffix string, ok bool) {
	rest := strings.TrimSpace(version)
	if strings.HasPrefix(rest, "v") || strings.HasPrefix(rest, "V") {
		rest = rest[1:]
	}
	for count < versionMaxNumbers {
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits == 0 {
			return
		}
		number, err := strconv.Atoi(rest[:digits])
		if err != nil {
			return
		}
		numbers[count] = number
		count++
		rest = rest[digits:]
		if len(rest) < 2 || rest[0] != '.' || rest[1] < '0' || rest[1] > '9' {
			break
		}
		rest = rest[1:] // the dot before the next number
	}
	// the status text: printable characters, starting with something else than a digit or a dot
	if rest != "" && (rest[0] == '.' || (rest[0] >= '0' && rest[0] <= '9')) {
		return
	}
	if strings.ContainsFunc(rest, isASCIIControl) {
		return
	}
	suffix, ok = rest, true
	return
}

// Compare returns -1 if v is older than other, 0 if they are the same version, +1 if v is newer.
func (v Version) Compare(other Version) int {
	numbers, _, suffix, valid := splitVersion(string(v))
	otherNumbers, _, otherSuffix, otherValid := splitVersion(string(other))
	switch {
	case valid != otherValid: // an invalid version is older than every valid one
		if valid {
			return 1
		}
		return -1
	case !valid:
		return 0
	}
	if order := slices.Compare(numbers[:], otherNumbers[:]); order != 0 {
		return order
	}
	switch {
	case suffix == otherSuffix:
		return 0
	case suffix == "": // a release is newer than its test releases
		return 1
	case otherSuffix == "":
		return -1
	default:
		return strings.Compare(suffix, otherSuffix)
	}
}

// AtLeast reports whether v is minimum or a newer version (e.g. version.AtLeast("5.2") or
// version.AtLeast(MinSupportedQBittorrentVersion)).
func (v Version) AtLeast(minimum Version) bool {
	return v.Compare(minimum) >= 0
}

// number returns the number at index of the version, 0 if absent or if the version is invalid.
func (v Version) number(index int) int {
	numbers, _, _, valid := splitVersion(string(v))
	if !valid {
		return 0
	}
	return numbers[index]
}

// Major returns the first number of the version (5 for "5.3.1"), 0 if the version is invalid.
func (v Version) Major() int {
	return v.number(0)
}

// Minor returns the second number of the version (3 for "5.3.1"), 0 if absent or the version is invalid.
func (v Version) Minor() int {
	return v.number(1)
}

// Patch returns the third number of the version (1 for "5.3.1"), 0 if absent or the version is invalid.
func (v Version) Patch() int {
	return v.number(2)
}
