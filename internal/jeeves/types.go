// Package jeeves models the public Jeeves Pix Charges API
// (tryjeeves.redocly.app/apis/pix-charges). Field names follow the published
// request and response examples. This is not an official SDK.
package jeeves

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Paul-Sizon/pix-collect/internal/money"
)

// Status of a Pix charge, as documented.
type Status string

const (
	StatusActive      Status = "active"
	StatusUnderReview Status = "under_review" // payer paid, bank holds funds; may return to active
	StatusPaid        Status = "paid"
	StatusCanceled    Status = "canceled"
	StatusExpired     Status = "expired" // set 1 to 3 days after payableUntil
)

// Final reports whether polling can stop. under_review is not final.
func (s Status) Final() bool {
	return s == StatusPaid || s == StatusCanceled || s == StatusExpired
}

type PersonType string

const (
	PersonNatural PersonType = "natural" // CPF, 11 digits
	PersonLegal   PersonType = "legal"   // CNPJ, 14 digits
)

type PayerData struct {
	Name           string     `json:"name"`
	PersonType     PersonType `json:"personType"`
	DocumentNumber string     `json:"documentNumber"`
}

// CreateRequest is the body of POST /v1/pix-charges.
type CreateRequest struct {
	Amount              money.BRL         `json:"amount"`
	PayerData           PayerData         `json:"payerData"`
	DueDate             string            `json:"dueDate,omitempty"`             // YYYY-MM-DD, Brasilia calendar
	DaysPayableAfterDue *int              `json:"daysPayableAfterDue,omitempty"` // only with dueDate
	Memo                string            `json:"memo,omitempty"`                // up to 140 chars
	ExternalID          string            `json:"externalId,omitempty"`          // 1 to 64 chars, unique per org
	Metadata            map[string]string `json:"metadata,omitempty"`
}

// PaymentDetails is present once a charge is paid. The five names come from
// the paid example in the API reference.
type PaymentDetails struct {
	PaidAmount money.BRL `json:"paidAmount"`
	PaidAt     string    `json:"paidAt"`
	EndToEndID string    `json:"endToEndId"`
	PayerName  string    `json:"payerName"`
	PayerBank  string    `json:"payerBank"`
}

// Charge is a Pix charge as returned by create, get and list.
type Charge struct {
	ID                  string            `json:"id"`
	Status              Status            `json:"status"`
	ExternalID          *string           `json:"externalId"`
	Metadata            map[string]string `json:"metadata"`
	Amount              money.BRL         `json:"amount"`
	DueDate             string            `json:"dueDate"`
	DaysPayableAfterDue int               `json:"daysPayableAfterDue"`
	PayableUntil        string            `json:"payableUntil"`
	Memo                *string           `json:"memo"`
	PayerData           PayerData         `json:"payerData"`
	PixCopyPaste        *string           `json:"pixCopyPaste"`
	QRCodeImage         *string           `json:"qrCodeImage"` // base64 JPEG
	PaymentDetails      *PaymentDetails   `json:"paymentDetails,omitempty"`
	CreatedAt           string            `json:"createdAt"`
	UpdatedAt           string            `json:"updatedAt"`
}

// ListQuery filters GET /v1/pix-charges.
type ListQuery struct {
	Status       []Status
	ExternalID   string
	CreatedAtGTE string
	CreatedAtLTE string
	Page         int // default 1
	PageSize     int // 1 to 500, default 20
}

type ListResult struct {
	Rows  []Charge `json:"rows"`
	Count int      `json:"count"`
}

// Client is the surface the kit needs. The live HTTP client and the mock both
// implement it, so everything above this package runs the same either way.
type Client interface {
	Create(ctx context.Context, req CreateRequest) (Charge, error)
	Get(ctx context.Context, id string) (Charge, error)
	List(ctx context.Context, q ListQuery) (ListResult, error)
	Cancel(ctx context.Context, id string) (Charge, error)
}

// APIError is the documented error body:
// {"message": "...", "statusCode": 409, "errorData": {"chargeId": "..."}}
type APIError struct {
	Message    string         `json:"message"`
	StatusCode int            `json:"statusCode"`
	ErrorData  map[string]any `json:"errorData,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("jeeves: %d %s", e.StatusCode, e.Message)
}

// ExistingChargeID returns errorData.chargeId from a duplicate-externalId 409.
func (e *APIError) ExistingChargeID() string {
	if e == nil || e.ErrorData == nil {
		return ""
	}
	id, _ := e.ErrorData["chargeId"].(string)
	return id
}

// AsAPIError unwraps err into an *APIError, or nil.
func AsAPIError(err error) *APIError {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return nil
}

// Retryable reports whether the same request may be sent again unchanged.
// 502 is "the Pix provider failed": the guide says retry with the same
// externalId. 5xx and network errors are retried too. 400 and 422 are not.
func Retryable(err error) bool {
	if err == nil {
		return false
	}
	apiErr := AsAPIError(err)
	if apiErr == nil {
		return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
	}
	return apiErr.StatusCode >= 500 || apiErr.StatusCode == http.StatusTooManyRequests
}
