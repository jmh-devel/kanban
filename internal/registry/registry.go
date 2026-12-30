package registry

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jmh-devel/kanban/internal/provider"
	"gopkg.in/yaml.v3"
)

const (
	SchemaVersion      = 1
	DefaultListenAddr  = "127.0.0.1:3584"
	DefaultCacheTTLSec = 300
)

type Account struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`     // "org" or "user"
	Provider string `json:"provider"` // "github" or "gitea"
	BaseURL  string `json:"base_url,omitempty"`
	TokenEnv string `json:"token_env,omitempty"`
}

type RepoEntry struct {
	Slug          string `json:"slug"`
	AccountID     string `json:"account_id"`
	Name          string `json:"name"`
	Group         string `json:"group,omitempty"`
	Provider      string `json:"provider"`
	BaseURL       string `json:"base_url,omitempty"`
	TokenEnv      string `json:"token_env,omitempty"`
	LocalPath     string `json:"local_path,omitempty"`
	RepoKey       string `json:"repo_key,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Purpose       string `json:"purpose,omitempty"`
	Source        string `json:"source,omitempty"` // "tsctl-repos-yaml", "local-scan", "remote-discover", "manual"
	Enabled       bool   `json:"enabled"`
}

func (r RepoEntry) Ref() provider.RepoRef {
	return provider.RepoRef{
		Slug:      r.Slug,
		Provider:  r.Provider,
		BaseURL:   r.BaseURL,
		TokenEnv:  r.TokenEnv,
		LocalPath: r.LocalPath,
	}
}

type ServerConfig struct {
	SchemaVersion   int         `json:"schema_version"`
	ListenAddr      string      `json:"listen_addr"`
	CacheDir        string      `json:"cache_dir"`
	CacheTTLSeconds int         `json:"cache_ttl_seconds"`
	TsctlServerURL  string      `json:"tsctl_server_url,omitempty"`
	TsctlReposYAML  string      `json:"tsctl_repos_yaml,omitempty"`
	LocalScanRoots  []string    `json:"local_scan_roots,omitempty"`
	Accounts        []Account   `json:"accounts"`
	Repos           []RepoEntry `json:"repos"`
}

func DefaultConfigPath() string {
	if p := strings.TrimSpace(os.Getenv("KANBAND_CONFIG")); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "kanban", "server.json")
}

func DefaultCacheDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "kanban")
}

func DefaultServerConfig() ServerConfig {
	listenAddr := strings.TrimSpace(os.Getenv("KANBAND_LISTEN_ADDR"))
	if listenAddr == "" {
		listenAddr = DefaultListenAddr
	}
	reposYAML := strings.TrimSpace(os.Getenv("KANBAND_REPOS_YAML"))
	var scanRoots []string
	if envRoots := strings.TrimSpace(os.Getenv("KANBAND_SCAN_ROOTS")); envRoots != "" {
		for _, part := range strings.Split(envRoots, ",") {
			if p := strings.TrimSpace(part); p != "" {
				scanRoots = append(scanRoots, p)
			}
		}
	}
	return ServerConfig{
		SchemaVersion:   SchemaVersion,
		ListenAddr:      listenAddr,
		CacheDir:        DefaultCacheDir(),
		CacheTTLSeconds: DefaultCacheTTLSec,
		TsctlServerURL:  strings.TrimSpace(os.Getenv("KANBAND_TSCTL_URL")),
		TsctlReposYAML:  reposYAML,
		LocalScanRoots:  scanRoots,
		Accounts:        []Account{},
		Repos:           []RepoEntry{},
	}
}

func LoadOrInit(path string) (ServerConfig, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			cfg := DefaultServerConfig()
			cfg.SyncFromSources()
			_ = Save(path, cfg)
			return cfg, nil
		}
		return ServerConfig{}, err
	}
	var cfg ServerConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return ServerConfig{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = SchemaVersion
	}
	if strings.TrimSpace(cfg.ListenAddr) == "" {
		cfg.ListenAddr = DefaultListenAddr
	}
	if strings.TrimSpace(cfg.CacheDir) == "" {
		cfg.CacheDir = DefaultCacheDir()
	}
	if cfg.CacheTTLSeconds <= 0 {
		cfg.CacheTTLSeconds = DefaultCacheTTLSec
	}
	cfg.Normalize()
	return cfg, nil
}

func Save(path string, cfg ServerConfig) error {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c *ServerConfig) Normalize() {
	sort.SliceStable(c.Accounts, func(i, j int) bool {
		return strings.ToLower(c.Accounts[i].ID) < strings.ToLower(c.Accounts[j].ID)
	})
	sort.SliceStable(c.Repos, func(i, j int) bool {
		return strings.ToLower(c.Repos[i].Slug) < strings.ToLower(c.Repos[j].Slug)
	})
}

func (c *ServerConfig) AccountByID(id string) (Account, bool) {
	for _, a := range c.Accounts {
		if strings.EqualFold(a.ID, id) {
			return a, true
		}
	}
	return Account{}, false
}

func (c *ServerConfig) RepoBySlug(slug string) (RepoEntry, bool) {
	for _, r := range c.Repos {
		if strings.EqualFold(r.Slug, slug) {
			return r, true
		}
	}
	return RepoEntry{}, false
}

func (c *ServerConfig) UpsertAccount(acct Account) error {
	acct.Name = strings.TrimSpace(acct.Name)
	if acct.Name == "" {
		return fmt.Errorf("account name is required")
	}
	if strings.TrimSpace(acct.ID) == "" {
		acct.ID = strings.ToLower(acct.Name)
	}
	if strings.TrimSpace(acct.Provider) == "" {
		acct.Provider = provider.KindGitHub
	}
	acct.Provider = strings.ToLower(strings.TrimSpace(acct.Provider))
	if acct.Provider == provider.KindGitHub && strings.TrimSpace(acct.BaseURL) == "" {
		acct.BaseURL = "https://api.github.com"
	}
	if strings.TrimSpace(acct.Kind) == "" {
		acct.Kind = "org"
	}
	for i := range c.Accounts {
		if strings.EqualFold(c.Accounts[i].ID, acct.ID) {
			c.Accounts[i] = acct
			c.Normalize()
			return nil
		}
	}
	c.Accounts = append(c.Accounts, acct)
	c.Normalize()
	return nil
}

func (c *ServerConfig) RemoveAccount(id string) bool {
	found := false
	kept := c.Accounts[:0]
	for _, a := range c.Accounts {
		if strings.EqualFold(a.ID, id) {
			found = true
			continue
		}
		kept = append(kept, a)
	}
	c.Accounts = kept
	if found {
		keptRepos := c.Repos[:0]
		for _, r := range c.Repos {
			if strings.EqualFold(r.AccountID, id) {
				continue
			}
			keptRepos = append(keptRepos, r)
		}
		c.Repos = keptRepos
	}
	return found
}

func (c *ServerConfig) UpsertRepo(entry RepoEntry) error {
	entry.Slug = strings.TrimSpace(entry.Slug)
	if !strings.Contains(entry.Slug, "/") {
		return fmt.Errorf("repo slug must be owner/name, got %q", entry.Slug)
	}
	parts := strings.SplitN(entry.Slug, "/", 2)
	if strings.TrimSpace(entry.AccountID) == "" {
		entry.AccountID = strings.ToLower(parts[0])
	}
	if strings.TrimSpace(entry.Name) == "" {
		entry.Name = parts[1]
	}
	if strings.TrimSpace(entry.Provider) == "" {
		entry.Provider = provider.KindGitHub
	}
	if entry.Provider == provider.KindGitHub && strings.TrimSpace(entry.BaseURL) == "" {
		entry.BaseURL = "https://api.github.com"
	}
	// Ensure parent account exists
	if _, ok := c.AccountByID(entry.AccountID); !ok {
		_ = c.UpsertAccount(Account{
			ID:       entry.AccountID,
			Name:     parts[0],
			Kind:     "org",
			Provider: entry.Provider,
			BaseURL:  entry.BaseURL,
			TokenEnv: entry.TokenEnv,
		})
	}
	for i := range c.Repos {
		if strings.EqualFold(c.Repos[i].Slug, entry.Slug) && strings.EqualFold(c.Repos[i].Provider, entry.Provider) {
			// Preserve existing non-empty fields if incoming is empty
			if entry.Group == "" {
				entry.Group = c.Repos[i].Group
			}
			if entry.LocalPath == "" {
				entry.LocalPath = c.Repos[i].LocalPath
			}
			if entry.RepoKey == "" {
				entry.RepoKey = c.Repos[i].RepoKey
			}
			if entry.Purpose == "" {
				entry.Purpose = c.Repos[i].Purpose
			}
			if entry.DefaultBranch == "" {
				entry.DefaultBranch = c.Repos[i].DefaultBranch
			}
			if entry.TokenEnv == "" {
				entry.TokenEnv = c.Repos[i].TokenEnv
			}
			c.Repos[i] = entry
			c.Normalize()
			return nil
		}
	}
	c.Repos = append(c.Repos, entry)
	c.Normalize()
	return nil
}

var (
	sshRemoteRe   = regexp.MustCompile(`^(?:ssh://)?[^@]+@([^:/]+)(?::\d+)?[:/]([^/]+/[^/]+?)(?:\.git)?/?$`)
	httpsRemoteRe = regexp.MustCompile(`^https?://(?:[^@/]+@)?([^/]+)/([^/]+/[^/]+?)(?:\.git)?/?$`)
)

// parseGitRemote extracts (host, owner/repo) from SSH or HTTPS git remotes
// across github.com, GitHub Enterprise Server (e.g. github.comcast.com), and Gitea.
func parseGitRemote(raw string) (host string, slug string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", false
	}
	if m := httpsRemoteRe.FindStringSubmatch(raw); len(m) == 3 {
		return strings.ToLower(m[1]), strings.TrimSuffix(m[2], ".git"), true
	}
	if m := sshRemoteRe.FindStringSubmatch(raw); len(m) == 3 {
		return strings.ToLower(m[1]), strings.TrimSuffix(m[2], ".git"), true
	}
	return "", "", false
}

func defaultAPIForHost(host string) (prov string, baseURL string) {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "github.com" {
		return provider.KindGitHub, "https://api.github.com"
	}
	if strings.Contains(h, "gitea") || strings.Contains(h, "forgejo") {
		return provider.KindGitea, "https://" + h
	}
	// Default enterprise git hosts (e.g. github.yourcorp.com) to GitHub Enterprise API v3.
	return provider.KindGitHub, "https://" + h + "/api/v3"
}

func (c *ServerConfig) matchAccountForRemote(host, owner string) (Account, bool) {
	for _, a := range c.Accounts {
		if !strings.EqualFold(a.Name, owner) && !strings.EqualFold(a.ID, owner) {
			continue
		}
		if host == "github.com" && (a.BaseURL == "" || strings.Contains(strings.ToLower(a.BaseURL), "github.com")) {
			return a, true
		}
		if host != "" && strings.Contains(strings.ToLower(a.BaseURL), host) {
			return a, true
		}
	}
	return Account{}, false
}

type tsctlReposFile struct {
	Repos []struct {
		Key     string `yaml:"key"`
		Path    string `yaml:"path"`
		Remote  string `yaml:"remote"`
		Branch  string `yaml:"branch"`
		Owner   string `yaml:"owner"`
		Group   string `yaml:"group"`
		Purpose string `yaml:"purpose"`
	} `yaml:"repos"`
}

// SyncFromSources imports repos from an optional repos.yaml and scans configured local git roots.
func (c *ServerConfig) SyncFromSources() (importedYAML int, importedScan int) {
	if p := strings.TrimSpace(c.TsctlReposYAML); p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			var rf tsctlReposFile
			if yaml.Unmarshal(raw, &rf) == nil {
				for _, r := range rf.Repos {
					host, slug, ok := parseGitRemote(r.Remote)
					if !ok {
						continue
					}
					parts := strings.SplitN(slug, "/", 2)
					acct, matched := c.matchAccountForRemote(host, parts[0])
					if !matched {
						prov, baseURL := defaultAPIForHost(host)
						acctID := strings.ToLower(parts[0])
						if host != "github.com" {
							acctID = strings.ToLower(host + "-" + parts[0])
						}
						acct = Account{ID: acctID, Name: parts[0], Kind: "org", Provider: prov, BaseURL: baseURL}
						_ = c.UpsertAccount(acct)
					}
					group := strings.TrimSpace(r.Group)
					_ = c.UpsertRepo(RepoEntry{
						Slug:          slug,
						AccountID:     acct.ID,
						Name:          parts[1],
						Group:         group,
						Provider:      acct.Provider,
						BaseURL:       acct.BaseURL,
						TokenEnv:      acct.TokenEnv,
						LocalPath:     r.Path,
						RepoKey:       r.Key,
						DefaultBranch: r.Branch,
						Purpose:       r.Purpose,
						Source:        "tsctl-repos-yaml",
						Enabled:       true,
					})
					importedYAML++
				}
			}
		}
	}

	autoRegister := len(c.Accounts) == 0
	for _, root := range c.LocalScanRoots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		baseDepth := strings.Count(filepath.Clean(root), string(os.PathSeparator))
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" || name == ".venv" || name == "venv" || name == "target" || name == "out" || name == "dist" || strings.Contains(strings.ToLower(name), "worktree") {
				return filepath.SkipDir
			}
			depth := strings.Count(filepath.Clean(path), string(os.PathSeparator)) - baseDepth
			if depth > 4 {
				return filepath.SkipDir
			}
			if _, serr := os.Stat(filepath.Join(path, ".git")); serr == nil {
				cmd := exec.Command("git", "-C", path, "remote", "get-url", "origin")
				if out, gerr := cmd.Output(); gerr == nil {
					host, slug, ok := parseGitRemote(string(out))
					if ok {
						parts := strings.SplitN(slug, "/", 2)
						acct, matched := c.matchAccountForRemote(host, parts[0])
						if !matched && autoRegister {
							prov, baseURL := defaultAPIForHost(host)
							acctID := strings.ToLower(parts[0])
							if host != "github.com" {
								acctID = strings.ToLower(host + "-" + parts[0])
							}
							acct = Account{ID: acctID, Name: parts[0], Kind: "org", Provider: prov, BaseURL: baseURL}
							_ = c.UpsertAccount(acct)
							matched = true
						}
						if matched {
							existing, had := c.RepoBySlug(slug)
							if !had || existing.LocalPath == "" {
								_ = c.UpsertRepo(RepoEntry{
									Slug:      slug,
									AccountID: acct.ID,
									Name:      parts[1],
									Provider:  acct.Provider,
									BaseURL:   acct.BaseURL,
									TokenEnv:  acct.TokenEnv,
									LocalPath: path,
									RepoKey:   parts[1],
									Source:    "local-scan",
									Enabled:   true,
								})
								importedScan++
							}
						}
					}
				}
				return filepath.SkipDir
			}
			return nil
		})
	}
	c.Normalize()
	return importedYAML, importedScan
}
