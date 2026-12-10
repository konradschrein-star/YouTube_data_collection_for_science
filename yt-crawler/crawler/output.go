package crawler

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// WriteOutput writes deduplicated JSONL and CSV files for videos and channels,
// plus summary.json, into outDir.
func WriteOutput(outDir string, result Result) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	if err := writeVideosJSONL(filepath.Join(outDir, "videos.jsonl"), result.Videos); err != nil {
		return err
	}
	if err := writeVideosCSV(filepath.Join(outDir, "videos.csv"), result.Videos); err != nil {
		return err
	}
	if err := writeChannelsJSONL(filepath.Join(outDir, "channels.jsonl"), result.Channels); err != nil {
		return err
	}
	if err := writeChannelsCSV(filepath.Join(outDir, "channels.csv"), result.Channels); err != nil {
		return err
	}
	return writeSummaryJSON(filepath.Join(outDir, "summary.json"), result.Summary)
}

func writeVideosJSONL(path string, videos []VideoRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, v := range videos {
		if err := enc.Encode(v); err != nil {
			return err
		}
	}
	return w.Flush()
}

func safeCSVCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

func writeVideosCSV(path string, videos []VideoRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{
		"video_id", "url", "format", "title", "views", "view_count_text",
		"relative_age", "duration", "channel_id", "channel_name", "channel_handle",
		"channel_verified", "is_live", "thumbnail_url", "description_snippet",
		"badges", "discovered_from", "depth", "fetched_at",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, v := range videos {
		views := ""
		if v.Views != nil {
			views = strconv.FormatInt(*v.Views, 10)
		}
		row := []string{
			safeCSVCell(v.VideoID),
			v.URL,
			v.Format,
			safeCSVCell(v.Title),
			views,
			safeCSVCell(v.ViewCountText),
			safeCSVCell(v.RelativeAge),
			safeCSVCell(v.Duration),
			safeCSVCell(v.ChannelID),
			safeCSVCell(v.ChannelName),
			safeCSVCell(v.ChannelHandle),
			strconv.FormatBool(v.ChannelVerified),
			strconv.FormatBool(v.IsLive),
			v.ThumbnailURL,
			safeCSVCell(v.DescriptionSnippet),
			safeCSVCell(strings.Join(v.Badges, "; ")),
			v.DiscoveredFrom,
			strconv.Itoa(v.Depth),
			v.FetchedAt,
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeChannelsJSONL(path string, channels []ChannelRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, ch := range channels {
		if err := enc.Encode(ch); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writeChannelsCSV(path string, channels []ChannelRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{
		"channel_id", "url", "name", "handle", "subscriber_count_text",
		"description_snippet", "thumbnail_url", "discovered_from", "fetched_at",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, ch := range channels {
		row := []string{
			safeCSVCell(ch.ChannelID),
			ch.URL,
			safeCSVCell(ch.Name),
			safeCSVCell(ch.Handle),
			safeCSVCell(ch.SubscriberCountText),
			safeCSVCell(ch.DescriptionSnippet),
			ch.ThumbnailURL,
			ch.DiscoveredFrom,
			ch.FetchedAt,
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeSummaryJSON(path string, summary Summary) error {
	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}
