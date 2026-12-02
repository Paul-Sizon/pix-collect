package reconcile

import (
	"bytes"
	"encoding/csv"
	"errors"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

func rec(number, entity string, amount money.BRL, status jeeves.Status, pd *jeeves.PaymentDetails) store.Record {
	return store.Record{
		Invoice:    invoice.Invoice{Number: number, Entity: entity, Amount: amount},
		ExternalID: number,
		Charge:     jeeves.Charge{ID: "ch_" + number, Status: status, Amount: amount, PaymentDetails: pd, PayableUntil: "2027-01-25"},
	}
}

func paid(amount money.BRL) *jeeves.PaymentDetails {
	return &jeeves.PaymentDetails{PaidAmount: amount, PaidAt: "2026-12-02T15:00:00Z", EndToEndID: "E123", PayerName: "Ana", PayerBank: "Banco X"}
}

func TestBuildResults(t *testing.T) {
	cases := []struct {
		name      string
		r         store.Record
		want      string
		wantNote  string
		wantPaid  bool
		wantE2EID string
	}{
		{"paid exactly", rec("A", "", 10000, jeeves.StatusPaid, paid(10000)), Matched, "", true, "E123"},
		{"paid less than charged", rec("B", "", 10000, jeeves.StatusPaid, paid(9000)), AmountMismatch, "paid 90.00, charge 100.00, invoice 100.00", true, "E123"},
		{"paid without details", rec("C", "", 10000, jeeves.StatusPaid, nil), AmountMismatch, "paid without paymentDetails", false, ""},
		{"expired", rec("D", "", 10000, jeeves.StatusExpired, nil), Expired, "Not paid by payableUntil", false, ""},
		{"canceled", rec("E", "", 10000, jeeves.StatusCanceled, nil), Canceled, "", false, ""},
		{"under review", rec("F", "", 10000, jeeves.StatusUnderReview, nil), UnderReview, "Bank review in progress", false, ""},
		{"active", rec("G", "", 10000, jeeves.StatusActive, nil), StillOpen, "", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rows := Build([]store.Record{c.r})
			if len(rows) != 1 {
				t.Fatalf("got %d rows", len(rows))
			}
			r := rows[0]
			if r.Result != c.want {
				t.Errorf("result = %s, want %s", r.Result, c.want)
			}
			if c.wantNote != "" && !strings.Contains(r.Notes, c.wantNote) {
				t.Errorf("notes = %q, want it to contain %q", r.Notes, c.wantNote)
			}
			if (r.PaidAmount != nil) != c.wantPaid {
				t.Errorf("paid amount set = %v, want %v", r.PaidAmount != nil, c.wantPaid)
			}
			if r.EndToEndID != c.wantE2EID {
				t.Errorf("endToEndId = %q, want %q", r.EndToEndID, c.wantE2EID)
			}
		})
	}
}

func TestBuildFlagsChargeThatDiffersFromInvoice(t *testing.T) {
	// The payer paid the charge in full, but the charge itself was for a
	// different amount than the invoice: finance must still see it.
	r := rec("A", "", 10000, jeeves.StatusPaid, paid(12000))
	r.Charge.Amount = 12000
	if got := Build([]store.Record{r})[0].Result; got != AmountMismatch {
		t.Errorf("result = %s, want %s", got, AmountMismatch)
	}
}

func TestBuildSkipsInvoicesWithoutCharge(t *testing.T) {
	rows := Build([]store.Record{{Invoice: invoice.Invoice{Number: "X"}}})
	if len(rows) != 0 {
		t.Errorf("got %d rows for an invoice that never got a charge", len(rows))
	}
}

func TestBuildKeepsRecordNotes(t *testing.T) {
	r := rec("A", "", 10000, jeeves.StatusExpired, nil)
	r.Notes = []string{"reissued from charge ch_old"}
	got := Build([]store.Record{r})[0].Notes
	if got != "reissued from charge ch_old; Not paid by payableUntil" {
		t.Errorf("notes = %q", got)
	}
	if r.Notes[0] != "reissued from charge ch_old" || len(r.Notes) != 1 {
		t.Error("Build modified the record's notes")
	}
}

func TestWriteCSVQuotesAndColumns(t *testing.T) {
	r := rec("INV-1", "BR-SP", 184000, jeeves.StatusPaid, paid(184000))
	r.Charge.PaymentDetails.PayerName = `Acme, "Tintas" Ltda` // comma and quotes must survive
	var buf bytes.Buffer
	if err := WriteCSV(&buf, Build([]store.Record{r})); err != nil {
		t.Fatal(err)
	}
	all, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("output is not valid CSV: %v", err)
	}
	if len(all) != 2 || len(all[0]) != len(Columns) || len(all[1]) != len(Columns) {
		t.Fatalf("shape = %d rows, header %d cols", len(all), len(all[0]))
	}
	got := map[string]string{}
	for i, c := range Columns {
		got[c] = all[1][i]
	}
	want := map[string]string{
		"invoice_number": "INV-1", "entity": "BR-SP", "invoice_amount_brl": "1840.00", "paid_amount_brl": "1840.00",
		"status": "paid", "reconcile_result": "matched", "end_to_end_id": "E123", "payer_name": `Acme, "Tintas" Ltda`,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestWriteCSVLeavesUnpaidAmountEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCSV(&buf, Build([]store.Record{rec("A", "", 100, jeeves.StatusActive, nil)})); err != nil {
		t.Fatal(err)
	}
	all, _ := csv.NewReader(&buf).ReadAll()
	if paidCol := all[1][5]; paidCol != "" {
		t.Errorf("paid_amount_brl = %q for an unpaid charge, want empty (not 0.00)", paidCol)
	}
}

func TestByEntity(t *testing.T) {
	rows := Build([]store.Record{
		rec("A", "BR-SP", 10000, jeeves.StatusPaid, paid(10000)),
		rec("B", "BR-SP", 5000, jeeves.StatusPaid, paid(4500)),
		rec("C", "BR-SP", 2000, jeeves.StatusActive, nil),
		rec("D", "BR-RJ", 3000, jeeves.StatusExpired, nil),
		rec("E", "BR-RJ", 700, jeeves.StatusUnderReview, nil),
		rec("F", "", 100, jeeves.StatusCanceled, nil),
	})
	got := ByEntity(rows)
	want := []EntityTotal{
		{Entity: "(none)", Invoices: 1, Lost: 100},
		{Entity: "BR-RJ", Invoices: 2, Open: 700, Lost: 3000},
		{Entity: "BR-SP", Invoices: 3, Paid: 2, Collected: 14500, Open: 2000, Flagged: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entities: %+v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entity %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestWriteEntityCSV(t *testing.T) {
	var buf bytes.Buffer
	err := WriteEntityCSV(&buf, []EntityTotal{{Entity: "BR-SP", Invoices: 3, Paid: 2, Collected: 14500, Open: 2000, Flagged: 1}})
	if err != nil {
		t.Fatal(err)
	}
	want := "entity,invoices,paid,collected_brl,open_brl,lost_brl,flagged\nBR-SP,3,2,145.00,20.00,0.00,1\n"
	if buf.String() != want {
		t.Errorf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestWritersReportErrors(t *testing.T) {
	rows := Build([]store.Record{rec("A", "", 100, jeeves.StatusActive, nil)})
	if WriteCSV(failWriter{}, rows) == nil {
		t.Error("WriteCSV hid a write error")
	}
	if WriteEntityCSV(failWriter{}, ByEntity(rows)) == nil {
		t.Error("WriteEntityCSV hid a write error")
	}
}
