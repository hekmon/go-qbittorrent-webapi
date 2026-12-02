package qbtapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-cleanhttp"
)

// exerciseClient proves a client is authenticated: a full read (version, preferences, main data, torrent
// list, log) and a mutating call verified by a read-back (a tag created then deleted).
func exerciseClient(t *testing.T, ctx context.Context, client *Client, tag string) {
	t.Helper()
	if version, err := client.GetApplicationVersion(ctx); err != nil || version == "" {
		t.Fatalf("GetApplicationVersion: %q (%v)", version, err)
	}
	if prefs, err := client.GetApplicationPreferences(ctx); err != nil || prefs.WebUIPort == nil {
		t.Fatalf("GetApplicationPreferences: %v", err)
	}
	if data, err := client.GetMainDataDelta(ctx, 0); err != nil || !data.FullUpdate {
		t.Fatalf("GetMainDataDelta: full_update=%v (%v)", data.FullUpdate, err)
	}
	if _, err := client.GetTorrentList(ctx, nil); err != nil {
		t.Fatalf("GetTorrentList: %v", err)
	}
	if _, err := client.GetLog(ctx, nil); err != nil {
		t.Fatalf("GetLog: %v", err)
	}
	if err := client.CreateTags(ctx, []string{tag}); err != nil {
		t.Fatalf("CreateTags: %v", err)
	}
	if tags, err := client.GetTags(ctx); err != nil || !slices.Contains(tags, tag) {
		t.Fatalf("created tag %q not listed: %v (%v)", tag, tags, err)
	}
	if err := client.DeleteTags(ctx, []string{tag}); err != nil {
		t.Fatalf("DeleteTags: %v", err)
	}
	if tags, err := client.GetTags(ctx); err != nil || slices.Contains(tags, tag) {
		t.Fatalf("deleted tag %q still listed: %v (%v)", tag, tags, err)
	}
}

// logMessagesSince returns the main log messages newer than the message lastID (-1: all of them) and the
// ID of the last message.
func logMessagesSince(t *testing.T, ctx context.Context, client *Client, lastID int) (messages []string, newLastID int) {
	t.Helper()
	entries, err := client.GetLog(ctx, &LogFilters{LastKnownID: Int(lastID)})
	if err != nil {
		t.Fatalf("GetLog: %v", err)
	}
	newLastID = lastID
	for _, entry := range entries {
		messages = append(messages, entry.Message)
		newLastID = max(newLastID, entry.ID)
	}
	return
}

func countContaining(messages []string, substring string) (count int) {
	for _, message := range messages {
		if strings.Contains(message, substring) {
			count++
		}
	}
	return
}

// resetFailedLogins clears the failed login counter of the test client IP: a successful credentials check
// (a fresh client without session) resets it on every v5 server.
func resetFailedLogins(t *testing.T, ctx context.Context, user, pass string) {
	t.Helper()
	if err := newTestClientWithAuth(t, PasswordAuth(user, pass)).Login(ctx); err != nil {
		t.Fatalf("Login (failed attempts reset): %v", err)
	}
}

func TestAuthenticationDomain(t *testing.T) {
	c := newTestClient(t)
	ctx := context.Background()
	user, pass := os.Getenv("QBT_USER"), os.Getenv("QBT_PASS")
	usingAPIKey := c.auth.mode == authModeAPIKey
	atLeast52 := serverVersionAtLeast(t, c, ctx, 5, 2)
	_, lastLogID := logMessagesSince(t, ctx, c, -1)
	const wrongKey = "qbt_0123456789abcdefghijklmnopqr" // the server format, never generated

	// ── password auth ───────────────────────────────────────
	t.Run("password", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		client := newTestClientWithAuth(t, PasswordAuth(user, pass))
		// A6: Logout without a session (a client that sent no request yet) succeeds: the server answers it with
		// the 403 of a missing session
		if err := client.Logout(ctx); err != nil {
			t.Fatalf("Logout without a session: %v", err)
		}
		// explicit login, then the session is usable
		if err := client.Login(ctx); err != nil {
			t.Fatalf("Login: %v", err)
		}
		exerciseClient(t, ctx, client, "qbtapi-auth-password")
		// logout: the next request logs in again transparently
		if err := client.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		exerciseClient(t, ctx, client, "qbtapi-auth-password")
		// a POST with a form body as the first request after the session expired: the automatic login replays it
		// with its body, on a fresh connection (without keep-alive, nothing else could rewind the body)
		endpoint, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		fresh, err := New(endpoint, PasswordAuth(user, pass), WithHTTPClient(&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}))
		if err != nil {
			t.Fatalf("New (no keep-alive): %v", err)
		}
		if err = fresh.Login(ctx); err != nil {
			t.Fatalf("Login (no keep-alive): %v", err)
		}
		if err = fresh.Logout(ctx); err != nil { // the session is gone: the next request gets the 403 of a missing session
			t.Fatalf("Logout (no keep-alive): %v", err)
		}
		const replayedTag = "qbtapi-auth-post-replay"
		if err = fresh.CreateTags(ctx, []string{replayedTag}); err != nil {
			t.Fatalf("CreateTags as the first request after the session expired: %v", err)
		}
		if tags, err := c.GetTags(ctx); err != nil || !slices.Contains(tags, replayedTag) {
			t.Errorf("tag not created by the replayed POST: %v (%v)", tags, err)
		}
		if err = fresh.DeleteTags(ctx, []string{replayedTag}); err != nil {
			t.Fatalf("DeleteTags (no keep-alive): %v", err)
		}
		// concurrent requests on an expired session trigger a single login
		if err := client.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		_, lastLogID = logMessagesSince(t, ctx, c, lastLogID)
		var wg sync.WaitGroup
		errs := make(chan error, 16)
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := client.GetApplicationVersion(ctx); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("concurrent request after logout: %v", err)
		}
		var messages []string
		messages, lastLogID = logMessagesSince(t, ctx, c, lastLogID)
		if logins := countContaining(messages, "WebAPI login success"); logins != 1 {
			t.Errorf("concurrent requests after logout: %d logins, want 1 (%q)", logins, messages)
		}
		// wrong password: refused (401 on qBittorrent ≥ 5.2, "Fails." before), counted as a failed attempt;
		// concurrent requests share a single automatic login, later requests do not log in again, an explicit
		// Login always does: two failed attempts in all
		isRejection := func(err error) bool {
			return errors.Is(err, ErrCredentialsRejected) &&
				((atLeast52 && isHTTPStatus(err, http.StatusUnauthorized)) || (!atLeast52 && strings.Contains(err.Error(), "Fails.")))
		}
		wrong := newTestClientWithAuth(t, PasswordAuth(user, pass+"-wrong"))
		wrongErrs := make(chan error, 8)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := wrong.GetApplicationVersion(ctx)
				wrongErrs <- err
			}()
		}
		wg.Wait()
		close(wrongErrs)
		for err := range wrongErrs {
			if !isRejection(err) || !strings.Contains(err.Error(), "auto login failed") {
				t.Errorf("concurrent request with a wrong password: %v", err)
			}
		}
		if _, err := wrong.GetApplicationVersion(ctx); !isRejection(err) || !strings.Contains(err.Error(), "auto login failed") {
			t.Errorf("request after the rejected login: %v", err)
		}
		err = wrong.Login(ctx)
		if !isRejection(err) {
			t.Errorf("Login with a wrong password: %v", err)
		}
		resetFailedLogins(t, ctx, user, pass)
		messages, lastLogID = logMessagesSince(t, ctx, c, lastLogID)
		if countContaining(messages, "attempt count: 1,") != 1 || countContaining(messages, "attempt count: 2,") != 1 ||
			countContaining(messages, "attempt count: 3,") != 0 || countContaining(messages, "WebAPI login success") != 1 {
			t.Errorf("failed attempts and reset not logged as expected: %q", messages)
		}
		// the 403 of a missing session is the bare status text (what triggers the automatic login)
		if err = client.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
		if err = client.Logout(ctx); err != nil { // A6: a second Logout, the session is gone
			t.Fatalf("second Logout: %v", err)
		}
		req, err := client.requestBuild(ctx, "GET", applicationAPIName, "version", nil, nil)
		if err != nil {
			t.Fatalf("building request: %v", err)
		}
		var missing HTTPError
		if err = client.requestExecute(req, nil, false); !errors.As(err, &missing) || !missing.isMissingSession() {
			t.Errorf("request without session: expected the bare 403 of a missing session, got %#v", err)
		}
		// any other 403 (here AccessDenied: the server user cannot write to "/") is returned as is: no login,
		// no replay of the request
		counting := &requestCounter{transport: cleanhttp.DefaultPooledTransport()}
		counted, err := New(endpoint, PasswordAuth(user, pass), WithHTTPClient(&http.Client{Transport: counting}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err = counted.GetApplicationVersion(ctx); err != nil { // logs in
			t.Fatalf("GetApplicationVersion: %v", err)
		}
		var denied HTTPError
		err = counted.SetTorrentSavePath(ctx, []string{"0000000000000000000000000000000000000000"}, "/")
		if !errors.As(err, &denied) || denied.StatusCode != http.StatusForbidden || denied.Message != "Cannot write to directory" || denied.isMissingSession() {
			t.Errorf("SetTorrentSavePath to /: expected the AccessDenied 403 HTTPError, got %v", err)
		}
		if logins, attempts := counting.count("auth/login"), counting.count("torrents/setSavePath"); logins != 1 || attempts != 1 {
			t.Errorf("AccessDenied 403: %d logins (want 1, the first request) and %d setSavePath requests (want 1)", logins, attempts)
		}
		if err = counted.Logout(ctx); err != nil {
			t.Fatalf("Logout: %v", err)
		}
	})

	// ── Login checks the credentials, even with a valid session ─
	// (the server accepts the login of a valid session without checking them: the client sends its
	// logins without the session cookie). The WebUI password is changed, then restored with the session of c.
	t.Run("login_checks_credentials", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		clients := map[string]*Client{"password": newTestClientWithAuth(t, PasswordAuth(user, pass))}
		if atLeast52 {
			clients["basic"] = newTestClientWithAuth(t, BasicAuth(user, pass))
		}
		for mode, client := range clients {
			if err := client.Login(ctx); err != nil {
				t.Fatalf("%s: Login: %v", mode, err)
			}
			if _, err := client.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("%s: GetApplicationVersion: %v", mode, err)
			}
		}
		_, lastLogID = logMessagesSince(t, ctx, c, lastLogID)
		changed := false
		defer func() {
			if !changed {
				return
			}
			// restore the password with the session of c, then check it with a fresh login (which also resets
			// the failed login counter of the test client IP)
			if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{WebUIPassword: String(pass)}); err != nil {
				t.Fatalf("restoring the WebUI password: %v", err)
			}
			resetFailedLogins(t, ctx, user, pass)
		}()
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{WebUIPassword: String(pass + "-changed")}); err != nil {
			t.Fatalf("changing the WebUI password: %v", err)
		}
		changed = true
		for mode, client := range clients {
			// the session is still valid, the credentials are not
			if _, err := client.GetApplicationVersion(ctx); err != nil {
				t.Errorf("%s: request on the session opened before the password change: %v", mode, err)
			}
			err := client.Login(ctx)
			if !errors.Is(err, ErrCredentialsRejected) || (atLeast52 && !isHTTPStatus(err, http.StatusUnauthorized)) {
				t.Errorf("%s: Login with the old password: expected ErrCredentialsRejected, got %v", mode, err)
			}
		}
		if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{WebUIPassword: String(pass)}); err != nil {
			t.Fatalf("restoring the WebUI password: %v", err)
		}
		changed = false
		resetFailedLogins(t, ctx, user, pass)
		for mode, client := range clients {
			if err := client.Login(ctx); err != nil {
				t.Errorf("%s: Login after restoring the password: %v", mode, err)
			}
		}
		messages, newLastID := logMessagesSince(t, ctx, c, lastLogID)
		lastLogID = newLastID
		if failures := countContaining(messages, "WebAPI login failure. Reason: invalid credentials"); failures != len(clients) {
			t.Errorf("%d failed logins logged, want %d (one per client): %q", failures, len(clients), messages)
		}
	})

	// ── IPv6 literal endpoint (password auth: the login carries no Origin, the Host header has the brackets) ──
	t.Run("password_ipv6_endpoint", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		endpoint, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		// a TCP relay from the IPv6 loopback to the server, on the same port (the server checks the port of
		// the Host header)
		listener, err := net.Listen("tcp", net.JoinHostPort("::1", endpoint.Port()))
		if err != nil {
			t.Skipf("cannot listen on the IPv6 loopback with the server port: %v", err)
		}
		defer listener.Close()
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					upstream, err := net.Dial("tcp", endpoint.Host)
					if err != nil {
						return
					}
					defer upstream.Close()
					go func() { _, _ = io.Copy(upstream, conn) }()
					_, _ = io.Copy(conn, upstream)
				}()
			}
		}()
		ipv6, _ := url.Parse(fmt.Sprintf("%s://[::1]:%s", endpoint.Scheme, endpoint.Port()))
		client, err := New(ipv6, PasswordAuth(user, pass))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = client.Login(ctx); err != nil {
			t.Fatalf("Login on %s: %v", ipv6, err)
		}
		if _, err = client.GetApplicationVersion(ctx); err != nil {
			t.Fatalf("GetApplicationVersion on %s: %v", ipv6, err)
		}
		if err = client.Logout(ctx); err != nil {
			t.Fatalf("Logout on %s: %v", ipv6, err)
		}
	})

	// ── behind a reverse proxy rewriting the Host header ────
	// (nginx proxy_set_header Host $proxy_host): the server receives the Host of its own address, which an
	// Origin header naming the proxy would not match (CSRF protection: 401 to valid credentials). The login
	// carries no Origin, accepted by every v5 server.
	t.Run("password_host_rewriting_proxy", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		backend, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(backend) // the outgoing Host header is the one of the backend
		}})
		defer proxy.Close()
		endpoint, _ := url.Parse(proxy.URL)
		client, err := New(endpoint, PasswordAuth(user, pass))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = client.Login(ctx); err != nil {
			t.Fatalf("Login through a proxy rewriting the Host header: %v", err)
		}
		exerciseClient(t, ctx, client, "qbtapi-auth-proxy")
		if err = client.Logout(ctx); err != nil {
			t.Fatalf("Logout through the proxy: %v", err)
		}
	})

	// ── behind a reverse proxy requiring its own access cookie ─
	// A4: the logins carry the cookies of the jar but the session ones (the proxy refuses a request without its
	// cookie); A5: the 401 page of the proxy is no rejection of the credentials, the automatic logins go on
	t.Run("password_proxy_access_cookie", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		backend, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		// the access cookie is shaped like a session ID (32 base64 characters) and the proxy sets it again in every
		// answer, the login answers included (E2): held before the logins, it is never taken for a session cookie
		const accessToken = "cHJveHkgYWNjZXNzIHRva2VucWJ0YXBp" // base64 of 24 bytes
		var (
			lock         sync.Mutex
			loginCookies []string
			refused      int
		)
		upstream := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(backend)
			pr.Out.Header.Del("Cookie") // the access cookie is the proxy's own
			for _, cookie := range pr.In.Cookies() {
				if cookie.Name != "proxy_access" {
					pr.Out.AddCookie(cookie)
				}
			}
		}}
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lock.Lock()
			if strings.HasSuffix(r.URL.Path, "/auth/login") {
				var names []string
				for _, cookie := range r.Cookies() {
					names = append(names, cookie.Name)
				}
				slices.Sort(names)
				loginCookies = append(loginCookies, strings.Join(names, ","))
			}
			if access, err := r.Cookie("proxy_access"); err != nil || access.Value != accessToken {
				refused++
				lock.Unlock()
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "<html><body>Sign in to the proxy</body></html>")
				return
			}
			lock.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "proxy_access", Value: accessToken, Path: "/"}) // refreshed
			upstream.ServeHTTP(w, r)
		}))
		defer proxy.Close()
		endpoint, _ := url.Parse(proxy.URL)
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatalf("cookie jar: %v", err)
		}
		client, err := New(endpoint, PasswordAuth(user, pass), WithHTTPClient(&http.Client{Jar: jar}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// without the access cookie: the 401 page of the proxy is a plain HTTPError, not a rejection
		if err = client.Login(ctx); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("Login refused by the proxy: %v, want a plain 401 HTTPError", err)
		}
		if _, err = client.GetApplicationVersion(ctx); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("request refused by the proxy: %v, want a plain 401 HTTPError", err)
		}
		// with it: the automatic login goes through (no rejection was recorded), the next logins keep it
		jar.SetCookies(endpoint, []*http.Cookie{{Name: "proxy_access", Value: accessToken, Path: "/"}})
		exerciseClient(t, ctx, client, "qbtapi-auth-proxy-cookie")
		if err = client.Login(ctx); err != nil { // the session is valid: Login checks the credentials anyway
			t.Errorf("Login through the proxy: %v", err)
		}
		exerciseClient(t, ctx, client, "qbtapi-auth-proxy-cookie")
		if err = client.Logout(ctx); err != nil {
			t.Errorf("Logout through the proxy: %v", err)
		}
		lock.Lock()
		defer lock.Unlock()
		// the logins: the one refused (no cookie at all), then the automatic and the explicit ones, with the
		// access cookie and without any session cookie
		if len(loginCookies) != 3 || loginCookies[0] != "" || loginCookies[1] != "proxy_access" || loginCookies[2] != "proxy_access" {
			t.Errorf("cookies of the logins: %q", loginCookies)
		}
	})

	// ── a Login ends the session it replaces ────────────────
	// (A1) the server keeps a session until the WebUI session timeout, and qBittorrent ≥ 5.3 keeps 15 sessions at
	// most (WebUI\SessionsCountLimit), dropping the least recently used one: a client calling Login often dropped
	// the sessions of the other programs (a browser tab)
	t.Run("login_ends_replaced_session", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		endpoint, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		sessionCookie := func(client *Client) *http.Cookie {
			t.Helper()
			for _, cookie := range client.client.Jar.Cookies(endpoint) {
				if client.isSessionCookie(cookie.Name) {
					return cookie
				}
			}
			t.Fatal("no session cookie in the jar")
			return nil
		}
		// alive tells whether a session is valid on the server: a request carrying its cookie only (no automatic login)
		alive := func(cookie *http.Cookie) bool {
			t.Helper()
			req, err := c.requestBuild(ctx, "GET", applicationAPIName, "version", nil, nil)
			if err != nil {
				t.Fatalf("building request: %v", err)
			}
			req.AddCookie(cookie)
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request with a session cookie: %v", err)
			}
			defer drainAndClose(response.Body)
			return response.StatusCode == http.StatusOK
		}
		// the session of another program, opened before the Logins of the client and not used while they run
		other := newTestClientWithAuth(t, PasswordAuth(user, pass))
		if err = other.Login(ctx); err != nil {
			t.Fatalf("Login (other program): %v", err)
		}
		otherSession := sessionCookie(other)
		client := newTestClientWithAuth(t, PasswordAuth(user, pass))
		if err = client.Login(ctx); err != nil {
			t.Fatalf("Login: %v", err)
		}
		first := sessionCookie(client)
		// one Login more than the sessions qBittorrent ≥ 5.3 keeps, each session used once
		for range 16 {
			if err = client.Login(ctx); err != nil {
				t.Fatalf("Login: %v", err)
			}
			if _, err = client.GetApplicationVersion(ctx); err != nil {
				t.Fatalf("GetApplicationVersion: %v", err)
			}
		}
		last := sessionCookie(client)
		if last.Value == first.Value || !alive(last) {
			t.Fatal("Login did not replace the session cookie with a valid one")
		}
		if alive(first) {
			t.Error("the session the Logins replaced is still valid on the server")
		}
		if !alive(otherSession) {
			t.Error("the session of another program was dropped by the Logins of the client")
		}
		for _, logout := range []*Client{client, other} {
			if err = logout.Logout(ctx); err != nil {
				t.Errorf("Logout: %v", err)
			}
		}
	})

	// ── a 401 is a rejection only once confirmed ────────────
	// (A2) a reverse proxy passing the Host header of the client to the server (nginx proxy_set_header Host $host): the
	// server Host header validation fails (port mismatch) and answers every request with the text/plain 401 that
	// qBittorrent ≥ 5.2 also answers to refused credentials. The request without credentials gets that 401 too: no
	// rejection, the automatic logins go on once the proxy is fixed
	t.Run("host_header_401_not_a_rejection", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		backend, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		var keepHost atomic.Bool
		keepHost.Store(true)
		proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(backend)
			if keepHost.Load() {
				pr.Out.Host = pr.In.Host // the address of the proxy: not the port of the server
			}
		}})
		defer proxy.Close()
		endpoint, _ := url.Parse(proxy.URL)
		password, err := New(endpoint, PasswordAuth(user, pass))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		basic, err := New(endpoint, BasicAuth(user, pass))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err = password.Login(ctx); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("Login through a proxy keeping the Host header: %v, want a plain 401 HTTPError", err)
		}
		if _, err = basic.GetApplicationVersion(ctx); errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
			t.Errorf("Basic credentials through a proxy keeping the Host header: %v, want a plain 401 HTTPError", err)
		}
		keepHost.Store(false) // the proxy fixed
		if _, err = password.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request once the proxy is fixed: %v (no rejection must have been recorded)", err)
		}
		if err = password.Logout(ctx); err != nil {
			t.Errorf("Logout: %v", err)
		}
	})

	// ── behind a reverse proxy replacing the error pages ────
	// (A1, round 7: nginx error_page, a WAF) the 403 of a missing session that confirms a refused login is a page
	// too: the rejection is confirmed all the same, a wrong password sends a single failed login (unconfirmed, every
	// request sent one more, until the server banned the IP of the proxy)
	t.Run("error_pages_proxy_rejection", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		backend, err := url.Parse(os.Getenv("QBT_ADDR"))
		if err != nil {
			t.Fatalf("parsing QBT_ADDR: %v", err)
		}
		var logins atomic.Int64
		proxy := httptest.NewServer(&httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(backend)
				if strings.HasSuffix(pr.In.URL.Path, "/auth/login") {
					logins.Add(1)
				}
			},
			ModifyResponse: func(response *http.Response) error {
				if response.StatusCode != http.StatusUnauthorized && response.StatusCode != http.StatusForbidden {
					return nil
				}
				page := fmt.Sprintf("<html><body><h1>%s</h1><hr>proxy</body></html>", response.Status)
				_ = response.Body.Close()
				response.Body = io.NopCloser(strings.NewReader(page))
				response.ContentLength = int64(len(page))
				response.Header.Set("Content-Length", strconv.Itoa(len(page)))
				response.Header.Set("Content-Type", "text/html; charset=utf-8")
				return nil
			},
		})
		defer proxy.Close()
		endpoint, _ := url.Parse(proxy.URL)
		wrong, err := New(endpoint, PasswordAuth(user, pass+"-wrong"))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		for range 3 {
			if _, err = wrong.GetApplicationVersion(ctx); !errors.Is(err, ErrCredentialsRejected) {
				t.Errorf("request with a wrong password behind the proxy: %v, want ErrCredentialsRejected", err)
			}
		}
		if sent := logins.Load(); sent != 1 {
			t.Errorf("%d logins sent with a wrong password behind the proxy, want 1", sent)
		}
		resetFailedLogins(t, ctx, user, pass)
		// the right password logs in through the proxy (its 403 page taken for a missing session)
		right, err := New(endpoint, PasswordAuth(user, pass))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err = right.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request with the right password behind the proxy: %v", err)
		}
		if err = right.Logout(ctx); err != nil {
			t.Errorf("Logout: %v", err)
		}
	})

	// ── API key ─────────────────────────────────────────────
	t.Run("api_key", func(t *testing.T) {
		if !atLeast52 {
			// the endpoints do not exist and the header is ignored
			if _, err := c.RotateAPIKey(ctx); !isHTTPStatus(err, http.StatusNotFound) {
				t.Errorf("RotateAPIKey before qBittorrent 5.2: expected a 404 HTTPError, got %v", err)
			}
			if err := c.DeleteAPIKey(ctx); !isHTTPStatus(err, http.StatusNotFound) {
				t.Errorf("DeleteAPIKey before qBittorrent 5.2: expected a 404 HTTPError, got %v", err)
			}
			if _, err := newTestClientWithAuth(t, APIKeyAuth(wrongKey)).GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
				t.Errorf("API key before qBittorrent 5.2: expected a 403 HTTPError, got %v", err)
			}
			return
		}
		if usingAPIKey {
			t.Skip("the suite runs with QBT_API_KEY: rotating or deleting it would lock the suite out")
		}
		prefs, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		if prefs.WebUIAPIKey == nil {
			t.Fatal("web_ui_api_key not sent")
		}
		if *prefs.WebUIAPIKey != "" {
			t.Skip("the server already has an API key: not replacing it")
		}
		readKey := func() string {
			t.Helper()
			prefs, err := c.GetApplicationPreferences(ctx)
			if err != nil || prefs.WebUIAPIKey == nil {
				t.Fatalf("GetApplicationPreferences: %v", err)
			}
			return *prefs.WebUIAPIKey
		}
		// create a key (restore: no key)
		key, err := c.RotateAPIKey(ctx)
		if err != nil {
			t.Fatalf("RotateAPIKey: %v", err)
		}
		defer func() {
			if err := c.DeleteAPIKey(ctx); err != nil {
				t.Errorf("DeleteAPIKey (cleanup): %v", err)
			}
			if left := readKey(); left != "" {
				t.Errorf("API key left on the server")
			}
		}()
		if !strings.HasPrefix(key, "qbt_") || len(key) != 32 || readKey() != key {
			t.Fatalf("RotateAPIKey: unexpected key (length %d) or not stored", len(key))
		}
		// the key authenticates every request
		keyClient := newTestClientWithAuth(t, APIKeyAuth(key))
		exerciseClient(t, ctx, keyClient, "qbtapi-auth-key")
		if strings.Contains(keyClient.String(), key) {
			t.Error("Client.String reveals the API key")
		}
		// no login session: refused by the client, and by the server (auth/* answers 403 to API key requests)
		if err = keyClient.Login(ctx); !errors.Is(err, ErrNoLoginSession) {
			t.Errorf("Login with an API key: %v", err)
		}
		if err = keyClient.Logout(ctx); !errors.Is(err, ErrNoLoginSession) {
			t.Errorf("Logout with an API key: %v", err)
		}
		req, err := keyClient.requestBuild(ctx, "POST", authenticationAPIName, "logout", nil, nil)
		if err != nil {
			t.Fatalf("building auth/logout request: %v", err)
		}
		if err = keyClient.requestExecute(req, nil, false); !isHTTPStatus(err, http.StatusForbidden) {
			t.Errorf("auth/logout with an API key: expected a 403 HTTPError, got %v", err)
		}
		// a wrong key is refused
		if _, err = newTestClientWithAuth(t, APIKeyAuth(wrongKey)).GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
			t.Errorf("wrong API key: expected a 403 HTTPError, got %v", err)
		}
		// rotating with the key itself: the client switches to the new key, the old one is refused
		newKey, err := keyClient.RotateAPIKey(ctx)
		if err != nil {
			t.Fatalf("RotateAPIKey (with the key): %v", err)
		}
		if newKey == key || readKey() != newKey {
			t.Fatal("RotateAPIKey (with the key): key not replaced")
		}
		if _, err = keyClient.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request after rotating the client key: %v", err)
		}
		if _, err = newTestClientWithAuth(t, APIKeyAuth(key)).GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
			t.Errorf("old API key after rotation: expected a 403 HTTPError, got %v", err)
		}
		// deleting with the key itself: the client keeps it and fails from then on
		if err = keyClient.DeleteAPIKey(ctx); err != nil {
			t.Fatalf("DeleteAPIKey (with the key): %v", err)
		}
		if readKey() != "" {
			t.Error("DeleteAPIKey: key still stored")
		}
		if _, err = keyClient.GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
			t.Errorf("request after deleting the client key: expected a 403 HTTPError, got %v", err)
		}
	})

	// ── basic auth ──────────────────────────────────────────
	t.Run("basic", func(t *testing.T) {
		if user == "" || pass == "" {
			t.Skip("QBT_USER / QBT_PASS not set (the suite runs with QBT_API_KEY)")
		}
		basic := newTestClientWithAuth(t, BasicAuth(user, pass))
		if !atLeast52 {
			// the header is ignored: no session
			if _, err := basic.GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
				t.Errorf("basic auth before qBittorrent 5.2: expected a 403 HTTPError, got %v", err)
			}
			return
		}
		exerciseClient(t, ctx, basic, "qbtapi-auth-basic")
		// Login checks the credentials, Logout ends the session the server opened for them
		if err := basic.Login(ctx); err != nil {
			t.Errorf("Login with basic auth: %v", err)
		}
		if err := basic.Logout(ctx); err != nil {
			t.Errorf("Logout with basic auth: %v", err)
		}
		exerciseClient(t, ctx, basic, "qbtapi-auth-basic")
		// wrong credentials: 401, counted as a failed attempt (the ban counter), reset by a good login. D2 (round 8):
		// sent once, whatever the number of requests (concurrent ones included): the others get the rejection
		_, lastLogID = logMessagesSince(t, ctx, c, lastLogID)
		wrong := newTestClientWithAuth(t, BasicAuth(user, pass+"-wrong"))
		var wait sync.WaitGroup
		errs := make([]error, 4)
		for index := range errs {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, errs[index] = wrong.GetApplicationVersion(ctx)
			}()
		}
		wait.Wait()
		_, lastErr := wrong.GetApplicationVersion(ctx)
		for _, err := range append(errs, lastErr) {
			if !errors.Is(err, ErrCredentialsRejected) || !isHTTPStatus(err, http.StatusUnauthorized) {
				t.Errorf("wrong basic credentials: expected ErrCredentialsRejected wrapping a 401 HTTPError, got %v", err)
			}
		}
		resetFailedLogins(t, ctx, user, pass)
		messages, newLastID := logMessagesSince(t, ctx, c, lastLogID)
		lastLogID = newLastID
		if countContaining(messages, "WebAPI login failure.") != 1 || countContaining(messages, "WebAPI login failure. Reason: invalid credentials, attempt count: 1,") != 1 ||
			countContaining(messages, "WebAPI login success") != 1 {
			t.Errorf("wrong basic credentials not sent once, counted as a failed attempt: %q", messages)
		}
		// D1 (round 9): the server session expired, and its cookie with it (the jar dropped it): concurrent requests
		// open one new session, the others wait for it (with a changed password, they would send the rejected
		// credentials once)
		original, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		const sessionTimeout = 4 // seconds
		if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{WebUISessionTimeout: Int(sessionTimeout)}); err != nil {
			t.Fatalf("SetApplicationPreferences (session timeout): %v", err)
		}
		defer func() {
			if err := c.SetApplicationPreferences(ctx, ApplicationPreferences{WebUISessionTimeout: original.WebUISessionTimeout}); err != nil {
				t.Fatalf("restoring the session timeout: %v", err)
			}
			if after, err := c.GetApplicationPreferences(ctx); err != nil || *after.WebUISessionTimeout != *original.WebUISessionTimeout {
				t.Errorf("session timeout not restored (%v)", err)
			}
		}()
		counter := &sessionlessCounter{transport: cleanhttp.DefaultPooledTransport()}
		endpoint, _ := url.Parse(os.Getenv("QBT_ADDR"))
		burst, err := New(endpoint, BasicAuth(user, pass), WithHTTPClient(&http.Client{Transport: counter}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err = burst.GetApplicationVersion(ctx); err != nil { // a session, its cookie expiring with it
			t.Fatalf("basic auth request: %v", err)
		}
		time.Sleep((sessionTimeout + 2) * time.Second)
		counter.reset()
		errs = make([]error, 16)
		for index := range errs {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, errs[index] = burst.GetApplicationVersion(ctx)
			}()
		}
		wait.Wait()
		for _, err := range errs {
			if err != nil {
				t.Errorf("concurrent request after the end of the session: %v", err)
			}
		}
		if sent := counter.count(); sent != 1 {
			t.Errorf("%d concurrent requests sent without a session cookie after the end of the session, want 1 (one new session)", sent)
		}
	})

	// ── no auth (server side bypass) ────────────────────────
	t.Run("no_auth", func(t *testing.T) {
		noAuth := newTestClientWithAuth(t, NoAuth())
		if err := noAuth.Login(ctx); !errors.Is(err, ErrNoLoginSession) {
			t.Errorf("Login without auth: %v", err)
		}
		if _, err := noAuth.GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
			t.Fatalf("no auth without server bypass: expected a 403 HTTPError, got %v", err)
		}
		// whitelist the test client address only (as seen by the server: learnt from its login log)
		var address netip.Addr
		messages, _ := logMessagesSince(t, ctx, c, -1)
		for _, message := range slices.Backward(messages) {
			if _, ip, found := strings.Cut(message, "WebAPI login success. IP: "); found {
				if parsed, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil {
					address = parsed.Unmap()
					break
				}
			}
		}
		if !address.IsValid() {
			if usingAPIKey { // an API key suite may never have logged in
				t.Skip("no login in the server log to learn the test client address from (the suite runs with QBT_API_KEY)")
			}
			t.Fatal("no login in the server log to learn the test client address from")
		}
		original, err := c.GetApplicationPreferences(ctx)
		if err != nil {
			t.Fatalf("GetApplicationPreferences: %v", err)
		}
		restore := ApplicationPreferences{
			BypassAuthSubnetWhitelistEnabled: original.BypassAuthSubnetWhitelistEnabled,
			BypassAuthSubnetWhitelist:        original.BypassAuthSubnetWhitelist,
		}
		var kept *Client // a client keeping the session the bypass opened
		subnet := netip.PrefixFrom(address, address.BitLen()).String()
		if err = c.SetApplicationPreferences(ctx, ApplicationPreferences{
			BypassAuthSubnetWhitelistEnabled: Bool(true),
			BypassAuthSubnetWhitelist:        String(subnet),
		}); err != nil {
			t.Fatalf("SetApplicationPreferences (whitelist %s): %v", subnet, err)
		}
		defer func() {
			if err := c.SetApplicationPreferences(ctx, restore); err != nil {
				t.Fatalf("restoring the auth whitelist: %v", err)
			}
			after, err := c.GetApplicationPreferences(ctx)
			if err != nil || *after.BypassAuthSubnetWhitelistEnabled != *restore.BypassAuthSubnetWhitelistEnabled ||
				*after.BypassAuthSubnetWhitelist != *restore.BypassAuthSubnetWhitelist {
				t.Errorf("auth whitelist not restored (%v)", err)
			}
			// the bypass is gone: a fresh client is refused again
			if _, err := newTestClientWithAuth(t, NoAuth()).GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
				t.Errorf("no auth after restoring the whitelist: expected a 403 HTTPError, got %v", err)
			}
			// while a client keeps the session cookie the bypass gave it, until Logout
			if kept == nil {
				return
			}
			if _, err := kept.GetApplicationVersion(ctx); err != nil {
				t.Errorf("request on the session the bypass opened, once the bypass is removed: %v", err)
			}
			if err := kept.Logout(ctx); err != nil {
				t.Errorf("Logout of the session the bypass opened: %v", err)
			}
			if _, err := kept.GetApplicationVersion(ctx); !isHTTPStatus(err, http.StatusForbidden) {
				t.Errorf("request after that Logout: expected a 403 HTTPError, got %v", err)
			}
		}()
		exerciseClient(t, ctx, noAuth, "qbtapi-auth-none")
		// A7: a client the server does not authenticate gets its login accepted whatever the credentials (no
		// failed attempt counted)
		if err = newTestClientWithAuth(t, PasswordAuth(user, pass+"-wrong")).Login(ctx); err != nil && !usingAPIKey {
			t.Errorf("Login with a wrong password from a bypassed address: %v, want it accepted", err)
		}
		// D-9: the session the bypass opened outlives it (checked once the whitelist is restored, see above)
		kept = newTestClientWithAuth(t, NoAuth())
		if _, err = kept.GetApplicationVersion(ctx); err != nil {
			t.Fatalf("no auth with the bypass: %v", err)
		}
		// Logout ends the session the bypass opened, a later request opens another one
		if err = noAuth.Logout(ctx); err != nil {
			t.Errorf("Logout without auth: %v", err)
		}
		if _, err = noAuth.GetApplicationVersion(ctx); err != nil {
			t.Errorf("request after Logout without auth: %v", err)
		}
		if err = noAuth.Logout(ctx); err != nil {
			t.Errorf("Logout without auth: %v", err)
		}
	})
}

// sessionlessCounter is a transport counting the requests sent without a session cookie of the server.
type sessionlessCounter struct {
	transport http.RoundTripper
	lock      sync.Mutex
	sent      int
}

func (sc *sessionlessCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	withSession := slices.ContainsFunc(req.Cookies(), func(cookie *http.Cookie) bool {
		return cookie.Name == sessionCookieName || strings.HasPrefix(cookie.Name, sessionCookieNamePrefix)
	})
	if !withSession {
		sc.lock.Lock()
		sc.sent++
		sc.lock.Unlock()
	}
	return sc.transport.RoundTrip(req)
}

func (sc *sessionlessCounter) reset() {
	sc.lock.Lock()
	defer sc.lock.Unlock()
	sc.sent = 0
}

func (sc *sessionlessCounter) count() int {
	sc.lock.Lock()
	defer sc.lock.Unlock()
	return sc.sent
}

// requestCounter is a transport counting the requests per API method ("scope/action").
type requestCounter struct {
	transport http.RoundTripper
	lock      sync.Mutex
	counts    map[string]int
}

func (rc *requestCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	rc.lock.Lock()
	if rc.counts == nil {
		rc.counts = map[string]int{}
	}
	rc.counts[strings.TrimPrefix(req.URL.Path, "/"+apiPrefix+"/")]++
	rc.lock.Unlock()
	return rc.transport.RoundTrip(req)
}

func (rc *requestCounter) count(method string) int {
	rc.lock.Lock()
	defer rc.lock.Unlock()
	return rc.counts[method]
}
