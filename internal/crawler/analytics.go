package crawler

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

var (
	relTimeRe = regexp.MustCompile(`(?i)(\d+)\s*(second|sec|s|minute|min|m|hour|hr|h|day|d|week|wk|w|month|mo|year|yr|y)s?\s*ago`)
	numTokRe  = regexp.MustCompile(`\b\d+(?:[.,]\d+)?[KMBkmb]?\b`)
	moneyRe   = regexp.MustCompile(`\$\s*\d+(?:[.,]\d+)?[KMBkmb]?`)
	yearRe    = regexp.MustCompile(`\b(19|20)\d{2}\b`)
	nonWordRe = regexp.MustCompile(`[^\p{L}\p{N}\s\[\]\?]+`)
	wsRe      = regexp.MustCompile(`\s+`)
)

var unitHours = map[string]float64{
	"second": 1.0 / 3600.0,
	"sec":    1.0 / 3600.0,
	"s":      1.0 / 3600.0,
	"minute": 1.0 / 60.0,
	"min":    1.0 / 60.0,
	"m":      1.0 / 60.0,
	"hour":   1.0,
	"hr":     1.0,
	"h":      1.0,
	"day":    24.0,
	"d":      24.0,
	"week":   168.0,
	"wk":     168.0,
	"w":      168.0,
	"month":  720.0,
	"mo":     720.0,
	"year":   8760.0,
	"yr":     8760.0,
	"y":      8760.0,
}

func ParseRelativePublishedTime(publishedText string, now time.Time) (*time.Time, float64) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	s := strings.TrimSpace(publishedText)
	if s == "" {
		return nil, 720.0
	}
	m := relTimeRe.FindStringSubmatch(s)
	if len(m) != 3 {
		return nil, 720.0
	}
	amount, err := strconv.ParseFloat(m[1], 64)
	if err != nil || amount <= 0 {
		return nil, 720.0
	}
	uh, ok := unitHours[strings.ToLower(m[2])]
	if !ok {
		uh = 24.0
	}
	ageHours := amount * uh
	if ageHours < 1.0 {
		ageHours = 1.0
	}
	pub := now.Add(-time.Duration(ageHours * float64(time.Hour))).UTC()
	return &pub, ageHours
}

func ComputeTrimmedMedian(views []int64, trimRatio float64) int64 {
	positives := make([]int64, 0, len(views))
	for _, v := range views {
		if v > 0 {
			positives = append(positives, v)
		}
	}
	if len(positives) == 0 {
		return 0
	}
	sort.Slice(positives, func(i, j int) bool { return positives[i] < positives[j] })
	n := len(positives)
	if n >= 10 && trimRatio > 0 {
		trim := int(float64(n) * trimRatio)
		if trim < 1 {
			trim = 1
		}
		if n-2*trim >= 3 {
			positives = positives[trim : n-trim]
		}
	}
	m := len(positives)
	if m%2 == 1 {
		return positives[m/2]
	}
	return int64(math.Round(float64(positives[m/2-1]+positives[m/2]) / 2.0))
}

func ExtractTitleFormat(title string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return "[X]"
	}
	low := strings.ToLower(t)

	// Normalize common high-signal YouTube title archetypes
	switch {
	case strings.HasPrefix(low, "how to "):
		return "How to [X]"
	case strings.HasPrefix(low, "how "):
		return "How [X]"
	case strings.HasPrefix(low, "why "):
		return "Why [X]"
	case strings.HasPrefix(low, "what if "):
		return "What If [X]"
	case strings.HasPrefix(low, "what "):
		return "What [X]"
	case strings.HasPrefix(low, "i tried "):
		return "I Tried [X]"
	case strings.HasPrefix(low, "i built "):
		return "I Built [X]"
	case strings.HasPrefix(low, "i spent "):
		return "I Spent [N] [X]"
	case strings.HasPrefix(low, "i tested "):
		return "I Tested [X]"
	case strings.HasPrefix(low, "stop "):
		return "Stop [X]"
	case strings.HasPrefix(low, "don't ") || strings.HasPrefix(low, "do not "):
		return "Don't [X]"
	case strings.HasPrefix(low, "the truth about "):
		return "The Truth About [X]"
	case strings.HasPrefix(low, "the real reason "):
		return "The Real Reason [X]"
	case strings.HasPrefix(low, "the "):
		if strings.Contains(low, " explained") {
			return "The [X] Explained"
		}
		if strings.Contains(low, " of ") {
			return "The [X] of [Y]"
		}
		return "The [X]"
	}

	if moneyRe.MatchString(t) {
		if strings.Contains(low, " vs ") || strings.Contains(low, " vs. ") {
			return "[$N] vs [$N] [X]"
		}
		return "[$N] [X]"
	}
	if strings.Contains(low, " vs ") || strings.Contains(low, " vs. ") {
		return "[X] vs [Y]"
	}
	if strings.HasSuffix(low, " explained") || strings.Contains(low, " explained:") || strings.Contains(low, " explained |") {
		return "[X] Explained"
	}
	if strings.HasPrefix(low, "top ") && numTokRe.MatchString(low) {
		return "Top [N] [X]"
	}
	// Leading number listicle (e.g. "7 Habits...", "10 Best...")
	words := strings.Fields(t)
	if len(words) >= 2 && numTokRe.MatchString(words[0]) {
		return "[N] [X]"
	}
	if strings.HasSuffix(t, "?") {
		return "[Question]?"
	}
	if yearRe.MatchString(t) {
		return "[X] in [Year]"
	}
	cleaned := wsRe.ReplaceAllString(nonWordRe.ReplaceAllString(t, " "), " ")
	if len(strings.Fields(cleaned)) <= 4 {
		return "[Short Hook]"
	}
	return "[X]"
}

type NicheSpec struct {
	Slug           string
	Name           string
	Category       string
	TypicalRPMLow  float64
	TypicalRPMHigh float64
	SeedQueries    []string
	SubNiches      []string
}

type ScoredChannel struct {
	ChannelID           string
	Handle              string
	Title               string
	Format              string
	NicheSlug           string
	Subscribers         int64
	TotalViews          int64
	VideoCount          int64
	AvgViews30d         int64
	MedianViews30d      int64
	Views24hDelta       int64
	Views48hDelta       int64
	Subs7dDelta         int64
	EstMonthlyRevLow    float64
	EstMonthlyRevHigh   float64
	MonetizationMethods []map[string]any
	TitleFormats        []map[string]any
	Country             string
	AvatarURL           string
}

type ScoredVideo struct {
	VideoID            string
	ChannelID          string
	Title              string
	IsShort            bool
	DurationS          int64
	Views              int64
	Likes              int64
	PublishedAt        *time.Time
	ViewsPerHour       float64
	ViewsPerDay        float64
	ChannelMedianViews int64
	OutlierScore       float64
	TitleFormat        string
	NicheSlug          string
	ThumbnailURL       string
}

func ScoreChannelAndVideos(
	channelID, handle, title, country, avatarURL string,
	subscribers, totalViews, videoCount int64,
	monetizationSignals map[string]any,
	rawVideos []map[string]any,
	niche NicheSpec,
	now time.Time,
) (ScoredChannel, []ScoredVideo) {
	if now.IsZero() {
		now = time.Now().UTC()
	}

	allViews := make([]int64, 0, len(rawVideos))
	longViews := make([]int64, 0, len(rawVideos))
	shortViews := make([]int64, 0, len(rawVideos))

	shortCount := 0
	nonLiveCount := 0
	for _, v := range rawVideos {
		if isLive, _ := v["is_live"].(bool); isLive {
			continue
		}
		nonLiveCount++
		views := extractInt64(v["views"])
		isShort := extractBool(v["is_short"])
		dur := extractInt64(v["duration"])
		if !isShort && dur > 0 && dur <= 61 && strings.Contains(strings.ToLower(extractStr(v["title"])), "#shorts") {
			isShort = true
		}
		if isShort {
			shortCount++
			shortViews = append(shortViews, views)
		} else {
			longViews = append(longViews, views)
		}
		allViews = append(allViews, views)
	}

	overallMedian := ComputeTrimmedMedian(allViews, 0.1)
	longMedian := ComputeTrimmedMedian(longViews, 0.1)
	shortMedian := ComputeTrimmedMedian(shortViews, 0.1)

	var sumViews int64
	posCount := int64(0)
	for _, v := range allViews {
		if v > 0 {
			sumViews += v
			posCount++
		}
	}
	avgViews := int64(0)
	if posCount > 0 {
		avgViews = sumViews / posCount
	}

	fmtClass := "longform"
	if nonLiveCount > 0 {
		ratio := float64(shortCount) / float64(nonLiveCount)
		if ratio >= 0.75 {
			fmtClass = "shorts"
		} else if ratio >= 0.25 {
			fmtClass = "mixed"
		}
	}

	scoredVideos := make([]ScoredVideo, 0, len(rawVideos))
	type tfAgg struct {
		count      int
		sumOutlier float64
		sumViews   int64
	}
	tfStats := make(map[string]*tfAgg)

	totalViewsPerHourRecent := 0.0
	for _, v := range rawVideos {
		vid := extractStr(v["id"])
		if vid == "" {
			continue
		}
		vTitle := TruncateUTF8(extractStr(v["title"]), 500)
		views := extractInt64(v["views"])
		dur := extractInt64(v["duration"])
		isShort := extractBool(v["is_short"])
		if !isShort && dur > 0 && dur <= 61 && strings.Contains(strings.ToLower(vTitle), "#shorts") {
			isShort = true
		}

		pubAt, ageHours := ParseRelativePublishedTime(extractStr(v["published_text"]), now)
		vph := 0.0
		if views > 0 && ageHours > 0 {
			vph = math.Round((float64(views)/ageHours)*100) / 100
		}
		vpd := math.Round(vph*24.0*100) / 100
		if ageHours <= 720.0 {
			totalViewsPerHourRecent += vph
		}

		baseline := overallMedian
		if isShort && shortMedian > 0 {
			baseline = shortMedian
		} else if !isShort && longMedian > 0 {
			baseline = longMedian
		}
		outlier := 0.0
		if baseline > 0 && views > 0 {
			outlier = math.Round((float64(views)/float64(baseline))*100) / 100
		}

		tf := ExtractTitleFormat(vTitle)
		agg, exists := tfStats[tf]
		if !exists {
			agg = &tfAgg{}
			tfStats[tf] = agg
		}
		agg.count++
		agg.sumOutlier += outlier
		agg.sumViews += views

		thumb := extractStr(v["thumbnail"])
		if thumb == "" {
			thumb = "https://i.ytimg.com/vi/" + vid + "/hqdefault.jpg"
		}

		scoredVideos = append(scoredVideos, ScoredVideo{
			VideoID:            vid,
			ChannelID:          channelID,
			Title:              vTitle,
			IsShort:            isShort,
			DurationS:          dur,
			Views:              views,
			Likes:              0,
			PublishedAt:        pubAt,
			ViewsPerHour:       vph,
			ViewsPerDay:        vpd,
			ChannelMedianViews: baseline,
			OutlierScore:       outlier,
			TitleFormat:        tf,
			NicheSlug:          niche.Slug,
			ThumbnailURL:       thumb,
		})
	}

	// Build top title_formats summary JSONB
	type tfRow struct {
		pattern string
		agg     *tfAgg
	}
	tfList := make([]tfRow, 0, len(tfStats))
	for p, a := range tfStats {
		if p == "[X]" && len(tfStats) > 3 {
			continue
		}
		tfList = append(tfList, tfRow{pattern: p, agg: a})
	}
	sort.Slice(tfList, func(i, j int) bool {
		if tfList[i].agg.count != tfList[j].agg.count {
			return tfList[i].agg.count > tfList[j].agg.count
		}
		return tfList[i].agg.sumOutlier > tfList[j].agg.sumOutlier
	})
	topFormats := make([]map[string]any, 0, 8)
	for i, item := range tfList {
		if i >= 8 {
			break
		}
		topFormats = append(topFormats, map[string]any{
			"pattern":           item.pattern,
			"count":             item.agg.count,
			"avg_outlier_score": math.Round((item.agg.sumOutlier/float64(item.agg.count))*100) / 100,
			"avg_views":         item.agg.sumViews / int64(item.agg.count),
		})
	}

	// Estimate velocity deltas & monthly AdSense revenue from recent upload velocity + niche RPM
	views24h := int64(math.Round(totalViewsPerHourRecent * 24.0))
	if views24h == 0 && overallMedian > 0 {
		views24h = overallMedian / 15
	}
	views48h := views24h * 2
	subs7d := int64(math.Round(float64(views24h*7) * 0.008))

	rpmLow := niche.TypicalRPMLow
	rpmHigh := niche.TypicalRPMHigh
	if rpmLow <= 0 {
		rpmLow = 2.5
	}
	if rpmHigh <= 0 {
		rpmHigh = 8.0
	}
	if fmtClass == "shorts" {
		rpmLow = 0.04
		rpmHigh = 0.18
	}
	estMonthlyViews := float64(views24h) * 30.0
	revLow := math.Round((estMonthlyViews/1000.0)*rpmLow*100) / 100
	revHigh := math.Round((estMonthlyViews/1000.0)*rpmHigh*100) / 100

	monMethods := buildMonetizationMethods(monetizationSignals)

	ch := ScoredChannel{
		ChannelID:           channelID,
		Handle:              handle,
		Title:               title,
		Format:              fmtClass,
		NicheSlug:           niche.Slug,
		Subscribers:         subscribers,
		TotalViews:          totalViews,
		VideoCount:          videoCount,
		AvgViews30d:         avgViews,
		MedianViews30d:      overallMedian,
		Views24hDelta:       views24h,
		Views48hDelta:       views48h,
		Subs7dDelta:         subs7d,
		EstMonthlyRevLow:    revLow,
		EstMonthlyRevHigh:   revHigh,
		MonetizationMethods: monMethods,
		TitleFormats:        topFormats,
		Country:             country,
		AvatarURL:           avatarURL,
	}
	return ch, scoredVideos
}

func buildMonetizationMethods(signals map[string]any) []map[string]any {
	out := make([]map[string]any, 0, 6)
	if len(signals) == 0 {
		return out
	}
	mapping := []struct {
		key   string
		label string
	}{
		{"sponsors", "Sponsorships"},
		{"merch", "Merchandise"},
		{"patreon", "Memberships / Patreon"},
		{"affiliate", "Affiliate Links"},
		{"courses", "Courses / Digital Products"},
		{"business_emails", "Brand Deals / Inquiries"},
	}
	for _, m := range mapping {
		raw, ok := signals[m.key]
		if !ok || raw == nil {
			continue
		}
		var ev []string
		switch x := raw.(type) {
		case []string:
			ev = x
		case []any:
			for _, it := range x {
				if s, ok := it.(string); ok && s != "" {
					ev = append(ev, s)
				}
			}
		}
		if len(ev) > 0 {
			if len(ev) > 5 {
				ev = ev[:5]
			}
			out = append(out, map[string]any{
				"method":   m.key,
				"label":    m.label,
				"evidence": ev,
			})
		}
	}
	return out
}

func extractInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case *int64:
		if x != nil {
			return *x
		}
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func extractBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func extractStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case *string:
		if x != nil {
			return *x
		}
	}
	return ""
}
