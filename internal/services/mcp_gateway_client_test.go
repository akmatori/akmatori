package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
)

// A test body can carry secrets: a redirect from the gateway address must
// not send it again to the redirect target.
func TestMCPGatewayClient_TestDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/mcp-servers/test", http.StatusTemporaryRedirect)
	}))
	defer gw.Close()

	c := NewMCPGatewayClient(gw.URL)
	_, err := c.Test(context.Background(), MCPTestRequest{ID: 1, AuthConfig: database.JSONB{"type": "bearer", "token": "s3cret"}})
	if err == nil {
		t.Fatal("expected an error for a redirect")
	}
	if hits.Load() != 0 {
		t.Fatalf("redirect target got %d requests", hits.Load())
	}
}
