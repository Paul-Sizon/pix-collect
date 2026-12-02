package cli

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/deliver"
	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/kit"
	"github.com/Paul-Sizon/pix-collect/internal/reconcile"
)

// stdout runs fn and returns what it printed, without color.
func stdout(t *testing.T, fn func()) string {
	t.Helper()
	prevColor, prevOut := color, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	color, os.Stdout = false, w
	defer func() { color, os.Stdout = prevColor, prevOut }()
	fn()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

func TestPrintOutcome(t *testing.T) {
	inv := invoice.Invoice{Number: "INV-1", Amount: 8000}
	d := &deliver.Delivery{Channel: deliver.WhatsApp, To: "+55 11 99999-0001", MessagePath: "out/INV-1/whatsapp.txt"}
	cases := []struct {
		o    kit.Outcome
		want []string
	}{
		{kit.Outcome{Invoice: inv, Action: kit.ActionCreated, Attempts: 1, Delivery: d}, []string{"✓ INV-1", "R$ 80,00", "201 created", "→ whatsapp to +55 11 99999-0001"}},
		{kit.Outcome{Invoice: inv, Action: kit.ActionCreated, Attempts: 3}, []string{"retried same body", "(3 attempts)"}},
		{kit.Outcome{Invoice: inv, Action: kit.ActionRecovered, Charge: jeeves.Charge{ID: "0123456789abcdef"}, Delivery: d}, []string{"↺", "409", "01234567…", "re-sent the same code"}},
		{kit.Outcome{Invoice: inv, Action: kit.ActionTracked, Charge: jeeves.Charge{Status: jeeves.StatusPaid}}, []string{"already tracked locally", "(paid)"}},
		{kit.Outcome{Invoice: inv, Action: kit.ActionFailed, Err: errors.New("jeeves: 400 bad")}, []string{"✗ INV-1", "jeeves: 400 bad"}},
	}
	for _, c := range cases {
		got := stdout(t, func() { PrintOutcome(c.o) })
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: output %q is missing %q", c.o.Action, got, w)
			}
		}
	}
}

func TestPrintRejectedAndEvents(t *testing.T) {
	got := stdout(t, func() {
		PrintRejected([]invoice.Rejection{{Line: 8, Number: "", Reasons: []string{"bad CPF", "bad amount"}}})
		PrintEvent(events.Event{Type: events.ChargeCreated, InvoiceNumber: "INV-1"}) // already shown by collect
		PrintEvent(events.Event{Type: events.ChargePaid, InvoiceNumber: "INV-2",
			PaymentDetails: &jeeves.PaymentDetails{PaidAmount: 8000, PayerBank: "Banco X", EndToEndID: "E9"}})
		PrintEvent(events.Event{Type: events.ChargeExpired, InvoiceNumber: "INV-3", Detail: "active → expired"})
	})
	for _, w := range []string{"(no number)", "line 8", "bad CPF", "bad amount", "INV-2", "R$ 80,00 via Banco X, e2e E9", "INV-3", "active → expired"} {
		if !strings.Contains(got, w) {
			t.Errorf("output is missing %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "INV-1") {
		t.Error("created events are printed twice")
	}
}

func TestPrintRows(t *testing.T) {
	got := stdout(t, func() {
		Section(3, "Reconcile")
		Note("%d rows", 2)
		PrintRows([]reconcile.Row{
			{InvoiceNumber: "INV-1", ExternalID: "INV-1", InvoiceAmount: 8000, Status: jeeves.StatusPaid, Result: reconcile.Matched, EndToEndID: "E1"},
			{InvoiceNumber: "INV-2", ExternalID: "INV-2", InvoiceAmount: 100, Status: jeeves.StatusExpired, Result: reconcile.Expired, Notes: "Not paid"},
		})
	})
	for _, w := range []string{"3 Reconcile", "2 rows", "bank reference / note", "E1", "expired", "Not paid"} {
		if !strings.Contains(got, w) {
			t.Errorf("output is missing %q:\n%s", w, got)
		}
	}
}

func TestServeReportsListenErrors(t *testing.T) {
	if err := Serve("256.0.0.1:bad", nil); err == nil {
		t.Error("bad address accepted")
	}
}
