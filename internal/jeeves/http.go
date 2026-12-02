package jeeves

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SandboxURL is the host the issuing guide uses.
const SandboxURL = "https://public-sandbox.tryjeeves.com"

// HTTPClient talks to the real API. Auth is OAuth 2.0 client credentials over
// mTLS; credentials and certificates come from Jeeves support. The kit takes
// an already-issued bearer token and never stores secrets on disk.
type HTTPClient struct {
	BaseURL        string
	Token          string // Authorization: Bearer <token>
	AcceptLanguage string // en-US, es-MX or pt-BR
	HTTP           *http.Client
}

// HTTPConfig is read from the environment by the commands.
type HTTPConfig struct {
	BaseURL  string
	Token    string
	CertFile string // client certificate for mTLS
	KeyFile  string
}

func NewHTTPClient(cfg HTTPConfig) (*HTTPClient, error) {
	if cfg.Token == "" {
		return nil, fmt.Errorf("live mode needs JEEVES_ACCESS_TOKEN")
	}
	base := cfg.BaseURL
	if base == "" {
		base = SandboxURL
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.CertFile != "" || cfg.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load mTLS certificate: %w", err)
		}
		transport.TLSClientConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	return &HTTPClient{
		BaseURL: strings.TrimRight(base, "/"),
		Token:   cfg.Token,
		HTTP:    &http.Client{Transport: transport, Timeout: 30 * time.Second},
	}, nil
}

func (c *HTTPClient) Create(ctx context.Context, req CreateRequest) (Charge, error) {
	var ch Charge
	err := c.do(ctx, http.MethodPost, "/v1/pix-charges", req, &ch)
	return ch, err
}

func (c *HTTPClient) Get(ctx context.Context, id string) (Charge, error) {
	var ch Charge
	err := c.do(ctx, http.MethodGet, "/v1/pix-charges/"+url.PathEscape(id), nil, &ch)
	return ch, err
}

func (c *HTTPClient) Cancel(ctx context.Context, id string) (Charge, error) {
	var ch Charge
	err := c.do(ctx, http.MethodPost, "/v1/pix-charges/"+url.PathEscape(id)+"/cancel", nil, &ch)
	return ch, err
}

func (c *HTTPClient) List(ctx context.Context, q ListQuery) (ListResult, error) {
	v := url.Values{}
	// The reference shows both status=a&status=b and status=a,b. Repeated
	// params is the form its parameter description gives.
	for _, s := range q.Status {
		v.Add("status", string(s))
	}
	if q.ExternalID != "" {
		v.Set("externalId", q.ExternalID)
	}
	if q.CreatedAtGTE != "" {
		v.Set("createdAt[gte]", q.CreatedAtGTE)
	}
	if q.CreatedAtLTE != "" {
		v.Set("createdAt[lte]", q.CreatedAtLTE)
	}
	if q.Page > 0 {
		v.Set("page", strconv.Itoa(q.Page))
	}
	if q.PageSize > 0 {
		v.Set("pageSize", strconv.Itoa(q.PageSize))
	}
	path := "/v1/pix-charges"
	if enc := v.Encode(); enc != "" {
		path += "?" + enc
	}
	var res ListResult
	err := c.do(ctx, http.MethodGet, path, nil, &res)
	return res, err
}

func (c *HTTPClient) do(ctx context.Context, method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.AcceptLanguage != "" {
		req.Header.Set("Accept-Language", c.AcceptLanguage)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		apiErr := &APIError{}
		if json.Unmarshal(data, apiErr) != nil || apiErr.StatusCode == 0 {
			apiErr = &APIError{StatusCode: resp.StatusCode, Message: strings.TrimSpace(string(data))}
		}
		if apiErr.StatusCode == 0 {
			apiErr.StatusCode = resp.StatusCode
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}
