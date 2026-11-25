package qbtapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

/*
	Authentication
	https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#authentication
*/

const (
	authenticationAPIName = "auth"
	// loginFailureResponse is the answer of qBittorrent ≤ 5.1 to wrong credentials (newer versions answer 401)
	loginFailureResponse = "Fails."
)

// ErrNoLoginSession is returned (without any request) by Login with APIKeyAuth or NoAuth, and by Logout with
// APIKeyAuth: these modes have no login session (the server refuses auth/login and auth/logout to API key
// requests with a 403).
var ErrNoLoginSession = errors.New("the authentication mode of the client has no login session")

// Login opens a cookie session on the server with the credentials of the client (auth/login).
//   - PasswordAuth: you do not need to call it, the client logs in automatically on the first request and when
//     the session expires. Wrong credentials give a 401 HTTPError (qBittorrent ≥ 5.2) or an error reporting the
//     "Fails." answer (qBittorrent ≤ 5.1). Login always sends a request, even after a rejected login: once the
//     server rejected the credentials (here or in an automatic login), the automatic logins fail without any
//     request until a Login call succeeds (see PasswordAuth).
//   - BasicAuth: the same login (useful to check the credentials). Not needed either: the server opens the
//     session itself for the Basic credentials of the first request.
//   - APIKeyAuth, NoAuth: returns ErrNoLoginSession.
//
// Every failed attempt counts towards the server ban of the client IP.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#login
func (c *Client) Login(ctx context.Context) (err error) {
	if c.auth.mode != authModePassword && c.auth.mode != authModeBasic {
		err = ErrNoLoginSession
		return
	}
	c.loginLock.Lock()
	defer c.loginLock.Unlock()
	return c.loginLocked(ctx)
}

// renewLogin logs in again after a 403, unless a login succeeded since the request was sent (logins is
// the value loginsDone returned then): concurrent requests hitting an expired session trigger a single login.
// Once the server rejected the credentials, it returns that rejection without any request (the credentials
// never change, retrying them would only bring the server ban of the client IP closer): the goroutines that
// waited for the rejected attempt get its outcome, and so do the later requests until Login succeeds.
func (c *Client) renewLogin(ctx context.Context, logins uint64) (err error) {
	c.loginLock.Lock()
	defer c.loginLock.Unlock()
	if c.loginCount.Load() != logins {
		return
	}
	if c.loginRejection != nil {
		err = fmt.Errorf("credentials rejected by an earlier login, not retried (call Login to retry): %w", c.loginRejection)
		return
	}
	return c.loginLocked(ctx)
}

// loginsDone returns the number of successful logins so far.
func (c *Client) loginsDone() uint64 {
	return c.loginCount.Load()
}

// loginLocked performs the login, loginLock must be held. It records a rejection of the credentials (a 401,
// or the "Fails." answer of qBittorrent ≤ 5.1) in loginRejection and clears it on success; the other errors
// (network, context, unexpected answers) are not recorded.
func (c *Client) loginLocked(ctx context.Context) (err error) {
	// Build request
	req, err := c.requestBuild(ctx, "POST", authenticationAPIName, "login", map[string]string{
		"username": c.auth.user,
		"password": c.auth.password,
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// Add custom header for login
	req.Header.Set(originHeader, loginOrigin(c.url))
	// execute auth request
	var output string
	if err = c.requestExecute(req, &output, false); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		var httpErr HTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusUnauthorized {
			c.loginRejection = err
		}
		return
	}
	if output != "" && output != expectedSuccessResponse {
		err = fmt.Errorf("unexpected server response: %s", output)
		if output == loginFailureResponse {
			c.loginRejection = err
		}
		return
	}
	c.loginRejection = nil
	c.loginCount.Add(1)
	return
}

// loginOrigin returns the Origin header of the login request, which the CSRF protection of the server compares
// (host and port) with the Host header: the scheme and the host of the endpoint exactly as the Host header
// carries it (an IPv6 literal keeps its brackets, its zone is dropped as the Go HTTP client drops it).
func loginOrigin(endpoint *url.URL) string {
	host := endpoint.Host
	if strings.HasPrefix(host, "[") {
		if end := strings.LastIndex(host, "]"); end > 0 {
			if zone := strings.LastIndex(host[:end], "%"); zone > 0 {
				host = host[:zone] + host[end:]
			}
		}
	}
	return endpoint.Scheme + "://" + host
}

// Logout ends the cookie session of the client on the server (auth/logout).
//   - PasswordAuth: recommended before exiting to leave a clean server state. A later request logs in again.
//   - BasicAuth, NoAuth: ends the session the server opened for the client; a later request opens a new one.
//   - APIKeyAuth: returns ErrNoLoginSession (an API key session has no end: delete or rotate the key instead).
//
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#logout
func (c *Client) Logout(ctx context.Context) (err error) {
	if c.auth.mode == authModeAPIKey {
		err = ErrNoLoginSession
		return
	}
	// Build request
	req, err := c.requestBuild(ctx, "POST", authenticationAPIName, "logout", nil, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// execute deauth request
	if err = c.requestExecute(req, nil, false); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
