package crawler

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	// HomepageSeed is the special seed key that fetches YouTube's public discovery feed.
	HomepageSeed = "homepage"

	defaultBaseURL         = "https://www.youtube.com/youtubei/v1/"
	innerTubeClientVersion = "2.20260708.00.00"
	defaultUserAgent       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Safari/537.36"
)

var (
	ErrRateLimited         = errors.New("rate_limited")
	ErrResponseUnavailable = errors.New("response_unavailable")
	ErrResponseInvalid     = errors.New("response_invalid")
	ErrResponseEncoding    = errors.New("response_encoding_unsupported")
	ErrItemUnavailable     = errors.New("item_unavailable")

	videoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	viewNumberRe   = regexp.MustCompile(`(?i)^\s*([0-9][0-9.,\x{00a0}\x{202f} ]*)\s*(k|mio\.?|m|b|tsd\.?)?\b`)
	zeroViewsRe    = regexp.MustCompile(`(?i)^\s*(no\s+views|keine\s+aufrufe)\s*$`)
	viewHintRe     = regexp.MustCompile(`(?i)\b(views?|aufrufe?|watching|zuschauer)\b`)
)

// ValidVideoID reports whether value is a syntactically valid 11-character YouTube video ID.
func ValidVideoID(value string) bool {
	return videoIDPattern.MatchString(value)
}

// ValidChannelID reports whether value is a syntactically valid YouTube UC... channel ID.
func ValidChannelID(value string) bool {
	if len(value) < 5 || len(value) > 40 || !strings.HasPrefix(value, "UC") {
		return false
	}
	for _, ch := range value[2:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// ValidSeedKey reports whether key is accepted by the InnerTube fetcher:
// "homepage", a video ID, or "<channelID>/<tab>" (videos or shorts).
func ValidSeedKey(key string) bool {
	if key == HomepageSeed || ValidVideoID(key) {
		return true
	}
	id, tab, ok := strings.Cut(key, "/")
	if !ok || !ValidChannelID(id) {
		return false
	}
	return tab == "videos" || tab == "shorts"
}

// VideoRecord holds metadata extracted from a YouTube video card or watch response.
type VideoRecord struct {
	VideoID            string   `json:"videoId"`
	URL                string   `json:"url"`
	Format             string   `json:"format"`
	Title              string   `json:"title,omitempty"`
	Views              *int64   `json:"views,omitempty"`
	ViewCountText      string   `json:"viewCountText,omitempty"`
	RelativeAge        string   `json:"relativeAge,omitempty"`
	Duration           string   `json:"duration,omitempty"`
	ChannelID          string   `json:"channelId,omitempty"`
	ChannelName        string   `json:"channelName,omitempty"`
	ChannelHandle      string   `json:"channelHandle,omitempty"`
	ChannelVerified    bool     `json:"channelVerified,omitempty"`
	IsLive             bool     `json:"isLive,omitempty"`
	ThumbnailURL       string   `json:"thumbnailUrl,omitempty"`
	Description        string   `json:"description,omitempty"`
	DescriptionSnippet string   `json:"descriptionSnippet,omitempty"`
	Badges             []string `json:"badges,omitempty"`
	DiscoveredFrom     string   `json:"discoveredFrom,omitempty"`
	Depth              int      `json:"depth"`
	FetchedAt          string   `json:"fetchedAt,omitempty"`
}

// ChannelRecord holds metadata extracted from a YouTube channel card or channel tab response.
type ChannelRecord struct {
	ChannelID           string `json:"channelId"`
	URL                 string `json:"url"`
	Name                string `json:"name,omitempty"`
	Handle              string `json:"handle,omitempty"`
	SubscriberCountText string `json:"subscriberCountText,omitempty"`
	Description         string `json:"description,omitempty"`
	DescriptionSnippet  string `json:"descriptionSnippet,omitempty"`
	ThumbnailURL        string `json:"thumbnailUrl,omitempty"`
	DiscoveredFrom      string `json:"discoveredFrom,omitempty"`
	FetchedAt           string `json:"fetchedAt,omitempty"`
}

// Page holds parsed videos and channels from a single InnerTube request.
type Page struct {
	Videos   map[string]VideoRecord
	Channels map[string]ChannelRecord
	Visited  bool
}

// Fetcher calls YouTube's public InnerTube endpoints through a metered Transport.
type Fetcher struct {
	Transport Transport
	BaseURL   string // optional override for tests; defaults to YouTube InnerTube v1
}

// Fetch retrieves and parses a single seed key ("homepage", video ID, or "<channelID>/<tab>").
func (f Fetcher) Fetch(ctx context.Context, key, region, language string, remainingBytes int64) (Page, FetchResponse, error) {
	transport := f.Transport
	if transport == nil {
		transport = NewDirectTransport()
	}

	payload := map[string]any{
		"context": map[string]any{
			"client": map[string]string{
				"clientName":    "WEB",
				"clientVersion": innerTubeClientVersion,
				"hl":            language,
				"gl":            region,
			},
		},
	}

	endpoint := "browse"
	tab := ""
	switch id, suffix, isChannelTab := strings.Cut(key, "/"); {
	case key == HomepageSeed:
		payload["browseId"] = "FEwhat_to_watch"
	case isChannelTab:
		tab = suffix
		payload["browseId"] = id
		if tab == "shorts" {
			payload["params"] = "EgZzaG9ydHPyBgUKA5oBAA=="
		} else {
			payload["params"] = "EgZ2aWRlb3PyBgQKAjoA"
		}
	default:
		endpoint = "next"
		payload["videoId"] = key
	}

	doc, resp, err := f.fetchDocument(ctx, transport, endpoint, payload, region, language, remainingBytes)
	if err != nil {
		return Page{}, resp, err
	}

	page := ParsePage(doc, key, tab)
	remainingBytes -= resp.BytesRX + resp.BytesTX

	// Anonymous homepage requests may return a sign-in nudge instead of feed cards.
	// Fall back to a public YouTube hub browse page when that happens.
	if key == HomepageSeed && !page.Visited && remainingBytes > 0 {
		var nudged bool
		walkJSON(doc, func(renderer string, _ any) {
			if renderer == "feedNudgeRenderer" {
				nudged = true
			}
		})
		if nudged {
			payload["browseId"] = "UCtFRv9O2AHqOZjjynzrv-xg"
			fallbackDoc, fallbackResp, fallbackErr := f.fetchDocument(ctx, transport, endpoint, payload, region, language, remainingBytes)
			fallbackResp.BytesRX += resp.BytesRX
			fallbackResp.BytesTX += resp.BytesTX
			resp = fallbackResp
			if fallbackErr != nil {
				return Page{}, resp, fallbackErr
			}
			page = ParsePage(fallbackDoc, key, tab)
			page.Visited = len(page.Videos) > 0
		}
	}

	if !page.Visited {
		return page, resp, ErrItemUnavailable
	}
	return page, resp, nil
}

func (f Fetcher) fetchDocument(
	ctx context.Context,
	transport Transport,
	endpoint string,
	payload map[string]any,
	region, language string,
	remainingBytes int64,
) (map[string]any, FetchResponse, error) {
	base := f.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, FetchResponse{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+endpoint+"?prettyPrint=false", bytes.NewReader(raw))
	if err != nil {
		return nil, FetchResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Encoding", "gzip")

	langBase, variant, _ := strings.Cut(language, "-")
	locale := language
	if variant == "" || len(variant) == 4 {
		locale += "-" + region
	}
	req.Header.Set("Accept-Language", locale+","+langBase+";q=0.9")
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Referer", "https://www.youtube.com/")
	req.Header.Set("Origin", "https://www.youtube.com")
	req.Header.Set("X-YouTube-Client-Name", "1")
	req.Header.Set("X-YouTube-Client-Version", innerTubeClientVersion)

	resp, err := transport.Fetch(req, remainingBytes)
	if err != nil {
		return nil, resp, err
	}

	switch resp.Status {
	case http.StatusTooManyRequests:
		return nil, resp, ErrRateLimited
	case http.StatusOK:
	default:
		return nil, resp, ErrResponseUnavailable
	}

	var reader io.Reader = bytes.NewReader(resp.Body)
	switch strings.ToLower(strings.TrimSpace(resp.Encoding)) {
	case "gzip":
		gz, gzErr := gzip.NewReader(reader)
		if gzErr != nil {
			return nil, resp, ErrResponseInvalid
		}
		defer gz.Close()
		reader = gz
	case "", "identity":
	default:
		return nil, resp, ErrResponseEncoding
	}

	var doc map[string]any
	dec := json.NewDecoder(io.LimitReader(reader, 16<<20))
	if dec.Decode(&doc) != nil || doc == nil || dec.Decode(new(any)) != io.EOF {
		return nil, resp, ErrResponseInvalid
	}
	return doc, resp, nil
}

// ParsePage extracts video and channel records from a raw InnerTube JSON document.
func ParsePage(document map[string]any, key, tab string) Page {
	page := Page{
		Videos:   map[string]VideoRecord{},
		Channels: map[string]ChannelRecord{},
	}

	// Browse cards live under contents; watch recommendations live under secondaryResults.
	content := document["contents"]
	if ValidVideoID(key) {
		content = jsonNode(document, "contents", "twoColumnWatchNextResults", "secondaryResults")
		if content == nil {
			content = jsonNode(document, "contents", "singleColumnWatchNextResults", "pivot")
		}
	}

	walkJSON(content, func(renderer string, value any) {
		switch renderer {
		case "videoRenderer", "compactVideoRenderer", "gridVideoRenderer", "playlistVideoRenderer",
			"reelItemRenderer", "shortsLockupViewModel", "lockupViewModel":
			card := parseVideoCard(renderer, value, tab)
			if ValidVideoID(card.VideoID) {
				mergeVideo(page.Videos, card)
			}
		case "channelRenderer", "gridChannelRenderer":
			chID := textAt(value, "channelId")
			if ValidChannelID(chID) {
				ch := ChannelRecord{
					ChannelID:           chID,
					URL:                 "https://www.youtube.com/channel/" + chID,
					Name:                textAt(value, "title"),
					ThumbnailURL:        extractThumbnail(jsonNode(value, "thumbnail")),
					DescriptionSnippet:  textAt(value, "descriptionSnippet"),
					SubscriberCountText: textAt(value, "subscriberCountText"),
				}
				if path := textAt(value, "navigationEndpoint", "browseEndpoint", "canonicalBaseUrl"); strings.HasPrefix(path, "/@") {
					ch.Handle = path[1:]
				}
				mergeChannel(page.Channels, ch)
			}
		}
	})

	if tab != "" {
		channelID, _, _ := strings.Cut(key, "/")
		if metadata := jsonNode(document, "metadata", "channelMetadataRenderer"); metadata != nil {
			if observedID := textAt(metadata, "externalId"); observedID != "" && observedID != channelID {
				return Page{}
			}
			ch := ChannelRecord{
				ChannelID:    channelID,
				URL:          "https://www.youtube.com/channel/" + channelID,
				Name:         textAt(metadata, "title"),
				Description:  textAt(metadata, "description"),
				ThumbnailURL: extractThumbnail(jsonNode(metadata, "avatar")),
			}
			if vanity, err := url.Parse(textAt(metadata, "vanityChannelUrl")); err == nil && strings.HasPrefix(vanity.Path, "/@") {
				ch.Handle = vanity.Path[1:]
			}
			mergeChannel(page.Channels, ch)

			for id, v := range page.Videos {
				if v.ChannelID == "" {
					v.ChannelID = channelID
					if v.ChannelName == "" {
						v.ChannelName = ch.Name
					}
					if v.ChannelHandle == "" {
						v.ChannelHandle = ch.Handle
					}
					page.Videos[id] = v
				}
			}
		}
	}

	if ValidVideoID(key) {
		watch := VideoRecord{
			VideoID: key,
			URL:     "https://www.youtube.com/watch?v=" + key,
			Format:  "unverified",
		}
		var title, fullDescription string
		var descriptionObserved, unavailable bool

		status := textAt(document, "playabilityStatus", "status")
		unavailable = status != "" && status != "OK"

		walkJSON(document["contents"], func(renderer string, value any) {
			switch renderer {
			case "videoPrimaryInfoRenderer":
				title = textAt(value, "title")
				setViews(&watch, textAt(value, "viewCount", "videoViewCountRenderer", "viewCount"))
				watch.RelativeAge = firstNonEmpty(watch.RelativeAge, textAt(value, "relativeDateText"))
			case "videoSecondaryInfoRenderer":
				owner := jsonNode(value, "owner", "videoOwnerRenderer")
				applyByline(&watch, jsonNode(owner, "title"))
				applyChannelEndpoint(&watch, jsonNode(owner, "navigationEndpoint", "browseEndpoint"))
				if desc := jsonNode(value, "attributedDescription"); desc != nil || jsonNode(value, "description") != nil {
					fullDescription = firstNonEmpty(extractText(desc), textAt(value, "description"))
					descriptionObserved = true
				}
			case "playerErrorMessageRenderer":
				unavailable = true
			}
		})

		walkJSON(document["engagementPanels"], func(renderer string, value any) {
			if renderer == "expandableVideoDescriptionBodyRenderer" && jsonNode(value, "descriptionBodyText") != nil {
				fullDescription = textAt(value, "descriptionBodyText")
				descriptionObserved = true
			}
		})

		details := document["videoDetails"]
		if details == nil {
			details = jsonNode(document, "playerResponse", "videoDetails")
		}
		if textAt(details, "videoId") == key {
			for _, flag := range []string{"isLive", "isLiveContent", "isUpcoming"} {
				if jsonNode(details, flag) == true {
					watch.IsLive = true
				}
			}
			title = firstNonEmpty(textAt(details, "title"), title)
			watch.ChannelName = firstNonEmpty(watch.ChannelName, textAt(details, "author"))
			applyChannelEndpoint(&watch, map[string]any{"browseId": jsonNode(details, "channelId")})
			setViews(&watch, textAt(details, "viewCount"))
			watch.Duration = firstNonEmpty(watch.Duration, textAt(details, "lengthSeconds"))
			watch.ThumbnailURL = firstNonEmpty(watch.ThumbnailURL, extractThumbnail(jsonNode(details, "thumbnail")))
			if desc, ok := jsonNode(details, "shortDescription").(string); ok {
				fullDescription = desc
				descriptionObserved = true
			}
		}

		if current := textAt(document, "currentVideoEndpoint", "watchEndpoint", "videoId"); current != "" && current != key {
			return Page{}
		}

		page.Visited = title != "" && !unavailable
		if page.Visited {
			watch.Title = title
			if descriptionObserved {
				watch.Description = fullDescription
			}
			mergeVideo(page.Videos, watch)
		}
	} else {
		page.Visited = len(page.Videos)+len(page.Channels) > 0
	}

	// Ensure every channel referenced by a video also appears in page.Channels.
	for _, v := range page.Videos {
		if ValidChannelID(v.ChannelID) {
			mergeChannel(page.Channels, ChannelRecord{
				ChannelID: v.ChannelID,
				URL:       "https://www.youtube.com/channel/" + v.ChannelID,
				Name:      v.ChannelName,
				Handle:    v.ChannelHandle,
			})
		}
	}

	return page
}

func parseVideoCard(renderer string, value any, tab string) VideoRecord {
	card := VideoRecord{
		VideoID: textAt(value, "videoId"),
		Format:  "unverified",
	}

	if tab == "shorts" || strings.Contains(strings.ToLower(renderer), "short") || renderer == "reelItemRenderer" ||
		jsonNode(value, "navigationEndpoint", "reelWatchEndpoint") != nil {
		card.Format = "short"
	} else if tab == "videos" || renderer == "compactVideoRenderer" {
		card.Format = "long"
	}

	if renderer == "lockupViewModel" {
		if textAt(value, "contentType") != "LOCKUP_CONTENT_TYPE_VIDEO" {
			card.VideoID = ""
			return card
		}
		card.VideoID = textAt(value, "contentId")
	}

	if !ValidVideoID(card.VideoID) && card.Format == "short" {
		for _, cmd := range []any{jsonNode(value, "onTap"), jsonNode(value, "rendererContext", "commandContext", "onTap")} {
			walkJSON(cmd, func(key string, endpoint any) {
				if key == "reelWatchEndpoint" {
					card.VideoID = textAt(endpoint, "videoId")
				}
			})
			if ValidVideoID(card.VideoID) {
				break
			}
		}
	}

	if !ValidVideoID(card.VideoID) {
		return card
	}
	card.URL = "https://www.youtube.com/watch?v=" + card.VideoID

	meta := jsonNode(value, "metadata", "lockupMetadataViewModel")
	card.Title = firstNonEmpty(
		textAt(value, "title"),
		textAt(value, "headline"),
		textAt(meta, "title"),
		textAt(value, "overlayMetadata", "primaryText"),
	)
	card.ThumbnailURL = firstNonEmpty(
		extractThumbnail(jsonNode(value, "thumbnail")),
		extractThumbnail(jsonNode(value, "contentImage", "thumbnailViewModel", "image")),
	)
	card.RelativeAge = textAt(value, "publishedTimeText")
	card.Duration = textAt(value, "lengthText")
	card.DescriptionSnippet = textAt(value, "descriptionSnippet")
	for _, snippet := range jsonList(jsonNode(value, "detailedMetadataSnippets")) {
		if card.DescriptionSnippet == "" {
			card.DescriptionSnippet = textAt(snippet, "snippetText")
		}
	}

	setViews(&card, firstNonEmpty(
		textAt(value, "viewCountText"),
		textAt(value, "shortViewCountText"),
		textAt(value, "overlayMetadata", "secondaryText"),
		textAt(value, "viewCount"),
	))

	for _, field := range []string{"shortBylineText", "longBylineText", "ownerText"} {
		if byline := jsonNode(value, field); byline != nil {
			applyByline(&card, byline)
			break
		}
	}

	setChannel := func(key string, child any) {
		if key == "browseEndpoint" {
			applyChannelEndpoint(&card, child)
		}
	}
	walkJSON(jsonNode(value, "channelThumbnailSupportedRenderers"), setChannel)
	walkJSON(jsonNode(meta, "avatar"), setChannel)
	walkJSON(jsonNode(meta, "image"), setChannel)

	metaRows := jsonList(jsonNode(meta, "metadata", "contentMetadataViewModel", "metadataRows"))
	for i, row := range metaRows {
		parts := jsonList(jsonNode(row, "metadataParts"))
		rowStartsWithViews := len(parts) > 0 && ((tab != "" && len(metaRows) == 1) || isViewsPart(parts[0]))
		isBylineRow := i == 0 && !rowStartsWithViews
		for j, part := range parts {
			label := textAt(part, "text")
			if isBylineRow && j == 0 {
				applyByline(&card, jsonNode(part, "text"))
			} else if card.ViewCountText == "" && j == 0 && (viewNumberRe.MatchString(label) || zeroViewsRe.MatchString(label)) {
				setViews(&card, label)
			} else if j == 1 && card.RelativeAge == "" {
				card.RelativeAge = label
			}
		}
	}

	if renderer == "lockupViewModel" && card.ChannelID == "" {
		walkJSON(jsonNode(value, "rendererContext"), setChannel)
	}

	var badges []string
	walkJSON(value, func(key string, child any) {
		switch key {
		case "metadataBadgeRenderer":
			if label := textAt(child, "label"); label != "" {
				badges = append(badges, label)
			}
			style := textAt(child, "style")
			if strings.Contains(style, "VERIFIED") {
				card.ChannelVerified = true
			}
			if strings.Contains(style, "LIVE") {
				card.IsLive = true
			}
		case "thumbnailOverlayTimeStatusRenderer", "thumbnailBadgeViewModel":
			label := textAt(child, "text")
			if textAt(child, "style") == "LIVE" {
				card.IsLive = true
			}
			if textAt(child, "style") == "SHORTS" {
				card.Format = "short"
			} else if strings.Contains(label, ":") && card.Duration == "" {
				card.Duration = label
			}
		}
	})
	if len(badges) > 0 {
		card.Badges = badges
	}
	if card.Duration != "" && card.Format == "unverified" {
		card.Format = "long"
	}

	return card
}

func mergeVideo(dst map[string]VideoRecord, incoming VideoRecord) {
	prev, exists := dst[incoming.VideoID]
	if !exists {
		dst[incoming.VideoID] = incoming
		return
	}
	merged := incoming
	merged.URL = firstNonEmpty(merged.URL, prev.URL)
	merged.Title = firstNonEmpty(merged.Title, prev.Title)
	if merged.Views == nil {
		merged.Views = prev.Views
	}
	merged.ViewCountText = firstNonEmpty(merged.ViewCountText, prev.ViewCountText)
	merged.RelativeAge = firstNonEmpty(merged.RelativeAge, prev.RelativeAge)
	merged.Duration = firstNonEmpty(merged.Duration, prev.Duration)
	merged.ChannelID = firstNonEmpty(merged.ChannelID, prev.ChannelID)
	merged.ChannelName = firstNonEmpty(merged.ChannelName, prev.ChannelName)
	merged.ChannelHandle = firstNonEmpty(merged.ChannelHandle, prev.ChannelHandle)
	merged.ChannelVerified = merged.ChannelVerified || prev.ChannelVerified
	merged.IsLive = merged.IsLive || prev.IsLive
	merged.ThumbnailURL = firstNonEmpty(merged.ThumbnailURL, prev.ThumbnailURL)
	merged.Description = firstNonEmpty(merged.Description, prev.Description)
	merged.DescriptionSnippet = firstNonEmpty(merged.DescriptionSnippet, prev.DescriptionSnippet)
	if len(merged.Badges) == 0 {
		merged.Badges = prev.Badges
	}
	if prev.DiscoveredFrom != "" {
		merged.DiscoveredFrom = prev.DiscoveredFrom
		merged.Depth = prev.Depth
	}
	merged.FetchedAt = firstNonEmpty(merged.FetchedAt, prev.FetchedAt)
	if merged.Format == "unverified" || prev.Format == "short" {
		merged.Format = prev.Format
	}
	dst[incoming.VideoID] = merged
}

func mergeChannel(dst map[string]ChannelRecord, incoming ChannelRecord) {
	prev, exists := dst[incoming.ChannelID]
	if !exists {
		dst[incoming.ChannelID] = incoming
		return
	}
	merged := incoming
	merged.URL = firstNonEmpty(merged.URL, prev.URL)
	merged.Name = firstNonEmpty(merged.Name, prev.Name)
	merged.Handle = firstNonEmpty(merged.Handle, prev.Handle)
	merged.SubscriberCountText = firstNonEmpty(merged.SubscriberCountText, prev.SubscriberCountText)
	merged.Description = firstNonEmpty(merged.Description, prev.Description)
	merged.DescriptionSnippet = firstNonEmpty(merged.DescriptionSnippet, prev.DescriptionSnippet)
	merged.ThumbnailURL = firstNonEmpty(merged.ThumbnailURL, prev.ThumbnailURL)
	if prev.DiscoveredFrom != "" {
		merged.DiscoveredFrom = prev.DiscoveredFrom
	}
	merged.FetchedAt = firstNonEmpty(merged.FetchedAt, prev.FetchedAt)
	dst[incoming.ChannelID] = merged
}

func jsonNode(value any, path ...string) any {
	for _, key := range path {
		obj, _ := value.(map[string]any)
		value = obj[key]
	}
	return value
}

func jsonList(value any) []any {
	items, _ := value.([]any)
	return items
}

func walkJSON(value any, visit func(string, any)) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			visit(key, child)
			walkJSON(child, visit)
		}
	case []any:
		for _, child := range v {
			walkJSON(child, visit)
		}
	}
}

func extractText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	if content, ok := jsonNode(value, "content").(string); ok {
		return content
	}
	if simple, ok := jsonNode(value, "simpleText").(string); ok {
		return simple
	}
	obj, _ := value.(map[string]any)
	runs, _ := obj["runs"].([]any)
	var b strings.Builder
	for _, item := range runs {
		run, _ := item.(map[string]any)
		if piece, ok := run["text"].(string); ok {
			b.WriteString(piece)
		}
	}
	return b.String()
}

func textAt(value any, path ...string) string {
	return extractText(jsonNode(value, path...))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func safeThumbnailURL(raw string) string {
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" &&
		(u.Host == "i.ytimg.com" || u.Host == "yt3.ggpht.com" || u.Host == "yt3.googleusercontent.com") {
		return u.String()
	}
	return ""
}

func extractThumbnail(value any) string {
	for _, field := range []string{"thumbnails", "sources"} {
		for _, img := range jsonList(jsonNode(value, field)) {
			if link := safeThumbnailURL(textAt(img, "url")); link != "" {
				return link
			}
		}
	}
	return ""
}

func isViewsPart(part any) bool {
	label := textAt(part, "text")
	if zeroViewsRe.MatchString(label) {
		return true
	}
	if viewNumberRe.MatchString(label) && viewHintRe.MatchString(label) {
		return true
	}
	if a11y := textAt(part, "accessibilityLabel"); viewHintRe.MatchString(a11y) {
		return true
	}
	return textAt(part, "leadingIcon", "name") == "PLAY_ARROW_OUTLINED"
}

func setViews(card *VideoRecord, raw string) {
	if raw == "" {
		return
	}
	if card.ViewCountText == "" {
		card.ViewCountText = raw
	}
	if zeroViewsRe.MatchString(raw) {
		z := int64(0)
		card.Views = &z
		return
	}
	match := viewNumberRe.FindStringSubmatch(raw)
	if len(match) == 0 {
		return
	}
	scale := 1.0
	switch strings.ToLower(strings.TrimSuffix(match[2], ".")) {
	case "k", "tsd":
		scale = 1e3
	case "m", "mio":
		scale = 1e6
	case "b":
		scale = 1e9
	}
	number := strings.NewReplacer(" ", "", "\u00a0", "", "\u202f", "").Replace(match[1])
	if scale == 1 {
		number = strings.NewReplacer(".", "", ",", "").Replace(number)
	} else {
		number = strings.ReplaceAll(number, ",", ".")
	}
	if count, err := strconv.ParseFloat(number, 64); err == nil && count*scale < 1e15 {
		v := int64(count * scale)
		card.Views = &v
	}
}

func applyByline(card *VideoRecord, text any) {
	if name := extractText(text); name != "" && card.ChannelName == "" {
		card.ChannelName = name
	}
	walkJSON(text, func(key string, value any) {
		if key == "browseEndpoint" {
			applyChannelEndpoint(card, value)
		}
	})
}

func applyChannelEndpoint(card *VideoRecord, endpoint any) {
	if id := textAt(endpoint, "browseId"); ValidChannelID(id) && card.ChannelID == "" {
		card.ChannelID = id
	}
	if path := textAt(endpoint, "canonicalBaseUrl"); strings.HasPrefix(path, "/@") && card.ChannelHandle == "" {
		card.ChannelHandle = strings.TrimPrefix(path, "/")
	}
}
