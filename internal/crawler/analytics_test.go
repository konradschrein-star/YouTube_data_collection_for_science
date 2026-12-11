package crawler

import (
	"testing"
	"time"
)

func TestTrimmedMedianAndOutlierScoring(t *testing.T) {
	views := []int64{1000, 10000, 12000, 15000, 14000, 13000, 11000, 16000, 14500, 5000000}
	med := ComputeTrimmedMedian(views, 0.1)
	if med < 12000 || med > 15000 {
		t.Fatalf("expected trimmed median near 13500, got %d", med)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	pub, ageH := ParseRelativePublishedTime("3 days ago", now)
	if pub == nil || ageH != 72.0 {
		t.Fatalf("expected 72h age, got pub=%v age=%v", pub, ageH)
	}

	if got := ExtractTitleFormat("How One River Built Egypt"); got != "How [X]" {
		t.Fatalf("title format mismatch: %q", got)
	}
	if got := ExtractTitleFormat("7 Habits That Changed My Life"); got != "[N] [X]" {
		t.Fatalf("listicle format mismatch: %q", got)
	}

	v1 := int64(100000)
	v2 := int64(20000)
	v3 := int64(25000)
	d1 := int64(600)
	p1 := "2 days ago"
	p2 := "2 weeks ago"
	rawVids := []map[string]any{
		{"id": "vid00000001", "title": "How AI Agents Work", "views": &v1, "duration": &d1, "published_text": &p1, "is_short": false, "is_live": false},
		{"id": "vid00000002", "title": "Why Go Beats Python", "views": &v2, "duration": &d1, "published_text": &p2, "is_short": false, "is_live": false},
		{"id": "vid00000003", "title": "How Databases Scale", "views": &v3, "duration": &d1, "published_text": &p2, "is_short": false, "is_live": false},
	}
	ch, vids := ScoreChannelAndVideos(
		"UC1234567890123456789012", "@testchan", "Test Channel", "US", "https://img",
		500000, 25000000, 120, nil, rawVids,
		NicheSpec{Slug: "ai-agents-automation", TypicalRPMLow: 10, TypicalRPMHigh: 22},
		now,
	)
	if ch.MedianViews30d != 25000 || ch.Format != "longform" {
		t.Fatalf("unexpected channel metrics: %+v", ch)
	}
	if len(vids) != 3 || vids[0].OutlierScore != 4.0 {
		t.Fatalf("expected 4.0x outlier score on top video, got %+v", vids[0])
	}
	if ch.EstMonthlyRevHigh <= ch.EstMonthlyRevLow || ch.EstMonthlyRevLow <= 0 {
		t.Fatalf("expected positive RPM revenue estimate: low=%.2f high=%.2f", ch.EstMonthlyRevLow, ch.EstMonthlyRevHigh)
	}
}
