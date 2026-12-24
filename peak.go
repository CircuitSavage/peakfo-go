// Package peak is a Go client for the Peak CAPTCHA-solving API
// (Cloudflare Turnstile + Cloudflare 5-second challenge).
//
// Request shapes were checked against https://api.peak.fo on 2026-10-03.
// Error replies (codes, statuses, task ids) were checked again on 2026-12-21,
// and the proxy_error reply on 2026-12-24.
package peak

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// DefaultBaseURL is the Peak API base.
const DefaultBaseURL = "https://api.peak.fo"

// Sentinel errors. Test for them with errors.Is.
var (
	ErrUnauthorized        = errors.New("peak: unauthorized (check API key)")
	ErrInsufficientBalance = errors.New("peak: insufficient balance")
	// ErrTimeout: Peak ran out of time on the solve (error_code "timeout").
	// The call is not billed and can be retried.
	ErrTimeout = errors.New("peak: solve timed out")
	// ErrProxy: Peak could not connect through the proxy you passed
	// (error_code "proxy_error"). Retry with a different proxy.
	ErrProxy = errors.New("peak: proxy connection failed")
	// ErrTaskDisabled: the task type is switched off on Peak's side
	// (error_code "task_disabled").
	ErrTaskDisabled = errors.New("peak: task type disabled")
	// ErrInvalidRequest: the API rejected the request itself (error_code
	// "missing_fields" or "invalid_task_type"). A retry fails the same way.
	ErrInvalidRequest = errors.New("peak: invalid request")
)

// Client talks to the Peak API.
type Client struct {
	APIKey  string
	BaseURL string
	HTTP    *http.Client
}

// New returns a client with a 60s timeout. Peak gives up on a solve after
// about 40s (about 50s through your own proxy) and answers with the
// "timeout" code, so 60s leaves room for that reply to arrive.
func New(apiKey string) *Client {
	return &Client{
		APIKey:  apiKey,
		BaseURL: DefaultBaseURL,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

type apiResponse struct {
	Success   bool            `json:"success"`
	Data      json.RawMessage `json:"data"`
	Error     string          `json:"error"`
	ErrorCode string          `json:"error_code"`
	TaskID    string          `json:"task_id"`
	Cost      float64         `json:"cost"`
}

// APIError is a success:false reply from the API. Code, Status and TaskID
// come straight from the reply; Code and TaskID are empty when the API sent
// none. Quote TaskID when you write to support.
type APIError struct {
	Message string
	Code    string
	Status  int
	TaskID  string
}

func (e *APIError) Error() string { return "peak: " + e.Message }

// Is lets errors.Is match an APIError against the sentinel errors.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrUnauthorized:
		return e.Status == http.StatusUnauthorized || e.Code == "invalid_api_key"
	case ErrInsufficientBalance:
		return e.Status == http.StatusPaymentRequired
	case ErrTimeout:
		return e.Code == "timeout"
	case ErrProxy:
		return e.Code == "proxy_error"
	case ErrTaskDisabled:
		return e.Code == "task_disabled"
	case ErrInvalidRequest:
		return e.Code == "missing_fields" || e.Code == "invalid_task_type"
	}
	return false
}

func (c *Client) do(req *http.Request) (json.RawMessage, error) {
	req.Header.Set("X-API-Key", c.APIKey)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r apiResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		// No JSON body to read a message from: fall back to the status.
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return nil, ErrUnauthorized
		case http.StatusPaymentRequired:
			return nil, ErrInsufficientBalance
		}
		return nil, fmt.Errorf("peak: unreadable reply (HTTP %d): %w", resp.StatusCode, err)
	}
	if !r.Success {
		msg := r.Error
		if msg == "" {
			msg = fmt.Sprintf("request failed (%d)", resp.StatusCode)
		}
		return nil, &APIError{Message: msg, Code: r.ErrorCode, Status: resp.StatusCode, TaskID: r.TaskID}
	}
	return r.Data, nil
}

func (c *Client) solve(ctx context.Context, payload map[string]string) (json.RawMessage, error) {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/solve", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

// normalizeURL appends a trailing slash if the target page URL is missing
// one. The API needed the slash when v1.0.0 shipped. On 2026-12-21 it
// accepted Turnstile URLs with or without one, so this is kept only so
// that v1.0.0 callers send the same request as before.
func normalizeURL(url string) string {
	if strings.ContainsAny(url, "?#") {
		return url // don't rewrite query/fragment URLs; pass through as given.
	}
	if strings.HasSuffix(url, "/") {
		return url
	}
	return url + "/"
}

// SolveTurnstile solves a Cloudflare Turnstile challenge through your own
// proxy and returns the token for the cf-turnstile-response field. proxy
// must be in http://user:pass@host:port format. The API rejects the
// request without one (ErrInvalidRequest); use SolveTurnstileProxyless to
// route through Peak's own pool instead.
func (c *Client) SolveTurnstile(ctx context.Context, pageURL, sitekey, proxy string) (string, error) {
	payload := map[string]string{
		"task_type": "turnstiletask",
		"url":       normalizeURL(pageURL),
		"sitekey":   sitekey,
		"proxy":     proxy,
	}
	return c.solveTurnstileToken(ctx, payload)
}

// SolveTurnstileProxyless solves a Cloudflare Turnstile challenge without
// supplying a proxy: Peak routes the request through its own pool. It is
// priced the same per 1,000 as SolveTurnstile; see https://peak.fo/#pricing.
func (c *Client) SolveTurnstileProxyless(ctx context.Context, pageURL, sitekey string) (string, error) {
	payload := map[string]string{
		"task_type": "TurnstileTaskProxyLess",
		"url":       normalizeURL(pageURL),
		"sitekey":   sitekey,
	}
	return c.solveTurnstileToken(ctx, payload)
}

func (c *Client) solveTurnstileToken(ctx context.Context, payload map[string]string) (string, error) {
	data, err := c.solve(ctx, payload)
	if err != nil {
		return "", err
	}
	var d struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return "", err
	}
	return d.Token, nil
}

// Cloudflare5sResult holds the clearance cookie and the matching user-agent
// the target site expects on follow-up requests.
type Cloudflare5sResult struct {
	Cookies    map[string]string `json:"cookies"`
	Headers    map[string]string `json:"headers"`
	Attributes map[string]string `json:"attributes"`
	CFRT       string            `json:"cf_rt"`
}

// SolveCloudflare5s clears the Cloudflare 5-second challenge. Use a sticky
// session proxy so the returned cf_clearance cookie stays valid for the
// requests you replay it on.
func (c *Client) SolveCloudflare5s(ctx context.Context, pageURL, proxy string) (*Cloudflare5sResult, error) {
	payload := map[string]string{"task_type": "cloudflare5stask", "url": pageURL}
	if proxy != "" {
		payload["proxy"] = proxy
	}
	data, err := c.solve(ctx, payload)
	if err != nil {
		return nil, err
	}
	var res Cloudflare5sResult
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Balance holds account balance / plan status.
type Balance struct {
	Type    string  `json:"type"`
	Balance float64 `json:"balance"`
}

// GetBalance returns the account balance.
func (c *Client) GetBalance(ctx context.Context) (*Balance, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/balance", nil)
	if err != nil {
		return nil, err
	}
	data, err := c.do(req)
	if err != nil {
		return nil, err
	}
	var b Balance
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, err
	}
	return &b, nil
}
