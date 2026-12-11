package proxy

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTempProxies(t *testing.T, lines []string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "proxies.txt")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write proxies: %v", err)
	}
	return p
}

func TestMaskingAndNoCredentialLeak(t *testing.T) {
	pfile := writeTempProxies(t, []string{
		"# comment line",
		"http://userA:topsecret123@198.51.100.11:8001",
		"http://userB:superpass456@203.0.113.22:8002",
	})
	pool, err := NewPool(Config{ProxiesFile: pfile, MaxInflightPerProxy: 2})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	m := pool.Metrics(true)
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(blob)
	for _, forbidden := range []string{"topsecret123", "superpass456", "userA", "userB", "198.51.100.11", "203.0.113.22"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("telemetry leaked sensitive token %q: %s", forbidden, s)
		}
	}
	if m.Total != 2 || m.ReadyGeneral != 2 || m.ReadyPlayer != 2 {
		t.Fatalf("unexpected counts: %+v", m)
	}
	if len(m.Slots) != 2 || !strings.HasPrefix(m.Slots[0].HostMasked, "198.51.*.*:") {
		t.Fatalf("unexpected masked host: %+v", m.Slots)
	}
	if got := SanitizeError("dial tcp http://alice:pw99@192.0.2.4:8080 failed"); strings.Contains(got, "pw99") {
		t.Fatalf("SanitizeError leaked creds: %s", got)
	}
}

func TestTwoTierIsolationBackoffAndQuarantine(t *testing.T) {
	pfile := writeTempProxies(t, []string{
		"http://u1:p1@198.51.100.10:8001",
		"http://u2:p2@198.51.100.11:8002",
		"http://u3:p3@198.51.100.12:8003",
	})
	pool, err := NewPool(Config{ProxiesFile: pfile, MaxInflightPerProxy: 3})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()
	l1, err := pool.Acquire(ctx, TierPlayer, nil, "")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	s1 := l1.Slot
	l1.Release()

	// Bot wall on player tier isolates player ONLY, general stays ready
	pool.ReportFailure(s1, TierPlayer, ReasonBotWall, "LOGIN_REQUIRED")
	m := pool.Metrics(false)
	if m.ReadyGeneral != 3 || m.ReadyPlayer != 2 || m.PlayerBlocked != 1 || m.BotWalls != 1 {
		t.Fatalf("bot wall isolation mismatch: %+v", m)
	}

	// 429 rate limit backoff applies to general
	pool.ReportFailure(s1, TierGeneral, ReasonRateLimit, "HTTP 429")
	m = pool.Metrics(false)
	if m.ReadyGeneral != 2 || m.RateLimits != 1 {
		t.Fatalf("429 cooldown mismatch: %+v", m)
	}

	// 4 consecutive network errors trigger quarantine
	for i := 0; i < QuarantineThreshold; i++ {
		pool.ReportFailure(s1, TierGeneral, ReasonNetwork, "dial timeout")
	}
	m = pool.Metrics(false)
	if m.Quarantined != 1 {
		t.Fatalf("expected 1 quarantined slot, got %d", m.Quarantined)
	}

	// Success clears quarantine
	pool.ReportSuccess(s1, TierGeneral, 120.0)
	m = pool.Metrics(false)
	if m.Quarantined != 0 || m.ReadyGeneral != 3 {
		t.Fatalf("expected recovery after success: %+v", m)
	}
}

func TestResidentialRoutingAndNoDirectFallback(t *testing.T) {
	pfile := writeTempProxies(t, []string{
		"http://u1:p1@198.51.100.10:8001",
	})
	pool, err := NewPool(Config{
		ProxiesFile:         pfile,
		ResidentialProxyURL: "http://resuser:respass@192.0.2.5:9000",
		MaxInflightPerProxy: 2,
	})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	if !pool.HasResidential() {
		t.Fatal("expected residential configured")
	}

	ctx := context.Background()
	lp, err := pool.Acquire(ctx, TierPlayer, nil, "")
	if err != nil {
		t.Fatalf("Acquire player: %v", err)
	}
	if lp.Slot == nil || !lp.Slot.IsResidential {
		t.Fatalf("expected residential slot for TierPlayer, got %+v", lp.Slot)
	}
	lp.Release()

	lg, err := pool.Acquire(ctx, TierGeneral, nil, "")
	if err != nil {
		t.Fatalf("Acquire general: %v", err)
	}
	if lg.Slot == nil || lg.Slot.IsResidential {
		t.Fatalf("expected datacenter slot for TierGeneral, got %+v", lg.Slot)
	}
	lg.Release()

	emptyPool, err := NewPool(Config{ProxiesFile: "/nonexistent/proxies.txt", AllowDirectIfEmpty: false})
	if err != nil {
		t.Fatalf("NewPool empty: %v", err)
	}
	if _, err := emptyPool.Acquire(ctx, TierGeneral, nil, ""); err != ErrNoProxyAvailable {
		t.Fatalf("expected ErrNoProxyAvailable, got %v", err)
	}
}

func TestGzipWireByteMeasurementAndVideosPerGB(t *testing.T) {
	payload := strings.Repeat(`{"videoId":"dQw4w9WgXcQ","title":"Test Video Title"},`, 200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			t.Errorf("missing Accept-Encoding: gzip header")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(payload))
		_ = gz.Close()
	}))
	defer srv.Close()

	pool, err := NewPool(Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	resp, err := pool.Do(context.Background(), TierGeneral, nil, http.MethodGet, srv.URL, http.Header{}, nil, 5*time.Second)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !resp.WasGzip {
		t.Fatalf("expected WasGzip=true")
	}
	if string(resp.Body) != payload {
		t.Fatalf("decompressed payload mismatch: got %d bytes, want %d", len(resp.Body), len(payload))
	}
	if resp.WireBytesRx <= 0 || resp.WireBytesRx >= resp.UncompressedBytes/3 {
		t.Fatalf("expected compressed wire bytes << uncompressed: wire=%d uncompressed=%d", resp.WireBytesRx, resp.UncompressedBytes)
	}

	pool.RecordVideosExtracted(30)
	m := pool.Metrics(false)
	if m.GeneralBytesRx != resp.WireBytesRx {
		t.Fatalf("expected GeneralBytesRx=%d, got %d", resp.WireBytesRx, m.GeneralBytesRx)
	}
	if m.VideosPerGB <= 100000 {
		t.Fatalf("expected high VideosPerGB with gzip compression, got %.1f", m.VideosPerGB)
	}
}
