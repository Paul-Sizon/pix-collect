package kit

import (
	"context"
	"errors"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

// Jeeves has no Pix webhooks yet: "Poll the charge until it reaches a final
// status, or list charges and filter them." The poller does that and turns
// each status change into one kit event.

type PollStats struct {
	Checked int
	Changed int
	Open    int // still active or under_review
	Errors  []error
}

// PollOnce checks every open charge once. With batch, it lists
// status=active&status=under_review page by page (one call per 500 charges)
// and only GETs the charges that dropped out of that list; otherwise it
// GETs each open charge.
func (k *Kit) PollOnce(ctx context.Context, batch bool) PollStats {
	var open []store.Record
	for _, r := range k.Store.All() {
		if r.Charge.ID != "" && !r.Status().Final() {
			open = append(open, r)
		}
	}
	var st PollStats
	if len(open) == 0 {
		return st
	}

	fresh := map[string]jeeves.Charge{}
	if batch {
		listed, err := k.listOpen(ctx)
		if err != nil {
			st.Errors = append(st.Errors, err)
		}
		for id, ch := range listed {
			fresh[id] = ch
		}
	}

	for _, rec := range open {
		ch, ok := fresh[rec.Charge.ID]
		if !ok {
			var err error
			ch, err = k.get(ctx, rec.Charge.ID)
			if err != nil {
				// Never mark anything paid on an error. Try again next round.
				st.Errors = append(st.Errors, err)
				st.Open++
				continue
			}
		}
		st.Checked++
		if k.apply(rec, ch) {
			st.Changed++
		}
		if !ch.Status.Final() {
			st.Open++
		}
	}
	return st
}

func (k *Kit) listOpen(ctx context.Context) (map[string]jeeves.Charge, error) {
	out := map[string]jeeves.Charge{}
	q := jeeves.ListQuery{
		Status:   []jeeves.Status{jeeves.StatusActive, jeeves.StatusUnderReview},
		Page:     1,
		PageSize: 500,
	}
	for {
		res, err := k.Client.List(ctx, q)
		if err != nil {
			return out, err
		}
		for _, ch := range res.Rows {
			out[ch.ID] = ch
		}
		if len(res.Rows) == 0 || q.Page*q.PageSize >= res.Count {
			return out, nil
		}
		q.Page++
	}
}

// apply stores the new snapshot and emits an event only if the status
// changed. The last seen status is persisted, so a restarted poller doesn't
// emit the same event twice.
func (k *Kit) apply(rec store.Record, ch jeeves.Charge) bool {
	prev := rec.Status()
	ch.QRCodeImage = nil
	rec.Charge = ch
	if prev == ch.Status {
		_ = k.Store.Put(rec)
		return false
	}
	if err := k.Store.Put(rec); err != nil {
		return false
	}
	detail := string(prev) + " → " + string(ch.Status)
	k.publish(events.ForStatus(prev, ch.Status), rec, detail)
	return true
}

// Poll repeats PollOnce every interval until no charge is open or ctx ends.
// onRound, if set, sees each round's stats.
func (k *Kit) Poll(ctx context.Context, interval time.Duration, batch bool, onRound func(PollStats)) error {
	for {
		st := k.PollOnce(ctx, batch)
		if onRound != nil {
			onRound(st)
		}
		if st.Open == 0 && len(st.Errors) == 0 {
			return nil
		}
		if err := k.sleep(ctx, interval); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
}
