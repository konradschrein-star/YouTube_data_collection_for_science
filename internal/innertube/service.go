package innertube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"yt-engine/internal/proxy"
)

var (
	hashtagLeadRe  = regexp.MustCompile(`^[#\s]+`)
	hashtagStripRe = regexp.MustCompile(`[\s/?&#]+`)
)

type Service struct {
	Client *Client

	// In-memory LRU-like map for fast ref -> (channel_id, handle) resolution within process lifetime
	idCacheMu sync.RWMutex
	idCache   map[string]resolvedIDEntry
}

type resolvedIDEntry struct {
	ChannelID string
	Handle    string
	ExpiresAt time.Time
}

func NewService(pool *proxy.Pool) *Service {
	return &Service{
		Client:  NewClient(pool),
		idCache: make(map[string]resolvedIDEntry, 2048),
	}
}

func (s *Service) cacheChannelID(key, cid, handle string) {
	if key == "" || cid == "" {
		return
	}
	s.idCacheMu.Lock()
	if len(s.idCache) > 20000 {
		s.idCache = make(map[string]resolvedIDEntry, 2048)
	}
	s.idCache[key] = resolvedIDEntry{
		ChannelID: cid,
		Handle:    handle,
		ExpiresAt: time.Now().Add(12 * time.Hour),
	}
	s.idCacheMu.Unlock()
}

func (s *Service) lookupChannelID(key string) (string, string, bool) {
	s.idCacheMu.RLock()
	ent, ok := s.idCache[key]
	s.idCacheMu.RUnlock()
	if !ok || time.Now().After(ent.ExpiresAt) {
		return "", "", false
	}
	return ent.ChannelID, ent.Handle, true
}

// ---------------------------------------------------------------------------
// 1. Search
// ---------------------------------------------------------------------------

type SearchInput struct {
	Query    string `json:"query"`
	Type     string `json:"type"`
	Duration string `json:"duration"`
	Upload   string `json:"upload"`
	Sort     string `json:"sort"`
	Limit    int    `json:"limit"`
}

func (s *Service) Search(ctx context.Context, in SearchInput) (map[string]any, error) {
	q := strings.TrimSpace(in.Query)
	if q == "" {
		return nil, NewServiceError("bad_input", "Search query must not be empty.", false)
	}
	searchType := strings.TrimSpace(in.Type)
	if searchType == "" {
		searchType = "video"
	}
	sortMode := strings.TrimSpace(in.Sort)
	if sortMode == "" {
		sortMode = "relevance"
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	var allowedKinds map[string]struct{}
	if searchType != "all" {
		allowedKinds = map[string]struct{}{searchType: {}}
	}
	params := EncodeSearchParams(searchType, in.Duration, in.Upload, sortMode)

	payload := map[string]any{"query": q}
	if params != "" {
		payload["params"] = params
	}
	data, _, err := s.Client.PostInnerTube(ctx, "search", payload, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     12 * time.Second,
	})
	if err != nil {
		return nil, err
	}

	items := make([]map[string]any, 0, limit)
	seen := make(map[string]struct{}, limit)
	current := data
	for page := 0; page < 4 && len(items) < limit; page++ {
		batch := CollectItemsFromTree(current, allowedKinds)
		for _, it := range batch {
			k := asString(it["kind"]) + ":" + asString(it["id"])
			if _, dup := seen[k]; !dup {
				seen[k] = struct{}{}
				items = append(items, it)
				if len(items) >= limit {
					break
				}
			}
		}
		if len(items) >= limit {
			break
		}
		tokens := ExtractContinuationTokens(current)
		if len(tokens) == 0 {
			break
		}
		nextPage, _, perr := s.Client.PostInnerTube(ctx, "search", map[string]any{"continuation": tokens[len(tokens)-1]}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     12 * time.Second,
		})
		if perr != nil {
			break
		}
		current = nextPage
	}

	if len(items) > limit {
		items = items[:limit]
	}
	vCount := 0
	for _, it := range items {
		if asString(it["kind"]) == "video" {
			vCount++
		}
	}
	if vCount > 0 {
		s.Client.Pool.RecordVideosExtracted(vCount)
	}

	return map[string]any{
		"ok":       true,
		"query":    q,
		"type":     searchType,
		"duration": strPtrOrNil(in.Duration),
		"upload":   strPtrOrNil(in.Upload),
		"sort":     sortMode,
		"count":    len(items),
		"items":    items,
		"cached":   false,
	}, nil
}

// ---------------------------------------------------------------------------
// 2. Suggest
// ---------------------------------------------------------------------------

func (s *Service) Suggest(ctx context.Context, query, language, country string) (map[string]any, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, NewServiceError("bad_input", "Query must not be empty.", false)
	}
	if language == "" {
		language = "en"
	}
	if country == "" {
		country = "US"
	}
	u, _ := url.Parse(s.Client.SuggestURL)
	qs := u.Query()
	qs.Set("client", "youtube")
	qs.Set("ds", "yt")
	qs.Set("hl", language)
	qs.Set("gl", country)
	qs.Set("q", q)
	u.RawQuery = qs.Encode()

	resp, _, err := s.Client.HTTPRequest(ctx, http.MethodGet, u.String(), nil, nil, proxy.TierGeneral, "", 3, 10*time.Second)
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(string(resp.Body))
	jsonText := raw
	if !strings.HasPrefix(raw, "[") {
		start := strings.IndexByte(raw, '(')
		end := strings.LastIndexByte(raw, ')')
		if start == -1 || end == -1 || end <= start {
			return nil, NewServiceError("upstream_busy", "Unrecognized suggest payload", true)
		}
		jsonText = raw[start+1 : end]
	}
	var parsed []any
	if jerr := json.Unmarshal([]byte(jsonText), &parsed); jerr != nil {
		return nil, NewServiceError("upstream_busy", "Failed to parse YouTube suggestions", true)
	}
	suggestions := make([]string, 0, 12)
	if len(parsed) >= 2 {
		for _, entry := range asSlice(parsed[1]) {
			if str, ok := entry.(string); ok && strings.TrimSpace(str) != "" {
				suggestions = append(suggestions, strings.TrimSpace(str))
			} else if arr := asSlice(entry); len(arr) > 0 {
				if str, ok := arr[0].(string); ok && strings.TrimSpace(str) != "" {
					suggestions = append(suggestions, strings.TrimSpace(str))
				}
			}
		}
	}
	return map[string]any{
		"ok":          true,
		"query":       q,
		"language":    language,
		"country":     country,
		"count":       len(suggestions),
		"suggestions": suggestions,
		"cached":      false,
	}, nil
}

// ---------------------------------------------------------------------------
// 3. Hashtag
// ---------------------------------------------------------------------------

func (s *Service) Hashtag(ctx context.Context, tag string, limit int) (map[string]any, error) {
	clean := hashtagLeadRe.ReplaceAllString(strings.TrimSpace(tag), "")
	clean = hashtagStripRe.ReplaceAllString(clean, "")
	if clean == "" {
		return nil, NewServiceError("bad_input", "Hashtag must not be empty.", false)
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}

	hashtagURL := YouTubeOrigin + "/hashtag/" + clean
	resolved, _, err := s.Client.PostInnerTube(ctx, "navigation/resolve_url", map[string]any{"url": hashtagURL}, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     12 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	be := asMap(asMap(resolved["endpoint"])["browseEndpoint"])
	browseID := asString(be["browseId"])
	if browseID == "" {
		browseID = "FEhashtag"
	}
	payload := map[string]any{"browseId": browseID}
	if bp := asString(be["params"]); bp != "" {
		payload["params"] = bp
	}

	current, _, err := s.Client.PostInnerTube(ctx, "browse", payload, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     15 * time.Second,
	})
	if err != nil {
		return nil, err
	}

	items := make([]map[string]any, 0, limit)
	seen := make(map[string]struct{}, limit)
	allowed := map[string]struct{}{"video": {}}
	for page := 0; page < 5 && len(items) < limit; page++ {
		for _, it := range CollectItemsFromTree(current, allowed) {
			id := asString(it["id"])
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				items = append(items, it)
				if len(items) >= limit {
					break
				}
			}
		}
		if len(items) >= limit {
			break
		}
		tokens := ExtractContinuationTokens(current)
		if len(tokens) == 0 {
			break
		}
		nextPage, _, perr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": tokens[len(tokens)-1]}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     15 * time.Second,
		})
		if perr != nil {
			break
		}
		current = nextPage
	}

	if len(items) > limit {
		items = items[:limit]
	}
	s.Client.Pool.RecordVideosExtracted(len(items))

	return map[string]any{
		"ok":          true,
		"tag":         clean,
		"hashtag_url": hashtagURL,
		"count":       len(items),
		"items":       items,
		"cached":      false,
	}, nil
}

// ---------------------------------------------------------------------------
// 4. Resolve Reference
// ---------------------------------------------------------------------------

func (s *Service) Resolve(ctx context.Context, ref string, fetchMetadata bool) (map[string]any, error) {
	rawRef := strings.TrimSpace(ref)
	if rawRef == "" {
		return nil, NewServiceError("bad_input", "Reference must not be empty.", false)
	}

	videoID := ExtractVideoID(rawRef)
	playlistID := ExtractPlaylistID(rawRef)
	channelID, handle, chResolveURL := ExtractChannelHint(rawRef)

	kind := "channel"
	var title string
	var channelURL string

	if videoID != "" {
		kind = "video"
		pdata, _, err := s.Client.PostInnerTube(ctx, "player", map[string]any{"videoId": videoID}, PostOptions{
			ClientContext: WebClientContext,
			Tier:          proxy.TierGeneral,
			MaxAttempts:   3,
			Timeout:       12 * time.Second,
		})
		if err != nil {
			var se *ServiceError
			if errors.As(err, &se) && se.ErrorClass == "not_found" {
				return nil, err
			}
		} else {
			vdet := asMap(pdata["videoDetails"])
			mf := asMap(asMap(pdata["microformat"])["playerMicroformatRenderer"])
			if asString(vdet["videoId"]) == "" {
				ps := asMap(pdata["playabilityStatus"])
				st := strings.ToUpper(asString(ps["status"]))
				if st == "ERROR" || st == "UNPLAYABLE" {
					if IsRealVideoNotFound(st, asString(ps["reason"])) {
						return nil, NewServiceError("not_found", fmt.Sprintf("Video %s not found or unavailable.", videoID), false)
					}
				}
			}
			channelID = asString(vdet["channelId"])
			if channelID == "" {
				channelID = asString(mf["externalChannelId"])
			}
			title = asString(vdet["title"])
			if title == "" {
				title = ExtractText(mf["title"])
			}
			ownerURL := asString(mf["ownerProfileUrl"])
			if idx := strings.Index(ownerURL, "/@"); idx != -1 {
				handle = "@" + strings.Trim(ownerURL[idx+2:], "/")
			}
			if handle != "" {
				channelURL = YouTubeOrigin + "/" + handle
			} else if channelID != "" {
				channelURL = YouTubeOrigin + "/channel/" + channelID
			}
		}
	} else if playlistID != "" && channelID == "" && handle == "" {
		kind = "playlist"
		if bdata, _, err := s.Client.PostInnerTube(ctx, "browse", map[string]any{"browseId": "VL" + playlistID}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     12 * time.Second,
		}); err == nil {
			title = asString(asMap(asMap(bdata["metadata"])["playlistMetadataRenderer"])["title"])
		}
	} else {
		kind = "channel"
		if channelID == "" {
			targetURL := chResolveURL
			if targetURL == "" {
				if strings.HasPrefix(rawRef, "@") {
					targetURL = YouTubeOrigin + "/" + rawRef
				} else {
					targetURL = YouTubeOrigin + "/@" + rawRef
				}
			}
			resolved, _, err := s.Client.PostInnerTube(ctx, "navigation/resolve_url", map[string]any{"url": targetURL}, PostOptions{
				Tier:        proxy.TierGeneral,
				MaxAttempts: 3,
				Timeout:     12 * time.Second,
			})
			if err != nil {
				return nil, err
			}
			be := asMap(asMap(resolved["endpoint"])["browseEndpoint"])
			bid := asString(be["browseId"])
			if channelIDRegex.MatchString(bid) {
				channelID = bid
				cbase := asString(be["canonicalBaseUrl"])
				if strings.HasPrefix(cbase, "/@") {
					handle = cbase[1:]
				}
			} else {
				return nil, NewServiceError("not_found", "Could not resolve YouTube reference: "+rawRef, false)
			}
		}
		if fetchMetadata && channelID != "" && (handle == "" || title == "") {
			if bdata, _, err := s.Client.PostInnerTube(ctx, "browse", map[string]any{"browseId": channelID}, PostOptions{
				Tier:        proxy.TierGeneral,
				MaxAttempts: 2,
				Timeout:     12 * time.Second,
			}); err == nil {
				cm := asMap(asMap(bdata["metadata"])["channelMetadataRenderer"])
				if t := asString(cm["title"]); t != "" {
					title = t
				}
				vanity := asString(cm["vanityChannelUrl"])
				if idx := strings.Index(vanity, "/@"); idx != -1 && handle == "" {
					handle = "@" + strings.Trim(vanity[idx+2:], "/")
				}
			}
		}
		if handle != "" {
			channelURL = YouTubeOrigin + "/" + handle
		} else if channelID != "" {
			channelURL = YouTubeOrigin + "/channel/" + channelID
		}
		if channelID != "" {
			s.cacheChannelID(strings.ToLower(rawRef), channelID, handle)
		}
	}

	return map[string]any{
		"ok":          true,
		"ref":         rawRef,
		"kind":        kind,
		"channel_id":  strPtrOrNil(channelID),
		"handle":      strPtrOrNil(handle),
		"channel_url": strPtrOrNil(channelURL),
		"video_id":    strPtrOrNil(videoID),
		"playlist_id": strPtrOrNil(playlistID),
		"title":       strPtrOrNil(title),
		"cached":      false,
	}, nil
}

func (s *Service) EnsureChannelID(ctx context.Context, ref string) (string, string, error) {
	cid, handle, _ := ExtractChannelHint(ref)
	if cid != "" {
		return cid, handle, nil
	}
	key := strings.ToLower(strings.TrimSpace(ref))
	if cachedCID, cachedHandle, ok := s.lookupChannelID(key); ok {
		return cachedCID, cachedHandle, nil
	}
	res, err := s.Resolve(ctx, ref, false)
	if err != nil {
		return "", "", err
	}
	cid = asString(res["channel_id"])
	if p, ok := res["channel_id"].(*string); ok && p != nil {
		cid = *p
	}
	if p, ok := res["handle"].(*string); ok && p != nil {
		handle = *p
	}
	if cid == "" {
		return "", "", NewServiceError("not_found", "Could not resolve channel for reference: "+ref, false)
	}
	s.cacheChannelID(key, cid, handle)
	return cid, handle, nil
}

// ---------------------------------------------------------------------------
// 5. Channel Details (+ Single-RTT Crawl Helper)
// ---------------------------------------------------------------------------

func parseChannelHeaderMeta(bdata map[string]any, channelID, resolvedHandle string) (
	title, description, handle string,
	avatarURL, bannerURL *string,
	subscribersText, videoCountText string,
	aboutTokens []string,
) {
	cm := asMap(asMap(bdata["metadata"])["channelMetadataRenderer"])
	title = asString(cm["title"])
	description = asString(cm["description"])
	avatarURL = BestThumbnailURL(cm["avatar"], "")
	vanity := asString(cm["vanityChannelUrl"])
	handle = resolvedHandle
	if handle == "" {
		if idx := strings.Index(vanity, "/@"); idx != -1 {
			handle = "@" + strings.Trim(vanity[idx+2:], "/")
		}
	}

	header := asMap(bdata["header"])
	phvm := asMap(asMap(asMap(header["pageHeaderRenderer"])["content"])["pageHeaderViewModel"])
	bannerObj := asMap(asMap(phvm["banner"])["imageBannerViewModel"])["image"]
	if bannerObj == nil {
		bannerObj = asMap(header["c4TabbedHeaderRenderer"])["banner"]
	}
	bannerURL = BestThumbnailURL(bannerObj, "")
	if avatarURL == nil {
		avatarURL = BestThumbnailURL(
			asMap(asMap(asMap(asMap(asMap(phvm["image"])["decoratedAvatarViewModel"])["avatar"])["avatarViewModel"])["image"]),
			"",
		)
	}

	rows := asSlice(asMap(asMap(phvm["metadata"])["contentMetadataViewModel"])["metadataRows"])
	for _, r := range rows {
		for _, p := range asSlice(asMap(r)["metadataParts"]) {
			t := ExtractText(asMap(p)["text"])
			if t == "" {
				continue
			}
			low := strings.ToLower(t)
			if strings.HasPrefix(t, "@") && handle == "" {
				handle = t
			} else if strings.Contains(low, "subscriber") {
				subscribersText = t
			} else if strings.Contains(low, "video") {
				videoCountText = t
			}
		}
	}

	var contCmds []any
	FindAllByKey(header, "continuationCommand", &contCmds)
	for i, cmd := range contCmds {
		if i >= 3 {
			break
		}
		if tok := asString(asMap(cmd)["token"]); tok != "" {
			aboutTokens = append(aboutTokens, tok)
		}
	}
	return
}

func (s *Service) Channel(ctx context.Context, ref string) (map[string]any, error) {
	channelID, resolvedHandle, err := s.EnsureChannelID(ctx, ref)
	if err != nil {
		return nil, err
	}

	bdata, _, err := s.Client.PostInnerTube(ctx, "browse", map[string]any{"browseId": channelID}, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     15 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	cm := asMap(asMap(bdata["metadata"])["channelMetadataRenderer"])
	if len(cm) == 0 && bdata["alerts"] != nil {
		return nil, NewServiceError("not_found", fmt.Sprintf("Channel %s not found.", channelID), false)
	}

	title, description, handle, avatarURL, bannerURL, subscribersText, videoCountText, aboutTokens :=
		parseChannelHeaderMeta(bdata, channelID, resolvedHandle)

	var viewCountText, country, joinedDate string
	externalLinks := make([]map[string]string, 0)

	for _, tok := range aboutTokens {
		adata, _, aerr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": tok}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     12 * time.Second,
		})
		if aerr != nil {
			continue
		}
		var aboutVMs []any
		FindAllByKey(adata, "aboutChannelViewModel", &aboutVMs)
		if len(aboutVMs) > 0 {
			if ab := asMap(aboutVMs[0]); ab != nil {
				if d := asString(ab["description"]); d != "" {
					description = d
				}
				if v := asString(ab["subscriberCountText"]); v != "" {
					subscribersText = v
				}
				if v := asString(ab["videoCountText"]); v != "" {
					videoCountText = v
				}
				if v := asString(ab["viewCountText"]); v != "" {
					viewCountText = v
				}
				if v := asString(ab["country"]); v != "" {
					country = v
				}
				if jr := ExtractText(ab["joinedDateText"]); jr != "" {
					joinedDate = strings.TrimSpace(joinedPrefixRe.ReplaceAllString(jr, ""))
				}
				externalLinks = ParseExternalLinksFromAbout(ab)
				break
			}
		}
	}

	monetization := ExtractMonetizationSignals(description, externalLinks)
	chURL := YouTubeOrigin + "/channel/" + channelID
	if handle != "" {
		chURL = YouTubeOrigin + "/" + handle
	}

	return map[string]any{
		"ok":                   true,
		"channel_id":           channelID,
		"title":                title,
		"handle":               strPtrOrNil(handle),
		"description":          description,
		"subscribers":          ParseAbbreviatedNumber(subscribersText),
		"subscribers_text":     strPtrOrNil(subscribersText),
		"video_count":          ParseAbbreviatedNumber(videoCountText),
		"view_count":           ParseAbbreviatedNumber(viewCountText),
		"avatar_url":           avatarURL,
		"banner_url":           bannerURL,
		"country":              strPtrOrNil(country),
		"joined_date":          strPtrOrNil(joinedDate),
		"external_links":       externalLinks,
		"monetization_signals": monetization,
		"channel_url":          chURL,
		"cached":               false,
	}, nil
}

// ChannelCrawlResult holds channel metadata + recent videos fetched in 1 single RTT (plus optional About continuation).
type ChannelCrawlResult struct {
	ChannelID           string
	Title               string
	Handle              string
	Description         string
	Subscribers         int64
	TotalViews          int64
	VideoCount          int64
	Country             string
	AvatarURL           string
	MonetizationSignals map[string]any
	Videos              []map[string]any
}

// FetchChannelAndVideosSingleRTT fetches channel header metadata + up to limit latest videos in ONE InnerTube browse call!
func (s *Service) FetchChannelAndVideosSingleRTT(ctx context.Context, channelID string, limit int, fetchAbout bool) (*ChannelCrawlResult, error) {
	if limit <= 0 {
		limit = 30
	}
	bdata, err := s.browseChannelTabSingleRTT(ctx, channelID, "videos")
	if err != nil {
		return nil, err
	}
	if bdata == nil {
		// Fallback to channel root browse if Videos tab absent (e.g. Shorts-only channel!)
		bdata, err = s.browseChannelTabSingleRTT(ctx, channelID, "shorts")
		if err != nil {
			return nil, err
		}
		if bdata == nil {
			return nil, NewServiceError("not_found", "channel has no videos or shorts tab", false)
		}
	}

	cm := asMap(asMap(bdata["metadata"])["channelMetadataRenderer"])
	if len(cm) == 0 && bdata["alerts"] != nil {
		return nil, NewServiceError("not_found", fmt.Sprintf("Channel %s not found.", channelID), false)
	}

	title, description, handle, avatarURL, _, subscribersText, videoCountText, aboutTokens :=
		parseChannelHeaderMeta(bdata, channelID, "")

	var viewCountText, country string
	externalLinks := make([]map[string]string, 0)

	if fetchAbout && len(aboutTokens) > 0 {
		for _, tok := range aboutTokens[:1] {
			adata, _, aerr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": tok}, PostOptions{
				Tier:        proxy.TierGeneral,
				MaxAttempts: 2,
				Timeout:     10 * time.Second,
			})
			if aerr != nil {
				continue
			}
			var aboutVMs []any
			FindAllByKey(adata, "aboutChannelViewModel", &aboutVMs)
			if len(aboutVMs) > 0 {
				if ab := asMap(aboutVMs[0]); ab != nil {
					if d := asString(ab["description"]); d != "" {
						description = d
					}
					if v := asString(ab["subscriberCountText"]); v != "" {
						subscribersText = v
					}
					if v := asString(ab["videoCountText"]); v != "" {
						videoCountText = v
					}
					if v := asString(ab["viewCountText"]); v != "" {
						viewCountText = v
					}
					if v := asString(ab["country"]); v != "" {
						country = v
					}
					externalLinks = ParseExternalLinksFromAbout(ab)
					break
				}
			}
		}
	}

	var targetTree any = bdata
	tabs := asSlice(asMap(asMap(bdata["contents"])["twoColumnBrowseResultsRenderer"])["tabs"])
	for _, t := range tabs {
		tr := asMap(asMap(t)["tabRenderer"])
		if tr != nil && asBool(tr["selected"]) && tr["content"] != nil {
			targetTree = tr["content"]
			break
		}
	}

	allowed := map[string]struct{}{"video": {}}
	items := CollectItemsFromTree(targetTree, allowed)
	if limit > 30 && len(items) > 0 && len(items) < limit {
		seen := make(map[string]struct{}, len(items)+32)
		for _, it := range items {
			seen[asString(it["id"])] = struct{}{}
		}
		curTree := targetTree
		for extraPage := 0; extraPage < 2 && len(items) < limit; extraPage++ {
			toks := ExtractContinuationTokens(curTree)
			if len(toks) == 0 {
				break
			}
			nextPage, _, perr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": toks[len(toks)-1]}, PostOptions{
				Tier:        proxy.TierGeneral,
				MaxAttempts: 2,
				Timeout:     12 * time.Second,
			})
			if perr != nil {
				break
			}
			var nextTree any = nextPage
			if actions, ok := nextPage["onResponseReceivedActions"]; ok {
				nextTree = actions
			}
			added := 0
			for _, it := range CollectItemsFromTree(nextTree, allowed) {
				id := asString(it["id"])
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					items = append(items, it)
					added++
					if len(items) >= limit {
						break
					}
				}
			}
			if added == 0 {
				break
			}
			curTree = nextTree
		}
	}
	if len(items) > limit {
		items = items[:limit]
	}
	s.Client.Pool.RecordVideosExtracted(len(items))

	var subs, totalViews, vcount int64
	if p := ParseAbbreviatedNumber(subscribersText); p != nil {
		subs = *p
	}
	if p := ParseAbbreviatedNumber(viewCountText); p != nil {
		totalViews = *p
	}
	if p := ParseAbbreviatedNumber(videoCountText); p != nil {
		vcount = *p
	}
	av := ""
	if avatarURL != nil {
		av = *avatarURL
	}
	if title == "" {
		title = channelID
	}

	return &ChannelCrawlResult{
		ChannelID:           channelID,
		Title:               title,
		Handle:              handle,
		Description:         description,
		Subscribers:         subs,
		TotalViews:          totalViews,
		VideoCount:          vcount,
		Country:             country,
		AvatarURL:           av,
		MonetizationSignals: ExtractMonetizationSignals(description, externalLinks),
		Videos:              items,
	}, nil
}

// ---------------------------------------------------------------------------
// 6. Channel Videos / Tabs
// ---------------------------------------------------------------------------

func (s *Service) browseChannelTabSingleRTT(ctx context.Context, channelID, targetTab string) (map[string]any, error) {
	fallbackParams := TabParamsFallback[targetTab]
	payload := map[string]any{"browseId": channelID}
	if fallbackParams != "" {
		payload["params"] = fallbackParams
	}
	data, _, err := s.Client.PostInnerTube(ctx, "browse", payload, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     15 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	matched, discovered, _ := InspectBrowseTabs(data, targetTab)
	if matched {
		return data, nil
	}
	if discovered != "" && discovered != fallbackParams {
		retryData, _, rerr := s.Client.PostInnerTube(ctx, "browse", map[string]any{
			"browseId": channelID,
			"params":   discovered,
		}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 3,
			Timeout:     15 * time.Second,
		})
		if rerr != nil {
			return nil, rerr
		}
		return retryData, nil
	}
	tabs := asSlice(asMap(asMap(data["contents"])["twoColumnBrowseResultsRenderer"])["tabs"])
	if len(tabs) > 0 {
		// Selected tab did not match targetTab and targetTab does not exist on channel -> no Home-tab leak!
		return nil, nil
	}
	return data, nil
}

func (s *Service) ChannelVideos(ctx context.Context, ref, tab, sortMode string, limit int) (map[string]any, error) {
	channelID, handle, err := s.EnsureChannelID(ctx, ref)
	if err != nil {
		return nil, err
	}
	if tab == "" {
		tab = "videos"
	}
	if sortMode == "" {
		sortMode = "newest"
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 1000 {
		limit = 1000
	}

	data, err := s.browseChannelTabSingleRTT(ctx, channelID, tab)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return map[string]any{
			"ok":         true,
			"channel_id": channelID,
			"handle":     strPtrOrNil(handle),
			"tab":        tab,
			"sort":       sortMode,
			"count":      0,
			"items":      []map[string]any{},
			"cached":     false,
		}, nil
	}

	if sortMode == "popular" || sortMode == "oldest" {
		if sortTok := FindSortContinuation(data, sortMode); sortTok != "" {
			if sorted, _, serr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": sortTok}, PostOptions{
				Tier:        proxy.TierGeneral,
				MaxAttempts: 3,
				Timeout:     15 * time.Second,
			}); serr == nil {
				data = sorted
			}
		}
	}

	allowed := map[string]struct{}{"video": {}}
	if tab == "playlists" {
		allowed = map[string]struct{}{"playlist": {}}
	}

	items := make([]map[string]any, 0, limit)
	seen := make(map[string]struct{}, limit)
	current := data
	maxPages := int(math.Ceil(float64(limit)/25.0)) + 2
	if maxPages < 2 {
		maxPages = 2
	}
	if maxPages > 35 {
		maxPages = 35
	}

	for page := 0; page < maxPages && len(items) < limit; page++ {
		var targetTree any = current
		if actions, ok := current["onResponseReceivedActions"]; ok {
			targetTree = actions
		} else {
			tabs := asSlice(asMap(asMap(current["contents"])["twoColumnBrowseResultsRenderer"])["tabs"])
			for _, t := range tabs {
				tr := asMap(asMap(t)["tabRenderer"])
				if tr != nil && asBool(tr["selected"]) && tr["content"] != nil {
					targetTree = tr["content"]
					break
				}
			}
		}

		batch := CollectItemsFromTree(targetTree, allowed)
		added := 0
		for _, it := range batch {
			id := asString(it["id"])
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				if tab == "shorts" {
					it["is_short"] = true
				}
				items = append(items, it)
				added++
				if len(items) >= limit {
					break
				}
			}
		}
		if len(items) >= limit || added == 0 {
			break
		}
		tokens := ExtractContinuationTokens(targetTree)
		if len(tokens) == 0 {
			break
		}
		nextPage, _, perr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": tokens[len(tokens)-1]}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     15 * time.Second,
		})
		if perr != nil {
			break
		}
		current = nextPage
	}

	if len(items) > limit {
		items = items[:limit]
	}
	if tab != "playlists" {
		s.Client.Pool.RecordVideosExtracted(len(items))
	}

	return map[string]any{
		"ok":         true,
		"channel_id": channelID,
		"handle":     strPtrOrNil(handle),
		"tab":        tab,
		"sort":       sortMode,
		"count":      len(items),
		"items":      items,
		"cached":     false,
	}, nil
}

// ---------------------------------------------------------------------------
// 7. Channel Community Posts
// ---------------------------------------------------------------------------

func (s *Service) Posts(ctx context.Context, ref string, limit int) (map[string]any, error) {
	channelID, handle, err := s.EnsureChannelID(ctx, ref)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}

	current, err := s.browseChannelTabSingleRTT(ctx, channelID, "posts")
	if err != nil {
		return nil, err
	}
	if current == nil {
		return map[string]any{
			"ok":         true,
			"channel_id": channelID,
			"handle":     strPtrOrNil(handle),
			"count":      0,
			"posts":      []map[string]any{},
			"cached":     false,
		}, nil
	}

	posts := make([]map[string]any, 0, limit)
	seen := make(map[string]struct{}, limit)
	for page := 0; page < 6 && len(posts) < limit; page++ {
		var rawPosts []any
		FindAllByKey(current, "backstagePostRenderer", &rawPosts)
		added := 0
		for _, rp := range rawPosts {
			if m := asMap(rp); m != nil {
				if parsed := ParseBackstagePost(m); parsed != nil {
					pid := asString(parsed["post_id"])
					if _, dup := seen[pid]; !dup {
						seen[pid] = struct{}{}
						posts = append(posts, parsed)
						added++
						if len(posts) >= limit {
							break
						}
					}
				}
			}
		}
		if len(posts) >= limit || added == 0 {
			break
		}
		tokens := ExtractContinuationTokens(current)
		if len(tokens) == 0 {
			break
		}
		nextPage, _, perr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": tokens[len(tokens)-1]}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     15 * time.Second,
		})
		if perr != nil {
			break
		}
		current = nextPage
	}

	if len(posts) > limit {
		posts = posts[:limit]
	}
	return map[string]any{
		"ok":         true,
		"channel_id": channelID,
		"handle":     strPtrOrNil(handle),
		"count":      len(posts),
		"posts":      posts,
		"cached":     false,
	}, nil
}

// ---------------------------------------------------------------------------
// 8 & 9. Video & Batch Videos
// ---------------------------------------------------------------------------

func (s *Service) Video(ctx context.Context, ref string) (map[string]any, error) {
	videoID := ExtractVideoID(ref)
	if videoID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube video reference: "+ref, false)
	}

	var (
		wg            sync.WaitGroup
		androidPlayer map[string]any
		androidErr    error
		webPlayer     map[string]any
		nextData      map[string]any
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		defer func() {
			if rec := recover(); rec != nil {
				androidErr = NewServiceError("upstream_busy", fmt.Sprintf("player panic: %v", rec), false)
			}
		}()
		androidPlayer, _, androidErr = s.Client.CallPlayer(ctx, videoID, 5, 12*time.Second)
	}()
	go func() {
		defer wg.Done()
		defer func() { _ = recover() }()
		wp, _, _ := s.Client.PostInnerTube(ctx, "player", map[string]any{"videoId": videoID}, PostOptions{
			ClientContext: WebClientContext,
			Tier:          proxy.TierPlayer,
			MaxAttempts:   2,
			Timeout:       10 * time.Second,
		})
		webPlayer = wp
	}()
	go func() {
		defer wg.Done()
		defer func() { _ = recover() }()
		nd, _, _ := s.Client.PostInnerTube(ctx, "next", map[string]any{"videoId": videoID}, PostOptions{
			ClientContext: WebClientContext,
			Tier:          proxy.TierGeneral,
			MaxAttempts:   3,
			Timeout:       12 * time.Second,
		})
		nextData = nd
	}()
	wg.Wait()

	if androidErr != nil {
		var se *ServiceError
		if errors.As(androidErr, &se) && (se.ErrorClass == "not_found" || se.ErrorClass == "client_canceled") {
			return nil, androidErr
		}
	}

	vdet := asMap(androidPlayer["videoDetails"])
	if asString(vdet["videoId"]) == "" {
		vdet = asMap(webPlayer["videoDetails"])
	}
	if asString(vdet["videoId"]) == "" {
		ps := asMap(webPlayer["playabilityStatus"])
		if len(ps) == 0 {
			ps = asMap(androidPlayer["playabilityStatus"])
		}
		if IsRealVideoNotFound(asString(ps["status"]), asString(ps["reason"])) {
			return nil, NewServiceError("not_found", fmt.Sprintf("Video %s is unavailable: %s", videoID, asString(ps["reason"])), false)
		}
		if IsVideoAgeRestricted(asString(ps["status"]), asString(ps["reason"])) {
			return nil, NewServiceError("age_restricted", fmt.Sprintf("Video %s is age-restricted: %s", videoID, asString(ps["reason"])), false)
		}
		if androidErr != nil {
			var se *ServiceError
			if errors.As(androidErr, &se) && se.ErrorClass == "age_restricted" {
				return nil, androidErr
			}
		}
		return nil, NewServiceError("upstream_busy", "InnerTube video details unavailable; fallback suggested", true)
	}

	mf := asMap(asMap(webPlayer["microformat"])["playerMicroformatRenderer"])
	if len(mf) == 0 {
		mf = asMap(asMap(androidPlayer["microformat"])["playerMicroformatRenderer"])
	}
	enrich := map[string]any{}
	if nextData != nil {
		enrich = ParseNextVideoEnrichment(nextData)
	}

	var duration *int64
	if dStr := strings.TrimSpace(asString(vdet["lengthSeconds"])); dStr != "" {
		if n, err := strconv.ParseInt(dStr, 10, 64); err == nil {
			duration = &n
		}
	}
	var views *int64
	if vStr := strings.TrimSpace(asString(vdet["viewCount"])); vStr != "" {
		if n, err := strconv.ParseInt(vStr, 10, 64); err == nil {
			views = &n
		}
	}
	if views == nil {
		views = ParseAbbreviatedNumber(asString(mf["viewCount"]))
	}

	var likes *int64
	if lStr := strings.TrimSpace(asString(mf["likeCount"])); lStr != "" {
		if n, err := strconv.ParseInt(lStr, 10, 64); err == nil {
			likes = &n
		}
	}
	if likes == nil {
		if el, ok := enrich["likes"].(*int64); ok && el != nil {
			likes = el
		}
	}

	description := asString(vdet["shortDescription"])
	if description == "" {
		description = ExtractText(mf["description"])
	}

	chapters, _ := enrich["chapters"].([]map[string]any)
	if len(chapters) == 0 {
		chapters = ExtractChaptersFromDescription(description, duration)
	} else if chapters[len(chapters)-1]["end_time"] == nil && duration != nil {
		chapters[len(chapters)-1]["end_time"] = *duration
	}

	capTracks := asSlice(asMap(asMap(androidPlayer["captions"])["playerCaptionsTracklistRenderer"])["captionTracks"])
	if len(capTracks) == 0 {
		capTracks = asSlice(asMap(asMap(webPlayer["captions"])["playerCaptionsTracklistRenderer"])["captionTracks"])
	}
	langSet := make(map[string]struct{})
	for _, ct := range capTracks {
		if lc := asString(asMap(ct)["languageCode"]); lc != "" {
			langSet[lc] = struct{}{}
		}
	}
	capLangs := make([]string, 0, len(langSet))
	for lc := range langSet {
		capLangs = append(capLangs, lc)
	}
	sort.Strings(capLangs)

	uploadDateRaw := asString(mf["uploadDate"])
	if uploadDateRaw == "" {
		uploadDateRaw = asString(mf["publishDate"])
	}
	var uploadDate *string
	if len(uploadDateRaw) >= 10 {
		u := uploadDateRaw[:10]
		uploadDate = &u
	} else if uploadDateRaw != "" {
		uploadDate = &uploadDateRaw
	} else if dt, ok := enrich["date_text"].(*string); ok && dt != nil {
		uploadDate = dt
	}

	categories := []string{}
	if cat := asString(mf["category"]); cat != "" {
		categories = append(categories, cat)
	}

	thumbs := make([]map[string]any, 0)
	for _, rawT := range asSlice(asMap(vdet["thumbnail"])["thumbnails"]) {
		if tm := asMap(rawT); tm != nil && asString(tm["url"]) != "" {
			thumbs = append(thumbs, map[string]any{
				"url":    asString(tm["url"]),
				"width":  tm["width"],
				"height": tm["height"],
			})
		}
	}

	tags := make([]string, 0)
	for _, kw := range asSlice(vdet["keywords"]) {
		if ks := asString(kw); ks != "" {
			tags = append(tags, ks)
		}
	}

	title := asString(vdet["title"])
	if title == "" {
		title = ExtractText(mf["title"])
	}
	channelName := asString(vdet["author"])
	if channelName == "" {
		channelName = asString(mf["ownerChannelName"])
	}
	channelID := asString(vdet["channelId"])
	if channelID == "" {
		channelID = asString(mf["externalChannelId"])
	}

	isShort := asBool(mf["isShortsEligible"]) && duration != nil && *duration <= 180
	isLive := asBool(vdet["isLiveContent"]) && duration != nil && *duration == 0

	s.Client.Pool.RecordVideosExtracted(1)

	return map[string]any{
		"ok":                true,
		"id":                videoID,
		"title":             title,
		"description":       description,
		"channel":           channelName,
		"channel_id":        strPtrOrNil(channelID),
		"views":             views,
		"likes":             likes,
		"comment_count":     enrich["comment_count"],
		"duration":          duration,
		"upload_date":       uploadDate,
		"tags":              tags,
		"categories":        categories,
		"thumbnails":        thumbs,
		"chapters":          chapters,
		"is_live":           isLive,
		"is_short":          isShort,
		"has_captions":      len(capLangs) > 0,
		"caption_languages": capLangs,
		"url":               YouTubeOrigin + "/watch?v=" + videoID,
		"cached":            false,
	}, nil
}

func (s *Service) VideosBatch(ctx context.Context, refs []string) (map[string]any, error) {
	if len(refs) == 0 || len(refs) > 25 {
		return nil, NewServiceError("bad_input", "Provide between 1 and 25 video references.", false)
	}
	items := make([]map[string]any, len(refs))
	sem := make(chan struct{}, 12)
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Add(1)
		go func(idx int, r string) {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					items[idx] = map[string]any{
						"ref":         r,
						"ok":          false,
						"video":       nil,
						"error":       proxy.SanitizeError(fmt.Sprintf("internal error: %v", rec)),
						"error_class": "internal_error",
						"retry":       false,
					}
				}
			}()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				items[idx] = map[string]any{
					"ref":         r,
					"ok":          false,
					"video":       nil,
					"error":       "request canceled",
					"error_class": "client_canceled",
					"retry":       false,
				}
				return
			}
			vid, err := s.Video(ctx, r)
			if err == nil {
				items[idx] = map[string]any{
					"ref":         r,
					"ok":          true,
					"video":       vid,
					"error":       nil,
					"error_class": nil,
					"retry":       false,
				}
				return
			}
			var se *ServiceError
			if errors.As(err, &se) {
				items[idx] = map[string]any{
					"ref":         r,
					"ok":          false,
					"video":       nil,
					"error":       se.Message,
					"error_class": se.ErrorClass,
					"retry":       se.Retryable,
				}
				return
			}
			items[idx] = map[string]any{
				"ref":         r,
				"ok":          false,
				"video":       nil,
				"error":       proxy.SanitizeError(err.Error()),
				"error_class": "upstream_busy",
				"retry":       true,
			}
		}(i, ref)
	}
	wg.Wait()

	succeeded := 0
	for _, it := range items {
		if asBool(it["ok"]) {
			succeeded++
		}
	}
	return map[string]any{
		"ok":        true,
		"requested": len(refs),
		"succeeded": succeeded,
		"failed":    len(refs) - succeeded,
		"items":     items,
	}, nil
}

// ---------------------------------------------------------------------------
// 10, 11, 12. Transcript, Batch Transcripts, Timed Captions
// ---------------------------------------------------------------------------

type captionBundle struct {
	Found              bool
	VideoID            string
	Language           string
	IsGenerated        *bool
	AvailableLanguages []map[string]any
	Segments           []CaptionSegment
}

func (s *Service) fetchCaptionBundle(ctx context.Context, videoID, language string, preferManual bool) (*captionBundle, error) {
	if language == "" {
		language = "en"
	}
	for round := 0; round < 3; round++ {
		pdata, usedSlotID, err := s.Client.CallPlayer(ctx, videoID, 5, 12*time.Second)
		if err != nil {
			return nil, err
		}
		psMap := asMap(pdata["playabilityStatus"])
		psStatus := strings.ToUpper(asString(psMap["status"]))
		psReason := asString(psMap["reason"])
		rawTracks := asSlice(asMap(asMap(pdata["captions"])["playerCaptionsTracklistRenderer"])["captionTracks"])
		tracks := make([]map[string]any, 0, len(rawTracks))
		available := make([]map[string]any, 0, len(rawTracks))
		for _, rt := range rawTracks {
			tm := asMap(rt)
			if tm == nil {
				continue
			}
			lc := asString(tm["languageCode"])
			bu := asString(tm["baseUrl"])
			if lc == "" || bu == "" {
				continue
			}
			tracks = append(tracks, tm)
			name := ExtractText(tm["name"])
			if name == "" {
				name = lc
			}
			available = append(available, map[string]any{
				"code":         lc,
				"name":         name,
				"is_generated": asString(tm["kind"]) == "asr",
			})
		}

		if len(tracks) == 0 {
			if IsVideoAgeRestricted(psStatus, psReason) {
				return nil, NewServiceError("age_restricted", fmt.Sprintf("Video %s is age-restricted; captions require sign-in.", videoID), false)
			}
			if psStatus == "OK" {
				return &captionBundle{
					Found:              false,
					VideoID:            videoID,
					Language:           language,
					IsGenerated:        nil,
					AvailableLanguages: []map[string]any{},
					Segments:           []CaptionSegment{},
				}, nil
			}
			continue
		}

		chosen := ChooseCaptionTrack(tracks, language, preferManual)
		if chosen == nil {
			return &captionBundle{
				Found:              false,
				VideoID:            videoID,
				Language:           language,
				IsGenerated:        nil,
				AvailableLanguages: available,
				Segments:           []CaptionSegment{},
			}, nil
		}

		baseURL := asString(chosen["baseUrl"])
		resp, _, rerr := s.Client.HTTPRequest(ctx, http.MethodGet, baseURL, nil, nil, proxy.TierPlayer, usedSlotID, 2, 12*time.Second)
		if rerr != nil && (errors.Is(ctx.Err(), context.Canceled) || errors.Is(rerr, context.Canceled)) {
			return nil, NewServiceError("client_canceled", "request canceled by caller", false)
		}
		if rerr == nil && resp.StatusCode == 200 && strings.TrimSpace(string(resp.Body)) != "" {
			segs := ParseTimedtextPayload(string(resp.Body))
			if len(segs) > 0 {
				isGen := asString(chosen["kind"]) == "asr"
				s.Client.Pool.RecordTranscriptsExtracted(1)
				return &captionBundle{
					Found:              true,
					VideoID:            videoID,
					Language:           asString(chosen["languageCode"]),
					IsGenerated:        &isGen,
					AvailableLanguages: available,
					Segments:           segs,
				}, nil
			}
		}

		// Empty 200 timedtext is a known datacenter soft-block -> cool this proxy on player tier and rotate
		s.Client.Pool.ReportFailureByID(usedSlotID, proxy.TierPlayer, proxy.ReasonBotWall, "empty timedtext 200")
	}

	return nil, NewServiceError("upstream_busy", "Unable to retrieve timedtext captions via InnerTube; fallback suggested", true)
}

func (s *Service) Transcript(ctx context.Context, ref, language string, preferManual bool) (map[string]any, error) {
	videoID := ExtractVideoID(ref)
	if videoID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube video reference: "+ref, false)
	}
	if language == "" {
		language = "en"
	}
	bundle, err := s.fetchCaptionBundle(ctx, videoID, language, preferManual)
	if err != nil {
		return nil, err
	}

	parts := make([]string, 0, len(bundle.Segments))
	for _, seg := range bundle.Segments {
		if seg.Text != "" {
			parts = append(parts, seg.Text)
		}
	}
	fullText := strings.TrimSpace(whitespaceRegex.ReplaceAllString(strings.Join(parts, " "), " "))
	found := bundle.Found && fullText != ""
	wordCount := 0
	if found {
		wordCount = len(strings.Fields(fullText))
	} else {
		fullText = ""
	}

	return map[string]any{
		"ok":           true,
		"found":        found,
		"video_id":     videoID,
		"language":     bundle.Language,
		"is_generated": bundle.IsGenerated,
		"text":         fullText,
		"word_count":   wordCount,
		"cached":       false,
	}, nil
}

func (s *Service) TranscriptsBatch(ctx context.Context, refs []string, language string, preferManual bool) (map[string]any, error) {
	if len(refs) == 0 || len(refs) > 10 {
		return nil, NewServiceError("bad_input", "Provide between 1 and 10 video references.", false)
	}
	if language == "" {
		language = "en"
	}
	items := make([]map[string]any, len(refs))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Add(1)
		go func(idx int, r string) {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					items[idx] = map[string]any{
						"ref":          r,
						"ok":           false,
						"found":        false,
						"video_id":     strPtrOrNil(ExtractVideoID(r)),
						"language":     language,
						"is_generated": nil,
						"text":         "",
						"word_count":   0,
						"error":        proxy.SanitizeError(fmt.Sprintf("internal error: %v", rec)),
						"error_class":  "internal_error",
						"retry":        false,
					}
				}
			}()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				items[idx] = map[string]any{
					"ref":          r,
					"ok":           false,
					"found":        false,
					"video_id":     strPtrOrNil(ExtractVideoID(r)),
					"language":     language,
					"is_generated": nil,
					"text":         "",
					"word_count":   0,
					"error":        "request canceled",
					"error_class":  "client_canceled",
					"retry":        false,
				}
				return
			}
			res, err := s.Transcript(ctx, r, language, preferManual)
			if err == nil {
				res["ref"] = r
				res["error"] = nil
				res["retry"] = false
				items[idx] = res
				return
			}
			var se *ServiceError
			errClass := "upstream_busy"
			retryable := true
			errMsg := proxy.SanitizeError(err.Error())
			if errors.As(err, &se) {
				errClass = se.ErrorClass
				retryable = se.Retryable
				errMsg = se.Message
			}
			items[idx] = map[string]any{
				"ref":          r,
				"ok":           false,
				"found":        false,
				"video_id":     strPtrOrNil(ExtractVideoID(r)),
				"language":     language,
				"is_generated": nil,
				"text":         "",
				"word_count":   0,
				"error":        errMsg,
				"error_class":  errClass,
				"retry":        retryable,
			}
		}(i, ref)
	}
	wg.Wait()

	foundCount := 0
	for _, it := range items {
		if asBool(it["ok"]) && asBool(it["found"]) {
			foundCount++
		}
	}
	return map[string]any{
		"ok":          true,
		"requested":   len(refs),
		"found_count": foundCount,
		"items":       items,
	}, nil
}

func (s *Service) Captions(ctx context.Context, ref, language string, preferManual bool) (map[string]any, error) {
	videoID := ExtractVideoID(ref)
	if videoID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube video reference: "+ref, false)
	}
	if language == "" {
		language = "en"
	}
	bundle, err := s.fetchCaptionBundle(ctx, videoID, language, preferManual)
	if err != nil {
		return nil, err
	}
	found := bundle.Found && len(bundle.Segments) > 0
	segs := bundle.Segments
	if !found {
		segs = []CaptionSegment{}
	}
	return map[string]any{
		"ok":                  true,
		"found":               found,
		"video_id":            videoID,
		"language":            bundle.Language,
		"is_generated":        bundle.IsGenerated,
		"available_languages": bundle.AvailableLanguages,
		"segment_count":       len(segs),
		"segments":            segs,
		"cached":              false,
	}, nil
}

// ---------------------------------------------------------------------------
// 13. Comments
// ---------------------------------------------------------------------------

func (s *Service) Comments(ctx context.Context, ref, sortMode string, limit int, includeReplies bool) (map[string]any, error) {
	videoID := ExtractVideoID(ref)
	if videoID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube video reference: "+ref, false)
	}
	if sortMode == "" {
		sortMode = "top"
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}

	nextData, _, err := s.Client.PostInnerTube(ctx, "next", map[string]any{"videoId": videoID}, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     15 * time.Second,
	})
	if err != nil {
		return nil, err
	}

	prim := asSlice(asMap(asMap(asMap(asMap(nextData["contents"])["twoColumnWatchNextResults"])["results"])["results"])["contents"])
	commentToken := ""
	for _, rawItem := range prim {
		isr := asMap(asMap(rawItem)["itemSectionRenderer"])
		if isr == nil {
			continue
		}
		secID := asString(isr["sectionIdentifier"])
		targetID := asString(isr["targetId"])
		if secID == "comment-item-section" || targetID == "comments-section" {
			if toks := ExtractContinuationTokens(isr); len(toks) > 0 {
				commentToken = toks[0]
				break
			}
		}
	}

	comments := make([]map[string]any, 0, limit)
	seen := make(map[string]struct{}, limit)
	allReplyTokens := make(map[string]string)

	if commentToken != "" {
		pageData, _, perr := s.Client.PostInnerTube(ctx, "next", map[string]any{"continuation": commentToken}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 3,
			Timeout:     15 * time.Second,
		})
		if perr != nil {
			return nil, perr
		}

		if sortMode == "newest" {
			var headers []any
			FindAllByKey(pageData, "commentsHeaderRenderer", &headers)
			newestTok := ""
			for _, h := range headers {
				subItems := asSlice(asMap(asMap(asMap(h)["sortMenu"])["sortFilterSubMenuRenderer"])["subMenuItems"])
				for _, si := range subItems {
					sim := asMap(si)
					if sim == nil {
						continue
					}
					if strings.Contains(strings.ToLower(asString(sim["title"])), "newest") {
						newestTok = asString(asMap(asMap(sim["serviceEndpoint"])["continuationCommand"])["token"])
						break
					}
				}
				if newestTok != "" {
					break
				}
			}
			if newestTok != "" {
				if nd, _, nerr := s.Client.PostInnerTube(ctx, "next", map[string]any{"continuation": newestTok}, PostOptions{
					Tier:        proxy.TierGeneral,
					MaxAttempts: 2,
					Timeout:     15 * time.Second,
				}); nerr == nil {
					pageData = nd
				}
			}
		}

		maxPages := int(math.Ceil(float64(limit)/18.0)) + 2
		if maxPages < 2 {
			maxPages = 2
		}
		if maxPages > 30 {
			maxPages = 30
		}

		for page := 0; page < maxPages && len(comments) < limit; page++ {
			batch, rtoks, nextTok := ExtractCommentsFromNextPage(pageData)
			for k, v := range rtoks {
				allReplyTokens[k] = v
			}
			added := 0
			for _, c := range batch {
				cid := asString(c["comment_id"])
				if _, dup := seen[cid]; !dup {
					seen[cid] = struct{}{}
					comments = append(comments, c)
					added++
					if len(comments) >= limit {
						break
					}
				}
			}
			if len(comments) >= limit || nextTok == "" || added == 0 {
				break
			}
			nd, _, nerr := s.Client.PostInnerTube(ctx, "next", map[string]any{"continuation": nextTok}, PostOptions{
				Tier:        proxy.TierGeneral,
				MaxAttempts: 2,
				Timeout:     15 * time.Second,
			})
			if nerr != nil {
				break
			}
			pageData = nd
		}

		if len(comments) > limit {
			comments = comments[:limit]
		}

		if includeReplies && len(allReplyTokens) > 0 {
			targets := make([]map[string]any, 0, 30)
			for _, c := range comments {
				if _, has := allReplyTokens[asString(c["comment_id"])]; has {
					targets = append(targets, c)
					if len(targets) >= 30 {
						break
					}
				}
			}
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			for _, c := range targets {
				tok := allReplyTokens[asString(c["comment_id"])]
				wg.Add(1)
				go func(cObj map[string]any, rtok string) {
					defer wg.Done()
					defer func() { _ = recover() }()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						return
					}
					if rdata, _, rerr := s.Client.PostInnerTube(ctx, "next", map[string]any{"continuation": rtok}, PostOptions{
						Tier:        proxy.TierGeneral,
						MaxAttempts: 2,
						Timeout:     12 * time.Second,
					}); rerr == nil {
						reps, _, _ := ExtractCommentsFromNextPage(rdata)
						if len(reps) > 20 {
							reps = reps[:20]
						}
						cObj["replies"] = reps
					}
				}(c, tok)
			}
			wg.Wait()
		}
	}

	return map[string]any{
		"ok":       true,
		"video_id": videoID,
		"sort":     sortMode,
		"count":    len(comments),
		"comments": comments,
		"cached":   false,
	}, nil
}

// ---------------------------------------------------------------------------
// 14. Related Videos
// ---------------------------------------------------------------------------

func (s *Service) Related(ctx context.Context, ref string, limit int) (map[string]any, error) {
	videoID := ExtractVideoID(ref)
	if videoID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube video reference: "+ref, false)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	nextData, _, err := s.Client.PostInnerTube(ctx, "next", map[string]any{"videoId": videoID}, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     15 * time.Second,
	})
	if err != nil {
		return nil, err
	}

	var currentTree any = asSlice(asMap(asMap(asMap(asMap(nextData["contents"])["twoColumnWatchNextResults"])["secondaryResults"])["secondaryResults"])["results"])
	items := make([]map[string]any, 0, limit)
	seen := map[string]struct{}{videoID: {}}
	allowed := map[string]struct{}{"video": {}}

	for page := 0; page < 3 && len(items) < limit; page++ {
		for _, it := range CollectItemsFromTree(currentTree, allowed) {
			id := asString(it["id"])
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				items = append(items, it)
				if len(items) >= limit {
					break
				}
			}
		}
		if len(items) >= limit {
			break
		}
		tokens := ExtractContinuationTokens(currentTree)
		if len(tokens) == 0 {
			break
		}
		contData, _, cerr := s.Client.PostInnerTube(ctx, "next", map[string]any{"continuation": tokens[len(tokens)-1]}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     12 * time.Second,
		})
		if cerr != nil {
			break
		}
		if eps, ok := contData["onResponseReceivedEndpoints"]; ok {
			currentTree = eps
		} else {
			currentTree = contData
		}
	}

	if len(items) > limit {
		items = items[:limit]
	}
	s.Client.Pool.RecordVideosExtracted(len(items))

	return map[string]any{
		"ok":       true,
		"video_id": videoID,
		"count":    len(items),
		"items":    items,
		"cached":   false,
	}, nil
}

// ---------------------------------------------------------------------------
// 15. Playlist
// ---------------------------------------------------------------------------

func (s *Service) Playlist(ctx context.Context, ref string, limit int) (map[string]any, error) {
	playlistID := ExtractPlaylistID(ref)
	if playlistID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube playlist reference: "+ref, false)
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	bdata, _, err := s.Client.PostInnerTube(ctx, "browse", map[string]any{"browseId": "VL" + playlistID}, PostOptions{
		Tier:        proxy.TierGeneral,
		MaxAttempts: 3,
		Timeout:     15 * time.Second,
	})
	if err != nil {
		return nil, err
	}

	pm := asMap(asMap(bdata["metadata"])["playlistMetadataRenderer"])
	title := asString(pm["title"])
	description := asString(pm["description"])
	var channel, channelID string
	var videoCount *int64

	header := asMap(bdata["header"])
	if phr := asMap(header["playlistHeaderRenderer"]); phr != nil {
		if t := ExtractText(phr["title"]); t != "" {
			title = t
		}
		if d := ExtractText(phr["descriptionText"]); d != "" {
			description = d
		}
		channel = ExtractText(phr["ownerText"])
		channelID = asString(asMap(asMap(phr["ownerEndpoint"])["browseEndpoint"])["browseId"])
		videoCount = ParseAbbreviatedNumber(ExtractText(phr["numVideosText"]))
	} else if phvm := asMap(asMap(asMap(header["pageHeaderRenderer"])["content"])["pageHeaderViewModel"]); phvm != nil {
		if t := ExtractText(phvm["title"]); t != "" {
			title = t
		}
		for _, r := range asSlice(asMap(asMap(phvm["metadata"])["contentMetadataViewModel"])["metadataRows"]) {
			for _, p := range asSlice(asMap(r)["metadataParts"]) {
				t := ExtractText(asMap(p)["text"])
				low := strings.ToLower(t)
				if strings.Contains(low, "video") {
					if vc := ParseAbbreviatedNumber(t); vc != nil {
						videoCount = vc
					}
				} else if t != "" && channel == "" && !strings.Contains(low, "view") && !strings.Contains(low, "updated") {
					channel = t
				}
			}
		}
	}

	entries := make([]map[string]any, 0, limit)
	seen := make(map[string]struct{}, limit)
	allowed := map[string]struct{}{"video": {}}
	var current any = bdata

	for page := 0; page < 8 && len(entries) < limit; page++ {
		batch := CollectItemsFromTree(current, allowed)
		added := 0
		for _, it := range batch {
			id := asString(it["id"])
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				entries = append(entries, it)
				added++
				if len(entries) >= limit {
					break
				}
			}
		}
		if len(entries) >= limit || added == 0 {
			break
		}
		tokens := ExtractContinuationTokens(current)
		if len(tokens) == 0 {
			break
		}
		nextPage, _, perr := s.Client.PostInnerTube(ctx, "browse", map[string]any{"continuation": tokens[len(tokens)-1]}, PostOptions{
			Tier:        proxy.TierGeneral,
			MaxAttempts: 2,
			Timeout:     15 * time.Second,
		})
		if perr != nil {
			break
		}
		current = nextPage
	}

	if len(entries) == 0 && title == "" {
		return nil, NewServiceError("not_found", fmt.Sprintf("Playlist %s not found or empty.", playlistID), false)
	}
	if len(entries) > limit {
		entries = entries[:limit]
	}
	s.Client.Pool.RecordVideosExtracted(len(entries))

	vc := int64(len(entries))
	if videoCount != nil {
		vc = *videoCount
	}
	return map[string]any{
		"ok":          true,
		"playlist_id": playlistID,
		"title":       title,
		"description": description,
		"channel":     strPtrOrNil(channel),
		"channel_id":  strPtrOrNil(channelID),
		"video_count": vc,
		"url":         YouTubeOrigin + "/playlist?list=" + playlistID,
		"count":       len(entries),
		"entries":     entries,
		"cached":      false,
	}, nil
}

// ---------------------------------------------------------------------------
// 16. Storyboard
// ---------------------------------------------------------------------------

func (s *Service) Storyboard(ctx context.Context, ref string) (map[string]any, error) {
	videoID := ExtractVideoID(ref)
	if videoID == "" {
		return nil, NewServiceError("bad_input", "Invalid YouTube video reference: "+ref, false)
	}

	pdata, _, err := s.Client.CallPlayer(ctx, videoID, 4, 12*time.Second)
	if err != nil {
		return nil, err
	}
	var duration *int64
	if dStr := strings.TrimSpace(asString(asMap(pdata["videoDetails"])["lengthSeconds"])); dStr != "" {
		if n, perr := strconv.ParseInt(dStr, 10, 64); perr == nil {
			duration = &n
		}
	}
	spec := asString(asMap(asMap(pdata["storyboards"])["playerStoryboardSpecRenderer"])["spec"])
	levels := ParseStoryboardSpec(spec, duration)
	if len(levels) == 0 {
		psMap := asMap(pdata["playabilityStatus"])
		if IsVideoAgeRestricted(asString(psMap["status"]), asString(psMap["reason"])) {
			return nil, NewServiceError("age_restricted", fmt.Sprintf("Video %s is age-restricted; storyboard unavailable without sign-in.", videoID), false)
		}
		return nil, NewServiceError("upstream_busy", "Storyboard spec unavailable in InnerTube player; fallback suggested", true)
	}

	bestLevel := levels[0]
	bestArea := bestLevel["width"].(int) * bestLevel["height"].(int)
	for _, lv := range levels[1:] {
		area := lv["width"].(int) * lv["height"].(int)
		if area > bestArea {
			bestArea = area
			bestLevel = lv
		}
	}

	return map[string]any{
		"ok":          true,
		"video_id":    videoID,
		"duration":    duration,
		"level_count": len(levels),
		"levels":      levels,
		"best_level":  bestLevel,
		"cached":      false,
	}, nil
}
