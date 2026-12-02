package brcode

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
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
