package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jmh-devel/kanban/internal/github"
	"github.com/jmh-devel/kanban/internal/provider"
)

const DefaultTTL = 5 * time.Minute

type Entry struct {
	Provider  string       `json:"provider"`
	Slug      string       `json:"slug"`
	ETag      string       `json:"etag,omitempty"`
	FetchedAt time.Time    `json:"fetched_at"`
	CheckedAt time.Time    `json:"checked_at"`
	Board     github.Board `json:"board"`
}

type BoardResponse struct {
	Board        github.Board `json:"board"`
	Cached       bool         `json:"cached"`
	Stale        bool         `json:"stale"`
	ETagHit      bool         `json:"etag_hit"`
	FetchedAt    time.Time    `json:"fetched_at"`
	CheckedAt    time.Time    `json:"checked_at"`
	TTLSeconds   int          `json:"ttl_seconds"`
	StaleWarning string       `json:"stale_warning,omitempty"`
}

type Summary struct {
	OpenCount int       `json:"open_count"`
	FetchedAt time.Time `json:"fetched_at"`
	HasCache  bool      `json:"has_cache"`
}

type BoardCache struct {
	dir    string
	ttl    time.Duration
	router *provider.Router

	mu    sync.RWMutex
	mem   map[string]Entry
	locks map[string]*sync.Mutex
}

func NewBoardCache(dir string, ttl time.Duration, router *provider.Router) *BoardCache {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if router == nil {
		router = provider.NewDefaultRouter()
	}
	return &BoardCache{
		dir:    dir,
		ttl:    ttl,
		router: router,
		mem:    make(map[string]Entry),
		locks:  make(map[string]*sync.Mutex),
	}
}

func (c *BoardCache) cacheKey(ref provider.RepoRef) string {
	prov := strings.ToLower(strings.TrimSpace(ref.Provider))
	if prov == "" {
		prov = provider.KindGitHub
	}
	return prov + "::" + strings.ToLower(strings.TrimSpace(ref.Slug))
}

func (c *BoardCache) diskPath(ref provider.RepoRef) string {
	prov := strings.ToLower(strings.TrimSpace(ref.Provider))
	if prov == "" {
		prov = provider.KindGitHub
	}
	safe := strings.NewReplacer("/", "__", "..", "_", ":", "_").Replace(strings.ToLower(strings.TrimSpace(ref.Slug)))
	return filepath.Join(c.dir, "boards", prov, safe+".json")
}

func (c *BoardCache) repoLock(key string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.locks[key]
	if !ok {
		l = &sync.Mutex{}
		c.locks[key] = l
	}
	return l
}

func (c *BoardCache) readEntry(ref provider.RepoRef) (Entry, bool) {
	key := c.cacheKey(ref)
	c.mu.RLock()
	if e, ok := c.mem[key]; ok {
		c.mu.RUnlock()
		return e, true
	}
	c.mu.RUnlock()

	if c.dir == "" {
		return Entry{}, false
	}
	raw, err := os.ReadFile(c.diskPath(ref))
	if err != nil {
		return Entry{}, false
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return Entry{}, false
	}
	c.mu.Lock()
	c.mem[key] = e
	c.mu.Unlock()
	return e, true
}

func (c *BoardCache) writeEntry(ref provider.RepoRef, e Entry) {
	key := c.cacheKey(ref)
	c.mu.Lock()
	c.mem[key] = e
	c.mu.Unlock()

	if c.dir == "" {
		return
	}
	p := c.diskPath(ref)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, p)
}

// Invalidate drops the in-memory and on-disk entry for a repo (used after writes).
func (c *BoardCache) Invalidate(ref provider.RepoRef) {
	key := c.cacheKey(ref)
	c.mu.Lock()
	delete(c.mem, key)
	c.mu.Unlock()
	if c.dir != "" {
		_ = os.Remove(c.diskPath(ref))
	}
}

// Summary returns cached open-issue counts without triggering any upstream API call.
func (c *BoardCache) Summary(ref provider.RepoRef) Summary {
	e, ok := c.readEntry(ref)
	if !ok {
		return Summary{}
	}
	openCount := 0
	for _, sec := range e.Board.Sections {
		if strings.EqualFold(sec.Title, "Done") {
			continue
		}
		openCount += len(sec.Issues)
	}
	return Summary{OpenCount: openCount, FetchedAt: e.FetchedAt, HasCache: true}
}

// Get returns a cached board when within TTL, or performs a conditional ETag refresh.
// If upstream fails (e.g., rate-limited or offline) and a cached copy exists, it serves
// the stale board with Stale=true instead of failing the UI.
func (c *BoardCache) Get(ctx context.Context, ref provider.RepoRef, opts github.BoardOptions, forceRefresh bool) (BoardResponse, error) {
	ttlSec := int(c.ttl.Seconds())
	if !forceRefresh {
		if e, ok := c.readEntry(ref); ok && time.Since(e.CheckedAt) < c.ttl {
			return BoardResponse{
				Board:      e.Board,
				Cached:     true,
				Stale:      false,
				FetchedAt:  e.FetchedAt,
				CheckedAt:  e.CheckedAt,
				TTLSeconds: ttlSec,
			}, nil
		}
	}

	lock := c.repoLock(c.cacheKey(ref))
	lock.Lock()
	defer lock.Unlock()

	existing, hasExisting := c.readEntry(ref)
	if !forceRefresh && hasExisting && time.Since(existing.CheckedAt) < c.ttl {
		return BoardResponse{
			Board:      existing.Board,
			Cached:     true,
			Stale:      false,
			FetchedAt:  existing.FetchedAt,
			CheckedAt:  existing.CheckedAt,
			TTLSeconds: ttlSec,
		}, nil
	}

	prov, err := c.router.For(ref.Provider)
	if err != nil {
		return BoardResponse{}, err
	}

	etag := ""
	if hasExisting {
		etag = existing.ETag
	}
	res, err := prov.LoadBoard(ctx, ref, opts, etag)
	if err != nil {
		if hasExisting {
			return BoardResponse{
				Board:        existing.Board,
				Cached:       true,
				Stale:        true,
				FetchedAt:    existing.FetchedAt,
				CheckedAt:    existing.CheckedAt,
				TTLSeconds:   ttlSec,
				StaleWarning: fmt.Sprintf("upstream refresh failed (%v); serving cached board", err),
			}, nil
		}
		return BoardResponse{}, err
	}

	now := time.Now().UTC()
	if res.Meta.NotModified && hasExisting {
		existing.CheckedAt = now
		c.writeEntry(ref, existing)
		return BoardResponse{
			Board:      existing.Board,
			Cached:     true,
			Stale:      false,
			ETagHit:    true,
			FetchedAt:  existing.FetchedAt,
			CheckedAt:  now,
			TTLSeconds: ttlSec,
		}, nil
	}

	entry := Entry{
		Provider:  prov.Kind(),
		Slug:      ref.Slug,
		ETag:      res.Meta.ETag,
		FetchedAt: now,
		CheckedAt: now,
		Board:     res.Board,
	}
	c.writeEntry(ref, entry)
	return BoardResponse{
		Board:      res.Board,
		Cached:     false,
		Stale:      false,
		FetchedAt:  now,
		CheckedAt:  now,
		TTLSeconds: ttlSec,
	}, nil
}
