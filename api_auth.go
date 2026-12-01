package qbtapi

import (
	"context"
	"errors"
	"fmt"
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

// ErrCredentialsRejected is returned when the server rejects the credentials of the client, on every
// qBittorrent v5 version: a login refused by the server (Login, or the automatic login of PasswordAuth: a 401
// HTTPError on qBittorrent ≥ 5.2, the "Fails." answer of qBittorrent ≤ 5.1), every request needing an
// automatic login once the credentials were rejected (see PasswordAuth), and the 401 answered to the Basic
// credentials of BasicAuth. Only a 401 of qBittorrent (text/plain) is a rejection: the 401 of a reverse proxy
// is a plain HTTPError. Match it with errors.Is; when the server answered a 401, errors.As also finds the
// HTTPError.
var ErrCredentialsRejected = errors.New("the server rejected the credentials")

// Login opens a cookie session on the server with the credentials of the client (auth/login). It checks the
// credentials: the login is sent without the session cookie (the server would accept the login of a valid
// session without checking them), so it fails with ErrCredentialsRejected as soon as the server no longer
// accepts the credentials, e.g. after a change of the WebUI password. A server bypassing authentication for
// the client (see NoAuth) checks nothing: it accepts any credentials and opens a session. A successful Login
// replaces the session of the client (the previous one expires on the server after the WebUI session timeout).
//   - PasswordAuth: you do not need to call it, the client logs in automatically on the first request and when
//     the session expires. Login always sends a request, even after a rejected login: once the server rejected
//     the credentials (here or in an automatic login), the automatic logins fail without any request until a
//     Login call succeeds (see PasswordAuth).
//   - BasicAuth: checks the Basic credentials, which the server does not check again while the session it
//     opened for them is valid. Not needed either: the server opens the session itself for the Basic
//     credentials of the first request.
//   - APIKeyAuth, NoAuth: returns ErrNoLoginSession.
//
// Every failed attempt counts towards the server ban of the client IP. Waiting for a login of another
// goroutine ends with ctx.
// https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)#login
func (c *Client) Login(ctx context.Context) (err error) {
	if c.auth.mode != authModePassword && c.auth.mode != authModeBasic {
		err = ErrNoLoginSession
		return
	}
	if err = c.loginLock.acquire(ctx); err != nil {
		err = fmt.Errorf("waiting for the login in progress failed: %w", err)
		return
	}
	defer c.loginLock.release()
	return c.loginLocked(ctx)
}

// renewLogin logs in again after a 403, unless a login succeeded since the request was sent (logins is
// the value loginsDone returned then): concurrent requests hitting an expired session trigger a single login.
// Once the server rejected the credentials, it returns that rejection without any request (the credentials
// never change, retrying them would only bring the server ban of the client IP closer): the goroutines that
// waited for the rejected attempt get its outcome, and so do the later requests until Login succeeds. The
// wait for the login of another goroutine ends with ctx.
func (c *Client) renewLogin(ctx context.Context, logins uint64) (err error) {
	if err = c.loginLock.acquire(ctx); err != nil {
		err = fmt.Errorf("waiting for the login in progress failed: %w", err)
		return
	}
	defer c.loginLock.release()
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

// loginLocked performs the login, loginLock must be held. It records a rejection of the credentials
// (ErrCredentialsRejected: a text/plain 401, or the "Fails." answer of qBittorrent ≤ 5.1) in loginRejection
// and clears it on success; the other errors (network, context, unexpected answers, the 401 of a reverse
// proxy) are not recorded. A login is never redirected (redirectPolicy): the answer always comes from the URL
// the credentials were sent to, and it is sent without the session cookies (requestSend).
//
// The request carries no Origin (nor Referer) header: the CSRF protection of every v5 server accepts a request
// with neither, while an Origin must match the Host header the server receives, which a reverse proxy may
// rewrite (e.g. nginx proxy_set_header Host $proxy_host): the server would answer 401 to valid credentials.
func (c *Client) loginLocked(ctx context.Context) (err error) {
	// Build request
	req, err := c.requestBuild(ctx, "POST", authenticationAPIName, "login", map[string]string{
		"username": c.auth.user,
		"password": c.auth.password(),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// execute auth request (a 401 is ErrCredentialsRejected, see requestAttempt)
	var output string
	if err = c.requestExecute(req, &output, false); err != nil {
		err = fmt.Errorf("executing request failed: %w", err)
		if errors.Is(err, ErrCredentialsRejected) {
			c.loginRejection = err
		}
		return
	}
	switch output {
	case "", expectedSuccessResponse:
	case loginFailureResponse:
		err = fmt.Errorf("%w (the server answered %q)", ErrCredentialsRejected, output)
		c.loginRejection = err
		return
	default:
		err = fmt.Errorf("unexpected server response: %s", output)
		return
	}
	c.loginRejection = nil
	c.loginCount.Add(1)
	return
}

// Logout ends the cookie session of the client on the server (auth/logout).
//   - PasswordAuth: recommended before exiting to leave a clean server state. A later request logs in again.
//   - BasicAuth, NoAuth: ends the session the server opened for the client; a later request opens a new one.
//   - APIKeyAuth: returns ErrNoLoginSession (an API key session has no end: delete or rotate the key instead).
//
// Logout without a session succeeds (nothing to end: a client that sent no request yet, an expired session, a
// second Logout): the server answers it with the 403 of a missing session, which Logout does not return.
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
	// execute deauth request (without automatic login: no session is no session to end)
	if err = c.requestExecute(req, nil, false); err != nil {
		var httpErr HTTPError
		if errors.As(err, &httpErr) && httpErr.isMissingSession() {
			err = nil
			return
		}
		err = fmt.Errorf("executing request failed: %w", err)
	}
	return
}
