package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jmh-devel/kanban/internal/cache"
	"github.com/jmh-devel/kanban/internal/provider"
	"github.com/jmh-devel/kanban/internal/registry"
	"github.com/jmh-devel/kanban/internal/web"
)

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
	dirty     = "false"
)

func main() {
	var (
		configPath  = flag.String("config", registry.DefaultConfigPath(), "Path to structured server.json registry")
		addr        = flag.String("addr", "", "Listen address override (defaults to server.json listen_addr)")
		scanRoots   = flag.String("scan-root", "", "Comma-separated local directories to scan for git repos (persisted into server.json)")
		reposYAML   = flag.String("repos-yaml", "", "Optional path to a repos.yaml file to import (persisted into server.json)")
		ttlSeconds  = flag.Int("ttl", 0, "Cache TTL seconds override (defaults to server.json cache_ttl_seconds)")
		syncOnStart = flag.Bool("sync-on-start", true, "Sync repos.yaml and local git roots on startup")
		initOnly    = flag.Bool("init-only", false, "Initialize/sync server.json and exit without starting HTTP server")
		showVersion = flag.Bool("version", false, "Print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("kanband %s (commit=%s built=%s dirty=%s)\n", version, commit, buildDate, dirty)
		return
	}

	cfg, err := registry.LoadOrInit(*configPath)
	if err != nil {
		log.Fatalf("load config %s: %v", *configPath, err)
	}
	if strings.TrimSpace(*reposYAML) != "" {
		cfg.TsctlReposYAML = strings.TrimSpace(*reposYAML)
	}
	if strings.TrimSpace(*scanRoots) != "" {
		existing := map[string]bool{}
		for _, r := range cfg.LocalScanRoots {
			existing[r] = true
		}
		for _, part := range strings.Split(*scanRoots, ",") {
			p := strings.TrimSpace(part)
			if p != "" && !existing[p] {
				cfg.LocalScanRoots = append(cfg.LocalScanRoots, p)
				existing[p] = true
			}
		}
	}
	if *syncOnStart {
		yCount, sCount := cfg.SyncFromSources()
		if err := registry.Save(*configPath, cfg); err != nil {
			log.Printf("warning: failed to persist synced config %s: %v", *configPath, err)
		} else {
			log.Printf("catalog synced: %d accounts, %d repos (yaml=%d local-scan=%d)", len(cfg.Accounts), len(cfg.Repos), yCount, sCount)
		}
	}
	if *initOnly {
		fmt.Printf("Initialized %s with %d accounts and %d repos\n", *configPath, len(cfg.Accounts), len(cfg.Repos))
		return
	}

	if *ttlSeconds > 0 {
		cfg.CacheTTLSeconds = *ttlSeconds
	}
	if envCacheDir := strings.TrimSpace(os.Getenv("KANBAN_CACHE_DIR")); envCacheDir != "" {
		cfg.CacheDir = envCacheDir
	}
	if envTsctlURL := strings.TrimSpace(os.Getenv("KANBAN_TSCTL_SERVER_URL")); envTsctlURL != "" {
		cfg.TsctlServerURL = envTsctlURL
	}
	listenAddr := strings.TrimSpace(*addr)
	if listenAddr == "" {
		listenAddr = strings.TrimSpace(os.Getenv("KANBAN_LISTEN_ADDR"))
	}
	if listenAddr == "" {
		listenAddr = cfg.ListenAddr
	}

	router := provider.NewDefaultRouter()
	boardCache := cache.NewBoardCache(cfg.CacheDir, time.Duration(cfg.CacheTTLSeconds)*time.Second, router)
	hub, err := web.NewHubServer(*configPath, cfg, router, boardCache)
	if err != nil {
		log.Fatalf("init hub server: %v", err)
	}
	authCfg := web.AuthConfigFromEnv()
	hub.SetAuthConfig(authCfg)
	if authCfg.ProtectedMode {
		log.Printf("kanband protected mode enabled (login_url=%s allowed_hosts=%v)", authCfg.LoginURL, authCfg.AllowedHosts)
	}

	if err := hub.Serve(listenAddr); err != nil {
		fmt.Fprintf(os.Stderr, "kanband error: %v\n", err)
		os.Exit(1)
	}
}
