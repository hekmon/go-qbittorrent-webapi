package qbtapi

import (
	"net/url"
	"os"
	"testing"
)

// newTestClient returns a client for the integration test server: QBT_ADDR, with the WebUI credentials
// QBT_USER / QBT_PASS (PasswordAuth), or the API key QBT_API_KEY when it is set (APIKeyAuth).
func newTestClient(t *testing.T) *Client {
	t.Helper()
	addr := os.Getenv("QBT_ADDR")
	user := os.Getenv("QBT_USER")
	pass := os.Getenv("QBT_PASS")
	apiKey := os.Getenv("QBT_API_KEY")
	if addr == "" || (apiKey == "" && (user == "" || pass == "")) {
		t.Skip("QBT_ADDR and either QBT_USER + QBT_PASS or QBT_API_KEY must be set to run integration tests")
	}
	auth := PasswordAuth(user, pass)
	if apiKey != "" {
		auth = APIKeyAuth(apiKey)
	}
	return newTestClientWithAuth(t, auth)
}

// newTestClientWithAuth returns a client for the integration test server (QBT_ADDR) using auth.
func newTestClientWithAuth(t *testing.T, auth Auth) *Client {
	t.Helper()
	addr := os.Getenv("QBT_ADDR")
	if addr == "" {
		t.Skip("QBT_ADDR must be set to run integration tests")
	}
	u, err := url.Parse(addr)
	if err != nil {
		t.Fatalf("parsing QBT_ADDR: %v", err)
	}
	c, err := New(u, auth)
	if err != nil {
		t.Fatalf("creating client: %v", err)
	}
	return c
}
