package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"yt-engine/internal/crawler"
	"yt-engine/internal/innertube"
	"yt-engine/internal/proxy"
	"yt-engine/internal/server"
)

const version = "1.0.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	cmd := os.Args[1]
	switch cmd {
	case "serve":
		runServe(os.Args[2:])
	case "crawl":
		runCrawl(os.Args[2:])
	case "probe":
		runProbe(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Printf("yt-engine %s\n", version)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage: yt-engine <serve|crawl|probe|version> [flags]")
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:7801", "Localhost listen address")
	proxiesFile := fs.String("proxies", proxy.DefaultProxiesFile, "Path to datacenter proxies file")
	maxInflight := fs.Int("max-inflight", proxy.DefaultMaxInflightPerProxy, "Max concurrent requests per proxy")
	skipProbe := fs.Bool("no-probe", false, "Disable background player capability probing")
	_ = fs.Parse(args)

	pool, err := proxy.NewPool(proxy.Config{
		ProxiesFile:         *proxiesFile,
		MaxInflightPerProxy: *maxInflight,
		AllowDirectIfEmpty:  false,
	})
	if err != nil {
		log.Fatalf("failed to initialize proxy pool: %v", err)
	}
	defer pool.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if !*skipProbe && pool.SlotCount() > 0 {
		pool.StartBackgroundProber(ctx, func(kind string, summary map[string]int) {
			log.Printf("proxy probe (%s): probed=%d player_ok=%d player_blocked=%d network_failed=%d",
				kind, summary["probed"], summary["player_ok"], summary["player_blocked"], summary["network_failed"])
		})
	}

	svc := innertube.NewService(pool)
	if err := server.ListenAndServe(ctx, *listen, pool, svc); err != nil {
		log.Fatalf("server error: %v", err)
	}
}

func runCrawl(args []string) {
	fs := flag.NewFlagSet("crawl", flag.ExitOnError)
	proxiesFile := fs.String("proxies", proxy.DefaultProxiesFile, "Path to datacenter proxies file")
	dbURL := fs.String("db-url", "", "Postgres connection URL (defaults to DATABASE_URL)")
	maxNiches := fs.Int("max-niches", 210, "Maximum number of niches to crawl")
	channelsPerNiche := fs.Int("channels-per-niche", 25, "Target channels per niche")
	videosPerChannel := fs.Int("videos-per-channel", 30, "Recent videos per channel")
	concurrency := fs.Int("concurrency", 24, "Concurrent channel workers")
	skipFreshHours := fs.Int("skip-fresh-hours", 12, "Skip channels indexed within N hours (0 = refresh all)")
	paceMs := fs.Int("pace-ms", 60, "Per-worker gentle pacing delay in ms")
	fetchAbout := fs.Bool("fetch-about", true, "Fetch channel About modal for total views and country")
	_ = fs.Parse(args)

	dsn := *dbURL
	if dsn == "" {
		dsn = proxy.LookupEnvSecret("DATABASE_URL")
	}
	if dsn == "" {
		log.Fatal("missing database URL (pass --db-url or set DATABASE_URL)")
	}

	// Crawler strictly uses the general datacenter proxy lane, never residential.
	pool, err := proxy.NewPool(proxy.Config{
		ProxiesFile:         *proxiesFile,
		DisableResidential:  true,
		MaxInflightPerProxy: proxy.DefaultMaxInflightPerProxy,
		AllowDirectIfEmpty:  false,
	})
	if err != nil {
		log.Fatalf("failed to initialize proxy pool: %v", err)
	}
	defer pool.Close()

	if pool.SlotCount() == 0 {
		log.Fatal("refusing to crawl with zero datacenter proxies loaded")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	svc := innertube.NewService(pool)
	summary, err := crawler.Run(ctx, pool, svc, crawler.Config{
		DatabaseURL:      dsn,
		MaxNiches:        *maxNiches,
		ChannelsPerNiche: *channelsPerNiche,
		VideosPerChannel: *videosPerChannel,
		Concurrency:      *concurrency,
		SkipFreshHours:   *skipFreshHours,
		PaceMs:           *paceMs,
		FetchAbout:       *fetchAbout,
	})
	if err != nil {
		log.Fatalf("crawl failed: %v", err)
	}
	out, _ := json.MarshalIndent(summary, "", "  ")
	fmt.Println(string(out))
}

func runProbe(args []string) {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	proxiesFile := fs.String("proxies", proxy.DefaultProxiesFile, "Path to datacenter proxies file")
	concurrency := fs.Int("concurrency", 20, "Probe concurrency")
	_ = fs.Parse(args)

	pool, err := proxy.NewPool(proxy.Config{
		ProxiesFile:        *proxiesFile,
		AllowDirectIfEmpty: false,
	})
	if err != nil {
		log.Fatalf("failed to initialize proxy pool: %v", err)
	}
	defer pool.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	summary := pool.ProbeSlots(ctx, false, *concurrency)
	out, _ := json.MarshalIndent(map[string]any{
		"summary": summary,
		"metrics": pool.Metrics(false),
	}, "", "  ")
	fmt.Println(string(out))
}
