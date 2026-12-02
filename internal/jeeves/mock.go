package jeeves

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Paul-Sizon/pix-collect/internal/brcode"
	"github.com/Paul-Sizon/pix-collect/internal/money"
)

// Step is one point on a mock charge's timeline.
type Step struct {
	Status     Status `json:"status"`
	PaidAmount string `json:"paidAmount,omitempty"` // defaults to the charge amount
}

// Script drives one mock charge, keyed by externalId in the fixture file.
type Script struct {
	// Steps play in order, one per Get (or per List that returns the charge).
	// The charge starts active; the last step sticks.
	Steps []Step `json:"steps"`
	// CreateFailures makes the first N creates return 502, like a Pix
	// provider hiccup, so the retry path runs.
	CreateFailures int `json:"createFailures,omitempty"`
}

// LoadScripts reads a fixture file: {"INV-1": {"steps": [...]}, ...}.
func LoadScripts(path string) (map[string]Script, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is the operator's own -fixtures flag
	if err != nil {
		return nil, err
	}
	var s map[string]Script
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// CallLog is reported for each mock request, so a UI can show the traffic.
type CallLog struct {
	Method string
	Path   string
	Status int
	Note   string
}

// Mock is an in-memory stand-in for the Pix Charges API. It validates
// requests with the documented rules and returns the documented shapes,
// including the 409 duplicate-externalId body.
type Mock struct {
	Now    func() time.Time
	OnCall func(CallLog)
	// AutoAdvance plays scripts on each read. Off, charges move only when
	// the simulator methods (Pay, Review, ...) are called.
	AutoAdvance bool
	// Deterministic makes ids and endToEndIds sequential, for golden tests.
	Deterministic bool

	mu         sync.Mutex
	scripts    map[string]Script
	charges    map[string]*mockCharge
	byExternal map[string]string
	order      []string
	fails      map[string]int
	seq        int
	path       string // optional file the mock persists to, see PersistTo
}

type mockCharge struct {
	Charge
	script Script
	cursor int
}

func NewMock(scripts map[string]Script) *Mock {
	if scripts == nil {
		scripts = map[string]Script{}
	}
	return &Mock{
		Now:         time.Now,
		AutoAdvance: true,
		scripts:     scripts,
		charges:     map[string]*mockCharge{},
		byExternal:  map[string]string{},
		fails:       map[string]int{},
	}
}

var brasilia = func() *time.Location {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		return time.FixedZone("BRT", -3*60*60)
	}
	return loc
}()

// Today is the current date on the Brasilia calendar, which the API uses
// for dueDate and payableUntil.
func Today(now time.Time) time.Time {
	y, m, d := now.In(brasilia).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func (m *Mock) log(method, path string, status int, note string) {
	if m.OnCall != nil {
		m.OnCall(CallLog{Method: method, Path: path, Status: status, Note: note})
	}
}

func badRequest(msg string) *APIError { return &APIError{StatusCode: 400, Message: msg} }

func (m *Mock) Create(_ context.Context, req CreateRequest) (Charge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	const path = "/v1/pix-charges"

	if err := m.validate(req); err != nil {
		m.log("POST", path, err.StatusCode, err.Message)
		return Charge{}, err
	}
	if req.ExternalID != "" {
		if id, ok := m.byExternal[req.ExternalID]; ok {
			err := &APIError{
				Message:    "The externalId is already used by another charge.",
				StatusCode: 409,
				ErrorData:  map[string]any{"chargeId": id},
			}
			m.log("POST", path, 409, req.ExternalID+" already exists")
			return Charge{}, err
		}
		if sc := m.scripts[req.ExternalID]; m.fails[req.ExternalID] < sc.CreateFailures {
			m.fails[req.ExternalID]++
			m.saveLocked()
			m.log("POST", path, 502, "Pix provider failed")
			return Charge{}, &APIError{StatusCode: 502, Message: "The Pix provider failed to create the charge."}
		}
	}

	now := m.Now().UTC()
	today := Today(now)
	due, days := today.AddDate(0, 0, 365), 0
	if req.DueDate != "" {
		due, _ = time.Parse(time.DateOnly, req.DueDate)
		days = 180
		if req.DaysPayableAfterDue != nil {
			days = *req.DaysPayableAfterDue
		}
	}

	id := m.newID()
	payload := brcode.Payload{
		Key:          brcode.SampleKey,
		Amount:       req.Amount,
		MerchantName: "PIX COLLECT SAMPLE",
		MerchantCity: "SAO PAULO",
		TxID:         req.ExternalID,
	}.Encode()
	qr, err := brcode.QRJPEGBase64(payload)
	if err != nil {
		return Charge{}, err
	}

	ts := now.Format(time.RFC3339)
	ch := &mockCharge{
		Charge: Charge{
			ID:                  id,
			Status:              StatusActive,
			ExternalID:          strPtr(req.ExternalID),
			Metadata:            req.Metadata,
			Amount:              req.Amount,
			DueDate:             due.Format(time.DateOnly),
			DaysPayableAfterDue: days,
			PayableUntil:        due.AddDate(0, 0, days).Format(time.DateOnly),
			Memo:                strPtr(req.Memo),
			PayerData:           req.PayerData,
			PixCopyPaste:        &payload,
			QRCodeImage:         &qr,
			CreatedAt:           ts,
			UpdatedAt:           ts,
		},
		script: m.scripts[req.ExternalID],
	}
	m.charges[id] = ch
	m.order = append(m.order, id)
	if req.ExternalID != "" {
		m.byExternal[req.ExternalID] = id
	}
	m.saveLocked()
	m.log("POST", path, 201, req.ExternalID)
	return ch.Charge, nil
}

func (m *Mock) validate(req CreateRequest) *APIError {
	switch {
	case req.Amount <= 0:
		return badRequest("amount must be positive")
	case len(req.PayerData.Name) < 1 || len(req.PayerData.Name) > 100:
		return badRequest("payerData.name must be 1 to 100 characters")
	case req.PayerData.PersonType != PersonNatural && req.PayerData.PersonType != PersonLegal:
		return badRequest("payerData.personType must be natural or legal")
	case !digits(req.PayerData.DocumentNumber) ||
		(len(req.PayerData.DocumentNumber) != 11 && len(req.PayerData.DocumentNumber) != 14):
		return badRequest("payerData.documentNumber must be 11 or 14 digits")
	case len([]rune(req.Memo)) > 140:
		return badRequest("memo must be at most 140 characters")
	case len(req.ExternalID) > 64:
		return badRequest("externalId must be at most 64 characters")
	case req.DueDate == "" && req.DaysPayableAfterDue != nil:
		return badRequest("daysPayableAfterDue requires dueDate")
	case req.DaysPayableAfterDue != nil && (*req.DaysPayableAfterDue < 0 || *req.DaysPayableAfterDue > 180):
		return badRequest("daysPayableAfterDue must be 0 to 180")
	}
	for k, v := range req.Metadata {
		if k == "" || v == "" {
			return badRequest("metadata values must be non-empty strings")
		}
	}
	if req.DueDate != "" {
		due, err := time.Parse(time.DateOnly, req.DueDate)
		if err != nil {
			return badRequest("dueDate must be YYYY-MM-DD")
		}
		today := Today(m.Now())
		if due.Before(today) || due.After(today.AddDate(0, 0, 365)) {
			return badRequest("dueDate must be from today to 365 days from today")
		}
	}
	return nil
}

func (m *Mock) Get(_ context.Context, id string) (Charge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := "/v1/pix-charges/" + id
	ch, ok := m.charges[id]
	if !ok {
		m.log("GET", path, 404, "")
		return Charge{}, &APIError{StatusCode: 404, Message: "Pix charge not found."}
	}
	if m.AutoAdvance {
		m.advance(ch)
		m.saveLocked()
	}
	m.log("GET", path, 200, string(ch.Status))
	return ch.Charge, nil
}

func (m *Mock) List(_ context.Context, q ListQuery) (ListResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := map[Status]bool{}
	for _, s := range q.Status {
		want[s] = true
	}
	var rows []Charge
	for _, id := range m.order {
		ch := m.charges[id]
		if q.ExternalID != "" && (ch.ExternalID == nil || *ch.ExternalID != q.ExternalID) {
			continue
		}
		if len(want) > 0 && !want[ch.Status] {
			continue
		}
		if m.AutoAdvance {
			m.advance(ch)
		}
		rows = append(rows, ch.Charge)
	}
	if m.AutoAdvance {
		m.saveLocked()
	}
	page, size := max(q.Page, 1), q.PageSize
	if size <= 0 {
		size = 20
	}
	count := len(rows)
	start := min((page-1)*size, count)
	end := min(start+size, count)
	m.log("GET", "/v1/pix-charges", 200, fmt.Sprintf("%d rows", end-start))
	return ListResult{Rows: rows[start:end], Count: count}, nil
}

func (m *Mock) Cancel(_ context.Context, id string) (Charge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := "/v1/pix-charges/" + id + "/cancel"
	ch, ok := m.charges[id]
	if !ok {
		m.log("POST", path, 404, "")
		return Charge{}, &APIError{StatusCode: 404, Message: "Pix charge not found."}
	}
	if ch.Status != StatusActive {
		m.log("POST", path, 409, "not active")
		return Charge{}, &APIError{StatusCode: 409, Message: "Only active charges can be canceled."}
	}
	m.set(ch, StatusCanceled, 0)
	m.saveLocked()
	m.log("POST", path, 200, "canceled")
	return ch.Charge, nil
}

// advance plays the next scripted step. Charges without a script stay active.
func (m *Mock) advance(ch *mockCharge) {
	if ch.Status.Final() || ch.cursor >= len(ch.script.Steps) {
		return
	}
	step := ch.script.Steps[ch.cursor]
	ch.cursor++
	paid := ch.Amount
	if step.PaidAmount != "" {
		if v, err := money.Parse(step.PaidAmount); err == nil {
			paid = v
		}
	}
	m.set(ch, step.Status, paid)
}

func (m *Mock) set(ch *mockCharge, s Status, paid money.BRL) {
	if ch.Status == s {
		return
	}
	now := m.Now().UTC()
	ch.Status = s
	ch.UpdatedAt = now.Format(time.RFC3339)
	if s == StatusPaid {
		if paid == 0 {
			paid = ch.Amount
		}
		ch.PaymentDetails = &PaymentDetails{
			PaidAmount: paid,
			PaidAt:     now.Format(time.RFC3339),
			EndToEndID: m.endToEnd(now),
			PayerName:  ch.PayerData.Name,
			PayerBank:  "Banco Exemplo S.A.",
		}
	}
}

// Simulate moves a charge by hand, for the web demo: the payer pays, the bank
// holds it for review, the review is rejected, or the charge expires.
// paid is ignored unless s is paid; zero means the exact charge amount.
func (m *Mock) Simulate(id string, s Status, paid money.BRL) (Charge, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.charges[id]
	if !ok {
		return Charge{}, fmt.Errorf("no charge %s", id)
	}
	if ch.Status.Final() {
		return ch.Charge, fmt.Errorf("charge is already %s", ch.Status)
	}
	if s == StatusActive && ch.Status != StatusUnderReview {
		return ch.Charge, fmt.Errorf("only a charge under review can go back to active")
	}
	ch.cursor = len(ch.script.Steps) // a manual move overrides the script
	m.set(ch, s, paid)
	m.saveLocked()
	return ch.Charge, nil
}

// SetAutoAdvance turns script playback on or off while the mock is in use.
func (m *Mock) SetAutoAdvance(on bool) {
	m.mu.Lock()
	m.AutoAdvance = on
	m.mu.Unlock()
}

// Peek returns a charge without advancing its script or logging a call.
func (m *Mock) Peek(id string) (Charge, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.charges[id]
	if !ok {
		return Charge{}, false
	}
	return ch.Charge, true
}

// Charges returns every mock charge, oldest first.
func (m *Mock) Charges() []Charge {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Charge, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.charges[id].Charge)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

func (m *Mock) newID() string {
	if !m.Deterministic {
		return uuid4()
	}
	m.seq++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", m.seq)
}

func (m *Mock) endToEnd(t time.Time) string {
	if !m.Deterministic {
		return endToEndID(t)
	}
	m.seq++
	return fmt.Sprintf("E12345678%s%011d", t.Format("200601021504"), m.seq)
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// endToEndID mimics the Pix E2E format: E + 8-digit ISPB + yyyyMMddHHmm + 11 chars.
func endToEndID(t time.Time) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var b [11]byte
	_, _ = rand.Read(b[:])
	var tail strings.Builder
	for _, c := range b {
		tail.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	return "E12345678" + t.Format("200601021504") + tail.String()
}

// mockFile is the on-disk form of a mock, so separate commands (collect,
// then poll) can share one fake API between processes.
type mockFile struct {
	Charges []mockChargeFile `json:"charges"`
	Fails   map[string]int   `json:"fails"`
	Seq     int              `json:"seq"`
}

type mockChargeFile struct {
	Charge Charge `json:"charge"`
	Cursor int    `json:"cursor"`
}

// PersistTo loads path if it exists and saves the mock there after every
// change.
func (m *Mock) PersistTo(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.path = path
	data, err := os.ReadFile(path) //nolint:gosec // G304: path is the operator's own output folder
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var f mockFile
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, c := range f.Charges {
		ch := &mockCharge{Charge: c.Charge, cursor: c.Cursor}
		if c.Charge.ExternalID != nil {
			ch.script = m.scripts[*c.Charge.ExternalID]
			m.byExternal[*c.Charge.ExternalID] = c.Charge.ID
		}
		m.charges[c.Charge.ID] = ch
		m.order = append(m.order, c.Charge.ID)
	}
	if f.Fails != nil {
		m.fails = f.Fails
	}
	m.seq = f.Seq
	return nil
}

func (m *Mock) saveLocked() {
	if m.path == "" {
		return
	}
	f := mockFile{Fails: m.fails, Seq: m.seq}
	for _, id := range m.order {
		c := m.charges[id]
		f.Charges = append(f.Charges, mockChargeFile{Charge: c.Charge, Cursor: c.cursor})
	}
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	// The mock stands in for a remote API, so a failed save is not the
	// caller's error to handle; but never replace a good file with a
	// half-written one.
	if os.WriteFile(m.path+".tmp", data, 0o600) == nil {
		_ = os.Rename(m.path+".tmp", m.path)
	}
}
