// Package deliver hands a charge to the payer. Jeeves doesn't deliver Pix
// charges ("Share it through your own channel: email, WhatsApp or your
// app"), so this is the kit's job. Here it is mocked: messages are written to
// disk, nothing is sent.
package deliver

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
)

type Channel string

const (
	Email    Channel = "email"
	WhatsApp Channel = "whatsapp"
)

type Delivery struct {
	Channel     Channel `json:"channel"`
	To          string  `json:"to"`
	MessagePath string  `json:"messagePath"`
	QRPath      string  `json:"qrPath"`
	Body        string  `json:"body"`
}

// Mock writes one folder per invoice under Dir: the message and qr.jpg.
type Mock struct {
	Dir     string
	Company string // shown as the sender
}

var phoneRe = regexp.MustCompile(`^\+?[0-9 ()-]{10,20}$`)

// ChannelFor picks WhatsApp for a phone number, email otherwise.
func ChannelFor(to string) Channel {
	if phoneRe.MatchString(strings.TrimSpace(to)) {
		return WhatsApp
	}
	return Email
}

func (m Mock) Deliver(inv invoice.Invoice, ch jeeves.Charge) (Delivery, error) {
	if ch.PixCopyPaste == nil || ch.QRCodeImage == nil {
		return Delivery{}, fmt.Errorf("charge %s has no Pix code to deliver", ch.ID)
	}
	dir := filepath.Join(m.Dir, safeName(inv.Number))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Delivery{}, err
	}

	img, err := base64.StdEncoding.DecodeString(*ch.QRCodeImage)
	if err != nil {
		return Delivery{}, fmt.Errorf("decode qrCodeImage: %w", err)
	}
	qrPath := filepath.Join(dir, "qr.jpg")
	if err := os.WriteFile(qrPath, img, 0o644); err != nil {
		return Delivery{}, err
	}

	company := m.Company
	if company == "" {
		company = "Your supplier"
	}
	d := Delivery{Channel: ChannelFor(inv.NotifyTo), To: inv.NotifyTo, QRPath: qrPath}
	greeting := inv.PayerName // companies are greeted by name
	if inv.PersonType == jeeves.PersonNatural {
		greeting = strings.Fields(inv.PayerName + " ")[0]
	}
	due := "upon receipt"
	if ch.PayableUntil != "" {
		due = "by " + ch.PayableUntil
	}

	switch d.Channel {
	case WhatsApp:
		d.Body = fmt.Sprintf(
			"Hi %s! This is %s.\n\nInvoice %s: %s, payable %s.\n\nPay with Pix: scan the attached QR or paste this code in your bank app:\n\n%s\n\nThank you!",
			greeting, company, inv.Number, ch.Amount.Display(), due, *ch.PixCopyPaste)
		d.MessagePath = filepath.Join(dir, "whatsapp.txt")
		header := fmt.Sprintf("[MOCK WHATSAPP, NOT SENT]\nTo: %s\nAttachment: qr.jpg\n\n", inv.NotifyTo)
		err = os.WriteFile(d.MessagePath, []byte(header+d.Body+"\n"), 0o644)
	default:
		d.Body = fmt.Sprintf(
			"Hello %s,\n\nInvoice %s for %s is ready, payable %s.\n\nPay instantly with Pix: scan the QR code attached, or copy this code into your bank app (Pix Copia e Cola):\n\n%s\n\nYou'll get a confirmation as soon as the payment lands.\n\n%s",
			inv.PayerName, inv.Number, ch.Amount.Display(), due, *ch.PixCopyPaste, company)
		d.MessagePath = filepath.Join(dir, "email.eml")
		eml := fmt.Sprintf("X-Mock: not sent\nTo: %s\nSubject: Invoice %s: pay %s with Pix\nContent-Type: text/plain; charset=utf-8\n\n%s\n",
			inv.NotifyTo, inv.Number, ch.Amount.Display(), d.Body)
		err = os.WriteFile(d.MessagePath, []byte(eml), 0o644)
	}
	if err != nil {
		return Delivery{}, err
	}
	return d, nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
}
