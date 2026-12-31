package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmh-devel/kanban/internal/cache"
	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/provider"
	"github.com/jmh-devel/kanban/internal/registry"
	"github.com/jmh-devel/kanban/internal/repo"
)

type fakeHubProvider struct {
	kind      string
	loadCalls int
	issues    []github.Issue
	moved     []string
}

func (f *fakeHubProvider) Kind() string { return f.kind }

func (f *fakeHubProvider) LoadBoard(_ context.Context, ref provider.RepoRef, _ github.BoardOptions, ifNoneMatch string) (provider.BoardResult, error) {
	f.loadCalls++
	if ifNoneMatch == `"v1"` && f.loadCalls > 1 {
		return provider.BoardResult{Meta: provider.FetchMeta{ETag: `"v1"`, NotModified: true, FetchedAt: time.Now().UTC()}}, nil
	}
	return provider.BoardResult{
		Board: github.Board{
			Repo: repo.Details{Slug: ref.Slug, RootPath: ref.LocalPath},
			Sections: []github.Section{
				{Title: "Backlog", Issues: append([]github.Issue(nil), f.issues...)},
				{Title: "In Progress", Issues: []github.Issue{}},
				{Title: "Review", Issues: []github.Issue{}},
				{Title: "Done", Issues: []github.Issue{}},
			},
			UpdatedAt: time.Now().UTC(),
		},
		Meta: provider.FetchMeta{ETag: `"v1"`, FetchedAt: time.Now().UTC()},
	}, nil
}

func (f *fakeHubProvider) MoveIssue(_ context.Context, ref provider.RepoRef, issue int, lane github.Lane) error {
	f.moved = append(f.moved, ref.Slug+":"+string(lane))
	return nil
}

func (f *fakeHubProvider) CreateIssue(_ context.Context, _ provider.RepoRef, req provider.CreateIssueRequest) (github.Issue, error) {
	created := github.Issue{Number: len(f.issues) + 10, Title: req.Title, Body: req.Body, State: "OPEN"}
	f.issues = append(f.issues, created)
	return created, nil
}

func (f *fakeHubProvider) EditIssue(_ context.Context, _ provider.RepoRef, issue int, req provider.EditIssueRequest) (github.Issue, error) {
	title := "updated"
	if req.Title != nil {
		title = *req.Title
	}
	return github.Issue{Number: issue, Title: title, State: "OPEN"}, nil
}

func (f *fakeHubProvider) ListAccountRepos(_ context.Context, acct provider.AccountRef) ([]provider.DiscoveredRepo, error) {
	return []provider.DiscoveredRepo{
		{Slug: acct.Name + "/discovered-app", Name: "discovered-app", DefaultBranch: "main"},
	}, nil
}

func TestHubServerCatalogCacheAndMutations(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "server.json")
	cfg := registry.ServerConfig{
		SchemaVersion:   1,
		ListenAddr:      "127.0.0.1:0",
		CacheDir:        filepath.Join(dir, "cache"),
		CacheTTLSeconds: 300,
		Accounts: []registry.Account{
			{ID: "tacitness", Name: "tacitness", Kind: "user", Provider: provider.KindGitHub},
		},
		Repos: []registry.RepoEntry{
			{Slug: "tacitness/dagobah-infra", AccountID: "tacitness", Name: "dagobah-infra", Provider: provider.KindGitHub, LocalPath: "/data/src/dagobah-infra", Enabled: true},
		},
	}

	ghFake := &fakeHubProvider{
		kind: provider.KindGitHub,
		issues: []github.Issue{
			{Number: 1, Title: "First task", State: "OPEN"},
		},
	}
	gtFake := &fakeHubProvider{kind: provider.KindGitea}
	router := provider.NewRouter(ghFake, gtFake)
	bc := cache.NewBoardCache(cfg.CacheDir, 5*time.Minute, router)

	hub, err := NewHubServer(cfgPath, cfg, router, bc)
	if err != nil {
		t.Fatalf("NewHubServer: %v", err)
	}
	handler := hub.Handler()

	// 1. Index HTML
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kanband") {
		t.Fatalf("expected hub HTML, got %d", rec.Code)
	}

	// 2. First board fetch (live)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/board?repo=tacitness/dagobah-infra", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("board fetch failed: %d %s", rec.Code, rec.Body.String())
	}
	if ghFake.loadCalls != 1 {
		t.Fatalf("expected 1 upstream call, got %d", ghFake.loadCalls)
	}

	// 3. Second board fetch (served from cache, 0 upstream calls)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/board?repo=tacitness/dagobah-infra", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("cached board fetch failed: %d", rec.Code)
	}
	if ghFake.loadCalls != 1 {
		t.Fatalf("expected cache hit with still 1 upstream call, got %d", ghFake.loadCalls)
	}

	// 4. Create issue invalidates cache
	createBody := bytes.NewBufferString(`{"repo":"tacitness/dagobah-infra","title":"Second task","lane":"backlog"}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/issues/create", createBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("create issue failed: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Add Gitea account with auto-discovery
	acctBody := bytes.NewBufferString(`{"name":"tacitsoft","kind":"org","provider":"gitea","base_url":"https://gitea.tacitsoft.dev","token_env":"GITEA_TOKEN","discover_repos":true}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/accounts", acctBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("add gitea account failed: %d %s", rec.Code, rec.Body.String())
	}
	var acctResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &acctResp)
	if acctResp["discovered_repos"].(float64) != 1 {
		t.Fatalf("expected 1 discovered gitea repo, got %v", acctResp)
	}

	// 6. Verify catalog lists both accounts & discovered Gitea repo
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/catalog", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "tacitsoft/discovered-app") {
		t.Fatalf("catalog missing discovered gitea repo: %s", rec.Body.String())
	}

	// 7. Verify tsctl orchestrator proxy endpoints
	fakeTsctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/orchestrator/status":
			_, _ = w.Write([]byte(`{"config":{"enabled":true,"max_in_flight":1},"available_slots":6}`))
		case "/api/v1/remote-hosts":
			_, _ = w.Write([]byte(`{"hosts":[{"name":"jmh","max_slots":2,"active_slots":0}]}`))
		case "/api/v1/queue":
			_, _ = w.Write([]byte(`{"jobs":[],"enqueued":true}`))
		case "/api/v1/orchestrator/toggle":
			_, _ = w.Write([]byte(`{"config":{"enabled":true}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeTsctl.Close()
	hub.cfg.TsctlServerURL = fakeTsctl.URL

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tsctl/orchestrator", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"available_slots": 6`) {
		t.Fatalf("orchestrator proxy failed: %d %s", rec.Code, rec.Body.String())
	}

	enqBody := bytes.NewBufferString(`{"repo":"tacitness/dagobah-infra","issue":1,"title":"First task","runner":"antigravity"}`)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tsctl/queue/enqueue", enqBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enqueued": true`) {
		t.Fatalf("queue enqueue proxy failed: %d %s", rec.Code, rec.Body.String())
	}

	// 8. Verify GitJeera avatar asset and /api/graph endpoint
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/gitjeera-avatar.png", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.Len() < 100 {
		t.Fatalf("gitjeera avatar asset failed: status=%d type=%s bytes=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/graph?repo=tacitness/dagobah-infra", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("graph endpoint failed: %d %s", rec.Code, rec.Body.String())
	}
	var graphResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &graphResp); err != nil {
		t.Fatalf("decode graph response: %v", err)
	}
	if _, ok := graphResp["graph"]; !ok {
		t.Fatalf("expected graph field in /api/graph response: %v", graphResp)
	}

	// 9. Verify full-spectrum dispatch runners (codex, claude, copilot, agy, grok, manual)
	t.Setenv("KANBAN_CONFIG_DIR", t.TempDir())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dispatch/options?repo=tacitness/dagobah-infra&issue=1&runner=agy&mode=implement", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("dispatch options failed: %d %s", rec.Code, rec.Body.String())
	}
	bodyStr := rec.Body.String()
	for _, want := range []string{`"codex"`, `"claude"`, `"copilot"`, `"agy"`, `"grok"`, `"manual"`, `"runner_details"`, `--no-server`, `accept-edits`} {
		if !strings.Contains(bodyStr, want) {
			t.Fatalf("dispatch options missing %s:\n%s", want, bodyStr)
		}
	}
}
