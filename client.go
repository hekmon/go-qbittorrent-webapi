package qbtapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hashicorp/go-cleanhttp"
	"golang.org/x/net/publicsuffix"
)

// Supported servers. The library supports every qBittorrent v5 release from MinSupportedQBittorrentVersion
// (WebAPI MinSupportedWebAPIVersion) on, and its test suite runs against every v5 minor release up to
// LatestTestedQBittorrentVersion (WebAPI LatestTestedWebAPIVersion). Compare them with GetApplicationVersion
// and GetAPIVersion.
//
// "Supported" means that every method works against every supported server, except the methods whose godoc
// names a later minimum version ("qBittorrent ≥ 5.2"): older servers answer them with their own 404, returned
// as an HTTPError (the library never gates a method on the server version). The same version notes on fields
// and options tell what older servers do not send (the field keeps its zero value, nil for a pointer) or do
// not read. Newer servers are expected to work, but the keys they add are not decoded until the library maps
// them.
const (
	MinSupportedQBittorrentVersion = "5.0.0"  // Oldest supported qBittorrent release
	MinSupportedWebAPIVersion      = "2.11.2" // WebAPI version of MinSupportedQBittorrentVersion (app/webapiVersion)
	LatestTestedQBittorrentVersion = "5.3.1"  // Newest qBittorrent release the test suite runs against
	LatestTestedWebAPIVersion      = "2.16.2" // WebAPI version of LatestTestedQBittorrentVersion (app/webapiVersion)
)

// New returns an initialized and ready to use Client.
// auth is required: build it with PasswordAuth, APIKeyAuth, BasicAuth or NoAuth.
// Use opts to customize the client behavior, e.g. WithHTTPClient or WithUserAgent.
// New sends no request: the first request authenticates (PasswordAuth logs in then).
func New(apiEndpoint *url.URL, auth Auth, opts ...ClientOption) (c *Client, err error) {
	// handle url
	if apiEndpoint == nil {
		err = errors.New("apiEndpoint can't be nil")
		return
	}
	copiedURL, err := url.Parse(apiEndpoint.String())
	if err != nil {
		err = fmt.Errorf("parsing API endpoint URL failed: %w", err)
		return
	}
	// handle auth
	if err = auth.validate(); err != nil {
		err = fmt.Errorf("validating auth failed: %w", err)
		return
	}
	// spawn the client with defaults
	c = &Client{
		url:       copiedURL,
		client:    cleanhttp.DefaultPooledClient(),
		userAgent: userAgentValue,
		auth:      auth,
		apiKey:    auth.apiKey,
	}
	// apply options
	for _, opt := range opts {
		opt(c)
	}
	if c.client == nil {
		c = nil
		err = errors.New("the HTTP client can't be nil (WithHTTPClient)")
		return
	}
	// create the cookie jar if needed
	if c.client.Jar == nil {
		if c.client.Jar, err = cookiejar.New(&cookiejar.Options{
			PublicSuffixList: publicsuffix.List,
		}); err != nil {
			err = fmt.Errorf("creating cookie jar failed: %w", err)
			return
		}
	}
	return
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithHTTPClient replaces the default HTTP client with a custom one (New returns an error for a nil one).
// If the provided client does not have a cookie jar, one will be created automatically.
func WithHTTPClient(httpClient *http.Client) ClientOption {
	return func(c *Client) {
		c.client = httpClient
	}
}

// WithUserAgent sets a custom User-Agent header for all requests.
// If not used, the default "github.com/hekmon/go-qbittorrent-webapi/v2" is sent; an empty value sends
// none at all (the Go HTTP client then sends its own default).
func WithUserAgent(userAgent string) ClientOption {
	return func(c *Client) {
		c.userAgent = userAgent
	}
}

// Client is a stateful object giving access to the qBittorrent Web API of one server endpoint.
// It must be created with New. It is safe for concurrent use by multiple goroutines.
type Client struct {
	url       *url.URL
	client    *http.Client
	userAgent string
	auth      Auth // never modified after New (the API key in use is apiKey)
	// API key in use (APIKeyAuth): replaced by RotateAPIKey
	apiKeyLock sync.RWMutex
	apiKey     string
	// rotationLock serializes RotateAPIKey (request and key swap): the client ends up with the key of the
	// last rotation the server performed, and each rotation authenticates with the key of the previous one
	rotationLock sync.Mutex
	// cookie logins (PasswordAuth): loginLock serializes them, loginCount counts the successful ones (read
	// without the lock, incremented with it) so that the goroutines hitting a 403 at the same time trigger a
	// single login
	loginLock  sync.Mutex
	loginCount atomic.Uint64
	// loginRejection (guarded by loginLock) is the error of the last login whose credentials the server
	// rejected, nil once a login succeeds: while it is set, the automatic logins return it without a request
	loginRejection error
}

// String describes the client without revealing any secret.
func (c *Client) String() string {
	return fmt.Sprintf("qbtapi.Client{URL: %s, Auth: %s}", c.url.Redacted(), c.auth)
}

// GoString describes the client without revealing any secret (%#v).
func (c *Client) GoString() string {
	return c.String()
}

func (c *Client) currentAPIKey() string {
	c.apiKeyLock.RLock()
	defer c.apiKeyLock.RUnlock()
	return c.apiKey
}

func (c *Client) setAPIKey(key string) {
	c.apiKeyLock.Lock()
	defer c.apiKeyLock.Unlock()
	c.apiKey = key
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
// PasswordAuth, APIKeyAuth, BasicAuth or NoAuth. Printing it (String, GoString) never reveals the secrets.
type Auth struct {
	mode     authMode
	user     string
	password string
	apiKey   string
}

// PasswordAuth authenticates with a cookie session opened by auth/login (every qBittorrent v5 version).
// The client logs in automatically on the first request and again whenever the server answers the 403 of a
// missing or expired session (body "Forbidden"), then retries the request once. The other 403 of the server
// (e.g. "Cannot write to directory") are returned as HTTPError without any login.
//
// Concurrent requests hitting the 403 trigger a single login and share its outcome. Once the server rejected
// the credentials (a 401 HTTPError, or the "Fails." answer of qBittorrent ≤ 5.1), the automatic logins stop:
// every request needing one fails with that rejection without sending a login, since each failed login counts
// towards the server ban of the client IP (WebUI "ban client after consecutive failures", 5 failures by
// default). An explicit Login call always sends a login and, if it succeeds, resumes the automatic logins.
// Network and context errors of a login are not kept: the next request logs in again.
func PasswordAuth(user, password string) Auth {
	return Auth{mode: authModePassword, user: user, password: password}
}

// APIKeyAuth authenticates every request with the WebUI API key (`Authorization: Bearer <key>`, qBittorrent ≥ 5.2).
// There is no cookie login: a wrong or deleted key makes every request fail with a 403 HTTPError, and older
// servers (which ignore the header) answer 403 too. The key is the one shown in the WebUI options or returned
// by RotateAPIKey. The server keeps one session per key: clients sharing a key share the sync state of
// SyncMainData / SyncTorrentPeers (interleaved polls get full updates).
func APIKeyAuth(key string) Auth {
	return Auth{mode: authModeAPIKey, apiKey: key}
}

// BasicAuth sends the WebUI credentials with every request (`Authorization: Basic ...`, qBittorrent ≥ 5.2).
// The server opens a cookie session for them, reused by the following requests while it is valid.
// There is no automatic login: wrong credentials give a 401 HTTPError (each one counts towards the server ban
// of the client IP, WebUI "ban client after consecutive failures"), and older servers (which ignore the
// header) answer 403.
func BasicAuth(user, password string) Auth {
	return Auth{mode: authModeBasic, user: user, password: password}
}

// NoAuth sends no credentials, for servers that bypass authentication for the client (WebUI options
// "bypass authentication for clients on localhost" or "in whitelisted IP subnets"). If the server does
// require authentication, requests fail with a 403 HTTPError.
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
		if a.password == "" {
			return errors.New("password can't be empty")
		}
		if a.mode == authModeBasic && strings.Contains(a.user, ":") {
			return errors.New("user can't contain ':' with basic auth")
		}
	case authModeAPIKey:
		if a.apiKey == "" {
			return errors.New("API key can't be empty")
		}
		if strings.ContainsFunc(a.apiKey, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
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
