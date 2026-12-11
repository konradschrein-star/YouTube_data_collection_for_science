package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"time"

	"yt-engine/internal/innertube"
	"yt-engine/internal/proxy"
)

type Server struct {
	Pool    *proxy.Pool
	Service *innertube.Service
	mux     *http.ServeMux
}

func New(pool *proxy.Pool, svc *innertube.Service) *Server {
	s := &Server{
		Pool:    pool,
		Service: svc,
		mux:     http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.recoverMiddleware(s.mux)
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				msg := proxy.SanitizeError(fmt.Sprintf("%v", rec))
				stack := proxy.SanitizeError(string(debug.Stack()))
				log.Printf("PANIC recovered on %s %s: %s\n%s", r.Method, r.URL.Path, msg, stack)
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"ok":       false,
					"class":    "internal_error",
					"error":    "internal engine error",
					"retry":    false,
					"fallback": false,
				})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /health", s.handleHealth)
	s.mux.HandleFunc("GET /internal/metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /internal/proxies", s.handleProxies)

	s.mux.HandleFunc("POST /yt/video", s.handleVideo)
	s.mux.HandleFunc("POST /yt/videos", s.handleVideosBatch)
	s.mux.HandleFunc("POST /yt/channel", s.handleChannel)
	s.mux.HandleFunc("POST /yt/channel/videos", s.handleChannelVideos)
	s.mux.HandleFunc("POST /yt/search", s.handleSearch)
	s.mux.HandleFunc("POST /yt/transcript", s.handleTranscript)
	s.mux.HandleFunc("POST /yt/transcripts", s.handleTranscriptsBatch)
	s.mux.HandleFunc("POST /yt/captions", s.handleCaptions)
	s.mux.HandleFunc("POST /yt/comments", s.handleComments)
	s.mux.HandleFunc("POST /yt/related", s.handleRelated)
	s.mux.HandleFunc("POST /yt/posts", s.handlePosts)
	s.mux.HandleFunc("POST /yt/playlist", s.handlePlaylist)
	s.mux.HandleFunc("POST /yt/resolve", s.handleResolve)
	s.mux.HandleFunc("POST /yt/suggest", s.handleSuggest)
	s.mux.HandleFunc("POST /yt/hashtag", s.handleHashtag)
	s.mux.HandleFunc("POST /yt/storyboard", s.handleStoryboard)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*1024*1024))
	return dec.Decode(dst)
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"ok":       false,
			"class":    "bad_input",
			"error":    "request body too large (max 2 MiB)",
			"retry":    false,
			"fallback": false,
		})
		return
	}
	writeServiceError(w, innertube.NewServiceError("bad_input", "invalid JSON request body", false))
}

func writeServiceError(w http.ResponseWriter, err error) {
	var se *innertube.ServiceError
	if errors.As(err, &se) {
		writeJSON(w, se.StatusCode, map[string]any{
			"ok":       false,
			"class":    se.ErrorClass,
			"error":    proxy.SanitizeError(se.Message),
			"retry":    se.Retryable,
			"fallback": se.Fallback,
		})
		return
	}
	if errors.Is(err, context.Canceled) {
		writeJSON(w, 499, map[string]any{
			"ok":       false,
			"class":    "client_canceled",
			"error":    "request canceled by caller",
			"retry":    false,
			"fallback": false,
		})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"ok":       false,
		"class":    "upstream_busy",
		"error":    proxy.SanitizeError(err.Error()),
		"retry":    true,
		"fallback": true,
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	m := s.Pool.Metrics(false)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"engine":                 "yt-engine-go",
		"go_rss_mb":              m.GoRSSMB,
		"goroutines":             m.Goroutines,
		"open_fds":               m.OpenFDs,
		"uptime_s":               m.UptimeSeconds,
		"proxies_total":          m.Total,
		"proxies_ready_general":  m.ReadyGeneral,
		"proxies_ready_player":   m.ReadyPlayer,
		"player_verified_ok":     m.PlayerVerifiedOK,
		"residential_configured": m.ResidentialConfigured,
		"videos_per_gb":          m.VideosPerGB,
		"general_bytes_mb":       m.GeneralBytesMB,
		"player_bytes_mb":        m.PlayerBytesMB,
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	includeSlots := r.URL.Query().Get("include_slots") == "true" || r.URL.Query().Get("include_slots") == "1"
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"metrics": s.Pool.Metrics(includeSlots),
	})
}

func (s *Server) handleProxies(w http.ResponseWriter, r *http.Request) {
	includeSlots := r.URL.Query().Get("include_slots") != "false" && r.URL.Query().Get("include_slots") != "0"
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"proxies": s.Pool.Metrics(includeSlots),
	})
}

func (s *Server) handleVideo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref string `json:"ref"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Video(r.Context(), body.Ref)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleVideosBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Refs []string `json:"refs"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.VideosBatch(r.Context(), body.Refs)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChannel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref string `json:"ref"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Channel(r.Context(), body.Ref)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChannelVideos(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref   string `json:"ref"`
		Tab   string `json:"tab"`
		Sort  string `json:"sort"`
		Limit int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.ChannelVideos(r.Context(), body.Ref, body.Tab, body.Sort, body.Limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	var body innertube.SearchInput
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Search(r.Context(), body)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref          string `json:"ref"`
		Language     string `json:"language"`
		PreferManual bool   `json:"prefer_manual"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Transcript(r.Context(), body.Ref, body.Language, body.PreferManual)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTranscriptsBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Refs         []string `json:"refs"`
		Language     string   `json:"language"`
		PreferManual bool     `json:"prefer_manual"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.TranscriptsBatch(r.Context(), body.Refs, body.Language, body.PreferManual)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCaptions(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref          string `json:"ref"`
		Language     string `json:"language"`
		PreferManual bool   `json:"prefer_manual"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Captions(r.Context(), body.Ref, body.Language, body.PreferManual)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleComments(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref            string `json:"ref"`
		Sort           string `json:"sort"`
		Limit          int    `json:"limit"`
		IncludeReplies bool   `json:"include_replies"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Comments(r.Context(), body.Ref, body.Sort, body.Limit, body.IncludeReplies)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRelated(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref   string `json:"ref"`
		Limit int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Related(r.Context(), body.Ref, body.Limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePosts(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref   string `json:"ref"`
		Limit int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Posts(r.Context(), body.Ref, body.Limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePlaylist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref   string `json:"ref"`
		Limit int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Playlist(r.Context(), body.Ref, body.Limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref           string `json:"ref"`
		FetchMetadata *bool  `json:"fetch_metadata"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	fetchMeta := true
	if body.FetchMetadata != nil {
		fetchMeta = *body.FetchMetadata
	}
	res, err := s.Service.Resolve(r.Context(), body.Ref, fetchMeta)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query    string `json:"query"`
		Language string `json:"language"`
		Country  string `json:"country"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Suggest(r.Context(), body.Query, body.Language, body.Country)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleHashtag(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Tag   string `json:"tag"`
		Limit int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Hashtag(r.Context(), body.Tag, body.Limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStoryboard(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Ref string `json:"ref"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.Service.Storyboard(r.Context(), body.Ref)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func ListenAndServe(ctx context.Context, addr string, pool *proxy.Pool, svc *innertube.Service) error {
	srv := New(pool, svc)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("yt-engine listening on %s (proxies=%d residential=%v)", addr, pool.SlotCount(), pool.HasResidential())
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}
