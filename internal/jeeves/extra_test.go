package jeeves

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/money"
)

func TestMockValidationRules(t *testing.T) {
	ptr := func(n int) *int { return &n }
	cases := map[string]func(*CreateRequest){
		"negative amount":          func(r *CreateRequest) { r.Amount = -1 },
		"no payer name":            func(r *CreateRequest) { r.PayerData.Name = "" },
		"long payer name":          func(r *CreateRequest) { r.PayerData.Name = strings.Repeat("a", 101) },
		"unknown person type":      func(r *CreateRequest) { r.PayerData.PersonType = "company" },
		"formatted document":       func(r *CreateRequest) { r.PayerData.DocumentNumber = "12.345.678/0001-95" },
		"12-digit document":        func(r *CreateRequest) { r.PayerData.DocumentNumber = "123456789012" },
		"long memo":                func(r *CreateRequest) { r.Memo = strings.Repeat("m", 141) },
		"long externalId":          func(r *CreateRequest) { r.ExternalID = strings.Repeat("x", 65) },
		"grace without due date":   func(r *CreateRequest) { r.DaysPayableAfterDue = ptr(3) },
		"grace over 180":           func(r *CreateRequest) { r.DueDate, r.DaysPayableAfterDue = "2027-01-01", ptr(181) },
		"empty metadata value":     func(r *CreateRequest) { r.Metadata = map[string]string{"k": ""} },
		"bad due date":             func(r *CreateRequest) { r.DueDate = "01/02/2027" },
		"due date over a year out": func(r *CreateRequest) { r.DueDate = "2027-12-03" },
	}
	for name, mutate := range cases {
		r := req("INV-" + name)
		mutate(&r)
		_, err := newTestMock(nil).Create(context.Background(), r)
		if e := AsAPIError(err); e == nil || e.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: err = %v, want 400", name, err)
		}
	}
	ok := req("INV-ok")
	ok.DueDate, ok.DaysPayableAfterDue, ok.Memo = "2027-12-02", ptr(180), strings.Repeat("m", 140)
	if _, err := newTestMock(nil).Create(context.Background(), ok); err != nil {
		t.Errorf("limits themselves rejected: %v", err)
	}
}

func TestSimulate(t *testing.T) {
	m := newTestMock(nil)
	m.AutoAdvance = false
	ch, _ := m.Create(context.Background(), req("INV-1"))

	if _, err := m.Simulate(ch.ID, StatusActive, 0); err == nil {
		t.Error("active -> active allowed; only a rejected review goes back to active")
	}
	if _, err := m.Simulate(ch.ID, StatusUnderReview, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Simulate(ch.ID, StatusActive, 0); err != nil {
		t.Fatalf("review rejected: %v", err)
	}
	paid, err := m.Simulate(ch.ID, StatusPaid, money.BRL(9000))
	if err != nil {
		t.Fatal(err)
	}
	if paid.PaymentDetails == nil || paid.PaymentDetails.PaidAmount != 9000 || paid.PaymentDetails.EndToEndID == "" {
		t.Errorf("payment details = %+v", paid.PaymentDetails)
	}
	if _, err := m.Simulate(ch.ID, StatusExpired, 0); err == nil {
		t.Error("a paid charge was moved again")
	}
	if _, err := m.Simulate("nope", StatusPaid, 0); err == nil {
		t.Error("unknown charge accepted")
	}
	if got, ok := m.Peek(ch.ID); !ok || got.Status != StatusPaid {
		t.Errorf("peek = %s %v", got.Status, ok)
	}
	if len(m.Charges()) != 1 {
		t.Errorf("charges = %d", len(m.Charges()))
	}
}

func TestLoadScripts(t *testing.T) {
	s, err := LoadScripts("../../testdata/fixtures/scenarios.json")
	if err != nil || len(s) == 0 {
		t.Fatalf("fixtures: %d scripts, %v", len(s), err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadScripts(bad); err == nil {
		t.Error("a JSON array was accepted as scripts")
	}
	if _, err := LoadScripts(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("missing file accepted")
	}
}

func TestHTTPCancelHeadersAndBadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.EscapedPath() == "/v1/pix-charges/a%2Fb/cancel":
			if r.Header.Get("Accept-Language") != "pt-BR" || r.Header.Get("Content-Type") != "" {
				t.Errorf("headers = %v", r.Header)
			}
			_, _ = fmt.Fprint(w, `{"id":"a/b","status":"canceled","amount":10}`)
		case r.URL.Path == "/v1/pix-charges/broken":
			_, _ = fmt.Fprint(w, `{"id":`)
		default:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = fmt.Fprint(w, `{"message":"Charge cannot be canceled","statusCode":422}`)
		}
	}))
	defer srv.Close()
	c, err := NewHTTPClient(HTTPConfig{BaseURL: srv.URL + "/", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	c.AcceptLanguage = "pt-BR"
	ctx := context.Background()

	ch, err := c.Cancel(ctx, "a/b") // the id is path-escaped, not a path
	if err != nil || ch.Status != StatusCanceled || ch.Amount != 1000 {
		t.Errorf("cancel = %+v, %v", ch, err)
	}
	if _, err := c.Get(ctx, "broken"); err == nil || AsAPIError(err) != nil {
		t.Errorf("truncated 200 body = %v, want a decode error", err)
	}
	_, err = c.Cancel(ctx, "paid-one")
	e := AsAPIError(err)
	if e == nil || e.StatusCode != http.StatusUnprocessableEntity || Retryable(err) || !strings.Contains(e.Error(), "cannot be canceled") {
		t.Errorf("422 = %v", err)
	}
}

func TestNewHTTPClientConfig(t *testing.T) {
	if _, err := NewHTTPClient(HTTPConfig{}); err == nil {
		t.Error("no token accepted")
	}
	c, err := NewHTTPClient(HTTPConfig{Token: "t"})
	if err != nil || c.BaseURL != SandboxURL {
		t.Errorf("default base = %q, %v", c.BaseURL, err)
	}
	if _, err := NewHTTPClient(HTTPConfig{Token: "t", CertFile: "missing.pem", KeyFile: "missing.key"}); err == nil {
		t.Error("missing mTLS certificate accepted")
	}
}

func TestRetryable(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"nil":         {nil, false},
		"500":         {&APIError{StatusCode: 500}, true},
		"429":         {&APIError{StatusCode: 429}, true},
		"409":         {&APIError{StatusCode: 409}, false},
		"wrapped 502": {fmt.Errorf("create: %w", &APIError{StatusCode: 502}), true},
		"network":     {errors.New("connection reset"), true},
		"canceled":    {context.Canceled, false},
		"deadline":    {fmt.Errorf("x: %w", context.DeadlineExceeded), false},
	}
	for name, c := range cases {
		if got := Retryable(c.err); got != c.want {
			t.Errorf("%s: Retryable = %v, want %v", name, got, c.want)
		}
	}
}
