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
	originHeader                   = "Origin"
	authorizationHeader            = "Authorization"
	bearerAuthPrefix               = "Bearer "
	userAgentHeader                = "User-Agent"
	userAgentValue                 = "github.com/hekmon/go-qbittorrent-webapi/v2"
	contentTypeHeader              = "Content-Type"
	contentTypeHeaderFormURL       = "application/x-www-form-urlencoded"
	contentTypeHeaderTextPlain     = "text/plain"
	contentTypeHeaderTextPlainUTF8 = "text/plain; charset=UTF-8"
	contentTypeHeaderJSON          = "application/json"
	expectedSuccessResponse        = "Ok."
	httpErrorMessageMaxSize        = 4096 // bytes of an error response body kept as HTTPError message
)

func (c *Client) requestBuild(ctx context.Context, method, APIName, APIMethodName string, parameters map[string]string, body io.Reader) (request *http.Request, err error) {
	// build URL
	requestURL := *c.url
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
			requestURL.RawQuery = encodedParameters
		case "POST":
			if body == nil {
				// body is nil, pushing urlencoded parameters as body
				body = strings.NewReader(encodedParameters)
			} else {
				// we already have a body to send, set the parameters as query
				requestURL.RawQuery = encodedParameters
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

func (c *Client) requestExecute(request *http.Request, output any, autoAuth bool) (err error) {
	// only the cookie session of PasswordAuth can be renewed by a login
	autoLogin := autoAuth && c.auth.mode == authModePassword
	var loginsBefore uint64
	if autoLogin {
		loginsBefore = c.loginsDone()
	}
	// execute request
	response, err := c.requestSend(request)
	if err != nil {
		err = fmt.Errorf("executing HTTP request failed: %w", err)
		return
	}
	// a *io.ReadCloser output takes the body over (streamed download): the caller closes it
	stream, isStream := output.(*io.ReadCloser)
	bodyHandedOver := false
	defer func() {
		if !bodyHandedOver {
			response.Body.Close()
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
		if !autoLogin || !forbidden.isMissingSession() {
			err = forbidden
			return
		}
		// try to login (unless another goroutine did it since this request was sent)
		response.Body.Close() // don't leave it hanging, early close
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
		return c.requestExecute(request, output, false)
	default:
		err = newHTTPError(response)
		return
	}
	// handle body
	if isStream {
		*stream = response.Body
		bodyHandedOver = true
		return
	}
	return c.requestExtract(response, output)
}

// requestSend sends one attempt of a request: a clone carrying the credentials of the auth mode (the
// http.Client adds the cookies of the jar to the request it is given, a retry must not carry the old ones).
func (c *Client) requestSend(request *http.Request) (response *http.Response, err error) {
	attempt := request.Clone(request.Context())
	switch c.auth.mode {
	case authModeAPIKey:
		attempt.Header.Set(authorizationHeader, bearerAuthPrefix+c.currentAPIKey())
	case authModeBasic:
		attempt.SetBasicAuth(c.auth.user, c.auth.password)
	}
	return c.client.Do(attempt)
}

func (c *Client) requestExtract(response *http.Response, output any) (err error) {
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
	// Given the response body media type (parameters such as the charset ignored: the server sends UTF-8)
	mediaType, _, err := mime.ParseMediaType(response.Header.Get(contentTypeHeader))
	if err != nil {
		return InternalError(fmt.Sprintf("%s value '%s' can not be parsed: %v",
			contentTypeHeader, response.Header.Get(contentTypeHeader), err))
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
		return InternalError(fmt.Sprintf("%s value '%s' is not supported",
			contentTypeHeader, response.Header.Get(contentTypeHeader)))
	}
	return
}

// HTTPError is returned when the server answers with an unexpected HTTP status code.
// Use errors.As() with a HTTPError value to inspect it.
type HTTPError struct {
	StatusCode int    // HTTP status code returned by the server
	Message    string // Body returned by the server (trimmed, possibly empty), e.g. "Missing required parameters: url"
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
