package qbtapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"strings"
)

const (
	apiPrefix                      = "api/v2"
	authorizationHeader            = "Authorization"
	bearerAuthPrefix               = "Bearer "
	userAgentHeader                = "User-Agent"
	userAgentValue                 = "github.com/hekmon/go-qbittorrent-webapi/v2"
	contentTypeHeader              = "Content-Type"
	contentTypeHeaderFormURL       = "application/x-www-form-urlencoded"
	contentTypeHeaderTextPlain     = "text/plain"
	contentTypeHeaderTextPlainUTF8 = "text/plain; charset=UTF-8"
	contentTypeHeaderJSON          = "application/json"
	contentTypeHeaderHTML          = "text/html"
	contentTypeHeaderXHTML         = "application/xhtml+xml"
	expectedSuccessResponse        = "Ok."
	httpErrorMessageMaxSize        = 4096 // bytes of an error response body kept as HTTPError message
	bodyDrainMaxSize               = 4096 // bytes of a response body left unread that are read before closing it
)

func (c *Client) requestBuild(ctx context.Context, method, APIName, APIMethodName string, parameters map[string]string, body io.Reader) (request *http.Request, err error) {
	// build URL (the query of the endpoint is kept: the parameters sent in the query follow it)
	requestURL := *c.url
	requestURL.RawQuery = *c.endpointQuery
	requestURL.Path = path.Join(requestURL.Path, apiPrefix, APIName, APIMethodName)
	// prepare query parameters
	var (
		encodedParameters string
		bodyWasProvided   = body != nil
	)
	if parameters != nil {
		// regular url encoded values (including the JSON payloads of "json" and "cookies":
		// the server decodes form bodies normally, sending them raw would corrupt them)
		payloadValues := make(url.Values, len(parameters))
		for key, value := range parameters {
			payloadValues.Set(key, value)
		}
		encodedParameters = payloadValues.Encode()
		// set params as query or body depending on method
		switch strings.ToUpper(method) {
		case "GET":
			if body != nil {
				err = errors.New("cannot build request: body is not nil for GET request")
				return
			}
			requestURL.RawQuery = joinQuery(requestURL.RawQuery, encodedParameters)
		case "POST":
			if body == nil {
				// body is nil, pushing urlencoded parameters as body
				body = strings.NewReader(encodedParameters)
			} else {
				// we already have a body to send, set the parameters as query
				requestURL.RawQuery = joinQuery(requestURL.RawQuery, encodedParameters)
			}
		default:
			err = fmt.Errorf("cannot build request: unsupported method %s", method)
			return
		}
	}
	// build http request
	if request, err = http.NewRequestWithContext(ctx, method, requestURL.String(), body); err != nil {
		err = fmt.Errorf("creating HTTP request failed: %w", err)
		return
	}
	if c.userAgent != "" {
		request.Header.Set(userAgentHeader, c.userAgent)
	}
	if body != nil && !bodyWasProvided {
		// body was generated from parameters, adapt headers
		request.ContentLength = int64(len(encodedParameters))
		request.Header.Set(contentTypeHeader, contentTypeHeaderFormURL)
	}
	return
}

// requestExecute sends a request built by requestBuild and extracts its answer into output (see
// requestExtract). Every error it returns starts with the API method of the request ("torrents/add: 409
// Conflict"), never with its URL: the endpoint query may carry a token.
func (c *Client) requestExecute(request *http.Request, output any, autoAuth bool) (err error) {
	if c.auth.mode == authModeBasic && !isLoginRequest(request.URL) {
		err = c.basicAuthAttempt(request, output, autoAuth)
	} else {
		err = c.requestAttempt(request, output, autoAuth)
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", apiMethod(request.URL), err)
	}
	return
}

// basicAuthAttempt is requestAttempt for a request carrying the Basic credentials of BasicAuth (any request but a
// login): the server checks them when the request has no valid session (none yet, expired, ended), and counts a
// rejection towards the ban of the client IP. Once a rejection is confirmed (ErrCredentialsRejected), it is
// recorded in loginRejection, as a rejected login, and returned without sending anything until a Login succeeds.
// Unless the client holds a session the server opened for the credentials (basicSessionHeld), the requests are
// sent one at a time under loginLock, so that concurrent requests with rejected credentials are refused once: the
// first answer proving that the server accepted them (basicAuthAttemptLocked) opens the way to concurrent requests.
// Network and context errors are never kept.
func (c *Client) basicAuthAttempt(request *http.Request, output any, autoAuth bool) (err error) {
	if !c.basicSessionHeld(request.URL) {
		if err = c.loginLock.acquire(request.Context()); err != nil {
			err = fmt.Errorf("request not sent: %w", err)
			return
		}
		if !c.basicSessionHeld(request.URL) {
			err = c.basicAuthAttemptLocked(request, output, autoAuth)
			c.loginLock.release()
			return
		}
		c.loginLock.release() // the session was opened while waiting
	}
	openings := c.basicOpenings.Load()
	if err = c.requestAttempt(request, output, autoAuth); errors.Is(err, ErrCredentialsRejected) {
		// the session ended and the server refused the credentials: the next requests wait for the record
		if c.basicOpenings.Load() == openings {
			c.basicSession.Store(false)
		}
		if c.loginLock.acquire(request.Context()) == nil {
			// not after a Login or an answer accepting the credentials since the request was sent (the password
			// changed back): the rejection would be stale
			if c.basicOpenings.Load() == openings {
				c.basicSession.Store(false)
				c.loginRejection = fmt.Errorf("%s: %w", apiMethod(request.URL), err)
			}
			c.loginLock.release()
		}
	}
	return
}

// basicAuthAttemptLocked sends a request carrying the Basic credentials of BasicAuth (loginLock held), unless the
// server rejected them (loginRejection), and records the outcome (see basicAuthAttempt). Only an answer proving
// that the server accepted the credentials opens the session (openBasicSession): a success, or an error of the API
// itself (acceptedCredentialsError), which qBittorrent ≥ 5.2 answers only once the request has a session
// (WebApplication::processRequest: the Host header and CSRF checks answer 401, the Basic credentials a 401 or the
// 403 of a banned IP, before any API error). Not a 403 (a ban, a missing session, an AccessDenied error: the same
// status), a 5xx, a page or a network error: they come from something else than an accepting server. The
// answer to auth/logout opens nothing (its session is ended, Logout closes basicSession).
func (c *Client) basicAuthAttemptLocked(request *http.Request, output any, autoAuth bool) (err error) {
	if c.loginRejection != nil {
		err = fmt.Errorf("credentials rejected earlier, not sent again (call Login to retry): %w", c.loginRejection)
		return
	}
	err = c.requestAttempt(request, output, autoAuth)
	switch {
	case errors.Is(err, ErrCredentialsRejected):
		c.loginRejection = fmt.Errorf("%s: %w", apiMethod(request.URL), err)
	case isLogoutRequest(request.URL):
	case (err == nil || errors.As(err, new(acceptedCredentialsError))) && c.jarHoldsSessionCookie(request.URL):
		// the server sets the cookie of the session it opened for the credentials on every answer of that session
		// (qBittorrent ≥ 5.2), and the http.Client stored it in the jar before returning the answer: the requests
		// waiting for loginLock find it. An answer leaving no session cookie proves nothing: it comes from something
		// else (the text/plain "404 page not found" of a reverse proxy written in Go while the server restarts, a
		// text of a proxy answering an endpoint whose result is a text), or the session cookie does not reach the
		// jar (a reverse proxy removing it): the requests stay one at a time, each one opening a session. The jar
		// may already hold the cookie of an ended session (a jar given with WithHTTPClient, a Logout answered by a
		// reverse proxy page): such an answer then opens the session too, a residual the BasicAuth godoc documents
		c.openBasicSession()
	}
	return
}

// openBasicSession records that the client holds a session the server opened for the Basic credentials (an
// accepting answer, a successful Login), counted by basicOpenings.
func (c *Client) openBasicSession() {
	c.basicOpenings.Add(1)
	c.basicSession.Store(true)
}

// basicSessionHeld reports whether the BasicAuth requests to requestURL may be sent concurrently: the server
// accepted the credentials (basicSession) and the jar still holds the cookie of the session it opened for them.
// The server sets the expiry of that cookie no later than the end of the session (the cookie expires the WebUI
// session timeout after its last refresh, the session that timeout after its last request), so the jar holds no
// cookie once the session expired (with the clocks of the client and the server agreeing): the next request opens
// a new session alone, checking the credentials once.
func (c *Client) basicSessionHeld(requestURL *url.URL) bool {
	return c.basicSession.Load() && c.jarHoldsSessionCookie(requestURL)
}

// jarHoldsSessionCookie reports whether the jar holds a session cookie (isSessionCookie) for requestURL (the jar
// drops the expired cookies).
func (c *Client) jarHoldsSessionCookie(requestURL *url.URL) bool {
	for _, cookie := range c.client.Jar.Cookies(requestURL) {
		if c.isSessionCookie(cookie.Name) {
			return true
		}
	}
	return false
}

// apiMethod returns the API method ("scope/action", e.g. "torrents/add") of a request URL built by
// requestBuild: the last two segments of its path.
func apiMethod(requestURL *url.URL) string {
	return path.Join(path.Base(path.Dir(requestURL.Path)), path.Base(requestURL.Path))
}

// isLoginRequest reports whether a request URL is the one of auth/login.
func isLoginRequest(requestURL *url.URL) bool {
	return strings.HasSuffix(requestURL.Path, "/"+path.Join(apiPrefix, authenticationAPIName, "login"))
}

// isLogoutRequest reports whether a request URL is the one of auth/logout.
func isLogoutRequest(requestURL *url.URL) bool {
	return strings.HasSuffix(requestURL.Path, "/"+path.Join(apiPrefix, authenticationAPIName, "logout"))
}

// requestAttempt is requestExecute without the API method prefix of the errors (the retry after an automatic
// login calls it again).
func (c *Client) requestAttempt(request *http.Request, output any, autoAuth bool) (err error) {
	// only the cookie session of PasswordAuth can be renewed by a login
	autoLogin := autoAuth && c.auth.mode == authModePassword
	var loginsBefore uint64
	if autoLogin {
		loginsBefore = c.loginsDone()
	}
	// execute request
	response, err := c.requestSend(request)
	if err != nil {
		// the URL of a transport error (or of a refused redirect, its Location) may carry the endpoint query
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			urlErr.URL = redactedURL(urlErr.URL)
		}
		err = fmt.Errorf("executing HTTP request failed: %w", err)
		return
	}
	// a *io.ReadCloser output takes the body over (streamed download): the caller closes it
	stream, isStream := output.(*io.ReadCloser)
	bodyOpen := true
	defer func() {
		if bodyOpen {
			drainAndClose(response.Body)
		}
	}()
	switch response.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		// proceed (202 is used by qBittorrent ≥ 5.2, WebAPI 2.14.0, for asynchronous operations, e.g. adding a torrent by URL)
	case http.StatusNoContent:
		// success with no body to extract
		if isStream {
			*stream = http.NoBody
		}
		return nil
	case http.StatusForbidden:
		// only a missing (or expired) session is fixed by a login: any other 403 (e.g. "Cannot write to
		// directory", a banned IP) is returned as is, without opening a session nor replaying the request
		forbidden := newHTTPError(response)
		if !isMissingSessionResponse(response, forbidden) {
			err = forbidden
			return
		}
		if !autoLogin {
			err = missingSessionError{forbidden} // Logout tells it from the other 403
			return
		}
		// try to login (unless another goroutine did it since this request was sent)
		drainAndClose(response.Body) // don't leave it hanging, early close
		bodyOpen = false
		// the session of the request may be alive behind the error page of a reverse proxy: ended once replaced
		if err = c.renewLogin(request.Context(), loginsBefore, !forbidden.isMissingSession()); err != nil {
			err = fmt.Errorf("auto login failed: %w", err)
			return
		}
		// reset payload reader & reissue request now that we are authenticated
		if request.GetBody != nil {
			if request.Body, err = request.GetBody(); err != nil {
				err = fmt.Errorf("resetting request body after auto-login failed: %w", err)
				return
			}
		}
		return c.requestAttempt(request, output, false)
	case http.StatusUnauthorized:
		// a refused login (qBittorrent ≥ 5.2), or the Basic credentials refused by the server (any request). A 401
		// is only a rejection once credentialsRefused confirms it, whatever its body (a reverse proxy replacing the
		// error pages hides the text/plain 401 of qBittorrent): another 401 (the Host header validation or the CSRF
		// protection of the server, a reverse proxy requiring its own authentication) says nothing of the
		// credentials of the client, a plain HTTPError
		err = newHTTPError(response)
		if c.auth.mode == authModeBasic || isLoginRequest(request.URL) {
			drainAndClose(response.Body) // the connection goes back to the pool before the confirmation request
			bodyOpen = false
			if c.credentialsRefused(request.Context()) {
				err = fmt.Errorf("%w: %w", ErrCredentialsRejected, err)
			}
		}
		return
	default:
		httpErr := newHTTPError(response)
		err = httpErr
		if isTextPlainResponse(response) && acceptedCredentialsStatuses[response.StatusCode] {
			err = acceptedCredentialsError{httpErr} // see basicAuthAttemptLocked
		}
		return
	}
	// handle body
	if isStream {
		*stream = response.Body
		bodyOpen = false // handed over
		return
	}
	return c.requestExtract(response, output)
}

// drainAndClose closes a response body after reading what is left of it (up to bodyDrainMaxSize bytes): the Go
// HTTP client of older Go versions (go.mod allows Go 1.24) closes the connection of a body closed before its
// end instead of reusing it, e.g. the end of a chunked body after json.Decoder, or a body nobody reads.
func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, bodyDrainMaxSize))
	_ = body.Close()
}

// joinQuery returns the query of a request: the one of the endpoint followed by the encoded parameters.
func joinQuery(endpointQuery, encodedParameters string) (query string) {
	switch {
	case endpointQuery == "":
		query = encodedParameters
	case encodedParameters == "":
		query = endpointQuery
	default:
		query = endpointQuery + "&" + encodedParameters
	}
	return
}

// requestSend sends one attempt of a request: a clone carrying the credentials of the auth mode (the
// http.Client adds the cookies of the jar to the request it is given, a retry must not carry the old ones).
//
// A login (loginLock held) is sent without the session cookies of the jar (see addJarCookies): the server
// accepts the login of a valid session without checking the credentials (every v5 version), so Login could not
// detect credentials the server no longer accepts. The cookies the server sets in its answer are stored in the
// jar, as the http.Client does, and recorded with the cookies the jar held (lastLogin) for loginLocked, which
// takes over the session once the login succeeded (adoptLoginSession).
func (c *Client) requestSend(request *http.Request) (response *http.Response, err error) {
	attempt := request.Clone(request.Context())
	switch c.auth.mode {
	case authModeAPIKey:
		attempt.Header.Set(authorizationHeader, bearerAuthPrefix+c.currentAPIKey())
	case authModeBasic:
		attempt.SetBasicAuth(c.auth.user, c.auth.password())
	}
	if !isLoginRequest(attempt.URL) {
		return c.client.Do(attempt)
	}
	c.lastLogin = loginCookies{held: c.addJarCookies(attempt)}
	if response, err = c.loginClient.Do(attempt); err != nil {
		return
	}
	if c.lastLogin.set = response.Cookies(); len(c.lastLogin.set) > 0 {
		c.client.Jar.SetCookies(attempt.URL, c.lastLogin.set)
	}
	return
}

// loginCookies are the cookies of a login: the value of each cookie of the jar when it was sent (the session ones
// included) and the cookies its answer set.
type loginCookies struct {
	held map[string]string
	set  []*http.Cookie
}

// addJarCookies adds to a request sent through the client of the logins (no jar) the cookies of the jar but the
// session ones (see isSessionCookie): the other cookies, e.g. the access cookie a reverse proxy requires, are sent
// with every request. It returns the value of every cookie of the jar by name (the most specific path first).
func (c *Client) addJarCookies(request *http.Request) (held map[string]string) {
	jarCookies := c.client.Jar.Cookies(request.URL)
	held = make(map[string]string, len(jarCookies))
	for _, cookie := range jarCookies {
		if _, found := held[cookie.Name]; !found {
			held[cookie.Name] = cookie.Value
		}
		if !c.isSessionCookie(cookie.Name) {
			request.AddCookie(cookie)
		}
	}
	return
}

// credentialsRefused confirms that the 401 answered to credentials (a login, or the Basic credentials of a
// request) refuses them. qBittorrent answers the same 401 to a request failing its Host header validation or its
// CSRF protection (every v5 version: the only 401 of qBittorrent ≤ 5.1, which answers wrong credentials
// "Fails."), and so do reverse proxies requiring their own authentication. It sends a request without credentials
// nor session cookie (app/webapiVersion, with the other cookies of the jar, through the client of the logins: never
// redirected, the cookies of its answer not stored): a server that checked the credentials answers it with the
// 403 of a missing session, as requestAttempt classifies it (isMissingSessionResponse: the bare "Forbidden" of
// qBittorrent, or the error page of a reverse proxy replacing it), while the cause of any other 401 answers it
// again (a proxy requiring its own authentication its 401). This request never counts towards the server ban of
// the client IP (only a login and Basic credentials do). Its failure (network, context) leaves the 401
// unconfirmed.
func (c *Client) credentialsRefused(ctx context.Context) (refused bool) {
	probe, err := c.requestBuild(ctx, "GET", applicationAPIName, "webapiVersion", nil, nil)
	if err != nil {
		return
	}
	c.addJarCookies(probe)
	response, err := c.loginClient.Do(probe)
	if err != nil {
		return
	}
	defer drainAndClose(response.Body)
	refused = response.StatusCode == http.StatusForbidden && isMissingSessionResponse(response, newHTTPError(response))
	return
}

// Default names of the session cookie of the server: "SID" for qBittorrent ≤ 5.1 (its WebAPI\SessionCookieName
// setting may name it otherwise), "QBT_SID_<WebUI port>" since 5.2.
const (
	sessionCookieName       = "SID"
	sessionCookieNamePrefix = "QBT_SID_"
)

// isSessionCookie reports whether a cookie of the jar is a session cookie of the server, left out of the
// requests sent without session (logins, credentialsRefused): a default name, or the name of a cookie a successful
// login created (see adoptLoginSession).
func (c *Client) isSessionCookie(name string) bool {
	if name == sessionCookieName || strings.HasPrefix(name, sessionCookieNamePrefix) {
		return true
	}
	c.sessionCookieLock.Lock()
	defer c.sessionCookieLock.Unlock()
	return c.sessionCookieNames[name]
}

// sessionIDLength is the length of a session ID of qBittorrent: 24 random bytes in standard base64
// (WebApplication::generateSid, every v5 version).
const sessionIDLength = 32

// isSessionID reports whether a cookie value is shaped like a session ID of qBittorrent (see sessionIDLength).
func isSessionID(value string) bool {
	return len(value) == sessionIDLength && !strings.ContainsFunc(value, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/')
	})
}

func (c *Client) requestExtract(response *http.Response, output any) (err error) {
	// Given the response body media type (parameters such as the charset ignored: the server sends UTF-8)
	mediaType, _, mediaTypeErr := mime.ParseMediaType(response.Header.Get(contentTypeHeader))
	// A web page is never an answer of the API (only the streamed downloads, not extracted, can be one), nor a
	// body without a valid Content-Type (the server always sends one with a body): a reverse proxy login page,
	// an SSO portal or the WebUI of a wrong path would make the call succeed silently
	if mediaTypeErr != nil || isWebPage(mediaType) {
		if read, _ := io.CopyN(io.Discard, response.Body, 1); read > 0 {
			err = foreignResponseError(response)
			return
		}
	}
	// Pre checks
	if output == nil {
		// caller does not care about body
		return
	}
	if reflect.TypeOf(output).Kind() != reflect.Pointer {
		return InternalError(fmt.Sprintf("output must be a pointer (currently: %v)",
			reflect.TypeOf(output)))
	}
	// Raw body requested: return it as is whatever its content type
	if rawOutput, isRaw := output.(*[]byte); isRaw {
		if *rawOutput, err = io.ReadAll(response.Body); err != nil {
			err = fmt.Errorf("reading response body failed: %w", err)
		}
		return
	}
	if mediaTypeErr != nil {
		// an empty body (a non-empty one was refused above); mime.ParseMediaType returns the media type of a
		// Content-Type whose parameters are invalid with ErrInvalidMediaParameter: not left to the switch
		err = foreignResponseError(response)
		return
	}
	switch mediaType {
	// text-plain
	case contentTypeHeaderTextPlain:
		// only a string output takes it: the server answers a typed result (struct, slice, number) in JSON, a
		// text/plain answer to it comes from something in between (or a wrong endpoint), not from a library bug
		if reflect.Indirect(reflect.ValueOf(output)).Kind() != reflect.String {
			err = foreignResponseError(response)
			return
		}
		// extract it
		var bodyData []byte
		if bodyData, err = io.ReadAll(response.Body); err != nil {
			err = fmt.Errorf("reading response body failed: %w", err)
			return
		}
		*output.(*string) = string(bodyData)
	// application/json
	case contentTypeHeaderJSON:
		if err = json.NewDecoder(response.Body).Decode(output); err != nil {
			err = fmt.Errorf("decoding response body as JSON failed: %w", err)
			return
		}
	default:
		err = foreignResponseError(response)
	}
	return
}

// isWebPage reports whether a media type is the one of a web page (HTML or XHTML).
func isWebPage(mediaType string) bool {
	return mediaType == contentTypeHeaderHTML || mediaType == contentTypeHeaderXHTML
}

// foreignResponseError is the error of a successful response that is not an answer of the qBittorrent API (the
// server answers text/plain or application/json): it comes from something in between, not from a library bug.
func foreignResponseError(response *http.Response) (err error) {
	contentType := response.Header.Get(contentTypeHeader)
	request := "the request"
	if response.Request != nil {
		request = response.Request.URL.Path // not the whole URL: its query may carry a token
	}
	if mediaType, _, parseErr := mime.ParseMediaType(contentType); parseErr == nil && isWebPage(mediaType) {
		err = fmt.Errorf("the answer to %s is a web page (%s %q), not a qBittorrent API response: the endpoint likely points to a reverse proxy login page, an SSO portal or a wrong path",
			request, contentTypeHeader, contentType)
		return
	}
	err = fmt.Errorf("the answer to %s has an unexpected %s %q, not a qBittorrent API response: check the endpoint (reverse proxy, path)",
		request, contentTypeHeader, contentType)
	return
}

// HTTPError is returned when the server answers with an unexpected HTTP status code.
// Use errors.As() with a HTTPError value to inspect it.
//
// Message is the error message of the server, translated in the language of the server (its Locale
// preference; a few messages of qBittorrent ≤ 5.1 are English only): match StatusCode, not Message. An answer
// without a message carries the English status text ("Not Found", "Forbidden", "Bad Request"), never
// translated; qBittorrent ≤ 5.1 answers that way to a missing parameter too.
//
// A 404 has two meanings: an unknown object (torrent hash, search job, task, ...) or an endpoint the server
// does not have (a method needing a newer qBittorrent, see the "Supported servers" constants). qBittorrent ≤
// 5.1 answers both with the bare status text (Message "Not Found"): compare the server version with the
// minimum version of the method instead. qBittorrent ≥ 5.2 answers a missing endpoint with "Endpoint does
// not exist", translated in the language of the server.
type HTTPError struct {
	StatusCode int    // HTTP status code returned by the server
	Message    string // Body returned by the server (trimmed, possibly empty), e.g. "Incorrect torrent name" (translated, see above)
}

// isHTTPStatus reports whether err wraps a HTTPError with the given status code.
func isHTTPStatus(err error, statusCode int) bool {
	var httpErr HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == statusCode
}

// newHTTPError builds a HTTPError from a response, reading (a bounded part of) its body as the message.
// A body that cannot be read only results in an empty message: the status code is what matters.
func newHTTPError(response *http.Response) (he HTTPError) {
	he.StatusCode = response.StatusCode
	if body, err := io.ReadAll(io.LimitReader(response.Body, httpErrorMessageMaxSize)); err == nil {
		he.Message = strings.TrimSpace(string(body))
	}
	return
}

// isMissingSession reports whether the error is the 403 the server answers to a request without a valid
// session (a missing or expired cookie): its body is the bare status text "Forbidden" (WebApplication throws
// ForbiddenHTTPError() without message, every qBittorrent v5 version). The other 403 of the server carry a
// message: an AccessDenied API error (e.g. "Cannot write to directory") or a banned client IP.
func (he HTTPError) isMissingSession() bool {
	return he.StatusCode == http.StatusForbidden && he.Message == http.StatusText(http.StatusForbidden)
}

// isMissingSessionResponse reports whether a 403 response (forbidden, its HTTPError) is fixed by a login: the
// bare "Forbidden" of a missing session (HTTPError.isMissingSession), or a body that does not come from
// qBittorrent, which sends every error as text/plain: a reverse proxy replacing the error pages (nginx
// error_page, a WAF) hides the server message. The other text/plain 403 (an AccessDenied API error such as
// "Cannot write to directory", a banned client IP) are not.
func isMissingSessionResponse(response *http.Response, forbidden HTTPError) bool {
	return forbidden.isMissingSession() || !isTextPlainResponse(response)
}

// missingSessionError is the 403 of a missing session (isMissingSessionResponse) answered to a request that does
// not log in automatically: the HTTPError of the server (same message, found by errors.As), marked for Logout.
type missingSessionError struct {
	HTTPError
}

func (mse missingSessionError) Unwrap() error {
	return mse.HTTPError
}

// acceptedCredentialsStatuses are the statuses of the errors qBittorrent ≥ 5.2 answers (text/plain) only once the
// request has a session (WebApplication::processAPIRequest: an unknown endpoint or object, a method not allowed,
// the BadParams, Conflict, NotFound and BadData API errors), so after accepting its Basic credentials. Its HTTP
// layer answers a malformed request 400 without a Content-Type, never text/plain.
var acceptedCredentialsStatuses = map[int]bool{
	http.StatusBadRequest:           true,
	http.StatusNotFound:             true,
	http.StatusMethodNotAllowed:     true,
	http.StatusConflict:             true,
	http.StatusUnsupportedMediaType: true,
}

// acceptedCredentialsError is a text/plain error answer whose status is one of acceptedCredentialsStatuses: the
// HTTPError of the server (same message, found by errors.As), marked for basicAuthAttemptLocked.
type acceptedCredentialsError struct {
	HTTPError
}

func (ace acceptedCredentialsError) Unwrap() error {
	return ace.HTTPError
}

// isTextPlainResponse reports whether a response is text/plain, as every error answer of qBittorrent.
func isTextPlainResponse(response *http.Response) bool {
	mediaType, _, err := mime.ParseMediaType(response.Header.Get(contentTypeHeader))
	return err == nil && mediaType == contentTypeHeaderTextPlain
}

// Error returns the status code, its text and the server message (e.g. "409 Conflict: Incorrect torrent name").
// The message is omitted when empty or when it only repeats the status, with or without its code (qBittorrent
// sends the status text as body when it has nothing more specific to say, some proxies "401 Unauthorized").
func (he HTTPError) Error() string {
	status := fmt.Sprintf("%d %s", he.StatusCode, http.StatusText(he.StatusCode))
	if he.Message == "" || strings.EqualFold(he.Message, http.StatusText(he.StatusCode)) || strings.EqualFold(he.Message, status) {
		return status
	}
	return fmt.Sprintf("%s: %s", status, he.Message)
}

// InternalError is an error that should not happen: if you encounter one, please open a bug report !
type InternalError string

// Error returns the message prefixed with "internal error".
func (ie InternalError) Error() string {
	return fmt.Sprintf("internal error: %s", string(ie))
}
