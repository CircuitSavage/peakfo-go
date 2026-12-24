package peak

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// stub returns a client pointed at a test server that answers every
// request with the given status and body, and records the last payload.
func stub(t *testing.T, status int, body string) (*Client, *map[string]string) {
	t.Helper()
	last := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		last = map[string]string{}
		_ = json.Unmarshal(raw, &last)
		last["_key"] = r.Header.Get("X-API-Key")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	c := New("pk_test")
	c.BaseURL = srv.URL
	return c, &last
}

// Reply bodies and statuses below were copied from api.peak.fo on 2026-12-21;
// the proxy_error and unknown replies on 2026-12-24.
func TestErrorReplies(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		is     error
		code   string
		taskID string
	}{
		{"bad key", 401, `{"success":false,"error":"invalid API key","error_code":"invalid_api_key"}`, ErrUnauthorized, "invalid_api_key", ""},
		{"missing fields", 400, `{"success":false,"error":"Missing required fields: sitekey, url, proxy","error_code":"missing_fields"}`, ErrInvalidRequest, "missing_fields", ""},
		{"bad task", 400, `{"success":false,"error":"Invalid task_type: nosuchtask. Must be 'turnstiletask', 'turnstiletaskproxyless', or 'cloudflare5stask'","error_code":"invalid_task_type"}`, ErrInvalidRequest, "invalid_task_type", ""},
		{"disabled", 503, `{"success":false,"error":"AWS WAF solving is currently disabled","error_code":"task_disabled"}`, ErrTaskDisabled, "task_disabled", ""},
		{"timeout", 200, `{"success":false,"error":"Request timed out - try again or use a faster proxy","error_code":"timeout","task_id":"03ecced5-fc7d-484b-ba9f-1cab2a2dd682"}`, ErrTimeout, "timeout", "03ecced5-fc7d-484b-ba9f-1cab2a2dd682"},
		{"proxy", 200, `{"success":false,"error":"Proxy connection failed - verify proxy format (http://user:pass@ip:port) and availability","error_code":"proxy_error","task_id":"57ae8ca3-cfb1-406d-b8c7-b651c2aa22b8"}`, ErrProxy, "proxy_error", "57ae8ca3-cfb1-406d-b8c7-b651c2aa22b8"},
		{"unknown", 200, `{"success":false,"error":"Solve failed - please try again","error_code":"unknown","task_id":"c1a6e6a6-a8c0-4db3-b3a3-054693ddb2cb"}`, nil, "unknown", "c1a6e6a6-a8c0-4db3-b3a3-054693ddb2cb"},
	}
	all := []error{ErrUnauthorized, ErrInsufficientBalance, ErrTimeout, ErrProxy, ErrTaskDisabled, ErrInvalidRequest}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := stub(t, tc.status, tc.body)
			_, err := c.SolveTurnstileProxyless(context.Background(), "https://example.com/", "0x4AAA")
			for _, s := range all {
				if got, want := errors.Is(err, s), s == tc.is; got != want {
					t.Errorf("errors.Is(err, %v) = %v, want %v", s, got, want)
				}
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("want *APIError, got %T %v", err, err)
			}
			if apiErr.Code != tc.code || apiErr.Status != tc.status || apiErr.TaskID != tc.taskID {
				t.Errorf("got code=%q status=%d task=%q", apiErr.Code, apiErr.Status, apiErr.TaskID)
			}
		})
	}
}

func TestStatusOnlyErrors(t *testing.T) {
	c, _ := stub(t, 402, `{"success":false,"error":"insufficient balance"}`)
	_, err := c.GetBalance(context.Background())
	if !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("402 with JSON: got %v", err)
	}
	c, _ = stub(t, 402, `<html>`)
	if _, err = c.GetBalance(context.Background()); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("402 without JSON: got %v", err)
	}
	c, _ = stub(t, 401, ``)
	if _, err = c.GetBalance(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("401 without JSON: got %v", err)
	}
	c, _ = stub(t, 502, `<html>bad gateway</html>`)
	_, err = c.GetBalance(context.Background())
	var apiErr *APIError
	if err == nil || errors.As(err, &apiErr) {
		t.Fatalf("502 without JSON: got %v", err)
	}
	c, _ = stub(t, 200, `{"success":false,"error":"Turnstile challenge was flagged"}`)
	_, err = c.SolveTurnstileProxyless(context.Background(), "https://example.com/", "0x4AAA")
	if !errors.As(err, &apiErr) || apiErr.Code != "" || errors.Is(err, ErrTimeout) {
		t.Fatalf("no-code failure: got %v", err)
	}
}

func TestSuccessAndPayloads(t *testing.T) {
	c, last := stub(t, 200, `{"success":true,"data":{"token":"tok"}}`)
	ctx := context.Background()
	tok, err := c.SolveTurnstileProxyless(ctx, "https://example.com/login", "0x4AAA")
	if err != nil || tok != "tok" {
		t.Fatalf("got %q %v", tok, err)
	}
	if (*last)["task_type"] != "TurnstileTaskProxyLess" || (*last)["url"] != "https://example.com/login/" || (*last)["_key"] != "pk_test" {
		t.Errorf("proxyless payload: %v", *last)
	}
	if _, ok := (*last)["proxy"]; ok {
		t.Errorf("proxyless sent a proxy: %v", *last)
	}
	if _, err = c.SolveTurnstile(ctx, "https://example.com/", "0x4AAA", "http://u:p@1.2.3.4:80"); err != nil {
		t.Fatal(err)
	}
	if (*last)["task_type"] != "turnstiletask" || (*last)["proxy"] != "http://u:p@1.2.3.4:80" {
		t.Errorf("proxied payload: %v", *last)
	}
	c, _ = stub(t, 200, `{"success":true,"data":{"type":"pay_per_solve","balance":7941.6095}}`)
	b, err := c.GetBalance(ctx)
	if err != nil || b.Type != "pay_per_solve" || b.Balance != 7941.6095 {
		t.Fatalf("balance: %+v %v", b, err)
	}
}

func TestNormalizeURL(t *testing.T) {
	cases := map[string]string{
		"https://example.com":       "https://example.com/",
		"https://example.com/":      "https://example.com/",
		"https://example.com/login": "https://example.com/login/",
		"https://example.com?a=1":   "https://example.com?a=1",
		"https://example.com/#top":  "https://example.com/#top",
	}
	for in, want := range cases {
		if got := normalizeURL(in); got != want {
			t.Errorf("normalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// Live tests run only when PEAK_KEY is set. They hit the real API, so
// they are opt-in and not part of the default `go test` run.
func TestBalanceLive(t *testing.T) {
	key := os.Getenv("PEAK_KEY")
	if key == "" {
		t.Skip("set PEAK_KEY to run the live balance test")
	}
	b, err := New(key).GetBalance(context.Background())
	if err != nil {
		t.Fatalf("GetBalance: %v", err)
	}
	if b.Type == "" {
		t.Fatalf("empty balance type")
	}
	t.Logf("balance: type=%s balance=%v", b.Type, b.Balance)
}

func TestAuthErrorLive(t *testing.T) {
	if os.Getenv("PEAK_KEY") == "" {
		t.Skip("set PEAK_KEY (for network) to run the auth-error test")
	}
	_, err := New("pk_bad").GetBalance(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
}

func TestErrorsLive(t *testing.T) {
	key := os.Getenv("PEAK_KEY")
	if key == "" {
		t.Skip("set PEAK_KEY to run the live error tests")
	}
	ctx := context.Background()
	c := New(key)
	_, err := c.SolveTurnstile(ctx, "https://example.com/", "0x4AAAAAAAxxxxxxxx", "")
	var apiErr *APIError
	if !errors.Is(err, ErrInvalidRequest) || !errors.As(err, &apiErr) || apiErr.Status != 400 {
		t.Fatalf("proxied task with no proxy: got %v", err)
	}
	t.Logf("no proxy: %v (code %s, HTTP %d)", err, apiErr.Code, apiErr.Status)
	_, err = New("pk_bad").SolveTurnstileProxyless(ctx, "https://example.com/", "0x4AAAAAAAxxxxxxxx")
	if !errors.Is(err, ErrUnauthorized) || !errors.As(err, &apiErr) || apiErr.Code != "invalid_api_key" {
		t.Fatalf("bad key: got %v", err)
	}
	if _, err = c.SolveCloudflare5s(ctx, "https://example.com/", ""); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("5s with no proxy: got %v", err)
	}
	// a proxy host that does not resolve; the API answered proxy_error in 0.1s on 2026-12-24
	_, err = c.SolveTurnstile(ctx, "https://example.com/", "0x4AAAAAAAxxxxxxxx", "http://user:pass@no-such-host.invalid:8080")
	if !errors.Is(err, ErrProxy) || !errors.As(err, &apiErr) || apiErr.TaskID == "" {
		t.Fatalf("unresolvable proxy: got %v", err)
	}
	t.Logf("bad proxy: %v (code %s, HTTP %d, task %s)", err, apiErr.Code, apiErr.Status, apiErr.TaskID)
}
