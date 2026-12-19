package services

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PaystackClient interacts with the Paystack REST API and verifies webhook signatures.
type PaystackClient struct {
	secretKey  string
	baseURL    string
	httpClient *http.Client
}

// NewPaystackClient creates a Paystack API client with safe HTTP timeouts.
func NewPaystackClient(secretKey, baseURL string) *PaystackClient {
	return &PaystackClient{
		secretKey: strings.TrimSpace(secretKey),
		baseURL:   strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

// IsConfigured reports whether a Paystack secret key is available.
func (p *PaystackClient) IsConfigured() bool {
	return p.secretKey != ""
}

// InitializeRequest defines the payload sent to POST /transaction/initialize.
type InitializeRequest struct {
	Email       string         `json:"email"`
	Amount      int64          `json:"amount"` // Integer amount in kobo
	Reference   string         `json:"reference"`
	CallbackURL string         `json:"callback_url"`
	Currency    string         `json:"currency,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// InitializeResponse represents the Paystack initialize API response.
type InitializeResponse struct {
	Status  bool   `json:"status"`
	Message string `json:"message"`
	Data    struct {
		AuthorizationURL string `json:"authorization_url"`
		AccessCode       string `json:"access_code"`
		Reference        string `json:"reference"`
	} `json:"data"`
}

// InitializeTransaction initiates a Paystack checkout session and returns the authorization URL.
func (p *PaystackClient) InitializeTransaction(ctx context.Context, req InitializeRequest) (*InitializeResponse, error) {
	if p.secretKey == "" {
		return nil, fmt.Errorf("paystack secret key is not configured")
	}
	if req.Currency == "" {
		req.Currency = "NGN"
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal paystack init request: %w", err)
	}

	endpoint := p.baseURL + "/transaction/initialize"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create paystack request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.secretKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("call paystack initialize: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read paystack response: %w", err)
	}

	var parsed InitializeResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode paystack response (status %d): %w", resp.StatusCode, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !parsed.Status {
		return nil, fmt.Errorf("paystack initialize failed (status %d): %s", resp.StatusCode, parsed.Message)
	}

	authURL, err := url.Parse(parsed.Data.AuthorizationURL)
	if err != nil || (authURL.Scheme != "https" && authURL.Scheme != "http") || authURL.Host == "" {
		return nil, fmt.Errorf("paystack returned invalid authorization_url")
	}

	return &parsed, nil
}

// VerifySignature validates Paystack's x-paystack-signature header using HMAC SHA-512
// and constant-time comparison (hmac.Equal).
func (p *PaystackClient) VerifySignature(rawBody []byte, signatureHeader string) bool {
	if p.secretKey == "" {
		return false
	}
	sigHex := strings.TrimSpace(signatureHeader)
	if sigHex == "" {
		return false
	}
	providedMAC, err := hex.DecodeString(sigHex)
	if err != nil || len(providedMAC) == 0 {
		return false
	}

	mac := hmac.New(sha512.New, []byte(p.secretKey))
	mac.Write(rawBody)
	expectedMAC := mac.Sum(nil)

	return hmac.Equal(expectedMAC, providedMAC)
}
