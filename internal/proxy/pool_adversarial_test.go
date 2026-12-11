package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConcurrentAcquireDoMetricsRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gzip" {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(`{"ok":true}`))
			_ = gz.Close()
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(buf.Bytes())
			return
		}
		if r.URL.Path == "/badgzip" {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("not-actually-gzip"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	p, err := NewPool(Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer p.Close()

	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			lease, aerr := p.Acquire(ctx, TierGeneral, nil, "")
			if aerr != nil {
				t.Errorf("Acquire failed: %v", aerr)
				return
			}
			defer lease.Release()
			target := srv.URL + "/plain"
			if idx%7 == 0 {
				target = srv.URL + "/badgzip"
			} else if idx%3 == 0 {
				target = srv.URL + "/gzip"
			}
			_, derr := p.Do(ctx, TierGeneral, lease.Slot, http.MethodGet, target, nil, nil, 3*time.Second)
			if idx%7 == 0 {
				if derr == nil {
					t.Errorf("expected gzip error on /badgzip")
				}
			} else if derr != nil {
				t.Errorf("unexpected Do error: %v", derr)
			}
			p.RecordVideosExtracted(2)
			_ = p.Metrics(idx%5 == 0)
		}(i)
	}
	wg.Wait()

	m := p.Metrics(true)
	if m.Inflight != 0 {
		t.Fatalf("expected 0 inflight after burst, got %d", m.Inflight)
	}
	if m.VideosExtracted != 80 {
		t.Fatalf("expected 80 videos extracted, got %d", m.VideosExtracted)
	}
}

func TestStrictCredentialRedactionAndIPv6Mask(t *testing.T) {
	p, err := NewPool(Config{
		ResidentialProxyURL: "http://resuser_xyz:UltraSecretPass987!@gate.proxy.example.com:8080",
		AllowDirectIfEmpty:  false,
	})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer p.Close()

	rawErr := "proxyconnect http://resuser_xyz:UltraSecretPass987!@gate.proxy.example.com:8080 Proxy-Authorization: Basic dXNlcjpwYXNz standalone=UltraSecretPass987!"
	san := SanitizeError(rawErr)
	for _, forbidden := range []string{"resuser_xyz", "UltraSecretPass987!", "dXNlcjpwYXNz"} {
		if strings.Contains(san, forbidden) {
			t.Fatalf("SanitizeError leaked secret %q: %s", forbidden, san)
		}
	}

	if got := MaskProxyHost("http://user:pass@[2001:db8:85a3::8a2e:370:7334]:9000"); strings.Contains(got, "7334") || !strings.Contains(got, ":*:*") {
		t.Fatalf("expected masked IPv6 host, got %q", got)
	}

	m := p.Metrics(true)
	if len(m.Slots) != 1 {
		t.Fatalf("expected 1 residential slot, got %d", len(m.Slots))
	}
	if strings.Contains(m.Slots[0].HostMasked, "resuser_xyz") || strings.Contains(m.Slots[0].HostMasked, "UltraSecret") {
		t.Fatalf("HostMasked leaked credentials: %s", m.Slots[0].HostMasked)
	}
}

func TestContextCancellationAbortsUpstream(t *testing.T) {
	aborted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			aborted <- struct{}{}
		case <-time.After(3 * time.Second):
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	p, err := NewPool(Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer p.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()

	_, derr := p.Do(ctx, TierGeneral, nil, http.MethodGet, srv.URL, nil, nil, 5*time.Second)
	if !errors.Is(derr, context.DeadlineExceeded) && !errors.Is(derr, context.Canceled) {
		t.Fatalf("expected context error, got %v", derr)
	}
	select {
	case <-aborted:
	case <-time.After(1 * time.Second):
		t.Fatalf("upstream server did not observe cancellation")
	}
}
