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
