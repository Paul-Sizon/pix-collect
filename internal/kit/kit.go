// Package kit is the adapter between a customer's invoices and Jeeves Pix
// charges: create each charge exactly once, hand it to the payer, follow it
// until it's final, and reissue it when the amount changes.
package kit

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/deliver"
	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

type Deliverer interface {
	Deliver(invoice.Invoice, jeeves.Charge) (deliver.Delivery, error)
}

type Kit struct {
	Client  jeeves.Client
	Store   *store.Store
	Bus     *events.Bus
	Deliver Deliverer

	// Retries for a 502 or network error on create, and for a failed GET.
	MaxAttempts int
	Backoff     time.Duration // doubled on each retry
	Sleep       func(context.Context, time.Duration) error
}

func (k *Kit) attempts() int { return max(k.MaxAttempts, 1) }

func (k *Kit) sleep(ctx context.Context, d time.Duration) error {
	if k.Sleep != nil {
		return k.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// How a charge was obtained for an invoice.
const (
	ActionCreated   = "created"   // 201
	ActionRecovered = "recovered" // 409: the externalId already existed; continued with that charge
	ActionTracked   = "tracked"   // already in the local store; no API call
	ActionFailed    = "failed"
)

type Outcome struct {
	Invoice  invoice.Invoice
	Charge   jeeves.Charge
	Action   string
	Attempts int
	Delivery *deliver.Delivery
	Err      error
}

// Collect creates and delivers one charge per invoice. It is safe to rerun:
// invoices already in the store are skipped without an API call, and if the
// store was lost, the externalId makes Jeeves answer 409 with the existing
// charge instead of creating a second one.
func (k *Kit) Collect(ctx context.Context, invs []invoice.Invoice) []Outcome {
	out := make([]Outcome, 0, len(invs))
	for _, inv := range invs {
		if ctx.Err() != nil {
			out = append(out, Outcome{Invoice: inv, Action: ActionFailed, Err: ctx.Err()})
			continue
		}
		out = append(out, k.collectOne(ctx, inv))
	}
	return out
}

func (k *Kit) collectOne(ctx context.Context, inv invoice.Invoice) Outcome {
	if rec, ok := k.Store.Get(inv.Number); ok && rec.Charge.ID != "" {
		o := Outcome{Invoice: rec.Invoice, Charge: rec.Charge, Action: ActionTracked}
		if !rec.Delivered && rec.Status() == jeeves.StatusActive {
			o.Delivery, o.Err = k.deliver(ctx, rec, rec.Charge)
		}
		return o
	}

	rec := store.Record{Invoice: inv, ExternalID: inv.Number, Version: 1}
	ch, action, n, err := k.create(ctx, inv.ChargeRequest(rec.ExternalID))
	if err != nil {
		return Outcome{Invoice: inv, Action: ActionFailed, Attempts: n, Err: err}
	}
	rec.Charge = ch
	if err := k.Store.Put(rec); err != nil {
		return Outcome{Invoice: inv, Charge: ch, Action: action, Attempts: n, Err: err}
	}
	detail := "201 Created"
	if action == ActionRecovered {
		detail = "409 externalId already used: continued with the existing charge"
	}
	k.publish(events.ChargeCreated, rec, detail)

	o := Outcome{Invoice: inv, Charge: ch, Action: action, Attempts: n}
	if ch.Status == jeeves.StatusActive {
		o.Delivery, o.Err = k.deliver(ctx, rec, ch)
	}
	return o
}

// create POSTs the charge, retrying the identical body on 502/5xx. A 409
// means the externalId exists: fetch that charge (errorData.chargeId, or a
// list by externalId) and carry on with it.
func (k *Kit) create(ctx context.Context, req jeeves.CreateRequest) (jeeves.Charge, string, int, error) {
	backoff := k.Backoff
	var lastErr error
	for attempt := 1; attempt <= k.attempts(); attempt++ {
		ch, err := k.Client.Create(ctx, req)
		if err == nil {
			return ch, ActionCreated, attempt, nil
		}
		lastErr = err
		if apiErr := jeeves.AsAPIError(err); apiErr != nil && apiErr.StatusCode == http.StatusConflict {
			ch, err := k.existing(ctx, apiErr.ExistingChargeID(), req.ExternalID)
			return ch, ActionRecovered, attempt, err
		}
		if !jeeves.Retryable(err) || attempt == k.attempts() {
			return jeeves.Charge{}, ActionFailed, attempt, err
		}
		if err := k.sleep(ctx, backoff); err != nil {
			return jeeves.Charge{}, ActionFailed, attempt, err
		}
		backoff *= 2
	}
	return jeeves.Charge{}, ActionFailed, k.attempts(), lastErr
}

func (k *Kit) existing(ctx context.Context, chargeID, externalID string) (jeeves.Charge, error) {
	if chargeID != "" {
		return k.get(ctx, chargeID)
	}
	res, err := k.Client.List(ctx, jeeves.ListQuery{ExternalID: externalID})
	if err != nil {
		return jeeves.Charge{}, err
	}
	if len(res.Rows) == 0 {
		return jeeves.Charge{}, fmt.Errorf("409 for externalId %s but no charge found by list", externalID)
	}
	return res.Rows[0], nil
}

// get fetches a charge, retrying 5xx and network errors. It never guesses a
// status on failure.
func (k *Kit) get(ctx context.Context, id string) (jeeves.Charge, error) {
	backoff := k.Backoff
	var err error
	for attempt := 1; attempt <= k.attempts(); attempt++ {
		var ch jeeves.Charge
		ch, err = k.Client.Get(ctx, id)
		if err == nil || !jeeves.Retryable(err) {
			return ch, err
		}
		if attempt < k.attempts() {
			if serr := k.sleep(ctx, backoff); serr != nil {
				return jeeves.Charge{}, serr
			}
			backoff *= 2
		}
	}
	return jeeves.Charge{}, err
}

// deliver hands the charge to the payer. ch must be an API response that
// still carries pixCopyPaste and qrCodeImage (the store drops the image).
func (k *Kit) deliver(ctx context.Context, rec store.Record, ch jeeves.Charge) (*deliver.Delivery, error) {
	if k.Deliver == nil {
		return nil, nil
	}
	if ch.QRCodeImage == nil {
		full, err := k.get(ctx, ch.ID)
		if err != nil {
			return nil, err
		}
		ch = full
	}
	d, err := k.Deliver.Deliver(rec.Invoice, ch)
	if err != nil {
		return nil, err
	}
	rec.Delivered = true
	if err := k.Store.Put(rec); err != nil {
		return &d, err
	}
	k.publish(events.ChargeDelivered, rec, fmt.Sprintf("%s to %s (mock, not sent)", d.Channel, d.To))
	return &d, nil
}

// Reissue replaces an invoice's charge, because a Pix charge can't be
// edited: cancel it (if still active), then create a new one with a
// versioned externalId (INV-1-v2). externalIds are never reused, since the
// docs don't say whether a canceled charge frees its id. newAmount of zero
// keeps the current amount.
func (k *Kit) Reissue(ctx context.Context, invoiceNumber string, newAmount money.BRL) (Outcome, error) {
	rec, ok := k.Store.Get(invoiceNumber)
	if !ok {
		return Outcome{}, fmt.Errorf("invoice %s is not tracked", invoiceNumber)
	}
	switch rec.Status() {
	case jeeves.StatusPaid:
		return Outcome{}, fmt.Errorf("invoice %s is already paid", invoiceNumber)
	case jeeves.StatusUnderReview:
		return Outcome{}, fmt.Errorf("invoice %s: payer already paid, bank review pending; wait for it", invoiceNumber)
	case jeeves.StatusActive:
		canceled, err := k.Client.Cancel(ctx, rec.Charge.ID)
		if err != nil {
			return Outcome{}, fmt.Errorf("cancel %s: %w", rec.Charge.ID, err)
		}
		rec.Charge = canceled
		// Save the cancel before creating the replacement: if the create
		// fails, the poller must not see the old charge as still active and
		// report the cancel a second time.
		if err := k.Store.Put(rec); err != nil {
			return Outcome{}, err
		}
		k.publish(events.ChargeCanceled, rec, "canceled to reissue")
	}

	old := rec.Charge.ID
	inv := rec.Invoice
	if newAmount > 0 && newAmount != inv.Amount {
		rec.Notes = append(rec.Notes, fmt.Sprintf("amount changed %s -> %s", inv.Amount, newAmount))
		inv.Amount = newAmount
	}
	version := rec.Version + 1
	extID := fmt.Sprintf("%s-v%d", inv.Number, version)
	if len(extID) > 64 {
		return Outcome{}, fmt.Errorf("externalId %q would exceed 64 characters", extID)
	}

	ch, action, n, err := k.create(ctx, inv.ChargeRequest(extID))
	if err != nil {
		return Outcome{Invoice: inv, Action: ActionFailed, Attempts: n, Err: err}, err
	}
	rec = store.Record{
		Invoice:    inv,
		ExternalID: extID,
		Version:    version,
		Charge:     ch,
		Superseded: append(rec.Superseded, old),
		Notes:      append(rec.Notes, "reissued from charge "+old),
	}
	if err := k.Store.Put(rec); err != nil {
		return Outcome{}, err
	}
	k.publish(events.ChargeReissued, rec, fmt.Sprintf("replaces %s as %s", old, extID))
	o := Outcome{Invoice: inv, Charge: ch, Action: action, Attempts: n}
	if ch.Status == jeeves.StatusActive {
		o.Delivery, o.Err = k.deliver(ctx, rec, ch)
	}
	return o, o.Err
}

func (k *Kit) publish(typ string, rec store.Record, detail string) {
	if k.Bus == nil {
		return
	}
	k.Bus.Publish(events.Event{
		Type:           typ,
		InvoiceNumber:  rec.Invoice.Number,
		ChargeID:       rec.Charge.ID,
		ExternalID:     rec.ExternalID,
		Status:         rec.Charge.Status,
		Amount:         rec.Charge.Amount,
		PaymentDetails: rec.Charge.PaymentDetails,
		Detail:         detail,
	})
}
