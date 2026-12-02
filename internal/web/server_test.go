package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
