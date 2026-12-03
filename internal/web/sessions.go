package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
)

// cookieName holds the visitor's signed session id.
const cookieName = "pc_session"

// Server routes each visitor to their own session. Sessions are created on
// the first API call, kept while the visitor is active, and dropped after
// SessionTTL of inactivity or when MaxSessions is reached.
type Server struct {
	cfg     Config
	scripts map[string]jeeves.Script
	key     []byte // signs session ids; a restart invalidates old cookies

	mu       sync.Mutex
	sessions map[string]*session

	stop context.CancelFunc
}

func New(cfg Config) (*Server, error) {
	scripts, err := jeeves.LoadScripts(cfg.Fixtures)
	if err != nil {
		return nil, err
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 30 * time.Minute
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = 200
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Server{cfg: cfg, scripts: scripts, key: key, sessions: map[string]*session{}, stop: stop}
	go s.janitor(ctx)
	return s, nil
}

// Close stops the janitor and every session.
func (s *Server) Close() {
	s.stop()
	s.mu.Lock()
	all := make([]*session, 0, len(s.sessions))
	for id, ss := range s.sessions {
		all = append(all, ss)
		delete(s.sessions, id)
	}
	s.mu.Unlock()
	for _, ss := range all {
		ss.close()
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(static, "static")
	files := http.FileServerFS(sub)
	// Embedded files carry no modification time, so ask browsers to
	// revalidate instead of guessing how long to cache them.
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Issue the cookie with the page, so the dashboard's first requests
		// (state and stream, sent in parallel) land in the same session.
		if _, ok := s.visitor(r); !ok {
			s.setCookie(w, r, newID())
		}
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))
	type action func(*session, http.ResponseWriter, *http.Request)
	api := func(pattern string, h action) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			h(s.session(w, r), w, r)
		})
	}
	api("GET /api/state", (*session).handleState)
	api("GET /api/stream", (*session).handleStream)
	api("POST /api/load", (*session).handleLoad)
	// Not /api/collect: ad blockers drop any URL ending in /collect
	// (the Google Analytics endpoint), which broke the demo for their users.
	api("POST /api/charges", (*session).handleCollect)
	api("POST /api/crash", (*session).handleCrash)
	api("POST /api/reset", (*session).handleReset)
	api("POST /api/autoplay", (*session).handleAutoplay)
	api("POST /api/invoices/{number}/simulate", (*session).handleSimulate)
	api("POST /api/invoices/{number}/reissue", (*session).handleReissue)
	api("POST /api/forge", (*session).handleForge)
	api("GET /api/qr/{number}", (*session).handleQR)
	api("GET /api/files/{name}", (*session).handleFile)
	mux.HandleFunc("GET /api/sample-qr", handleSampleQR)
	// The kit posts its signed events here. The receiver is addressed by
	// session id, not cookie, because the sender is the kit, not a browser.
	mux.HandleFunc("POST /hooks/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		ss := s.sessions[r.PathValue("id")]
		s.mu.Unlock()
		if ss == nil {
			http.NotFound(w, r)
			return
		}
		ss.handleHook(w, r)
	})
	return mux
}

// session returns the caller's session, creating it (and the cookie) if
// needed. When the server is full, the least recently used session goes.
func (s *Server) session(w http.ResponseWriter, r *http.Request) *session {
	id, ok := s.visitor(r)
	if !ok {
		id = newID()
		s.setCookie(w, r, id)
	}
	s.mu.Lock()
	ss := s.sessions[id]
	var evicted *session
	if ss == nil {
		if len(s.sessions) >= s.cfg.MaxSessions {
			evicted = s.oldest()
			delete(s.sessions, evicted.id)
		}
		ss = newSession(s.cfg, s.scripts, id)
		s.sessions[id] = ss
	}
	s.mu.Unlock()
	if evicted != nil {
		evicted.close()
	}
	ss.touch()
	return ss
}

// oldest is the least recently used session. Callers hold s.mu.
func (s *Server) oldest() *session {
	var old *session
	for _, ss := range s.sessions {
		if old == nil || ss.seen.Load() < old.seen.Load() {
			old = ss
		}
	}
	return old
}

// sweep drops sessions idle for longer than SessionTTL and reports how many.
func (s *Server) sweep(at time.Time) int {
	s.mu.Lock()
	var gone []*session
	for id, ss := range s.sessions {
		if ss.idle(at) > s.cfg.SessionTTL {
			gone = append(gone, ss)
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()
	for _, ss := range gone {
		ss.close()
	}
	return len(gone)
}

func (s *Server) janitor(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-t.C:
			s.sweep(at)
		}
	}
}

// ---- cookie: "<id>.<mac>", so a visitor can't pick someone else's id

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails on supported platforms
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) sign(id string) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(id))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}

// visitor returns the session id from a validly signed cookie.
func (s *Server) visitor(r *http.Request) (string, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	id, mac, ok := strings.Cut(c.Value, ".")
	if !ok || id == "" || !hmac.Equal([]byte(mac), []byte(s.sign(id))) {
		return "", false
	}
	return id, true
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    id + "." + s.sign(id),
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
	})
}
