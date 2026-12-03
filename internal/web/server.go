// Package web serves the live dashboard: the same kit, driven against the
// in-process mock, with every API call, kit event and webhook delivery
// streamed to the browser. Each visitor gets an isolated session, so a
// public deployment can be shared by many people at once.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/brcode"
	"github.com/Paul-Sizon/pix-collect/internal/deliver"
	"github.com/Paul-Sizon/pix-collect/internal/events"
	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/kit"
	"github.com/Paul-Sizon/pix-collect/internal/money"
	"github.com/Paul-Sizon/pix-collect/internal/reconcile"
	"github.com/Paul-Sizon/pix-collect/internal/store"
)

//go:embed static
var static embed.FS

type Config struct {
	Addr       string // used to point the event bus at our own /hooks
	SampleCSV  string
	Fixtures   string
	OutDir     string
	HookSecret string
	Interval   time.Duration
	Fast       bool // no pacing between steps (tests)

	SessionTTL  time.Duration // idle time before a visitor's session is dropped (default 30m)
	MaxSessions int           // most sessions kept at once; the least recently used goes first (default 200)
}

// maxUpload caps an uploaded invoice CSV.
const maxUpload = 4 << 20

// pace scales the demo's deliberate pauses. Tests set Fast to skip them.
func (c Config) pace(d time.Duration) time.Duration {
	if c.Fast {
		return 0
	}
	return d
}

func (s *session) hookURL() string { return "http://" + s.cfg.Addr + "/hooks/" + s.id }

// session is one visitor's demo: its own mock API, kit, event bus, feed and
// output folder. Nothing in it is shared with another visitor.
type session struct {
	id   string
	cfg  Config // OutDir points at this session's own folder
	hub  *hub
	seen atomic.Int64 // unix nanos of the last request, for expiry

	op sync.Mutex // serializes kit operations (actions and poll rounds)

	mu         sync.Mutex
	mock       *jeeves.Mock
	kit        *kit.Kit
	bus        *events.Bus
	source     string
	valid      []invoice.Invoice
	rejected   []invoice.Rejection
	deliveries map[string]deliver.Delivery
	feed       []any // recent events, api calls and webhook receipts, for late joiners
	stage      string
	gen        int // bumped by reset and close; background work from an older session stops
	autoplay   bool
	polling    bool
	pollStop   context.CancelFunc
	scripts    map[string]jeeves.Script
}

func newSession(cfg Config, scripts map[string]jeeves.Script, id string) *session {
	cfg.OutDir = filepath.Join(cfg.OutDir, id)
	s := &session{id: id, cfg: cfg, hub: newHub(), scripts: scripts, autoplay: true}
	s.reset()
	s.touch()
	return s
}

func (s *session) touch()                          { s.seen.Store(time.Now().UnixNano()) }
func (s *session) idle(at time.Time) time.Duration { return at.Sub(time.Unix(0, s.seen.Load())) }

// close stops everything the session runs and deletes its files. Open
// streams end, so browsers reconnect and get a fresh session.
func (s *session) close() {
	s.stopPolling()
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	s.polling, s.pollStop = false, nil
	if s.bus != nil {
		_ = s.bus.Close()
	}
	_ = os.RemoveAll(s.cfg.OutDir)
	s.hub.send(map[string]any{"kind": "toast", "tone": "bad", "text": "This demo session timed out, so it starts over."})
	s.hub.close()
}

// reset starts over with a fresh mock API, store and bus.
func (s *session) reset() {
	s.stopPolling()
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.bus != nil {
		_ = s.bus.Close()
	}
	s.gen++
	s.polling, s.pollStop = false, nil
	_ = os.RemoveAll(s.cfg.OutDir)

	m := jeeves.NewMock(s.scripts)
	m.AutoAdvance = s.autoplay
	m.OnCall = func(c jeeves.CallLog) {
		s.push(map[string]any{"kind": "api", "method": c.Method, "path": c.Path, "status": c.Status, "note": c.Note, "at": now()})
	}
	bus := events.NewBus()
	_ = bus.WriteTo(filepath.Join(s.cfg.OutDir, "events.jsonl"))
	bus.PostTo(s.hookURL(), s.cfg.HookSecret)
	sub, _ := bus.Subscribe()
	go func() {
		for e := range sub {
			s.push(map[string]any{"kind": "event", "event": e, "at": now()})
		}
	}()
	st, _ := store.Open("")

	s.mock, s.bus = m, bus
	s.kit = &kit.Kit{
		Client: m, Store: st, Bus: bus,
		Deliver:     deliver.Mock{Dir: filepath.Join(s.cfg.OutDir, "deliveries"), Company: "Your Company"},
		MaxAttempts: 4, Backoff: 350 * time.Millisecond,
	}
	s.valid, s.rejected, s.source = nil, nil, ""
	s.deliveries = map[string]deliver.Delivery{}
	s.feed = nil
	s.stage = "load"
}

// push records a feed item and sends it to every browser.
func (s *session) push(item map[string]any) {
	s.mu.Lock()
	s.feed = append(s.feed, item)
	if len(s.feed) > 300 {
		s.feed = s.feed[len(s.feed)-300:]
	}
	s.mu.Unlock()
	s.hub.send(item)
}

func (s *session) changed() { s.hub.send(map[string]any{"kind": "state"}) }

// current returns the session's kit and mock. reset replaces both, so
// handlers take them once, under the lock, instead of reading s.kit directly.
func (s *session) current() (*kit.Kit, *jeeves.Mock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kit, s.mock
}

// live reports whether gen is still the current session.
func (s *session) live(gen int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen == gen
}

// record looks an invoice up in the current session's store.
func (s *session) record(number string) (store.Record, bool) {
	k, _ := s.current()
	s.mu.Lock()
	st := k.Store
	s.mu.Unlock()
	return st.Get(number)
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ---- actions

func (s *session) handleLoad(w http.ResponseWriter, r *http.Request) {
	var data []byte
	source := "sample"
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	file, hdr, err := r.FormFile("file")
	switch {
	case err == nil:
		defer func() { _ = file.Close() }()
		if data, err = io.ReadAll(file); err != nil {
			httpErr(w, err, http.StatusBadRequest)
			return
		}
		source = hdr.Filename
	case errors.Is(err, http.ErrMissingFile), errors.Is(err, http.ErrNotMultipart):
		if data, err = os.ReadFile(s.cfg.SampleCSV); err != nil {
			httpErr(w, err, http.StatusInternalServerError)
			return
		}
	default:
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpErr(w, fmt.Errorf("CSV is larger than %d MiB", maxUpload>>20), http.StatusRequestEntityTooLarge)
			return
		}
		httpErr(w, err, http.StatusBadRequest)
		return
	}
	res, err := invoice.Parse(bytes.NewReader(data), jeeves.Today(time.Now()))
	if err != nil {
		httpErr(w, err, 400)
		return
	}
	s.reset()
	s.mu.Lock()
	s.valid, s.rejected, s.source, s.stage = res.Valid, res.Rejected, source, "ready"
	s.mu.Unlock()
	s.changed()
	s.handleState(w, r)
}

func (s *session) handleCollect(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	if s.stage != "ready" {
		s.mu.Unlock()
		httpErr(w, fmt.Errorf("nothing to collect"), 409)
		return
	}
	s.stage = "collecting"
	invs := append([]invoice.Invoice(nil), s.valid...)
	k, gen := s.kit, s.gen
	s.mu.Unlock()
	s.changed()

	go func() {
		for _, inv := range invs {
			s.op.Lock()
			if !s.live(gen) { // reset while collecting
				s.op.Unlock()
				return
			}
			out := k.Collect(context.Background(), []invoice.Invoice{inv})
			s.op.Unlock()
			s.remember(out)
			s.changed()
			time.Sleep(s.cfg.pace(380 * time.Millisecond)) // paced so the dashboard can show each step
		}
		s.mu.Lock()
		if s.gen != gen {
			s.mu.Unlock()
			return
		}
		s.stage = "polling"
		s.mu.Unlock()
		s.changed()
		s.startPolling()
	}()
	w.WriteHeader(http.StatusAccepted)
}

func (s *session) remember(out []kit.Outcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range out {
		if o.Delivery != nil {
			s.deliveries[o.Invoice.Number] = *o.Delivery
		}
		if o.Err != nil {
			s.hub.send(map[string]any{"kind": "toast", "tone": "bad", "text": o.Invoice.Number + ": " + o.Err.Error()})
		}
	}
}

// handleCrash throws away local state and reruns collect, to show the 409
// path: the API already has every externalId, so nothing is charged twice.
func (s *session) handleCrash(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	if s.stage == "load" || s.stage == "ready" || s.stage == "collecting" {
		s.mu.Unlock()
		httpErr(w, fmt.Errorf("create charges first"), 409)
		return
	}
	invs := append([]invoice.Invoice(nil), s.valid...)
	k, gen := s.kit, s.gen
	s.mu.Unlock()

	go func() {
		s.op.Lock()
		if !s.live(gen) {
			s.op.Unlock()
			return
		}
		old := k.Store.All()
		fresh, _ := store.Open("") // in memory: cannot fail
		s.mu.Lock()
		k.Store = fresh // snapshot reads the store under s.mu
		s.mu.Unlock()
		recovered := 0
		for _, inv := range invs {
			// Reissued invoices live under a versioned externalId; the
			// original one is canceled. Carry those records over as-is.
			if rec := find(old, inv.Number); rec != nil && rec.Version > 1 {
				_ = fresh.Put(*rec)
				continue
			}
			out := k.Collect(context.Background(), []invoice.Invoice{inv})
			for _, o := range out {
				if o.Action == kit.ActionRecovered {
					recovered++
				}
			}
			// Keep delivery flags and notes from before: a real rerun
			// would resend, the demo shouldn't spam the feed.
			if rec := find(old, inv.Number); rec != nil {
				cur, _ := fresh.Get(inv.Number)
				cur.Delivered, cur.Notes = rec.Delivered, rec.Notes
				_ = fresh.Put(cur)
			}
			s.op.Unlock()
			s.changed()
			time.Sleep(s.cfg.pace(160 * time.Millisecond))
			s.op.Lock()
			if !s.live(gen) {
				s.op.Unlock()
				return
			}
		}
		s.op.Unlock()
		s.hub.send(map[string]any{"kind": "toast", "tone": "good", "text": fmt.Sprintf("Local state wiped and rebuilt: %d charges recovered through 409, none created twice", recovered)})
		s.changed()
		s.startPolling()
	}()
	w.WriteHeader(http.StatusAccepted)
}

func find(recs []store.Record, number string) *store.Record {
	for i := range recs {
		if recs[i].Invoice.Number == number {
			return &recs[i]
		}
	}
	return nil
}

func (s *session) handleReset(w http.ResponseWriter, r *http.Request) {
	s.reset()
	s.changed()
	s.handleState(w, r)
}

func (s *session) handleAutoplay(w http.ResponseWriter, r *http.Request) {
	var body struct{ On bool }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpErr(w, err, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.autoplay = body.On
	m := s.mock
	s.mu.Unlock()
	m.SetAutoAdvance(body.On)
	if body.On {
		s.startPolling()
	}
	s.changed()
	w.WriteHeader(http.StatusNoContent)
}

func (s *session) handleSimulate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action string `json:"action"` // pay, underpay, review, reject, expire
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpErr(w, err, 400)
		return
	}
	rec, ok := s.record(r.PathValue("number"))
	if !ok {
		httpErr(w, fmt.Errorf("unknown invoice"), 404)
		return
	}
	_, mock := s.current()
	var status jeeves.Status
	var paid money.BRL
	switch body.Action {
	case "pay":
		status = jeeves.StatusPaid
	case "underpay": // defensive case: the docs say this can't happen
		status, paid = jeeves.StatusPaid, rec.Charge.Amount*9/10
	case "review":
		status = jeeves.StatusUnderReview
	case "reject":
		status = jeeves.StatusActive
	case "expire":
		status = jeeves.StatusExpired
	default:
		httpErr(w, fmt.Errorf("unknown action %q", body.Action), 400)
		return
	}
	s.op.Lock()
	_, err := mock.Simulate(rec.Charge.ID, status, paid)
	s.op.Unlock()
	if err != nil {
		httpErr(w, err, 409)
		return
	}
	// The kit only learns about it on its next poll, exactly as in production.
	s.startPolling()
	w.WriteHeader(http.StatusAccepted)
}

func (s *session) handleReissue(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Amount string `json:"amount"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpErr(w, err, 400)
		return
	}
	var amt money.BRL
	if strings.TrimSpace(body.Amount) != "" {
		var err error
		if amt, err = money.Parse(strings.ReplaceAll(body.Amount, ",", ".")); err != nil || amt <= 0 {
			httpErr(w, fmt.Errorf("enter an amount like 590.00"), 400)
			return
		}
	}
	k, _ := s.current()
	s.op.Lock()
	o, err := k.Reissue(r.Context(), r.PathValue("number"), amt)
	s.op.Unlock()
	if err != nil {
		httpErr(w, err, 409)
		return
	}
	s.remember([]kit.Outcome{o})
	s.changed()
	s.startPolling()
	w.WriteHeader(http.StatusAccepted)
}

// handleForge sends an event with a bad signature to our own receiver, to
// show it gets rejected.
func (s *session) handleForge(w http.ResponseWriter, r *http.Request) {
	body := []byte(`{"id":"evt_forged","type":"pix.charge.paid","invoiceNumber":"INV-2046","status":"paid","amount":640.00}`)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.hookURL(), bytes.NewReader(body))
	if err != nil {
		httpErr(w, err, http.StatusInternalServerError)
		return
	}
	ts := fmt.Sprint(time.Now().Unix())
	req.Header.Set(events.SignatureHeader, "t="+ts+",v1="+events.Sign([]byte("not-the-secret"), ts, body))
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		httpErr(w, err, http.StatusBadGateway)
		return
	}
	_ = resp.Body.Close()
	w.WriteHeader(http.StatusNoContent)
}

// handleHook is the customer side: verify, then accept.
func (s *session) handleHook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	err = events.Verify([]byte(s.cfg.HookSecret), r.Header.Get(events.SignatureHeader), body, time.Now(), 5*time.Minute)
	var e events.Event
	_ = json.Unmarshal(body, &e)
	item := map[string]any{"kind": "hook", "type": e.Type, "invoice": e.InvoiceNumber, "id": e.ID, "at": now(), "verified": err == nil}
	if err != nil {
		item["error"] = err.Error()
		item["status"] = 401
		s.push(item)
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	item["status"] = 204
	s.push(item)
	w.WriteHeader(http.StatusNoContent)
}

// ---- polling

func (s *session) startPolling() {
	s.mu.Lock()
	if s.polling {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.polling, s.pollStop = true, cancel
	interval := s.cfg.Interval
	k, gen := s.kit, s.gen
	s.mu.Unlock()
	s.changed()

	go func() {
		defer cancel()
		defer func() {
			s.mu.Lock()
			stale := s.gen != gen // a reset already cleared the flags
			if !stale {
				s.polling = false
				if s.stage == "polling" {
					s.stage = "done"
				}
			}
			s.mu.Unlock()
			if !stale {
				s.changed()
			}
		}()
		idle := 0
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			s.op.Lock()
			st := k.PollOnce(ctx, true)
			s.op.Unlock()
			if st.Changed > 0 {
				idle = 0
				s.changed()
			} else {
				idle++
			}
			s.hub.send(map[string]any{"kind": "tick", "open": st.Open, "checked": st.Checked})
			// Stop when everything is final, or when nothing has moved for
			// a while (a charge waiting on a manual action). Any action
			// restarts it.
			if st.Open == 0 || idle >= 6 {
				return
			}
		}
	}()
}

func (s *session) stopPolling() {
	s.mu.Lock()
	if s.pollStop != nil {
		s.pollStop()
	}
	s.mu.Unlock()
}

// ---- reads

type invoiceView struct {
	Number         string                 `json:"number"`
	Line           int                    `json:"line"`
	Payer          string                 `json:"payer"`
	PersonType     string                 `json:"personType"`
	Document       string                 `json:"document"`
	Amount         money.BRL              `json:"amount"`
	AmountDisplay  string                 `json:"amountDisplay"`
	DueDate        string                 `json:"dueDate"`
	Memo           string                 `json:"memo"`
	NotifyTo       string                 `json:"notifyTo"`
	Channel        string                 `json:"channel"`
	Entity         string                 `json:"entity"`
	ExternalID     string                 `json:"externalId,omitempty"`
	Version        int                    `json:"version,omitempty"`
	ChargeID       string                 `json:"chargeId,omitempty"`
	Status         jeeves.Status          `json:"status,omitempty"`
	PayableUntil   string                 `json:"payableUntil,omitempty"`
	Delivered      bool                   `json:"delivered"`
	Message        string                 `json:"message,omitempty"`
	PixCopyPaste   string                 `json:"pixCopyPaste,omitempty"`
	PaymentDetails *jeeves.PaymentDetails `json:"paymentDetails,omitempty"`
	Superseded     []string               `json:"superseded,omitempty"`
	Notes          []string               `json:"notes,omitempty"`
	Charge         *jeeves.Charge         `json:"charge,omitempty"`
}

type stateView struct {
	Stage    string                  `json:"stage"`
	Source   string                  `json:"source"`
	Autoplay bool                    `json:"autoplay"`
	Polling  bool                    `json:"polling"`
	Invoices []invoiceView           `json:"invoices"`
	Rejected []invoice.Rejection     `json:"rejected"`
	Rows     []reconcile.Row         `json:"rows"`
	Ledger   []reconcile.EntityTotal `json:"ledger"`
	Totals   map[string]money.BRL    `json:"totals"`
	Counts   map[string]int          `json:"counts"`
	Feed     []any                   `json:"feed"`
}

func (s *session) snapshot() stateView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := stateView{
		Stage: s.stage, Source: s.source, Autoplay: s.autoplay, Polling: s.polling,
		Rejected: s.rejected, Totals: map[string]money.BRL{}, Counts: map[string]int{},
		Feed: append([]any(nil), s.feed...),
	}
	if v.Rejected == nil {
		v.Rejected = []invoice.Rejection{}
	}
	recs := s.kit.Store.All()
	for _, inv := range s.valid {
		iv := invoiceView{
			Number: inv.Number, Line: inv.Line, Payer: inv.PayerName, PersonType: string(inv.PersonType),
			Document: formatDoc(inv.Document), Amount: inv.Amount, AmountDisplay: inv.Amount.Display(),
			DueDate: inv.DueDate, Memo: inv.Memo, NotifyTo: inv.NotifyTo,
			Channel: string(deliver.ChannelFor(inv.NotifyTo)), Entity: inv.Entity,
		}
		if rec := find(recs, inv.Number); rec != nil {
			ch := rec.Charge
			iv.Amount, iv.AmountDisplay = rec.Invoice.Amount, rec.Invoice.Amount.Display()
			iv.ExternalID, iv.Version, iv.ChargeID, iv.Status = rec.ExternalID, rec.Version, ch.ID, ch.Status
			iv.PayableUntil, iv.Delivered, iv.PaymentDetails = ch.PayableUntil, rec.Delivered, ch.PaymentDetails
			iv.Superseded, iv.Notes = rec.Superseded, rec.Notes
			if ch.PixCopyPaste != nil {
				iv.PixCopyPaste = *ch.PixCopyPaste
			}
			if d, ok := s.deliveries[inv.Number]; ok {
				iv.Message = d.Body
			}
			c := ch
			iv.Charge = &c
		}
		v.Invoices = append(v.Invoices, iv)
		v.Totals["invoiced"] += iv.Amount
	}
	v.Rows = reconcile.Build(recs)
	v.Ledger = reconcile.ByEntity(v.Rows)
	for _, r := range v.Rows {
		v.Counts[r.Result]++
		switch r.Result {
		case reconcile.Matched, reconcile.AmountMismatch:
			if r.PaidAmount != nil {
				v.Totals["collected"] += *r.PaidAmount
			}
		case reconcile.StillOpen, reconcile.UnderReview:
			v.Totals["open"] += r.InvoiceAmount
		}
		if r.Result != reconcile.Matched && r.Result != reconcile.StillOpen && r.Result != reconcile.UnderReview {
			v.Counts["attention"]++
		}
	}
	v.Counts["charges"] = len(v.Rows)
	for _, iv := range v.Invoices {
		if iv.Delivered {
			v.Counts["delivered"]++
		}
	}
	return v
}

func (s *session) handleState(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.snapshot())
}

func (s *session) handleQR(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.record(r.PathValue("number"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, mock := s.current()
	ch, ok := mock.Peek(rec.Charge.ID)
	if !ok || ch.QRCodeImage == nil {
		http.NotFound(w, r)
		return
	}
	img, err := base64.StdEncoding.DecodeString(*ch.QRCodeImage)
	if err != nil {
		httpErr(w, err, 500)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(img)
}

// handleSampleQR serves one fixed, scannable (but unpayable) Pix QR for the
// landing page, so it has a real image before any CSV is loaded.
func handleSampleQR(w http.ResponseWriter, _ *http.Request) {
	payload := brcode.Payload{
		Key:          brcode.SampleKey,
		Amount:       8000,
		MerchantName: "PIX COLLECT DEMO",
		MerchantCity: "SAO PAULO",
		TxID:         "INV2042",
	}.Encode()
	b64, err := brcode.QRJPEGBase64(payload)
	if err != nil {
		httpErr(w, err, 500)
		return
	}
	img, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		httpErr(w, err, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("X-Pix-Payload", payload)
	_, _ = w.Write(img)
}

func (s *session) handleFile(w http.ResponseWriter, r *http.Request) {
	rows := s.snapshot().Rows
	var buf bytes.Buffer
	var err error
	switch r.PathValue("name") {
	case "invoices.reconciled.csv":
		err = reconcile.WriteCSV(&buf, rows)
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	case "ledger.by-entity.csv":
		err = reconcile.WriteEntityCSV(&buf, reconcile.ByEntity(rows))
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	case "events.jsonl":
		var data []byte
		data, err = os.ReadFile(filepath.Join(s.cfg.OutDir, "events.jsonl"))
		if errors.Is(err, os.ErrNotExist) {
			err = nil // no events yet
		}
		buf.Write(data)
		w.Header().Set("Content-Type", "application/x-ndjson")
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		httpErr(w, err, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+r.PathValue("name")+`"`)
	_, _ = w.Write(buf.Bytes())
}

func (s *session) handleStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		httpErr(w, fmt.Errorf("streaming unsupported"), 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	ch, leave := s.hub.join()
	defer leave()
	if _, err := fmt.Fprint(w, ": hello\n\n"); err != nil {
		return
	}
	fl.Flush()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	for {
		var err error
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			s.touch() // an open dashboard counts as activity
			_, err = fmt.Fprint(w, ": ping\n\n")
		case msg, ok := <-ch:
			if !ok {
				return // session closed; the browser reconnects to a new one
			}
			_, err = fmt.Fprintf(w, "data: %s\n\n", msg)
		}
		if err != nil {
			return // browser went away
		}
		fl.Flush()
	}
}

func formatDoc(d string) string {
	switch len(d) {
	case 11:
		return d[:3] + "." + d[3:6] + "." + d[6:9] + "-" + d[9:]
	case 14:
		return d[:2] + "." + d[2:5] + "." + d[5:8] + "/" + d[8:12] + "-" + d[12:]
	}
	return d
}

func httpErr(w http.ResponseWriter, err error, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// ---- hub: fan-out to SSE clients

type hub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
	closed  bool
}

func newHub() *hub { return &hub{clients: map[chan []byte]struct{}{}} }

func (h *hub) join() (chan []byte, func()) {
	ch := make(chan []byte, 256)
	h.mu.Lock()
	if h.closed {
		close(ch)
	} else {
		h.clients[ch] = struct{}{}
	}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.clients, ch)
		h.mu.Unlock()
	}
}

func (h *hub) send(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- data:
		default:
		}
	}
}

// close ends every stream, after delivering what was already queued.
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.clients {
		close(ch)
		delete(h.clients, ch)
	}
}
