package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/provider"
)

type fakeProvider struct {
	calls       int
	notModified bool
	failErr     error
	etag        string
}

func (f *fakeProvider) Kind() string { return provider.KindGitHub }
func (f *fakeProvider) LoadBoard(_ context.Context, ref provider.RepoRef, _ github.BoardOptions, ifNoneMatch string) (provider.BoardResult, error) {
	f.calls++
	if f.failErr != nil {
		return provider.BoardResult{}, f.failErr
	}
	if f.notModified && ifNoneMatch == f.etag {
		return provider.BoardResult{Meta: provider.FetchMeta{ETag: f.etag, NotModified: true, FetchedAt: time.Now().UTC()}}, nil
	}
	return provider.BoardResult{
		Board: github.Board{
			Sections: []github.Section{
				{Title: "Backlog", Issues: []github.Issue{{Number: 1, Title: "Test issue"}}},
				{Title: "Done", Issues: []github.Issue{{Number: 2, Title: "Done issue", State: "CLOSED"}}},
			},
		},
		Meta: provider.FetchMeta{ETag: f.etag, FetchedAt: time.Now().UTC()},
	}, nil
}
func (f *fakeProvider) MoveIssue(context.Context, provider.RepoRef, int, github.Lane) error {
	return nil
}
func (f *fakeProvider) CreateIssue(context.Context, provider.RepoRef, provider.CreateIssueRequest) (github.Issue, error) {
	return github.Issue{}, nil
}
func (f *fakeProvider) EditIssue(context.Context, provider.RepoRef, int, provider.EditIssueRequest) (github.Issue, error) {
	return github.Issue{}, nil
}
func (f *fakeProvider) ListAccountRepos(context.Context, provider.AccountRef) ([]provider.DiscoveredRepo, error) {
	return nil, nil
}

func TestBoardCacheTTLETagAndStaleFallback(t *testing.T) {
	fp := &fakeProvider{etag: `"v1"`}
	bc := NewBoardCache(t.TempDir(), 50*time.Millisecond, provider.NewRouter(fp))
	ref := provider.RepoRef{Slug: "tacitness/dagobah-infra", Provider: provider.KindGitHub}

	// 1. Cold fetch hits provider once
	res, err := bc.Get(context.Background(), ref, github.BoardOptions{}, false)
	if err != nil || res.Cached || fp.calls != 1 {
		t.Fatalf("cold fetch unexpected: err=%v cached=%v calls=%d", err, res.Cached, fp.calls)
	}
	if sum := bc.Summary(ref); !sum.HasCache || sum.OpenCount != 1 {
		t.Fatalf("unexpected cache summary: %+v", sum)
	}

	// 2. Warm hit within TTL does not call provider
	res2, err := bc.Get(context.Background(), ref, github.BoardOptions{}, false)
	if err != nil || !res2.Cached || fp.calls != 1 {
		t.Fatalf("warm hit unexpected: err=%v cached=%v calls=%d", err, res2.Cached, fp.calls)
	}

	// 3. ETag 304 conditional refresh bumps CheckedAt without re-downloading
	time.Sleep(60 * time.Millisecond)
	fp.notModified = true
	res3, err := bc.Get(context.Background(), ref, github.BoardOptions{}, false)
	if err != nil || !res3.ETagHit || fp.calls != 2 {
		t.Fatalf("etag hit unexpected: err=%v etagHit=%v calls=%d", err, res3.ETagHit, fp.calls)
	}

	// 4. Stale fallback when upstream errors
	fp.failErr = errors.New("rate limit exceeded")
	res4, err := bc.Get(context.Background(), ref, github.BoardOptions{}, true)
	if err != nil || !res4.Stale || res4.StaleWarning == "" {
		t.Fatalf("stale fallback unexpected: err=%v stale=%v warn=%q", err, res4.Stale, res4.StaleWarning)
	}
}
