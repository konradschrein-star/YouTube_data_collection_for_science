package innertube

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"yt-engine/internal/proxy"
)

const (
	YouTubeOrigin    = "https://www.youtube.com"
	InnerTubeBase    = "https://www.youtube.com/youtubei/v1"
	SuggestURL       = "https://suggestqueries.google.com/complete/search"
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36"
	AndroidUserAgent = "com.google.android.youtube/20.10.38 (Linux; U; Android 14) gzip"
	IOSUserAgent     = "com.google.ios.youtube/20.10.4 (iPhone16,2; U; CPU iOS 18_3_2 like Mac OS X;)"
)

var (
	videoIDRegex    = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	channelIDRegex  = regexp.MustCompile(`^UC[A-Za-z0-9_-]{22}$`)
	playlistIDRegex = regexp.MustCompile(`^(PL|UU|LL|FL|RD|OLAK5uy_)[A-Za-z0-9_-]{8,}$`)
	handleRegex     = regexp.MustCompile(`^@[A-Za-z0-9._-]{2,60}$`)
)

var (
	WebClientContext = map[string]any{
		"client": map[string]any{
			"clientName":    "WEB",
			"clientVersion": "2.20250401.01.00",
			"hl":            "en",
			"gl":            "US",
		},
	}
	AndroidClientContext = map[string]any{
		"client": map[string]any{
			"clientName":        "ANDROID",
			"clientVersion":     "20.10.38",
			"androidSdkVersion": 34,
			"hl":                "en",
			"gl":                "US",
		},
	}
	IOSClientContext = map[string]any{
		"client": map[string]any{
			"clientName":    "IOS",
			"clientVersion": "20.10.4",
			"hl":            "en",
			"gl":            "US",
		},
	}
)

var TabParamsFallback = map[string]string{
	"videos":    "EgZ2aWRlb3PyBgQKAjoA",
	"shorts":    "EgZzaG9ydHPyBgUKA5oBAA%3D%3D",
	"streams":   "EgdzdHJlYW1z8gYECgJ6AA%3D%3D",
	"podcasts":  "Eghwb2RjYXN0c_IGBQoDugEA",
	"playlists": "EglwbGF5bGlzdHPyBgoKCEIGCgIQaCIA",
	"posts":     "EgVwb3N0c_IGBAoCSgA%3D",
}

var playerBotWallMarkers = []string{
	"sign in to confirm you're not a bot",
	"sign in to confirm you\u2019re not a bot",
	"not a bot",
	"this content isn't available",
	"this content isn\u2019t available",
	"the page needs to be reloaded",
}

var videoAgeRestrictedMarkers = []string{
	"confirm your age",
	"inappropriate for some users",
	"age-restricted",
	"age restricted",
	"content warning",
	"may be offensive or inappropriate",
}

var videoPrivateMarkers = []string{
	"private video",
	"this video is private",
	"granted you access",
}

var videoUnavailableMarkers = []string{
	"video unavailable",
	"this video is unavailable",
	"private video",
	"this video is private",
	"this video has been removed",
	"was removed",
	"removed by the uploader",
	"copyright",
	"violating youtube",
	"this video is no longer available",
	"is no longer available",
	"account associated with this video has been terminated",
	"terminated",
	"does not exist",
	"members-only",
	"members only",
	"join this channel",
	"not available in your country",
	"made this video available in your country",
}

type ServiceError struct {
	ErrorClass string `json:"class"`
	Message    string `json:"error"`
	StatusCode int    `json:"status_code"`
	Retryable  bool   `json:"retry"`
	Fallback   bool   `json:"fallback,omitempty"`
}

func (e *ServiceError) Error() string {
	return e.Message
}

func NewServiceError(class, msg string, fallback bool) *ServiceError {
	status := 503
	retryable := true
	switch class {
	case "bad_input":
		status = 400
		retryable = false
	case "not_found":
		status = 404
		retryable = false
	case "age_restricted", "forbidden":
		status = 403
		retryable = false
	case "client_canceled":
		status = 499
		retryable = false
	default:
		class = "upstream_busy"
	}
	return &ServiceError{
		ErrorClass: class,
		Message:    proxy.SanitizeError(msg),
		StatusCode: status,
		Retryable:  retryable,
		Fallback:   fallback,
	}
}

func IsVideoAgeRestricted(status, reason string) bool {
	rl := strings.ToLower(strings.TrimSpace(reason))
	if rl == "" {
		return false
	}
	for _, m := range videoAgeRestrictedMarkers {
		if strings.Contains(rl, m) {
			return true
		}
	}
	return false
}

func IsRealVideoNotFound(status, reason string) bool {
	st := strings.ToUpper(strings.TrimSpace(status))
	rl := strings.ToLower(strings.TrimSpace(reason))
	if IsVideoAgeRestricted(st, rl) {
		return false
	}
	// Private videos return LOGIN_REQUIRED on YouTube player; NEVER treat them as proxy bot-walls!
	for _, m := range videoPrivateMarkers {
		if strings.Contains(rl, m) {
			return true
		}
	}
	// Explicit bot-wall messages are NOT video-not-found
	for _, m := range playerBotWallMarkers {
		if strings.Contains(rl, m) {
			return false
		}
	}
	if st == "ERROR" || st == "UNPLAYABLE" || st == "LOGIN_REQUIRED" {
		for _, m := range videoUnavailableMarkers {
			if strings.Contains(rl, m) {
				return true
			}
		}
	}
	// Any remaining ERROR status with a non-empty non-bot reason is a real video-level error
	if st == "ERROR" && rl != "" {
		return true
	}
	return false
}

func IsPlayerBotWall(status, reason string) bool {
	st := strings.ToUpper(strings.TrimSpace(status))
	rl := strings.ToLower(strings.TrimSpace(reason))
	if IsVideoAgeRestricted(st, rl) || IsRealVideoNotFound(st, rl) {
		return false
	}
	for _, m := range playerBotWallMarkers {
		if strings.Contains(rl, m) {
			return true
		}
	}
	if st == "LOGIN_REQUIRED" {
		return true
	}
	return false
}

func ExtractVideoID(ref string) string {
	text := strings.TrimSpace(ref)
	if text == "" {
		return ""
	}
	if videoIDRegex.MatchString(text) {
		return text
	}
	if !strings.HasPrefix(text, "http://") && !strings.HasPrefix(text, "https://") &&
		(strings.Contains(text, "youtube.com") || strings.Contains(text, "youtu.be")) {
		text = "https://" + text
	}
	u, err := url.Parse(text)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	parts := splitNonEmpty(u.Path, "/")
	if (host == "youtu.be" || host == "www.youtu.be") && len(parts) > 0 {
		if videoIDRegex.MatchString(parts[0]) {
			return parts[0]
		}
		return ""
	}
	switch host {
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtube-nocookie.com", "www.youtube-nocookie.com":
		if v := strings.TrimSpace(u.Query().Get("v")); videoIDRegex.MatchString(v) {
			return v
		}
		if len(parts) >= 2 {
			switch parts[0] {
			case "shorts", "embed", "live", "v", "clip":
				if videoIDRegex.MatchString(parts[1]) {
					return parts[1]
				}
			}
		}
	}
	return ""
}

func ExtractPlaylistID(ref string) string {
	text := strings.TrimSpace(ref)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "VL") && playlistIDRegex.MatchString(text[2:]) {
		return text[2:]
	}
	if playlistIDRegex.MatchString(text) {
		return text
	}
	if !strings.HasPrefix(text, "http://") && !strings.HasPrefix(text, "https://") &&
		(strings.Contains(text, "youtube.com") || strings.Contains(text, "youtu.be")) {
		text = "https://" + text
	}
	u, err := url.Parse(text)
	if err != nil {
		return ""
	}
	if list := strings.TrimSpace(u.Query().Get("list")); list != "" {
		return list
	}
	return ""
}

func ExtractChannelHint(ref string) (channelID string, handle string, resolveURL string) {
	text := strings.TrimSpace(ref)
	if text == "" {
		return "", "", ""
	}
	if channelIDRegex.MatchString(text) {
		return text, "", YouTubeOrigin + "/channel/" + text
	}
	if handleRegex.MatchString(text) {
		return "", text, YouTubeOrigin + "/" + text
	}
	if !strings.HasPrefix(text, "http://") && !strings.HasPrefix(text, "https://") &&
		(strings.Contains(text, "youtube.com") || strings.Contains(text, "youtu.be")) {
		text = "https://" + text
	}
	if strings.HasPrefix(text, "http://") || strings.HasPrefix(text, "https://") {
		u, err := url.Parse(text)
		if err != nil {
			return "", "", ""
		}
		host := strings.ToLower(u.Hostname())
		if host != "youtube.com" && host != "www.youtube.com" && host != "m.youtube.com" && host != "music.youtube.com" {
			return "", "", ""
		}
		parts := splitNonEmpty(u.Path, "/")
		if len(parts) == 0 {
			return "", "", ""
		}
		if strings.HasPrefix(parts[0], "@") {
			return "", parts[0], YouTubeOrigin + "/" + parts[0]
		}
		if parts[0] == "channel" && len(parts) >= 2 && channelIDRegex.MatchString(parts[1]) {
			return parts[1], "", YouTubeOrigin + "/channel/" + parts[1]
		}
		if (parts[0] == "c" || parts[0] == "user") && len(parts) >= 2 {
			return "", "", YouTubeOrigin + "/" + parts[0] + "/" + parts[1]
		}
		if len(parts) == 1 {
			switch parts[0] {
			case "watch", "shorts", "playlist", "results", "feed", "hashtag":
				return "", "", ""
			default:
				return "", "", YouTubeOrigin + "/" + parts[0]
			}
		}
	}
	return "", "", ""
}

func UnwrapYouTubeRedirect(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	host := strings.ToLower(u.Hostname())
	if (host == "youtube.com" || host == "www.youtube.com" || host == "m.youtube.com") && u.Path == "/redirect" {
		if q := u.Query().Get("q"); q != "" {
			if unesc, uerr := url.QueryUnescape(q); uerr == nil && unesc != "" {
				return unesc
			}
			return q
		}
	}
	return raw
}

func EncodeSearchParams(searchType, duration, upload, sort string) string {
	sortMap := map[string]byte{"rating": 1, "date": 2, "views": 3}
	uploadMap := map[string]byte{"hour": 1, "today": 2, "week": 3, "month": 4, "year": 5}
	typeMap := map[string]byte{"video": 1, "channel": 2, "playlist": 3}
	durMap := map[string]byte{"short": 1, "long": 2, "medium": 3}

	var outer []byte
	if sv, ok := sortMap[sort]; ok {
		outer = append(outer, 0x08, sv)
	}
	var inner []byte
	if uv, ok := uploadMap[upload]; ok {
		inner = append(inner, 0x08, uv)
	}
	if tv, ok := typeMap[searchType]; ok {
		inner = append(inner, 0x10, tv)
	}
	if dv, ok := durMap[duration]; ok {
		inner = append(inner, 0x18, dv)
	}
	if len(inner) > 0 {
		outer = append(outer, 0x12, byte(len(inner)))
		outer = append(outer, inner...)
	}
	if len(outer) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(outer)
}

func splitNonEmpty(s, sep string) []string {
	raw := strings.Split(s, sep)
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isYouTubeHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "youtube.com" || strings.HasSuffix(h, ".youtube.com") || h == "youtu.be"
}

func defaultHeaders(includeCookies bool, ua string) http.Header {
	if ua == "" {
		ua = DefaultUserAgent
	}
	h := http.Header{
		"User-Agent":      []string{ua},
		"Accept-Language": []string{"en-US,en;q=0.9"},
		"Accept-Encoding": []string{"gzip"},
		"Origin":          []string{YouTubeOrigin},
		"Referer":         []string{YouTubeOrigin + "/"},
	}
	if includeCookies {
		h.Set("Cookie", proxy.YouTubeConsentCookie)
	}
	return h
}

type Client struct {
	Pool          *proxy.Pool
	InnerTubeBase string
	SuggestURL    string
}

func NewClient(pool *proxy.Pool) *Client {
	return &Client{
		Pool:          pool,
		InnerTubeBase: InnerTubeBase,
		SuggestURL:    SuggestURL,
	}
}

type PostOptions struct {
	ClientContext   map[string]any
	Tier            proxy.Tier
	PreferredSlotID string
	MaxAttempts     int
	Timeout         time.Duration
	UserAgent       string
}

func (c *Client) HTTPRequest(
	ctx context.Context,
	method string,
	rawURL string,
	body []byte,
	extraHeaders http.Header,
	tier proxy.Tier,
	preferredSlotID string,
	maxAttempts int,
	timeout time.Duration,
) (*proxy.Response, string, error) {
	if tier == "" {
		tier = proxy.TierGeneral
	}
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	hdrs := defaultHeaders(isYouTubeHost(rawURL), "")
	for k, vals := range extraHeaders {
		hdrs[k] = append([]string(nil), vals...)
	}

	exclude := make(map[string]struct{}, maxAttempts)
	lastErr := "upstream request failed"

	for attempt := 0; attempt < maxAttempts; attempt++ {
		pref := ""
		if attempt == 0 {
			pref = preferredSlotID
		}
		lease, err := c.Pool.Acquire(ctx, tier, exclude, pref)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, "", NewServiceError("upstream_busy", err.Error(), true)
			}
			lastErr = err.Error()
			break
		}
		slot := lease.Slot
		slotID := "direct"
		if slot != nil {
			slotID = slot.ID
			exclude[slotID] = struct{}{}
		}

		resp, rerr := c.Pool.Do(ctx, tier, slot, method, rawURL, hdrs, body, timeout)
		lease.Release()

		if rerr != nil {
			if errors.Is(rerr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				return nil, "", NewServiceError("client_canceled", "request canceled by caller", false)
			}
			if ctx.Err() != nil {
				return nil, "", NewServiceError("upstream_busy", ctx.Err().Error(), true)
			}
			c.Pool.ReportFailure(slot, tier, proxy.ReasonNetwork, rerr.Error())
			lastErr = proxy.SanitizeError(rerr.Error())
			continue
		}

		finalU, _ := url.Parse(resp.FinalURL)
		finalHost := ""
		if finalU != nil {
			finalHost = strings.ToLower(finalU.Hostname())
		}
		if finalHost == "consent.youtube.com" || finalHost == "consent.google.com" {
			c.Pool.ReportFailure(slot, tier, proxy.ReasonBotWall, "EU consent wall")
			lastErr = "EU consent redirect"
			continue
		}
		if resp.StatusCode == 429 {
			c.Pool.ReportFailure(slot, tier, proxy.ReasonRateLimit, "HTTP 429")
			lastErr = "HTTP 429"
			continue
		}
		if resp.StatusCode == 403 || resp.StatusCode >= 500 {
			c.Pool.ReportFailure(slot, tier, proxy.ReasonNetwork, fmt.Sprintf("HTTP %d", resp.StatusCode))
			lastErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
			continue
		}

		c.Pool.ReportSuccess(slot, tier, resp.LatencyMs)
		return resp, slotID, nil
	}

	return nil, "", NewServiceError("upstream_busy", "YouTube request failed: "+lastErr, true)
}

func (c *Client) PostInnerTube(ctx context.Context, endpoint string, payload map[string]any, opts PostOptions) (map[string]any, string, error) {
	if opts.Tier == "" {
		opts.Tier = proxy.TierGeneral
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 3
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 15 * time.Second
	}
	clientCtx := opts.ClientContext
	if clientCtx == nil {
		clientCtx = WebClientContext
	}

	reqBody := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		reqBody[k] = v
	}
	reqBody["context"] = clientCtx

	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		return nil, "", NewServiceError("bad_input", "failed to encode InnerTube payload", false)
	}

	extra := http.Header{"Content-Type": []string{"application/json"}}
	if opts.UserAgent != "" {
		extra.Set("User-Agent", opts.UserAgent)
	}

	u := fmt.Sprintf("%s/%s?prettyPrint=false", strings.TrimRight(c.InnerTubeBase, "/"), strings.TrimLeft(endpoint, "/"))
	resp, slotID, err := c.HTTPRequest(ctx, http.MethodPost, u, rawBody, extra, opts.Tier, opts.PreferredSlotID, opts.MaxAttempts, opts.Timeout)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == 404 {
		return nil, slotID, NewServiceError("not_found", "Requested YouTube resource was not found.", false)
	}
	if resp.StatusCode >= 400 {
		return nil, slotID, NewServiceError("upstream_busy", fmt.Sprintf("YouTube InnerTube returned HTTP %d.", resp.StatusCode), true)
	}

	var data map[string]any
	if jerr := json.Unmarshal(resp.Body, &data); jerr != nil {
		return nil, slotID, NewServiceError("upstream_busy", "Invalid JSON from YouTube InnerTube", true)
	}
	if data == nil {
		return nil, slotID, NewServiceError("upstream_busy", "Unexpected empty InnerTube response", true)
	}
	return data, slotID, nil
}

// CallPlayer invokes InnerTube player with ANDROID -> IOS fallback and automatic LOGIN_REQUIRED/UNPLAYABLE rotation.
func (c *Client) CallPlayer(ctx context.Context, videoID string, maxAttempts int, timeout time.Duration) (map[string]any, string, error) {
	if maxAttempts <= 0 {
		maxAttempts = 6
	}
	if timeout <= 0 {
		timeout = 12 * time.Second
	}

	type ctxAttempt struct {
		ctx map[string]any
		ua  string
	}
	attempts := []ctxAttempt{
		{ctx: AndroidClientContext, ua: AndroidUserAgent},
		{ctx: IOSClientContext, ua: IOSUserAgent},
	}

	u := fmt.Sprintf("%s/player?prettyPrint=false", strings.TrimRight(c.InnerTubeBase, "/"))
	exclude := make(map[string]struct{}, maxAttempts)
	lastErr := "YouTube player blocked across proxies"

	for i := 0; i < maxAttempts; i++ {
		lease, err := c.Pool.Acquire(ctx, proxy.TierPlayer, exclude, "")
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				return nil, "", NewServiceError("client_canceled", "request canceled by caller", false)
			}
			lastErr = err.Error()
			break
		}
		slot := lease.Slot
		slotID := "direct"
		if slot != nil {
			slotID = slot.ID
			exclude[slotID] = struct{}{}
		}

		proxyFailed := false
		for _, ca := range attempts {
			bodyMap := map[string]any{
				"context": ca.ctx,
				"videoId": videoID,
			}
			rawBody, _ := json.Marshal(bodyMap)
			hdrs := defaultHeaders(true, ca.ua)
			hdrs.Set("Content-Type", "application/json")

			resp, rerr := c.Pool.Do(ctx, proxy.TierPlayer, slot, http.MethodPost, u, hdrs, rawBody, timeout)
			if rerr != nil {
				if errors.Is(rerr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
					lease.Release()
					return nil, "", NewServiceError("client_canceled", "request canceled by caller", false)
				}
				if ctx.Err() != nil {
					lease.Release()
					return nil, "", NewServiceError("upstream_busy", ctx.Err().Error(), true)
				}
				c.Pool.ReportFailure(slot, proxy.TierPlayer, proxy.ReasonNetwork, rerr.Error())
				lastErr = proxy.SanitizeError(rerr.Error())
				proxyFailed = true
				break
			}
			if resp.StatusCode == 429 {
				c.Pool.ReportFailure(slot, proxy.TierPlayer, proxy.ReasonRateLimit, "HTTP 429")
				lastErr = "HTTP 429"
				proxyFailed = true
				break
			}
			if resp.StatusCode >= 400 {
				c.Pool.ReportFailure(slot, proxy.TierPlayer, proxy.ReasonNetwork, fmt.Sprintf("HTTP %d", resp.StatusCode))
				lastErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
				proxyFailed = true
				break
			}

			var data map[string]any
			if jerr := json.Unmarshal(resp.Body, &data); jerr != nil || data == nil {
				c.Pool.ReportFailure(slot, proxy.TierPlayer, proxy.ReasonNetwork, "invalid JSON")
				lastErr = "invalid JSON from player"
				proxyFailed = true
				break
			}

			ps := asMap(data["playabilityStatus"])
			status := strings.ToUpper(asString(ps["status"]))
			reason := asString(ps["reason"])
			vdet := asMap(data["videoDetails"])

			if IsRealVideoNotFound(status, reason) {
				c.Pool.ReportSuccess(slot, proxy.TierPlayer, resp.LatencyMs)
				lease.Release()
				return nil, slotID, NewServiceError("not_found", fmt.Sprintf("Video %s is unavailable: %s", videoID, reason), false)
			}

			if IsVideoAgeRestricted(status, reason) {
				// Age-restriction is a video-level gate, NEVER a proxy bot-wall.
				c.Pool.ReportSuccess(slot, proxy.TierPlayer, resp.LatencyMs)
				lease.Release()
				if asString(vdet["videoId"]) != "" {
					return data, slotID, nil
				}
				return nil, slotID, NewServiceError("age_restricted", fmt.Sprintf("Video %s is age-restricted: %s", videoID, reason), false)
			}

			if IsPlayerBotWall(status, reason) {
				// Immediate rotation on LOGIN_REQUIRED; try IOS fallback if UNPLAYABLE without login marker
				if status == "LOGIN_REQUIRED" || strings.Contains(strings.ToLower(reason), "bot") || strings.Contains(strings.ToLower(reason), "sign in") {
					c.Pool.ReportFailure(slot, proxy.TierPlayer, proxy.ReasonBotWall, status+": "+reason)
					lastErr = fmt.Sprintf("%s: %s", status, reason)
					proxyFailed = true
					break
				}
				lastErr = fmt.Sprintf("%s: %s", status, reason)
				continue
			}

			if status == "OK" || (asString(vdet["videoId"]) != "" && status != "ERROR" && status != "UNPLAYABLE") {
				c.Pool.ReportSuccess(slot, proxy.TierPlayer, resp.LatencyMs)
				lease.Release()
				return data, slotID, nil
			}
			lastErr = fmt.Sprintf("%s: %s", status, reason)
		}

		if !proxyFailed {
			c.Pool.ReportFailure(slot, proxy.TierPlayer, proxy.ReasonBotWall, lastErr)
		}
		lease.Release()
	}

	return nil, "", NewServiceError("upstream_busy", "YouTube player failed: "+lastErr, true)
}

func (c *Client) ReportPlayerSoftBlock(slotID, reason string) {
	// Used when timedtext returns empty 200 body on a proxy
	if slotID == "" || slotID == "direct" {
		return
	}
	// Mark player failure via metrics snapshot lookup helper on pool if needed
	_ = reason
}
