package brcode

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
	"strconv"
	"strings"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/money"
)

func TestCRC16CheckValue(t *testing.T) {
	// The standard check value for CRC-16/CCITT-FALSE.
	if got := crc16("123456789"); got != 0x29B1 {
		t.Fatalf("crc16 = %04X, want 29B1", got)
	}
}

func TestEncode(t *testing.T) {
	p := Payload{Key: SampleKey, Amount: money.BRL(15075), MerchantName: "Padaria São João", MerchantCity: "São Paulo", TxID: "INV-789"}.Encode()
	if !Valid(p) {
		t.Fatalf("payload fails its own CRC: %s", p)
	}
	for _, want := range []string{"000201", "br.gov.bcb.pix", "5303986", "5406150.75", "5802BR", "PADARIA", "INV789"} {
		if !strings.Contains(strings.ToUpper(p), strings.ToUpper(want)) {
			t.Errorf("payload missing %q: %s", want, p)
		}
	}
	if Valid(p[:len(p)-1]+"0") && !strings.HasSuffix(p, "0") {
		t.Error("tampered payload passed")
	}
}

func TestQRIsJPEG(t *testing.T) {
	b64, err := QRJPEGBase64("hello")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(raw)); err != nil {
		t.Fatalf("not a JPEG: %v", err)
	}
}

// tlv splits an EMV payload into its top-level fields, failing on any
// length that doesn't match the data.
func tlv(t *testing.T, s string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for len(s) > 0 {
		if len(s) < 4 {
			t.Fatalf("truncated field %q", s)
		}
		n, err := strconv.Atoi(s[2:4])
		if err != nil || len(s) < 4+n {
			t.Fatalf("bad length in %q", s)
		}
		out[s[:2]] = s[4 : 4+n]
		s = s[4+n:]
	}
	return out
}

func TestEncodeStructure(t *testing.T) {
	p := Payload{Key: SampleKey, Amount: 8000, MerchantName: "Café Ltda", MerchantCity: "São Paulo", TxID: "INV-2042"}.Encode()
	f := tlv(t, p)
	if f["54"] != "80.00" || f["59"] != "Cafe Ltda" || f["60"] != "Sao Paulo" {
		t.Errorf("fields = %v", f)
	}
	acct := tlv(t, f["26"])
	if acct["00"] != "br.gov.bcb.pix" || acct["01"] != SampleKey {
		t.Errorf("merchant account = %v", acct)
	}
	if tlv(t, f["62"])["05"] != "INV2042" {
		t.Errorf("txid = %v", f["62"])
	}
	// No amount means the payer types it: the field must be absent, not 0.00.
	if _, ok := tlv(t, Payload{Key: SampleKey}.Encode())["54"]; ok {
		t.Error("zero amount was encoded")
	}
	if tlv(t, Payload{Key: SampleKey}.Encode())["62"] != "0503***" {
		t.Error("empty txid must be *** per the spec")
	}
}

// FuzzEncode: whatever names, ids and amounts come from an invoice file,
// the payload is well-formed and passes its own CRC.
func FuzzEncode(f *testing.F) {
	f.Add("Padaria São João", "São Paulo", "INV-789", int64(15075))
	f.Add("", "", "", int64(0))
	f.Add("Acme\nLtda", "Rio\x00", "\t", int64(5))
	f.Add(strings.Repeat("ã", 40), strings.Repeat("x", 30), strings.Repeat("9", 40), int64(1))
	f.Fuzz(func(t *testing.T, name, city, txid string, cents int64) {
		if cents < 0 || cents > 99_999_999_99 {
			return
		}
		p := Payload{Key: SampleKey, Amount: money.BRL(cents), MerchantName: name, MerchantCity: city, TxID: txid}.Encode()
		if !Valid(p) {
			t.Fatalf("invalid CRC: %q", p)
		}
		fields := tlv(t, p[:len(p)-8]) // without the CRC field
		if len(fields["59"]) > 25 || len(fields["60"]) > 15 {
			t.Fatalf("name or city over the spec limit: %v", fields)
		}
		for i := range len(p) {
			if p[i] < 0x20 || p[i] > 0x7E {
				t.Fatalf("non-printable byte %#x at %d in %q", p[i], i, p)
			}
		}
	})
}

func TestValidRejectsGarbage(t *testing.T) {
	for _, s := range []string{"", "6304", "00020101", "x6304ABCD"} {
		if Valid(s) {
			t.Errorf("Valid(%q) = true", s)
		}
	}
}
