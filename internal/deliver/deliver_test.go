package deliver

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/brcode"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

func charge(t *testing.T) jeeves.Charge {
	t.Helper()
	code := brcode.Payload{Key: brcode.SampleKey, Amount: 8000, MerchantName: "X", MerchantCity: "SAO PAULO", TxID: "INV1"}.Encode()
	img, err := brcode.QRJPEGBase64(code)
	if err != nil {
		t.Fatal(err)
	}
	return jeeves.Charge{ID: "ch_1", Amount: money.BRL(8000), PayableUntil: "2027-02-14", PixCopyPaste: &code, QRCodeImage: &img}
}

func TestChannelFor(t *testing.T) {
	cases := map[string]Channel{
		"+55 11 99999-0001":      WhatsApp,
		"(11) 99999-0001":        WhatsApp,
		"11999990001":            WhatsApp,
		"financeiro@acme.com.br": Email,
		"12345":                  Email, // too short for a phone
		"":                       Email,
	}
	for in, want := range cases {
		if got := ChannelFor(in); got != want {
			t.Errorf("ChannelFor(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestWhatsAppGreetsPersonByFirstName(t *testing.T) {
	dir := t.TempDir()
	ch := charge(t)
	inv := invoice.Invoice{Number: "INV-2042", PayerName: "Ana Costa", PersonType: jeeves.PersonNatural, NotifyTo: "+55 11 99999-0001"}
	d, err := Mock{Dir: dir, Company: "Acme"}.Deliver(inv, ch)
	if err != nil {
		t.Fatal(err)
	}
	if d.Channel != WhatsApp || !strings.HasPrefix(d.Body, "Hi Ana! This is Acme.") {
		t.Errorf("channel %s, body %q", d.Channel, d.Body)
	}
	for _, want := range []string{"INV-2042", "R$ 80,00", "by 2027-02-14", *ch.PixCopyPaste} {
		if !strings.Contains(d.Body, want) {
			t.Errorf("body is missing %q", want)
		}
	}
	file, err := os.ReadFile(d.MessagePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(file), "[MOCK WHATSAPP, NOT SENT]") {
		t.Errorf("message file must be marked as a mock:\n%s", file)
	}
	if filepath.Dir(d.MessagePath) != filepath.Join(dir, "INV-2042") {
		t.Errorf("message written to %s", d.MessagePath)
	}
}

func TestEmailGreetsCompanyByFullName(t *testing.T) {
	inv := invoice.Invoice{Number: "INV-2041", PayerName: "Acme Tintas Ltda", PersonType: jeeves.PersonLegal, NotifyTo: "financeiro@acme.example"}
	d, err := Mock{Dir: t.TempDir()}.Deliver(inv, charge(t))
	if err != nil {
		t.Fatal(err)
	}
	if d.Channel != Email || !strings.HasPrefix(d.Body, "Hello Acme Tintas Ltda,") {
		t.Errorf("channel %s, body %q", d.Channel, d.Body)
	}
	if !strings.HasSuffix(d.Body, "Your supplier") {
		t.Error("missing default sender name")
	}
	eml, _ := os.ReadFile(d.MessagePath)
	for _, h := range []string{"X-Mock: not sent", "To: financeiro@acme.example", "Subject: Invoice INV-2041: pay R$ 80,00 with Pix"} {
		if !strings.Contains(string(eml), h) {
			t.Errorf("email is missing header %q", h)
		}
	}
}

func TestQRFileIsTheChargeImage(t *testing.T) {
	ch := charge(t)
	d, err := Mock{Dir: t.TempDir()}.Deliver(invoice.Invoice{Number: "INV-1", PayerName: "A", NotifyTo: "a@b.c"}, ch)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(d.QRPath)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := base64.StdEncoding.DecodeString(*ch.QRCodeImage)
	if !bytes.Equal(got, want) {
		t.Error("qr.jpg differs from qrCodeImage")
	}
	if _, err := jpeg.Decode(bytes.NewReader(got)); err != nil {
		t.Errorf("qr.jpg is not a JPEG: %v", err)
	}
}

func TestFilesAreOwnerOnly(t *testing.T) {
	d, err := Mock{Dir: t.TempDir()}.Deliver(invoice.Invoice{Number: "INV-1", PayerName: "A", NotifyTo: "a@b.c"}, charge(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{d.MessagePath, d.QRPath, filepath.Dir(d.QRPath)} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode %v: payer contact details must be owner-only", filepath.Base(p), fi.Mode().Perm())
		}
	}
}

func TestBlankPayerNameDoesNotPanic(t *testing.T) {
	for _, pt := range []jeeves.PersonType{jeeves.PersonNatural, jeeves.PersonLegal} {
		d, err := Mock{Dir: t.TempDir()}.Deliver(invoice.Invoice{Number: "INV-1", PayerName: "  ", PersonType: pt, NotifyTo: "+55 11 99999-0001"}, charge(t))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(d.Body, "Hi there!") {
			t.Errorf("%s: body = %q", pt, d.Body)
		}
	}
}

func TestRejectsChargeWithoutCode(t *testing.T) {
	ch := charge(t)
	ch.QRCodeImage = nil
	if _, err := (Mock{Dir: t.TempDir()}).Deliver(invoice.Invoice{Number: "INV-1"}, ch); err == nil {
		t.Error("delivered a charge with no QR image")
	}
	ch = charge(t)
	bad := "%%%not base64"
	ch.QRCodeImage = &bad
	if _, err := (Mock{Dir: t.TempDir()}).Deliver(invoice.Invoice{Number: "INV-1"}, ch); err == nil {
		t.Error("accepted an image that isn't base64")
	}
}

func TestInvoiceNumberCannotEscapeDir(t *testing.T) {
	dir := t.TempDir()
	for _, num := range []string{"../../etc/passwd", "..", ".", "", "a/b", `C:\x`} {
		d, err := Mock{Dir: dir}.Deliver(invoice.Invoice{Number: num, PayerName: "A", NotifyTo: "a@b.c"}, charge(t))
		if err != nil {
			t.Fatalf("%q: %v", num, err)
		}
		if got := filepath.Dir(filepath.Dir(d.MessagePath)); got != dir {
			t.Errorf("invoice %q wrote under %s, want a direct child of %s", num, filepath.Dir(d.MessagePath), dir)
		}
	}
}
