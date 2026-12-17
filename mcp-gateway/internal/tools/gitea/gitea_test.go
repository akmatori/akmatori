package gitea

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testIncident = "test-incident"

const sampleDiff = `diff --git a/hieradata/prod.yaml b/hieradata/prod.yaml
index 1111111..2222222 100644
--- a/hieradata/prod.yaml
+++ b/hieradata/prod.yaml
@@ -1,3 +1,3 @@
 nginx::workers: 4
-nginx::keepalive: 60
+nginx::keepalive: 120
 nginx::gzip: true
diff --git a/manifests/old.pp b/manifests/new.pp
similarity index 90%
rename from manifests/old.pp
rename to manifests/new.pp
--- a/manifests/old.pp
+++ b/manifests/new.pp
@@ -1 +1 @@
-class old {}
+class new {}
`

// newTestTool starts a fake Gitea and puts its config in the cache.
func newTestTool(t *testing.T, cfg Config, mux *http.ServeMux) (*GiteaTool, *httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "token secret-token" {
			http.Error(w, `{"message":"bad token"}`, http.StatusUnauthorized)
			return
		}
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		mux.ServeHTTP(w, r)
	}))
	tool := NewGiteaTool(log.New(io.Discard, "", 0), nil)
	cfg.URL = srv.URL
	if cfg.Token == "" {
		cfg.Token = "secret-token"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5
	}
	c := cfg
	tool.configCache.Set(configCacheKey(testIncident, ""), &c)
	t.Cleanup(func() {
		tool.Stop()
		srv.Close()
	})
	return tool, srv, &seen
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func decode(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, s)
	}
	return m
}

func TestResolverPRURL(t *testing.T) {
	r := resolver(&Config{URL: "https://git.example.com"})
	p, err := r.PR(map[string]interface{}{"pr_url": "https://git.example.com/infra/puppet/pulls/42/files"})
	if err != nil || p.Repo() != "infra/puppet" || p.Number != 42 {
		t.Fatalf("got %+v, %v", p, err)
	}
	if _, err := r.PR(map[string]interface{}{"pr_url": "https://evil.example.org/infra/puppet/pulls/42"}); err == nil {
		t.Fatal("a link to another host must be refused")
	}
	sub := resolver(&Config{URL: "https://example.com/git"})
	p, err = sub.PR(map[string]interface{}{"pr_url": "https://example.com/git/infra/puppet/pulls/7"})
	if err != nil || p.Number != 7 || p.Repo() != "infra/puppet" {
		t.Fatalf("sub-path: got %+v, %v", p, err)
	}
	limited := resolver(&Config{URL: "https://git.example.com", AllowedRepos: []string{"ops/*"}})
	if _, err := limited.PR(map[string]interface{}{"repo": "infra/puppet", "number": float64(1)}); err == nil || !strings.Contains(err.Error(), "gitea_allowed_repos") {
		t.Fatalf("expected an allowlist error naming the setting, got %v", err)
	}
}

func TestBuildConfig(t *testing.T) {
	c := buildConfig(map[string]interface{}{
		"gitea_url":            "https://git.example.com/api/v1/",
		"gitea_token":          " tok ",
		"gitea_verify_ssl":     false,
		"gitea_timeout":        float64(1),
		"gitea_allow_comments": true,
		"gitea_allowed_repos":  "infra/puppet",
	})
	if c.URL != "https://git.example.com" || c.Token != "tok" || c.VerifySSL || c.Timeout != 5 || !c.AllowComments || len(c.AllowedRepos) != 1 {
		t.Fatalf("unexpected config: %+v", c)
	}
	d := buildConfig(map[string]interface{}{})
	if !d.VerifySSL || d.Timeout != 30 || d.AllowComments {
		t.Fatalf("unexpected defaults: %+v", d)
	}
}

func TestGetPullRequest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]interface{}{
			"number": 42, "title": "Raise keepalive", "body": "tested on preprod", "state": "open",
			"mergeable": true, "user": map[string]string{"login": "alice"},
			"labels":    []map[string]string{{"name": "prod"}},
			"base":      map[string]string{"ref": "main", "sha": "aaa"},
			"head":      map[string]string{"ref": "keepalive", "sha": "bbb"},
			"additions": 1, "deletions": 1, "changed_files": 2,
		})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42)})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, out)
	if m["title"] != "Raise keepalive" || m["author"] != "alice" || m["mergeable"] != true || m["changed_files"].(float64) != 2 {
		t.Fatalf("unexpected output: %s", out)
	}
	if m["head"].(map[string]interface{})["sha"] != "bbb" {
		t.Fatalf("head sha missing: %s", out)
	}
}

func TestGetPullRequest_PRURLAndAllowlist(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]interface{}{"number": 42, "title": "x"})
	})
	tool, srv, seen := newTestTool(t, Config{AllowedRepos: []string{"infra/puppet"}}, mux)
	if _, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"pr_url": srv.URL + "/infra/puppet/pulls/42"}); err != nil {
		t.Fatalf("pr_url: %v", err)
	}
	_, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/secrets", "number": float64(1)})
	if err == nil || !strings.Contains(err.Error(), "gitea_allowed_repos") {
		t.Fatalf("expected an allowlist error, got %v", err)
	}
	if len(*seen) != 1 {
		t.Fatalf("a refused repo must not reach Gitea; calls: %v", *seen)
	}
}

func TestGetPullRequest_MissingArgs(t *testing.T) {
	tool, _, _ := newTestTool(t, Config{}, http.NewServeMux())
	if _, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet"}); err == nil {
		t.Fatal("expected an error without number")
	}
	if _, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"number": float64(1)}); err == nil {
		t.Fatal("expected an error without repo")
	}
}

func TestListPullRequestFiles_PagesByTotalCount(t *testing.T) {
	mux := http.NewServeMux()
	// The server caps pages at 2 items (MAX_RESPONSE_ITEMS lower than our limit).
	all := []map[string]interface{}{
		{"filename": "a", "status": "modified", "additions": 1, "deletions": 0},
		{"filename": "b", "status": "added", "additions": 5, "deletions": 0},
		{"filename": "c", "status": "renamed", "previous_filename": "c0", "additions": 0, "deletions": 2},
	}
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42/files", func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		w.Header().Set("X-Total-Count", "3")
		switch page {
		case "1":
			writeJSON(w, all[:2])
		case "2":
			writeJSON(w, all[2:])
		default:
			writeJSON(w, []interface{}{})
		}
	})
	tool, _, seen := newTestTool(t, Config{}, mux)
	out, err := tool.ListPullRequestFiles(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": "#42"})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, out)
	if m["count"].(float64) != 3 || m["additions"].(float64) != 6 || m["deletions"].(float64) != 2 {
		t.Fatalf("unexpected output: %s", out)
	}
	if !strings.Contains(out, `"previous_file": "c0"`) {
		t.Fatalf("rename source missing: %s", out)
	}
	if len(*seen) != 2 {
		t.Fatalf("expected 2 page calls, got %v", *seen)
	}
}

func diffMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42.diff", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sampleDiff)
	})
	return mux
}

func TestGetPullRequestDiff_OneFile(t *testing.T) {
	tool, _, _ := newTestTool(t, Config{}, diffMux())
	out, err := tool.GetPullRequestDiff(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "file": "hieradata/prod.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "+nginx::keepalive: 120") || strings.Contains(out, "class new") || strings.Contains(out, "TRUNCATED") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestGetPullRequestDiff_UnknownFileListsFiles(t *testing.T) {
	tool, _, _ := newTestTool(t, Config{}, diffMux())
	_, err := tool.GetPullRequestDiff(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "file": "nope"})
	if err == nil || !strings.Contains(err.Error(), "hieradata/prod.yaml") {
		t.Fatalf("expected an error listing the files, got %v", err)
	}
}

func TestGetPullRequestDiff_Truncates(t *testing.T) {
	tool, _, _ := newTestTool(t, Config{}, diffMux())
	out, err := tool.GetPullRequestDiff(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "max_bytes": float64(100)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[TRUNCATED: showed 100 of") || strings.Contains(out, "class new") {
		t.Fatalf("expected a truncation marker:\n%s", out)
	}
}

func TestGetFile(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/raw/manifests/site.pp", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "bbb" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "node default {}\n")
	})
	mux.HandleFunc("/api/v1/repos/infra/puppet/raw/big.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 500))
	})
	mux.HandleFunc("/api/v1/repos/infra/puppet/raw/bin.dat", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte{0x7f, 'E', 'L', 'F', 0, 1})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	ctx := context.Background()

	out, err := tool.GetFile(ctx, testIncident, map[string]interface{}{"repo": "infra/puppet", "path": "manifests/site.pp", "ref": "bbb"})
	if err != nil || !strings.Contains(out, "node default {}") {
		t.Fatalf("got %q, %v", out, err)
	}
	out, err = tool.GetFile(ctx, testIncident, map[string]interface{}{"repo": "infra/puppet", "path": "big.txt", "max_bytes": float64(100)})
	if err != nil || !strings.Contains(out, "[TRUNCATED: showed the first 100 bytes") {
		t.Fatalf("got %q, %v", out, err)
	}
	out, err = tool.GetFile(ctx, testIncident, map[string]interface{}{"repo": "infra/puppet", "path": "bin.dat"})
	if err != nil || !strings.Contains(out, "[binary file") {
		t.Fatalf("got %q, %v", out, err)
	}
	if _, err := tool.GetFile(ctx, testIncident, map[string]interface{}{"repo": "infra/puppet", "path": "a/../../x"}); err == nil {
		t.Fatal("a path with .. must be refused")
	}
	_, err = tool.GetFile(ctx, testIncident, map[string]interface{}{"repo": "infra/puppet", "path": "manifests/site.pp", "ref": "nope"})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected a 404 error, got %v", err)
	}
}

func TestListPullRequestComments(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/issues/42/comments", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]interface{}{{"id": 1, "body": "please review, tested on preprod", "user": map[string]string{"login": "alice"}}})
	})
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42/reviews", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]interface{}{
			{"id": 7, "state": "REQUEST_CHANGES", "body": "rollback?", "comments_count": 1, "user": map[string]string{"login": "bob"}},
			{"id": 8, "state": "APPROVED", "comments_count": 0},
		})
	})
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42/reviews/7/comments", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]interface{}{{"body": "why 120?", "path": "hieradata/prod.yaml", "position": 3, "user": map[string]string{"login": "bob"}}})
	})
	tool, _, seen := newTestTool(t, Config{}, mux)
	out, err := tool.ListPullRequestComments(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tested on preprod", "REQUEST_CHANGES", "why 120?", "hieradata/prod.yaml"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, c := range *seen {
		if strings.Contains(c, "/reviews/8/") {
			t.Errorf("a review without comments must not be fetched: %v", *seen)
		}
	}
}

func TestSearchPullRequests(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/issues", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("type") != "pulls" || q.Get("state") != "all" || q.Get("q") != "keepalive" || q.Get("limit") != "2" {
			http.Error(w, "bad query "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		writeJSON(w, []map[string]interface{}{
			{"number": 42, "title": "Raise keepalive", "state": "open", "pull_request": map[string]interface{}{"merged": false}},
			{"number": 40, "title": "Lower keepalive", "state": "closed", "pull_request": map[string]interface{}{"merged": true}},
		})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.SearchPullRequests(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "state": "all", "query": "keepalive", "limit": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, out)
	if m["count"].(float64) != 2 || m["next_page"].(float64) != 2 {
		t.Fatalf("unexpected output: %s", out)
	}
	if _, err := tool.SearchPullRequests(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "state": "merged"}); err == nil {
		t.Fatal("an unknown state must be refused")
	}
}

func commentMux(posted *string) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/issues/42/comments", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		*posted = body["body"]
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]interface{}{"id": 99, "html_url": "https://git/x#issuecomment-99"})
	})
	return mux
}

func TestCreatePullRequestComment_DisabledByDefault(t *testing.T) {
	var posted string
	tool, _, seen := newTestTool(t, Config{}, commentMux(&posted))
	_, err := tool.CreatePullRequestComment(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "body": "LGTM"})
	if err == nil || !strings.Contains(err.Error(), "gitea_allow_comments") {
		t.Fatalf("expected the comment gate error, got %v", err)
	}
	if len(*seen) != 0 {
		t.Fatalf("a refused comment must not reach Gitea: %v", *seen)
	}
}

func TestCreatePullRequestComment_Allowed(t *testing.T) {
	var posted string
	tool, _, _ := newTestTool(t, Config{AllowComments: true}, commentMux(&posted))
	out, err := tool.CreatePullRequestComment(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "body": "Scope: prod nginx only. Rollback: revert."})
	if err != nil {
		t.Fatal(err)
	}
	if posted != "Scope: prod nginx only. Rollback: revert." || !strings.Contains(out, `"comment_id": 99`) {
		t.Fatalf("posted %q, output %s", posted, out)
	}
}

func TestErrors_NoTokenLeak(t *testing.T) {
	mux := http.NewServeMux()
	tool, _, _ := newTestTool(t, Config{Token: "wrong-token"}, mux)
	_, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(1)})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected a 401 error, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong-token") {
		t.Fatal("the error must not contain the token")
	}
}

func TestDo_RefusesRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirect target must not be called (Authorization %q)", r.Header.Get("Authorization"))
	}))
	defer other.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/1", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	_, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(1)})
	if err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("expected an HTTP 302 error, got %v", err)
	}
}

func TestGetPullRequestDiff_OneFileTruncatedHint(t *testing.T) {
	tool, _, _ := newTestTool(t, Config{}, diffMux())
	out, err := tool.GetPullRequestDiff(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "file": "hieradata/prod.yaml", "max_bytes": float64(50)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Raise max_bytes") || strings.Contains(out, "list_pull_request_files") {
		t.Fatalf("a one-file diff must not point to list_pull_request_files:\n%s", out)
	}
}

func TestGetPullRequest_ZeroCountsOmitted(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/5", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]interface{}{"number": 5, "merged": true, "additions": 0, "deletions": 0, "changed_files": 0})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(5)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "changed_files") || strings.Contains(out, "additions") {
		t.Fatalf("zero counts mean unknown and must be left out: %s", out)
	}
}

func TestGetPullRequestDiff_OneFileCutByDownloadCap(t *testing.T) {
	// The first file fills the download cap except for a few bytes, so the
	// second file's diff is read only in part but fits max_bytes.
	first := "diff --git a/big.txt b/big.txt\n--- a/big.txt\n+++ b/big.txt\n@@ -0,0 +1 @@\n+"
	pad := maxRawResponseBytes - len(first) - 1 - 60
	diff := first + strings.Repeat("x", pad) + "\n" +
		"diff --git a/small.txt b/small.txt\n--- a/small.txt\n+++ b/small.txt\n@@ -1 +1 @@\n-old line\n+new line\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42.diff", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, diff)
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.GetPullRequestDiff(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "file": "small.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[TRUNCATED:") || !strings.Contains(out, "get_file") {
		t.Fatalf("a file cut by the download cap must be marked:\n%s", out)
	}
}

func TestSearchPullRequests_ServerCapsPageSize(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/issues", func(w http.ResponseWriter, r *http.Request) {
		// The client asks for 20; the server serves 2 per page of 5.
		w.Header().Set("X-Total-Count", "5")
		writeJSON(w, []map[string]interface{}{
			{"number": 5, "title": "a", "state": "open"},
			{"number": 4, "title": "b", "state": "open"},
		})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.SearchPullRequests(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet"})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, out)
	if m["total_count"].(float64) != 5 || m["next_page"] == nil || m["next_page"].(float64) != 2 {
		t.Fatalf("a capped page must still report next_page: %s", out)
	}
}

func TestGetFile_CutOnRuneBoundary(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/raw/a.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "héllo world")
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.GetFile(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "path": "a.txt", "max_bytes": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\xc3\n") || !strings.Contains(out, "\n\nh\n") || !strings.Contains(out, "showed the first 1 bytes") {
		t.Fatalf("unexpected output:\n%q", out)
	}
}

func person(name, email string) map[string]string {
	return map[string]string{"name": name, "email": email, "date": "2026-12-01T10:00:00Z"}
}

func TestListPullRequestCommits(t *testing.T) {
	all := []map[string]interface{}{
		{
			"sha": "c1", "author": map[string]string{"login": "alice"}, "committer": map[string]string{"login": "alice"},
			"commit": map[string]interface{}{"message": "OPS-1: raise keepalive\n\nlong body", "author": person("Alice", "alice@example.com"), "committer": person("Alice", "alice@example.com")},
			"files":  []map[string]string{{"filename": "hieradata/prod.yaml", "status": "modified"}},
		},
		// A bot without a Gitea account rebased this one.
		{
			"sha": "c2", "author": map[string]string{"login": "bob"}, "committer": nil,
			"commit": map[string]interface{}{"message": "OPS-2: other change", "author": person("Bob", "bob@example.com"), "committer": person("CI Bot", "ci@example.com")},
		},
		{"sha": "c3"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		// Older servers ignore files=false and always send the files.
		w.Header().Set("X-Total-Count", "3")
		if r.URL.Query().Get("page") == "1" {
			writeJSON(w, all[:2])
			return
		}
		writeJSON(w, all[2:])
	})
	tool, srv, seen := newTestTool(t, Config{AllowedRepos: []string{"infra/puppet"}}, mux)
	ctx := context.Background()
	out, err := tool.ListPullRequestCommits(ctx, testIncident, map[string]interface{}{"pr_url": srv.URL + "/infra/puppet/pulls/42"})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, out)
	commits := m["commits"].([]interface{})
	if m["count"].(float64) != 3 || len(commits) != 3 || len(*seen) != 2 || m["truncated"] != nil {
		t.Fatalf("unexpected output: %s\ncalls: %v", out, *seen)
	}
	if !strings.Contains((*seen)[0], "files=false") {
		t.Errorf("files must not be asked for by default: %v", *seen)
	}
	c1, c2 := commits[0].(map[string]interface{}), commits[1].(map[string]interface{})
	if c1["message"] != "OPS-1: raise keepalive" || c1["committer_differs"] != nil || c1["files"] != nil {
		t.Errorf("unexpected author commit: %v", c1)
	}
	if a := c1["author"].(map[string]interface{}); a["login"] != "alice" || a["name"] != "Alice" || a["date"] != "2026-12-01T10:00:00Z" {
		t.Errorf("unexpected author: %v", a)
	}
	if c2["committer_differs"] != true || c2["committer"].(map[string]interface{})["name"] != "CI Bot" {
		t.Errorf("the rebased commit must show its committer: %v", c2)
	}
	if commits[2].(map[string]interface{})["committer_differs"] != nil {
		t.Errorf("missing data is not a difference: %v", commits[2])
	}

	out, err = tool.ListPullRequestCommits(ctx, testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "include_files": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "hieradata/prod.yaml") || !strings.Contains((*seen)[2], "files=true") {
		t.Errorf("include_files must return the file names: %s\ncalls: %v", out, *seen)
	}

	calls := len(*seen)
	_, err = tool.ListPullRequestCommits(ctx, testIncident, map[string]interface{}{"repo": "infra/secrets", "number": float64(1)})
	if err == nil || !strings.Contains(err.Error(), "gitea_allowed_repos") || len(*seen) != calls {
		t.Fatalf("a refused repo must not reach Gitea: %v, calls %v", err, *seen)
	}
}

func TestListPullRequestCommits_Caps(t *testing.T) {
	files := make([]map[string]string, maxCommitFiles+10)
	for i := range files {
		files[i] = map[string]string{"filename": "f"}
	}
	commits := make([]map[string]interface{}, maxCommitFilesTotal/maxCommitFiles+1)
	for i := range commits {
		commits[i] = map[string]interface{}{"sha": "c", "files": files, "commit": map[string]interface{}{"message": strings.Repeat("x", maxCommitMessageBytes+1)}}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, commits)
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.ListPullRequestCommits(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "include_files": true})
	if err != nil {
		t.Fatal(err)
	}
	list := decode(t, out)["commits"].([]interface{})
	first, last := list[0].(map[string]interface{}), list[len(list)-1].(map[string]interface{})
	if len(first["files"].([]interface{})) != maxCommitFiles || first["files_truncated"] != "showing 50 of 60 files" {
		t.Errorf("per-commit cap: %v", first)
	}
	if len(last["files"].([]interface{})) != 0 || last["files_truncated"] != "showing 0 of 60 files" {
		t.Errorf("total cap: %v", last)
	}
	if len(first["message"].(string)) != maxCommitMessageBytes || first["message_truncated"] != true {
		t.Errorf("message cap: %v", first["message"])
	}
}

func TestListPullRequestCommits_FilesOnlyWhenReturned(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/42/commits", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]interface{}{
			{"sha": "absent"},
			{"sha": "null", "files": nil},
			{"sha": "empty", "files": []map[string]string{}},
		})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	out, err := tool.ListPullRequestCommits(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": float64(42), "include_files": true})
	if err != nil {
		t.Fatal(err)
	}
	list := decode(t, out)["commits"].([]interface{})
	if len(list) != 3 {
		t.Fatalf("unexpected output: %s", out)
	}
	for _, v := range list[:2] {
		if files, ok := v.(map[string]interface{})["files"]; ok {
			t.Errorf("a missing file list must not be reported: %v", files)
		}
	}
	if files, ok := list[2].(map[string]interface{})["files"].([]interface{}); !ok || len(files) != 0 {
		t.Errorf("an empty file list must be kept: %v", list[2])
	}
}

func TestCommitterDiffers(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want bool
	}{
		"same account, other email": {`{"author":{"login":"alice"},"committer":{"login":"Alice"},"commit":{"author":{"email":"a@x"},"committer":{"email":"b@x"}}}`, false},
		"other account":             {`{"author":{"login":"alice"},"committer":{"login":"ci"}}`, true},
		"same email, no account":    {`{"commit":{"author":{"name":"A","email":"a@x"},"committer":{"name":"B","email":"A@x"}}}`, false},
		"other name, no email":      {`{"commit":{"author":{"name":"A"},"committer":{"name":"B"}}}`, true},
		"no committer":              {`{"commit":{"author":{"name":"A","email":"a@x"}}}`, false},
	} {
		var c apiCommit
		if err := json.Unmarshal([]byte(tc.json), &c); err != nil {
			t.Fatal(err)
		}
		if got := committerDiffers(c); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestGetPullRequest_CommitsOnlyWhenReturned(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]interface{}{"number": 1, "commits": 5})
	})
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/2", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]interface{}{"number": 2})
	})
	mux.HandleFunc("/api/v1/repos/infra/puppet/pulls/3", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]interface{}{"number": 3, "commits": 0})
	})
	tool, _, _ := newTestTool(t, Config{}, mux)
	for number, want := range map[float64]interface{}{1: float64(5), 2: nil, 3: float64(0)} {
		out, err := tool.GetPullRequest(context.Background(), testIncident, map[string]interface{}{"repo": "infra/puppet", "number": number})
		if err != nil {
			t.Fatal(err)
		}
		if got := decode(t, out)["commits"]; got != want {
			t.Errorf("pull request %v: commits = %v, want %v", number, got, want)
		}
	}
}
