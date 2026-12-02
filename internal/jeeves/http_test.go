package jeeves

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPClientRequestsAndErrors(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/pix-charges":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &gotBody)
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"message":"The externalId is already used by another charge.","statusCode":409,"errorData":{"chargeId":"abc"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/pix-charges":
			if r.URL.Query()["status"][1] != "under_review" || r.URL.Query().Get("pageSize") != "500" {
				t.Errorf("query = %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"rows":[{"id":"abc","status":"active","amount":150.75}],"count":1}`)
		default:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "bad gateway")
		}
	}))
	defer srv.Close()

	c, err := NewHTTPClient(HTTPConfig{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	_, err = c.Create(ctx, req("INV-1"))
	if e := AsAPIError(err); e == nil || e.ExistingChargeID() != "abc" {
		t.Fatalf("create err = %v", err)
	}
	if gotBody["amount"] != 150.75 || gotBody["externalId"] != "INV-1" {
		t.Errorf("body = %v", gotBody)
	}

	res, err := c.List(ctx, ListQuery{Status: []Status{StatusActive, StatusUnderReview}, PageSize: 500})
	if err != nil || res.Count != 1 || res.Rows[0].Amount != 15075 {
		t.Errorf("list = %+v %v", res, err)
	}

	_, err = c.Get(ctx, "x")
	if e := AsAPIError(err); e == nil || e.StatusCode != http.StatusBadGateway || !Retryable(err) {
		t.Errorf("non-JSON 502 = %v", err)
	}
}
