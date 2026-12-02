package events

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

func TestSignVerify(t *testing.T) {
	secret := []byte("s3cret")
	body := []byte(`{"type":"pix.charge.paid"}`)
	now := time.Unix(1_800_000_000, 0)
	ts := "1800000000"
	h := "t=" + ts + ",v1=" + Sign(secret, ts, body)

	if err := Verify(secret, h, body, now, time.Minute); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if Verify(secret, h, []byte(`{"type":"pix.charge.expired"}`), now, time.Minute) == nil {
		t.Error("tampered body accepted")
	}
	if Verify([]byte("other"), h, body, now, time.Minute) == nil {
		t.Error("wrong secret accepted")
	}
	if Verify(secret, h, body, now.Add(10*time.Minute), time.Minute) == nil {
		t.Error("replayed request accepted")
	}
}

func TestPublishPostsSignedEvent(t *testing.T) {
	got := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- Verify([]byte("k"), r.Header.Get(SignatureHeader), body, time.Now(), time.Minute)
	}))
	defer srv.Close()

	b := NewBus()
	b.PostTo(srv.URL, "k")
	sub, stop := b.Subscribe()
	defer stop()
	b.Publish(Event{Type: ChargePaid, InvoiceNumber: "INV-1"})

	if e := <-sub; e.ID == "" || e.Type != ChargePaid {
		t.Errorf("subscriber got %+v", e)
	}
	select {
	case err := <-got:
		if err != nil {
			t.Errorf("receiver could not verify: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no POST received")
	}
}

func TestVerifyRejectsMalformedHeaders(t *testing.T) {
	secret, body := []byte("k"), []byte("{}")
	now := time.Unix(1_800_000_000, 0)
	good := Sign(secret, "1800000000", body)
	cases := map[string]string{
		"empty":           "",
		"no signature":    "t=1800000000",
		"no timestamp":    "v1=" + good,
		"bad timestamp":   "t=yesterday,v1=" + good,
		"from the future": "t=1800000900,v1=" + Sign(secret, "1800000900", body),
		"uppercase hex":   "t=1800000000,v1=" + strings.ToUpper(good),
	}
	for name, h := range cases {
		if Verify(secret, h, body, now, time.Minute) == nil {
			t.Errorf("%s: accepted %q", name, h)
		}
	}
	// Order and spacing of the parts don't matter.
	if err := Verify(secret, " v1="+good+" , t=1800000000", body, now, time.Minute); err != nil {
		t.Errorf("reordered header rejected: %v", err)
	}
}

func TestForStatus(t *testing.T) {
	cases := []struct {
		from, to jeeves.Status
		want     string
	}{
		{jeeves.StatusActive, jeeves.StatusPaid, ChargePaid},
		{jeeves.StatusUnderReview, jeeves.StatusPaid, ChargePaid},
		{jeeves.StatusActive, jeeves.StatusUnderReview, ChargeUnderReview},
		{jeeves.StatusUnderReview, jeeves.StatusActive, ChargeReviewRejected},
		{jeeves.StatusActive, jeeves.StatusExpired, ChargeExpired},
		{jeeves.StatusActive, jeeves.StatusCanceled, ChargeCanceled},
		{"", jeeves.StatusActive, "pix.charge.active"},
	}
	for _, c := range cases {
		if got := ForStatus(c.from, c.to); got != c.want {
			t.Errorf("%s -> %s = %s, want %s", c.from, c.to, got, c.want)
		}
	}
}

func TestPostRetriesServerErrorsOnly(t *testing.T) {
	for _, tc := range []struct {
		name      string
		statuses  []int
		wantCalls int
		wantFinal int
	}{
		{"5xx then ok", []int{503, 502, 204}, 3, 204},
		{"4xx is final", []int{401}, 1, 401},
		{"gives up after 3", []int{500, 500, 500, 500}, 3, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			calls := 0
			keys := map[string]bool{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				keys[r.Header.Get("Idempotency-Key")] = true
				w.WriteHeader(tc.statuses[min(calls, len(tc.statuses)-1)])
				calls++
			}))
			defer srv.Close()

			done := make(chan int, 1)
			b := NewBus()
			b.OnDeliver = func(_ Event, status int, err error) {
				if err != nil {
					t.Error(err)
				}
				done <- status
			}
			b.PostTo(srv.URL, "k")
			e := b.Publish(Event{Type: ChargePaid})

			select {
			case got := <-done:
				if got != tc.wantFinal {
					t.Errorf("final status = %d, want %d", got, tc.wantFinal)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("delivery never finished")
			}
			mu.Lock()
			defer mu.Unlock()
			if calls != tc.wantCalls {
				t.Errorf("calls = %d, want %d", calls, tc.wantCalls)
			}
			if len(keys) != 1 || !keys[e.ID] {
				t.Errorf("Idempotency-Key must be the event ID on every attempt, got %v", keys)
			}
		})
	}
}

func TestWriteToAppendsJSONLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "events.jsonl")
	for range 2 { // a second process appends, it doesn't truncate
		b := NewBus()
		if err := b.WriteTo(path); err != nil {
			t.Fatal(err)
		}
		b.Publish(Event{Type: ChargeCreated, InvoiceNumber: "INV-1", Amount: money.BRL(8000)})
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines", len(lines))
	}
	var e Event
	if err := json.Unmarshal([]byte(lines[0]), &e); err != nil || e.Amount != 8000 || e.ID == "" || e.At == "" {
		t.Errorf("line = %s (%v)", lines[0], err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("event log mode %v, want owner-only", fi.Mode().Perm())
	}
}

func TestSlowSubscriberDoesNotBlockPublish(t *testing.T) {
	b := NewBus()
	_, stop := b.Subscribe() // never read
	defer stop()
	finished := make(chan struct{})
	go func() {
		for range 500 { // more than the channel buffer
			b.Publish(Event{Type: ChargeCreated})
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("Publish blocked on a subscriber that never reads")
	}
}

func TestUnsubscribeTwiceAndAfterClose(t *testing.T) {
	b := NewBus()
	_, stop := b.Subscribe()
	stop()
	stop() // must not panic on a closed channel
	_, stop2 := b.Subscribe()
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	stop2()
}

// FuzzVerify: no header crashes Verify, and none is accepted unless it
// carries the real signature.
func FuzzVerify(f *testing.F) {
	secret, body := []byte("k"), []byte(`{"type":"pix.charge.paid"}`)
	now := time.Unix(1_800_000_000, 0)
	f.Add("t=1800000000,v1=" + Sign(secret, "1800000000", body))
	f.Add("t=,v1=")
	f.Add(",,,=,t==1")
	f.Fuzz(func(t *testing.T, header string) {
		if Verify(secret, header, body, now, time.Minute) != nil {
			return
		}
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
		if sig != Sign(secret, ts, body) {
			t.Fatalf("accepted forged header %q", header)
		}
	})
}
