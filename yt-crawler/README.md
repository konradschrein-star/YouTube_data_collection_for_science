# yt-crawler

Minimal, zero-dependency Go CLI that discovers YouTube videos and channels via YouTube's public InnerTube endpoints (`/youtubei/v1/browse` and `/youtubei/v1/next`) using a plain breadth-first (FIFO) crawl.

Outputs deduplicated **JSONL** and **CSV** files — no database, API key, or headless browser required.

## Requirements

- Go 1.23+ (standard library only, zero third-party dependencies)

## Build

```bash
go build -o yt-crawler ./cmd/yt-crawler
```

Or run directly:

```bash
go run ./cmd/yt-crawler --seed homepage --max-requests 20 --out ./out
```

## Usage

```bash
# Start from YouTube's public discovery feed (direct connection, quick test)
./yt-crawler --seed homepage --max-requests 25 --max-mb 20 --out ./out

# Start from one or more video IDs / URLs or channel IDs
./yt-crawler \
  --seed dQw4w9WgXcQ \
  --seed https://www.youtube.com/channel/UC_x5XG1OV2P6uZZ5FSM9Ttw \
  --max-requests 100 \
  --max-mb 50 \
  --out ./out

# Run through one or more HTTP/SOCKS5 proxies with a strict wire-traffic cap
./yt-crawler \
  --seed homepage \
  --proxy "socks5h://user:pass@proxy1:1080,socks5h://user:pass@proxy2:1080" \
  --proxy-sticky 10m \
  --max-requests 500 \
  --max-mb 100 \
  --out ./out
```

Press `Ctrl+C` at any time to stop cleanly — all data collected so far is flushed to `--out`.

### Flags

| Flag | Default | Description |
| --- | --- | --- |
| `--seed` | `homepage` | Starting seed (repeatable or comma-separated): `homepage`, video ID/URL, `UC...` channel ID/URL, or `UC.../videos` / `UC.../shorts` |
| `--out` | `./out` | Output directory |
| `--region` | `US` | YouTube region code (`gl`) |
| `--lang` | `en` | YouTube language code (`hl`) |
| `--max-requests` | `50` | Maximum InnerTube HTTP requests |
| `--max-mb` | `50` | Hard wire-traffic budget in megabytes (`RX + TX`, including TLS/proxy overhead) |
| `--max-depth` | `3` | Maximum BFS hop depth from seeds (`0` = unlimited) |
| `--channel-hop` | `true` | Also enqueue discovered channels' `/videos` tab |
| `--delay` | `200ms` | Pause between requests (`0s` to disable) |
| `--proxy` | `$YT_CRAWLER_PROXIES` | Optional space- or comma-separated proxy URLs (`http`, `https`, `socks5`, `socks5h`) |
| `--proxy-sticky` | `0s` | Stick to one proxy slot for this duration instead of round-robin per request |
| `--quiet` | `false` | Suppress per-request stderr progress logs |

## Output Files

Each run writes five files into `--out`:

- `videos.jsonl` — one deduplicated JSON object per discovered video (exact raw values)
- `videos.csv` — flat CSV table ready for Excel / pandas (cells starting with `=`, `+`, `-`, `@`, `\t`, or `\r` are prefixed with `'` to prevent spreadsheet formula injection; use `videos.jsonl` for raw unescaped strings)
- `channels.jsonl` — one deduplicated JSON object per discovered channel
- `channels.csv` — flat CSV table of discovered channels (same spreadsheet-safe escaping as `videos.csv`)
- `summary.json` — run statistics (`stopReason`, request counts, `429` count, total bytes `RX`/`TX`, video/channel counts)

## Tests

```bash
go test ./...
```
