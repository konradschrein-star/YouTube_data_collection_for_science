package crawler

import (
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeSeed(t *testing.T) {
	cases := []struct {
		in      string
		want    []string
		wantErr bool
	}{
		{in: "homepage", want: []string{"homepage"}},
		{in: "dQw4w9WgXcQ", want: []string{"dQw4w9WgXcQ"}},
		{in: "https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=10", want: []string{"dQw4w9WgXcQ"}},
		{in: "https://youtu.be/dQw4w9WgXcQ", want: []string{"dQw4w9WgXcQ"}},
		{in: "https://www.youtube.com/shorts/dQw4w9WgXcQ", want: []string{"dQw4w9WgXcQ"}},
		{in: "UC_x5XG1OV2P6uZZ5FSM9Ttw", want: []string{"UC_x5XG1OV2P6uZZ5FSM9Ttw/videos", "UC_x5XG1OV2P6uZZ5FSM9Ttw/shorts"}},
		{in: "https://www.youtube.com/channel/UC_x5XG1OV2P6uZZ5FSM9Ttw/videos", want: []string{"UC_x5XG1OV2P6uZZ5FSM9Ttw/videos"}},
		{in: "not-a-valid-seed", wantErr: true},
	}

	for _, tc := range cases {
		got, err := NormalizeSeed(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("NormalizeSeed(%q) expected error, got %v", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("NormalizeSeed(%q) unexpected error: %v", tc.in, err)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Fatalf("NormalizeSeed(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParsePageVideoAndShortsAndChannel(t *testing.T) {
	doc := map[string]any{
		"contents": map[string]any{
			"items": []any{
				map[string]any{
					"videoRenderer": map[string]any{
						"videoId":           "aaaaaaaaaaa",
						"title":             map[string]any{"simpleText": "Sample Long Video"},
						"viewCountText":     map[string]any{"simpleText": "1.5M views"},
						"publishedTimeText": map[string]any{"simpleText": "2 days ago"},
						"lengthText":        map[string]any{"simpleText": "12:34"},
						"thumbnail": map[string]any{
							"thumbnails": []any{map[string]any{"url": "https://i.ytimg.com/vi/aaaaaaaaaaa/hqdefault.jpg"}},
						},
						"ownerText": map[string]any{
							"runs": []any{
								map[string]any{
									"text": "Example Creator",
									"navigationEndpoint": map[string]any{
										"browseEndpoint": map[string]any{
											"browseId":         "UC1234567890abcdef",
											"canonicalBaseUrl": "/@examplecreator",
										},
									},
								},
							},
						},
					},
				},
				map[string]any{
					"shortsLockupViewModel": map[string]any{
						"onTap": map[string]any{
							"reelWatchEndpoint": map[string]any{"videoId": "bbbbbbbbbbb"},
						},
						"overlayMetadata": map[string]any{
							"primaryText":   map[string]any{"content": "Sample Short"},
							"secondaryText": map[string]any{"content": "42K views"},
						},
					},
				},
			},
		},
	}

	page := ParsePage(doc, HomepageSeed, "")
	if !page.Visited {
		t.Fatalf("expected page.Visited = true")
	}
	vLong, ok := page.Videos["aaaaaaaaaaa"]
	if !ok {
		t.Fatalf("missing long video")
	}
	if vLong.Format != "long" || vLong.Title != "Sample Long Video" || vLong.Views == nil || *vLong.Views != 1500000 {
		t.Fatalf("unexpected long video: %+v", vLong)
	}
	if vLong.ChannelID != "UC1234567890abcdef" || vLong.ChannelHandle != "@examplecreator" {
		t.Fatalf("unexpected channel info on video: %+v", vLong)
	}

	vShort, ok := page.Videos["bbbbbbbbbbb"]
	if !ok {
		t.Fatalf("missing short video")
	}
	if vShort.Format != "short" || vShort.Views == nil || *vShort.Views != 42000 {
		t.Fatalf("unexpected short video: %+v", vShort)
	}

	if _, ok := page.Channels["UC1234567890abcdef"]; !ok {
		t.Fatalf("expected channel record to be populated")
	}
}

func TestRunBFSAndWriteOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)

		var resp map[string]any
		switch {
		case strings.HasSuffix(r.URL.Path, "/browse") && body["browseId"] == "FEwhat_to_watch":
			resp = map[string]any{
				"contents": map[string]any{
					"items": []any{
						map[string]any{
							"videoRenderer": map[string]any{
								"videoId":       "vid00000001",
								"title":         map[string]any{"simpleText": "First Discovered"},
								"viewCountText": map[string]any{"simpleText": "10,000 views"},
								"lengthText":    map[string]any{"simpleText": "5:00"},
								"ownerText": map[string]any{
									"runs": []any{map[string]any{
										"text": "Channel One",
										"navigationEndpoint": map[string]any{
											"browseEndpoint": map[string]any{"browseId": "UCchannel000001"},
										},
									}},
								},
							},
						},
					},
				},
			}
		case strings.HasSuffix(r.URL.Path, "/browse") && body["browseId"] == "UCchannel000001":
			resp = map[string]any{
				"metadata": map[string]any{
					"channelMetadataRenderer": map[string]any{
						"externalId":       "UCchannel000001",
						"title":            "Channel One",
						"vanityChannelUrl": "https://www.youtube.com/@channelone",
					},
				},
				"contents": map[string]any{
					"items": []any{
						map[string]any{
							"gridVideoRenderer": map[string]any{
								"videoId":       "vid00000002",
								"title":         map[string]any{"simpleText": "Channel Video"},
								"viewCountText": map[string]any{"simpleText": "250 views"},
								"lengthText":    map[string]any{"simpleText": "8:10"},
							},
						},
					},
				},
			}
		case strings.HasSuffix(r.URL.Path, "/next"):
			vid, _ := body["videoId"].(string)
			resp = map[string]any{
				"playabilityStatus": map[string]any{"status": "OK"},
				"videoDetails": map[string]any{
					"videoId":          vid,
					"title":            "Watch Title " + vid,
					"author":           "Channel One",
					"channelId":        "UCchannel000001",
					"viewCount":        "12345",
					"lengthSeconds":    "300",
					"shortDescription": "Full watch description",
				},
				"contents": map[string]any{
					"twoColumnWatchNextResults": map[string]any{
						"secondaryResults": map[string]any{
							"items": []any{
								map[string]any{
									"compactVideoRenderer": map[string]any{
										"videoId":       "vid00000003",
										"title":         map[string]any{"simpleText": "Sidebar Video"},
										"viewCountText": map[string]any{"simpleText": "900 views"},
										"lengthText":    map[string]any{"simpleText": "3:45"},
									},
								},
							},
						},
					},
				},
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}

		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_ = json.NewEncoder(gz).Encode(resp)
		_ = gz.Close()
	}))
	defer srv.Close()

	res, err := Run(context.Background(), Fetcher{
		Transport: NewDirectTransport(),
		BaseURL:   srv.URL + "/",
	}, Config{
		Seeds:        []string{HomepageSeed},
		Region:       "US",
		Language:     "en",
		MaxRequests:  5,
		MaxMegabytes: 5,
		MaxDepth:     2,
		ChannelHop:   true,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Summary.VideosFound != 3 {
		t.Fatalf("expected 3 videos, got %d (%+v)", res.Summary.VideosFound, res.Videos)
	}
	if res.Summary.ChannelsFound != 1 {
		t.Fatalf("expected 1 channel, got %d", res.Summary.ChannelsFound)
	}
	if res.Summary.BytesRX == 0 || res.Summary.BytesTX == 0 {
		t.Fatalf("expected non-zero metered wire bytes, got rx=%d tx=%d", res.Summary.BytesRX, res.Summary.BytesTX)
	}

	outDir := t.TempDir()
	if err := WriteOutput(outDir, res); err != nil {
		t.Fatalf("WriteOutput failed: %v", err)
	}

	for _, name := range []string{"videos.jsonl", "videos.csv", "channels.jsonl", "channels.csv", "summary.json"} {
		info, err := os.Stat(filepath.Join(outDir, name))
		if err != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty output file %s, err=%v", name, err)
		}
	}

	f, err := os.Open(filepath.Join(outDir, "videos.csv"))
	if err != nil {
		t.Fatalf("open videos.csv: %v", err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("read videos.csv: %v", err)
	}
	if len(rows) != 4 { // header + 3 videos
		t.Fatalf("expected 4 CSV rows, got %d", len(rows))
	}
}

func TestByteBudgetStopsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 100_000)))
	}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := NewDirectTransport().Fetch(req, 2048)
	if err != ErrBudgetReached {
		t.Fatalf("expected ErrBudgetReached, got err=%v status=%d", err, resp.Status)
	}
	if resp.BytesRX+resp.BytesTX > 2048 {
		t.Fatalf("wire bytes exceeded budget: rx=%d tx=%d", resp.BytesRX, resp.BytesTX)
	}
}

func TestProxyTransportValidation(t *testing.T) {
	if _, err := NewProxyTransport("", 0); err != ErrProxyInvalid {
		t.Fatalf("expected ErrProxyInvalid for empty proxy list, got %v", err)
	}
	if _, err := NewProxyTransport("ftp://host:21", 0); err != ErrProxyInvalid {
		t.Fatalf("expected ErrProxyInvalid for unsupported scheme, got %v", err)
	}
	if _, err := NewProxyTransport("http://127.0.0.1:8080,socks5h://user:pass@127.0.0.1:1080", 0); err != nil {
		t.Fatalf("unexpected error for valid proxies: %v", err)
	}
}

func TestCSVFormulaNeutralization(t *testing.T) {
	outDir := t.TempDir()
	res := Result{
		Videos: []VideoRecord{
			{
				VideoID:       "-moW9jvvMr4",
				URL:           "https://www.youtube.com/watch?v=-moW9jvvMr4",
				Format:        "long",
				Title:         "=HYPERLINK(\"http://evil\")",
				ChannelHandle: "@creator",
			},
		},
		Channels: []ChannelRecord{
			{
				ChannelID: "UC1234567890",
				URL:       "https://www.youtube.com/channel/UC1234567890",
				Name:      "+Creator",
				Handle:    "@creator",
			},
		},
	}
	if err := WriteOutput(outDir, res); err != nil {
		t.Fatalf("WriteOutput failed: %v", err)
	}

	f, err := os.Open(filepath.Join(outDir, "videos.csv"))
	if err != nil {
		t.Fatalf("open videos.csv: %v", err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("read videos.csv: %v", err)
	}
	if rows[1][0] != "'-moW9jvvMr4" || rows[1][3] != "'=HYPERLINK(\"http://evil\")" || rows[1][10] != "'@creator" {
		t.Fatalf("expected CSV formula cells to be prefixed with apostrophe, got %q", rows[1])
	}

	rawJSONL, err := os.ReadFile(filepath.Join(outDir, "videos.jsonl"))
	if err != nil {
		t.Fatalf("read videos.jsonl: %v", err)
	}
	var decoded VideoRecord
	if err := json.Unmarshal(rawJSONL, &decoded); err != nil {
		t.Fatalf("decode videos.jsonl: %v", err)
	}
	if decoded.VideoID != "-moW9jvvMr4" || decoded.Title != "=HYPERLINK(\"http://evil\")" {
		t.Fatalf("expected raw values in JSONL, got %+v", decoded)
	}
}

func TestRateLimitRequeuesSeed(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"contents": map[string]any{
				"items": []any{
					map[string]any{
						"videoRenderer": map[string]any{
							"videoId": "vid00000099",
							"title":   map[string]any{"simpleText": "Recovered After 429"},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	res, err := Run(context.Background(), Fetcher{
		Transport: NewDirectTransport(),
		BaseURL:   srv.URL + "/",
	}, Config{
		Seeds:        []string{HomepageSeed},
		Region:       "US",
		Language:     "en",
		MaxRequests:  2,
		MaxMegabytes: 5,
		MaxDepth:     1,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Summary.Requests429 != 1 || res.Summary.RequestsOK != 1 || res.Summary.VideosFound != 1 {
		t.Fatalf("expected 429 retry recovery, got summary %+v", res.Summary)
	}
}

func TestRejectUnsupportedChannelTabs(t *testing.T) {
	if ValidSeedKey("UC1234567890/playlists") {
		t.Fatalf("expected unsupported channel tab to be rejected")
	}
	if !ValidSeedKey("UC1234567890/videos") || !ValidSeedKey("UC1234567890/shorts") {
		t.Fatalf("expected videos and shorts tabs to be accepted")
	}
}
