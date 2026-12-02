package kit

import (
	"bytes"
	"context"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/deliver"
	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/reconcile"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden reconciled file")

var now = time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)

type harness struct {
	kit     *Kit
	mock    *jeeves.Mock
	creates map[int]int // HTTP status -> count of POST /v1/pix-charges
	events  []events.Event
	done    chan struct{} // closed when the bus closes and every event is recorded
	dir     string
}

func newHarness(t *testing.T, statePath string, mock *jeeves.Mock) *harness {
	t.Helper()
	h := &harness{creates: map[int]int{}, dir: t.TempDir(), done: make(chan struct{})}
	if mock == nil {
		scripts, err := jeeves.LoadScripts("../../testdata/fixtures/scenarios.json")
		if err != nil {
			t.Fatal(err)
		}
		mock = jeeves.NewMock(scripts)
		mock.Now = func() time.Time { return now }
		mock.Deterministic = true
	}
	mock.OnCall = func(c jeeves.CallLog) {
		if c.Method == http.MethodPost && c.Path == "/v1/pix-charges" {
			h.creates[c.Status]++
		}
	}
	h.mock = mock
	st, err := store.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus()
	bus.Now = func() time.Time { return now }
	sub, _ := bus.Subscribe()
	go func() {
		defer close(h.done)
		for e := range sub {
			h.events = append(h.events, e)
		}
	}()
	h.kit = &Kit{
		Client:      mock,
		Store:       st,
		Bus:         bus,
		Deliver:     deliver.Mock{Dir: filepath.Join(h.dir, "deliveries")},
		MaxAttempts: 3,
		Sleep:       func(context.Context, time.Duration) error { return nil },
	}
	t.Cleanup(func() { _ = bus.Close() })
	return h
}

func sampleInvoices(t *testing.T) []invoice.Invoice {
	t.Helper()
	f, err := os.Open("../../testdata/invoices.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	res, err := invoice.Parse(f, jeeves.Today(now))
	if err != nil {
		t.Fatal(err)
	}
	return res.Valid
}

func TestCollectIsIdempotent(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	h := newHarness(t, state, nil)
	invs := sampleInvoices(t)
	ctx := context.Background()

	out := h.kit.Collect(ctx, invs)
	for _, o := range out {
		if o.Err != nil || o.Action != ActionCreated || o.Delivery == nil {
			t.Fatalf("%s: %+v", o.Invoice.Number, o)
		}
		if o.Invoice.Number == "INV-2043" && o.Attempts != 2 {
			t.Errorf("INV-2043 should succeed on the retry after a 502, took %d", o.Attempts)
		}
	}
	if h.creates[201] != 7 || h.creates[502] != 1 {
		t.Fatalf("creates = %v", h.creates)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "deliveries", "INV-2042", "whatsapp.txt")); err != nil {
		t.Errorf("phone number should get a WhatsApp message: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "deliveries", "INV-2041", "qr.jpg")); err != nil {
		t.Errorf("QR not written: %v", err)
	}

	// Rerun with the store: nothing reaches the API.
	before := h.creates[201] + h.creates[409]
	for _, o := range h.kit.Collect(ctx, invs) {
		if o.Action != ActionTracked {
			t.Errorf("%s rerun action = %s", o.Invoice.Number, o.Action)
		}
	}
	if after := h.creates[201] + h.creates[409]; after != before {
		t.Errorf("rerun hit create %d times", after-before)
	}

	// Lose the store (a crash before it was saved): the externalId makes
	// the API answer 409 and the kit continues with the same charges.
	ids := map[string]string{}
	for _, r := range h.kit.Store.All() {
		ids[r.Invoice.Number] = r.Charge.ID
	}
	lost := newHarness(t, filepath.Join(t.TempDir(), "fresh.json"), h.mock)
	for _, o := range lost.kit.Collect(ctx, invs) {
		if o.Action != ActionRecovered || o.Charge.ID != ids[o.Invoice.Number] {
			t.Errorf("%s: action %s, charge %s, want recovered %s", o.Invoice.Number, o.Action, o.Charge.ID, ids[o.Invoice.Number])
		}
	}
	if lost.creates[201] != 0 || lost.creates[409] != 7 {
		t.Errorf("creates after losing state = %v", lost.creates)
	}
}

func TestFullStoryMatchesGolden(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	h := newHarness(t, state, nil)
	ctx := context.Background()
	h.kit.Collect(ctx, sampleInvoices(t))

	for range 5 {
		h.kit.PollOnce(ctx, false)
	}
	open := h.kit.PollOnce(ctx, true)
	if open.Open != 1 {
		t.Fatalf("after polling, open = %d, want only INV-2046", open.Open)
	}

	if _, err := h.kit.Reissue(ctx, "INV-2042", 0); err == nil {
		t.Error("reissuing a paid invoice should fail")
	}
	o, err := h.kit.Reissue(ctx, "INV-2046", money.BRL(59000))
	if err != nil || o.Charge.Amount != 59000 {
		t.Fatalf("reissue: %+v %v", o, err)
	}
	rec, _ := h.kit.Store.Get("INV-2046")
	if rec.ExternalID != "INV-2046-v2" || len(rec.Superseded) != 1 {
		t.Errorf("record after reissue = %+v", rec)
	}

	if err := h.kit.Poll(ctx, time.Millisecond, true, nil); err != nil {
		t.Fatal(err)
	}

	// A restarted poller on the same state file emits nothing new.
	restarted := newHarness(t, state, h.mock)
	if st := restarted.kit.PollOnce(ctx, false); st.Changed != 0 || st.Checked != 0 {
		t.Errorf("restart re-polled finished charges: %+v", st)
	}

	var buf bytes.Buffer
	rows := reconcile.Build(h.kit.Store.All())
	if err := reconcile.WriteCSV(&buf, rows); err != nil {
		t.Fatal(err)
	}
	golden := "../../testdata/invoices.reconciled.csv"
	if *update {
		if err := os.WriteFile(golden, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("reconciled output differs from golden (run go test ./internal/kit -update)\n got:\n%s\nwant:\n%s", buf.String(), want)
	}

	results := map[string]string{}
	for _, r := range rows {
		results[r.InvoiceNumber] = r.Result
	}
	expect := map[string]string{
		"INV-2041": reconcile.Matched, "INV-2042": reconcile.Matched, "INV-2043": reconcile.Matched,
		"INV-2044": reconcile.Expired, "INV-2045": reconcile.AmountMismatch,
		"INV-2046": reconcile.Matched, "INV-2049": reconcile.Matched,
	}
	for inv, want := range expect {
		if results[inv] != want {
			t.Errorf("%s = %s, want %s", inv, results[inv], want)
		}
	}

	ledger := reconcile.ByEntity(rows)
	if len(ledger) != 2 || ledger[1].Entity != "BR-SP" || ledger[0].Flagged != 1 {
		t.Errorf("ledger = %+v", ledger)
	}
}

func TestEventsFireOncePerChange(t *testing.T) {
	h := newHarness(t, "", nil)
	ctx := context.Background()
	h.kit.Collect(ctx, sampleInvoices(t))
	for range 8 {
		h.kit.PollOnce(ctx, false)
	}
	_ = h.kit.Bus.Close()
	<-h.done

	count := map[string]int{}
	for _, e := range h.events {
		if e.InvoiceNumber == "INV-2049" {
			count[e.Type]++
		}
	}
	// INV-2049: under_review, back to active (review rejected), then paid.
	want := map[string]int{
		events.ChargeCreated: 1, events.ChargeDelivered: 1, events.ChargeUnderReview: 1,
		events.ChargeReviewRejected: 1, events.ChargePaid: 1,
	}
	for k, v := range want {
		if count[k] != v {
			t.Errorf("INV-2049 %s fired %d times, want %d (all: %v)", k, count[k], v, count)
		}
	}
}
