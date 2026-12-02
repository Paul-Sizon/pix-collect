// Package events is the kit's own stand-in for the Pix "paid" webhook that
// Jeeves doesn't offer yet. The poller emits an event only when a status
// actually changes; events go to a JSON-lines file, to in-process
// subscribers, and optionally to an HTTP endpoint with an HMAC signature.
//
// These are kit events, not Jeeves events. Jeeves's own signed webhooks
// cover card transactions only.
package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

const (
	ChargeCreated        = "pix.charge.created"
	ChargeDelivered      = "pix.charge.delivered"
	ChargeUnderReview    = "pix.charge.under_review"
	ChargeReviewRejected = "pix.charge.review_rejected" // under_review -> active
	ChargePaid           = "pix.charge.paid"
	ChargeExpired        = "pix.charge.expired"
	ChargeCanceled       = "pix.charge.canceled"
	ChargeReissued       = "pix.charge.reissued"
)

// ForStatus names the event for a status change.
func ForStatus(from, to jeeves.Status) string {
	switch to {
	case jeeves.StatusUnderReview:
		return ChargeUnderReview
	case jeeves.StatusPaid:
		return ChargePaid
	case jeeves.StatusExpired:
		return ChargeExpired
	case jeeves.StatusCanceled:
		return ChargeCanceled
	case jeeves.StatusActive:
		if from == jeeves.StatusUnderReview {
			return ChargeReviewRejected
		}
	}
	return "pix.charge." + string(to)
}

type Event struct {
	ID             string                 `json:"id"`
	Type           string                 `json:"type"`
	At             string                 `json:"at"`
	InvoiceNumber  string                 `json:"invoiceNumber"`
	ChargeID       string                 `json:"chargeId"`
	ExternalID     string                 `json:"externalId"`
	Status         jeeves.Status          `json:"status"`
	Amount         money.BRL              `json:"amount"`
	PaymentDetails *jeeves.PaymentDetails `json:"paymentDetails,omitempty"`
	Detail         string                 `json:"detail,omitempty"`
}

// Bus fans events out. Publish never blocks on a slow subscriber.
type Bus struct {
	Now func() time.Time

	mu      sync.Mutex
	file    *os.File
	subs    map[chan Event]struct{}
	hookURL string
	secret  []byte
	client  *http.Client
	// OnDeliver reports each HTTP delivery attempt (status code or error).
	OnDeliver func(e Event, status int, err error)
}

func NewBus() *Bus {
	return &Bus{Now: time.Now, subs: map[chan Event]struct{}{}, client: &http.Client{Timeout: 5 * time.Second}}
}

// WriteTo appends every event to a JSON-lines file.
func (b *Bus) WriteTo(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // G304: path is the operator's own output folder
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.file = f
	b.mu.Unlock()
	return nil
}

// PostTo delivers each event to url, signed with secret (see Sign).
func (b *Bus) PostTo(url, secret string) {
	b.mu.Lock()
	b.hookURL, b.secret = url, []byte(secret)
	b.mu.Unlock()
}

// Subscribe returns a channel of events and a function to stop.
func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

func (b *Bus) Publish(e Event) Event {
	if e.ID == "" {
		e.ID = newID()
	}
	if e.At == "" {
		e.At = b.Now().UTC().Format(time.RFC3339)
	}
	b.mu.Lock()
	if b.file != nil {
		line, _ := json.Marshal(e)
		_, _ = b.file.Write(append(line, '\n'))
	}
	for ch := range b.subs {
		select {
		case ch <- e:
		default: // drop for a stuck subscriber rather than stall the poller
		}
	}
	url, secret := b.hookURL, b.secret
	b.mu.Unlock()

	if url != "" {
		go b.post(url, secret, e)
	}
	return e
}

func (b *Bus) post(url string, secret []byte, e Event) {
	body, _ := json.Marshal(e)
	var lastStatus int
	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 500 * time.Millisecond)
		}
		ts := strconv.FormatInt(b.Now().Unix(), 10)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			lastErr = err
			break
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(SignatureHeader, "t="+ts+",v1="+Sign(secret, ts, body))
		req.Header.Set("Idempotency-Key", e.ID)
		resp, err := b.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body) // drain so the connection is reused
		_ = resp.Body.Close()
		lastStatus, lastErr = resp.StatusCode, nil
		if resp.StatusCode < 500 {
			break
		}
	}
	if b.OnDeliver != nil {
		b.OnDeliver(e, lastStatus, lastErr)
	}
}

func (b *Bus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		close(ch)
		delete(b.subs, ch)
	}
	if b.file != nil {
		return b.file.Close()
	}
	return nil
}

// SignatureHeader carries "t=<unix>,v1=<hex hmac>".
const SignatureHeader = "X-PixCollect-Signature"

// Sign is HMAC-SHA256 over "<timestamp>.<body>".
func Sign(secret []byte, ts string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a signature header and rejects timestamps older than
// tolerance, so a captured request can't be replayed later.
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	var ts, sig string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	if ts == "" || sig == "" {
		return fmt.Errorf("malformed signature header")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return fmt.Errorf("bad timestamp")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return fmt.Errorf("timestamp outside tolerance")
	}
	want := Sign(secret, ts, body)
	if !hmac.Equal([]byte(want), []byte(sig)) {
		return fmt.Errorf("signature mismatch")
	}
	return nil
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "evt_" + hex.EncodeToString(b[:])
}
