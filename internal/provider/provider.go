package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jmh-devel/kanban/internal/github"
)

const (
	KindGitHub = "github"
	KindGitea  = "gitea"
)

// RepoRef identifies a repository across any supported forge provider.
type RepoRef struct {
	Slug      string `json:"slug"`
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url,omitempty"`
	TokenEnv  string `json:"token_env,omitempty"`
	LocalPath string `json:"local_path,omitempty"`
}

// AccountRef identifies an organization or personal account on a forge provider.
type AccountRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // "org" or "user"
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url,omitempty"`
	TokenEnv string `json:"token_env,omitempty"`
}

// DiscoveredRepo is returned by ListAccountRepos for catalog auto-discovery.
type DiscoveredRepo struct {
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Description   string `json:"description,omitempty"`
	Archived      bool   `json:"archived,omitempty"`
	Private       bool   `json:"private,omitempty"`
}

// FetchMeta carries ETag/conditional-refresh metadata so unchanged boards cost zero quota.
type FetchMeta struct {
	ETag        string    `json:"etag,omitempty"`
	NotModified bool      `json:"not_modified,omitempty"`
	FetchedAt   time.Time `json:"fetched_at"`
}

// BoardResult wraps a fetched board plus conditional-fetch metadata.
type BoardResult struct {
	Board github.Board `json:"board"`
	Meta  FetchMeta    `json:"meta"`
}

// CreateIssueRequest defines parameters for creating a new issue on a forge.
type CreateIssueRequest struct {
	Title     string      `json:"title"`
	Body      string      `json:"body,omitempty"`
	Labels    []string    `json:"labels,omitempty"`
	Milestone string      `json:"milestone,omitempty"`
	Lane      github.Lane `json:"lane,omitempty"`
}

// EditIssueRequest defines fields to update on an existing issue.
type EditIssueRequest struct {
	Title  *string  `json:"title,omitempty"`
	Body   *string  `json:"body,omitempty"`
	Labels []string `json:"labels,omitempty"`
	State  *string  `json:"state,omitempty"` // "open" or "closed"
}

// Provider abstracts GitHub, Gitea, or any future issue forge.
type Provider interface {
	Kind() string
	LoadBoard(ctx context.Context, ref RepoRef, opts github.BoardOptions, ifNoneMatch string) (BoardResult, error)
	MoveIssue(ctx context.Context, ref RepoRef, issue int, lane github.Lane) error
	CreateIssue(ctx context.Context, ref RepoRef, req CreateIssueRequest) (github.Issue, error)
	EditIssue(ctx context.Context, ref RepoRef, issue int, req EditIssueRequest) (github.Issue, error)
	ListAccountRepos(ctx context.Context, acct AccountRef) ([]DiscoveredRepo, error)
}

// Router dispatches forge operations to the appropriate provider implementation.
type Router struct {
	providers map[string]Provider
}

func NewRouter(list ...Provider) *Router {
	m := make(map[string]Provider, len(list))
	for _, p := range list {
		if p != nil {
			m[strings.ToLower(strings.TrimSpace(p.Kind()))] = p
		}
	}
	return &Router{providers: m}
}

func NewDefaultRouter() *Router {
	return NewRouter(NewGitHubProvider(), NewGiteaProvider())
}

func (r *Router) For(kind string) (Provider, error) {
	norm := strings.ToLower(strings.TrimSpace(kind))
	if norm == "" {
		norm = KindGitHub
	}
	p, ok := r.providers[norm]
	if !ok {
		return nil, fmt.Errorf("unsupported forge provider %q", kind)
	}
	return p, nil
}
