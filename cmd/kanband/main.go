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
		ttlSeconds  = flag.Int("ttl", 0, "Cache TTL seconds override (defaults to server.json cache_ttl_seconds)")
		syncOnStart = flag.Bool("sync-on-start", true, "Sync tsctl repos.yaml and local git roots on startup")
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
	listenAddr := strings.TrimSpace(*addr)
	if listenAddr == "" {
		listenAddr = cfg.ListenAddr
	}

	router := provider.NewDefaultRouter()
	boardCache := cache.NewBoardCache(cfg.CacheDir, time.Duration(cfg.CacheTTLSeconds)*time.Second, router)
	hub, err := web.NewHubServer(*configPath, cfg, router, boardCache)
	if err != nil {
		log.Fatalf("init hub server: %v", err)
	}

	if err := hub.Serve(listenAddr); err != nil {
		fmt.Fprintf(os.Stderr, "kanband error: %v\n", err)
		os.Exit(1)
	}
}
