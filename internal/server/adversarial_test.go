package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"yt-engine/internal/innertube"
	"yt-engine/internal/proxy"
)

func TestPanicRecoveryMiddlewareAndOversizedBody(t *testing.T) {
	pool, err := proxy.NewPool(proxy.Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	srv := New(pool, innertube.NewService(pool))
	srv.mux.HandleFunc("GET /panic-test", func(w http.ResponseWriter, r *http.Request) {
		panic("boom http://secretuser:secretpass@192.0.2.4:8080")
	})

	h := srv.Handler()

	// 1. Panicking route returns 500 JSON without crashing or leaking secret
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panic-test", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on panic, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secretpass") {
		t.Fatalf("panic response leaked secret: %s", rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload["class"] != "internal_error" {
		t.Fatalf("expected structured internal_error JSON, got %s", rec.Body.String())
	}

	// 2. Subsequent /health still succeeds with open_fds
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health after panic, got %d", rec2.Code)
	}

	// 3. Oversized (>2 MiB) JSON body returns HTTP 413
	bigBody := append([]byte(`{"ref":"`), bytes.Repeat([]byte("A"), 2*1024*1024+1024)...)
	bigBody = append(bigBody, []byte(`"}`)...)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/yt/video", bytes.NewReader(bigBody)))
	if rec3.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on >2MiB body, got %d body=%s", rec3.Code, rec3.Body.String())
	}
}
