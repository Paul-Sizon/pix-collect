package cli

import (
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

func TestBuildMockPersistsBetweenRuns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	inv := invoice.Invoice{
		Line: 2, Number: "INV-1", PayerName: "Ana Costa", PersonType: jeeves.PersonNatural,
		Document: "12345678909", Amount: money.BRL(8000), NotifyTo: "ana@example.com",
	}

	first, err := Build(Options{Out: dir})
	if err != nil {
		t.Fatal(err)
	}
	if first.Mock == nil {
		t.Fatal("mock mode returned no mock")
	}
	out := first.Kit.Collect(context.Background(), []invoice.Invoice{inv})
	if out[0].Err != nil || out[0].Action != "created" {
		t.Fatalf("first run: %+v", out[0])
	}
	if err := first.Kit.Bus.Close(); err != nil {
		t.Fatal(err)
	}

	// A second process sees the same mock API and local state: no API call.
	second, err := Build(Options{Out: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Kit.Bus.Close() })
	again := second.Kit.Collect(context.Background(), []invoice.Invoice{inv})
	if again[0].Action != "tracked" || again[0].Charge.ID != out[0].Charge.ID {
		t.Errorf("second run: %+v", again[0])
	}

	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("output folder mode %v, want owner-only", fi.Mode().Perm())
	}
	for _, f := range []string{first.Paths.State(), first.Paths.MockAPI(), first.Paths.Events()} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("missing %s: %v", filepath.Base(f), err)
		}
	}
}

func TestBuildLiveNeedsToken(t *testing.T) {
	t.Setenv("JEEVES_ACCESS_TOKEN", "")
	if _, err := Build(Options{Out: t.TempDir(), Live: true}); err == nil || !strings.Contains(err.Error(), "JEEVES_ACCESS_TOKEN") {
		t.Errorf("err = %v", err)
	}
}

func TestBuildLiveRejectsMissingCert(t *testing.T) {
	t.Setenv("JEEVES_ACCESS_TOKEN", "tok")
	t.Setenv("JEEVES_CERT_FILE", filepath.Join(t.TempDir(), "missing.pem"))
	t.Setenv("JEEVES_KEY_FILE", filepath.Join(t.TempDir(), "missing.key"))
	if _, err := Build(Options{Out: t.TempDir(), Live: true}); err == nil {
		t.Error("live mode started without its mTLS certificate")
	}
}

func TestBuildBadFixtures(t *testing.T) {
	if _, err := Build(Options{Out: t.TempDir(), Fixtures: filepath.Join(t.TempDir(), "nope.json")}); err == nil {
		t.Error("missing fixtures file accepted")
	}
}

func TestWriteOutputs(t *testing.T) {
	p := Paths{Dir: t.TempDir()}
	recs := []store.Record{{
		Invoice:    invoice.Invoice{Line: 2, Number: "INV-1", Entity: "BR-SP", Amount: 8000},
		ExternalID: "INV-1",
		Charge: jeeves.Charge{ID: "ch_1", Status: jeeves.StatusPaid, Amount: 8000,
			PaymentDetails: &jeeves.PaymentDetails{PaidAmount: 8000, EndToEndID: "E1"}},
	}}
	rows, err := WriteOutputs(p, recs)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Result != "matched" {
		t.Fatalf("rows = %+v", rows)
	}
	for path, wantRows := range map[string]int{p.Reconciled(): 2, p.Ledger(): 2} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		all, err := csv.NewReader(f).ReadAll()
		_ = f.Close()
		if err != nil || len(all) != wantRows {
			t.Errorf("%s: %d rows, %v", filepath.Base(path), len(all), err)
		}
	}
}

func TestWriteOutputsReportsUnwritableFolder(t *testing.T) {
	p := Paths{Dir: filepath.Join(t.TempDir(), "does-not-exist")}
	if _, err := WriteOutputs(p, nil); err == nil {
		t.Error("no error writing into a missing folder")
	}
}

func TestPad(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"ab", 4, "ab  "},
		{"R$ 1,00", 7, "R$ 1,00"},
		{"toolong", 3, "toolong"},
		{"ção", 4, "ção "}, // counts runes, not bytes
	}
	for _, c := range cases {
		if got := Pad(c.in, c.n); got != c.want {
			t.Errorf("Pad(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestStylingIsPlainWithoutColor(t *testing.T) {
	prev := color
	color = false
	t.Cleanup(func() { color = prev })
	if got := Status(jeeves.StatusPaid); got != "paid        " {
		t.Errorf("Status = %q", got)
	}
	if got := Result("matched"); strings.Contains(got, "\x1b[") {
		t.Errorf("Result has escape codes: %q", got)
	}
	color = true
	if got := Green("x"); got != "\x1b[32mx\x1b[0m" {
		t.Errorf("Green = %q", got)
	}
}

func TestShort(t *testing.T) {
	if got := short("abcdefghijk"); got != "abcdefgh…" {
		t.Errorf("short = %q", got)
	}
	if got := short("abc"); got != "abc" {
		t.Errorf("short = %q", got)
	}
}
