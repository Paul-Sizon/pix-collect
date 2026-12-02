package jeeves

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func newTestMock(scripts map[string]Script) *Mock {
	m := NewMock(scripts)
	m.Now = func() time.Time { return time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC) }
	return m
}

func req(ext string) CreateRequest {
	return CreateRequest{
		Amount:     15075,
		PayerData:  PayerData{Name: "Global Tech", PersonType: PersonLegal, DocumentNumber: "12345678000195"},
		ExternalID: ext,
	}
}

func TestCreateDefaultsAndShape(t *testing.T) {
	m := newTestMock(nil)
	ch, err := m.Create(context.Background(), req("INV-789"))
	if err != nil {
		t.Fatal(err)
	}
	// No dueDate: 365 days out with daysPayableAfterDue 0, as documented.
	if ch.DueDate != "2027-12-02" || ch.DaysPayableAfterDue != 0 || ch.PayableUntil != "2027-12-02" {
		t.Errorf("dates = %s +%d -> %s", ch.DueDate, ch.DaysPayableAfterDue, ch.PayableUntil)
	}
	if ch.Status != StatusActive || ch.PixCopyPaste == nil || ch.QRCodeImage == nil {
		t.Errorf("charge = %+v", ch)
	}
	raw, _ := json.Marshal(ch)
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	for _, f := range []string{"id", "status", "externalId", "amount", "dueDate", "daysPayableAfterDue", "payableUntil", "payerData", "pixCopyPaste", "qrCodeImage", "createdAt", "updatedAt"} {
		if _, ok := fields[f]; !ok {
			t.Errorf("response is missing %s", f)
		}
	}

	days := 30
	r := req("INV-790")
	r.DueDate, r.DaysPayableAfterDue = "2027-01-15", &days
	ch, _ = m.Create(context.Background(), r)
	if ch.PayableUntil != "2027-02-14" {
		t.Errorf("payableUntil = %s", ch.PayableUntil)
	}
}

func TestDuplicateExternalIDIs409WithChargeID(t *testing.T) {
	m := newTestMock(nil)
	first, _ := m.Create(context.Background(), req("INV-1"))
	_, err := m.Create(context.Background(), req("INV-1"))
	apiErr := AsAPIError(err)
	if apiErr == nil || apiErr.StatusCode != http.StatusConflict || apiErr.ExistingChargeID() != first.ID {
		t.Fatalf("err = %#v", err)
	}
	if apiErr.Message != "The externalId is already used by another charge." {
		t.Errorf("message = %q", apiErr.Message)
	}
}

func TestValidation(t *testing.T) {
	m := newTestMock(nil)
	bad := req("X")
	bad.Amount = 0
	if e := AsAPIError(func() error { _, err := m.Create(context.Background(), bad); return err }()); e == nil || e.StatusCode != http.StatusBadRequest {
		t.Errorf("zero amount: %v", e)
	}
	bad = req("X")
	bad.DueDate = "2026-12-01"
	if _, err := m.Create(context.Background(), bad); AsAPIError(err) == nil {
		t.Error("past dueDate accepted")
	}
}

func TestScriptsAndCancel(t *testing.T) {
	m := newTestMock(map[string]Script{
		"A": {Steps: []Step{{Status: StatusUnderReview}, {Status: StatusActive}, {Status: StatusPaid}}},
		"B": {CreateFailures: 1},
	})
	ctx := context.Background()
	a, _ := m.Create(ctx, req("A"))
	for _, want := range []Status{StatusUnderReview, StatusActive, StatusPaid, StatusPaid} {
		got, _ := m.Get(ctx, a.ID)
		if got.Status != want {
			t.Fatalf("status = %s, want %s", got.Status, want)
		}
	}
	got, _ := m.Get(ctx, a.ID)
	if got.PaymentDetails == nil || got.PaymentDetails.PaidAmount != got.Amount || len(got.PaymentDetails.EndToEndID) != 32 {
		t.Errorf("paymentDetails = %+v", got.PaymentDetails)
	}
	if _, err := m.Cancel(ctx, a.ID); AsAPIError(err) == nil || AsAPIError(err).StatusCode != http.StatusConflict {
		t.Errorf("cancel on paid = %v", err)
	}

	if _, err := m.Create(ctx, req("B")); !Retryable(err) {
		t.Fatalf("first create should be a retryable 502, got %v", err)
	}
	b, err := m.Create(ctx, req("B"))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := m.Cancel(ctx, b.ID); err != nil || c.Status != StatusCanceled {
		t.Errorf("cancel = %v %v", c.Status, err)
	}
}

func TestListFiltersAndPages(t *testing.T) {
	m := newTestMock(nil)
	m.AutoAdvance = false
	ctx := context.Background()
	for _, id := range []string{"A", "B", "C"} {
		_, _ = m.Create(ctx, req(id))
	}
	res, _ := m.List(ctx, ListQuery{Status: []Status{StatusActive}, PageSize: 2, Page: 2})
	if res.Count != 3 || len(res.Rows) != 1 {
		t.Errorf("page 2 = %d rows of %d", len(res.Rows), res.Count)
	}
	res, _ = m.List(ctx, ListQuery{ExternalID: "B"})
	if len(res.Rows) != 1 || *res.Rows[0].ExternalID != "B" {
		t.Errorf("by externalId = %+v", res.Rows)
	}
}

func TestMockPersistsBetweenProcesses(t *testing.T) {
	path := t.TempDir() + "/api.json"
	scripts := map[string]Script{"A": {Steps: []Step{{Status: StatusActive}, {Status: StatusPaid}}}}
	a := newTestMock(scripts)
	if err := a.PersistTo(path); err != nil {
		t.Fatal(err)
	}
	ch, _ := a.Create(context.Background(), req("A"))
	_, _ = a.Get(context.Background(), ch.ID)

	b := newTestMock(scripts)
	if err := b.PersistTo(path); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(context.Background(), req("A")); AsAPIError(err) == nil {
		t.Error("second process could create a duplicate")
	}
	if got, _ := b.Get(context.Background(), ch.ID); got.Status != StatusPaid {
		t.Errorf("script did not resume: %s", got.Status)
	}
}
