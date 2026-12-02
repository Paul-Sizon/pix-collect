package invoice

import (
	"os"
	"strings"
	"testing"
	"time"
)

var today = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

func TestParseSample(t *testing.T) {
	f, err := os.Open("../../testdata/invoices.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	res, err := Parse(f, today)
	if err != nil {
		t.Fatal(err)
	}
	var valid []string
	for _, inv := range res.Valid {
		valid = append(valid, inv.Number)
	}
	if got, want := strings.Join(valid, ","), "INV-2041,INV-2042,INV-2043,INV-2044,INV-2045,INV-2046,INV-2049"; got != want {
		t.Errorf("valid = %s\nwant    %s", got, want)
	}

	reasons := map[int]string{}
	for _, r := range res.Rejected {
		reasons[r.Line] = strings.Join(r.Reasons, "; ")
	}
	expect := map[int]string{
		8:  "duplicate invoice number, first seen on line 3",
		9:  "not a valid CPF",
		11: "more than two decimal places",
	}
	if len(reasons) != len(expect) {
		t.Errorf("rejected = %v", reasons)
	}
	for line, want := range expect {
		if !strings.Contains(reasons[line], want) {
			t.Errorf("line %d: %q, want it to contain %q", line, reasons[line], want)
		}
	}

	first := res.Valid[0]
	if first.Document != "11222333000181" || first.Amount != 184000 || *first.DaysPayableAfterDue != 10 {
		t.Errorf("first row parsed as %+v", first)
	}
}

func TestRowRules(t *testing.T) {
	head := "invoice_number,payer_name,person_type,document_number,amount_brl,due_date,days_payable_after_due\n"
	cases := map[string]string{
		"A,X,legal,11222333000181,10.00,2026-12-01,":               "in the past",
		"A,X,legal,11222333000181,10.00,2028-01-01,":               "365 days",
		"A,X,legal,11222333000181,10.00,,5":                        "needs a due_date",
		"A,X,legal,11222333000181,10.00,2027-01-01,181":            "0 to 180",
		"A,X,company,11222333000181,10.00,,":                       "natural or legal",
		"A,X,legal,12345678909,10.00,,":                            "not a valid CNPJ",
		"A,X,natural,11111111111,10.00,,":                          "not a valid CPF",
		"A,,legal,11222333000181,10.00,,":                          "payer_name",
		"A,X,legal,11222333000181,0,,":                             "positive",
		"," + strings.Repeat("x", 3) + ",legal,11222333000181,1,,": "invoice_number",
	}
	for row, want := range cases {
		res, err := Parse(strings.NewReader(head+row+"\n"), today)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Rejected) != 1 || !strings.Contains(res.Rejected[0].Error(), want) {
			t.Errorf("%q: got %+v, want a rejection containing %q", row, res.Rejected, want)
		}
	}
}

func TestMissingColumn(t *testing.T) {
	if _, err := Parse(strings.NewReader("invoice_number,payer_name\n"), today); err == nil {
		t.Fatal("want an error for missing columns")
	}
}

func TestChargeRequest(t *testing.T) {
	days := 3
	inv := Invoice{Number: "INV-1", PayerName: "X", PersonType: "legal", Document: "11222333000181", Amount: 100, DueDate: "2027-01-01", DaysPayableAfterDue: &days, Entity: "BR-SP"}
	req := inv.ChargeRequest("INV-1-v2")
	if req.ExternalID != "INV-1-v2" || req.Metadata["invoiceNumber"] != "INV-1" || req.Metadata["entity"] != "BR-SP" {
		t.Errorf("request = %+v", req)
	}
}
