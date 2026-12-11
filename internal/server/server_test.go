package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"yt-engine/internal/innertube"
	"yt-engine/internal/proxy"
)

func TestHealthMetricsAndBadInputContracts(t *testing.T) {
	pool, err := proxy.NewPool(proxy.Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	svc := innertube.NewService(pool)
	srv := New(pool, svc)

	// Health endpoint
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d", rec.Code)
	}
	var h map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &h); err != nil {
		t.Fatalf("unmarshal health: %v", err)
	}
	if h["ok"] != true || h["engine"] != "yt-engine-go" {
		t.Fatalf("unexpected health payload: %+v", h)
	}

	// Internal metrics
	reqM := httptest.NewRequest(http.MethodGet, "/internal/metrics", nil)
	recM := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recM, reqM)
	if recM.Code != http.StatusOK {
		t.Fatalf("GET /internal/metrics status = %d", recM.Code)
	}

	// Bad video ref returns 400 bad_input without fallback
	reqBad := httptest.NewRequest(http.MethodPost, "/yt/video", bytes.NewBufferString(`{"ref":"invalid_ref_too_long"}`))
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid video ref, got %d (%s)", recBad.Code, recBad.Body.String())
	}
	var errBody map[string]any
	_ = json.Unmarshal(recBad.Body.Bytes(), &errBody)
	if errBody["class"] != "bad_input" || errBody["fallback"] != false {
		t.Fatalf("unexpected bad_input body: %+v", errBody)
	}
}

func TestSearchAndVideoWithMockInnerTube(t *testing.T) {
	mockYT := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"contents":{"twoColumnSearchResultsRenderer":{"primaryContents":{"sectionListRenderer":{"contents":[{"itemSectionRenderer":{"contents":[{"videoRenderer":{"videoId":"dQw4w9WgXcQ","title":{"runs":[{"text":"Mock Video"}]},"viewCountText":{"simpleText":"1.5M views"},"lengthText":{"simpleText":"3:33"},"publishedTimeText":{"simpleText":"2 days ago"}}}]}}]}}}}}`))
		case "/player":
			_, _ = w.Write([]byte(`{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ","title":"Mock Rick","lengthSeconds":"213","channelId":"UCuAXFkgsw1L7xaCfnd5JJOw","shortDescription":"Hello world","viewCount":"1500000000","author":"Rick Astley","keywords":["music"]},"microformat":{"playerMicroformatRenderer":{"likeCount":"17000000","uploadDate":"2009-10-25","category":"Music"}}}`))
		case "/next":
			_, _ = w.Write([]byte(`{"contents":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockYT.Close()

	pool, err := proxy.NewPool(proxy.Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	svc := innertube.NewService(pool)
	svc.Client.InnerTubeBase = mockYT.URL
	srv := New(pool, svc)

	// POST /yt/search
	reqS := httptest.NewRequest(http.MethodPost, "/yt/search", bytes.NewBufferString(`{"query":"test","type":"video","limit":5}`))
	recS := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recS, reqS)
	if recS.Code != http.StatusOK {
		t.Fatalf("POST /yt/search status = %d body=%s", recS.Code, recS.Body.String())
	}
	var sRes map[string]any
	_ = json.Unmarshal(recS.Body.Bytes(), &sRes)
	if sRes["ok"] != true || int(sRes["count"].(float64)) != 1 {
		t.Fatalf("unexpected search response: %+v", sRes)
	}

	// POST /yt/video
	reqV := httptest.NewRequest(http.MethodPost, "/yt/video", bytes.NewBufferString(`{"ref":"dQw4w9WgXcQ"}`))
	recV := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recV, reqV)
	if recV.Code != http.StatusOK {
		t.Fatalf("POST /yt/video status = %d body=%s", recV.Code, recV.Body.String())
	}
	var vRes map[string]any
	_ = json.Unmarshal(recV.Body.Bytes(), &vRes)
	if vRes["id"] != "dQw4w9WgXcQ" || vRes["title"] != "Mock Rick" {
		t.Fatalf("unexpected video response: %+v", vRes)
	}
	if pool.Metrics(false).VideosExtracted < 2 {
		t.Fatalf("expected videos_extracted >= 2, got %d", pool.Metrics(false).VideosExtracted)
	}
}
