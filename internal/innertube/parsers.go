package innertube

import (
	"encoding/json"
	"encoding/xml"
	"html"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	commaNumRegex    = regexp.MustCompile(`\b(\d{1,3}(?:,\d{3})+)\b`)
	abbrNumRegex     = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(k|m|b|thousand|million|billion)\b`)
	plainNumRegex    = regexp.MustCompile(`\b(\d+)\b`)
	durationRegex    = regexp.MustCompile(`\b(\d{1,2}:)?(\d{1,2}):(\d{2})\b`)
	shortsIDRegex    = regexp.MustCompile(`([A-Za-z0-9_-]{11})$`)
	shortsViewsRegex = regexp.MustCompile(`(?i)([\d.,]+\s*(?:[KMB]|thousand|million|billion)?\s*views)`)
	emailRegex       = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)
	urlRegex         = regexp.MustCompile(`(?i)https?://[^\s<>\"'\)\]]+`)
	chapterLineRegex = regexp.MustCompile(`^\s*(?:[-*•]\s*)?(\d{1,2}:\d{2}(?::\d{2})?)\s*(?:[-:|]\s*|\s+)(.+?)\s*$`)
	whitespaceRegex  = regexp.MustCompile(`\s+`)
	joinedPrefixRe   = regexp.MustCompile(`(?i)^Joined\s+`)

	sponsorTextRe   = regexp.MustCompile(`(?i)\b(sponsored by|sponsor(?:ship|ed)?|use code|promo code|partner(?:ed)? with)\b`)
	merchTextRe     = regexp.MustCompile(`(?i)\b(merch(?:andise)?|official store|apparel)\b`)
	patreonTextRe   = regexp.MustCompile(`(?i)\b(patreon|channel membership|join this channel|support us on|buy me a coffee)\b`)
	affiliateTextRe = regexp.MustCompile(`(?i)\b(affiliate link|earn a commission|referral link|gear i use)\b`)
	courseTextRe    = regexp.MustCompile(`(?i)\b(course|masterclass|cohort|newsletter|ebook|academy|bootcamp)\b`)
)

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x == math.Trunc(x) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	}
	return ""
}

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

func ExtractText(obj any) string {
	if obj == nil {
		return ""
	}
	if s, ok := obj.(string); ok {
		return s
	}
	m := asMap(obj)
	if m == nil {
		return ""
	}
	if s, ok := m["simpleText"].(string); ok {
		return s
	}
	if s, ok := m["content"].(string); ok {
		return s
	}
	if runs := asSlice(m["runs"]); len(runs) > 0 {
		var b strings.Builder
		for _, r := range runs {
			if rm := asMap(r); rm != nil {
				b.WriteString(asString(rm["text"]))
			}
		}
		return b.String()
	}
	return ""
}

func FindAllByKey(obj any, key string, out *[]any) {
	switch node := obj.(type) {
	case map[string]any:
		if v, ok := node[key]; ok {
			*out = append(*out, v)
		}
		for _, v := range node {
			FindAllByKey(v, key, out)
		}
	case []any:
		for _, item := range node {
			FindAllByKey(item, key, out)
		}
	}
}

func BestThumbnailURL(thumbObj any, fallbackVideoID string) *string {
	var sources []map[string]any
	if m := asMap(thumbObj); m != nil {
		if list := asSlice(m["thumbnails"]); len(list) > 0 {
			for _, it := range list {
				if sm := asMap(it); sm != nil {
					sources = append(sources, sm)
				}
			}
		} else if list := asSlice(m["sources"]); len(list) > 0 {
			for _, it := range list {
				if sm := asMap(it); sm != nil {
					sources = append(sources, sm)
				}
			}
		}
	} else if list := asSlice(thumbObj); len(list) > 0 {
		for _, it := range list {
			if sm := asMap(it); sm != nil {
				sources = append(sources, sm)
			}
		}
	}

	if len(sources) > 0 {
		bestIdx := 0
		bestArea := int64(-1)
		for i, s := range sources {
			w, _ := asInt(s["width"])
			h, _ := asInt(s["height"])
			area := w * h
			if area > bestArea {
				bestArea = area
				bestIdx = i
			}
		}
		u := asString(sources[bestIdx]["url"])
		if strings.HasPrefix(u, "//") {
			u = "https:" + u
		}
		if u != "" {
			return &u
		}
	}
	if fallbackVideoID != "" {
		u := "https://i.ytimg.com/vi/" + fallbackVideoID + "/hqdefault.jpg"
		return &u
	}
	return nil
}

func ExtractContinuationTokens(obj any) []string {
	var items []any
	FindAllByKey(obj, "continuationItemRenderer", &items)
	tokens := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		m := asMap(raw)
		if m == nil {
			continue
		}
		tok := asString(asMap(asMap(m["continuationEndpoint"])["continuationCommand"])["token"])
		if tok != "" {
			if _, ok := seen[tok]; !ok {
				seen[tok] = struct{}{}
				tokens = append(tokens, tok)
			}
		}
	}
	return tokens
}

func ParseAbbreviatedNumber(text string) *int64 {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}
	if m := commaNumRegex.FindStringSubmatch(s); len(m) == 2 {
		cleaned := strings.ReplaceAll(m[1], ",", "")
		if n, err := strconv.ParseInt(cleaned, 10, 64); err == nil {
			return &n
		}
	}
	if m := abbrNumRegex.FindStringSubmatch(s); len(m) == 3 {
		num, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			var mult float64
			switch strings.ToLower(m[2]) {
			case "k", "thousand":
				mult = 1_000
			case "m", "million":
				mult = 1_000_000
			case "b", "billion":
				mult = 1_000_000_000
			}
			val := int64(math.Round(num * mult))
			return &val
		}
	}
	if m := plainNumRegex.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return &n
		}
	}
	return nil
}

func ParseDurationText(text string) *int64 {
	s := strings.ToUpper(strings.TrimSpace(text))
	if s == "" {
		return nil
	}
	switch s {
	case "LIVE", "SHORTS", "PREMIERE", "UPCOMING":
		zero := int64(0)
		return &zero
	}
	m := durationRegex.FindStringSubmatch(s)
	if len(m) != 4 {
		return nil
	}
	var hours int64
	if m[1] != "" {
		hStr := strings.TrimSuffix(m[1], ":")
		hours, _ = strconv.ParseInt(hStr, 10, 64)
	}
	mins, _ := strconv.ParseInt(m[2], 10, 64)
	secs, _ := strconv.ParseInt(m[3], 10, 64)
	total := hours*3600 + mins*60 + secs
	return &total
}

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

func ParseVideoRenderer(vr map[string]any) map[string]any {
	vid := asString(vr["videoId"])
	if vid == "" {
		return nil
	}
	title := ExtractText(vr["title"])

	var chRuns []any
	if r := asSlice(asMap(vr["ownerText"])["runs"]); len(r) > 0 {
		chRuns = r
	} else if r := asSlice(asMap(vr["longBylineText"])["runs"]); len(r) > 0 {
		chRuns = r
	} else if r := asSlice(asMap(vr["shortBylineText"])["runs"]); len(r) > 0 {
		chRuns = r
	}
	var chName, chID *string
	if len(chRuns) > 0 {
		if first := asMap(chRuns[0]); first != nil {
			chName = strPtrOrNil(asString(first["text"]))
			bid := asString(asMap(asMap(first["navigationEndpoint"])["browseEndpoint"])["browseId"])
			chID = strPtrOrNil(bid)
		}
	}

	durText := ExtractText(vr["lengthText"])
	viewsText := ExtractText(vr["viewCountText"])
	if viewsText == "" {
		viewsText = ExtractText(vr["shortViewCountText"])
	}
	pubText := ExtractText(vr["publishedTimeText"])
	navURL := asString(asMap(asMap(asMap(vr["navigationEndpoint"])["commandMetadata"])["webCommandMetadata"])["url"])
	isShort := strings.Contains(navURL, "/shorts/")

	isLive := strings.HasSuffix(strings.ToLower(viewsText), "watching")
	if !isLive {
		for _, b := range asSlice(vr["badges"]) {
			if bm := asMap(b); bm != nil {
				lbl := strings.ToLower(asString(asMap(bm["metadataBadgeRenderer"])["label"]))
				if strings.Contains(lbl, "live") {
					isLive = true
					break
				}
			}
		}
	}

	var snipParts []string
	for _, ds := range asSlice(vr["detailedMetadataSnippets"]) {
		if dm := asMap(ds); dm != nil && dm["snippetText"] != nil {
			if t := ExtractText(dm["snippetText"]); t != "" {
				snipParts = append(snipParts, t)
			}
		}
	}
	descSnip := strings.TrimSpace(strings.Join(snipParts, " "))
	if descSnip == "" {
		descSnip = ExtractText(vr["descriptionSnippet"])
	}

	watchURL := YouTubeOrigin + "/watch?v=" + vid
	if isShort {
		watchURL = YouTubeOrigin + "/shorts/" + vid
	}

	return map[string]any{
		"id":                  vid,
		"kind":                "video",
		"title":               title,
		"channel":             chName,
		"channel_id":          chID,
		"views":               ParseAbbreviatedNumber(viewsText),
		"views_text":          strPtrOrNil(viewsText),
		"duration":            ParseDurationText(durText),
		"duration_text":       strPtrOrNil(durText),
		"published_text":      strPtrOrNil(pubText),
		"upload_date":         nil,
		"thumbnail":           BestThumbnailURL(vr["thumbnail"], vid),
		"url":                 watchURL,
		"is_short":            isShort,
		"is_live":             isLive,
		"description_snippet": strPtrOrNil(descSnip),
	}
}

func ParseShortsLockup(sl map[string]any) map[string]any {
	ep := asMap(asMap(asMap(sl["onTap"])["innertubeCommand"])["reelWatchEndpoint"])
	vid := asString(ep["videoId"])
	if vid == "" {
		ent := asString(sl["entityId"])
		if m := shortsIDRegex.FindStringSubmatch(ent); len(m) == 2 {
			vid = m[1]
		}
	}
	if vid == "" {
		return nil
	}
	ov := asMap(sl["overlayMetadata"])
	title := ExtractText(ov["primaryText"])
	viewsText := ExtractText(ov["secondaryText"])
	a11y := asString(sl["accessibilityText"])
	if title == "" && a11y != "" {
		title = strings.TrimSpace(strings.SplitN(a11y, ",", 2)[0])
	}
	if viewsText == "" && a11y != "" {
		if m := shortsViewsRegex.FindStringSubmatch(a11y); len(m) == 2 {
			viewsText = m[1]
		}
	}
	imgObj := asMap(sl["thumbnailViewModel"])["image"]
	if imgObj == nil {
		imgObj = ep["thumbnail"]
	}
	return map[string]any{
		"id":             vid,
		"kind":           "video",
		"title":          title,
		"channel":        nil,
		"channel_id":     nil,
		"views":          ParseAbbreviatedNumber(viewsText),
		"views_text":     strPtrOrNil(viewsText),
		"duration":       nil,
		"duration_text":  nil,
		"published_text": nil,
		"upload_date":    nil,
		"thumbnail":      BestThumbnailURL(imgObj, vid),
		"url":            YouTubeOrigin + "/shorts/" + vid,
		"is_short":       true,
		"is_live":        false,
	}
}

func ParseChannelRenderer(cr map[string]any) map[string]any {
	cid := asString(cr["channelId"])
	if cid == "" {
		return nil
	}
	title := ExtractText(cr["title"])
	subRaw := ExtractText(cr["subscriberCountText"])
	vcRaw := ExtractText(cr["videoCountText"])

	var handle string
	if strings.HasPrefix(subRaw, "@") {
		handle = subRaw
	} else {
		base := asString(asMap(asMap(cr["navigationEndpoint"])["browseEndpoint"])["canonicalBaseUrl"])
		if strings.HasPrefix(base, "/@") {
			handle = base[1:]
		}
	}
	var subs, vcount *int64
	for _, raw := range []string{subRaw, vcRaw} {
		low := strings.ToLower(raw)
		if strings.Contains(low, "subscriber") {
			subs = ParseAbbreviatedNumber(raw)
		} else if strings.Contains(low, "video") {
			vcount = ParseAbbreviatedNumber(raw)
		}
	}
	chURL := YouTubeOrigin + "/channel/" + cid
	if handle != "" {
		chURL = YouTubeOrigin + "/" + handle
	}
	return map[string]any{
		"id":                  cid,
		"kind":                "channel",
		"title":               title,
		"channel":             title,
		"channel_id":          cid,
		"handle":              strPtrOrNil(handle),
		"subscribers":         subs,
		"video_count":         vcount,
		"description_snippet": strPtrOrNil(ExtractText(cr["descriptionSnippet"])),
		"thumbnail":           BestThumbnailURL(cr["thumbnail"], ""),
		"url":                 chURL,
	}
}

func ParsePlaylistRenderer(pr map[string]any) map[string]any {
	pid := asString(pr["playlistId"])
	if pid == "" {
		return nil
	}
	title := ExtractText(pr["title"])
	chRuns := asSlice(asMap(pr["shortBylineText"])["runs"])
	if len(chRuns) == 0 {
		chRuns = asSlice(asMap(pr["longBylineText"])["runs"])
	}
	var chName, chID *string
	if len(chRuns) > 0 {
		if first := asMap(chRuns[0]); first != nil {
			chName = strPtrOrNil(asString(first["text"]))
			bid := asString(asMap(asMap(first["navigationEndpoint"])["browseEndpoint"])["browseId"])
			chID = strPtrOrNil(bid)
		}
	}
	vcount := ParseAbbreviatedNumber(asString(pr["videoCount"]))
	var thumbObj any = pr["thumbnails"]
	if ts := asSlice(pr["thumbnails"]); len(ts) > 0 {
		thumbObj = ts[0]
	}
	return map[string]any{
		"id":          pid,
		"kind":        "playlist",
		"title":       title,
		"channel":     chName,
		"channel_id":  chID,
		"video_count": vcount,
		"thumbnail":   BestThumbnailURL(thumbObj, ""),
		"url":         YouTubeOrigin + "/playlist?list=" + pid,
	}
}

func ParsePlaylistVideoRenderer(pvr map[string]any) map[string]any {
	vid := asString(pvr["videoId"])
	if vid == "" {
		return nil
	}
	title := ExtractText(pvr["title"])
	chRuns := asSlice(asMap(pvr["shortBylineText"])["runs"])
	var chName, chID *string
	if len(chRuns) > 0 {
		if first := asMap(chRuns[0]); first != nil {
			chName = strPtrOrNil(asString(first["text"]))
			bid := asString(asMap(asMap(first["navigationEndpoint"])["browseEndpoint"])["browseId"])
			chID = strPtrOrNil(bid)
		}
	}
	durText := ExtractText(pvr["lengthText"])
	durS := ParseAbbreviatedNumber(asString(pvr["lengthSeconds"]))
	if durS == nil {
		durS = ParseDurationText(durText)
	}
	var viewsText, pubText string
	for _, r := range asSlice(asMap(pvr["videoInfo"])["runs"]) {
		if rm := asMap(r); rm != nil {
			t := strings.TrimSpace(asString(rm["text"]))
			low := strings.ToLower(t)
			if strings.Contains(low, "view") {
				viewsText = t
			} else if strings.Contains(low, "ago") {
				pubText = t
			}
		}
	}
	return map[string]any{
		"id":             vid,
		"kind":           "video",
		"title":          title,
		"channel":        chName,
		"channel_id":     chID,
		"views":          ParseAbbreviatedNumber(viewsText),
		"views_text":     strPtrOrNil(viewsText),
		"duration":       durS,
		"duration_text":  strPtrOrNil(durText),
		"published_text": strPtrOrNil(pubText),
		"upload_date":    nil,
		"thumbnail":      BestThumbnailURL(pvr["thumbnail"], vid),
		"url":            YouTubeOrigin + "/watch?v=" + vid,
		"is_short":       false,
		"is_live":        false,
	}
}

func ParseLockupViewModel(lm map[string]any) map[string]any {
	contentID := asString(lm["contentId"])
	if contentID == "" {
		return nil
	}
	ctype := asString(lm["contentType"])
	isPlaylist := strings.Contains(ctype, "PLAYLIST") || strings.Contains(ctype, "PODCAST") || playlistIDRegex.MatchString(contentID)

	meta := asMap(asMap(lm["metadata"])["lockupMetadataViewModel"])
	title := ExtractText(meta["title"])

	rows := asSlice(asMap(asMap(meta["metadata"])["contentMetadataViewModel"])["metadataRows"])
	var partsText []string
	for _, r := range rows {
		if rm := asMap(r); rm != nil {
			for _, p := range asSlice(rm["metadataParts"]) {
				if pm := asMap(p); pm != nil {
					if t := ExtractText(pm["text"]); t != "" {
						partsText = append(partsText, t)
					}
				}
			}
		}
	}

	var chName, chID, viewsText, pubText string
	var videoCount *int64

	avatarVM := asMap(asMap(meta["image"])["decoratedAvatarViewModel"])
	avatarCmd := asMap(asMap(asMap(asMap(avatarVM["rendererContext"])["commandContext"])["onTap"])["innertubeCommand"])
	chURLPath := asString(asMap(asMap(avatarCmd["commandMetadata"])["webCommandMetadata"])["url"])
	if strings.HasPrefix(chURLPath, "/channel/") {
		chID = strings.SplitN(strings.TrimPrefix(chURLPath, "/channel/"), "/", 2)[0]
	}
	a11yCh := asString(avatarVM["a11yLabel"])
	if strings.HasPrefix(strings.ToLower(a11yCh), "go to channel ") {
		chName = strings.TrimSpace(a11yCh[14:])
	}

	for _, pt := range partsText {
		low := strings.ToLower(pt)
		switch {
		case strings.Contains(low, "view") || strings.Contains(low, "watching"):
			viewsText = pt
		case strings.Contains(low, "ago") || strings.Contains(low, "streamed") || strings.Contains(low, "premiered") || strings.Contains(low, "updated"):
			pubText = pt
		case strings.Contains(low, "video") || strings.Contains(low, "episode"):
			videoCount = ParseAbbreviatedNumber(pt)
		default:
			if chName == "" && pt != "Playlist" && pt != "Podcast" && pt != "Mix" {
				chName = pt
			}
		}
	}

	var durText string
	isLive := false
	cimg := asMap(lm["contentImage"])
	tvm := asMap(cimg["thumbnailViewModel"])
	if tvm == nil {
		tvm = asMap(asMap(asMap(cimg["collectionThumbnailViewModel"])["primaryThumbnail"])["thumbnailViewModel"])
	}
	for _, ov := range asSlice(tvm["overlays"]) {
		if ovm := asMap(ov); ovm != nil {
			for _, b := range asSlice(asMap(ovm["thumbnailBottomOverlayViewModel"])["badges"]) {
				if bm := asMap(b); bm != nil {
					bt := strings.TrimSpace(asString(asMap(bm["thumbnailBadgeViewModel"])["text"]))
					if bt == "" {
						continue
					}
					if strings.EqualFold(bt, "LIVE") {
						isLive = true
						durText = "LIVE"
					} else if strings.Contains(strings.ToLower(bt), "video") || strings.Contains(strings.ToLower(bt), "episode") {
						if videoCount == nil {
							videoCount = ParseAbbreviatedNumber(bt)
						}
					} else if strings.Contains(bt, ":") {
						durText = bt
					}
				}
			}
		}
	}

	fallbackID := contentID
	if isPlaylist {
		fallbackID = ""
	}
	thumb := BestThumbnailURL(tvm["image"], fallbackID)

	if isPlaylist {
		return map[string]any{
			"id":          contentID,
			"kind":        "playlist",
			"title":       title,
			"channel":     strPtrOrNil(chName),
			"channel_id":  strPtrOrNil(chID),
			"video_count": videoCount,
			"thumbnail":   thumb,
			"url":         YouTubeOrigin + "/playlist?list=" + contentID,
		}
	}

	onTapURL := asString(asMap(asMap(asMap(asMap(asMap(asMap(lm["rendererContext"])["commandContext"])["onTap"])["innertubeCommand"])["commandMetadata"])["webCommandMetadata"])["url"])
	isShort := strings.Contains(onTapURL, "/shorts/")
	watchURL := YouTubeOrigin + "/watch?v=" + contentID
	if isShort {
		watchURL = YouTubeOrigin + "/shorts/" + contentID
	}
	return map[string]any{
		"id":             contentID,
		"kind":           "video",
		"title":          title,
		"channel":        strPtrOrNil(chName),
		"channel_id":     strPtrOrNil(chID),
		"views":          ParseAbbreviatedNumber(viewsText),
		"views_text":     strPtrOrNil(viewsText),
		"duration":       ParseDurationText(durText),
		"duration_text":  strPtrOrNil(durText),
		"published_text": strPtrOrNil(pubText),
		"upload_date":    nil,
		"thumbnail":      thumb,
		"url":            watchURL,
		"is_short":       isShort,
		"is_live":        isLive,
	}
}

func CollectItemsFromTree(tree any, allowedKinds map[string]struct{}) []map[string]any {
	items := make([]map[string]any, 0, 32)
	seen := make(map[string]struct{}, 32)

	add := func(item map[string]any) {
		if item == nil {
			return
		}
		id := asString(item["id"])
		kind := asString(item["kind"])
		if id == "" {
			return
		}
		if len(allowedKinds) > 0 {
			if _, ok := allowedKinds[kind]; !ok {
				return
			}
		}
		k := kind + ":" + id
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			items = append(items, item)
		}
	}

	var walk func(node any)
	walk = func(node any) {
		switch x := node.(type) {
		case map[string]any:
			if vr := asMap(x["videoRenderer"]); vr != nil {
				add(ParseVideoRenderer(vr))
				return
			}
			if gvr := asMap(x["gridVideoRenderer"]); gvr != nil {
				add(ParseVideoRenderer(gvr))
				return
			}
			if cvr := asMap(x["compactVideoRenderer"]); cvr != nil {
				add(ParseVideoRenderer(cvr))
				return
			}
			if pvr := asMap(x["playlistVideoRenderer"]); pvr != nil {
				add(ParsePlaylistVideoRenderer(pvr))
				return
			}
			if sl := asMap(x["shortsLockupViewModel"]); sl != nil {
				add(ParseShortsLockup(sl))
				return
			}
			if cr := asMap(x["channelRenderer"]); cr != nil {
				add(ParseChannelRenderer(cr))
				return
			}
			if pr := asMap(x["playlistRenderer"]); pr != nil {
				add(ParsePlaylistRenderer(pr))
				return
			}
			if gpr := asMap(x["gridPlaylistRenderer"]); gpr != nil {
				add(ParsePlaylistRenderer(gpr))
				return
			}
			if lm := asMap(x["lockupViewModel"]); lm != nil {
				add(ParseLockupViewModel(lm))
				return
			}
			for _, v := range x {
				walk(v)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	walk(tree)
	return items
}

var channelTabAliases = map[string]map[string]struct{}{
	"videos":    {"videos": {}},
	"shorts":    {"shorts": {}},
	"streams":   {"live": {}, "streams": {}},
	"podcasts":  {"podcasts": {}},
	"playlists": {"playlists": {}},
	"posts":     {"posts": {}, "community": {}},
}

// InspectBrowseTabs checks if targetTab is selected, discovers tab params, and returns selected tab content.
func InspectBrowseTabs(browseData map[string]any, targetTab string) (selectedMatches bool, discoveredParams string, selectedContent any) {
	wanted, ok := channelTabAliases[targetTab]
	if !ok {
		wanted = map[string]struct{}{targetTab: {}}
	}
	tabs := asSlice(asMap(asMap(browseData["contents"])["twoColumnBrowseResultsRenderer"])["tabs"])
	for _, t := range tabs {
		tr := asMap(asMap(t)["tabRenderer"])
		if tr == nil {
			continue
		}
		title := strings.ToLower(strings.TrimSpace(asString(tr["title"])))
		if _, match := wanted[title]; match {
			if p := asString(asMap(asMap(tr["endpoint"])["browseEndpoint"])["params"]); p != "" {
				discoveredParams = p
			}
			if asBool(tr["selected"]) {
				selectedMatches = true
				selectedContent = tr["content"]
			}
		} else if asBool(tr["selected"]) && selectedContent == nil {
			selectedContent = tr["content"]
		}
	}
	return selectedMatches, discoveredParams, selectedContent
}

// FindSortContinuation supports 2026 chipViewModel (direct + dropdown listItemViewModel) and legacy chipCloudChipRenderer.
func FindSortContinuation(browseData map[string]any, sortMode string) string {
	target := strings.ToLower(strings.TrimSpace(sortMode))
	if target != "popular" && target != "oldest" {
		return ""
	}

	var chipVMs []any
	FindAllByKey(browseData, "chipViewModel", &chipVMs)
	for _, raw := range chipVMs {
		chip := asMap(raw)
		if chip == nil {
			continue
		}
		label := strings.ToLower(strings.TrimSpace(asString(chip["text"])))
		if label == target {
			var cmds []any
			FindAllByKey(chip, "continuationCommand", &cmds)
			for _, cmd := range cmds {
				if tok := asString(asMap(cmd)["token"]); tok != "" {
					return tok
				}
			}
		}
		var listItems []any
		FindAllByKey(chip, "listItemViewModel", &listItems)
		for _, rawLI := range listItems {
			li := asMap(rawLI)
			if li == nil {
				continue
			}
			liTitle := strings.ToLower(strings.TrimSpace(ExtractText(li["title"])))
			if liTitle == target {
				var cmds []any
				FindAllByKey(li, "continuationCommand", &cmds)
				for _, cmd := range cmds {
					if tok := asString(asMap(cmd)["token"]); tok != "" {
						return tok
					}
				}
			}
		}
	}

	var legacyChips []any
	FindAllByKey(browseData, "chipCloudChipRenderer", &legacyChips)
	for _, raw := range legacyChips {
		chip := asMap(raw)
		if chip == nil {
			continue
		}
		label := strings.ToLower(strings.TrimSpace(ExtractText(chip["text"])))
		if label == target {
			if tok := asString(asMap(asMap(chip["navigationEndpoint"])["continuationCommand"])["token"]); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func ExtractMonetizationSignals(description string, externalLinks []map[string]string) map[string]any {
	descLower := strings.ToLower(description)
	allURLs := make([]string, 0, len(externalLinks)+4)
	seenURLs := make(map[string]struct{})

	addURL := func(u string) {
		cleaned := UnwrapYouTubeRedirect(strings.TrimRight(strings.TrimSpace(u), ".,;"))
		if cleaned == "" {
			return
		}
		if !strings.HasPrefix(cleaned, "http://") && !strings.HasPrefix(cleaned, "https://") && strings.Contains(cleaned, ".") {
			cleaned = "https://" + cleaned
		}
		if _, dup := seenURLs[cleaned]; !dup {
			seenURLs[cleaned] = struct{}{}
			allURLs = append(allURLs, cleaned)
		}
	}
	for _, lk := range externalLinks {
		if u := lk["url"]; u != "" {
			addURL(u)
		}
	}
	for _, m := range urlRegex.FindAllString(description, -1) {
		addURL(m)
	}

	emailSet := make(map[string]struct{})
	for _, e := range emailRegex.FindAllString(description, -1) {
		emailSet[e] = struct{}{}
	}
	emails := make([]string, 0, len(emailSet))
	for e := range emailSet {
		emails = append(emails, e)
	}
	sort.Strings(emails)

	sponsorDomains := []string{
		"nordvpn", "surfshark", "expressvpn", "squarespace", "brilliant.org",
		"audible", "skillshare", "incogni", "ground.news", "nebula.tv",
		"betterhelp", "factor75", "factormeals", "helixsleep", "athleticgreens",
		"drinkag1", "shopify.com/", "sentry.io", "hostinger", "aura.com",
		"delete.me", "spons",
	}
	merchDomains := []string{
		"teespring", "spring.com", "creator-spring", "bonfire.com", "fourthwall",
		"crowdmade", "dftba.com", "spreadshirt", "redbubble", "merch", "shop.", "store.",
	}
	patreonDomains := []string{
		"patreon.com", "ko-fi.com", "buymeacoffee.com", "subscribestar",
		"memberful", "kickstarter.com", "indiegogo.com", "floatplane.com",
	}
	affiliateDomains := []string{
		"amzn.to", "amazon.com", "amazon.", "kit.co", "geni.us",
		"shrsl.com", "rstyle.me", "howl.me", "magik.ly", "impact.com", "go.magik.ly",
	}
	courseDomains := []string{
		"gumroad.com", "teachable.com", "kajabi.com", "skool.com", "podia.com",
		"stan.store", "udemy.com", "coursera.org", "substack.com", "beehiiv.com",
		"convertkit.com", "maven.com", "circle.so",
	}

	sponsors := []string{}
	merch := []string{}
	patreon := []string{}
	affiliate := []string{}
	courses := []string{}

	containsAny := func(hay string, needles []string) bool {
		for _, n := range needles {
			if strings.Contains(hay, n) {
				return true
			}
		}
		return false
	}

	for _, u := range allURLs {
		ul := strings.ToLower(u)
		if containsAny(ul, sponsorDomains) {
			sponsors = append(sponsors, u)
		}
		if containsAny(ul, merchDomains) {
			merch = append(merch, u)
		}
		if containsAny(ul, patreonDomains) {
			patreon = append(patreon, u)
		}
		if containsAny(ul, affiliateDomains) {
			affiliate = append(affiliate, u)
		}
		if containsAny(ul, courseDomains) {
			courses = append(courses, u)
		}
	}

	var linkTitles []string
	for _, lk := range externalLinks {
		if t := strings.ToLower(lk["title"]); t != "" {
			linkTitles = append(linkTitles, t)
		}
	}
	combined := descLower + "\n" + strings.Join(linkTitles, " ")
	if len(sponsors) == 0 && sponsorTextRe.MatchString(combined) {
		sponsors = append(sponsors, "description_signal")
	}
	if len(merch) == 0 && merchTextRe.MatchString(combined) {
		merch = append(merch, "description_signal")
	}
	if len(patreon) == 0 && patreonTextRe.MatchString(combined) {
		patreon = append(patreon, "description_signal")
	}
	if len(affiliate) == 0 && affiliateTextRe.MatchString(combined) {
		affiliate = append(affiliate, "description_signal")
	}
	if len(courses) == 0 && courseTextRe.MatchString(combined) {
		courses = append(courses, "description_signal")
	}

	return map[string]any{
		"sponsors":        sponsors,
		"merch":           merch,
		"patreon":         patreon,
		"affiliate":       affiliate,
		"courses":         courses,
		"business_emails": emails,
		"links":           allURLs,
		"has_monetization": len(sponsors) > 0 || len(merch) > 0 || len(patreon) > 0 ||
			len(affiliate) > 0 || len(courses) > 0 || len(emails) > 0,
	}
}

func ExtractChaptersFromDescription(description string, duration *int64) []map[string]any {
	raw := make([]map[string]any, 0)
	for _, line := range strings.Split(description, "\n") {
		m := chapterLineRegex.FindStringSubmatch(line)
		if len(m) != 3 {
			continue
		}
		sec := ParseDurationText(m[1])
		if sec == nil {
			continue
		}
		title := strings.TrimSpace(m[2])
		if title == "" {
			continue
		}
		raw = append(raw, map[string]any{
			"title":      title,
			"start_time": *sec,
			"end_time":   nil,
		})
	}
	if len(raw) < 2 {
		return []map[string]any{}
	}
	filtered := make([]map[string]any, 0, len(raw))
	lastT := int64(-1)
	for _, ch := range raw {
		st := ch["start_time"].(int64)
		if st > lastT {
			filtered = append(filtered, ch)
			lastT = st
		}
	}
	if len(filtered) < 2 {
		return []map[string]any{}
	}
	for i := range filtered {
		if i+1 < len(filtered) {
			filtered[i]["end_time"] = filtered[i+1]["start_time"]
		} else if duration != nil && *duration >= filtered[i]["start_time"].(int64) {
			filtered[i]["end_time"] = *duration
		}
	}
	return filtered
}

func ParseStoryboardSpec(spec string, duration *int64) []map[string]any {
	if spec == "" || !strings.Contains(spec, "|") {
		return []map[string]any{}
	}
	parts := strings.Split(spec, "|")
	baseURL := parts[0]
	levels := make([]map[string]any, 0, len(parts)-1)
	for levelIdx, rawLevel := range parts[1:] {
		fields := strings.Split(rawLevel, "#")
		if len(fields) < 8 {
			continue
		}
		width, err1 := strconv.Atoi(fields[0])
		height, err2 := strconv.Atoi(fields[1])
		frameCount, err3 := strconv.Atoi(fields[2])
		cols, err4 := strconv.Atoi(fields[3])
		rows, err5 := strconv.Atoi(fields[4])
		intervalMs, err6 := strconv.Atoi(fields[5])
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			continue
		}
		sheetTmpl := fields[6]
		sigh := fields[7]

		framesPerSheet := cols * rows
		if framesPerSheet < 1 {
			framesPerSheet = 1
		}
		if intervalMs <= 0 && duration != nil && *duration > 0 && frameCount > 0 {
			intervalMs = int(math.Round(float64(*duration)*1000.0 / float64(frameCount)))
		}
		var fps *float64
		if intervalMs > 0 {
			v := math.Round((1000.0/float64(intervalMs))*10000) / 10000
			fps = &v
		}
		sheetCount := int(math.Ceil(float64(frameCount) / float64(framesPerSheet)))
		if sheetCount < 1 {
			sheetCount = 1
		}
		if sheetCount > 500 {
			sheetCount = 500
		}

		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		sheetURLs := make([]string, 0, sheetCount)
		for si := 0; si < sheetCount; si++ {
			name := strings.ReplaceAll(sheetTmpl, "$M", strconv.Itoa(si))
			u := strings.ReplaceAll(baseURL, "$L", strconv.Itoa(levelIdx))
			u = strings.ReplaceAll(u, "$N", name) + sep + "sigh=" + sigh
			sheetURLs = append(sheetURLs, u)
		}

		levels = append(levels, map[string]any{
			"level":       levelIdx,
			"width":       width,
			"height":      height,
			"cols":        cols,
			"rows":        rows,
			"frame_count": frameCount,
			"sheet_count": sheetCount,
			"interval_ms": intervalMs,
			"fps":         fps,
			"sheet_urls":  sheetURLs,
		})
	}
	return levels
}

func ParseExternalLinksFromAbout(aboutVM map[string]any) []map[string]string {
	links := make([]map[string]string, 0)
	for _, raw := range asSlice(aboutVM["links"]) {
		vm := asMap(asMap(raw)["channelExternalLinkViewModel"])
		if vm == nil {
			continue
		}
		title := ExtractText(vm["title"])
		displayURL := ExtractText(vm["link"])
		realURL := ""
		for _, r := range asSlice(asMap(vm["link"])["commandRuns"]) {
			cmd := asMap(asMap(asMap(r)["onTap"])["innertubeCommand"])
			u := asString(asMap(cmd["urlEndpoint"])["url"])
			if u == "" {
				u = asString(asMap(asMap(cmd["commandMetadata"])["webCommandMetadata"])["url"])
			}
			if u != "" {
				realURL = UnwrapYouTubeRedirect(u)
				break
			}
		}
		if realURL == "" && displayURL != "" {
			if strings.HasPrefix(displayURL, "http") {
				realURL = displayURL
			} else {
				realURL = "https://" + displayURL
			}
		}
		if realURL != "" {
			lbl := title
			if lbl == "" {
				lbl = displayURL
			}
			links = append(links, map[string]string{"title": lbl, "url": realURL})
		}
	}
	return links
}

func ParseBackstagePost(bpr map[string]any) map[string]any {
	postID := asString(bpr["postId"])
	if postID == "" {
		return nil
	}
	author := ExtractText(bpr["authorText"])
	text := ExtractText(bpr["contentText"])
	pubText := ExtractText(bpr["publishedTimeText"])
	likesText := ExtractText(bpr["voteCount"])

	var commentCount *int64
	replyBtn := asMap(asMap(asMap(asMap(bpr["actionButtons"])["commentActionButtonsRenderer"])["replyButton"])["buttonRenderer"])
	if replyBtn != nil {
		commentCount = ParseAbbreviatedNumber(ExtractText(replyBtn["text"]))
	}

	images := []string{}
	var videoID *string
	pollChoices := []map[string]any{}

	if att := asMap(bpr["backstageAttachment"]); att != nil {
		if imgR := asMap(att["backstageImageRenderer"]); imgR != nil && imgR["image"] != nil {
			if u := BestThumbnailURL(imgR["image"], ""); u != nil {
				images = append(images, *u)
			}
		}
		for _, entry := range asSlice(asMap(att["postMultiImageRenderer"])["images"]) {
			if u := BestThumbnailURL(asMap(asMap(entry)["backstageImageRenderer"])["image"], ""); u != nil {
				images = append(images, *u)
			}
		}
		if vr := asMap(att["videoRenderer"]); vr != nil {
			if vid := asString(vr["videoId"]); vid != "" {
				videoID = &vid
			}
		}
		if poll := asMap(att["pollRenderer"]); poll != nil {
			for _, ch := range asSlice(poll["choices"]) {
				if cm := asMap(ch); cm != nil {
					pollChoices = append(pollChoices, map[string]any{
						"text":            ExtractText(cm["text"]),
						"vote_percentage": strPtrOrNil(ExtractText(cm["votePercentageIfSelected"])),
					})
				}
			}
		}
	}

	return map[string]any{
		"post_id":        postID,
		"author":         strPtrOrNil(author),
		"text":           text,
		"published_text": strPtrOrNil(pubText),
		"likes":          ParseAbbreviatedNumber(likesText),
		"likes_text":     strPtrOrNil(likesText),
		"comment_count":  commentCount,
		"images":         images,
		"video_id":       videoID,
		"poll_choices":   pollChoices,
		"url":            YouTubeOrigin + "/post/" + postID,
	}
}

func ParseNextVideoEnrichment(nextData map[string]any) map[string]any {
	var commentCount, likes *int64
	chapters := make([]map[string]any, 0)

	var epHeaders []any
	FindAllByKey(nextData, "engagementPanelTitleHeaderRenderer", &epHeaders)
	for _, raw := range epHeaders {
		h := asMap(raw)
		if h == nil {
			continue
		}
		if strings.Contains(strings.ToLower(ExtractText(h["title"])), "comment") {
			if cc := ParseAbbreviatedNumber(ExtractText(h["contextualInfo"])); cc != nil {
				commentCount = cc
				break
			}
		}
	}
	if commentCount == nil {
		var ceps []any
		FindAllByKey(nextData, "commentsEntryPointHeaderRenderer", &ceps)
		for _, raw := range ceps {
			if c := asMap(raw); c != nil {
				if cc := ParseAbbreviatedNumber(ExtractText(c["commentCount"])); cc != nil {
					commentCount = cc
					break
				}
			}
		}
	}

	var markers []any
	FindAllByKey(nextData, "macroMarkersListItemRenderer", &markers)
	seenStarts := make(map[int64]struct{})
	for _, raw := range markers {
		m := asMap(raw)
		if m == nil {
			continue
		}
		title := ExtractText(m["title"])
		startS := ParseDurationText(ExtractText(m["timeDescription"]))
		if title != "" && startS != nil {
			if _, dup := seenStarts[*startS]; !dup {
				seenStarts[*startS] = struct{}{}
				chapters = append(chapters, map[string]any{
					"title":      title,
					"start_time": *startS,
					"end_time":   nil,
				})
			}
		}
	}
	sort.Slice(chapters, func(i, j int) bool {
		return chapters[i]["start_time"].(int64) < chapters[j]["start_time"].(int64)
	})
	for i := 0; i+1 < len(chapters); i++ {
		chapters[i]["end_time"] = chapters[i+1]["start_time"]
	}

	var likeBtns []any
	FindAllByKey(nextData, "likeButtonViewModel", &likeBtns)
	for _, raw := range likeBtns {
		lb := asMap(raw)
		if lb == nil {
			continue
		}
		btn := asMap(asMap(asMap(asMap(lb["toggleButtonViewModel"])["toggleButtonViewModel"])["defaultButtonViewModel"])["buttonViewModel"])
		a11y := asString(btn["accessibilityText"])
		if strings.Contains(strings.ToLower(a11y), "like") {
			if parsed := ParseAbbreviatedNumber(a11y); parsed != nil {
				likes = parsed
				break
			}
		}
	}

	var dateText string
	var primInfos []any
	FindAllByKey(nextData, "videoPrimaryInfoRenderer", &primInfos)
	for _, raw := range primInfos {
		if pi := asMap(raw); pi != nil {
			if dt := ExtractText(pi["dateText"]); dt != "" {
				dateText = dt
				break
			}
		}
	}

	return map[string]any{
		"comment_count": commentCount,
		"likes":         likes,
		"chapters":      chapters,
		"date_text":     strPtrOrNil(dateText),
	}
}

func ParseCommentEntityPayload(payload map[string]any) map[string]any {
	props := asMap(payload["properties"])
	cid := asString(props["commentId"])
	if cid == "" {
		return nil
	}
	author := asMap(payload["author"])
	toolbar := asMap(payload["toolbar"])
	likesText := strings.TrimSpace(asString(toolbar["likeCountNotliked"]))
	if likesText == "" {
		likesText = strings.TrimSpace(asString(toolbar["likeCountLiked"]))
	}
	replyCountText := strings.TrimSpace(asString(toolbar["replyCount"]))
	likesNum := int64(0)
	if n := ParseAbbreviatedNumber(likesText); n != nil {
		likesNum = *n
	}
	replyNum := int64(0)
	if n := ParseAbbreviatedNumber(replyCountText); n != nil {
		replyNum = *n
	}
	if likesText == "" {
		likesText = "0"
	}
	return map[string]any{
		"comment_id":        cid,
		"author":            asString(author["displayName"]),
		"author_channel_id": strPtrOrNil(asString(author["channelId"])),
		"author_avatar":     strPtrOrNil(asString(author["avatarThumbnailUrl"])),
		"is_creator":        asBool(author["isCreator"]),
		"is_verified":       asBool(author["isVerified"]),
		"is_pinned":         false,
		"is_hearted":        asString(toolbar["heartActiveTooltip"]) != "",
		"text":              ExtractText(props["content"]),
		"published_text":    asString(props["publishedTime"]),
		"likes":             likesNum,
		"likes_text":        likesText,
		"reply_count":       replyNum,
		"replies":           []map[string]any{},
	}
}

func ExtractCommentsFromNextPage(pageData map[string]any) ([]map[string]any, map[string]string, string) {
	byID := make(map[string]map[string]any)
	orderedIDs := make([]string, 0, 24)

	muts := asSlice(asMap(asMap(pageData["frameworkUpdates"])["entityBatchUpdate"])["mutations"])
	for _, m := range muts {
		cep := asMap(asMap(asMap(m)["payload"])["commentEntityPayload"])
		if cep == nil {
			continue
		}
		if parsed := ParseCommentEntityPayload(cep); parsed != nil {
			cid := asString(parsed["comment_id"])
			if _, exists := byID[cid]; !exists {
				orderedIDs = append(orderedIDs, cid)
			}
			byID[cid] = parsed
		}
	}

	var legacy []any
	FindAllByKey(pageData, "commentRenderer", &legacy)
	for _, raw := range legacy {
		cr := asMap(raw)
		if cr == nil {
			continue
		}
		cid := asString(cr["commentId"])
		if cid == "" {
			continue
		}
		if _, exists := byID[cid]; exists {
			continue
		}
		likesText := ExtractText(cr["voteCount"])
		likesNum := int64(0)
		if n := ParseAbbreviatedNumber(likesText); n != nil {
			likesNum = *n
		}
		if likesText == "" {
			likesText = "0"
		}
		replyCount, _ := asInt(cr["replyCount"])
		byID[cid] = map[string]any{
			"comment_id":        cid,
			"author":            ExtractText(cr["authorText"]),
			"author_channel_id": strPtrOrNil(asString(asMap(asMap(cr["authorEndpoint"])["browseEndpoint"])["browseId"])),
			"author_avatar":     BestThumbnailURL(cr["authorThumbnail"], ""),
			"is_creator":        asBool(cr["authorIsChannelOwner"]),
			"is_verified":       false,
			"is_pinned":         cr["pinnedCommentBadge"] != nil,
			"is_hearted":        asMap(asMap(cr["actionButtons"])["commentActionButtonsRenderer"])["creatorHeart"] != nil,
			"text":              ExtractText(cr["contentText"]),
			"published_text":    ExtractText(cr["publishedTimeText"]),
			"likes":             likesNum,
			"likes_text":        likesText,
			"reply_count":       replyCount,
			"replies":           []map[string]any{},
		}
		orderedIDs = append(orderedIDs, cid)
	}

	replyTokens := make(map[string]string)
	nextPageToken := ""
	for _, rawEP := range asSlice(pageData["onResponseReceivedEndpoints"]) {
		ep := asMap(rawEP)
		if ep == nil {
			continue
		}
		contItems := asSlice(asMap(ep["reloadContinuationItemsCommand"])["continuationItems"])
		if len(contItems) == 0 {
			contItems = asSlice(asMap(ep["appendContinuationItemsAction"])["continuationItems"])
		}
		for _, rawItem := range contItems {
			item := asMap(rawItem)
			if item == nil {
				continue
			}
			if cir := asMap(item["continuationItemRenderer"]); cir != nil {
				if tok := asString(asMap(asMap(cir["continuationEndpoint"])["continuationCommand"])["token"]); tok != "" {
					nextPageToken = tok
				}
				continue
			}
			ctr := asMap(item["commentThreadRenderer"])
			if ctr == nil {
				continue
			}
			cvm := asMap(asMap(ctr["commentViewModel"])["commentViewModel"])
			cid := asString(cvm["commentId"])
			if cid == "" {
				cid = asString(asMap(asMap(ctr["comment"])["commentRenderer"])["commentId"])
			}
			if cObj, ok := byID[cid]; ok {
				if cvm["pinnedText"] != nil {
					cObj["is_pinned"] = true
				}
				if repR := asMap(asMap(ctr["replies"])["commentRepliesRenderer"]); repR != nil {
					if rtoks := ExtractContinuationTokens(repR); len(rtoks) > 0 {
						replyTokens[cid] = rtoks[0]
					}
				}
			}
		}
	}

	ordered := make([]map[string]any, 0, len(orderedIDs))
	for _, cid := range orderedIDs {
		if c, ok := byID[cid]; ok {
			ordered = append(ordered, c)
		}
	}
	return ordered, replyTokens, nextPageToken
}

type CaptionSegment struct {
	Start    float64 `json:"start"`
	Duration float64 `json:"duration"`
	End      float64 `json:"end"`
	Text     string  `json:"text"`
}

func round3(v float64) float64 {
	return math.Round(v*1000.0) / 1000.0
}

func cleanCaptionText(s string) string {
	unesc := html.UnescapeString(s)
	return strings.TrimSpace(whitespaceRegex.ReplaceAllString(unesc, " "))
}

// ParseTimedtextPayload parses YouTube timedtext in JSON3, SRV3 XML (<p t=".." d=".."> with nested <s>), or legacy XML (<text start=".." dur="..">).
func ParseTimedtextPayload(raw string) []CaptionSegment {
	s := strings.TrimSpace(raw)
	if s == "" {
		return []CaptionSegment{}
	}

	if strings.HasPrefix(s, "{") {
		var payload struct {
			Events []struct {
				TStartMs    float64 `json:"tStartMs"`
				DDurationMs float64 `json:"dDurationMs"`
				Segs        []struct {
					UTF8 string `json:"utf8"`
				} `json:"segs"`
			} `json:"events"`
		}
		if err := json.Unmarshal([]byte(s), &payload); err != nil {
			return []CaptionSegment{}
		}
		segs := make([]CaptionSegment, 0, len(payload.Events))
		for _, ev := range payload.Events {
			if len(ev.Segs) == 0 {
				continue
			}
			var b strings.Builder
			for _, sg := range ev.Segs {
				b.WriteString(sg.UTF8)
			}
			line := cleanCaptionText(b.String())
			if line == "" {
				continue
			}
			startS := round3(ev.TStartMs / 1000.0)
			durS := round3(ev.DDurationMs / 1000.0)
			segs = append(segs, CaptionSegment{
				Start:    startS,
				Duration: durS,
				End:      round3(startS + durS),
				Text:     line,
			})
		}
		return segs
	}

	// Streaming XML decoder handles SRV3 (<p t=".." d=".."> with nested <s>) and legacy (<text start=".." dur="..">)
	dec := xml.NewDecoder(strings.NewReader(s))
	dec.Strict = false

	pSegs := make([]CaptionSegment, 0, 64)
	tSegs := make([]CaptionSegment, 0, 64)

	var inTag string
	var curAttrT, curAttrD string
	var textBuf strings.Builder
	depth := 0

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if inTag == "" && (name == "p" || name == "text") {
				inTag = name
				depth = 1
				textBuf.Reset()
				curAttrT = ""
				curAttrD = ""
				for _, a := range t.Attr {
					an := strings.ToLower(a.Name.Local)
					if name == "p" {
						if an == "t" {
							curAttrT = a.Value
						} else if an == "d" {
							curAttrD = a.Value
						}
					} else {
						if an == "start" {
							curAttrT = a.Value
						} else if an == "dur" {
							curAttrD = a.Value
						}
					}
				}
			} else if inTag != "" {
				depth++
			}
		case xml.CharData:
			if inTag != "" {
				textBuf.Write(t)
			}
		case xml.EndElement:
			if inTag != "" {
				depth--
				if depth <= 0 {
					line := cleanCaptionText(textBuf.String())
					if line != "" {
						if inTag == "p" {
							tMs, err1 := strconv.ParseFloat(defaultZero(curAttrT), 64)
							dMs, err2 := strconv.ParseFloat(defaultZero(curAttrD), 64)
							if err1 == nil && err2 == nil {
								startS := round3(tMs / 1000.0)
								durS := round3(dMs / 1000.0)
								pSegs = append(pSegs, CaptionSegment{
									Start:    startS,
									Duration: durS,
									End:      round3(startS + durS),
									Text:     line,
								})
							}
						} else {
							st, err1 := strconv.ParseFloat(defaultZero(curAttrT), 64)
							du, err2 := strconv.ParseFloat(defaultZero(curAttrD), 64)
							if err1 == nil && err2 == nil {
								startS := round3(st)
								durS := round3(du)
								tSegs = append(tSegs, CaptionSegment{
									Start:    startS,
									Duration: durS,
									End:      round3(startS + durS),
									Text:     line,
								})
							}
						}
					}
					inTag = ""
				}
			}
		}
	}

	if len(pSegs) > 0 {
		return pSegs
	}
	return tSegs
}

func defaultZero(s string) string {
	if strings.TrimSpace(s) == "" {
		return "0"
	}
	return strings.TrimSpace(s)
}

func ChooseCaptionTrack(tracks []map[string]any, language string, preferManual bool) map[string]any {
	reqLow := strings.ToLower(strings.TrimSpace(language))
	if reqLow == "" {
		reqLow = "en"
	}
	baseLow := strings.SplitN(reqLow, "-", 2)[0]

	matchScore := func(code string) int {
		cl := strings.ToLower(strings.TrimSpace(code))
		if cl == reqLow {
			return 2
		}
		if strings.SplitN(cl, "-", 2)[0] == baseLow {
			return 1
		}
		return 0
	}

	cands := make([]map[string]any, 0, len(tracks))
	for _, tr := range tracks {
		if matchScore(asString(tr["languageCode"])) > 0 {
			cands = append(cands, tr)
		}
	}
	if len(cands) > 0 {
		sort.SliceStable(cands, func(i, j int) bool {
			si := matchScore(asString(cands[i]["languageCode"]))
			sj := matchScore(asString(cands[j]["languageCode"]))
			gi := 0
			if asString(cands[i]["kind"]) == "asr" {
				gi = 1
			}
			gj := 0
			if asString(cands[j]["kind"]) == "asr" {
				gj = 1
			}
			if preferManual {
				if gi != gj {
					return gi < gj
				}
				return si > sj
			}
			if si != sj {
				return si > sj
			}
			return gi < gj
		})
		return cands[0]
	}

	if reqLow == "any" && len(tracks) > 0 {
		ordered := append([]map[string]any(nil), tracks...)
		sort.SliceStable(ordered, func(i, j int) bool {
			gi := asString(ordered[i]["kind"]) == "asr"
			gj := asString(ordered[j]["kind"]) == "asr"
			return !gi && gj
		})
		return ordered[0]
	}
	return nil
}
