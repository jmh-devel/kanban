package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/repo"
	"github.com/jmh-devel/kanban/internal/state"
)

const defaultGitHubAPIBase = "https://api.github.com"

type cachedTokenEntry struct {
	token string
	at    time.Time
}

type GitHubProvider struct {
	httpClient *http.Client
	ghClient   *github.Client

	tokenMu      sync.Mutex
	cachedTokens map[string]cachedTokenEntry
}

func NewGitHubProvider() *GitHubProvider {
	return &GitHubProvider{
		httpClient:   &http.Client{Timeout: 25 * time.Second},
		ghClient:     github.NewClient(),
		cachedTokens: make(map[string]cachedTokenEntry),
	}
}

func (p *GitHubProvider) Kind() string { return KindGitHub }

// githubHostname extracts the gh CLI hostname for a GitHub or GitHub Enterprise base URL.
// Returns "" for standard github.com / api.github.com.
func githubHostname(baseURL string) string {
	b := strings.TrimSpace(baseURL)
	if b == "" {
		return ""
	}
	u, err := url.Parse(b)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "github.com" || host == "api.github.com" {
		return ""
	}
	return host
}

// githubWebBase derives the browser base URL from a GitHub.com or GHES API base URL.
func githubWebBase(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if b == "" || strings.EqualFold(b, defaultGitHubAPIBase) {
		return "https://github.com"
	}
	b = strings.TrimSuffix(b, "/api/v3")
	return b
}

func (p *GitHubProvider) resolveToken(ctx context.Context, tokenEnv, baseURL string) (string, error) {
	if envName := strings.TrimSpace(tokenEnv); envName != "" {
		if val := strings.TrimSpace(os.Getenv(envName)); val != "" {
			return val, nil
		}
	}
	host := githubHostname(baseURL)
	if host == "" {
		for _, envName := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
			if val := strings.TrimSpace(os.Getenv(envName)); val != "" {
				return val, nil
			}
		}
	} else {
		for _, envName := range []string{"GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"} {
			if val := strings.TrimSpace(os.Getenv(envName)); val != "" {
				return val, nil
			}
		}
	}

	cacheKey := host
	if cacheKey == "" {
		cacheKey = "github.com"
	}
	p.tokenMu.Lock()
	if entry, ok := p.cachedTokens[cacheKey]; ok && entry.token != "" && time.Since(entry.at) < 10*time.Minute {
		tok := entry.token
		p.tokenMu.Unlock()
		return tok, nil
	}
	p.tokenMu.Unlock()

	args := []string{"auth", "token"}
	if host != "" {
		args = append(args, "--hostname", host)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	out, err := cmd.Output()
	if err != nil {
		if host != "" {
			return "", fmt.Errorf("resolve GitHub Enterprise token for %s via gh auth token --hostname %s (or set token_env): %w", host, host, err)
		}
		return "", fmt.Errorf("resolve github token via gh auth token: %w", err)
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" {
		return "", fmt.Errorf("gh auth token returned empty token for %s", cacheKey)
	}
	p.tokenMu.Lock()
	p.cachedTokens[cacheKey] = cachedTokenEntry{token: tok, at: time.Now()}
	p.tokenMu.Unlock()
	return tok, nil
}

func (p *GitHubProvider) apiBase(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		return defaultGitHubAPIBase
	}
	// Normalize GitHub Enterprise Server host URLs (e.g. https://github.example.com -> .../api/v3)
	if host := githubHostname(b); host != "" && !strings.HasSuffix(b, "/api/v3") {
		return b + "/api/v3"
	}
	return b
}

func (p *GitHubProvider) doJSON(ctx context.Context, method, fullURL, token, ifNoneMatch string, body any) ([]byte, http.Header, int, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, 0, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, nil, 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "tacitsoft-kanband/1.0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(ifNoneMatch) != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.Header, resp.StatusCode, err
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, resp.Header, resp.StatusCode, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 280 {
			msg = msg[:280]
		}
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("github API %s %s returned %d: %s", method, fullURL, resp.StatusCode, msg)
	}
	return data, resp.Header, resp.StatusCode, nil
}

type ghRESTLabel struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

type ghRESTMilestone struct {
	Number       int    `json:"number"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	DueOn        string `json:"due_on"`
	OpenIssues   int    `json:"open_issues"`
	ClosedIssues int    `json:"closed_issues"`
}

type ghRESTIssue struct {
	Number      int               `json:"number"`
	Title       string            `json:"title"`
	Body        string            `json:"body"`
	HTMLURL     string            `json:"html_url"`
	State       string            `json:"state"`
	ClosedAt    string            `json:"closed_at"`
	Labels      []ghRESTLabel     `json:"labels"`
	Milestone   *ghRESTMilestone  `json:"milestone"`
	Assignees   []github.Assignee `json:"assignees"`
	PullRequest *json.RawMessage  `json:"pull_request,omitempty"`
}

// LoadBoard fetches issues & milestones via GitHub REST with conditional ETag support.
// When the open-issues endpoint returns HTTP 304 Not Modified, NotModified=true is returned
// with zero GitHub API rate-limit charge.
func (p *GitHubProvider) LoadBoard(ctx context.Context, ref RepoRef, opts github.BoardOptions, ifNoneMatch string) (BoardResult, error) {
	token, err := p.resolveToken(ctx, ref.TokenEnv, ref.BaseURL)
	if err != nil {
		// Graceful fallback to legacy gh CLI client only for github.com
		if githubHostname(ref.BaseURL) != "" {
			return BoardResult{}, err
		}
		details := repo.Details{Slug: ref.Slug, RootPath: ref.LocalPath}
		b, lerr := p.ghClient.LoadBoardWithOptions(ctx, details, opts)
		if lerr != nil {
			return BoardResult{}, lerr
		}
		return BoardResult{Board: b, Meta: FetchMeta{FetchedAt: time.Now().UTC()}}, nil
	}

	base := p.apiBase(ref.BaseURL)
	openURL := fmt.Sprintf("%s/repos/%s/issues?state=open&per_page=100&sort=updated&direction=desc", base, ref.Slug)
	rawOpen, hdrOpen, status, err := p.doJSON(ctx, http.MethodGet, openURL, token, ifNoneMatch, nil)
	if err != nil {
		return BoardResult{}, err
	}
	now := time.Now().UTC()
	if status == http.StatusNotModified {
		return BoardResult{
			Meta: FetchMeta{
				ETag:        ifNoneMatch,
				NotModified: true,
				FetchedAt:   now,
			},
		}, nil
	}

	var restOpen []ghRESTIssue
	if err := json.Unmarshal(rawOpen, &restOpen); err != nil {
		return BoardResult{}, fmt.Errorf("parse open issues: %w", err)
	}
	etag := hdrOpen.Get("ETag")
	// Paginate up to 5 pages (500 items) when page 1 is full so large backlogs are complete.
	if len(restOpen) == 100 {
		for page := 2; page <= 5; page++ {
			nextURL := fmt.Sprintf("%s/repos/%s/issues?state=open&per_page=100&page=%d&sort=updated&direction=desc", base, ref.Slug, page)
			rawPage, _, _, perr := p.doJSON(ctx, http.MethodGet, nextURL, token, "", nil)
			if perr != nil {
				break
			}
			var pageItems []ghRESTIssue
			if uerr := json.Unmarshal(rawPage, &pageItems); uerr != nil || len(pageItems) == 0 {
				break
			}
			restOpen = append(restOpen, pageItems...)
			if len(pageItems) < 100 {
				break
			}
		}
	}

	// Fetch milestones
	msURL := fmt.Sprintf("%s/repos/%s/milestones?state=open&per_page=100", base, ref.Slug)
	rawMS, _, _, err := p.doJSON(ctx, http.MethodGet, msURL, token, "", nil)
	if err != nil {
		return BoardResult{}, err
	}
	var restMS []ghRESTMilestone
	if err := json.Unmarshal(rawMS, &restMS); err != nil {
		return BoardResult{}, fmt.Errorf("parse milestones: %w", err)
	}
	milestones := make([]github.Milestone, 0, len(restMS))
	for _, m := range restMS {
		milestones = append(milestones, github.Milestone{
			Number:       m.Number,
			Title:        m.Title,
			Description:  m.Description,
			DueOn:        m.DueOn,
			OpenIssues:   m.OpenIssues,
			ClosedIssues: m.ClosedIssues,
		})
	}

	// Fetch recently closed issues within Done window
	days := opts.DoneWindowDays
	if days <= 0 {
		days = github.DefaultDoneDays
	}
	since := now.AddDate(0, 0, -days).Format(time.RFC3339)
	closedURL := fmt.Sprintf("%s/repos/%s/issues?state=closed&since=%s&per_page=50&sort=updated&direction=desc", base, ref.Slug, url.QueryEscape(since))
	rawClosed, _, _, err := p.doJSON(ctx, http.MethodGet, closedURL, token, "", nil)
	if err != nil {
		return BoardResult{}, err
	}
	var restClosed []ghRESTIssue
	if err := json.Unmarshal(rawClosed, &restClosed); err != nil {
		return BoardResult{}, fmt.Errorf("parse closed issues: %w", err)
	}

	openIssues := convertGitHubRESTIssues(restOpen, false)
	doneIssues := convertGitHubRESTIssues(restClosed, true)
	allIssues := append(openIssues, doneIssues...)

	if dispatches, derr := state.LoadDispatches(); derr == nil {
		active := state.ActiveDispatchesByIssue(dispatches, ref.Slug)
		for i := range allIssues {
			if d, ok := active[allIssues[i].Number]; ok {
				allIssues[i].Agent = &github.AgentStatus{
					Runner:       d.Runner,
					Mode:         d.Mode,
					Status:       d.Status,
					DispatchedAt: d.DispatchedAt,
				}
			}
		}
	}

	sections := buildBoardSections(milestones, allIssues, opts.GroupByMilestone)
	parts := strings.SplitN(ref.Slug, "/", 2)
	owner, name := "", ref.Slug
	if len(parts) == 2 {
		owner, name = parts[0], parts[1]
	}

	return BoardResult{
		Board: github.Board{
			Repo: repo.Details{
				RootPath: ref.LocalPath,
				Owner:    owner,
				Name:     name,
				Slug:     ref.Slug,
				WebURL:   githubWebBase(ref.BaseURL) + "/" + ref.Slug,
			},
			Sections:     sections,
			ClosedIssues: doneIssues,
			UpdatedAt:    now,
		},
		Meta: FetchMeta{
			ETag:      etag,
			FetchedAt: now,
		},
	}, nil
}

func convertGitHubRESTIssues(items []ghRESTIssue, closedOnly bool) []github.Issue {
	out := make([]github.Issue, 0, len(items))
	for _, it := range items {
		// GitHub /issues endpoint includes pull requests; exclude PRs from issue board
		if it.PullRequest != nil {
			continue
		}
		if closedOnly && strings.ToLower(it.State) != "closed" {
			continue
		}
		labels := make([]github.Label, 0, len(it.Labels))
		for _, l := range it.Labels {
			labels = append(labels, github.Label{
				Name:        l.Name,
				Color:       l.Color,
				Description: l.Description,
			})
		}
		var ms *github.MilestoneRef
		if it.Milestone != nil {
			ms = &github.MilestoneRef{Number: it.Milestone.Number, Title: it.Milestone.Title}
		}
		out = append(out, github.Issue{
			Number:    it.Number,
			Title:     it.Title,
			Body:      it.Body,
			URL:       it.HTMLURL,
			State:     strings.ToUpper(it.State),
			ClosedAt:  it.ClosedAt,
			Labels:    labels,
			Milestone: ms,
			Assignees: it.Assignees,
		})
	}
	return out
}

func (p *GitHubProvider) MoveIssue(ctx context.Context, ref RepoRef, issue int, lane github.Lane) error {
	if issue <= 0 {
		return fmt.Errorf("issue number must be positive")
	}
	token, err := p.resolveToken(ctx, ref.TokenEnv, ref.BaseURL)
	if err != nil {
		if githubHostname(ref.BaseURL) == "" {
			return p.ghClient.MoveIssue(ctx, ref.Slug, issue, lane)
		}
		return err
	}
	base := p.apiBase(ref.BaseURL)
	issueURL := fmt.Sprintf("%s/repos/%s/issues/%d", base, ref.Slug, issue)
	raw, _, _, err := p.doJSON(ctx, http.MethodGet, issueURL, token, "", nil)
	if err != nil {
		return err
	}
	var current ghRESTIssue
	if err := json.Unmarshal(raw, &current); err != nil {
		return err
	}
	keptLabels := make([]string, 0, len(current.Labels)+1)
	for _, l := range current.Labels {
		name := strings.TrimSpace(l.Name)
		if strings.EqualFold(name, github.InProgressLabel) || strings.EqualFold(name, github.ReviewLabel) {
			continue
		}
		keptLabels = append(keptLabels, name)
	}
	targetState := "open"
	switch lane {
	case github.LaneInProgress:
		keptLabels = append(keptLabels, github.InProgressLabel)
	case github.LaneReview:
		keptLabels = append(keptLabels, github.ReviewLabel)
	case github.LaneDone:
		targetState = "closed"
	}
	payload := map[string]any{
		"state":  targetState,
		"labels": keptLabels,
	}
	_, _, _, err = p.doJSON(ctx, http.MethodPatch, issueURL, token, "", payload)
	return err
}

func (p *GitHubProvider) CreateIssue(ctx context.Context, ref RepoRef, req CreateIssueRequest) (github.Issue, error) {
	if strings.TrimSpace(req.Title) == "" {
		return github.Issue{}, fmt.Errorf("issue title is required")
	}
	token, err := p.resolveToken(ctx, ref.TokenEnv, ref.BaseURL)
	if err != nil {
		return github.Issue{}, err
	}
	labels := append([]string(nil), req.Labels...)
	switch req.Lane {
	case github.LaneInProgress:
		labels = appendUnique(labels, github.InProgressLabel)
	case github.LaneReview:
		labels = appendUnique(labels, github.ReviewLabel)
	}
	payload := map[string]any{
		"title":  strings.TrimSpace(req.Title),
		"body":   req.Body,
		"labels": labels,
	}
	if msNum, err := strconv.Atoi(strings.TrimSpace(req.Milestone)); err == nil && msNum > 0 {
		payload["milestone"] = msNum
	}
	fullURL := fmt.Sprintf("%s/repos/%s/issues", p.apiBase(ref.BaseURL), ref.Slug)
	raw, _, _, err := p.doJSON(ctx, http.MethodPost, fullURL, token, "", payload)
	if err != nil {
		return github.Issue{}, err
	}
	var created ghRESTIssue
	if err := json.Unmarshal(raw, &created); err != nil {
		return github.Issue{}, err
	}
	converted := convertGitHubRESTIssues([]ghRESTIssue{created}, false)
	if len(converted) == 0 {
		return github.Issue{Number: created.Number, Title: created.Title, URL: created.HTMLURL}, nil
	}
	return converted[0], nil
}

func (p *GitHubProvider) EditIssue(ctx context.Context, ref RepoRef, issue int, req EditIssueRequest) (github.Issue, error) {
	if issue <= 0 {
		return github.Issue{}, fmt.Errorf("issue number must be positive")
	}
	token, err := p.resolveToken(ctx, ref.TokenEnv, ref.BaseURL)
	if err != nil {
		return github.Issue{}, err
	}
	payload := map[string]any{}
	if req.Title != nil {
		payload["title"] = strings.TrimSpace(*req.Title)
	}
	if req.Body != nil {
		payload["body"] = *req.Body
	}
	if req.Labels != nil {
		payload["labels"] = req.Labels
	}
	if req.State != nil {
		st := strings.ToLower(strings.TrimSpace(*req.State))
		if st == "open" || st == "closed" {
			payload["state"] = st
		}
	}
	if len(payload) == 0 {
		return github.Issue{}, fmt.Errorf("no editable fields provided")
	}
	fullURL := fmt.Sprintf("%s/repos/%s/issues/%d", p.apiBase(ref.BaseURL), ref.Slug, issue)
	raw, _, _, err := p.doJSON(ctx, http.MethodPatch, fullURL, token, "", payload)
	if err != nil {
		return github.Issue{}, err
	}
	var updated ghRESTIssue
	if err := json.Unmarshal(raw, &updated); err != nil {
		return github.Issue{}, err
	}
	converted := convertGitHubRESTIssues([]ghRESTIssue{updated}, false)
	if len(converted) == 0 {
		return github.Issue{Number: updated.Number, Title: updated.Title, URL: updated.HTMLURL}, nil
	}
	return converted[0], nil
}

func (p *GitHubProvider) ListAccountRepos(ctx context.Context, acct AccountRef) ([]DiscoveredRepo, error) {
	token, err := p.resolveToken(ctx, acct.TokenEnv, acct.BaseURL)
	if err != nil {
		return nil, err
	}
	base := p.apiBase(acct.BaseURL)
	var endpoint string
	if strings.EqualFold(acct.Kind, "org") {
		endpoint = fmt.Sprintf("%s/orgs/%s/repos?per_page=100&sort=updated&type=all", base, url.PathEscape(acct.Name))
	} else {
		// For personal account, /user/repos returns private repos owned by the authenticated user
		endpoint = fmt.Sprintf("%s/user/repos?per_page=100&sort=updated&affiliation=owner", base)
	}
	raw, _, _, err := p.doJSON(ctx, http.MethodGet, endpoint, token, "", nil)
	if err != nil {
		return nil, err
	}
	var items []struct {
		FullName      string `json:"full_name"`
		Name          string `json:"name"`
		DefaultBranch string `json:"default_branch"`
		Description   string `json:"description"`
		Archived      bool   `json:"archived"`
		Private       bool   `json:"private"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]DiscoveredRepo, 0, len(items))
	for _, it := range items {
		if !strings.EqualFold(acct.Kind, "org") && !strings.EqualFold(it.Owner.Login, acct.Name) {
			continue
		}
		if it.Archived {
			continue
		}
		out = append(out, DiscoveredRepo{
			Slug:          it.FullName,
			Name:          it.Name,
			DefaultBranch: it.DefaultBranch,
			Description:   it.Description,
			Archived:      it.Archived,
			Private:       it.Private,
		})
	}
	return out, nil
}

func appendUnique(list []string, item string) []string {
	for _, existing := range list {
		if strings.EqualFold(existing, item) {
			return list
		}
	}
	return append(list, item)
}

func buildBoardSections(milestones []github.Milestone, issues []github.Issue, groupByMilestone bool) []github.Section {
	lanes := []struct {
		lane  github.Lane
		title string
	}{
		{github.LaneBacklog, "Backlog"},
		{github.LaneInProgress, "In Progress"},
		{github.LaneReview, "Review"},
		{github.LaneDone, "Done"},
	}
	buckets := map[github.Lane][]github.Issue{
		github.LaneBacklog:    {},
		github.LaneInProgress: {},
		github.LaneReview:     {},
		github.LaneDone:       {},
	}
	for _, issue := range issues {
		lane := classifyLane(issue)
		buckets[lane] = append(buckets[lane], issue)
	}
	sections := make([]github.Section, 0, len(lanes))
	for _, l := range lanes {
		sec := github.Section{
			Title:  l.title,
			Issues: buckets[l.lane],
		}
		if groupByMilestone && len(buckets[l.lane]) > 0 {
			sec.Sections = groupIssuesByMilestone(milestones, buckets[l.lane])
		}
		sections = append(sections, sec)
	}
	return sections
}

func classifyLane(issue github.Issue) github.Lane {
	if strings.EqualFold(issue.State, "closed") {
		return github.LaneDone
	}
	for _, l := range issue.Labels {
		switch strings.ToLower(strings.TrimSpace(l.Name)) {
		case github.ReviewLabel:
			return github.LaneReview
		case github.InProgressLabel:
			return github.LaneInProgress
		}
	}
	return github.LaneBacklog
}

func groupIssuesByMilestone(milestones []github.Milestone, issues []github.Issue) []github.Section {
	byTitle := map[string][]github.Issue{}
	msMeta := map[string]*github.Milestone{}
	for i := range milestones {
		m := milestones[i]
		msMeta[m.Title] = &m
	}
	for _, iss := range issues {
		title := "No Milestone"
		if iss.Milestone != nil && strings.TrimSpace(iss.Milestone.Title) != "" {
			title = iss.Milestone.Title
		}
		byTitle[title] = append(byTitle[title], iss)
	}
	var out []github.Section
	for _, m := range milestones {
		if list := byTitle[m.Title]; len(list) > 0 {
			mc := m
			out = append(out, github.Section{Milestone: &mc, Title: m.Title, Issues: list})
			delete(byTitle, m.Title)
		}
	}
	for title, list := range byTitle {
		if title == "No Milestone" {
			continue
		}
		out = append(out, github.Section{Milestone: msMeta[title], Title: title, Issues: list})
	}
	if list := byTitle["No Milestone"]; len(list) > 0 {
		out = append(out, github.Section{Title: "No Milestone", Issues: list})
	}
	return out
}
