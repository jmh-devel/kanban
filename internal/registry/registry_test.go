package registry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jmh-devel/kanban/internal/provider"
)

func TestServerConfigSaveLoadAndYAMLImport(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "repos.yaml")
	yamlContent := `repos:
  - key: dagobah-infra
    path: /data/src/tacitsoft/infrastructure/dagobah-infra
    remote: https://github.com/tacitness/dagobah-infra.git
    branch: main
    purpose: Core infra
  - key: kanban
    path: /data/src/tacitsoft/infrastructure/kanban
    remote: git@github.com:jmh-devel/kanban.git
    branch: main
    purpose: Board CLI
`
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultServerConfig()
	cfg.TsctlReposYAML = yamlPath
	cfg.LocalScanRoots = nil
	nYAML, _ := cfg.SyncFromSources()
	if nYAML != 2 {
		t.Fatalf("expected 2 YAML imports, got %d", nYAML)
	}
	if err := cfg.UpsertAccount(Account{
		ID: "gitea-tacitsoft", Name: "tacitness", Kind: "org", Provider: provider.KindGitea,
		BaseURL: "https://gitea.tacitsoft.dev", TokenEnv: "GITEA_TOKEN",
	}); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "server.json")
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadOrInit(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.RepoBySlug("tacitness/dagobah-infra"); !ok {
		t.Fatalf("expected tacitness/dagobah-infra in loaded config")
	}
	if _, ok := loaded.AccountByID("gitea-tacitsoft"); !ok {
		t.Fatalf("expected gitea-tacitsoft account in loaded config")
	}
}

func TestDefaultConfigIsPortableAndSupportsGHESAndGroups(t *testing.T) {
	t.Setenv("KANBAND_SCAN_ROOTS", "")
	t.Setenv("KANBAND_REPOS_YAML", "")
	t.Setenv("KANBAND_TSCTL_URL", "")

	cfg := DefaultServerConfig()
	if len(cfg.Accounts) != 0 || len(cfg.Repos) != 0 {
		t.Fatalf("expected clean default config with zero hardcoded orgs, got %d accounts / %d repos", len(cfg.Accounts), len(cfg.Repos))
	}

	host, slug, ok := parseGitRemote("git@github.corp.example.com:platform-org/service-a.git")
	if !ok || host != "github.corp.example.com" || slug != "platform-org/service-a" {
		t.Fatalf("parseGitRemote GHES SSH failed: ok=%v host=%q slug=%q", ok, host, slug)
	}
	prov, base := defaultAPIForHost(host)
	if prov != provider.KindGitHub || base != "https://github.corp.example.com/api/v3" {
		t.Fatalf("unexpected GHES defaults: %q %q", prov, base)
	}

	if err := cfg.UpsertRepo(RepoEntry{
		Slug:      "platform-org/service-a",
		AccountID: "corp-platform",
		Group:     "Core Services",
		Provider:  provider.KindGitHub,
		BaseURL:   "https://github.corp.example.com/api/v3",
		TokenEnv:  "CORP_GH_TOKEN",
		Enabled:   true,
	}); err != nil {
		t.Fatal(err)
	}
	got, ok := cfg.RepoBySlug("platform-org/service-a")
	if !ok || got.Group != "Core Services" {
		t.Fatalf("expected repo group preserved, got %+v", got)
	}
}
