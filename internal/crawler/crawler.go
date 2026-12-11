package crawler

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"yt-engine/internal/innertube"
	"yt-engine/internal/proxy"
)

type Config struct {
	DatabaseURL      string
	MaxNiches        int
	ChannelsPerNiche int
	VideosPerChannel int
	Concurrency      int
	SkipFreshHours   int
	PaceMs           int
	FetchAbout       bool
}

type CrawlTask struct {
	ChannelID string
	Niche     NicheSpec
}

type Summary struct {
	NichesScanned   int     `json:"niches_scanned"`
	ChannelsQueued  int     `json:"channels_queued"`
	ChannelsCrawled int64   `json:"channels_crawled"`
	ChannelsSkipped int64   `json:"channels_skipped"`
	ChannelsFailed  int64   `json:"channels_failed"`
	VideosUpserted  int64   `json:"videos_upserted"`
	ElapsedSeconds  float64 `json:"elapsed_seconds"`
	VideosPerGB     float64 `json:"videos_per_gb"`
	GeneralBytesMB  float64 `json:"general_bytes_mb"`
	RateLimits      int64   `json:"rate_limits"`
	GoRSSMB         float64 `json:"go_rss_mb"`
}

func clampInt32(v int64) int32 {
	if v < 0 {
		return 0
	}
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(v)
}

func loadNiches(ctx context.Context, db *pgxpool.Pool, maxNiches int) ([]NicheSpec, error) {
	rows, err := db.Query(ctx, `
		SELECT slug, name, category, typical_rpm_low::float8, typical_rpm_high::float8, seed_queries, sub_niches
		FROM intel_niches
		ORDER BY typical_rpm_high DESC, slug ASC
		LIMIT $1
	`, maxNiches)
	if err != nil {
		return nil, fmt.Errorf("query intel_niches: %w", err)
	}
	defer rows.Close()

	niches := make([]NicheSpec, 0, maxNiches)
	for rows.Next() {
		var n NicheSpec
		var rawQueries, rawSubNiches []byte
		if err := rows.Scan(&n.Slug, &n.Name, &n.Category, &n.TypicalRPMLow, &n.TypicalRPMHigh, &rawQueries, &rawSubNiches); err != nil {
			return nil, fmt.Errorf("scan niche: %w", err)
		}
		_ = json.Unmarshal(rawQueries, &n.SeedQueries)
		_ = json.Unmarshal(rawSubNiches, &n.SubNiches)
		if len(n.SeedQueries) == 0 {
			n.SeedQueries = []string{n.Name}
		}
		niches = append(niches, n)
	}
	return niches, rows.Err()
}

func loadFreshChannels(ctx context.Context, db *pgxpool.Pool, freshHours int) (map[string]struct{}, error) {
	fresh := make(map[string]struct{})
	if freshHours <= 0 {
		return fresh, nil
	}
	rows, err := db.Query(ctx, `
		SELECT channel_id
		FROM intel_channels
		WHERE last_indexed_at > now() - ($1::int || ' hours')::interval
	`, freshHours)
	if err != nil {
		return fresh, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err == nil && cid != "" {
			fresh[cid] = struct{}{}
		}
	}
	return fresh, nil
}

func upsertChannelBatch(ctx context.Context, db *pgxpool.Pool, ch ScoredChannel, videos []ScoredVideo) error {
	batch := &pgx.Batch{}

	monJSON, _ := json.Marshal(ch.MonetizationMethods)
	if len(monJSON) == 0 {
		monJSON = []byte("[]")
	}
	tfJSON, _ := json.Marshal(ch.TitleFormats)
	if len(tfJSON) == 0 {
		tfJSON = []byte("[]")
	}

	var handlePtr, countryPtr, avatarPtr, nichePtr *string
	if ch.Handle != "" {
		h := ch.Handle
		handlePtr = &h
	}
	if ch.Country != "" {
		c := ch.Country
		countryPtr = &c
	}
	if ch.AvatarURL != "" {
		a := ch.AvatarURL
		avatarPtr = &a
	}
	if ch.NicheSlug != "" {
		ns := ch.NicheSlug
		nichePtr = &ns
	}

	batch.Queue(`
		INSERT INTO intel_channels (
			channel_id, handle, title, format, niche_slug,
			subscribers, total_views, video_count,
			avg_views_30d, median_views_30d,
			views_24h_delta, views_48h_delta, subs_7d_delta,
			est_monthly_rev_low, est_monthly_rev_high,
			monetization_methods, title_formats,
			country, avatar_url, last_indexed_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8,
			$9, $10,
			$11, $12, $13,
			$14, $15,
			$16::jsonb, $17::jsonb,
			$18, $19, now(), now()
		)
		ON CONFLICT (channel_id) DO UPDATE SET
			handle = COALESCE(EXCLUDED.handle, intel_channels.handle),
			title = CASE WHEN EXCLUDED.title <> '' THEN EXCLUDED.title ELSE intel_channels.title END,
			format = EXCLUDED.format,
			niche_slug = COALESCE(EXCLUDED.niche_slug, intel_channels.niche_slug),
			subscribers = CASE WHEN EXCLUDED.subscribers > 0 THEN EXCLUDED.subscribers ELSE intel_channels.subscribers END,
			total_views = CASE WHEN EXCLUDED.total_views > 0 THEN EXCLUDED.total_views ELSE intel_channels.total_views END,
			video_count = CASE WHEN EXCLUDED.video_count > 0 THEN EXCLUDED.video_count ELSE intel_channels.video_count END,
			avg_views_30d = CASE WHEN EXCLUDED.avg_views_30d > 0 THEN EXCLUDED.avg_views_30d ELSE intel_channels.avg_views_30d END,
			median_views_30d = CASE WHEN EXCLUDED.median_views_30d > 0 THEN EXCLUDED.median_views_30d ELSE intel_channels.median_views_30d END,
			views_24h_delta = CASE WHEN EXCLUDED.views_24h_delta > 0 THEN EXCLUDED.views_24h_delta ELSE intel_channels.views_24h_delta END,
			views_48h_delta = CASE WHEN EXCLUDED.views_48h_delta > 0 THEN EXCLUDED.views_48h_delta ELSE intel_channels.views_48h_delta END,
			subs_7d_delta = CASE WHEN EXCLUDED.subs_7d_delta > 0 THEN EXCLUDED.subs_7d_delta ELSE intel_channels.subs_7d_delta END,
			est_monthly_rev_low = CASE WHEN EXCLUDED.est_monthly_rev_low > 0 THEN EXCLUDED.est_monthly_rev_low ELSE intel_channels.est_monthly_rev_low END,
			est_monthly_rev_high = CASE WHEN EXCLUDED.est_monthly_rev_high > 0 THEN EXCLUDED.est_monthly_rev_high ELSE intel_channels.est_monthly_rev_high END,
			monetization_methods = CASE WHEN jsonb_array_length(EXCLUDED.monetization_methods) > 0 THEN EXCLUDED.monetization_methods ELSE intel_channels.monetization_methods END,
			title_formats = CASE WHEN jsonb_array_length(EXCLUDED.title_formats) > 0 THEN EXCLUDED.title_formats ELSE intel_channels.title_formats END,
			country = COALESCE(EXCLUDED.country, intel_channels.country),
			avatar_url = COALESCE(EXCLUDED.avatar_url, intel_channels.avatar_url),
			last_indexed_at = now(),
			updated_at = now()
	`,
		ch.ChannelID, handlePtr, ch.Title, ch.Format, nichePtr,
		ch.Subscribers, ch.TotalViews, clampInt32(ch.VideoCount),
		ch.AvgViews30d, ch.MedianViews30d,
		ch.Views24hDelta, ch.Views48hDelta, ch.Subs7dDelta,
		ch.EstMonthlyRevLow, ch.EstMonthlyRevHigh,
		string(monJSON), string(tfJSON),
		countryPtr, avatarPtr,
	)

	// Conditional velocity snapshot (skip if <6h fresh)
	batch.Queue(`
		INSERT INTO intel_channel_snapshots (channel_id, subscribers, total_views, video_count)
		SELECT $1, $2, $3, $4
		WHERE NOT EXISTS (
			SELECT 1 FROM intel_channel_snapshots
			WHERE channel_id = $1 AND captured_at > now() - interval '6 hours'
		)
	`, ch.ChannelID, ch.Subscribers, ch.TotalViews, clampInt32(ch.VideoCount))

	for _, v := range videos {
		var tfPtr, vNichePtr, thumbPtr *string
		if v.TitleFormat != "" {
			s := v.TitleFormat
			tfPtr = &s
		}
		if v.NicheSlug != "" {
			s := v.NicheSlug
			vNichePtr = &s
		}
		if v.ThumbnailURL != "" {
			s := v.ThumbnailURL
			thumbPtr = &s
		}
		batch.Queue(`
			INSERT INTO intel_videos (
				video_id, channel_id, title, is_short, duration_s,
				views, likes, published_at, views_per_hour,
				channel_median_views, outlier_score, title_format,
				niche_slug, thumbnail_url, updated_at
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8, $9,
				$10, $11, $12,
				$13, $14, now()
			)
			ON CONFLICT (video_id) DO UPDATE SET
				channel_id = EXCLUDED.channel_id,
				title = EXCLUDED.title,
				is_short = EXCLUDED.is_short,
				duration_s = CASE WHEN EXCLUDED.duration_s > 0 THEN EXCLUDED.duration_s ELSE intel_videos.duration_s END,
				views = GREATEST(EXCLUDED.views, intel_videos.views),
				likes = GREATEST(EXCLUDED.likes, intel_videos.likes),
				published_at = COALESCE(EXCLUDED.published_at, intel_videos.published_at),
				views_per_hour = EXCLUDED.views_per_hour,
				channel_median_views = CASE WHEN EXCLUDED.channel_median_views > 0 THEN EXCLUDED.channel_median_views ELSE intel_videos.channel_median_views END,
				outlier_score = EXCLUDED.outlier_score,
				title_format = COALESCE(EXCLUDED.title_format, intel_videos.title_format),
				niche_slug = COALESCE(EXCLUDED.niche_slug, intel_videos.niche_slug),
				thumbnail_url = COALESCE(EXCLUDED.thumbnail_url, intel_videos.thumbnail_url),
				updated_at = now()
		`,
			v.VideoID, v.ChannelID, v.Title, v.IsShort, clampInt32(v.DurationS),
			v.Views, v.Likes, v.PublishedAt, v.ViewsPerHour,
			v.ChannelMedianViews, v.OutlierScore, tfPtr,
			vNichePtr, thumbPtr,
		)
	}

	br := db.SendBatch(ctx, batch)
	defer br.Close()

	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("batch exec item %d for %s: %w", i, ch.ChannelID, err)
		}
	}
	return nil
}

// Run executes the high-speed corpus crawl across niches using ONLY the general datacenter proxy lane.
func Run(ctx context.Context, pool *proxy.Pool, svc *innertube.Service, cfg Config) (*Summary, error) {
	if cfg.MaxNiches <= 0 {
		cfg.MaxNiches = 210
	}
	if cfg.ChannelsPerNiche <= 0 {
		cfg.ChannelsPerNiche = 25
	}
	if cfg.VideosPerChannel <= 0 {
		cfg.VideosPerChannel = 30
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 24
	}
	if cfg.PaceMs < 0 {
		cfg.PaceMs = 0
	}

	pgCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	pgCfg.MaxConns = int32(cfg.Concurrency + 4)
	if pgCfg.MaxConns > 32 {
		pgCfg.MaxConns = 32
	}
	pgCfg.MinConns = 2
	pgCfg.MaxConnLifetime = 30 * time.Minute

	db, err := pgxpool.NewWithConfig(ctx, pgCfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	defer db.Close()

	if err := db.Ping(ctx); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	niches, err := loadNiches(ctx, db, cfg.MaxNiches)
	if err != nil {
		return nil, err
	}
	freshSet, err := loadFreshChannels(ctx, db, cfg.SkipFreshHours)
	if err != nil {
		log.Printf("crawler: warning loading fresh channels: %v", err)
	}

	t0 := time.Now()
	log.Printf("crawler: starting across %d niches (target %d ch/niche, %d vids/ch, concurrency=%d, fresh_skipped=%d, proxies=%d)",
		len(niches), cfg.ChannelsPerNiche, cfg.VideosPerChannel, cfg.Concurrency, len(freshSet), pool.SlotCount())

	taskCh := make(chan CrawlTask, cfg.Concurrency*8)

	var (
		seenMu          sync.Mutex
		seenChannels    = make(map[string]struct{}, len(niches)*cfg.ChannelsPerNiche)
		channelsQueued  atomic.Int64
		channelsCrawled atomic.Int64
		channelsSkipped atomic.Int64
		channelsFailed  atomic.Int64
		videosUpserted  atomic.Int64
	)

	// Start channel crawler worker pool immediately so discovery streams straight into crawl + Postgres!
	var workerWG sync.WaitGroup
	for w := 0; w < cfg.Concurrency; w++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("crawler: recovered worker panic: %s", proxy.SanitizeError(fmt.Sprintf("%v", rec)))
				}
			}()
			for task := range taskCh {
				if ctx.Err() != nil {
					return
				}
				if cfg.PaceMs > 0 {
					select {
					case <-time.After(time.Duration(cfg.PaceMs) * time.Millisecond):
					case <-ctx.Done():
						return
					}
				}

				crawlRes, err := svc.FetchChannelAndVideosSingleRTT(ctx, task.ChannelID, cfg.VideosPerChannel, cfg.FetchAbout)
				if err != nil {
					channelsFailed.Add(1)
					continue
				}
				if len(crawlRes.Videos) == 0 && crawlRes.Subscribers == 0 {
					channelsSkipped.Add(1)
					continue
				}

				scoredCh, scoredVids := ScoreChannelAndVideos(
					crawlRes.ChannelID,
					crawlRes.Handle,
					crawlRes.Title,
					crawlRes.Country,
					crawlRes.AvatarURL,
					crawlRes.Subscribers,
					crawlRes.TotalViews,
					crawlRes.VideoCount,
					crawlRes.MonetizationSignals,
					crawlRes.Videos,
					task.Niche,
					time.Now().UTC(),
				)

				if err := upsertChannelBatch(ctx, db, scoredCh, scoredVids); err != nil {
					log.Printf("crawler: upsert error for %s: %v", task.ChannelID, err)
					channelsFailed.Add(1)
					continue
				}

				done := channelsCrawled.Add(1)
				vTotal := videosUpserted.Add(int64(len(scoredVids)))
				if done == 25 || done == 50 || done%100 == 0 {
					m := pool.Metrics(false)
					elapsed := time.Since(t0).Seconds()
					cpm := 0.0
					if elapsed > 0 {
						cpm = float64(done) / (elapsed / 60.0)
					}
					log.Printf(
						"crawler: progress channels=%d videos=%d failed=%d queued=%d cpm=%.1f wire_mb=%.2f videos_per_gb=%.0f 429s=%d rss_mb=%.1f",
						done, vTotal, channelsFailed.Load(), channelsQueued.Load(), cpm,
						m.GeneralBytesMB, m.VideosPerGB, m.RateLimits, m.GoRSSMB,
					)
				}
			}
		}()
	}

	// Producer: discover unique channels across niches in parallel (8 discovery goroutines)
	discoverConc := 8
	if cfg.Concurrency < discoverConc {
		discoverConc = cfg.Concurrency
	}
	nicheCh := make(chan NicheSpec, len(niches))
	for _, n := range niches {
		nicheCh <- n
	}
	close(nicheCh)

	var discWG sync.WaitGroup
	for d := 0; d < discoverConc; d++ {
		discWG.Add(1)
		go func() {
			defer discWG.Done()
			defer func() {
				if rec := recover(); rec != nil {
					log.Printf("crawler: recovered discovery panic: %s", proxy.SanitizeError(fmt.Sprintf("%v", rec)))
				}
			}()
			for niche := range nicheCh {
				if ctx.Err() != nil {
					return
				}
				foundForNiche := 0

				enqueue := func(cid string) bool {
					cid = strings.TrimSpace(cid)
					if !strings.HasPrefix(cid, "UC") || len(cid) != 24 {
						return false
					}
					if _, isFresh := freshSet[cid]; isFresh {
						channelsSkipped.Add(1)
						return false
					}
					seenMu.Lock()
					if _, dup := seenChannels[cid]; dup {
						seenMu.Unlock()
						return false
					}
					seenChannels[cid] = struct{}{}
					seenMu.Unlock()

					select {
					case taskCh <- CrawlTask{ChannelID: cid, Niche: niche}:
						channelsQueued.Add(1)
						foundForNiche++
						return true
					case <-ctx.Done():
						return false
					}
				}

				deepMode := cfg.ChannelsPerNiche > 25
				chanLimit := 20
				vidLimit := 30
				maxChanSeedQ := 2
				maxVidSeedQ := 3
				if deepMode {
					chanLimit = 35
					vidLimit = 45
					maxChanSeedQ = len(niche.SeedQueries)
					maxVidSeedQ = len(niche.SeedQueries)
				}

				// 1. Direct channel searches across seed queries
				for qIdx, q := range niche.SeedQueries {
					if foundForNiche >= cfg.ChannelsPerNiche || ctx.Err() != nil || qIdx >= maxChanSeedQ {
						break
					}
					res, err := svc.Search(ctx, innertube.SearchInput{
						Query: q,
						Type:  "channel",
						Sort:  "relevance",
						Limit: chanLimit,
					})
					if err != nil {
						continue
					}
					if items, ok := res["items"].([]map[string]any); ok {
						for _, it := range items {
							if foundForNiche >= cfg.ChannelsPerNiche {
								break
							}
							enqueue(extractStr(it["channel_id"]))
						}
					}
				}

				// 2. Video searches across seed queries to harvest active rising creators
				for qIdx, q := range niche.SeedQueries {
					if foundForNiche >= cfg.ChannelsPerNiche || ctx.Err() != nil || qIdx >= maxVidSeedQ {
						break
					}
					sortMode := "relevance"
					if qIdx == 1 {
						sortMode = "views"
					} else if qIdx == 2 {
						sortMode = "date"
					}
					res, err := svc.Search(ctx, innertube.SearchInput{
						Query:  q,
						Type:   "video",
						Upload: "year",
						Sort:   sortMode,
						Limit:  vidLimit,
					})
					if err != nil {
						continue
					}
					if items, ok := res["items"].([]map[string]any); ok {
						for _, it := range items {
							if foundForNiche >= cfg.ChannelsPerNiche {
								break
							}
							enqueue(extractStr(it["channel_id"]))
						}
					}
				}

				// 3. Sub-niche expansion in deep crawl mode to reach 60+ unique channels per niche
				if deepMode && foundForNiche < cfg.ChannelsPerNiche {
					for _, sn := range niche.SubNiches {
						if foundForNiche >= cfg.ChannelsPerNiche || ctx.Err() != nil {
							break
						}
						q := strings.TrimSpace(sn)
						if q == "" {
							continue
						}
						if len(strings.Fields(q)) == 1 {
							q = q + " " + niche.Name
						}
						if res, err := svc.Search(ctx, innertube.SearchInput{
							Query: q,
							Type:  "channel",
							Sort:  "relevance",
							Limit: 25,
						}); err == nil {
							if items, ok := res["items"].([]map[string]any); ok {
								for _, it := range items {
									if foundForNiche >= cfg.ChannelsPerNiche {
										break
									}
									enqueue(extractStr(it["channel_id"]))
								}
							}
						}
						if foundForNiche >= cfg.ChannelsPerNiche || ctx.Err() != nil {
							break
						}
						if res, err := svc.Search(ctx, innertube.SearchInput{
							Query:  q,
							Type:   "video",
							Upload: "year",
							Sort:   "views",
							Limit:  35,
						}); err == nil {
							if items, ok := res["items"].([]map[string]any); ok {
								for _, it := range items {
									if foundForNiche >= cfg.ChannelsPerNiche {
										break
									}
									enqueue(extractStr(it["channel_id"]))
								}
							}
						}
					}
				}
			}
		}()
	}

	discWG.Wait()
	close(taskCh)
	workerWG.Wait()

	m := pool.Metrics(false)
	summary := &Summary{
		NichesScanned:   len(niches),
		ChannelsQueued:  int(channelsQueued.Load()),
		ChannelsCrawled: channelsCrawled.Load(),
		ChannelsSkipped: channelsSkipped.Load(),
		ChannelsFailed:  channelsFailed.Load(),
		VideosUpserted:  videosUpserted.Load(),
		ElapsedSeconds:  float64(int(time.Since(t0).Seconds()*10)) / 10.0,
		VideosPerGB:     m.VideosPerGB,
		GeneralBytesMB:  m.GeneralBytesMB,
		RateLimits:      m.RateLimits,
		GoRSSMB:         m.GoRSSMB,
	}
	return summary, nil
}
