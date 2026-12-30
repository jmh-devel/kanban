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
	"strings"
	"time"

	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/repo"
)

// GiteaProvider speaks Gitea's REST API v1 (ready for self-hosted gitea.tacitsoft.dev #1865).
type GiteaProvider struct {
	httpClient *http.Client
}

func NewGiteaProvider() *GiteaProvider {
	return &GiteaProvider{
		httpClient: &http.Client{Timeout: 25 * time.Second},
	}
}

func (p *GiteaProvider) Kind() string { return KindGitea }

func (p *GiteaProvider) resolveToken(tokenEnv string) string {
	if envName := strings.TrimSpace(tokenEnv); envName != "" {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv("GITEA_TOKEN"))
}

func (p *GiteaProvider) apiURL(base, suffix string) (string, error) {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if b == "" {
		return "", fmt.Errorf("gitea base_url is required (e.g. https://gitea.tacitsoft.dev)")
	}
	if !strings.HasSuffix(b, "/api/v1") {
		b += "/api/v1"
	}
	return b + suffix, nil
}

func (p *GiteaProvider) doJSON(ctx context.Context, method, fullURL, token, ifNoneMatch string, body any) ([]byte, http.Header, int, error) {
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
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tacitsoft-kanband/1.0")
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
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
		return nil, resp.Header, resp.StatusCode, fmt.Errorf("gitea API %s %s returned %d: %s", method, fullURL, resp.StatusCode, msg)
	}
	return data, resp.Header, resp.StatusCode, nil
}

type giteaIssue struct {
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

func (p *GiteaProvider) LoadBoard(ctx context.Context, ref RepoRef, opts github.BoardOptions, ifNoneMatch string) (BoardResult, error) {
	token := p.resolveToken(ref.TokenEnv)
	openURL, err := p.apiURL(ref.BaseURL, fmt.Sprintf("/repos/%s/issues?state=open&type=issues&limit=100", ref.Slug))
	if err != nil {
		return BoardResult{}, err
	}
	rawOpen, hdrOpen, status, err := p.doJSON(ctx, http.MethodGet, openURL, token, ifNoneMatch, nil)
	if err != nil {
		return BoardResult{}, err
	}
	now := time.Now().UTC()
	if status == http.StatusNotModified {
		return BoardResult{
			Meta: FetchMeta{ETag: ifNoneMatch, NotModified: true, FetchedAt: now},
		}, nil
	}
	var openList []giteaIssue
	if err := json.Unmarshal(rawOpen, &openList); err != nil {
		return BoardResult{}, err
	}
	msURL, _ := p.apiURL(ref.BaseURL, fmt.Sprintf("/repos/%s/milestones?state=open&limit=100", ref.Slug))
	rawMS, _, _, err := p.doJSON(ctx, http.MethodGet, msURL, token, "", nil)
	if err != nil {
		return BoardResult{}, err
	}
	var msList []ghRESTMilestone
	_ = json.Unmarshal(rawMS, &msList)
	milestones := make([]github.Milestone, 0, len(msList))
	for _, m := range msList {
		milestones = append(milestones, github.Milestone{
			Number: m.Number, Title: m.Title, Description: m.Description, DueOn: m.DueOn,
			OpenIssues: m.OpenIssues, ClosedIssues: m.ClosedIssues,
		})
	}

	days := opts.DoneWindowDays
	if days <= 0 {
		days = github.DefaultDoneDays
	}
	since := now.AddDate(0, 0, -days).Format(time.RFC3339)
	closedURL, _ := p.apiURL(ref.BaseURL, fmt.Sprintf("/repos/%s/issues?state=closed&type=issues&since=%s&limit=50", ref.Slug, url.QueryEscape(since)))
	rawClosed, _, _, err := p.doJSON(ctx, http.MethodGet, closedURL, token, "", nil)
	if err != nil {
		return BoardResult{}, err
	}
	var closedList []giteaIssue
	_ = json.Unmarshal(rawClosed, &closedList)

	convert := func(src []giteaIssue) []github.Issue {
		res := make([]github.Issue, 0, len(src))
		for _, it := range src {
			if it.PullRequest != nil {
				continue
			}
			labels := make([]github.Label, 0, len(it.Labels))
			for _, l := range it.Labels {
				labels = append(labels, github.Label{Name: l.Name, Color: l.Color, Description: l.Description})
			}
			var ms *github.MilestoneRef
			if it.Milestone != nil {
				ms = &github.MilestoneRef{Number: it.Milestone.Number, Title: it.Milestone.Title}
			}
			res = append(res, github.Issue{
				Number: it.Number, Title: it.Title, Body: it.Body, URL: it.HTMLURL,
				State: strings.ToUpper(it.State), ClosedAt: it.ClosedAt,
				Labels: labels, Milestone: ms, Assignees: it.Assignees,
			})
		}
		return res
	}
	openIssues := convert(openList)
	doneIssues := convert(closedList)
	allIssues := append(openIssues, doneIssues...)

	parts := strings.SplitN(ref.Slug, "/", 2)
	owner, name := "", ref.Slug
	if len(parts) == 2 {
		owner, name = parts[0], parts[1]
	}
	return BoardResult{
		Board: github.Board{
			Repo:         repo.Details{RootPath: ref.LocalPath, Owner: owner, Name: name, Slug: ref.Slug, WebURL: strings.TrimRight(ref.BaseURL, "/") + "/" + ref.Slug},
			Sections:     buildBoardSections(milestones, allIssues, opts.GroupByMilestone),
			ClosedIssues: doneIssues,
			UpdatedAt:    now,
		},
		Meta: FetchMeta{ETag: hdrOpen.Get("ETag"), FetchedAt: now},
	}, nil
}

func (p *GiteaProvider) MoveIssue(ctx context.Context, ref RepoRef, issue int, lane github.Lane) error {
	token := p.resolveToken(ref.TokenEnv)
	stateVal := "open"
	if lane == github.LaneDone {
		stateVal = "closed"
	}
	fullURL, err := p.apiURL(ref.BaseURL, fmt.Sprintf("/repos/%s/issues/%d", ref.Slug, issue))
	if err != nil {
		return err
	}
	_, _, _, err = p.doJSON(ctx, http.MethodPatch, fullURL, token, "", map[string]any{"state": stateVal})
	return err
}

func (p *GiteaProvider) CreateIssue(ctx context.Context, ref RepoRef, req CreateIssueRequest) (github.Issue, error) {
	token := p.resolveToken(ref.TokenEnv)
	fullURL, err := p.apiURL(ref.BaseURL, fmt.Sprintf("/repos/%s/issues", ref.Slug))
	if err != nil {
		return github.Issue{}, err
	}
	raw, _, _, err := p.doJSON(ctx, http.MethodPost, fullURL, token, "", map[string]any{
		"title": strings.TrimSpace(req.Title),
		"body":  req.Body,
	})
	if err != nil {
		return github.Issue{}, err
	}
	var created giteaIssue
	if err := json.Unmarshal(raw, &created); err != nil {
		return github.Issue{}, err
	}
	return github.Issue{Number: created.Number, Title: created.Title, Body: created.Body, URL: created.HTMLURL, State: strings.ToUpper(created.State)}, nil
}

func (p *GiteaProvider) EditIssue(ctx context.Context, ref RepoRef, issue int, req EditIssueRequest) (github.Issue, error) {
	token := p.resolveToken(ref.TokenEnv)
	fullURL, err := p.apiURL(ref.BaseURL, fmt.Sprintf("/repos/%s/issues/%d", ref.Slug, issue))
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
	if req.State != nil {
		payload["state"] = strings.ToLower(strings.TrimSpace(*req.State))
	}
	raw, _, _, err := p.doJSON(ctx, http.MethodPatch, fullURL, token, "", payload)
	if err != nil {
		return github.Issue{}, err
	}
	var updated giteaIssue
	if err := json.Unmarshal(raw, &updated); err != nil {
		return github.Issue{}, err
	}
	return github.Issue{Number: updated.Number, Title: updated.Title, Body: updated.Body, URL: updated.HTMLURL, State: strings.ToUpper(updated.State)}, nil
}

func (p *GiteaProvider) ListAccountRepos(ctx context.Context, acct AccountRef) ([]DiscoveredRepo, error) {
	token := p.resolveToken(acct.TokenEnv)
	suffix := fmt.Sprintf("/users/%s/repos?limit=100", url.PathEscape(acct.Name))
	if strings.EqualFold(acct.Kind, "org") {
		suffix = fmt.Sprintf("/orgs/%s/repos?limit=100", url.PathEscape(acct.Name))
	}
	fullURL, err := p.apiURL(acct.BaseURL, suffix)
	if err != nil {
		return nil, err
	}
	raw, _, _, err := p.doJSON(ctx, http.MethodGet, fullURL, token, "", nil)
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
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]DiscoveredRepo, 0, len(items))
	for _, it := range items {
		if it.Archived {
			continue
		}
		out = append(out, DiscoveredRepo{
			Slug: it.FullName, Name: it.Name, DefaultBranch: it.DefaultBranch,
			Description: it.Description, Private: it.Private,
		})
	}
	return out, nil
}
