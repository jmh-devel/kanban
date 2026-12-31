package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmh-devel/kanban/internal/agent"
	"github.com/jmh-devel/kanban/internal/cache"
	"github.com/jmh-devel/kanban/internal/deps"
	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/provider"
	"github.com/jmh-devel/kanban/internal/registry"
	"github.com/jmh-devel/kanban/internal/state"
)

// HubServer serves the multi-organization, multi-repository kanband web hub.
type HubServer struct {
	mu          sync.RWMutex
	cfgPath     string
	cfg         registry.ServerConfig
	authCfg     AuthConfig
	tsctlAPIKey string
	router      *provider.Router
	boardCache  *cache.BoardCache
	hubHTML     []byte
	avatarPNG   []byte
	httpClient  *http.Client
}

// SetAuthConfig configures protected-mode login gating on the hub server.
func (h *HubServer) SetAuthConfig(authCfg AuthConfig) {
	h.mu.Lock()
	h.authCfg = authCfg
	h.mu.Unlock()
}

// SetTsctlAPIKey configures an optional Bearer token sent when proxying
// orchestration requests to a protected tsctl-server instance.
func (h *HubServer) SetTsctlAPIKey(key string) {
	h.mu.Lock()
	h.tsctlAPIKey = strings.TrimSpace(key)
	h.mu.Unlock()
}

func NewHubServer(cfgPath string, cfg registry.ServerConfig, router *provider.Router, boardCache *cache.BoardCache) (*HubServer, error) {
	rawHTML, err := templateFS.ReadFile("templates/hub.html")
	if err != nil {
		return nil, fmt.Errorf("read embedded hub.html: %w", err)
	}
	rawAvatar, err := templateFS.ReadFile("templates/gitjeera-avatar.png")
	if err != nil {
		return nil, fmt.Errorf("read embedded gitjeera-avatar.png: %w", err)
	}
	if router == nil {
		router = provider.NewDefaultRouter()
	}
	if boardCache == nil {
		ttl := time.Duration(cfg.CacheTTLSeconds) * time.Second
		boardCache = cache.NewBoardCache(cfg.CacheDir, ttl, router)
	}
	return &HubServer{
		cfgPath:     cfgPath,
		cfg:         cfg,
		tsctlAPIKey: strings.TrimSpace(firstNonEmptyEnv("KANBAN_TSCTL_API_KEY", "TSCTL_API_KEY")),
		router:      router,
		boardCache:  boardCache,
		hubHTML:     rawHTML,
		avatarPNG:   rawAvatar,
		httpClient:  &http.Client{Timeout: 5 * time.Second},
	}, nil
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func (h *HubServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", h.handleHubIndex)
	mux.HandleFunc("/assets/gitjeera-avatar.png", h.handleHubAvatar)
	mux.HandleFunc("/healthz", h.handleHubHealth)
	mux.HandleFunc("/api/catalog", h.handleCatalog)
	mux.HandleFunc("/api/catalog/sync", h.handleCatalogSync)
	mux.HandleFunc("/api/accounts", h.handleAccounts)
	mux.HandleFunc("/api/accounts/", h.handleAccountByID)
	mux.HandleFunc("/api/repos", h.handleRepos)
	mux.HandleFunc("/api/board", h.handleHubBoard)
	mux.HandleFunc("/api/graph", h.handleHubGraph)
	mux.HandleFunc("/api/issues/move", h.handleHubIssueMove)
	mux.HandleFunc("/api/issues/create", h.handleHubIssueCreate)
	mux.HandleFunc("/api/issues/edit", h.handleHubIssueEdit)
	mux.HandleFunc("/api/dispatch/options", h.handleHubDispatchOptions)
	mux.HandleFunc("/api/dispatch", h.handleHubDispatch)
	mux.HandleFunc("/api/tsctl/status", h.handleTsctlStatus)
	mux.HandleFunc("/api/tsctl/orchestrator", h.handleTsctlOrchestrator)
	mux.HandleFunc("/api/tsctl/orchestrator/toggle", h.handleTsctlOrchestratorToggle)
	mux.HandleFunc("/api/tsctl/orchestrator/tick", h.handleTsctlOrchestratorTick)
	mux.HandleFunc("/api/tsctl/queue/enqueue", h.handleTsctlQueueEnqueue)
	return requestLogger(h.wrapAuth(mux))
}

func (h *HubServer) Serve(addr string) error {
	if strings.TrimSpace(addr) == "" {
		h.mu.RLock()
		addr = h.cfg.ListenAddr
		h.mu.RUnlock()
	}
	if strings.TrimSpace(addr) == "" {
		addr = registry.DefaultListenAddr
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           h.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("kanband hub listening on http://%s", addr)
	return srv.ListenAndServe()
}

func (h *HubServer) handleHubIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(h.hubHTML)
}

func (h *HubServer) handleHubAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(h.avatarPNG)
}

func (h *HubServer) handleHubHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.mu.RLock()
	acctCount := len(h.cfg.Accounts)
	repoCount := len(h.cfg.Repos)
	h.mu.RUnlock()
	writeJSON(w, map[string]any{
		"status":   "ok",
		"service":  "kanband",
		"accounts": acctCount,
		"repos":    repoCount,
	})
}

type catalogRepoView struct {
	registry.RepoEntry
	HasCache  bool      `json:"has_cache"`
	OpenCount int       `json:"open_count"`
	FetchedAt time.Time `json:"fetched_at,omitempty"`
}

func (h *HubServer) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.mu.RLock()
	accounts := append([]registry.Account(nil), h.cfg.Accounts...)
	repos := append([]registry.RepoEntry(nil), h.cfg.Repos...)
	tsctlURL := h.cfg.TsctlServerURL
	ttlSec := h.cfg.CacheTTLSeconds
	cfgPath := h.cfgPath
	h.mu.RUnlock()

	views := make([]catalogRepoView, 0, len(repos))
	for _, repoEntry := range repos {
		sum := h.boardCache.Summary(repoEntry.Ref())
		views = append(views, catalogRepoView{
			RepoEntry: repoEntry,
			HasCache:  sum.HasCache,
			OpenCount: sum.OpenCount,
			FetchedAt: sum.FetchedAt,
		})
	}

	writeJSON(w, map[string]any{
		"accounts":          accounts,
		"repos":             views,
		"tsctl_server_url":  tsctlURL,
		"cache_ttl_seconds": ttlSec,
		"config_path":       cfgPath,
	})
}

func (h *HubServer) handleCatalogSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.mu.Lock()
	yamlCount, scanCount := h.cfg.SyncFromSources()
	err := registry.Save(h.cfgPath, h.cfg)
	totalRepos := len(h.cfg.Repos)
	totalAccounts := len(h.cfg.Accounts)
	h.mu.Unlock()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{
		"imported_yaml": yamlCount,
		"imported_scan": scanCount,
		"accounts":      totalAccounts,
		"repos":         totalRepos,
	})
}

func (h *HubServer) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		h.mu.RLock()
		accts := append([]registry.Account(nil), h.cfg.Accounts...)
		h.mu.RUnlock()
		writeJSON(w, map[string]any{"accounts": accts})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		Kind          string `json:"kind"`
		Provider      string `json:"provider"`
		BaseURL       string `json:"base_url"`
		TokenEnv      string `json:"token_env"`
		DiscoverRepos bool   `json:"discover_repos"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	acct := registry.Account{
		ID:       strings.TrimSpace(req.ID),
		Name:     strings.TrimSpace(req.Name),
		Kind:     strings.TrimSpace(req.Kind),
		Provider: strings.TrimSpace(req.Provider),
		BaseURL:  strings.TrimSpace(req.BaseURL),
		TokenEnv: strings.TrimSpace(req.TokenEnv),
	}
	h.mu.Lock()
	if err := h.cfg.UpsertAccount(acct); err != nil {
		h.mu.Unlock()
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	savedAcct, _ := h.cfg.AccountByID(acct.ID)
	if savedAcct.ID == "" {
		savedAcct, _ = h.cfg.AccountByID(strings.ToLower(acct.Name))
	}
	saveErr := registry.Save(h.cfgPath, h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, saveErr.Error())
		return
	}

	discoveredCount := 0
	var discoverErr string
	if req.DiscoverRepos {
		prov, err := h.router.For(savedAcct.Provider)
		if err != nil {
			discoverErr = err.Error()
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
			repos, derr := prov.ListAccountRepos(ctx, provider.AccountRef{
				ID:       savedAcct.ID,
				Name:     savedAcct.Name,
				Kind:     savedAcct.Kind,
				Provider: savedAcct.Provider,
				BaseURL:  savedAcct.BaseURL,
				TokenEnv: savedAcct.TokenEnv,
			})
			cancel()
			if derr != nil {
				discoverErr = derr.Error()
			} else {
				h.mu.Lock()
				for _, dr := range repos {
					_ = h.cfg.UpsertRepo(registry.RepoEntry{
						Slug:          dr.Slug,
						AccountID:     savedAcct.ID,
						Name:          dr.Name,
						Provider:      savedAcct.Provider,
						BaseURL:       savedAcct.BaseURL,
						TokenEnv:      savedAcct.TokenEnv,
						DefaultBranch: dr.DefaultBranch,
						Purpose:       dr.Description,
						Source:        "remote-discover",
						Enabled:       true,
					})
					discoveredCount++
				}
				_ = registry.Save(h.cfgPath, h.cfg)
				h.mu.Unlock()
			}
		}
	}

	resp := map[string]any{
		"account":          savedAcct,
		"discovered_repos": discoveredCount,
	}
	if discoverErr != "" {
		resp["discover_warning"] = discoverErr
	}
	writeJSON(w, resp)
}

func (h *HubServer) handleAccountByID(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/accounts/"))
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.mu.Lock()
	removed := h.cfg.RemoveAccount(id)
	var saveErr error
	if removed {
		saveErr = registry.Save(h.cfgPath, h.cfg)
	}
	h.mu.Unlock()
	if !removed {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("account %q not found", id))
		return
	}
	if saveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, saveErr.Error())
		return
	}
	writeJSON(w, map[string]any{"deleted": id})
}

func (h *HubServer) handleRepos(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var entry registry.RepoEntry
	if err := json.NewDecoder(r.Body).Decode(&entry); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if entry.Source == "" {
		entry.Source = "manual"
	}
	entry.Enabled = true

	h.mu.Lock()
	if entry.AccountID != "" {
		if acct, ok := h.cfg.AccountByID(entry.AccountID); ok {
			if entry.Provider == "" {
				entry.Provider = acct.Provider
			}
			if entry.BaseURL == "" {
				entry.BaseURL = acct.BaseURL
			}
			if entry.TokenEnv == "" {
				entry.TokenEnv = acct.TokenEnv
			}
		}
	}
	if err := h.cfg.UpsertRepo(entry); err != nil {
		h.mu.Unlock()
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	saved, _ := h.cfg.RepoBySlug(entry.Slug)
	saveErr := registry.Save(h.cfgPath, h.cfg)
	h.mu.Unlock()
	if saveErr != nil {
		writeJSONError(w, http.StatusInternalServerError, saveErr.Error())
		return
	}
	writeJSON(w, map[string]any{"repo": saved})
}

func (h *HubServer) lookupRepo(slug string) (registry.RepoEntry, bool) {
	slug = strings.TrimSpace(slug)
	h.mu.RLock()
	defer h.mu.RUnlock()
	if r, ok := h.cfg.RepoBySlug(slug); ok {
		return r, true
	}
	return registry.RepoEntry{}, false
}

func (h *HubServer) handleHubBoard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	slug := strings.TrimSpace(r.URL.Query().Get("repo"))
	if slug == "" {
		writeJSONError(w, http.StatusBadRequest, "repo query parameter is required (e.g. ?repo=tacitness/dagobah-infra)")
		return
	}
	repoEntry, ok := h.lookupRepo(slug)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q is not registered in kanband catalog", slug))
		return
	}

	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	groupByMilestone := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("group_by")), "milestone")

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	resp, err := h.boardCache.Get(ctx, repoEntry.Ref(), github.BoardOptions{
		DoneWindowDays:   github.DefaultDoneDays,
		GroupByMilestone: groupByMilestone,
	}, forceRefresh)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	graph := deps.Build(resp.Board)
	writeJSON(w, map[string]any{
		"repo_entry":    repoEntry,
		"board":         resp.Board,
		"deps":          graph.SummaryByNumber(),
		"graph_stats":   graph.Stats,
		"cached":        resp.Cached,
		"stale":         resp.Stale,
		"etag_hit":      resp.ETagHit,
		"fetched_at":    resp.FetchedAt,
		"checked_at":    resp.CheckedAt,
		"ttl_seconds":   resp.TTLSeconds,
		"stale_warning": resp.StaleWarning,
	})
}

func (h *HubServer) handleHubGraph(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	slug := strings.TrimSpace(r.URL.Query().Get("repo"))
	if slug == "" {
		writeJSONError(w, http.StatusBadRequest, "repo query parameter is required (e.g. ?repo=tacitness/dagobah-infra)")
		return
	}
	repoEntry, ok := h.lookupRepo(slug)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q is not registered in kanband catalog", slug))
		return
	}

	forceRefresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	resp, err := h.boardCache.Get(ctx, repoEntry.Ref(), github.BoardOptions{
		DoneWindowDays: github.DefaultDoneDays,
	}, forceRefresh)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	graph := deps.Build(resp.Board)
	writeJSON(w, map[string]any{
		"repo_entry":    repoEntry,
		"graph":         graph,
		"cached":        resp.Cached,
		"stale":         resp.Stale,
		"etag_hit":      resp.ETagHit,
		"fetched_at":    resp.FetchedAt,
		"checked_at":    resp.CheckedAt,
		"stale_warning": resp.StaleWarning,
	})
}

func (h *HubServer) handleHubIssueMove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Repo  string `json:"repo"`
		Issue int    `json:"issue"`
		Lane  string `json:"lane"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	repoEntry, ok := h.lookupRepo(req.Repo)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", req.Repo))
		return
	}
	lane, err := parseLane(req.Lane)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	prov, err := h.router.For(repoEntry.Provider)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := prov.MoveIssue(ctx, repoEntry.Ref(), req.Issue, lane); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	if status, ok := dispatchStatusForLane(lane); ok {
		_, _ = state.MarkActiveDispatches(repoEntry.Slug, req.Issue, status)
	}
	h.boardCache.Invalidate(repoEntry.Ref())
	writeJSON(w, map[string]any{
		"repo":  repoEntry.Slug,
		"issue": req.Issue,
		"lane":  lane,
	})
}

func (h *HubServer) handleHubIssueCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Repo      string   `json:"repo"`
		Title     string   `json:"title"`
		Body      string   `json:"body"`
		Labels    []string `json:"labels"`
		Milestone string   `json:"milestone"`
		Lane      string   `json:"lane"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	repoEntry, ok := h.lookupRepo(req.Repo)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", req.Repo))
		return
	}
	prov, err := h.router.For(repoEntry.Provider)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var lane github.Lane
	if strings.TrimSpace(req.Lane) != "" {
		lane, err = parseLane(req.Lane)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	created, err := prov.CreateIssue(ctx, repoEntry.Ref(), provider.CreateIssueRequest{
		Title:     req.Title,
		Body:      req.Body,
		Labels:    req.Labels,
		Milestone: req.Milestone,
		Lane:      lane,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	h.boardCache.Invalidate(repoEntry.Ref())
	writeJSON(w, map[string]any{
		"repo":  repoEntry.Slug,
		"issue": created,
	})
}

func (h *HubServer) handleHubIssueEdit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Repo   string   `json:"repo"`
		Issue  int      `json:"issue"`
		Title  *string  `json:"title,omitempty"`
		Body   *string  `json:"body,omitempty"`
		Labels []string `json:"labels,omitempty"`
		State  *string  `json:"state,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	repoEntry, ok := h.lookupRepo(req.Repo)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", req.Repo))
		return
	}
	prov, err := h.router.For(repoEntry.Provider)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	updated, err := prov.EditIssue(ctx, repoEntry.Ref(), req.Issue, provider.EditIssueRequest{
		Title:  req.Title,
		Body:   req.Body,
		Labels: req.Labels,
		State:  req.State,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	h.boardCache.Invalidate(repoEntry.Ref())
	writeJSON(w, map[string]any{
		"repo":  repoEntry.Slug,
		"issue": updated,
	})
}

func (h *HubServer) enrichedStateConfig(repoEntry registry.RepoEntry) (state.Config, error) {
	cfg, err := state.LoadConfig()
	if err != nil {
		return state.Config{}, err
	}
	if cfg.Repos == nil {
		cfg.Repos = map[string]state.RepoConfig{}
	}
	rc := cfg.Repos[repoEntry.Slug]
	if rc.RepoKey == "" && repoEntry.RepoKey != "" {
		rc.RepoKey = repoEntry.RepoKey
	}
	h.mu.RLock()
	reposYAML := h.cfg.TsctlReposYAML
	h.mu.RUnlock()
	if rc.ReposFile == "" && reposYAML != "" {
		rc.ReposFile = reposYAML
	}
	cfg.Repos[repoEntry.Slug] = rc
	return cfg, nil
}

func (h *HubServer) handleHubDispatchOptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	slug := strings.TrimSpace(r.URL.Query().Get("repo"))
	repoEntry, ok := h.lookupRepo(slug)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", slug))
		return
	}
	cfg, err := h.enrichedStateConfig(repoEntry)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rc := cfg.Repos[repoEntry.Slug]
	runner := rc.PreferredRunner
	if runner == "" {
		runner = state.DefaultRunner
	}
	if reqRunner := strings.TrimSpace(r.URL.Query().Get("runner")); reqRunner != "" {
		runner = reqRunner
	}
	mode := rc.PreferredMode
	if mode == "" {
		mode = state.DefaultMode
	}
	if reqMode := strings.TrimSpace(r.URL.Query().Get("mode")); reqMode != "" {
		mode = reqMode
	}
	issue, _ := strconv.Atoi(r.URL.Query().Get("issue"))
	preview, previewErr := agent.Preview(cfg, repoEntry.Slug, issue, runner, mode)
	runnerCfg := cfg.Runner(runner)
	requiresRepoKey := runnerCfg.Capabilities.RequiresRepoKey || runnerCfg.Kind == "tsctl_dispatch"
	resp := map[string]any{
		"repo":              repoEntry.Slug,
		"repo_key":          rc.RepoKey,
		"repos_file":        rc.ReposFile,
		"runner":            runner,
		"mode":              mode,
		"runners":           cfg.RunnerNames(),
		"runner_details":    agent.ProbeRunners(cfg),
		"modes":             []string{"implement", "plan", "review", "audit"},
		"preview":           preview,
		"requires_repo_key": requiresRepoKey,
	}
	if previewErr != nil {
		resp["error"] = previewErr.Error()
	}
	writeJSON(w, resp)
}

func (h *HubServer) handleHubDispatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Repo             string `json:"repo"`
		Issue            int    `json:"issue"`
		Runner           string `json:"runner"`
		Mode             string `json:"mode"`
		ConfirmDuplicate bool   `json:"confirm_duplicate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	repoEntry, ok := h.lookupRepo(req.Repo)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", req.Repo))
		return
	}
	cfg, err := h.enrichedStateConfig(repoEntry)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dispatcher := agent.NewDispatcher()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	res, err := dispatcher.Dispatch(ctx, cfg, agent.Request{
		Repo:             repoEntry.Slug,
		Issue:            req.Issue,
		Runner:           req.Runner,
		Mode:             req.Mode,
		WorkDir:          repoEntry.LocalPath,
		ConfirmDuplicate: req.ConfirmDuplicate,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.boardCache.Invalidate(repoEntry.Ref())
	writeJSON(w, res)
}

func (h *HubServer) handleTsctlStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	baseURL := h.tsctlBaseURL()
	if baseURL == "" {
		writeJSON(w, map[string]any{"reachable": false, "url": "", "error": "tsctl_server_url not configured"})
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		writeJSON(w, map[string]any{"reachable": false, "url": baseURL, "error": err.Error()})
		return
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		writeJSON(w, map[string]any{"reachable": false, "url": baseURL, "error": err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	writeJSON(w, map[string]any{
		"reachable":   resp.StatusCode >= 200 && resp.StatusCode < 300,
		"url":         baseURL,
		"http_status": resp.StatusCode,
		"health":      parsed,
	})
}

func (h *HubServer) tsctlBaseURL() string {
	if envURL := strings.TrimSpace(os.Getenv("KANBAN_TSCTL_SERVER_URL")); envURL != "" {
		return strings.TrimRight(envURL, "/")
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return strings.TrimRight(strings.TrimSpace(h.cfg.TsctlServerURL), "/")
}

func (h *HubServer) proxyTsctlJSON(ctx context.Context, method, path string, body []byte) (int, map[string]any, error) {
	baseURL := h.tsctlBaseURL()
	if baseURL == "" {
		return http.StatusServiceUnavailable, nil, fmt.Errorf("tsctl_server_url not configured")
	}
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	h.mu.RLock()
	apiKey := h.tsctlAPIKey
	h.mu.RUnlock()
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return http.StatusBadGateway, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		parsed = map[string]any{"raw": strings.TrimSpace(string(raw))}
	}
	return resp.StatusCode, parsed, nil
}

func (h *HubServer) handleTsctlOrchestrator(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	code, orch, err := h.proxyTsctlJSON(r.Context(), http.MethodGet, "/api/v1/orchestrator/status", nil)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	_, hosts, _ := h.proxyTsctlJSON(r.Context(), http.MethodGet, "/api/v1/remote-hosts", nil)
	_, queueData, _ := h.proxyTsctlJSON(r.Context(), http.MethodGet, "/api/v1/queue", nil)
	writeJSON(w, map[string]any{
		"orchestrator": orch,
		"remote_hosts": hosts,
		"queue":        queueData,
	})
}

func (h *HubServer) handleTsctlOrchestratorToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16384))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	code, parsed, err := h.proxyTsctlJSON(r.Context(), http.MethodPost, "/api/v1/orchestrator/toggle", raw)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	if code >= 400 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(parsed)
		return
	}
	writeJSON(w, parsed)
}

func (h *HubServer) handleTsctlOrchestratorTick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	code, parsed, err := h.proxyTsctlJSON(r.Context(), http.MethodPost, "/api/v1/orchestrator/tick", []byte("{}"))
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	if code >= 400 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(parsed)
		return
	}
	writeJSON(w, parsed)
}

func (h *HubServer) handleTsctlQueueEnqueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Repo   string `json:"repo"`
		Issue  int    `json:"issue"`
		Title  string `json:"title"`
		Runner string `json:"runner"`
		Mode   string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	repoEntry, ok := h.lookupRepo(req.Repo)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("repo %q not found", req.Repo))
		return
	}
	repoKey := strings.TrimSpace(repoEntry.RepoKey)
	if repoKey == "" {
		repoKey = repoEntry.Name
	}
	runner := strings.TrimSpace(req.Runner)
	if runner == "" || strings.EqualFold(runner, state.ManualRunner) {
		runner = "antigravity"
	} else {
		cfg, _ := h.enrichedStateConfig(repoEntry)
		runner = agent.TsctlRunnerName(cfg, runner)
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "implement"
	}
	payload, _ := json.Marshal(map[string]any{
		"repo":         repoKey,
		"repo_key":     repoKey,
		"issue":        req.Issue,
		"issue_number": req.Issue,
		"issue_title":  req.Title,
		"runner":       runner,
		"mode":         mode,
	})
	code, parsed, err := h.proxyTsctlJSON(r.Context(), http.MethodPost, "/api/v1/queue", payload)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	if code >= 400 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(parsed)
		return
	}
	writeJSON(w, parsed)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
