package cli

import (
	"fmt"
	"os"

	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/kit"
	"github.com/Paul-Sizon/pix-collect/internal/reconcile"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

// PrintRejected lists rows that never reach the API.
func PrintRejected(rej []invoice.Rejection) {
	for _, r := range rej {
		num := r.Number
		if num == "" {
			num = "(no number)"
		}
		fmt.Printf("  %s %s %s %s\n", Red("✗"), Pad(num, 10), Dim(fmt.Sprintf("line %-3d", r.Line)), r.Reasons[0])
		for _, more := range r.Reasons[1:] {
			fmt.Printf("    %s %s\n", Pad("", 18), more)
		}
	}
}

// PrintOutcome prints one collect result.
func PrintOutcome(o kit.Outcome) {
	amt := Pad(o.Invoice.Amount.Display(), 13)
	num := Pad(o.Invoice.Number, 10)
	switch {
	case o.Err != nil && o.Action == kit.ActionFailed:
		fmt.Printf("  %s %s %s %s\n", Red("✗"), num, amt, Red(o.Err.Error()))
		return
	case o.Action == kit.ActionCreated && o.Attempts > 1:
		fmt.Printf("  %s %s %s %s\n", Green("✓"), num, amt, Yellow(fmt.Sprintf("502 Pix provider failed → retried same body → 201 (%d attempts)", o.Attempts)))
	case o.Action == kit.ActionCreated:
		fmt.Printf("  %s %s %s %s\n", Green("✓"), num, amt, "201 created")
	case o.Action == kit.ActionRecovered:
		fmt.Printf("  %s %s %s %s\n", Yellow("↺"), num, amt, Yellow("409 externalId exists → continued with "+short(o.Charge.ID)+", no second charge"))
	case o.Action == kit.ActionTracked:
		fmt.Printf("  %s %s %s %s\n", Dim("="), num, amt, Dim("already tracked locally, no API call ("+string(o.Charge.Status)+")"))
	}
	if o.Delivery != nil {
		verb := "→ "
		if o.Action == kit.ActionRecovered {
			verb = "→ re-sent the same code by "
		}
		fmt.Printf("    %s %s\n", Dim(verb+string(o.Delivery.Channel)+" to "+o.Delivery.To+":"), Dim(o.Delivery.MessagePath))
	}
	if o.Err != nil {
		fmt.Printf("    %s\n", Red(o.Err.Error()))
	}
}

// PrintEvent prints one kit event as a line in a live feed.
func PrintEvent(e events.Event) {
	icon, paint := "•", Cyan
	switch e.Type {
	case events.ChargePaid:
		icon, paint = "●", Green
	case events.ChargeUnderReview, events.ChargeReviewRejected:
		icon, paint = "◐", Yellow
	case events.ChargeExpired, events.ChargeCanceled:
		icon, paint = "○", Red
	case events.ChargeCreated, events.ChargeDelivered:
		return // the collect step already printed these
	}
	line := fmt.Sprintf("  %s %s %s", paint(icon), Pad(e.InvoiceNumber, 10), paint(Pad(e.Type, 26)))
	if e.PaymentDetails != nil {
		line += Dim(fmt.Sprintf(" %s via %s, e2e %s", e.PaymentDetails.PaidAmount.Display(), e.PaymentDetails.PayerBank, e.PaymentDetails.EndToEndID))
	} else if e.Detail != "" {
		line += Dim(" " + e.Detail)
	}
	fmt.Println(line)
}

// WriteOutputs writes the reconciled CSV and the entity ledger, and prints
// the reconciled table.
func WriteOutputs(p Paths, recs []store.Record) ([]reconcile.Row, error) {
	rows := reconcile.Build(recs)
	f, err := os.Create(p.Reconciled())
	if err != nil {
		return nil, err
	}
	if err := reconcile.WriteCSV(f, rows); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	lf, err := os.Create(p.Ledger())
	if err != nil {
		return nil, err
	}
	if err := reconcile.WriteEntityCSV(lf, reconcile.ByEntity(rows)); err != nil {
		_ = lf.Close()
		return nil, err
	}
	// A failed close can mean the data never reached the disk.
	return rows, lf.Close()
}

func PrintRows(rows []reconcile.Row) {
	fmt.Printf("  %s\n", Dim(fmt.Sprintf("%-10s %-14s %-13s %-12s %-15s %s", "invoice", "external_id", "amount", "status", "result", "bank reference / note")))
	for _, r := range rows {
		ref := r.EndToEndID
		if ref == "" {
			ref = r.Notes
		}
		fmt.Printf("  %-10s %-14s %-13s %s %s %s\n", r.InvoiceNumber, r.ExternalID, r.InvoiceAmount.Display(), Status(r.Status), Result(r.Result), Dim(ref))
	}
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8] + "…"
	}
	return id
}
