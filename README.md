# YouTube Data Collection for Science

Standalone, compiled Go 1.24 collector (`yt-engine`) for gathering public YouTube metadata, search results, transcripts, comments, playlists, and longitudinal channel/video snapshots directly over YouTube InnerTube.

No credentials, API keys, cookies, databases, or proxy lists are included in this repository.

## Architecture

A single binary exposes four subcommands (`serve`, `crawl`, `probe`, `version`):

```text
cmd/yt-engine/          CLI entrypoint (serve, crawl, probe, version)
internal/innertube/     InnerTube client, parsers, single-RTT channel+videos fetcher, service layer
internal/proxy/         Two-tier proxy pool (general vs. player), EWMA routing, backoff, quarantine, redaction
internal/crawler/       Streaming multi-niche discovery + worker pool with pgx batched PostgreSQL upserts and scoring
internal/server/        Localhost JSON HTTP API exposing collection endpoints and pool telemetry
sql/schema.sql          PostgreSQL schema and pg_trgm/composite indexes (niches, channels, snapshots, videos)
sql/seed_niches.sql     Seed catalog of 210 public topic niches and search queries
proxies.example.txt     Placeholder proxy file template (copy to gitignored ./proxies.txt)
.env.example            Placeholder environment template (copy to gitignored ./.env)
```

Key design choices:
- **Gzip-aware, single-RTT InnerTube collection** minimizing wire transfer volume per extracted video.
- **Two-tier proxy isolation** separating general browse/search traffic (`general`) from player/transcript traffic (`player`), with independent cooldowns, consecutive-error quarantine, and automatic credential redaction in errors and telemetry.
- **No direct-IP fallback** when proxies are disabled/empty in `serve`, `crawl`, and `probe` (`AllowDirectIfEmpty: false`).
- **Batched PostgreSQL ingestion** via `github.com/jackc/pgx/v5` (`SendBatch`), upserting `intel_channels`, conditional 6-hour `intel_channel_snapshots`, and `intel_videos`.

## Prerequisites

- Go 1.24 or newer
- A list of your own HTTP/HTTPS/SOCKS5 proxies placed in `./proxies.txt`
- PostgreSQL 14+ with `pg_trgm` (required only for `yt-engine crawl`)

## Setup and Build

1. Clone the repository and configure ignored local files:
   ```bash
   git clone https://github.com/konradschrein-star/YouTube_data_collection_for_science.git
   cd YouTube_data_collection_for_science
   cp proxies.example.txt proxies.txt
   cp .env.example .env
   ```
2. Populate `proxies.txt` with one proxy per line (see `proxies.example.txt` for supported formats). Never commit `proxies.txt` or `.env`.
3. Build the binary:
   ```bash
   go build -o yt-engine ./cmd/yt-engine
   ```
4. Run unit tests:
   ```bash
   go test ./...
   ```

## Usage

### 1. Probe proxy readiness

Checks proxy connectivity and player-tier availability, printing JSON metrics with masked hostnames:

```bash
./yt-engine probe --proxies ./proxies.txt --concurrency 20
```

Flags:
- `--proxies` (default `./proxies.txt`): Path to the proxy list file.
- `--concurrency` (default `20`): Concurrent probe workers.

### 2. Run the local HTTP engine (`serve`)

Starts the JSON API server bound to loopback by default:

```bash
./yt-engine serve --listen 127.0.0.1:7801 --proxies ./proxies.txt
```

Flags:
- `--listen` (default `127.0.0.1:7801`): Listen address.
- `--proxies` (default `./proxies.txt`): Path to the proxy list file.
- `--max-inflight` (default `6`): Maximum concurrent in-flight requests per proxy slot.
- `--no-probe` (default `false`): Disable the periodic background player-tier probe (runs every 5 minutes by default).

HTTP endpoints:
- `GET /health`
- `GET /internal/metrics` (`?include_slots=true` for per-slot masked telemetry)
- `GET /internal/proxies` (`?include_slots=false` to omit per-slot rows)
- `POST /yt/video`, `POST /yt/videos`
- `POST /yt/channel`, `POST /yt/channel/videos`
- `POST /yt/search`
- `POST /yt/transcript`, `POST /yt/transcripts`, `POST /yt/captions`
- `POST /yt/comments`, `POST /yt/related`, `POST /yt/posts`
- `POST /yt/playlist`, `POST /yt/resolve`, `POST /yt/suggest`
- `POST /yt/hashtag`, `POST /yt/storyboard`

Example request:
```bash
curl -s http://127.0.0.1:7801/yt/search \
  -H "Content-Type: application/json" \
  -d '{"query":"machine learning lecture","type":"video","limit":10}'
```

### 3. Run the batch corpus crawler (`crawl`)

Initialize PostgreSQL tables and optionally seed the 210 topic niches:

```bash
psql "$DATABASE_URL" -f sql/schema.sql
psql "$DATABASE_URL" -f sql/seed_niches.sql
```

Start crawling (strictly uses the datacenter list in `--proxies` and never uses `RESIDENTIAL_PROXY_URL`):

```bash
./yt-engine crawl \
  --proxies ./proxies.txt \
  --db-url "$DATABASE_URL" \
  --max-niches 210 \
  --channels-per-niche 25 \
  --videos-per-channel 30 \
  --concurrency 24 \
  --skip-fresh-hours 12 \
  --pace-ms 60 \
  --fetch-about=true
```

Flags:
- `--proxies` (default `./proxies.txt`): Path to the proxy list file. Refuses to start if zero proxies are loaded.
- `--db-url` (default from `DATABASE_URL` env var or `.env`): PostgreSQL connection URI.
- `--max-niches` (default `210`): Maximum number of niches read from `intel_niches`.
- `--channels-per-niche` (default `25`): Target unique channels per niche (`> 25` activates sub-niche expansion).
- `--videos-per-channel` (default `30`): Recent videos collected per channel.
- `--concurrency` (default `24`): Concurrent channel worker goroutines.
- `--skip-fresh-hours` (default `12`): Skip channels indexed within the last N hours (`0` refreshes all).
- `--pace-ms` (default `60`): Per-worker pacing delay in milliseconds.
- `--fetch-about` (default `true`): Fetch the channel About metadata for total views and country.

## Environment Variables

Read from the process environment first, with fallback to a local `.env` file in the working directory:
- `DATABASE_URL`: PostgreSQL connection string used by `crawl` when `--db-url` is omitted.
- `RESIDENTIAL_PROXY_URL`: Optional fallback proxy reserved strictly for player-tier requests during `serve` and `probe` (disabled in `crawl`).

## Security and Hygiene

- Keep `proxies.txt`, `.env`, cookies, dumps, and collected datasets out of version control (all ignored in `.gitignore`).
- Error strings and HTTP metrics mask proxy hosts and strip embedded `user:pass@` credentials and authorization headers.
- This repository is intended strictly for public research data collection. Respect applicable laws, institutional review guidelines, rate limits, and platform terms.
