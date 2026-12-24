# peakfo-go

A Go client for the [Peak](https://peak.fo/?utm_source=github&utm_medium=readme&utm_campaign=sdks&utm_content=peakfo-go) CAPTCHA-solving API: Cloudflare Turnstile and the Cloudflare 5-second challenge, one `POST /solve` call, billed only on success.

```go
import peak "github.com/CircuitSavage/peakfo-go"

client := peak.New(os.Getenv("PEAK_KEY"))
token, err := client.SolveTurnstileProxyless(ctx, "https://example.com/", sitekey)
```

The request shapes in this README were checked against `api.peak.fo` on 2026-10-03. The error replies were checked again on 2026-12-21.

## Install

```sh
go get github.com/CircuitSavage/peakfo-go
```

## Quickstart

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	peak "github.com/CircuitSavage/peakfo-go"
)

func main() {
	client := peak.New(os.Getenv("PEAK_KEY"))
	ctx := context.Background()

	token, err := client.SolveTurnstileProxyless(ctx, "https://example.com/", "0x4AAAAAAA...")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(token)
	// Inject `token` into the page's cf-turnstile-response field, or fire
	// the widget's data-callback with it, then submit the form.
}
```

Full runnable version in [`examples/solve.go`](examples/solve.go).

## Turnstile: with your own proxy vs. proxyless

Two ways to solve the same widget:

```go
// Routes through a proxy you supply (http://user:pass@host:port).
token, err := client.SolveTurnstile(ctx, pageURL, sitekey, proxy)

// Routes through Peak's own proxy pool, no proxy argument needed.
token, err := client.SolveTurnstileProxyless(ctx, pageURL, sitekey)
```

`SolveTurnstile` with an empty proxy fails: the API rejects `turnstiletask` requests that have no `proxy` field, and the call returns an error that matches `peak.ErrInvalidRequest`. If you have no proxy to pass, use `SolveTurnstileProxyless`. It sends `task_type: "TurnstileTaskProxyLess"` and Peak supplies the exit IP.

Proxyless works for sites that accept the token from any IP. If a site ties the token to the IP that solved it, solve through the proxy you submit from.

The client adds a trailing slash to a page URL that has none (`https://example.com` becomes `https://example.com/`). The API needed the slash when v1.0.0 shipped. On 2026-12-21 it accepted Turnstile URLs with or without one, and the client still adds it so existing callers send the same request as before. URLs with a query string or fragment are left alone.

## Cloudflare 5-second challenge

```go
res, err := client.SolveCloudflare5s(ctx, pageURL, proxy)
// res.Cookies["cf_clearance"], res.Headers["user-agent"]
```

Cloudflare checks that one IP carries the whole session, so use a sticky proxy and keep it for every request that uses the clearance. Send the returned `user-agent` on those requests too. To finish the challenge, apply the cookies, POST `res.Attributes` form-encoded to the target URL with the Referer set to `{pageURL}?__cf_chl_tk={res.CFRT}`, then reuse the session. The [API docs](https://peak.fo/docs?utm_source=github&utm_medium=readme&utm_campaign=sdks&utm_content=peakfo-go) walk through the steps, and the [cf_clearance explainer](https://blog.peak.fo/the-cf_clearance-cookie-explained-and-how-to-reuse-it/?utm_source=github&utm_medium=readme&utm_campaign=sdks&utm_content=peakfo-go) covers reusing the cookie.

## Balance

```go
bal, err := client.GetBalance(ctx)
// bal.Type, bal.Balance
```

## Errors

Test for the sentinel errors with `errors.Is`. For the details of a failed call, pull out the `*peak.APIError`.

```go
token, err := client.SolveTurnstileProxyless(ctx, pageURL, sitekey)
switch {
case err == nil:
	// use token
case errors.Is(err, peak.ErrTimeout):
	// Peak ran out of time on the solve; not billed, retry
case errors.Is(err, peak.ErrProxy):
	// Peak could not connect through your proxy; pass a different one
case errors.Is(err, peak.ErrInvalidRequest):
	// a missing field or unknown task type; a retry fails the same way
case errors.Is(err, peak.ErrUnauthorized):
	// bad or missing API key
case errors.Is(err, peak.ErrInsufficientBalance):
	// HTTP 402
case errors.Is(err, peak.ErrTaskDisabled):
	// that task type is switched off right now
default:
	var apiErr *peak.APIError
	if errors.As(err, &apiErr) {
		// any other success:false reply
		log.Printf("code=%q http=%d task=%s: %s", apiErr.Code, apiErr.Status, apiErr.TaskID, apiErr.Message)
	}
	// anything else is a network error or a reply that was not JSON
}
```

`APIError` fields:

| Field | Holds |
| --- | --- |
| `Message` | the API's error text |
| `Code` | the API's `error_code`, such as `timeout`, `proxy_error`, `missing_fields`, `invalid_task_type`, `invalid_api_key`, `task_disabled` or `unknown`; empty if the reply had none |
| `Status` | the HTTP status of the reply |
| `TaskID` | the id Peak gave the failed solve, if any; include it when you write to support |

You are charged only for solves that succeed. A failed or timed-out request costs nothing.

`peak.New` sets a 60 second HTTP timeout. Peak gives up on a solve after about 40 seconds, or about 50 through your own proxy, and answers with the `timeout` code, so keep your own timeout or context deadline above that.

## Troubleshooting

These are replies the live API gave on 2026-12-21 and 2026-12-24.

**`Missing required fields: sitekey, url, proxy` (`missing_fields`, HTTP 400).** `SolveTurnstile` was called with an empty proxy, or the sitekey or URL was empty. Use `SolveTurnstileProxyless` when you have no proxy.

**`Request timed out - try again or use a faster proxy` (`timeout`).** Peak could not finish inside its own limit (about 40 seconds, or about 50 through your own proxy). The call is not billed. Retry it, and if you pass your own proxy, test that the proxy can reach the target.

**`Proxy connection failed - verify proxy format (http://user:pass@ip:port) and availability` (`proxy_error`, HTTP 200).** Peak could not open a connection through the proxy you passed. The error matches `peak.ErrProxy`. In our tests the reply came in 0.1 seconds for a proxy host name that does not resolve. An address that drops every packet gave `proxy_error` after 4 to 22 seconds on three calls and a plain `timeout` after about 50 seconds on four others, so a run of timeouts on one proxy points the same way. Check the proxy with `curl -x` from your own machine, then retry with one that answers.

**`Solve failed - please try again` (`unknown`, HTTP 200).** The API gave this within half a second for a proxy string that was no URL at all (`notaproxy`). It matches none of the sentinels; read `Code` from the `*peak.APIError`. If you see it on every call, check the proxy string first: it has to look like `http://user:pass@ip:port`.

**`invalid API key` (`invalid_api_key`, HTTP 401).** The key is wrong or was deleted. Keys start with `pk_`.

**The token comes back but the site still rejects the form.** Submit the token within a few minutes, since Turnstile tokens expire and work once. If the site checks the IP, solve through the same proxy you submit from. The [cf-turnstile-response explainer](https://blog.peak.fo/the-cf-turnstile-response-token-explained/?utm_source=github&utm_medium=readme&utm_campaign=sdks&utm_content=peakfo-go) covers what the site checks.

## Pricing

Turnstile, with or without your own proxy, is $0.90 per 1,000 successful solves, dropping to $0.35 per 1,000 on the largest package. The Cloudflare 5-second challenge is $1.00 per 1,000. Failed solves are free. New accounts start with 1,000 free solves, no card required. Current numbers: [peak.fo/#pricing](https://peak.fo/?utm_source=github&utm_medium=readme&utm_campaign=sdks&utm_content=peakfo-go#pricing).

## Limits

`SolveTurnstile` and `SolveTurnstileProxyless` return a token for a Turnstile widget. `SolveCloudflare5s` handles the full-page "Just a moment..." challenge and returns clearance cookies. The client does not drive a browser: reading the sitekey from the page and submitting the form are your code. It does not solve reCAPTCHA or hCaptcha.

## Related

The [Python client](https://github.com/CircuitSavage/peakfo-python) (`pip install peakfo`) covers the same API. If you drive a browser or a scraping framework from Python or Node, these wrappers read the sitekey, call Peak and put the token into the page: [Playwright](https://github.com/CircuitSavage/playwright-turnstile), [Patchright](https://github.com/CircuitSavage/patchright-turnstile), [Puppeteer](https://github.com/CircuitSavage/puppeteer-extra-plugin-turnstile), [Selenium](https://github.com/CircuitSavage/selenium-turnstile), [nodriver](https://github.com/CircuitSavage/nodriver-turnstile), [pydoll](https://github.com/CircuitSavage/pydoll-turnstile), [DrissionPage](https://github.com/CircuitSavage/drissionpage-turnstile), [Botasaurus](https://github.com/CircuitSavage/botasaurus-turnstile), [Camoufox](https://github.com/CircuitSavage/camoufox-turnstile), [Scrapling](https://github.com/CircuitSavage/scrapling-turnstile), [Crawlee](https://github.com/CircuitSavage/crawlee-turnstile), [Scrapy](https://github.com/CircuitSavage/scrapy-turnstile), [curl_cffi](https://github.com/CircuitSavage/turnstile-curl), [cloudscraper](https://github.com/CircuitSavage/cloudscraper-turnstile).

## Changelog

**v1.2.0**
- New sentinel error `ErrProxy` for the API's `proxy_error` code.
- README: two more replies under Troubleshooting (`proxy_error` and `unknown`), and the 50-second limit measured on proxied solves.

**v1.1.0**
- `APIError` carries `Code`, `Status` and `TaskID` from the API reply.
- New sentinel errors `ErrTimeout`, `ErrTaskDisabled` and `ErrInvalidRequest`.
- A 401 or 402 reply with a JSON body now comes back as an `*APIError` that matches `ErrUnauthorized` or `ErrInsufficientBalance` under `errors.Is`. Code that compared with `==` should switch to `errors.Is`.
- README: the Limits section said the client could not pass the "Just a moment..." page, which `SolveCloudflare5s` does. Removed the claim that the API fails without a trailing slash. Added Troubleshooting and the steps that finish a 5-second challenge.

**v1.0.0** first release.

## License

MIT
