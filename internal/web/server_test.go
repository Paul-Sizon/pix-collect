package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/brcode"
)

func TestLoadSampleThenState(t *testing.T) {
	srv, err := New(Config{
		Addr:       "127.0.0.1:0",
		SampleCSV:  "../../testdata/invoices.csv",
		Fixtures:   "../../testdata/fixtures/scenarios.json",
		OutDir:     t.TempDir(),
		HookSecret: "test",
		Interval:   time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/load", nil))
	if rec.Code != 200 {
		t.Fatalf("load = %d %s", rec.Code, rec.Body)
	}
	var st stateView
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Stage != "ready" || len(st.Invoices) != 7 || len(st.Rejected) != 3 {
		t.Errorf("stage %s, %d invoices, %d rejected", st.Stage, len(st.Invoices), len(st.Rejected))
	}
	if st.Invoices[0].Document != "11.222.333/0001-81" {
		t.Errorf("document = %s", st.Invoices[0].Document)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != 200 || rec.Body.Len() < 1000 {
		t.Errorf("index = %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

func TestSampleQRIsAValidBRCode(t *testing.T) {
	rec := httptest.NewRecorder()
	handleSampleQR(rec, httptest.NewRequest(http.MethodGet, "/api/sample-qr", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("sample-qr = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if p := rec.Header().Get("X-Pix-Payload"); !brcode.Valid(p) {
		t.Errorf("payload %q fails its CRC", p)
	}
}

// Regression: ad blockers (EasyPrivacy, uBlock) dropped POST /api/collect
// because it looks like an analytics endpoint, so "Create Pix charges" did
// nothing for anyone running one. Keep every path the page calls clear of
// the words those lists match on.
func TestAPIPathsAvoidAdBlockerFilters(t *testing.T) {
	js, err := static.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	paths := regexp.MustCompile(`api/[A-Za-z0-9/_.${}-]*`).FindAllString(string(js), -1)
	if len(paths) < 5 {
		t.Fatalf("found only %v", paths)
	}
	blocked := regexp.MustCompile(`(?i)(^|/)(collect|track|tracking|analytics|beacon|pixel|ads?|telemetry|metrics|log)(/|$)`)
	for _, p := range paths {
		if blocked.MatchString(p) {
			t.Errorf("%s looks like a tracker to ad blockers", p)
		}
	}
}
