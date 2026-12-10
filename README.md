# YouTube Data Collection for Science

Research repository for public YouTube data collection, indexing, and analysis scripts.

## Getting Started

1. Clone this repository:
   ```bash
   git clone https://github.com/konradschrein-star/YouTube_data_collection_for_science.git
   cd YouTube_data_collection_for_science
   ```
2. Keep credentials, proxy lists, cookies, and API keys in local `.env` or ignored files (never commit them).
3. Push your code to a branch or directly to `main`.
## Tools

- [yt-crawler/](yt-crawler/README.md) — Zero-dependency Go CLI for breadth-first YouTube video and channel discovery via YouTube's public InnerTube endpoints, outputting deduplicated JSONL and CSV files.
