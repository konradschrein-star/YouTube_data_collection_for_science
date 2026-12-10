package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"yt-crawler/crawler"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			*s = append(*s, trimmed)
		}
	}
	return nil
}

func main() {
	var (
		seeds       stringList
		outDir      string
		region      string
		lang        string
		maxRequests int
		maxMB       float64
		maxDepth    int
		channelHop  bool
		delay       time.Duration
		proxyList   string
		proxySticky time.Duration
		quiet       bool
	)

	flag.Var(&seeds, "seed", "Starting seed (repeatable): 'homepage', a video ID/URL, or a UC... channel ID/URL (default: homepage)")
	flag.StringVar(&outDir, "out", "./out", "Output directory for JSONL, CSV, and summary.json")
	flag.StringVar(&region, "region", "US", "YouTube region code (gl), e.g. US or DE")
	flag.StringVar(&lang, "lang", "en", "YouTube language code (hl), e.g. en or de")
	flag.IntVar(&maxRequests, "max-requests", 50, "Maximum number of InnerTube HTTP requests")
	flag.Float64Var(&maxMB, "max-mb", 50, "Maximum wire traffic budget in megabytes (RX + TX)")
	flag.IntVar(&maxDepth, "max-depth", 3, "Maximum crawl depth from seeds (0 = unlimited)")
	flag.BoolVar(&channelHop, "channel-hop", true, "Also enqueue discovered channels' /videos tab")
	flag.DurationVar(&delay, "delay", 200*time.Millisecond, "Delay between requests (e.g. 200ms, 1s, 0s)")
	flag.StringVar(&proxyList, "proxy", "", "Optional proxy URL(s), space- or comma-separated (http, https, socks5, socks5h); falls back to YT_CRAWLER_PROXIES env var")
	flag.DurationVar(&proxySticky, "proxy-sticky", 0, "Keep the same proxy for this duration instead of round-robin per request")
	flag.BoolVar(&quiet, "quiet", false, "Suppress per-request progress logs")

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "yt-crawler — minimal breadth-first YouTube InnerTube discovery crawler\n\nUsage:\n  yt-crawler [flags]\n\nExamples:\n  yt-crawler --seed homepage --max-requests 20 --out ./run1\n  yt-crawler --seed dQw4w9WgXcQ --max-requests 100 --max-mb 50\n  yt-crawler --seed homepage --proxy socks5h://user:pass@host:port --max-mb 200\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	proxyFlagSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "proxy" {
			proxyFlagSet = true
		}
	})
	if !proxyFlagSet {
		proxyList = os.Getenv("YT_CRAWLER_PROXIES")
	}

	if len(seeds) == 0 {
		seeds = stringList{crawler.HomepageSeed}
	}

	normalized := make([]string, 0, len(seeds))
	for _, raw := range seeds {
		keys, err := crawler.NormalizeSeed(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(2)
		}
		normalized = append(normalized, keys...)
	}

	var transport crawler.Transport
	if strings.TrimSpace(proxyList) != "" {
		var err error
		transport, err = crawler.NewProxyTransport(proxyList, proxySticky)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid --proxy value: %v\n", err)
			os.Exit(2)
		}
	} else {
		transport = crawler.NewDirectTransport()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := crawler.Config{
		Seeds:        normalized,
		Region:       strings.ToUpper(strings.TrimSpace(region)),
		Language:     strings.TrimSpace(lang),
		MaxRequests:  maxRequests,
		MaxMegabytes: maxMB,
		MaxDepth:     maxDepth,
		ChannelHop:   channelHop,
		Delay:        delay,
	}

	if !quiet {
		cfg.OnProgress = func(p crawler.Progress) {
			mb := float64(p.BytesRX+p.BytesTX) / 1_000_000
			fmt.Fprintf(os.Stderr, "[req %d/%d ok=%d 429=%d] videos=%d channels=%d queue=%d traffic=%.2fMB key=%s\n",
				p.RequestsSent, maxRequests, p.RequestsOK, p.Requests429,
				p.VideosFound, p.Channels, p.QueueLength, mb, p.CurrentKey)
		}
	}

	result, err := crawler.Run(ctx, crawler.Fetcher{Transport: transport}, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if err := crawler.WriteOutput(outDir, result); err != nil {
		fmt.Fprintf(os.Stderr, "error writing output: %v\n", err)
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "done (%s): %d videos, %d channels, %d/%d requests OK, %.2f MB -> %s\n",
		result.Summary.StopReason,
		result.Summary.VideosFound,
		result.Summary.ChannelsFound,
		result.Summary.RequestsOK,
		result.Summary.RequestsSent,
		float64(result.Summary.BytesRX+result.Summary.BytesTX)/1_000_000,
		outDir,
	)
}
