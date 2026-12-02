// Package brcode builds Pix "copia e cola" payloads (EMV BR Code) and their
// QR images. The mock API uses it so the demo shows a real, scannable QR.
// Every payload it builds points at a fake .invalid key: a bank app will read
// it and then fail to resolve the key, so nothing can be paid by accident.
package brcode

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image/jpeg"
	"strings"
	"unicode"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/Paul-Sizon/pix-collect/internal/money"
)

// SampleKey is the Pix key every mock charge uses. The .invalid TLD is
// reserved and never resolves.
const SampleKey = "sample-only@pix-collect.invalid"

type Payload struct {
	Key          string
	Amount       money.BRL
	MerchantName string // up to 25 chars
	MerchantCity string // up to 15 chars
	TxID         string // up to 25 alphanumeric chars
}

// Encode returns the EMV string, ending in a CRC16-CCITT checksum (tag 63).
func (p Payload) Encode() string {
	var b strings.Builder
	field(&b, "00", "01") // payload format indicator
	var acct strings.Builder
	field(&acct, "00", "br.gov.bcb.pix")
	field(&acct, "01", p.Key)
	field(&b, "26", acct.String()) // merchant account info, Pix
	field(&b, "52", "0000")        // merchant category code
	field(&b, "53", "986")         // currency: BRL
	if p.Amount > 0 {
		field(&b, "54", p.Amount.String())
	}
	field(&b, "58", "BR")
	field(&b, "59", clip(ascii(p.MerchantName), 25))
	field(&b, "60", clip(ascii(p.MerchantCity), 15))
	var add strings.Builder
	txid := clip(alnum(p.TxID), 25)
	if txid == "" {
		txid = "***"
	}
	field(&add, "05", txid)
	field(&b, "62", add.String())
	b.WriteString("6304")
	s := b.String()
	return s + fmt.Sprintf("%04X", crc16(s))
}

// QRJPEGBase64 renders the payload as a QR code, JPEG-encoded and base64,
// which is the documented shape of qrCodeImage.
func QRJPEGBase64(payload string) (string, error) {
	q, err := qrcode.New(payload, qrcode.Medium)
	if err != nil {
		return "", err
	}
	q.DisableBorder = false
	img := q.Image(384)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// Valid checks the trailing CRC of a copy-paste payload.
func Valid(payload string) bool {
	if len(payload) < 8 || payload[len(payload)-8:len(payload)-4] != "6304" {
		return false
	}
	body := payload[:len(payload)-4]
	return fmt.Sprintf("%04X", crc16(body)) == payload[len(payload)-4:]
}

func field(b *strings.Builder, id, value string) {
	fmt.Fprintf(b, "%s%02d%s", id, len(value), value)
}

// crc16 is CRC-16/CCITT-FALSE: poly 0x1021, init 0xFFFF, as the BR Code spec requires.
func crc16(s string) uint16 {
	crc := uint16(0xFFFF)
	for i := 0; i < len(s); i++ {
		crc ^= uint16(s[i]) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

var accents = strings.NewReplacer(
	"á", "a", "à", "a", "â", "a", "ã", "a", "é", "e", "ê", "e", "í", "i",
	"ó", "o", "ô", "o", "õ", "o", "ú", "u", "ç", "c",
	"Á", "A", "À", "A", "Â", "A", "Ã", "A", "É", "E", "Ê", "E", "Í", "I",
	"Ó", "O", "Ô", "O", "Õ", "O", "Ú", "U", "Ç", "C",
)

func ascii(s string) string {
	s = accents.Replace(s)
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7E { // printable ASCII only: the code is copied and pasted
			return -1
		}
		return r
	}, s)
}

func alnum(s string) string {
	return strings.Map(func(r rune) rune {
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return -1
	}, s)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
