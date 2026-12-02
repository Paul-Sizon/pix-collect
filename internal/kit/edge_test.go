package kit

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

// faulty wraps a client and replaces individual calls.
type faulty struct {
	jeeves.Client
	create        func(context.Context, jeeves.CreateRequest) (jeeves.Charge, error)
	get           func(context.Context, string) (jeeves.Charge, error)
	creates, gets int
}

func (f *faulty) Create(ctx context.Context, req jeeves.CreateRequest) (jeeves.Charge, error) {
	f.creates++
	if f.create != nil {
		return f.create(ctx, req)
	}
	return f.Client.Create(ctx, req)
}

func (f *faulty) Get(ctx context.Context, id string) (jeeves.Charge, error) {
	f.gets++
	if f.get != nil {
		return f.get(ctx, id)
	}
	return f.Client.Get(ctx, id)
}

func apiErr(code int) error {
	return &jeeves.APIError{StatusCode: code, Message: http.StatusText(code)}
}

func one(t *testing.T, number string) invoice.Invoice {
	t.Helper()
	for _, inv := range sampleInvoices(t) {
		if inv.Number == number {
			return inv
		}
	}
	t.Fatalf("%s not in sample", number)
	return invoice.Invoice{}
}

func TestCreateGivesUpAfterMaxAttempts(t *testing.T) {
	h := newHarness(t, "", nil)
	f := &faulty{Client: h.mock, create: func(context.Context, jeeves.CreateRequest) (jeeves.Charge, error) {
		return jeeves.Charge{}, apiErr(http.StatusBadGateway)
	}}
	h.kit.Client = f
	o := h.kit.Collect(context.Background(), []invoice.Invoice{one(t, "INV-2041")})[0]
	if o.Action != ActionFailed || o.Attempts != 3 || f.creates != 3 {
		t.Errorf("action %s after %d attempts (%d calls), want failed after 3", o.Action, o.Attempts, f.creates)
	}
	if _, ok := h.kit.Store.Get("INV-2041"); ok {
		t.Error("a failed create was stored")
	}
}

func TestCreateDoesNotRetryClientErrors(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusUnprocessableEntity} {
		h := newHarness(t, "", nil)
		f := &faulty{Client: h.mock, create: func(context.Context, jeeves.CreateRequest) (jeeves.Charge, error) {
			return jeeves.Charge{}, apiErr(code)
		}}
		h.kit.Client = f
		o := h.kit.Collect(context.Background(), []invoice.Invoice{one(t, "INV-2041")})[0]
		if o.Action != ActionFailed || f.creates != 1 {
			t.Errorf("%d: action %s after %d calls, want failed after 1", code, o.Action, f.creates)
		}
	}
}

func TestConflictWithoutChargeIDFallsBackToList(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "", nil)
	inv := one(t, "INV-2046")
	first := h.kit.Collect(ctx, []invoice.Invoice{inv})[0]

	// Same API, lost local state, and a 409 that doesn't say which charge.
	lost := newHarness(t, "", h.mock)
	lost.kit.Client = &faulty{Client: h.mock, create: func(context.Context, jeeves.CreateRequest) (jeeves.Charge, error) {
		return jeeves.Charge{}, apiErr(http.StatusConflict)
	}}
	o := lost.kit.Collect(ctx, []invoice.Invoice{inv})[0]
	if o.Action != ActionRecovered || o.Charge.ID != first.Charge.ID {
		t.Errorf("got %s %s, want recovered %s", o.Action, o.Charge.ID, first.Charge.ID)
	}

	// If even the list can't find it, fail loudly rather than create again.
	other := one(t, "INV-2041")
	o = lost.kit.Collect(ctx, []invoice.Invoice{other})[0]
	if o.Action != ActionFailed || o.Err == nil || !strings.Contains(o.Err.Error(), "no charge found") {
		t.Errorf("got %s, %v", o.Action, o.Err)
	}
}

func TestCollectStopsWhenCanceled(t *testing.T) {
	h := newHarness(t, "", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, o := range h.kit.Collect(ctx, sampleInvoices(t)) {
		if o.Action != ActionFailed || !errors.Is(o.Err, context.Canceled) {
			t.Errorf("%s: %s %v", o.Invoice.Number, o.Action, o.Err)
		}
	}
	if n := h.creates[201] + h.creates[502]; n != 0 {
		t.Errorf("%d creates after cancel", n)
	}
}

func TestPollNeverGuessesOnError(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "", nil)
	h.kit.Collect(ctx, []invoice.Invoice{one(t, "INV-2041")})
	h.kit.Client = &faulty{Client: h.mock, get: func(context.Context, string) (jeeves.Charge, error) {
		return jeeves.Charge{}, apiErr(http.StatusInternalServerError)
	}}
	st := h.kit.PollOnce(ctx, false)
	if len(st.Errors) != 1 || st.Open != 1 || st.Changed != 0 {
		t.Errorf("stats = %+v", st)
	}
	if rec, _ := h.kit.Store.Get("INV-2041"); rec.Status() != jeeves.StatusActive {
		t.Errorf("status after a failed poll = %s", rec.Status())
	}
}

func TestBatchPollUsesOneListCall(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "", nil)
	h.mock.SetAutoAdvance(false) // nothing moves: every charge stays in the list
	h.kit.Collect(ctx, sampleInvoices(t))

	f := &faulty{Client: h.mock}
	h.kit.Client = f
	st := h.kit.PollOnce(ctx, true)
	if st.Checked != 7 || f.gets != 0 {
		t.Errorf("batch poll checked %d with %d GETs, want 7 with 0", st.Checked, f.gets)
	}
	h.kit.PollOnce(ctx, false)
	if f.gets != 7 {
		t.Errorf("per-charge poll made %d GETs, want 7", f.gets)
	}
}

func TestReissueVersionsTheExternalID(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "", nil)
	first := h.kit.Collect(ctx, []invoice.Invoice{one(t, "INV-2046")})[0]

	o, err := h.kit.Reissue(ctx, "INV-2046", money.BRL(59000))
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := h.kit.Store.Get("INV-2046")
	if rec.ExternalID != "INV-2046-v2" || rec.Version != 2 || o.Charge.Amount != 59000 || rec.Invoice.Amount != 59000 {
		t.Errorf("record = %s v%d, amount %s", rec.ExternalID, rec.Version, o.Charge.Amount)
	}
	if len(rec.Superseded) != 1 || rec.Superseded[0] != first.Charge.ID {
		t.Errorf("superseded = %v", rec.Superseded)
	}
	if old, _ := h.mock.Peek(first.Charge.ID); old.Status != jeeves.StatusCanceled {
		t.Errorf("old charge is %s, want canceled", old.Status)
	}
	if o.Delivery == nil {
		t.Error("the new charge was not sent to the payer")
	}

	if _, err := h.kit.Reissue(ctx, "INV-2046", 0); err != nil {
		t.Fatal(err)
	}
	rec, _ = h.kit.Store.Get("INV-2046")
	if rec.ExternalID != "INV-2046-v3" || len(rec.Superseded) != 2 || rec.Invoice.Amount != 59000 {
		t.Errorf("second reissue = %s, superseded %v, amount %s", rec.ExternalID, rec.Superseded, rec.Invoice.Amount)
	}
}

func TestReissueRefusesPaidReviewedAndUnknown(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "", nil)
	h.mock.SetAutoAdvance(false)
	h.kit.Collect(ctx, []invoice.Invoice{one(t, "INV-2041"), one(t, "INV-2042")})
	ids := map[string]string{}
	for _, r := range h.kit.Store.All() {
		ids[r.Invoice.Number] = r.Charge.ID
	}
	if _, err := h.mock.Simulate(ids["INV-2041"], jeeves.StatusPaid, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.mock.Simulate(ids["INV-2042"], jeeves.StatusUnderReview, 0); err != nil {
		t.Fatal(err)
	}
	h.kit.PollOnce(ctx, false)

	for number, want := range map[string]string{"INV-2041": "already paid", "INV-2042": "review pending", "INV-9999": "not tracked"} {
		if _, err := h.kit.Reissue(ctx, number, 0); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", number, err, want)
		}
	}
	if h.creates[201] != 2 {
		t.Errorf("a refused reissue still created a charge (%v)", h.creates)
	}
}

// Regression: the cancel used to be kept only in memory. If the replacement
// create then failed, the store still said "active", and the next poll
// reported the cancel a second time.
func TestReissueSavesTheCancelWhenCreateFails(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, "", nil)
	h.kit.Collect(ctx, []invoice.Invoice{one(t, "INV-2046")})

	h.kit.Client = &faulty{Client: h.mock, create: func(context.Context, jeeves.CreateRequest) (jeeves.Charge, error) {
		return jeeves.Charge{}, apiErr(http.StatusUnprocessableEntity)
	}}
	if _, err := h.kit.Reissue(ctx, "INV-2046", 0); err == nil {
		t.Fatal("expected the create to fail")
	}
	if rec, _ := h.kit.Store.Get("INV-2046"); rec.Status() != jeeves.StatusCanceled || rec.ExternalID != "INV-2046" {
		t.Errorf("stored %s %s, want the original externalId, canceled", rec.ExternalID, rec.Status())
	}

	h.kit.Client = h.mock
	h.kit.PollOnce(ctx, false)
	_ = h.kit.Bus.Close()
	<-h.done
	canceled := 0
	for _, e := range h.events {
		if e.Type == events.ChargeCanceled {
			canceled++
		}
	}
	if canceled != 1 {
		t.Errorf("cancel reported %d times, want once", canceled)
	}

	// The operator retries: the kit doesn't cancel again and moves to v2.
	if _, err := h.kit.Reissue(ctx, "INV-2046", 0); err != nil {
		t.Fatal(err)
	}
	if rec, _ := h.kit.Store.Get("INV-2046"); rec.ExternalID != "INV-2046-v2" {
		t.Errorf("retry produced %s", rec.ExternalID)
	}
}
