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
	if err = c.requestAttempt(request, output, autoAuth); err != nil {
		err = fmt.Errorf("%s: %w", apiMethod(request.URL), err)
	}
	return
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
		if !autoLogin || !isMissingSessionResponse(response, forbidden) {
			err = forbidden
			return
		}
		// try to login (unless another goroutine did it since this request was sent)
		drainAndClose(response.Body) // don't leave it hanging, early close
		bodyOpen = false
		if err = c.renewLogin(request.Context(), loginsBefore); err != nil {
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
		// a refused login (qBittorrent ≥ 5.2), or the Basic credentials refused by the server (any request): an
		// answer of qBittorrent, always text/plain. Another 401 (the page of a reverse proxy requiring its own
		// authentication) says nothing of the credentials of the client: a plain HTTPError
		err = newHTTPError(response)
		if (c.auth.mode == authModeBasic || isLoginRequest(request.URL)) && isTextPlainResponse(response) {
			err = fmt.Errorf("%w: %w", ErrCredentialsRejected, err)
		}
		return
	default:
		err = newHTTPError(response)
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
// A login (loginLock held) is sent without the session cookies of the jar (see isSessionCookie): the server
// accepts the login of a valid session without checking the credentials (every v5 version), so Login could not
// detect credentials the server no longer accepts. The other cookies of the jar are sent (e.g. the access
// cookie a reverse proxy requires). The cookies the server sets in its answer are stored in the jar, as the
// http.Client does, and the names of the ones the login created are session cookies from then on.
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
	jarCookies := c.client.Jar.Cookies(attempt.URL)
	held := make(map[string]bool, len(jarCookies))
	for _, cookie := range jarCookies {
		held[cookie.Name] = true
		if !c.isSessionCookie(cookie.Name) {
			attempt.AddCookie(cookie)
		}
	}
	if response, err = c.loginClient.Do(attempt); err != nil {
		return
	}
	if cookies := response.Cookies(); len(cookies) > 0 {
		c.client.Jar.SetCookies(attempt.URL, cookies)
		for _, cookie := range cookies {
			if !held[cookie.Name] {
				c.sessionCookieNames[cookie.Name] = true
			}
		}
	}
	return
}

// Default names of the session cookie of the server: "SID" for qBittorrent ≤ 5.1 (its WebAPI\SessionCookieName
// setting may name it otherwise), "QBT_SID_<WebUI port>" since 5.2.
const (
	sessionCookieName       = "SID"
	sessionCookieNamePrefix = "QBT_SID_"
)

// isSessionCookie reports whether a cookie of the jar is a session cookie of the server, left out of the
// logins: a default name, or the name of a cookie an earlier login created (loginLock held).
func (c *Client) isSessionCookie(name string) bool {
	return name == sessionCookieName || strings.HasPrefix(name, sessionCookieNamePrefix) || c.sessionCookieNames[name]
}

func (c *Client) requestExtract(response *http.Response, output any) (err error) {
	// Given the response body media type (parameters such as the charset ignored: the server sends UTF-8)
	mediaType, _, mediaTypeErr := mime.ParseMediaType(response.Header.Get(contentTypeHeader))
	// A web page is never an answer of the API (only the streamed downloads, not extracted, can be one): a
	// reverse proxy login page, an SSO portal or the WebUI of a wrong path would make the call succeed silently
	if mediaTypeErr == nil && mediaType == contentTypeHeaderHTML {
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
		err = foreignResponseError(response)
		return
	}
	switch mediaType {
	// text-plain
	case contentTypeHeaderTextPlain:
		// output must be a string pointer
		if reflect.Indirect(reflect.ValueOf(output)).Kind() != reflect.String {
			return InternalError(fmt.Sprintf("output should be a string pointer when %s is '%s' (currently: %v)",
				contentTypeHeader, contentTypeHeaderTextPlain, reflect.TypeOf(output)))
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

// foreignResponseError is the error of a successful response that is not an answer of the qBittorrent API (the
// server answers text/plain or application/json): it comes from something in between, not from a library bug.
func foreignResponseError(response *http.Response) (err error) {
	contentType := response.Header.Get(contentTypeHeader)
	request := "the request"
	if response.Request != nil {
		request = response.Request.URL.Path // not the whole URL: its query may carry a token
	}
	if mediaType, _, parseErr := mime.ParseMediaType(contentType); parseErr == nil && mediaType == contentTypeHeaderHTML {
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

// isTextPlainResponse reports whether a response is text/plain, as every error answer of qBittorrent.
func isTextPlainResponse(response *http.Response) bool {
	mediaType, _, err := mime.ParseMediaType(response.Header.Get(contentTypeHeader))
	return err == nil && mediaType == contentTypeHeaderTextPlain
}

// Error returns the status code, its text and the server message (e.g. "409 Conflict: Incorrect torrent name").
// The message is omitted when empty or when it only repeats the status text (qBittorrent sends the
// status text as body when it has nothing more specific to say).
func (he HTTPError) Error() string {
	statusText := http.StatusText(he.StatusCode)
	if he.Message == "" || strings.EqualFold(he.Message, statusText) {
		return fmt.Sprintf("%d %s", he.StatusCode, statusText)
	}
	return fmt.Sprintf("%d %s: %s", he.StatusCode, statusText, he.Message)
}

// InternalError is an error that should not happen: if you encounter one, please open a bug report !
type InternalError string

// Error returns the message prefixed with "internal error".
func (ie InternalError) Error() string {
	return fmt.Sprintf("internal error: %s", string(ie))
}
