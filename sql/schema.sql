-- Standalone PostgreSQL schema for yt-engine corpus crawling.
-- Requires the pg_trgm extension for trigram title and handle search indexes.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE IF NOT EXISTS intel_niches (
    slug TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    category TEXT NOT NULL,
    sub_niches JSONB NOT NULL DEFAULT '[]'::jsonb,
    typical_rpm_low NUMERIC(8,2) NOT NULL DEFAULT 2.50,
    typical_rpm_high NUMERIC(8,2) NOT NULL DEFAULT 8.00,
    description TEXT NOT NULL DEFAULT '',
    seed_queries JSONB NOT NULL DEFAULT '[]'::jsonb
);

CREATE INDEX IF NOT EXISTS idx_intel_niches_category
    ON intel_niches (category);
CREATE INDEX IF NOT EXISTS idx_intel_niches_rpm
    ON intel_niches (typical_rpm_high DESC, typical_rpm_low DESC);

CREATE TABLE IF NOT EXISTS intel_channels (
    channel_id TEXT PRIMARY KEY,
    handle TEXT,
    title TEXT NOT NULL,
    format TEXT NOT NULL DEFAULT 'longform' CHECK (format IN ('shorts', 'longform', 'mixed')),
    niche_slug TEXT,
    subscribers BIGINT NOT NULL DEFAULT 0,
    total_views BIGINT NOT NULL DEFAULT 0,
    video_count INTEGER NOT NULL DEFAULT 0,
    avg_views_30d BIGINT NOT NULL DEFAULT 0,
    median_views_30d BIGINT NOT NULL DEFAULT 0,
    views_24h_delta BIGINT NOT NULL DEFAULT 0,
    views_48h_delta BIGINT NOT NULL DEFAULT 0,
    subs_7d_delta BIGINT NOT NULL DEFAULT 0,
    est_monthly_rev_low NUMERIC(14,2) NOT NULL DEFAULT 0,
    est_monthly_rev_high NUMERIC(14,2) NOT NULL DEFAULT 0,
    monetization_methods JSONB NOT NULL DEFAULT '[]'::jsonb,
    title_formats JSONB NOT NULL DEFAULT '[]'::jsonb,
    country TEXT,
    avatar_url TEXT,
    last_indexed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_intel_channels_format_views48
    ON intel_channels (format, views_48h_delta DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_niche
    ON intel_channels (niche_slug);
CREATE INDEX IF NOT EXISTS idx_intel_channels_subs
    ON intel_channels (subscribers DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_handle
    ON intel_channels (lower(handle));
CREATE INDEX IF NOT EXISTS idx_intel_channels_updated
    ON intel_channels (updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_title_trgm
    ON intel_channels USING gin (title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_intel_channels_handle_trgm
    ON intel_channels USING gin (handle gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_intel_channels_views48_med
    ON intel_channels (views_48h_delta DESC, median_views_30d DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_views24_med
    ON intel_channels (views_24h_delta DESC, median_views_30d DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_subs7d_subs
    ON intel_channels (subs_7d_delta DESC, subscribers DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_est_rev_v48
    ON intel_channels (est_monthly_rev_high DESC, views_48h_delta DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_median_avg
    ON intel_channels (median_views_30d DESC, avg_views_30d DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_niche_subs
    ON intel_channels (niche_slug, subscribers DESC, views_48h_delta DESC);
CREATE INDEX IF NOT EXISTS idx_intel_channels_niche_v48
    ON intel_channels (niche_slug, views_48h_delta DESC, median_views_30d DESC);

CREATE TABLE IF NOT EXISTS intel_channel_snapshots (
    id BIGSERIAL PRIMARY KEY,
    channel_id TEXT NOT NULL,
    captured_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    subscribers BIGINT NOT NULL DEFAULT 0,
    total_views BIGINT NOT NULL DEFAULT 0,
    video_count INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_intel_snapshots_channel_time
    ON intel_channel_snapshots (channel_id, captured_at DESC);

CREATE TABLE IF NOT EXISTS intel_videos (
    video_id TEXT PRIMARY KEY,
    channel_id TEXT NOT NULL,
    title TEXT NOT NULL,
    is_short BOOLEAN NOT NULL DEFAULT FALSE,
    duration_s INTEGER NOT NULL DEFAULT 0,
    views BIGINT NOT NULL DEFAULT 0,
    likes BIGINT NOT NULL DEFAULT 0,
    published_at TIMESTAMPTZ,
    views_per_hour DOUBLE PRECISION NOT NULL DEFAULT 0,
    channel_median_views BIGINT NOT NULL DEFAULT 0,
    outlier_score DOUBLE PRECISION NOT NULL DEFAULT 0,
    title_format TEXT,
    niche_slug TEXT,
    thumbnail_url TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_intel_videos_channel_outlier
    ON intel_videos (channel_id, outlier_score DESC);
CREATE INDEX IF NOT EXISTS idx_intel_videos_outlier_pub
    ON intel_videos (outlier_score DESC, published_at DESC NULLS LAST);
CREATE INDEX IF NOT EXISTS idx_intel_videos_short_outlier
    ON intel_videos (is_short, outlier_score DESC);
CREATE INDEX IF NOT EXISTS idx_intel_videos_niche
    ON intel_videos (niche_slug);
CREATE INDEX IF NOT EXISTS idx_intel_videos_title_format
    ON intel_videos (title_format);
CREATE INDEX IF NOT EXISTS idx_intel_videos_title_trgm
    ON intel_videos USING gin (title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_intel_videos_title_format_trgm
    ON intel_videos USING gin (title_format gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_intel_videos_niche_outlier_views
    ON intel_videos (niche_slug, outlier_score DESC, views DESC);
CREATE INDEX IF NOT EXISTS idx_intel_videos_outlier_views
    ON intel_videos (outlier_score DESC, views DESC);
CREATE INDEX IF NOT EXISTS idx_intel_videos_views_outlier
    ON intel_videos (views DESC, outlier_score DESC);
CREATE INDEX IF NOT EXISTS idx_intel_videos_vph_outlier
    ON intel_videos (views_per_hour DESC, outlier_score DESC);
CREATE INDEX IF NOT EXISTS idx_intel_videos_pub_outlier
    ON intel_videos (published_at DESC NULLS LAST, outlier_score DESC)
    WHERE published_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_intel_videos_niche_pub_outlier
    ON intel_videos (niche_slug, published_at DESC NULLS LAST, outlier_score DESC)
    WHERE published_at IS NOT NULL;
