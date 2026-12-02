// Package reconcile turns tracked charges into a file the customer's ERP
// can import: one row per invoice, with the bank-side reference (endToEndId)
// for paid ones and a clear result for everything else.
package reconcile

import (
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

// Results. These are kit values, not Jeeves fields.
const (
	Matched        = "matched"         // paid, and paidAmount = charge amount = invoice amount
	AmountMismatch = "amount_mismatch" // paid, but the numbers differ (defensive: the docs say a charge is paid exactly)
	Expired        = "expired"
	Canceled       = "canceled"
	UnderReview    = "under_review" // not paid yet: keep polling
	StillOpen      = "still_open"
)

var Columns = []string{
	"invoice_number", "entity", "charge_id", "external_id", "invoice_amount_brl",
	"paid_amount_brl", "status", "reconcile_result", "paid_at", "end_to_end_id",
	"payer_name", "payer_bank", "payable_until", "notes",
}

type Row struct {
	InvoiceNumber string        `json:"invoiceNumber"`
	Entity        string        `json:"entity"`
	ChargeID      string        `json:"chargeId"`
	ExternalID    string        `json:"externalId"`
	InvoiceAmount money.BRL     `json:"invoiceAmount"`
	PaidAmount    *money.BRL    `json:"paidAmount,omitempty"`
	Status        jeeves.Status `json:"status"`
	Result        string        `json:"result"`
	PaidAt        string        `json:"paidAt,omitempty"`
	EndToEndID    string        `json:"endToEndId,omitempty"`
	PayerName     string        `json:"payerName,omitempty"`
	PayerBank     string        `json:"payerBank,omitempty"`
	PayableUntil  string        `json:"payableUntil"`
	Notes         string        `json:"notes,omitempty"`
}

func Build(recs []store.Record) []Row {
	rows := make([]Row, 0, len(recs))
	for _, r := range recs {
		if r.Charge.ID == "" {
			continue
		}
		rows = append(rows, row(r))
	}
	return rows
}

func row(r store.Record) Row {
	ch := r.Charge
	out := Row{
		InvoiceNumber: r.Invoice.Number,
		Entity:        r.Invoice.Entity,
		ChargeID:      ch.ID,
		ExternalID:    r.ExternalID,
		InvoiceAmount: r.Invoice.Amount,
		Status:        ch.Status,
		PayableUntil:  ch.PayableUntil,
	}
	notes := append([]string(nil), r.Notes...)

	switch ch.Status {
	case jeeves.StatusPaid:
		out.Result = Matched
		if pd := ch.PaymentDetails; pd != nil {
			paid := pd.PaidAmount
			out.PaidAmount = &paid
			out.PaidAt, out.EndToEndID = pd.PaidAt, pd.EndToEndID
			out.PayerName, out.PayerBank = pd.PayerName, pd.PayerBank
			if paid != ch.Amount || ch.Amount != r.Invoice.Amount {
				out.Result = AmountMismatch
				notes = append(notes, fmt.Sprintf("paid %s, charge %s, invoice %s", paid, ch.Amount, r.Invoice.Amount))
			}
		} else {
			out.Result = AmountMismatch
			notes = append(notes, "paid without paymentDetails: check by hand")
		}
	case jeeves.StatusExpired:
		out.Result = Expired
		notes = append(notes, "Not paid by payableUntil")
	case jeeves.StatusCanceled:
		out.Result = Canceled
	case jeeves.StatusUnderReview:
		out.Result = UnderReview
		notes = append(notes, "Bank review in progress, not paid yet")
	default:
		out.Result = StillOpen
	}
	out.Notes = strings.Join(notes, "; ")
	return out
}

func WriteCSV(w io.Writer, rows []Row) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(Columns); err != nil {
		return err
	}
	for _, r := range rows {
		paid := ""
		if r.PaidAmount != nil {
			paid = r.PaidAmount.String()
		}
		rec := []string{
			r.InvoiceNumber, r.Entity, r.ChargeID, r.ExternalID, r.InvoiceAmount.String(),
			paid, string(r.Status), r.Result, r.PaidAt, r.EndToEndID,
			r.PayerName, r.PayerBank, r.PayableUntil, r.Notes,
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// EntityTotal is one line of the per-entity ledger.
type EntityTotal struct {
	Entity    string    `json:"entity"`
	Invoices  int       `json:"invoices"`
	Paid      int       `json:"paid"`
	Collected money.BRL `json:"collected"`
	Open      money.BRL `json:"open"` // still_open or under_review
	Lost      money.BRL `json:"lost"` // expired or canceled, needs a new charge
	Flagged   int       `json:"flagged"`
}

// ByEntity groups rows for a multi-entity ledger export.
func ByEntity(rows []Row) []EntityTotal {
	m := map[string]*EntityTotal{}
	for _, r := range rows {
		e := r.Entity
		if e == "" {
			e = "(none)"
		}
		t := m[e]
		if t == nil {
			t = &EntityTotal{Entity: e}
			m[e] = t
		}
		t.Invoices++
		switch r.Result {
		case Matched, AmountMismatch:
			t.Paid++
			if r.PaidAmount != nil {
				t.Collected += *r.PaidAmount
			}
			if r.Result == AmountMismatch {
				t.Flagged++
			}
		case StillOpen, UnderReview:
			t.Open += r.InvoiceAmount
		case Expired, Canceled:
			t.Lost += r.InvoiceAmount
		}
	}
	out := make([]EntityTotal, 0, len(m))
	for _, t := range m {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Entity < out[j].Entity })
	return out
}

func WriteEntityCSV(w io.Writer, totals []EntityTotal) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"entity", "invoices", "paid", "collected_brl", "open_brl", "lost_brl", "flagged"}); err != nil {
		return err
	}
	for _, t := range totals {
		if err := cw.Write([]string{
			t.Entity, fmt.Sprint(t.Invoices), fmt.Sprint(t.Paid), t.Collected.String(),
			t.Open.String(), t.Lost.String(), fmt.Sprint(t.Flagged),
		}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
