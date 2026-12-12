package services

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

// signIn runs a full sign-in on the fixture's authorization server.
func (f *oauthFixture) signIn(t *testing.T) {
	t.Helper()
	q := f.start(t)
	if _, err := f.svc.Callback(context.Background(), q.Get("state"), "the-code"); err != nil {
		t.Fatalf("Callback: %v", err)
	}
}

// An auth edit cannot point the stored refresh token and client at another
// token endpoint: the OAuth flow owns those fields.
func TestMCPOAuth_EditCannotMoveTokenEndpoint(t *testing.T) {
	f := newOAuthFixture(t)
	f.signIn(t)
	before, _ := f.mcp.GetMCPServer(f.server.ID)

	_, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{Auth: &MCPAuthPatch{Value: database.JSONB{
		"type": "oauth", "token_endpoint": "https://other.example.net/token", "issuer": "https://other.example.net",
		"refresh_token": MCPMaskedSecret, "access_token": MCPMaskedSecret, "scope": "read",
	}}})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	after, _ := f.mcp.GetMCPServer(f.server.ID)
	for _, k := range []string{"token_endpoint", "issuer", "refresh_token", "access_token", "redirect_uri", "resource"} {
		if after.AuthConfig[k] != before.AuthConfig[k] {
			t.Errorf("%s = %v, want %v", k, after.AuthConfig[k], before.AuthConfig[k])
		}
	}
	// The fields the operator may set still change.
	if after.AuthConfig["scope"] != "read" {
		t.Errorf("scope = %v", after.AuthConfig["scope"])
	}
}

// A sign-in against another authorization server does not touch the stored
// tokens until it completes, and then replaces them all.
func TestMCPOAuth_NewAuthServerKeepsOldGrantUntilCallback(t *testing.T) {
	f := newOAuthFixture(t)
	old := database.JSONB{
		"type": "oauth", "client_id": "cid-old", "client_registered": true,
		"redirect_uri": "https://akm.example.com/api/mcp-servers/oauth/callback",
		"issuer":       "https://old-as.example.com", "token_endpoint": "https://old-as.example.com/token",
		"access_token": "old-at", "refresh_token": "old-rt", "expires_at": "2026-11-01T13:00:00Z",
	}
	if err := f.mcp.StoreOAuthTokens(f.server.ID, old); err != nil {
		t.Fatal(err)
	}
	before, _ := f.mcp.GetMCPServer(f.server.ID)

	q := f.start(t)
	// Started but not finished (it may be abandoned): nothing changed.
	mid, _ := f.mcp.GetMCPServer(f.server.ID)
	if mid.AuthVersion != before.AuthVersion {
		t.Fatalf("Start wrote the row: version %d → %d", before.AuthVersion, mid.AuthVersion)
	}
	for k, v := range old {
		if mid.AuthConfig[k] != v {
			t.Errorf("after Start %s = %v, want %v", k, mid.AuthConfig[k], v)
		}
	}
	if q.Get("client_id") != "cid-123" {
		t.Fatalf("a client registered for the old server was reused: %q", q.Get("client_id"))
	}

	if _, err := f.svc.Callback(context.Background(), q.Get("state"), "the-code"); err != nil {
		t.Fatalf("Callback: %v", err)
	}
	a, _ := f.mcp.GetMCPServer(f.server.ID)
	want := map[string]interface{}{
		"issuer": f.auth.srv.URL + "/as", "token_endpoint": f.auth.srv.URL + "/token",
		"client_id": "cid-123", "access_token": "at-1", "refresh_token": "rt-1", "client_registered": true,
	}
	for k, v := range want {
		if a.AuthConfig[k] != v {
			t.Errorf("after Callback %s = %v, want %v", k, a.AuthConfig[k], v)
		}
	}
}

// A client entered by hand is never sent to another authorization server.
func TestMCPOAuth_ManualClientSecretStaysWithItsServer(t *testing.T) {
	f := newOAuthFixture(t)
	if err := f.mcp.StoreOAuthTokens(f.server.ID, database.JSONB{
		"type": "oauth", "client_id": "manual", "client_secret": "manual-secret",
		"issuer": "https://old-as.example.com", "token_endpoint": "https://old-as.example.com/token",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Start(context.Background(), f.server.ID, "")
	if err == nil || !strings.Contains(err.Error(), "authorization server changed") {
		t.Fatalf("Start err = %v", err)
	}
	if len(f.auth.tokenForms) != 0 {
		t.Fatalf("token endpoint called %d times", len(f.auth.tokenForms))
	}
}

// bumpAuthVersionBeforeUpdate makes another writer move AuthVersion just
// before each of the next n UPDATEs of mcp_server_configs. It returns the
// count of those UPDATEs. The bump runs in the update's transaction (SQLite
// has one writer), so a rollback also undoes it.
func bumpAuthVersionBeforeUpdate(t *testing.T, db *gorm.DB, id uint, n int) *int {
	t.Helper()
	left, updates := n, 0
	name := "test:bump_auth_version"
	if err := db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table != "mcp_server_configs" {
			return
		}
		updates++
		if left == 0 {
			return
		}
		left--
		if err := tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE mcp_server_configs SET auth_version = auth_version + 1 WHERE id = ?", id).Error; err != nil {
			t.Errorf("bump: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(name) })
	return &updates
}

// A save that lost the race with an OAuth write reads the row again; it
// never writes over the newer version.
func TestUpdateMCPServer_RetriesWhenAuthVersionMoves(t *testing.T) {
	f := newOAuthFixture(t)
	updates := bumpAuthVersionBeforeUpdate(t, f.svc.db, f.server.ID, 1)

	name := "Linear 2"
	if _, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{Name: &name}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if *updates != 2 {
		t.Fatalf("save attempts = %d, want 2 (one lost, one retried)", *updates)
	}
	after, _ := f.mcp.GetMCPServer(f.server.ID)
	if after.Name != name {
		t.Fatalf("name = %q", after.Name)
	}
	_ = f.svc.db.Callback().Update().Remove("test:bump_auth_version")

	// Always losing: give up with ErrMCPAuthStale.
	bumpAuthVersionBeforeUpdate(t, f.svc.db, f.server.ID, 100)
	other := "Linear 3"
	if _, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{Name: &other}); !errors.Is(err, ErrMCPAuthStale) {
		t.Fatalf("err = %v, want ErrMCPAuthStale", err)
	}
}

// A new registration replaces the whole client: the secret of the old
// server's client never stays next to the new public client, and old tokens
// never survive a token response without a refresh token.
func TestMCPOAuth_CallbackReplacesWholeClientAndGrant(t *testing.T) {
	f := newOAuthFixture(t)
	f.auth.noRefresh = true
	if err := f.mcp.StoreOAuthTokens(f.server.ID, database.JSONB{
		"type": "oauth", "client_id": "cid-old", "client_secret": "old-secret", "client_registered": true,
		"token_endpoint_auth_method": "client_secret_post",
		"redirect_uri":               "https://akm.example.com/api/mcp-servers/oauth/callback",
		"issuer":                     "https://old-as.example.com", "token_endpoint": "https://old-as.example.com/token",
		"refresh_token": "old-rt", "expires_at": "2026-11-01T13:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	// An abandoned sign-in, then a retry.
	f.start(t)
	f.signIn(t)
	a, _ := f.mcp.GetMCPServer(f.server.ID)
	for _, k := range []string{"client_secret", "token_endpoint_auth_method", "refresh_token"} {
		if v, ok := a.AuthConfig[k]; ok {
			t.Errorf("%s = %v survived the new sign-in", k, v)
		}
	}
	if a.AuthConfig["client_id"] != "cid-123" || a.AuthConfig["access_token"] != "at-1" {
		t.Fatalf("auth = %v", a.AuthConfig)
	}
	for _, form := range f.auth.tokenForms {
		if form.Get("client_secret") != "" {
			t.Fatalf("a client secret went to the new token endpoint: %v", form)
		}
	}
}

// A new client ID or secret drops the stored grant and its server binding:
// the refresher never sends a new secret to the old token endpoint.
func TestMCPOAuth_NewClientDropsGrant(t *testing.T) {
	f := newOAuthFixture(t)
	f.signIn(t)
	_, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{Auth: &MCPAuthPatch{Value: database.JSONB{
		"type": "oauth", "client_id": "manual", "client_secret": "manual-secret",
		"access_token": MCPMaskedSecret, "refresh_token": MCPMaskedSecret,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.mcp.GetMCPServer(f.server.ID)
	for _, k := range []string{"access_token", "refresh_token", "expires_at", "issuer", "token_endpoint"} {
		if v, ok := a.AuthConfig[k]; ok {
			t.Errorf("%s = %v kept after a client change", k, v)
		}
	}
	if a.AuthConfig["client_id"] != "manual" || a.AuthConfig["client_secret"] != "manual-secret" || a.AuthConfig["client_registered"] != false {
		t.Fatalf("auth = %v", a.AuthConfig)
	}
}

// The same client ID with masked secrets keeps the client and the grant.
func TestMCPOAuth_UnchangedClientKeepsGrant(t *testing.T) {
	f2 := newOAuthFixture(t)
	f2.signIn(t)
	before, _ := f2.mcp.GetMCPServer(f2.server.ID)
	if _, err := f2.mcp.UpdateMCPServer(f2.server.ID, MCPServerPatch{Auth: &MCPAuthPatch{Value: database.JSONB{
		"type": "oauth", "client_id": "cid-123", "access_token": MCPMaskedSecret, "refresh_token": MCPMaskedSecret, "scope": "read",
	}}}); err != nil {
		t.Fatal(err)
	}
	after, _ := f2.mcp.GetMCPServer(f2.server.ID)
	if after.AuthConfig["refresh_token"] != before.AuthConfig["refresh_token"] || after.AuthConfig["token_endpoint"] != before.AuthConfig["token_endpoint"] {
		t.Fatalf("grant lost on an unchanged client: %v", after.AuthConfig)
	}
}

// A stored token endpoint counts on its own: a row with no issuer still
// keeps a hand-entered secret away from another token endpoint.
func TestMCPOAuth_StoredTokenEndpointWithoutIssuer(t *testing.T) {
	f := newOAuthFixture(t)
	if err := f.mcp.StoreOAuthTokens(f.server.ID, database.JSONB{
		"type": "oauth", "client_id": "manual", "client_secret": "s",
		"token_endpoint": "https://old-as.example.com/token", "refresh_token": "old-rt",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(context.Background(), f.server.ID, ""); err == nil || !strings.Contains(err.Error(), "authorization server changed") {
		t.Fatalf("Start err = %v", err)
	}
}

// Create and URL changes never keep OAuth flow fields from the operator,
// and another path on the same host drops the grant.
func TestMCPServer_OAuthFlowFieldsOnCreateAndURLChange(t *testing.T) {
	f := newOAuthFixture(t)
	created, err := f.mcp.CreateMCPServer(&database.MCPServerConfig{Name: "Copied", URL: "https://copy.example.com/mcp", AuthConfig: database.JSONB{
		"type": "oauth", "client_id": "c", "refresh_token": "rt", "token_endpoint": "https://other.example.net/token",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := created.AuthConfig["refresh_token"]; ok || created.AuthConfig["token_endpoint"] != nil || created.AuthConfig["client_id"] != "c" {
		t.Fatalf("created auth = %v", created.AuthConfig)
	}

	f.signIn(t)
	moved := f.auth.srv.URL + "/tenant-b/mcp"
	if _, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{URL: &moved}); err != nil {
		t.Fatal(err)
	}
	a, _ := f.mcp.GetMCPServer(f.server.ID)
	if _, ok := a.AuthConfig["access_token"]; ok {
		t.Fatalf("OAuth token kept for another path: %v", a.AuthConfig)
	}
	// A registered client goes too: the next sign-in registers again.
	if _, ok := a.AuthConfig["client_id"]; ok || a.AuthConfig["type"] != "oauth" {
		t.Fatalf("registered client kept after a move: %v", a.AuthConfig)
	}

	// A connection test of another path runs without the OAuth token.
	stored := database.JSONB{"type": "oauth", "access_token": "at"}
	if got := MergeMCPAuthForTest(stored, database.JSONB{"type": "oauth", "access_token": MCPMaskedSecret}, "https://h.example.com/a", "https://h.example.com/b"); got != nil {
		t.Fatalf("test auth for another path = %v", got)
	}
	if got := MergeMCPAuthForTest(stored, database.JSONB{"type": "oauth", "access_token": MCPMaskedSecret}, "https://h.example.com/a", "https://h.example.com/a/"); got != nil {
		t.Fatalf("test auth for /a/ = %v (a trailing slash is another path)", got)
	}
	if got := MergeMCPAuthForTest(stored, database.JSONB{"type": "oauth", "access_token": MCPMaskedSecret}, "https://h.example.com/a", "https://h.example.com/a"); got["access_token"] != "at" {
		t.Fatalf("test auth for the same resource = %v", got)
	}
}

// Protected resource metadata for another resource is refused, and a
// discovery hint on another origin is not used.
func TestMCPOAuth_ResourceMetadataMustCoverServer(t *testing.T) {
	f := newOAuthFixture(t)
	f.auth.prmResource = f.auth.srv.URL + "/other"
	hint := `Bearer resource_metadata="` + f.auth.srv.URL + `/.well-known/oauth-protected-resource/mcp"`
	if _, err := f.svc.Start(context.Background(), f.server.ID, hint); err == nil || !errors.Is(err, errResourceMismatch) {
		t.Fatalf("Start err = %v", err)
	}
	f.auth.prmResource = f.auth.srv.URL
	if _, err := f.svc.Start(context.Background(), f.server.ID, hint); err != nil {
		t.Fatalf("parent resource refused: %v", err)
	}
	u, _ := url.Parse(f.auth.srv.URL + "/mcp")
	if resourceCovers("https://evil.example.net/mcp", u) || resourceCovers(f.auth.srv.URL+"/mc", u) || !resourceCovers(f.auth.srv.URL+"/mcp/", u) ||
		resourceCovers(f.auth.srv.URL+"/mcp?tenant=a", u) || resourceCovers(f.auth.srv.URL+"/a%2Fb", mustURL(t, f.auth.srv.URL+"/a/b")) {
		t.Fatal("resourceCovers")
	}
}

// A hand-entered client keeps its ID on a URL move, but its secret only
// when the same edit gives it again.
func TestMCPServer_URLMoveManualClient(t *testing.T) {
	f := newOAuthFixture(t)
	if err := f.mcp.StoreOAuthTokens(f.server.ID, database.JSONB{"type": "oauth", "client_id": "manual", "client_secret": "s1", "scope": "read"}); err != nil {
		t.Fatal(err)
	}
	moved := f.auth.srv.URL + "/tenant-b/mcp"
	if _, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{URL: &moved}); err != nil {
		t.Fatal(err)
	}
	a, _ := f.mcp.GetMCPServer(f.server.ID)
	if a.AuthConfig["client_id"] != "manual" || a.AuthConfig["scope"] != "read" || a.AuthConfig["client_secret"] != nil {
		t.Fatalf("after move = %v", a.AuthConfig)
	}
	again := f.auth.srv.URL + "/tenant-c/mcp"
	if _, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{URL: &again, Auth: &MCPAuthPatch{Value: database.JSONB{
		"type": "oauth", "client_id": "manual", "client_secret": "s2",
	}}}); err != nil {
		t.Fatal(err)
	}
	a, _ = f.mcp.GetMCPServer(f.server.ID)
	if a.AuthConfig["client_secret"] != "s2" {
		t.Fatalf("secret given with the move was dropped: %v", a.AuthConfig)
	}
}

// Clearing the client ID counts as a client change: the grant goes.
func TestMCPOAuth_ClearedClientIDDropsGrant(t *testing.T) {
	f := newOAuthFixture(t)
	f.signIn(t)
	if _, err := f.mcp.UpdateMCPServer(f.server.ID, MCPServerPatch{Auth: &MCPAuthPatch{Value: database.JSONB{
		"type": "oauth", "client_id": "", "refresh_token": MCPMaskedSecret,
	}}}); err != nil {
		t.Fatal(err)
	}
	a, _ := f.mcp.GetMCPServer(f.server.ID)
	if _, ok := a.AuthConfig["refresh_token"]; ok {
		t.Fatalf("grant kept with a cleared client ID: %v", a.AuthConfig)
	}
}

// Flow fields are dropped from operator input of any type.
func TestWithoutOAuthFlowFieldsAnyType(t *testing.T) {
	got := withoutOAuthFlowFields(database.JSONB{"type": "bearer", "token": "t", "token_endpoint": "x", "issuer": "y"})
	if got["token"] != "t" || got["token_endpoint"] != nil || got["issuer"] != nil {
		t.Fatalf("got %v", got)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
