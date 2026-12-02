package store

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
)

func record(line int, number string, status jeeves.Status) Record {
	img := "base64-jpeg"
	return Record{
		Invoice:    invoice.Invoice{Line: line, Number: number},
		ExternalID: number,
		Version:    1,
		Charge:     jeeves.Charge{ID: "ch_" + number, Status: status, QRCodeImage: &img},
	}
}

func TestInMemory(t *testing.T) {
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("INV-1"); ok {
		t.Fatal("empty store returned a record")
	}
	if err := s.Put(record(2, "INV-1", jeeves.StatusActive)); err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get("INV-1")
	if !ok || got.Status() != jeeves.StatusActive {
		t.Fatalf("got %+v, %v", got, ok)
	}
}

func TestPersistsAcrossOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := record(2, "INV-1", jeeves.StatusPaid)
	r.Delivered = true
	r.Notes = []string{"amount changed"}
	if err := s.Put(r); err != nil {
		t.Fatal(err)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := again.Get("INV-1")
	if !ok || got.Status() != jeeves.StatusPaid || !got.Delivered || got.Notes[0] != "amount changed" {
		t.Errorf("reopened record = %+v", got)
	}
}

func TestDropsQRImage(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "state.json"))
	r := record(2, "INV-1", jeeves.StatusActive)
	if err := s.Put(r); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get("INV-1"); got.Charge.QRCodeImage != nil {
		t.Error("store kept the QR image; it belongs in the delivery folder")
	}
	if r.Charge.QRCodeImage == nil {
		t.Error("Put cleared the caller's copy")
	}
}

func TestAllIsInFileOrder(t *testing.T) {
	s, _ := Open("")
	for _, r := range []Record{record(5, "C", ""), record(2, "A", ""), record(3, "B", ""), record(3, "AA", "")} {
		if err := s.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, r := range s.All() {
		got = append(got, r.Invoice.Number)
	}
	if fmt.Sprint(got) != "[A AA B C]" {
		t.Errorf("order = %v", got)
	}
}

func TestReturnsCopies(t *testing.T) {
	s, _ := Open("")
	if err := s.Put(record(2, "INV-1", jeeves.StatusActive)); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Get("INV-1")
	r.Charge.Status = jeeves.StatusPaid
	if again, _ := s.Get("INV-1"); again.Status() != jeeves.StatusActive {
		t.Error("changing a returned record changed the store")
	}
}

func TestFileIsOwnerOnlyAndNoTempLeft(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s, _ := Open(path)
	if err := s.Put(record(2, "INV-1", jeeves.StatusActive)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("state file mode = %v; it holds CPF/CNPJ numbers and must be owner-only", perm)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Error("temp file left behind after an atomic write")
	}
}

func TestCorruptFileIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Error("corrupt state opened without error; a rerun would then create duplicate charges")
	}
}

func TestConcurrentPuts(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "state.json"))
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Put(record(i+2, fmt.Sprintf("INV-%02d", i), jeeves.StatusActive)); err != nil {
				t.Error(err)
			}
			_ = s.All()
		}()
	}
	wg.Wait()
	if n := len(s.All()); n != 20 {
		t.Errorf("got %d records, want 20", n)
	}
}
