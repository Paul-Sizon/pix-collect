package events

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
