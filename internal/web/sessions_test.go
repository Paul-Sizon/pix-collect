package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// guest is a second browser on the same server as l.
func (l *live) guest() *live {
	g := &live{t: l.t, srv: l.srv, http: l.http, client: visitor(l.t, l.http)}
	g.state()
	return g
}

func (s *Server) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func TestVisitorsDoNotShareState(t *testing.T) {
	a := start(t)
	b := a.guest()
	if n := a.srv.count(); n != 2 {
		t.Fatalf("%d sessions, want 2", n)
	}

	expect(t, a.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, a.post("/api/charges", ""), http.StatusAccepted)
	a.until("a's charges", func(st stateView) bool { return st.Counts["charges"] == 7 })

	if st := b.state(); st.Stage != "load" || len(st.Rows) != 0 || len(st.Feed) != 0 {
		t.Errorf("b sees a's work: stage %s, %d charges, %d feed items", st.Stage, len(st.Rows), len(st.Feed))
	}
	expect(t, b.post("/api/charges", ""), http.StatusConflict) // b has nothing loaded

	// b resetting must not touch a.
	expect(t, b.post("/api/reset", ""), http.StatusOK)
	if st := a.state(); st.Counts["charges"] != 7 {
		t.Errorf("a lost its charges after b's reset: %v", st.Counts)
	}
	// a's charges are not reachable from b.
	expect(t, b.do(http.MethodGet, "/api/qr/INV-2046", nil, ""), http.StatusNotFound)
	expect(t, b.post("/api/invoices/INV-2046/simulate", `{"action":"pay"}`), http.StatusNotFound)
}

func TestSessionCookieIsHardened(t *testing.T) {
	l := start(t)
	resp := l.do(http.MethodGet, "/", nil, "")
	// l already has a cookie, so the page doesn't set a new one.
	if len(resp.Cookies()) != 0 {
		t.Errorf("page reissued the cookie: %v", resp.Cookies())
	}

	rec := httptest.NewRecorder()
	l.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	cs := rec.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != cookieName || !cs[0].HttpOnly || cs[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie = %+v", cs)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	l.srv.Handler().ServeHTTP(rec, req)
	if cs := rec.Result().Cookies(); len(cs) != 1 || !cs[0].Secure {
		t.Errorf("cookie behind TLS proxy is not Secure: %+v", cs)
	}
}

// A visitor can't choose a session id, so they can't join someone else's.
func TestForgedSessionCookieGetsANewSession(t *testing.T) {
	l := start(t)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)

	for _, forged := range []string{l.sess.id, l.sess.id + ".bad", "." + l.srv.sign(""), "garbage"} {
		req := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: forged})
		rec := httptest.NewRecorder()
		l.srv.Handler().ServeHTTP(rec, req)
		var st stateView
		_ = json.Unmarshal(rec.Body.Bytes(), &st)
		if st.Stage != "load" {
			t.Errorf("cookie %q reached the victim's session (stage %s)", forged, st.Stage)
		}
		if len(rec.Result().Cookies()) != 1 {
			t.Errorf("cookie %q: no fresh cookie issued", forged)
		}
	}
}

func TestIdleSessionsExpire(t *testing.T) {
	l := start(t)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, l.post("/api/charges", ""), http.StatusAccepted)
	l.until("files written", func(st stateView) bool { return st.Counts["delivered"] > 0 })
	dir := l.sess.cfg.OutDir
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("session folder: %v", err)
	}

	if n := l.srv.sweep(time.Now().Add(time.Minute)); n != 0 {
		t.Errorf("swept %d active sessions", n)
	}
	if n := l.srv.sweep(time.Now().Add(31 * time.Minute)); n != 1 {
		t.Fatalf("swept %d, want 1", n)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("session folder still there: %v", err)
	}
	// The stream told the browser and ended, so it reconnects.
	l.toast("timed out")

	// Same cookie, fresh session.
	if st := l.state(); st.Stage != "load" || len(st.Rows) != 0 {
		t.Errorf("after expiry: stage %s, %d charges", st.Stage, len(st.Rows))
	}
}

func TestFullServerDropsTheLeastRecentlyUsed(t *testing.T) {
	l := startWithMax(t, 2)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	time.Sleep(time.Millisecond)
	b := l.guest()
	time.Sleep(time.Millisecond)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK) // l is now the most recent
	time.Sleep(time.Millisecond)

	l.guest() // third visitor: b goes
	if n := l.srv.count(); n != 2 {
		t.Fatalf("%d sessions, want 2", n)
	}
	if st := l.state(); st.Stage != "ready" {
		t.Errorf("the active visitor lost their session (stage %s)", st.Stage)
	}
	b.state() // b comes back to a fresh session, evicting someone else
	if n := l.srv.count(); n != 2 {
		t.Errorf("%d sessions, want 2", n)
	}
}

func TestHooksForUnknownSessionsAre404(t *testing.T) {
	l := start(t)
	resp, err := l.http.Client().Post(l.http.URL+"/hooks/nope", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
	if !strings.HasSuffix(l.sess.hookURL(), "/hooks/"+l.sess.id) {
		t.Errorf("hook url %s", l.sess.hookURL())
	}
}

func TestCloseEndsOpenStreams(t *testing.T) {
	h := newHub()
	ch, leave := h.join()
	h.send(map[string]string{"kind": "toast"})
	h.close()
	if _, ok := <-ch; !ok {
		t.Fatal("queued message lost on close")
	}
	if _, ok := <-ch; ok {
		t.Fatal("stream still open after close")
	}
	leave() // safe after close
	late, _ := h.join()
	if _, ok := <-late; ok {
		t.Error("joining a closed hub should end at once")
	}
	h.send("after close") // must not panic
}
