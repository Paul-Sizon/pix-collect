package web

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
)

// live starts the dashboard on a real loopback port, because the event bus
// and the forge button post to the server's own /hooks.
type live struct {
	t      *testing.T
	srv    *Server
	sess   *session // the session this client's cookie points at
	http   *httptest.Server
	client *http.Client
	hub    chan []byte
}

func start(t *testing.T) *live { return startWith(t, true) }

func startWith(t *testing.T, fast bool) *live { return startCfg(t, fast, 0) }

func startWithMax(t *testing.T, maxSessions int) *live { return startCfg(t, true, maxSessions) }

func startCfg(t *testing.T, fast bool, maxSessions int) *live {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	s, err := New(Config{
		Addr:       ts.Listener.Addr().String(),
		SampleCSV:  "../../testdata/invoices.csv",
		Fixtures:   "../../testdata/fixtures/scenarios.json",
		OutDir:     t.TempDir(),
		HookSecret: "test-secret",
		Interval:   15 * time.Millisecond,
		Fast:       fast,

		MaxSessions: maxSessions,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s.Handler()
	ts.Start()
	t.Cleanup(func() {
		s.Close() // stops polling and closes every bus
		ts.Close()
	})
	l := &live{t: t, srv: s, http: ts, client: visitor(t, ts)}
	l.state() // creates this client's session
	l.sess = l.srv.only()
	hub, leave := l.sess.hub.join()
	t.Cleanup(leave)
	l.hub = hub
	return l
}

// visitor is a browser: a client with its own cookie jar.
func visitor(t *testing.T, ts *httptest.Server) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: ts.Client().Transport, Jar: jar}
}

// only returns the single session a test has created.
func (s *Server) only() *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) != 1 {
		panic(fmt.Sprintf("%d sessions, want 1", len(s.sessions)))
	}
	for _, ss := range s.sessions {
		return ss
	}
	return nil
}

func (l *live) do(method, path string, body io.Reader, contentType string) *http.Response {
	l.t.Helper()
	req, err := http.NewRequest(method, l.http.URL+path, body)
	if err != nil {
		l.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := l.client.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func (l *live) post(path, jsonBody string) *http.Response {
	l.t.Helper()
	return l.do(http.MethodPost, path, strings.NewReader(jsonBody), "application/json")
}

func (l *live) state() stateView {
	l.t.Helper()
	var st stateView
	resp := l.do(http.MethodGet, "/api/state", nil, "")
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		l.t.Fatal(err)
	}
	return st
}

// until polls the state until cond holds.
func (l *live) until(what string, cond func(stateView) bool) stateView {
	l.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := l.state()
		if cond(st) {
			return st
		}
		if time.Now().After(deadline) {
			l.t.Fatalf("timed out waiting for %s (stage %s)", what, st.Stage)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// toast waits for a toast message on the live stream.
func (l *live) toast(contains string) string {
	l.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case msg := <-l.hub:
			var item struct{ Kind, Text string }
			_ = json.Unmarshal(msg, &item)
			if item.Kind == "toast" && strings.Contains(item.Text, contains) {
				return item.Text
			}
		case <-timeout:
			l.t.Fatalf("no toast containing %q", contains)
		}
	}
}

func (l *live) hooks(verified bool) int {
	n := 0
	for _, it := range l.state().Feed {
		m, _ := it.(map[string]any)
		if m["kind"] == "hook" && m["verified"] == verified {
			n++
		}
	}
	return n
}

func status(st stateView, number string) jeeves.Status {
	for _, iv := range st.Invoices {
		if iv.Number == number {
			return iv.Status
		}
	}
	return ""
}

func expect(t *testing.T, resp *http.Response, code int) {
	t.Helper()
	if resp.StatusCode != code {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s = %d (%s), want %d", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, strings.TrimSpace(string(b)), code)
	}
}

func TestFullFlowOverHTTP(t *testing.T) {
	l := start(t)
	expect(t, l.post("/api/charges", ""), http.StatusConflict) // nothing loaded yet
	expect(t, l.post("/api/crash", ""), http.StatusConflict)

	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, l.post("/api/charges", ""), http.StatusAccepted)
	expect(t, l.post("/api/charges", ""), http.StatusConflict) // already running

	st := l.until("all charges final but INV-2046", func(st stateView) bool {
		return st.Stage == "done" || (st.Counts["charges"] == 7 && st.Counts["still_open"] == 1 && st.Counts["under_review"] == 0)
	})
	if st.Counts["charges"] != 7 || st.Counts["delivered"] != 7 {
		t.Fatalf("counts = %v", st.Counts)
	}
	if status(st, "INV-2044") != jeeves.StatusExpired || status(st, "INV-2049") != jeeves.StatusPaid {
		t.Errorf("INV-2044 %s, INV-2049 %s", status(st, "INV-2044"), status(st, "INV-2049"))
	}
	if st.Totals["invoiced"] <= st.Totals["collected"] || st.Totals["collected"] == 0 {
		t.Errorf("totals = %v", st.Totals)
	}

	// Every kit event reached the receiver with a valid signature.
	l.until("webhook deliveries", func(stateView) bool { return l.hooks(true) >= 14 })
	if n := l.hooks(false); n != 0 {
		t.Errorf("%d genuine events failed verification", n)
	}

	// The QR the payer got is served, and the files download.
	if r := l.do(http.MethodGet, "/api/qr/INV-2046", nil, ""); r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("qr = %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	resp := l.do(http.MethodGet, "/api/files/invoices.reconciled.csv", nil, "")
	expect(t, resp, http.StatusOK)
	rows, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil || len(rows) != 8 {
		t.Errorf("reconciled csv: %d rows, %v", len(rows), err)
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Error("csv is not served as a download")
	}
	expect(t, l.do(http.MethodGet, "/api/files/ledger.by-entity.csv", nil, ""), http.StatusOK)
	expect(t, l.do(http.MethodGet, "/api/files/events.jsonl", nil, ""), http.StatusOK)
	expect(t, l.do(http.MethodGet, "/api/files/..%2fstate.json", nil, ""), http.StatusNotFound)

	// Play the payer on the open charge.
	expect(t, l.post("/api/invoices/INV-2046/simulate", `{"action":"pay"}`), http.StatusAccepted)
	l.until("INV-2046 paid", func(st stateView) bool { return status(st, "INV-2046") == jeeves.StatusPaid })
}

// The landing page says every open charge comes back after a crash; this
// is the number behind it.
func TestLosingLocalStateRecoversEveryCharge(t *testing.T) {
	l := start(t)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, l.post("/api/autoplay", `{"On":false}`), http.StatusNoContent)
	expect(t, l.post("/api/charges", ""), http.StatusAccepted)
	before := l.until("collected", func(st stateView) bool { return st.Stage == "polling" || st.Stage == "done" })
	ids := map[string]string{}
	for _, iv := range before.Invoices {
		ids[iv.Number] = iv.ChargeID
	}

	expect(t, l.post("/api/crash", ""), http.StatusAccepted)
	msg := l.toast("recovered")
	if !strings.Contains(msg, "7 charges recovered") {
		t.Errorf("toast = %q", msg)
	}
	after := l.state()
	for _, iv := range after.Invoices {
		if iv.ChargeID != ids[iv.Number] {
			t.Errorf("%s: charge %s after the crash, was %s", iv.Number, iv.ChargeID, ids[iv.Number])
		}
	}
}

func TestReissueOverHTTP(t *testing.T) {
	l := start(t)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, l.post("/api/charges", ""), http.StatusAccepted)
	l.until("INV-2046 active", func(st stateView) bool { return status(st, "INV-2046") == jeeves.StatusActive })

	for _, bad := range []string{`{"amount":"abc"}`, `{"amount":"-5"}`, `{"amount":"0"}`, `not json`} {
		expect(t, l.post("/api/invoices/INV-2046/reissue", bad), http.StatusBadRequest)
	}
	expect(t, l.post("/api/invoices/INV-2046/reissue", `{"amount":"590,00"}`), http.StatusAccepted)
	st := l.state()
	for _, iv := range st.Invoices {
		if iv.Number == "INV-2046" && (iv.ExternalID != "INV-2046-v2" || iv.Amount != 59000) {
			t.Errorf("after reissue: %s %s", iv.ExternalID, iv.Amount)
		}
	}
}

func TestHookVerifiesSignatures(t *testing.T) {
	l := start(t)
	body := []byte(`{"id":"evt_1","type":"pix.charge.paid"}`)
	sign := func(secret string, at time.Time) string {
		ts := fmt.Sprint(at.Unix())
		return "t=" + ts + ",v1=" + events.Sign([]byte(secret), ts, body)
	}
	send := func(header string) int {
		req, _ := http.NewRequest(http.MethodPost, l.http.URL+"/hooks/"+l.sess.id, bytes.NewReader(body))
		req.Header.Set(events.SignatureHeader, header)
		resp, err := l.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := send(sign("test-secret", time.Now())); got != http.StatusNoContent {
		t.Errorf("valid = %d", got)
	}
	for name, h := range map[string]string{
		"wrong secret": sign("guess", time.Now()),
		"replayed":     sign("test-secret", time.Now().Add(-10*time.Minute)),
		"missing":      "",
	} {
		if got := send(h); got != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, got)
		}
	}

	expect(t, l.post("/api/forge", ""), http.StatusNoContent)
	if n := l.hooks(false); n != 4 {
		t.Errorf("%d rejected deliveries in the feed, want 4", n)
	}
}

func TestUploadedCSV(t *testing.T) {
	l := start(t)
	upload := func(name string, data []byte) *http.Response {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("file", name)
		_, _ = fw.Write(data)
		_ = mw.Close()
		return l.do(http.MethodPost, "/api/load", &buf, mw.FormDataContentType())
	}

	good := "invoice_number,payer_name,person_type,document_number,amount_brl,due_date,days_payable_after_due,memo,notify_to,entity\n" +
		"INV-1,Ana Costa,natural,123.456.789-09,80.00,,,,ana@example.com,\n"
	resp := upload("march.csv", []byte(good))
	expect(t, resp, http.StatusOK)
	var st stateView
	_ = json.NewDecoder(resp.Body).Decode(&st)
	if st.Source != "march.csv" || len(st.Invoices) != 1 || st.Stage != "ready" {
		t.Errorf("source %q, %d invoices, stage %s", st.Source, len(st.Invoices), st.Stage)
	}

	expect(t, upload("bad.csv", []byte("just,some,columns\n1,2,3\n")), http.StatusBadRequest)
	expect(t, upload("huge.csv", bytes.Repeat([]byte("x"), maxUpload+1)), http.StatusRequestEntityTooLarge)
}

func TestBadRequests(t *testing.T) {
	l := start(t)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, l.post("/api/invoices/INV-2041/simulate", `{"action":"pay"}`), http.StatusNotFound) // no charge yet
	expect(t, l.post("/api/charges", ""), http.StatusAccepted)
	l.until("INV-2046 charged", func(st stateView) bool { return status(st, "INV-2046") != "" })

	expect(t, l.post("/api/invoices/INV-2046/simulate", `{"action":"refund"}`), http.StatusBadRequest)
	expect(t, l.post("/api/invoices/INV-2046/simulate", `{`), http.StatusBadRequest)
	expect(t, l.post("/api/invoices/NOPE/simulate", `{"action":"pay"}`), http.StatusNotFound)
	expect(t, l.post("/api/autoplay", `{`), http.StatusBadRequest)
	expect(t, l.do(http.MethodGet, "/api/qr/NOPE", nil, ""), http.StatusNotFound)
	expect(t, l.do(http.MethodGet, "/api/files/nope.csv", nil, ""), http.StatusNotFound)
	expect(t, l.do(http.MethodDelete, "/api/state", nil, ""), http.StatusMethodNotAllowed)
}

// Regression: a reset while charges were still being created let the old
// background job write into the new session and flip it to "polling".
// Runs with the real pacing (7 steps of 380ms), so it takes about 3s.
func TestResetDuringCollectStartsClean(t *testing.T) {
	if testing.Short() {
		t.Skip("paced test")
	}
	l := startWith(t, false)
	expect(t, l.do(http.MethodPost, "/api/load", nil, ""), http.StatusOK)
	expect(t, l.post("/api/charges", ""), http.StatusAccepted)
	time.Sleep(50 * time.Millisecond) // the first charge is being created
	expect(t, l.post("/api/reset", ""), http.StatusOK)

	time.Sleep(7*380*time.Millisecond + 300*time.Millisecond) // past the old job's last step
	st := l.state()
	if st.Stage != "load" || len(st.Rows) != 0 || st.Polling {
		t.Errorf("after reset: stage %s, %d charges, polling %v", st.Stage, len(st.Rows), st.Polling)
	}
}

func TestStaticFilesRevalidate(t *testing.T) {
	l := start(t)
	for _, p := range []string{"/", "/app.js", "/landing.css", "/img/dashboard.jpg"} {
		resp := l.do(http.MethodGet, p, nil, "")
		expect(t, resp, http.StatusOK)
		if resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s Cache-Control = %q", p, resp.Header.Get("Cache-Control"))
		}
	}
}

func TestStreamSendsUpdates(t *testing.T) {
	l := start(t)
	resp := l.do(http.MethodGet, "/api/stream", nil, "")
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	go func() { l.post("/api/reset", "") }()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		var seen strings.Builder
		for {
			n, err := resp.Body.Read(buf)
			seen.Write(buf[:n])
			if strings.Contains(seen.String(), `data: {"kind":"state"}`) || err != nil {
				got <- seen.String()
				return
			}
		}
	}()
	select {
	case s := <-got:
		if !strings.HasPrefix(s, ": hello") || !strings.Contains(s, `data: {"kind":"state"}`) {
			t.Errorf("stream = %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no state update on the stream")
	}
}
