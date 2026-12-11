package proxy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Tier string

const (
	TierGeneral Tier = "general"
	TierPlayer  Tier = "player"
)

type FailureReason string

const (
	ReasonNetwork   FailureReason = "network"
	ReasonRateLimit FailureReason = "rate_limit"
	ReasonBotWall   FailureReason = "bot_wall"
)

const (
	DefaultProxiesFile         = "./proxies.txt"
	DefaultMaxInflightPerProxy = 6
	ResidentialMaxInflight     = 24
	QuarantineThreshold        = 4
	RateLimitBaseSeconds       = 60.0
	RateLimitMaxSeconds        = 1800.0
	BotWallBaseSeconds         = 300.0
	BotWallMaxSeconds          = 7200.0
	QuarantineBaseSeconds      = 600.0
	QuarantineMaxSeconds       = 1800.0
	ProbeInterval              = 5 * time.Minute
	YouTubeConsentCookie       = "SOCS=CAESHAgBEhJnd3NfMjAyMzA4MTAtMF9SQzIaAmVuIAEaBgiAo_CmBg; CONSENT=YES+cb"
)

var (
	ErrNoProxyAvailable = errors.New("no healthy proxy available")
	credRegex           = regexp.MustCompile(`://[^/\s:@]+(?::[^/\s@]*)?@`)
	authHeaderRegex     = regexp.MustCompile(`(?i)(proxy-authorization|authorization)\s*:\s*(?:basic|bearer)\s+[^\s,;]+`)
	bareCredRegex       = regexp.MustCompile(`\b[A-Za-z0-9._%-]{3,}:[^\s/@:]{3,}@`)
	ipv4Regex           = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$`)

	redactedSecretsMu sync.RWMutex
	redactedSecrets   []string
)

// RegisterRedactedSecret registers a sensitive credential string so SanitizeError always scrubs it.
func RegisterRedactedSecret(secret string) {
	s := strings.TrimSpace(secret)
	if len(s) < 4 {
		return
	}
	redactedSecretsMu.Lock()
	defer redactedSecretsMu.Unlock()
	for _, existing := range redactedSecrets {
		if existing == s {
			return
		}
	}
	redactedSecrets = append(redactedSecrets, s)
}

func registerProxyURLSecrets(u *url.URL) {
	if u == nil || u.User == nil {
		return
	}
	if user := u.User.Username(); len(user) >= 4 {
		RegisterRedactedSecret(user)
	}
	if pass, ok := u.User.Password(); ok && len(pass) >= 4 {
		RegisterRedactedSecret(pass)
	}
}

type Config struct {
	ProxiesFile         string
	ResidentialProxyURL string
	DisableResidential  bool
	MaxInflightPerProxy int
	AllowDirectIfEmpty  bool
	ProbeURL            string
}

type Slot struct {
	ID            string
	HostMasked    string
	IsResidential bool

	rawURL    string
	parsedURL *url.URL
	client    *http.Client
	transport *http.Transport
	sem       chan struct{}

	mu                   sync.Mutex
	inflight             int
	ewmaMs               float64
	ewmaInit             bool
	successes            int64
	playerSuccesses      int64
	failures             int64
	rateLimits           int64
	botWalls             int64
	networkErrors        int64
	consecutiveErrors    int
	rateLimitStreak      int
	botWallStreak        int
	quarantineCount      int
	generalCooldownUntil time.Time
	playerCooldownUntil  time.Time
	quarantineUntil      time.Time
	playerVerified       *bool
	lastError            string
	lastUsed             time.Time
}

type Lease struct {
	Slot     *Slot
	pool     *Pool
	tier     Tier
	released atomic.Bool
}

func (l *Lease) Release() {
	if l == nil || l.Slot == nil {
		return
	}
	if !l.released.CompareAndSwap(false, true) {
		return
	}
	l.Slot.mu.Lock()
	if l.Slot.inflight > 0 {
		l.Slot.inflight--
	}
	l.Slot.mu.Unlock()
	<-l.Slot.sem
}

type Response struct {
	StatusCode        int
	FinalURL          string
	Headers           http.Header
	Body              []byte
	WireBytesRx       int64
	WireBytesTx       int64
	UncompressedBytes int64
	LatencyMs         float64
	SlotID            string
	WasGzip           bool
}

type SlotTelemetry struct {
	SlotID              string   `json:"slot_id"`
	HostMasked          string   `json:"host_masked"`
	IsResidential       bool     `json:"is_residential"`
	GeneralReady        bool     `json:"general_ready"`
	PlayerReady         bool     `json:"player_ready"`
	PlayerVerified      *bool    `json:"player_verified"`
	Quarantined         bool     `json:"quarantined"`
	Inflight            int      `json:"inflight"`
	EwmaMs              *float64 `json:"ewma_ms"`
	Successes           int64    `json:"successes"`
	PlayerSuccesses     int64    `json:"player_successes"`
	Failures            int64    `json:"failures"`
	RateLimits          int64    `json:"rate_limits"`
	BotWalls            int64    `json:"bot_walls"`
	NetworkErrors       int64    `json:"network_errors"`
	GeneralCooldownRemS int      `json:"general_cooldown_rem_s"`
	PlayerCooldownRemS  int      `json:"player_cooldown_rem_s"`
	QuarantineRemS      int      `json:"quarantine_rem_s"`
	LastError           string   `json:"last_error,omitempty"`
}

type Metrics struct {
	UptimeSeconds         float64         `json:"uptime_s"`
	GoRSSMB               float64         `json:"go_rss_mb"`
	GoHeapMB              float64         `json:"go_heap_mb"`
	Goroutines            int             `json:"goroutines"`
	OpenFDs               int             `json:"open_fds"`
	Total                 int             `json:"total"`
	Ready                 int             `json:"ready"`
	Cooling               int             `json:"cooling"`
	ReadyGeneral          int             `json:"ready_general"`
	ReadyPlayer           int             `json:"ready_player"`
	PlayerVerifiedOK      int             `json:"player_verified_ok"`
	PlayerBlocked         int             `json:"player_blocked"`
	Quarantined           int             `json:"quarantined"`
	Inflight              int             `json:"inflight"`
	ResidentialConfigured bool            `json:"residential_configured"`
	GeneralBytesRx        int64           `json:"general_bytes_rx"`
	GeneralBytesTx        int64           `json:"general_bytes_tx"`
	PlayerBytesRx         int64           `json:"player_bytes_rx"`
	PlayerBytesTx         int64           `json:"player_bytes_tx"`
	GeneralBytesMB        float64         `json:"general_bytes_mb"`
	PlayerBytesMB         float64         `json:"player_bytes_mb"`
	TotalBytesMB          float64         `json:"total_bytes_mb"`
	GeneralRequests       int64           `json:"general_requests"`
	PlayerRequests        int64           `json:"player_requests"`
	VideosExtracted       int64           `json:"videos_extracted"`
	TranscriptsExtracted  int64           `json:"transcripts_extracted"`
	VideosPerGB           float64         `json:"videos_per_gb"`
	GeneralVideosPerGB    float64         `json:"general_videos_per_gb"`
	BytesPerVideo         float64         `json:"bytes_per_video"`
	Successes             int64           `json:"successes"`
	PlayerSuccesses       int64           `json:"player_successes"`
	Failures              int64           `json:"failures"`
	RateLimits            int64           `json:"rate_limits"`
	BotWalls              int64           `json:"bot_walls"`
	NetworkErrors         int64           `json:"network_errors"`
	P50EwmaMs             *float64        `json:"p50_ewma_ms"`
	Slots                 []SlotTelemetry `json:"slots,omitempty"`
}

type Pool struct {
	startedAt          time.Time
	slots              []*Slot
	slotsByID          map[string]*Slot
	residentialSlot    *Slot
	directClient       *http.Client
	allowDirectIfEmpty bool
	probeURL           string

	generalBytesRx       atomic.Int64
	generalBytesTx       atomic.Int64
	playerBytesRx        atomic.Int64
	playerBytesTx        atomic.Int64
	generalRequests      atomic.Int64
	playerRequests       atomic.Int64
	videosExtracted      atomic.Int64
	transcriptsExtracted atomic.Int64
}

func SanitizeError(msg string) string {
	cleaned := credRegex.ReplaceAllString(msg, "://REDACTED@")
	cleaned = authHeaderRegex.ReplaceAllString(cleaned, "$1: REDACTED")
	cleaned = bareCredRegex.ReplaceAllString(cleaned, "REDACTED@")
	redactedSecretsMu.RLock()
	secrets := redactedSecrets
	redactedSecretsMu.RUnlock()
	for _, sec := range secrets {
		if sec != "" && strings.Contains(cleaned, sec) {
			cleaned = strings.ReplaceAll(cleaned, sec, "REDACTED")
		}
	}
	if len(cleaned) > 400 {
		return cleaned[:400]
	}
	return cleaned
}

func MaskProxyHost(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "unknown"
	}
	host := u.Hostname()
	port := u.Port()
	masked := host
	if m := ipv4Regex.FindStringSubmatch(host); len(m) == 5 {
		masked = fmt.Sprintf("%s.%s.*.*", m[1], m[2])
	} else if strings.Contains(host, ":") {
		parts := strings.Split(host, ":")
		if len(parts) >= 2 {
			masked = parts[0] + ":" + parts[1] + ":*:*"
		} else {
			masked = "ipv6:*"
		}
	} else if len(host) > 6 {
		parts := strings.Split(host, ".")
		if len(parts) >= 2 {
			masked = "***." + strings.Join(parts[len(parts)-2:], ".")
		} else {
			masked = host[:3] + "***"
		}
	}
	if port != "" {
		return masked + ":" + port
	}
	return masked
}

func normalizeProxyLine(line string) string {
	s := strings.TrimSpace(line)
	if s == "" || strings.HasPrefix(s, "#") {
		return ""
	}
	if strings.Contains(s, "://") {
		return s
	}
	parts := strings.Split(s, ":")
	if len(parts) == 4 {
		return fmt.Sprintf("http://%s:%s@%s:%s", url.QueryEscape(parts[2]), url.QueryEscape(parts[3]), parts[0], parts[1])
	}
	if len(parts) == 2 {
		return fmt.Sprintf("http://%s:%s", parts[0], parts[1])
	}
	return ""
}

// LookupEnvSecret reads an optional secret from process env or env files without ever logging it.
func LookupEnvSecret(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	envFiles := []string{".env"}
	for _, path := range envFiles {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
				continue
			}
			idx := strings.IndexByte(line, '=')
			k := strings.TrimSpace(line[:idx])
			v := strings.TrimSpace(line[idx+1:])
			v = strings.Trim(v, `"'`)
			for _, want := range keys {
				if k == want && v != "" {
					_ = f.Close()
					return v
				}
			}
		}
		_ = f.Close()
	}
	return ""
}

func buildTransport(proxyURL *url.URL, maxConns int) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          maxConns * 4,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       maxConns,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
	}
	if proxyURL != nil {
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	return tr
}

func NewPool(cfg Config) (*Pool, error) {
	if cfg.MaxInflightPerProxy <= 0 {
		cfg.MaxInflightPerProxy = DefaultMaxInflightPerProxy
	}
	if cfg.ProbeURL == "" {
		cfg.ProbeURL = "https://www.youtube.com/youtubei/v1/player?prettyPrint=false"
	}

	p := &Pool{
		startedAt:          time.Now(),
		slotsByID:          make(map[string]*Slot),
		allowDirectIfEmpty: cfg.AllowDirectIfEmpty,
		probeURL:           cfg.ProbeURL,
	}

	if cfg.ProxiesFile != "" {
		f, err := os.Open(cfg.ProxiesFile)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("open proxies file: %w", err)
			}
		} else {
			defer f.Close()
			seen := make(map[string]struct{})
			scanner := bufio.NewScanner(f)
			idx := 0
			for scanner.Scan() {
				norm := normalizeProxyLine(scanner.Text())
				if norm == "" {
					continue
				}
				if _, dup := seen[norm]; dup {
					continue
				}
				u, perr := url.Parse(norm)
				if perr != nil || u.Host == "" {
					continue
				}
				seen[norm] = struct{}{}
				registerProxyURLSecrets(u)
				idx++
				tr := buildTransport(u, 8)
				slot := &Slot{
					ID:            fmt.Sprintf("p%03d", idx),
					HostMasked:    MaskProxyHost(norm),
					IsResidential: false,
					rawURL:        norm,
					parsedURL:     u,
					transport:     tr,
					client: &http.Client{
						Transport: tr,
						Timeout:   25 * time.Second,
					},
					sem: make(chan struct{}, cfg.MaxInflightPerProxy),
				}
				p.slots = append(p.slots, slot)
				p.slotsByID[slot.ID] = slot
			}
			if serr := scanner.Err(); serr != nil {
				return nil, fmt.Errorf("scan proxies file: %w", serr)
			}
		}
	}

	resURL := ""
	if !cfg.DisableResidential {
		resURL = strings.TrimSpace(cfg.ResidentialProxyURL)
		if resURL == "" {
			resURL = LookupEnvSecret("RESIDENTIAL_PROXY_URL")
		}
	}
	if resURL != "" {
		norm := normalizeProxyLine(resURL)
		if u, err := url.Parse(norm); err == nil && u.Host != "" {
			registerProxyURLSecrets(u)
			tr := buildTransport(u, 32)
			verifiedTrue := true
			resSlot := &Slot{
				ID:             "res001",
				HostMasked:     "residential:" + MaskProxyHost(norm),
				IsResidential:  true,
				rawURL:         norm,
				parsedURL:      u,
				transport:      tr,
				client:         &http.Client{Transport: tr, Timeout: 25 * time.Second},
				sem:            make(chan struct{}, ResidentialMaxInflight),
				playerVerified: &verifiedTrue,
			}
			p.residentialSlot = resSlot
			p.slotsByID[resSlot.ID] = resSlot
		}
	}

	if len(p.slots) == 0 && p.residentialSlot == nil && p.allowDirectIfEmpty {
		tr := buildTransport(nil, 16)
		p.directClient = &http.Client{Transport: tr, Timeout: 25 * time.Second}
	}

	return p, nil
}

func (p *Pool) HasProxies() bool {
	return len(p.slots) > 0 || p.residentialSlot != nil
}

func (p *Pool) HasResidential() bool {
	return p.residentialSlot != nil
}

func (p *Pool) SlotCount() int {
	return len(p.slots)
}

func (p *Pool) Close() {
	for _, s := range p.slots {
		if s.transport != nil {
			s.transport.CloseIdleConnections()
		}
	}
	if p.residentialSlot != nil && p.residentialSlot.transport != nil {
		p.residentialSlot.transport.CloseIdleConnections()
	}
	if p.directClient != nil {
		p.directClient.CloseIdleConnections()
	}
}

func (s *Slot) isQuarantined(now time.Time) bool {
	return now.Before(s.quarantineUntil)
}

func (s *Slot) isGeneralReady(now time.Time) bool {
	return !s.isQuarantined(now) && !now.Before(s.generalCooldownUntil)
}

func (s *Slot) isPlayerReady(now time.Time) bool {
	return !s.isQuarantined(now) && !now.Before(s.generalCooldownUntil) && !now.Before(s.playerCooldownUntil)
}

func (p *Pool) Acquire(ctx context.Context, tier Tier, exclude map[string]struct{}, preferredID string) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !p.HasProxies() {
		if p.allowDirectIfEmpty && p.directClient != nil {
			return &Lease{Slot: nil, pool: p, tier: tier}, nil
		}
		return nil, ErrNoProxyAvailable
	}

	tryTake := func(s *Slot, block bool) (*Lease, bool) {
		if s == nil {
			return nil, false
		}
		if exclude != nil {
			if _, skip := exclude[s.ID]; skip {
				return nil, false
			}
		}
		if !block {
			select {
			case s.sem <- struct{}{}:
				s.mu.Lock()
				s.inflight++
				s.lastUsed = time.Now()
				s.mu.Unlock()
				return &Lease{Slot: s, pool: p, tier: tier}, true
			default:
				return nil, false
			}
		}
		select {
		case s.sem <- struct{}{}:
			s.mu.Lock()
			s.inflight++
			s.lastUsed = time.Now()
			s.mu.Unlock()
			return &Lease{Slot: s, pool: p, tier: tier}, true
		case <-ctx.Done():
			return nil, false
		}
	}

	now := time.Now()

	// 1. Preferred warm slot (e.g. player -> timedtext on same proxy)
	if preferredID != "" {
		if pref, ok := p.slotsByID[preferredID]; ok {
			pref.mu.Lock()
			okReady := !pref.isQuarantined(now)
			if tier == TierPlayer {
				okReady = pref.isPlayerReady(now)
			} else {
				okReady = pref.isGeneralReady(now)
			}
			pref.mu.Unlock()
			if okReady {
				if lease, taken := tryTake(pref, false); taken {
					return lease, nil
				}
			}
		}
	}

	// 2. Residential priority lane for TierPlayer when configured
	if tier == TierPlayer && p.residentialSlot != nil {
		p.residentialSlot.mu.Lock()
		resReady := p.residentialSlot.isPlayerReady(now)
		p.residentialSlot.mu.Unlock()
		if resReady {
			if lease, taken := tryTake(p.residentialSlot, false); taken {
				return lease, nil
			}
		}
	}

	type scoredSlot struct {
		slot  *Slot
		score float64
		ready bool
	}

	candidates := make([]scoredSlot, 0, len(p.slots))
	fallback := make([]scoredSlot, 0, len(p.slots))

	for _, s := range p.slots {
		if exclude != nil {
			if _, skip := exclude[s.ID]; skip {
				continue
			}
		}
		s.mu.Lock()
		quarantined := s.isQuarantined(now)
		ready := s.isGeneralReady(now)
		if tier == TierPlayer {
			ready = s.isPlayerReady(now)
		}
		ewma := 400.0
		if s.ewmaInit {
			ewma = s.ewmaMs
		}
		score := float64(s.inflight)*120.0 + ewma*0.4 + rand.Float64()*40.0
		if tier == TierPlayer {
			if s.playerVerified != nil && *s.playerVerified {
				score -= 500.0
			} else if s.playerVerified != nil && !*s.playerVerified {
				score += 400.0
			}
		}
		rem := time.Duration(0)
		if tier == TierPlayer && s.playerCooldownUntil.After(now) {
			rem = s.playerCooldownUntil.Sub(now)
		}
		if s.generalCooldownUntil.After(now) && s.generalCooldownUntil.Sub(now) > rem {
			rem = s.generalCooldownUntil.Sub(now)
		}
		s.mu.Unlock()

		if quarantined {
			continue
		}
		if ready {
			candidates = append(candidates, scoredSlot{slot: s, score: score, ready: true})
		} else {
			fallback = append(fallback, scoredSlot{slot: s, score: rem.Seconds() + score*0.01, ready: false})
		}
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].score < candidates[j].score })
	for _, c := range candidates {
		if lease, taken := tryTake(c.slot, false); taken {
			return lease, nil
		}
	}
	if len(candidates) > 0 {
		if lease, taken := tryTake(candidates[0].slot, true); taken {
			return lease, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	// Never fall back to the direct host IP when proxies are loaded.
	sort.Slice(fallback, func(i, j int) bool { return fallback[i].score < fallback[j].score })
	for _, f := range fallback {
		if lease, taken := tryTake(f.slot, false); taken {
			return lease, nil
		}
	}
	if len(fallback) > 0 {
		if lease, taken := tryTake(fallback[0].slot, true); taken {
			return lease, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	return nil, ErrNoProxyAvailable
}

func (p *Pool) ReportSuccess(slot *Slot, tier Tier, latencyMs float64) {
	if slot == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	slot.successes++
	slot.consecutiveErrors = 0
	slot.rateLimitStreak = 0
	slot.quarantineCount = 0
	slot.quarantineUntil = time.Time{}
	slot.generalCooldownUntil = time.Time{}
	slot.lastError = ""
	if latencyMs > 0 {
		if !slot.ewmaInit {
			slot.ewmaMs = latencyMs
			slot.ewmaInit = true
		} else {
			slot.ewmaMs = 0.25*latencyMs + 0.75*slot.ewmaMs
		}
	}
	if tier == TierPlayer {
		slot.playerSuccesses++
		slot.botWallStreak = 0
		slot.playerCooldownUntil = time.Time{}
		v := true
		slot.playerVerified = &v
	}
}

func (p *Pool) ReportFailureByID(slotID string, tier Tier, reason FailureReason, errDetail string) {
	if slotID == "" || slotID == "direct" {
		return
	}
	if slot, ok := p.slotsByID[slotID]; ok {
		p.ReportFailure(slot, tier, reason, errDetail)
	}
}

func (p *Pool) ReportFailure(slot *Slot, tier Tier, reason FailureReason, errDetail string) {
	if slot == nil {
		return
	}
	now := time.Now()
	slot.mu.Lock()
	defer slot.mu.Unlock()

	slot.failures++
	slot.lastError = SanitizeError(errDetail)

	switch reason {
	case ReasonRateLimit:
		slot.rateLimits++
		slot.rateLimitStreak++
		cd := math.Min(RateLimitMaxSeconds, RateLimitBaseSeconds*math.Pow(2, float64(slot.rateLimitStreak-1)))
		until := now.Add(time.Duration(cd * float64(time.Second)))
		if until.After(slot.generalCooldownUntil) {
			slot.generalCooldownUntil = until
		}
		if tier == TierPlayer && until.After(slot.playerCooldownUntil) {
			slot.playerCooldownUntil = until
		}
	case ReasonBotWall:
		slot.botWalls++
		if tier == TierPlayer {
			slot.botWallStreak++
			cd := math.Min(BotWallMaxSeconds, BotWallBaseSeconds*math.Pow(2, float64(slot.botWallStreak-1)))
			until := now.Add(time.Duration(cd * float64(time.Second)))
			if until.After(slot.playerCooldownUntil) {
				slot.playerCooldownUntil = until
			}
			v := false
			slot.playerVerified = &v
		} else {
			cd := 120.0
			until := now.Add(time.Duration(cd * float64(time.Second)))
			if until.After(slot.generalCooldownUntil) {
				slot.generalCooldownUntil = until
			}
		}
	default:
		slot.networkErrors++
		slot.consecutiveErrors++
		cd := math.Min(120.0, 15.0*math.Pow(2, float64(slot.consecutiveErrors-1)))
		until := now.Add(time.Duration(cd * float64(time.Second)))
		if until.After(slot.generalCooldownUntil) {
			slot.generalCooldownUntil = until
		}
		if slot.consecutiveErrors >= QuarantineThreshold && !slot.IsResidential {
			slot.quarantineCount++
			qSec := math.Min(QuarantineMaxSeconds, QuarantineBaseSeconds*math.Pow(1.5, float64(slot.quarantineCount-1)))
			slot.quarantineUntil = now.Add(time.Duration(qSec * float64(time.Second)))
		}
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (p *Pool) Do(ctx context.Context, tier Tier, slot *Slot, method, rawURL string, headers http.Header, body []byte, timeout time.Duration) (*Response, error) {
	var client *http.Client
	slotID := "direct"
	if slot != nil {
		client = slot.client
		slotID = slot.ID
	} else if p.allowDirectIfEmpty && p.directClient != nil {
		client = p.directClient
	} else {
		return nil, ErrNoProxyAvailable
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, bodyReader)
	if err != nil {
		return nil, err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if req.Header.Get("Accept-Encoding") == "" {
		req.Header.Set("Accept-Encoding", "gzip")
	}

	txBytes := int64(len(body)) + int64(len(method)+len(rawURL)+64)
	for k, vals := range req.Header {
		for _, v := range vals {
			txBytes += int64(len(k) + len(v) + 4)
		}
	}

	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		p.addTraffic(tier, 0, txBytes)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New(SanitizeError(err.Error()))
	}
	defer resp.Body.Close()

	cr := &countingReader{r: resp.Body}
	var reader io.Reader = cr
	wasGzip := strings.Contains(strings.ToLower(resp.Header.Get("Content-Encoding")), "gzip")
	if wasGzip {
		gz, gerr := gzip.NewReader(cr)
		if gerr != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(cr, 64*1024))
			p.addTraffic(tier, cr.n, txBytes)
			return nil, fmt.Errorf("gzip reader: %w", gerr)
		}
		defer gz.Close()
		reader = gz
	}

	payload, rerr := io.ReadAll(io.LimitReader(reader, 16*1024*1024))
	if wasGzip {
		_, _ = io.Copy(io.Discard, io.LimitReader(cr, 64*1024))
	}
	wireRx := cr.n
	p.addTraffic(tier, wireRx, txBytes)
	if rerr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New(SanitizeError(rerr.Error()))
	}

	latencyMs := float64(time.Since(t0).Microseconds()) / 1000.0
	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return &Response{
		StatusCode:        resp.StatusCode,
		FinalURL:          finalURL,
		Headers:           resp.Header.Clone(),
		Body:              payload,
		WireBytesRx:       wireRx,
		WireBytesTx:       txBytes,
		UncompressedBytes: int64(len(payload)),
		LatencyMs:         latencyMs,
		SlotID:            slotID,
		WasGzip:           wasGzip,
	}, nil
}

func (p *Pool) addTraffic(tier Tier, rx, tx int64) {
	if tier == TierPlayer {
		p.playerBytesRx.Add(rx)
		p.playerBytesTx.Add(tx)
		p.playerRequests.Add(1)
	} else {
		p.generalBytesRx.Add(rx)
		p.generalBytesTx.Add(tx)
		p.generalRequests.Add(1)
	}
}

func (p *Pool) RecordVideosExtracted(count int) {
	if count > 0 {
		p.videosExtracted.Add(int64(count))
	}
}

func (p *Pool) RecordTranscriptsExtracted(count int) {
	if count > 0 {
		p.transcriptsExtracted.Add(int64(count))
	}
}

// ProbeSlots tests unverified or quarantined proxies (or all if onlyNeeded==false) against YouTube ANDROID player.
func (p *Pool) ProbeSlots(ctx context.Context, onlyNeeded bool, maxConcurrency int) map[string]int {
	if maxConcurrency <= 0 {
		maxConcurrency = 16
	}
	now := time.Now()
	targets := make([]*Slot, 0, len(p.slots))
	for _, s := range p.slots {
		s.mu.Lock()
		needs := !onlyNeeded || s.isQuarantined(now) || s.playerVerified == nil
		s.mu.Unlock()
		if needs {
			targets = append(targets, s)
		}
	}

	probeBody := []byte(`{"context":{"client":{"clientName":"ANDROID","clientVersion":"20.10.38","androidSdkVersion":34,"hl":"en","gl":"US"}},"videoId":"jNQXAC9IVRw"}`)
	hdrs := http.Header{
		"Content-Type":    []string{"application/json"},
		"Accept-Encoding": []string{"gzip"},
		"Accept-Language": []string{"en-US,en;q=0.9"},
		"User-Agent":      []string{"com.google.android.youtube/20.10.38 (Linux; U; Android 14) gzip"},
		"Cookie":          []string{YouTubeConsentCookie},
	}

	var mu sync.Mutex
	summary := map[string]int{
		"probed":         len(targets),
		"player_ok":      0,
		"player_blocked": 0,
		"network_failed": 0,
	}

	sem := make(chan struct{}, maxConcurrency)
	var wg sync.WaitGroup
	for _, slot := range targets {
		wg.Add(1)
		go func(s *Slot) {
			defer wg.Done()
			defer func() {
				_ = recover()
			}()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			resp, err := p.Do(ctx, TierPlayer, s, http.MethodPost, p.probeURL, hdrs, probeBody, 10*time.Second)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				p.ReportFailure(s, TierGeneral, ReasonNetwork, err.Error())
				mu.Lock()
				summary["network_failed"]++
				mu.Unlock()
				return
			}
			if resp.StatusCode == 429 {
				p.ReportFailure(s, TierGeneral, ReasonRateLimit, "probe HTTP 429")
				mu.Lock()
				summary["network_failed"]++
				mu.Unlock()
				return
			}
			if resp.StatusCode >= 400 {
				p.ReportFailure(s, TierGeneral, ReasonNetwork, fmt.Sprintf("probe HTTP %d", resp.StatusCode))
				mu.Lock()
				summary["network_failed"]++
				mu.Unlock()
				return
			}
			bodyStr := string(resp.Body)
			if strings.Contains(bodyStr, `"status":"OK"`) && strings.Contains(bodyStr, `"videoId":"jNQXAC9IVRw"`) {
				p.ReportSuccess(s, TierPlayer, resp.LatencyMs)
				mu.Lock()
				summary["player_ok"]++
				mu.Unlock()
			} else {
				p.ReportSuccess(s, TierGeneral, resp.LatencyMs)
				p.ReportFailure(s, TierPlayer, ReasonBotWall, "probe player bot_wall")
				mu.Lock()
				summary["player_blocked"]++
				mu.Unlock()
			}
		}(slot)
	}
	wg.Wait()
	return summary
}

func (p *Pool) StartBackgroundProber(ctx context.Context, onSummary func(string, map[string]int)) {
	go func() {
		select {
		case <-time.After(1 * time.Second):
		case <-ctx.Done():
			return
		}
		if p.HasProxies() && len(p.slots) > 0 {
			s := p.ProbeSlots(ctx, false, 20)
			if onSummary != nil {
				onSummary("startup", s)
			}
		}
		ticker := time.NewTicker(ProbeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if len(p.slots) > 0 {
					s := p.ProbeSlots(ctx, true, 12)
					if onSummary != nil && s["probed"] > 0 {
						onSummary("recovery", s)
					}
				}
			}
		}
	}()
}

func readProcessRSSMB() float64 {
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return math.Round(float64(m.Sys)/(1024*1024)*100) / 100
	}
	fields := strings.Fields(string(b))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	rssBytes := float64(pages) * float64(os.Getpagesize())
	return math.Round(rssBytes/(1024*1024)*100) / 100
}

func readProcessOpenFDs() int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(entries)
}

func (p *Pool) Metrics(includeSlots bool) Metrics {
	now := time.Now()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	var (
		readyGen, readyPlay, playVerifiedOK, playBlocked, quarantined, inflight int
		successes, playSuccesses, failures, rateLimits, botWalls, netErrs       int64
		ewmas                                                                   []float64
		slotList                                                                []SlotTelemetry
	)

	allSlots := make([]*Slot, 0, len(p.slots)+1)
	if p.residentialSlot != nil {
		allSlots = append(allSlots, p.residentialSlot)
	}
	allSlots = append(allSlots, p.slots...)

	if includeSlots {
		slotList = make([]SlotTelemetry, 0, len(allSlots))
	}

	for _, s := range allSlots {
		s.mu.Lock()
		q := s.isQuarantined(now)
		rg := s.isGeneralReady(now)
		rp := s.isPlayerReady(now)
		if !s.IsResidential {
			if q {
				quarantined++
			}
			if rg {
				readyGen++
			}
		}
		if rp {
			readyPlay++
			if s.playerVerified != nil && *s.playerVerified {
				playVerifiedOK++
			}
		}
		if s.playerCooldownUntil.After(now) {
			playBlocked++
		}
		inflight += s.inflight
		successes += s.successes
		playSuccesses += s.playerSuccesses
		failures += s.failures
		rateLimits += s.rateLimits
		botWalls += s.botWalls
		netErrs += s.networkErrors
		var ewmaPtr *float64
		if s.ewmaInit {
			v := math.Round(s.ewmaMs*10) / 10
			ewmaPtr = &v
			ewmas = append(ewmas, v)
		}
		var pvCopy *bool
		if s.playerVerified != nil {
			v := *s.playerVerified
			pvCopy = &v
		}
		if includeSlots {
			gRem := int(math.Max(0, s.generalCooldownUntil.Sub(now).Seconds()))
			pRem := int(math.Max(0, s.playerCooldownUntil.Sub(now).Seconds()))
			qRem := int(math.Max(0, s.quarantineUntil.Sub(now).Seconds()))
			slotList = append(slotList, SlotTelemetry{
				SlotID:              s.ID,
				HostMasked:          s.HostMasked,
				IsResidential:       s.IsResidential,
				GeneralReady:        rg,
				PlayerReady:         rp,
				PlayerVerified:      pvCopy,
				Quarantined:         q,
				Inflight:            s.inflight,
				EwmaMs:              ewmaPtr,
				Successes:           s.successes,
				PlayerSuccesses:     s.playerSuccesses,
				Failures:            s.failures,
				RateLimits:          s.rateLimits,
				BotWalls:            s.botWalls,
				NetworkErrors:       s.networkErrors,
				GeneralCooldownRemS: gRem,
				PlayerCooldownRemS:  pRem,
				QuarantineRemS:      qRem,
				LastError:           s.lastError,
			})
		}
		s.mu.Unlock()
	}

	var p50Ptr *float64
	if len(ewmas) > 0 {
		sort.Float64s(ewmas)
		v := ewmas[len(ewmas)/2]
		p50Ptr = &v
	}

	genRx := p.generalBytesRx.Load()
	genTx := p.generalBytesTx.Load()
	plRx := p.playerBytesRx.Load()
	plTx := p.playerBytesTx.Load()
	totalBytes := genRx + genTx + plRx + plTx
	genTotal := genRx + genTx
	vids := p.videosExtracted.Load()
	trans := p.transcriptsExtracted.Load()

	const bytesPerGB = 1024.0 * 1024.0 * 1024.0
	const bytesPerMB = 1024.0 * 1024.0

	videosPerGB := 0.0
	if vids > 0 && totalBytes > 0 {
		videosPerGB = math.Round((float64(vids)/(float64(totalBytes)/bytesPerGB))*10) / 10
	}
	genVideosPerGB := 0.0
	if vids > 0 && genTotal > 0 {
		genVideosPerGB = math.Round((float64(vids)/(float64(genTotal)/bytesPerGB))*10) / 10
	}
	bytesPerVideo := 0.0
	if vids > 0 && totalBytes > 0 {
		bytesPerVideo = math.Round((float64(totalBytes)/float64(vids))*10) / 10
	}

	return Metrics{
		UptimeSeconds:         math.Round(time.Since(p.startedAt).Seconds()*10) / 10,
		GoRSSMB:               readProcessRSSMB(),
		GoHeapMB:              math.Round(float64(m.HeapAlloc)/bytesPerMB*100) / 100,
		Goroutines:            runtime.NumGoroutine(),
		OpenFDs:               readProcessOpenFDs(),
		Total:                 len(p.slots),
		Ready:                 readyGen,
		Cooling:               len(p.slots) - readyGen,
		ReadyGeneral:          readyGen,
		ReadyPlayer:           readyPlay,
		PlayerVerifiedOK:      playVerifiedOK,
		PlayerBlocked:         playBlocked,
		Quarantined:           quarantined,
		Inflight:              inflight,
		ResidentialConfigured: p.residentialSlot != nil,
		GeneralBytesRx:        genRx,
		GeneralBytesTx:        genTx,
		PlayerBytesRx:         plRx,
		PlayerBytesTx:         plTx,
		GeneralBytesMB:        math.Round(float64(genRx+genTx)/bytesPerMB*1000) / 1000,
		PlayerBytesMB:         math.Round(float64(plRx+plTx)/bytesPerMB*1000) / 1000,
		TotalBytesMB:          math.Round(float64(totalBytes)/bytesPerMB*1000) / 1000,
		GeneralRequests:       p.generalRequests.Load(),
		PlayerRequests:        p.playerRequests.Load(),
		VideosExtracted:       vids,
		TranscriptsExtracted:  trans,
		VideosPerGB:           videosPerGB,
		GeneralVideosPerGB:    genVideosPerGB,
		BytesPerVideo:         bytesPerVideo,
		Successes:             successes,
		PlayerSuccesses:       playSuccesses,
		Failures:              failures,
		RateLimits:            rateLimits,
		BotWalls:              botWalls,
		NetworkErrors:         netErrs,
		P50EwmaMs:             p50Ptr,
		Slots:                 slotList,
	}
}
