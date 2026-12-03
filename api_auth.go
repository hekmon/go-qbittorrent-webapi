package qbtapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
// automatic login once the credentials were rejected (see PasswordAuth), the 401 answered to the Basic
// credentials of BasicAuth, and every BasicAuth request once they were rejected (see BasicAuth). A 401 is only a
// rejection once confirmed: qBittorrent answers the same 401 to a
// request failing its Host header validation or its CSRF protection (every version), and so do reverse proxies
// requiring their own authentication. The client then sends a request without credentials nor session cookie
// (app/webapiVersion, which never counts towards the server ban), and only the 403 of a missing session (the
// "Forbidden" of the server, or a body that is not text/plain: a reverse proxy replacing the error pages, as for
// the automatic login of PasswordAuth) confirms that the server checked the credentials and refused them; any
// other answer (e.g. the 401 of a proxy requiring its own authentication, again) leaves a plain 401 HTTPError.
// Match it with errors.Is; when the server answered a 401, errors.As also finds the HTTPError.
var ErrCredentialsRejected = errors.New("the server rejected the credentials")

// Login opens a cookie session on the server with the credentials of the client (auth/login). It checks the
// credentials: the login is sent without the session cookie (the server would accept the login of a valid
// session without checking them), so it fails with ErrCredentialsRejected as soon as the server no longer
// accepts the credentials, e.g. after a change of the WebUI password. A server bypassing authentication for
// the client (see NoAuth) checks nothing: it accepts any credentials and opens a session. A successful Login
// replaces the session of the client and ends the replaced one on the server (a best-effort auth/logout carrying
// its cookie, whose outcome is ignored): the server would keep it until the WebUI session timeout, and
// qBittorrent ≥ 5.3 keeps 15 sessions at most (WebUI\SessionsCountLimit), dropping the least recently used one,
// e.g. the session of a browser tab or of another program, when a login opens one more.
//   - PasswordAuth: you do not need to call it, the client logs in automatically on the first request and when
//     the session expires. Login always sends a request, even after a rejected login: once the server rejected
//     the credentials (here or in an automatic login), the automatic logins fail without any request until a
//     Login call succeeds (see PasswordAuth).
//   - BasicAuth: checks the Basic credentials, which the server does not check again while the session it
//     opened for them is valid. Not needed either: the server opens the session itself for the Basic
//     credentials of the first request. Once the server rejected the credentials, the requests are refused
//     without being sent until a Login call succeeds (see BasicAuth).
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
		err = fmt.Errorf("login not sent: %w", err)
		return
	}
	defer c.loginLock.release()
	return c.loginLocked(ctx, true)
}

// renewLogin logs in again after a 403, unless a login succeeded since the request was sent (logins is
// the value loginsDone returned then): concurrent requests hitting an expired session trigger a single login.
// Once the server rejected the credentials, it returns that rejection without any request (the credentials
// never change, retrying them would only bring the server ban of the client IP closer): the goroutines that
// waited for the rejected attempt get its outcome, and so do the later requests until Login succeeds. The
// wait for the login of another goroutine ends with ctx. The session the login replaces is dead after the bare
// "Forbidden" of a missing session: it is not ended. It may be alive after another 403 taken for a missing session
// (the error page of a reverse proxy, which may hide an AccessDenied error of the server): endReplaced (the 403
// was not the bare "Forbidden") ends it then, as Login does.
func (c *Client) renewLogin(ctx context.Context, logins uint64, endReplaced bool) (err error) {
	if err = c.loginLock.acquire(ctx); err != nil {
		err = fmt.Errorf("login not sent: %w", err)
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
	return c.loginLocked(ctx, endReplaced)
}

// loginsDone returns the number of successful logins so far.
func (c *Client) loginsDone() uint64 {
	return c.loginCount.Load()
}

// loginLocked performs the login, loginLock must be held. It records a rejection of the credentials
// (ErrCredentialsRejected: a confirmed 401, whatever its body, or the "Fails." answer of qBittorrent ≤ 5.1) in
// loginRejection and clears it on success; the other errors (network, context, unexpected answers, an unconfirmed
// 401) are not recorded. With BasicAuth, a rejection also closes basicSession, a success opens it
// (openBasicSession, see basicAuthAttempt). A login is never redirected (redirectPolicy): the answer always comes from the URL the
// credentials were sent to, and it is sent without the session cookies (requestSend). Once it succeeded, the
// client takes over the session it opened (adoptLoginSession), ending the session it replaced when endReplaced.
//
// The request carries no Origin (nor Referer) header: the CSRF protection of every v5 server accepts a request
// with neither, while an Origin must match the Host header the server receives, which a reverse proxy may
// rewrite (e.g. nginx proxy_set_header Host $proxy_host): the server would answer 401 to valid credentials.
func (c *Client) loginLocked(ctx context.Context, endReplaced bool) (err error) {
	// Build request
	req, err := c.requestBuild(ctx, "POST", authenticationAPIName, "login", map[string]string{
		"username": c.auth.user,
		"password": c.auth.password(),
	}, nil)
	if err != nil {
		err = fmt.Errorf("building request failed: %w", err)
		return
	}
	// the cookies of the login (lastLogin, read by adoptLoginSession) never outlive it: they hold the session ID
	// and the cookies of a reverse proxy, which a Client printed by value would show
	defer func() { c.lastLogin = loginCookies{} }()
	// execute auth request (a confirmed 401 is ErrCredentialsRejected, see requestAttempt): its error names the
	// API method, it is returned as is (the automatic login wraps it in the error of the request needing it)
	var output string
	if err = c.requestExecute(req, &output, false); err != nil {
		if errors.Is(err, ErrCredentialsRejected) {
			c.loginRejection = err
			c.basicSession.Store(false)
		}
		return
	}
	switch output {
	case "", expectedSuccessResponse:
	case loginFailureResponse:
		err = fmt.Errorf("%s: %w (the server answered %q)", apiMethod(req.URL), ErrCredentialsRejected, output)
		c.loginRejection = err
		c.basicSession.Store(false)
		return
	default:
		err = fmt.Errorf("%s: unexpected server response %q", apiMethod(req.URL), output)
		return
	}
	c.loginRejection = nil
	if c.auth.mode == authModeBasic {
		c.openBasicSession()
	}
	c.loginCount.Add(1)
	c.adoptLoginSession(ctx, endReplaced)
	return
}

// adoptLoginSession takes over the session a successful login opened (loginLock held), from the cookies of the
// login (lastLogin). It learns the name of its cookie when the server names it otherwise than isSessionCookie
// expects (the WebAPI\SessionCookieName setting of qBittorrent ≤ 5.1): a cookie the login created (the jar did not
// hold it), its value shaped like a session ID (isSessionID), so that a cookie a reverse proxy sets on an answer
// never becomes a session cookie (left out of the requests sent without session). When endReplaced, it ends the
// session the login replaced (a session cookie of the jar the login set to another value): the server keeps a
// session until the WebUI session timeout, and qBittorrent ≥ 5.3 drops the least recently used one beyond 15.
func (c *Client) adoptLoginSession(ctx context.Context, endReplaced bool) {
	login := c.lastLogin
	c.lastLogin = loginCookies{}
	for _, cookie := range login.set {
		oldValue, held := login.held[cookie.Name]
		if !held && isSessionID(cookie.Value) && !c.isSessionCookie(cookie.Name) {
			c.sessionCookieLock.Lock()
			c.sessionCookieNames[cookie.Name] = true
			c.sessionCookieLock.Unlock()
		}
		if endReplaced && held && oldValue != cookie.Value && c.isSessionCookie(cookie.Name) {
			c.endSession(ctx, cookie.Name, oldValue)
		}
	}
}

// endSession sends a best-effort auth/logout of the session whose cookie is name=value, a session the client no
// longer uses (its outcome is ignored, ctx bounds it). It goes through the client of the logins, without
// credentials, with that cookie and the other cookies of the jar but the session ones: never redirected, and the
// cookies of its answer (the server expires the session cookie) are not stored, the jar holding the new session.
// The jar no longer stores that cookie (see sessionJar): a late answer setting it again would replace the new one.
func (c *Client) endSession(ctx context.Context, name, value string) {
	c.endedSessions.add(name, value)
	req, err := c.requestBuild(ctx, "POST", authenticationAPIName, "logout", nil, nil)
	if err != nil {
		return
	}
	c.addJarCookies(req)
	req.AddCookie(&http.Cookie{Name: name, Value: value})
	if response, err := c.loginClient.Do(req); err == nil {
		drainAndClose(response.Body)
	}
}

// Logout ends the cookie session of the client on the server (auth/logout).
//   - PasswordAuth: recommended before exiting to leave a clean server state. A later request logs in again.
//   - BasicAuth, NoAuth: ends the session the server opened for the client; a later request opens a new one.
//     BasicAuth sends the credentials with Logout too: without a session the server checks them (opening a
//     session, ended at once), and changed credentials fail with ErrCredentialsRejected (one failed attempt).
//   - APIKeyAuth: returns ErrNoLoginSession (an API key session has no end: delete or rotate the key instead).
//
// Logout without a session succeeds (nothing to end: a client that sent no request yet, an expired session, a
// second Logout): the server answers it with the 403 of a missing session, which Logout does not return (nor a
// 403 whose body is not text/plain, the error page of a reverse proxy hiding it, taken for a missing session as
// by PasswordAuth).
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
	if err = c.requestExecute(req, nil, false); err != nil && !errors.As(err, new(missingSessionError)) {
		err = fmt.Errorf("executing request failed: %w", err)
		return
	}
	err = nil
	// BasicAuth: the next request opens a new session, checking the credentials (see basicAuthAttempt)
	c.basicSession.Store(false)
	return
}
