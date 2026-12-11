package innertube

import "testing"

func TestExtractIDsAndHints(t *testing.T) {
	if got := ExtractVideoID("https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=42s"); got != "dQw4w9WgXcQ" {
		t.Fatalf("watch video id: got %q", got)
	}
	if got := ExtractVideoID("https://youtu.be/jNQXAC9IVRw?si=abc"); got != "jNQXAC9IVRw" {
		t.Fatalf("youtu.be video id: got %q", got)
	}
	if got := ExtractVideoID("https://www.youtube.com/shorts/2i-S2N7cENw"); got != "2i-S2N7cENw" {
		t.Fatalf("shorts video id: got %q", got)
	}
	if got := ExtractVideoID("@veritasium"); got != "" {
		t.Fatalf("expected empty for handle, got %q", got)
	}

	if got := ExtractPlaylistID("VLPLkahZjV5wKe8w9GC_n2yyhx6Wj-NKzzeE"); got != "PLkahZjV5wKe8w9GC_n2yyhx6Wj-NKzzeE" {
		t.Fatalf("playlist id: got %q", got)
	}

	cid, handle, url := ExtractChannelHint("UCHnyfMqiRRG1u-2MsSQLbXA")
	if cid != "UCHnyfMqiRRG1u-2MsSQLbXA" || handle != "" || url != "https://www.youtube.com/channel/UCHnyfMqiRRG1u-2MsSQLbXA" {
		t.Fatalf("channel id hint mismatch: %q %q %q", cid, handle, url)
	}
	_, handle2, _ := ExtractChannelHint("https://www.youtube.com/@veritasium/videos")
	if handle2 != "@veritasium" {
		t.Fatalf("expected @veritasium, got %q", handle2)
	}
}

func TestNumberDurationAndSearchProtobuf(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"21.5M subscribers", 21_500_000},
		{"4,820,875,065 views", 4_820_875_065},
		{"75K", 75_000},
		{"1.2B views", 1_200_000_000},
		{"559 videos", 559},
		{"131 thousand views", 131_000},
	}
	for _, tc := range cases {
		got := ParseAbbreviatedNumber(tc.in)
		if got == nil || *got != tc.want {
			t.Fatalf("ParseAbbreviatedNumber(%q) = %v, want %d", tc.in, got, tc.want)
		}
	}

	if d := ParseDurationText("1:02:15"); d == nil || *d != 3735 {
		t.Fatalf("ParseDurationText(1:02:15) = %v", d)
	}
	if d := ParseDurationText("LIVE"); d == nil || *d != 0 {
		t.Fatalf("ParseDurationText(LIVE) = %v", d)
	}

	if p := EncodeSearchParams("channel", "", "", "relevance"); p != "EgIQAg==" {
		t.Fatalf("channel params = %q", p)
	}
	if p := EncodeSearchParams("video", "short", "year", "views"); p != "CAMSBggFEAEYAQ==" {
		t.Fatalf("combo params = %q", p)
	}
}

func TestParseTimedtextSRV3ASRLegacyAndJSON3(t *testing.T) {
	srv3 := `<?xml version="1.0" encoding="utf-8" ?><timedtext format="3"><body>` +
		`<p t="4220" d="1180">It&#39;s a test &amp; check.</p>` +
		`<p t="6000" d="500">   </p></body></timedtext>`
	s1 := ParseTimedtextPayload(srv3)
	if len(s1) != 1 || s1[0].Start != 4.22 || s1[0].Duration != 1.18 || s1[0].Text != "It's a test & check." {
		t.Fatalf("srv3 mismatch: %+v", s1)
	}

	asr := `<?xml version="1.0" encoding="utf-8" ?><timedtext format="3"><body>` +
		`<p t="300" d="2600" w="1"><s>Hi</s><s t="100"> everyone.</s></p>` +
		`<p t="1490" d="1410" w="1" a="1">` + "\n" + `</p></body></timedtext>`
	s2 := ParseTimedtextPayload(asr)
	if len(s2) != 1 || s2[0].Text != "Hi everyone." {
		t.Fatalf("asr mismatch: %+v", s2)
	}

	legacy := `<transcript><text start="1.5" dur="2.0">Hello &quot;world&quot;</text></transcript>`
	s3 := ParseTimedtextPayload(legacy)
	if len(s3) != 1 || s3[0].Text != `Hello "world"` {
		t.Fatalf("legacy mismatch: %+v", s3)
	}

	j3 := `{"events":[{"tStartMs":1000,"dDurationMs":2500,"segs":[{"utf8":"Line "},{"utf8":"one"}]}]}`
	s4 := ParseTimedtextPayload(j3)
	if len(s4) != 1 || s4[0].Text != "Line one" {
		t.Fatalf("json3 mismatch: %+v", s4)
	}
}

func TestFindSortContinuation2026Dropdown(t *testing.T) {
	tree := map[string]any{
		"header": map[string]any{
			"chipViewModel": map[string]any{
				"text": "Latest",
				"tapCommand": map[string]any{
					"innertubeCommand": map[string]any{
						"showSheetCommand": map[string]any{
							"panelLoadingStrategy": map[string]any{
								"inlineContent": map[string]any{
									"sheetViewModel": map[string]any{
										"content": map[string]any{
											"listViewModel": map[string]any{
												"listItems": []any{
													map[string]any{
														"listItemViewModel": map[string]any{
															"title": map[string]any{"content": "Popular"},
															"rendererContext": map[string]any{
																"commandContext": map[string]any{
																	"onTap": map[string]any{
																		"innertubeCommand": map[string]any{
																			"continuationCommand": map[string]any{"token": "TOK_POPULAR_2026"},
																		},
																	},
																},
															},
														},
													},
													map[string]any{
														"listItemViewModel": map[string]any{
															"title": map[string]any{"content": "Oldest"},
															"rendererContext": map[string]any{
																"commandContext": map[string]any{
																	"onTap": map[string]any{
																		"innertubeCommand": map[string]any{
																			"continuationCommand": map[string]any{"token": "TOK_OLDEST_2026"},
																		},
																	},
																},
															},
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	if got := FindSortContinuation(tree, "popular"); got != "TOK_POPULAR_2026" {
		t.Fatalf("popular token = %q", got)
	}
	if got := FindSortContinuation(tree, "oldest"); got != "TOK_OLDEST_2026" {
		t.Fatalf("oldest token = %q", got)
	}
	if got := FindSortContinuation(tree, "newest"); got != "" {
		t.Fatalf("newest token should be empty, got %q", got)
	}
}

func TestInspectBrowseTabsAndBotWallClassification(t *testing.T) {
	tree := map[string]any{
		"contents": map[string]any{
			"twoColumnBrowseResultsRenderer": map[string]any{
				"tabs": []any{
					map[string]any{"tabRenderer": map[string]any{"title": "Home", "selected": true}},
					map[string]any{"tabRenderer": map[string]any{"title": "Videos", "selected": false, "endpoint": map[string]any{"browseEndpoint": map[string]any{"params": "P_VID"}}}},
				},
			},
		},
	}
	matchedS, paramsS, _ := InspectBrowseTabs(tree, "shorts")
	if matchedS || paramsS != "" {
		t.Fatalf("expected shorts not found: matched=%v params=%q", matchedS, paramsS)
	}
	matchedV, paramsV, _ := InspectBrowseTabs(tree, "videos")
	if matchedV || paramsV != "P_VID" {
		t.Fatalf("expected videos discovered params P_VID: matched=%v params=%q", matchedV, paramsV)
	}

	if !IsPlayerBotWall("LOGIN_REQUIRED", "Sign in to confirm you're not a bot") {
		t.Fatal("expected LOGIN_REQUIRED bot wall")
	}
	if IsRealVideoNotFound("LOGIN_REQUIRED", "Sign in to confirm you're not a bot") {
		t.Fatal("LOGIN_REQUIRED must not be classified as real not_found")
	}
	if !IsRealVideoNotFound("ERROR", "This video is unavailable") {
		t.Fatal("expected real not_found for unavailable video")
	}
}
