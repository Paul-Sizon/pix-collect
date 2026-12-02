// Package invoice reads an unpaid-invoice export and checks every row against
// the Pix charge rules before anything is sent. Column names are a kit
// convention, not any ERP's official export.
package invoice

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

// Columns of invoices.csv, in order.
var Columns = []string{
	"invoice_number", "payer_name", "person_type", "document_number", "amount_brl",
	"due_date", "days_payable_after_due", "memo", "notify_to", "entity",
}

const utf8BOM = "\xef\xbb\xbf"

type Invoice struct {
	Line                int // 1-based line in the file, header is line 1
	Number              string
	PayerName           string
	PersonType          jeeves.PersonType
	Document            string // digits only
	Amount              money.BRL
	DueDate             string // YYYY-MM-DD or empty
	DaysPayableAfterDue *int
	Memo                string
	NotifyTo            string // email or phone, for the delivery mock only
	Entity              string // optional, kit-only
}

type Rejection struct {
	Line    int
	Number  string
	Reasons []string
}

func (r Rejection) Error() string {
	return fmt.Sprintf("line %d (%s): %s", r.Line, r.Number, strings.Join(r.Reasons, "; "))
}

type Result struct {
	Valid    []Invoice
	Rejected []Rejection
}

// Parse reads the CSV. today is the Brasilia calendar date, used for the
// dueDate window (today to 365 days ahead).
func Parse(r io.Reader, today time.Time) (Result, error) {
	cr := csv.NewReader(r)
	cr.TrimLeadingSpace = true
	header, err := cr.Read()
	if err != nil {
		return Result{}, fmt.Errorf("read header: %w", err)
	}
	idx := map[string]int{}
	for i, h := range header {
		idx[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, utf8BOM)))] = i
	}
	for _, c := range []string{"invoice_number", "payer_name", "person_type", "document_number", "amount_brl"} {
		if _, ok := idx[c]; !ok {
			return Result{}, fmt.Errorf("missing required column %q", c)
		}
	}
	col := func(rec []string, name string) string {
		i, ok := idx[name]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}

	var res Result
	seen := map[string]int{}
	line := 1
	for {
		rec, err := cr.Read()
		line++
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				res.Rejected = append(res.Rejected, Rejection{Line: line, Reasons: []string{pe.Err.Error()}})
				continue
			}
			return res, err
		}
		if len(rec) == 1 && strings.TrimSpace(rec[0]) == "" {
			continue
		}

		inv, reasons := parseRow(func(n string) string { return col(rec, n) }, today)
		inv.Line = line
		if first, dup := seen[inv.Number]; dup && inv.Number != "" {
			reasons = append(reasons, fmt.Sprintf("duplicate invoice number, first seen on line %d", first))
		}
		if len(reasons) > 0 {
			res.Rejected = append(res.Rejected, Rejection{Line: line, Number: inv.Number, Reasons: reasons})
			continue
		}
		seen[inv.Number] = line
		res.Valid = append(res.Valid, inv)
	}
	return res, nil
}

func parseRow(col func(string) string, today time.Time) (Invoice, []string) {
	var inv Invoice
	var bad []string

	inv.Number = col("invoice_number")
	if n := len(inv.Number); n < 1 || n > 64 {
		bad = append(bad, "invoice_number must be 1 to 64 characters (it becomes externalId)")
	}

	inv.PayerName = col("payer_name")
	if n := len([]rune(inv.PayerName)); n < 1 || n > 100 {
		bad = append(bad, "payer_name must be 1 to 100 characters")
	}

	inv.PersonType = jeeves.PersonType(strings.ToLower(col("person_type")))
	inv.Document = OnlyDigits(col("document_number"))
	switch inv.PersonType {
	case jeeves.PersonNatural:
		if !ValidCPF(inv.Document) {
			bad = append(bad, "document_number is not a valid CPF")
		}
	case jeeves.PersonLegal:
		if !ValidCNPJ(inv.Document) {
			bad = append(bad, "document_number is not a valid CNPJ")
		}
	default:
		bad = append(bad, "person_type must be natural or legal")
	}

	amt, err := money.Parse(col("amount_brl"))
	switch {
	case err != nil:
		bad = append(bad, "amount_brl: "+err.Error())
	case amt <= 0:
		bad = append(bad, "amount_brl must be positive")
	}
	inv.Amount = amt

	inv.DueDate = col("due_date")
	if inv.DueDate != "" {
		d, err := time.Parse(time.DateOnly, inv.DueDate)
		switch {
		case err != nil:
			bad = append(bad, "due_date must be YYYY-MM-DD")
		case d.Before(today):
			bad = append(bad, "due_date is in the past")
		case d.After(today.AddDate(0, 0, 365)):
			bad = append(bad, "due_date is more than 365 days away")
		}
	}

	if s := col("days_payable_after_due"); s != "" {
		n, err := strconv.Atoi(s)
		switch {
		case err != nil || n < 0 || n > 180:
			bad = append(bad, "days_payable_after_due must be 0 to 180")
		case inv.DueDate == "":
			bad = append(bad, "days_payable_after_due needs a due_date")
		default:
			inv.DaysPayableAfterDue = &n
		}
	}

	inv.Memo = col("memo")
	if len([]rune(inv.Memo)) > 140 {
		bad = append(bad, "memo must be at most 140 characters")
	}
	inv.NotifyTo = col("notify_to")
	inv.Entity = col("entity")
	return inv, bad
}

// ChargeRequest maps an invoice to a create body. The invoice number is the
// externalId (so a retry can't charge twice) and is also kept in metadata,
// so reconciliation still keys off the invoice after a reissue.
func (inv Invoice) ChargeRequest(externalID string) jeeves.CreateRequest {
	md := map[string]string{"invoiceNumber": inv.Number}
	if inv.Entity != "" {
		md["entity"] = inv.Entity
	}
	return jeeves.CreateRequest{
		Amount: inv.Amount,
		PayerData: jeeves.PayerData{
			Name:           inv.PayerName,
			PersonType:     inv.PersonType,
			DocumentNumber: inv.Document,
		},
		DueDate:             inv.DueDate,
		DaysPayableAfterDue: inv.DaysPayableAfterDue,
		Memo:                inv.Memo,
		ExternalID:          externalID,
		Metadata:            md,
	}
}

// OnlyDigits strips formatting such as "12.345.678/0001-95".
func OnlyDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
}

// ValidCPF checks length and both mod-11 check digits.
func ValidCPF(s string) bool {
	if len(s) != 11 || allSame(s) {
		return false
	}
	return checkDigit(s[:9], []int{10, 9, 8, 7, 6, 5, 4, 3, 2}) == s[9] &&
		checkDigit(s[:10], []int{11, 10, 9, 8, 7, 6, 5, 4, 3, 2}) == s[10]
}

// ValidCNPJ checks length and both mod-11 check digits.
func ValidCNPJ(s string) bool {
	if len(s) != 14 || allSame(s) {
		return false
	}
	return checkDigit(s[:12], []int{5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}) == s[12] &&
		checkDigit(s[:13], []int{6, 5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}) == s[13]
}

func checkDigit(s string, weights []int) byte {
	sum := 0
	for i, w := range weights {
		sum += int(s[i]-'0') * w
	}
	r := sum % 11
	if r < 2 {
		return '0'
	}
	return byte('0' + 11 - r)
}

func allSame(s string) bool {
	return strings.Count(s, s[:1]) == len(s)
}
