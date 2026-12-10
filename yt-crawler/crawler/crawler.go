package crawler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	localePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Z][a-z]{3})?(-([A-Z]{2}|[0-9]{3}))?$`)
	regionPattern = regexp.MustCompile(`^[A-Z]{2}$`)
)

// Config controls a single breadth-first YouTube InnerTube crawl run.
type Config struct {
	Seeds            []string
	Region           string
	Language         string
	MaxRequests      int
	MaxMegabytes     float64
	MaxDepth         int // 0 means unlimited depth
	ChannelHop       bool
	Delay            time.Duration
	TransientLimit   int
	TransientBackoff time.Duration
	OnProgress       func(Progress)
}

// Progress reports live counters after each request.
type Progress struct {
	RequestsSent int
	RequestsOK   int
	Requests429  int
	VideosFound  int
	Channels     int
	QueueLength  int
	BytesRX      int64
	BytesTX      int64
	CurrentKey   string
}

// Summary describes the outcome of a completed or interrupted crawl run.
type Summary struct {
	StopReason    string `json:"stopReason"`
	StartedAt     string `json:"startedAt"`
	FinishedAt    string `json:"finishedAt"`
	RequestsSent  int    `json:"requestsSent"`
	RequestsOK    int    `json:"requestsOk"`
	Requests429   int    `json:"requests429"`
	VideosFound   int    `json:"videosFound"`
	ChannelsFound int    `json:"channelsFound"`
	QueuePending  int    `json:"queuePending"`
	BytesRX       int64  `json:"bytesRx"`
	BytesTX       int64  `json:"bytesTx"`
}

// Result contains the deduplicated videos, channels, and run summary.
type Result struct {
	Summary  Summary
	Videos   []VideoRecord
	Channels []ChannelRecord
}

// NormalizeSeed converts a YouTube URL, raw video ID, channel ID, or "homepage"
// into one or more canonical seed keys.
func NormalizeSeed(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty seed")
	}
	if strings.EqualFold(s, HomepageSeed) {
		return []string{HomepageSeed}, nil
	}
	if ValidSeedKey(s) {
		return []string{s}, nil
	}
	if ValidChannelID(s) {
		return []string{s + "/videos", s + "/shorts"}, nil
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("invalid seed URL %q: %w", raw, err)
		}
		if v := u.Query().Get("v"); ValidVideoID(v) {
			return []string{v}, nil
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 2 && (parts[0] == "shorts" || parts[0] == "embed" || parts[0] == "live") && ValidVideoID(parts[1]) {
			return []string{parts[1]}, nil
		}
		if len(parts) == 1 && strings.EqualFold(u.Host, "youtu.be") && ValidVideoID(parts[0]) {
			return []string{parts[0]}, nil
		}
		if len(parts) >= 2 && parts[0] == "channel" && ValidChannelID(parts[1]) {
			if len(parts) >= 3 && (parts[2] == "videos" || parts[2] == "shorts") {
				return []string{parts[1] + "/" + parts[2]}, nil
			}
			return []string{parts[1] + "/videos", parts[1] + "/shorts"}, nil
		}
	}
	return nil, fmt.Errorf("unsupported seed %q (use 'homepage', a video ID/URL, or a UC... channel ID/URL)", raw)
}

func (c Config) validate() error {
	if len(c.Seeds) == 0 {
		return errors.New("at least one seed is required")
	}
	for _, s := range c.Seeds {
		if !ValidSeedKey(s) {
			return fmt.Errorf("invalid seed key %q", s)
		}
	}
	if !regionPattern.MatchString(c.Region) {
		return fmt.Errorf("invalid region %q (expected 2-letter uppercase code like US or DE)", c.Region)
	}
	if !localePattern.MatchString(c.Language) {
		return fmt.Errorf("invalid language %q (expected BCP-47 code like en or de)", c.Language)
	}
	if c.MaxRequests < 1 {
		return errors.New("max-requests must be >= 1")
	}
	if c.MaxMegabytes <= 0 {
		return errors.New("max-mb must be > 0")
	}
	if c.MaxDepth < 0 {
		return errors.New("max-depth must be >= 0")
	}
	return nil
}

type queueItem struct {
	key   string
	depth int
}

// Run executes a breadth-first (FIFO) crawl starting from cfg.Seeds.
func Run(ctx context.Context, fetcher Fetcher, cfg Config) (Result, error) {
	if err := cfg.validate(); err != nil {
		return Result{}, err
	}

	startedAt := time.Now().UTC()
	maxBytes := int64(cfg.MaxMegabytes * 1_000_000)
	transientLimit := cfg.TransientLimit
	if transientLimit <= 0 {
		transientLimit = 10
	}
	transientBackoff := cfg.TransientBackoff
	if transientBackoff <= 0 {
		transientBackoff = 500 * time.Millisecond
	}

	queue := make([]queueItem, 0, len(cfg.Seeds))
	enqueued := make(map[string]bool, len(cfg.Seeds))
	enqueue := func(key string, depth int) {
		if enqueued[key] {
			return
		}
		if cfg.MaxDepth > 0 && depth > cfg.MaxDepth {
			return
		}
		enqueued[key] = true
		queue = append(queue, queueItem{key: key, depth: depth})
	}
	for _, seed := range cfg.Seeds {
		enqueue(seed, 0)
	}

	videos := map[string]VideoRecord{}
	channels := map[string]ChannelRecord{}

	var (
		requestsSent    int
		requestsOK      int
		requests429     int
		bytesRX         int64
		bytesTX         int64
		consecutiveErrs int
		retryAfter      time.Time
		stopReason      = "queue_exhausted"
	)

	for len(queue) > 0 {
		if ctx.Err() != nil {
			stopReason = "cancelled"
			break
		}
		remainingBytes := maxBytes - (bytesRX + bytesTX)
		if remainingBytes <= 0 {
			stopReason = "byte_budget_reached"
			break
		}
		if requestsSent >= cfg.MaxRequests {
			stopReason = "max_requests_reached"
			break
		}

		if wait := time.Until(retryAfter); wait > 0 {
			if err := sleepContext(ctx, wait); err != nil {
				stopReason = "cancelled"
				break
			}
		} else if requestsSent > 0 && cfg.Delay > 0 {
			if err := sleepContext(ctx, cfg.Delay); err != nil {
				stopReason = "cancelled"
				break
			}
		}

		item := queue[0]
		queue = queue[1:]

		requestsSent++
		page, resp, fetchErr := fetcher.Fetch(ctx, item.key, cfg.Region, cfg.Language, remainingBytes)
		bytesRX += resp.BytesRX
		bytesTX += resp.BytesTX

		if resp.Status == http.StatusOK && resp.Complete {
			requestsOK++
			consecutiveErrs = 0
		}
		if resp.Status == http.StatusTooManyRequests {
			requests429++
			backoff := min(max(2*time.Second, resp.RetryAfter), 5*time.Minute)
			retryAfter = time.Now().Add(backoff)
			queue = append([]queueItem{item}, queue...)
			if cfg.OnProgress != nil {
				cfg.OnProgress(Progress{
					RequestsSent: requestsSent,
					RequestsOK:   requestsOK,
					Requests429:  requests429,
					VideosFound:  len(videos),
					Channels:     len(channels),
					QueueLength:  len(queue),
					BytesRX:      bytesRX,
					BytesTX:      bytesTX,
					CurrentKey:   item.key,
				})
			}
			continue
		}

		now := time.Now().UTC().Format(time.RFC3339)

		if errors.Is(fetchErr, ErrProxyAuth) {
			stopReason = "proxy_auth_failed"
			break
		}

		if errors.Is(fetchErr, ErrProxyTransient) {
			consecutiveErrs++
			// Put item back at the front so transient errors can be retried once backoff passes.
			queue = append([]queueItem{item}, queue...)
			if consecutiveErrs >= transientLimit {
				stopReason = "transient_error_limit_reached"
				break
			}
			wait := min(transientBackoff<<min(consecutiveErrs-1, 4), 10*time.Second)
			if err := sleepContext(ctx, wait); err != nil {
				stopReason = "cancelled"
				break
			}
			continue
		}

		// Record any discovered cards even if the seed itself was unavailable (e.g. deleted video with sidebar cards).
		sourceRef := sourceURL(item.key)

		chIDs := sortedChannelKeys(page.Channels)
		for _, id := range chIDs {
			ch := page.Channels[id]
			ch.DiscoveredFrom = sourceRef
			ch.FetchedAt = now
			mergeChannel(channels, ch)
			if cfg.ChannelHop && !strings.HasPrefix(item.key, id+"/") {
				enqueue(id+"/videos", item.depth+1)
			}
		}

		vidIDs := sortedVideoKeys(page.Videos)
		for _, id := range vidIDs {
			v := page.Videos[id]
			v.DiscoveredFrom = sourceRef
			v.Depth = item.depth
			if id != item.key {
				v.Depth = item.depth + 1
			}
			v.FetchedAt = now
			mergeVideo(videos, v)
			if id != item.key {
				enqueue(id, item.depth+1)
			}
		}

		if cfg.OnProgress != nil {
			cfg.OnProgress(Progress{
				RequestsSent: requestsSent,
				RequestsOK:   requestsOK,
				Requests429:  requests429,
				VideosFound:  len(videos),
				Channels:     len(channels),
				QueueLength:  len(queue),
				BytesRX:      bytesRX,
				BytesTX:      bytesTX,
				CurrentKey:   item.key,
			})
		}

		if errors.Is(fetchErr, ErrBudgetReached) {
			stopReason = "byte_budget_reached"
			break
		}
	}

	videoSlice := make([]VideoRecord, 0, len(videos))
	for _, id := range sortedVideoKeys(videos) {
		videoSlice = append(videoSlice, videos[id])
	}
	channelSlice := make([]ChannelRecord, 0, len(channels))
	for _, id := range sortedChannelKeys(channels) {
		channelSlice = append(channelSlice, channels[id])
	}

	return Result{
		Summary: Summary{
			StopReason:    stopReason,
			StartedAt:     startedAt.Format(time.RFC3339),
			FinishedAt:    time.Now().UTC().Format(time.RFC3339),
			RequestsSent:  requestsSent,
			RequestsOK:    requestsOK,
			Requests429:   requests429,
			VideosFound:   len(videoSlice),
			ChannelsFound: len(channelSlice),
			QueuePending:  len(queue),
			BytesRX:       bytesRX,
			BytesTX:       bytesTX,
		},
		Videos:   videoSlice,
		Channels: channelSlice,
	}, nil
}

func sourceURL(key string) string {
	if ValidVideoID(key) {
		return "https://www.youtube.com/watch?v=" + key
	}
	if key == HomepageSeed {
		return "https://www.youtube.com/"
	}
	return "https://www.youtube.com/channel/" + key
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func sortedVideoKeys(m map[string]VideoRecord) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedChannelKeys(m map[string]ChannelRecord) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
