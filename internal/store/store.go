// Package store keeps the invoice -> charge map and each charge's last seen
// status on disk, so reruns don't double-create and a restarted poller
// doesn't re-emit events it already sent.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/Paul-Sizon/pix-collect/internal/invoice"
	"github.com/Paul-Sizon/pix-collect/internal/jeeves"
)

// Record is one invoice and the charge currently collecting it.
type Record struct {
	Invoice    invoice.Invoice `json:"invoice"`
	ExternalID string          `json:"externalId"`
	Version    int             `json:"version"` // 1, then 2 after a reissue (externalId gets -v2)
	Charge     jeeves.Charge   `json:"charge"`  // last snapshot, without the QR image
	Delivered  bool            `json:"delivered"`
	Superseded []string        `json:"superseded,omitempty"` // canceled charge IDs from earlier versions
	Notes      []string        `json:"notes,omitempty"`
}

func (r Record) Status() jeeves.Status { return r.Charge.Status }

// Store is a JSON file guarded by a mutex. Writes are atomic (temp + rename).
// Records hold payer CPF/CNPJ numbers (personal data under the LGPD), so the
// file is readable by its owner only.
type Store struct {
	path string
	mu   sync.Mutex
	recs map[string]*Record
}

// Open loads path, or starts empty if it doesn't exist. An empty path keeps
// everything in memory.
func Open(path string) (*Store, error) {
	s := &Store{path: path, recs: map[string]*Record{}}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is the operator's own output folder
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var list []*Record
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, r := range list {
		s.recs[r.Invoice.Number] = r
	}
	return s, nil
}

func (s *Store) Get(invoiceNumber string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[invoiceNumber]
	if !ok {
		return Record{}, false
	}
	return *r, true
}

// Put saves a record and flushes the file.
func (s *Store) Put(r Record) error {
	r.Charge.QRCodeImage = nil // the image lives in the delivery folder
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs[r.Invoice.Number] = &r
	return s.flushLocked()
}

// All returns every record in invoice-file order.
func (s *Store) All() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, 0, len(s.recs))
	for _, r := range s.recs {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Invoice.Line != out[j].Invoice.Line {
			return out[i].Invoice.Line < out[j].Invoice.Line
		}
		return out[i].Invoice.Number < out[j].Invoice.Number
	})
	return out
}

func (s *Store) flushLocked() error {
	if s.path == "" {
		return nil
	}
	list := make([]*Record, 0, len(s.recs))
	for _, r := range s.recs {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Invoice.Line < list[j].Invoice.Line })
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
