package innertube

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"yt-engine/internal/proxy"
)

func TestPrivateAgeRestrictedCopyrightNoProxyBotWall(t *testing.T) {
	if IsPlayerBotWall("LOGIN_REQUIRED", "This video is private") {
		t.Fatalf("private video must NOT be classified as bot-wall")
	}
	if !IsRealVideoNotFound("LOGIN_REQUIRED", "This video is private") {
		t.Fatalf("private video MUST be classified as not_found")
	}
	if IsPlayerBotWall("LOGIN_REQUIRED", "Sign in to confirm your age") {
		t.Fatalf("age-restricted WEB must NOT be classified as bot-wall")
	}
	if IsPlayerBotWall("LOGIN_REQUIRED", "This video may be inappropriate for some users.") {
		t.Fatalf("age-restricted ANDROID must NOT be classified as bot-wall")
	}
	if !IsVideoAgeRestricted("LOGIN_REQUIRED", "Sign in to confirm your age") {
		t.Fatalf("age-restricted WEB MUST be classified as age_restricted")
	}
	if !IsRealVideoNotFound("ERROR", "It was removed following a copyright removal request by SME") {
		t.Fatalf("copyright-removed video MUST be classified as not_found")
	}
	if !IsPlayerBotWall("LOGIN_REQUIRED", "Sign in to confirm you're not a bot") {
		t.Fatalf("real bot-wall MUST still be classified as bot-wall")
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		vid, _ := body["videoId"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch vid {
		case "privVid1234":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"playabilityStatus": map[string]any{
					"status": "LOGIN_REQUIRED",
					"reason": "This video is private",
				},
			})
		case "ageVid12345":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"playabilityStatus": map[string]any{
					"status": "LOGIN_REQUIRED",
					"reason": "This video may be inappropriate for some users.",
				},
				"videoDetails": map[string]any{
					"videoId":       "ageVid12345",
					"title":         "Age Gated Title",
					"author":        "TestAuthor",
					"channelId":     "UC1234567890123456789012",
					"lengthSeconds": "120",
					"viewCount":     "5000",
				},
			})
		case "copyVid1234":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"playabilityStatus": map[string]any{
					"status": "ERROR",
					"reason": "It was removed following a copyright removal request by SME",
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	pool, err := proxy.NewPool(proxy.Config{AllowDirectIfEmpty: true})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	svc := NewService(pool)
	svc.Client.InnerTubeBase = srv.URL

	// 1. Private video -> 404 not_found in 1 player call, 0 bot walls
	calls.Store(0)
	_, _, perr := svc.Client.CallPlayer(context.Background(), "privVid1234", 5, 5*time.Second)
	var se *ServiceError
	if !errors.As(perr, &se) || se.ErrorClass != "not_found" || se.StatusCode != 404 {
		t.Fatalf("expected 404 not_found for private video, got %v", perr)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 player call for private video (no retry burn), got %d", calls.Load())
	}

	// 2. Age-restricted video -> Video() succeeds with metadata in 1 CallPlayer attempt, Transcript() returns 403 age_restricted in 1 attempt
	calls.Store(0)
	pdata, _, aerr := svc.Client.CallPlayer(context.Background(), "ageVid12345", 5, 5*time.Second)
	if aerr != nil || pdata == nil {
		t.Fatalf("expected age-restricted CallPlayer with videoDetails to succeed, got %v", aerr)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 player call for age-restricted video, got %d", calls.Load())
	}
	calls.Store(0)
	_, terr := svc.Transcript(context.Background(), "ageVid12345", "en", false)
	if !errors.As(terr, &se) || se.ErrorClass != "age_restricted" || se.StatusCode != 403 {
		t.Fatalf("expected 403 age_restricted for transcript on age-gated video, got %v", terr)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 call for age-restricted transcript (no 3-round loop), got %d", calls.Load())
	}

	// 3. Copyright-removed video -> 404 not_found in 1 call
	calls.Store(0)
	_, _, cerr := svc.Client.CallPlayer(context.Background(), "copyVid1234", 5, 5*time.Second)
	if !errors.As(cerr, &se) || se.ErrorClass != "not_found" || se.StatusCode != 404 {
		t.Fatalf("expected 404 not_found for copyright-removed video, got %v", cerr)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 call for copyright-removed video, got %d", calls.Load())
	}

	m := pool.Metrics(false)
	if m.BotWalls != 0 || m.Failures != 0 {
		t.Fatalf("expected 0 bot_walls and 0 failures, got bot_walls=%d failures=%d", m.BotWalls, m.Failures)
	}
}
