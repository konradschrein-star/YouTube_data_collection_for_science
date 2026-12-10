package crawler

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrBudgetReached  = errors.New("byte_budget_reached")
	ErrProxyInvalid   = errors.New("proxy_invalid")
	ErrProxyAuth      = errors.New("proxy_auth_or_request_failed")
	ErrProxyTransient = errors.New("proxy_transient_error")
)

// Transport performs a single HTTP request while enforcing a hard socket-level
// byte budget (including TLS and proxy handshake bytes).
type Transport interface {
	Fetch(req *http.Request, remainingBytes int64) (FetchResponse, error)
}

// FetchResponse holds the raw HTTP response and exact measured wire bytes.
type FetchResponse struct {
	Body       []byte
	Encoding   string
	Status     int
	Complete   bool
	RetryAfter time.Duration
	BytesRX    int64
	BytesTX    int64
}

type meteredTransport struct {
	proxies   []*url.URL
	sticky    time.Duration
	next      atomic.Uint64
	tlsConfig *tls.Config
	timeout   time.Duration
}

// NewDirectTransport creates a metered HTTP transport that connects directly
// without a proxy.
func NewDirectTransport() Transport {
	return &meteredTransport{timeout: 18 * time.Second}
}

// NewProxyTransport creates a metered HTTP transport backed by one or more
// space- or comma-separated proxy URLs (http, https, socks5, socks5h).
// If sticky > 0, requests share a proxy slot for that duration; otherwise
// proxies rotate round-robin per request.
func NewProxyTransport(proxyList string, sticky time.Duration) (Transport, error) {
	cleaned := strings.ReplaceAll(proxyList, ",", " ")
	fields := strings.Fields(cleaned)
	if len(fields) == 0 {
		return nil, ErrProxyInvalid
	}
	t := &meteredTransport{
		sticky:  sticky,
		timeout: 18 * time.Second,
	}
	for _, entry := range fields {
		u, err := url.Parse(entry)
		if err != nil || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, ErrProxyInvalid
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h":
			t.proxies = append(t.proxies, u)
		default:
			return nil, ErrProxyInvalid
		}
	}
	return t, nil
}

func (t *meteredTransport) pickProxy() *url.URL {
	if len(t.proxies) == 0 {
		return nil
	}
	var idx uint64
	if t.sticky > 0 {
		idx = uint64(time.Now().UnixNano() / t.sticky.Nanoseconds())
	} else {
		idx = t.next.Add(1) - 1
	}
	return t.proxies[idx%uint64(len(t.proxies))]
}

func (t *meteredTransport) Fetch(req *http.Request, remaining int64) (result FetchResponse, err error) {
	if remaining <= 0 {
		return result, ErrBudgetReached
	}
	proxy := t.pickProxy()
	meter := &wireMeter{remaining: remaining}

	httpTransport := &http.Transport{
		DisableCompression:     true,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
		TLSClientConfig:        t.tlsConfig,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if proxy != nil {
				host, _, splitErr := net.SplitHostPort(address)
				if splitErr != nil || !strings.EqualFold(host, proxy.Hostname()) {
					return nil, ErrProxyAuth
				}
			}
			dialer := net.Dialer{Timeout: 8 * time.Second}
			conn, dialErr := dialer.DialContext(ctx, network, address)
			if dialErr != nil {
				return nil, dialErr
			}
			meter.mu.Lock()
			defer meter.mu.Unlock()
			if meter.closed || meter.conn != nil {
				_ = conn.Close()
				return nil, errors.New("connection_closed")
			}
			meter.conn = conn
			return &meteredConn{Conn: conn, meter: meter}, nil
		},
	}

	if proxy != nil {
		httpTransport.Proxy = http.ProxyURL(proxy)
		httpTransport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			switch resp.StatusCode {
			case http.StatusOK:
				return nil
			case http.StatusProxyAuthRequired:
				return ErrProxyAuth
			case http.StatusTooManyRequests:
				meter.mu.Lock()
				meter.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
				meter.limited = true
				meter.mu.Unlock()
				return nil
			case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				return ErrProxyTransient
			default:
				return ErrProxyAuth
			}
		}
	}

	defer func() {
		meter.mu.Lock()
		meter.closed = true
		if meter.conn != nil {
			_ = meter.conn.Close()
		}
		meter.mu.Unlock()
		meter.active.Wait()
		meter.mu.Lock()
		defer meter.mu.Unlock()
		result.BytesRX, result.BytesTX = meter.rx, meter.tx
		if meter.limited && result.Status == 0 {
			result.Status, result.RetryAfter = http.StatusTooManyRequests, meter.retryAfter
			err = nil
		}
		if err != nil && meter.exhausted {
			err = ErrBudgetReached
		}
	}()

	timeout := t.timeout
	if timeout <= 0 {
		timeout = 18 * time.Second
	}
	client := http.Client{
		Transport: httpTransport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) {
			meter.requestWritten.Store(true)
		},
	}))

	res, err := client.Do(req)
	if err != nil {
		for _, sentinel := range []error{ErrBudgetReached, ErrProxyAuth} {
			if errors.Is(err, sentinel) {
				return result, sentinel
			}
		}
		return result, ErrProxyTransient
	}
	defer res.Body.Close()

	result.Status = res.StatusCode
	result.Encoding = res.Header.Get("Content-Encoding")
	if res.StatusCode == http.StatusProxyAuthRequired {
		return result, ErrProxyAuth
	}
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == http.StatusTooManyRequests {
			result.RetryAfter = parseRetryAfter(res.Header.Get("Retry-After"))
		}
		return result, nil
	}

	const maxResponseBytes = 4 << 20
	result.Body, err = io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil || len(result.Body) > maxResponseBytes {
		return result, errors.New("response_unavailable")
	}
	result.Complete = true
	return result, nil
}

func parseRetryAfter(raw string) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 32); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(raw); err == nil {
		if d := time.Until(date); d > 0 {
			return d
		}
	}
	return 0
}

type wireMeter struct {
	mu             sync.Mutex
	active         sync.WaitGroup
	conn           net.Conn
	remaining      int64
	rx, tx         int64
	closed         bool
	exhausted      bool
	limited        bool
	retryAfter     time.Duration
	requestWritten atomic.Bool
}

type meteredConn struct {
	net.Conn
	meter *wireMeter
}

func (c *meteredConn) Read(buf []byte) (int, error) {
	return c.transfer(buf, false, c.Conn.Read)
}

func (c *meteredConn) Write(buf []byte) (int, error) {
	return c.transfer(buf, true, c.Conn.Write)
}

func (c *meteredConn) transfer(buf []byte, write bool, op func([]byte) (int, error)) (int, error) {
	m := c.meter
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0, net.ErrClosed
	}
	allowed := min(int64(len(buf)), m.remaining)
	if !write && !m.requestWritten.Load() {
		// Leave headroom for the request write while the read loop waits on the socket.
		allowed = min(allowed, max(int64(1), m.remaining-2048))
	}
	if (allowed == 0 && len(buf) != 0) || (write && allowed < int64(len(buf))) {
		m.exhausted = true
		m.mu.Unlock()
		return 0, ErrBudgetReached
	}
	m.remaining -= allowed
	m.active.Add(1)
	m.mu.Unlock()

	n, err := op(buf[:allowed])

	m.mu.Lock()
	m.remaining += allowed - int64(n)
	if write {
		m.tx += int64(n)
	} else {
		m.rx += int64(n)
	}
	m.mu.Unlock()
	m.active.Done()
	return n, err
}
