package official

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

const defaultBaseURL = "https://openapi.tossinvest.com"
const defaultTimeout = 15 * time.Second

// maxAccountLookupWait caps how long the account lookup waits out a 429. The
// ACCOUNT limit is 1 request/second, so a longer Retry-After is not that limit.
const maxAccountLookupWait = 3 * time.Second

// Client is the official Toss Open API client.
// It manages OAuth2 token acquisition/refresh and provides authed HTTP helpers.
type Client struct {
	base       string
	hc         *http.Client
	tm         *tokenManager
	mu         sync.Mutex // guards accountSeq lazy resolution
	accountSeq int        // used for X-Tossinvest-Account header (0 = unset, resolved lazily)
	pinned     bool       // accountSeq came from the user (WithAccountSeq), so it is never looked up
	firstSeq   int        // first sequence this process used; orders refuse any other (see orderAccountSeq)
	streamURL  string     // websocket endpoint override (tests); empty = defaultStreamURL
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL overrides the default API base URL (used in tests with httptest).
func WithBaseURL(u string) Option {
	return func(c *Client) {
		c.base = strings.TrimRight(u, "/")
	}
}

// WithHTTPClient overrides the HTTP client (used in tests to share httptest transport).
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		c.hc = hc
	}
}

// WithAccountSeq sets the default account sequence number sent as the
// X-Tossinvest-Account header on account-scoped endpoints (BuyingPower, Holdings).
func WithAccountSeq(seq int) Option {
	return func(c *Client) {
		c.accountSeq = seq
		c.pinned = seq != 0
	}
}

// New constructs a Client. cacheFile is the path for the on-disk token cache.
// Options are applied after defaults, so WithBaseURL/WithHTTPClient override them.
func New(creds Credentials, cacheFile string, opts ...Option) *Client {
	c := &Client{
		base: defaultBaseURL,
		hc:   &http.Client{Timeout: defaultTimeout},
	}
	for _, o := range opts {
		o(c)
	}
	// tokenManager shares the same http.Client so httptest servers handle both
	// /oauth2/token and data paths without TLS cert mismatches.
	c.tm = newTokenManager(creds, c.base, cacheFile, c.hc)
	return c
}

// BaseURL returns the base URL this client targets.
func (c *Client) BaseURL() string {
	return c.base
}

// apiEnvelope is the common response wrapper: {"result": <payload>}.
type apiEnvelope struct {
	Result json.RawMessage `json:"result"`
}

// doRequest executes req, returning (statusCode, body, error). A 429 is
// returned as a *rateLimitError so callers can see Retry-After.
func (c *Client) doRequest(req *http.Request) (int, []byte, error) {
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrTransport, err)
	}
	defer resp.Body.Close()
	body, err := readBodyCapped(resp.Body, maxJSONBodyBytes)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("%w: reading body: %w", ErrTransport, err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return resp.StatusCode, nil, &rateLimitError{retryAfter: time.Duration(secs) * time.Second}
	}
	return resp.StatusCode, body, nil
}

// unwrapAndDecode extracts `result` from the response envelope and unmarshals
// it into out. If out is nil the body is discarded. Responses are expected to
// have the shape {"result": <payload>}; if the `result` key is absent and out
// is non-nil an error is returned.
func unwrapAndDecode(body []byte, out any) error {
	if out == nil {
		return nil
	}
	var env apiEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("%w: decoding envelope: %s", ErrServer, err)
	}
	if env.Result == nil {
		return fmt.Errorf("%w: response has no 'result' key", ErrServer)
	}
	if err := json.Unmarshal(env.Result, out); err != nil {
		return fmt.Errorf("%w: decoding result payload: %s", ErrServer, err)
	}
	return nil
}

// get performs an authenticated GET request to path (relative to BaseURL).
// Query parameters q may be nil. On 401 the token is refreshed and the request
// is retried once. On non-2xx classifyStatus is returned. On 2xx the `result`
// envelope is unwrapped into out (out may be nil).
func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.getWithHeaders(ctx, path, q, nil, out)
}

// ensureAccountSeq returns the account sequence number, resolving it lazily
// when no seq was provided via WithAccountSeq. The first call (accountSeq==0)
// fetches /api/v1/accounts: a single account is used as-is, but two or more
// are refused — silently picking accounts[0] could send reads and orders to a
// different account than the WTS primary, so the user must set
// openapi.account_seq explicitly. The resolved value is cached; the mu field
// serialises concurrent first-call resolution so /accounts is called at most
// once. Callers that set WithAccountSeq at construction time skip the fetch
// entirely. It never reads the disk cache. Order writes need more than this,
// since a long-running process keeps the resolved value: see orderAccountSeq.
func (c *Client) ensureAccountSeq(ctx context.Context) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resolveAccountSeqLocked(ctx)
}

// resolveAccountSeqLocked is ensureAccountSeq's body; c.mu must be held.
func (c *Client) resolveAccountSeqLocked(ctx context.Context) (int, error) {
	if c.accountSeq != 0 {
		return c.accountSeq, nil
	}
	seq, err := c.lookUpSoleAccount(ctx)
	if err != nil {
		return 0, fmt.Errorf("lazy account-seq resolution: %w", err)
	}
	c.accountSeq = seq
	c.noteFirstSeqLocked(seq)
	return seq, nil
}

// lookUpSoleAccount asks the server for the one account this key can use.
func (c *Client) lookUpSoleAccount(ctx context.Context) (int, error) {
	accts, err := c.accountsWaitingOutRateLimit(ctx)
	if err != nil {
		return 0, err
	}
	if len(accts) == 0 {
		return 0, errors.New("no accounts found")
	}
	if len(accts) > 1 {
		ids := make([]string, 0, len(accts))
		for _, a := range accts {
			ids = append(ids, a.ID)
		}
		return 0, fmt.Errorf("%w: %d accounts found (%s) — refusing to guess; set openapi.account_seq explicitly", ErrAccountAmbiguous, len(accts), strings.Join(ids, ", "))
	}
	seq, err := strconv.Atoi(accts[0].ID)
	if err != nil {
		return 0, fmt.Errorf("parsing account ID %q: %w", accts[0].ID, err)
	}
	return seq, nil
}

// noteFirstSeqLocked records the account this process started with. It never
// changes afterwards. c.mu must be held.
func (c *Client) noteFirstSeqLocked(seq int) {
	if c.firstSeq == 0 {
		c.firstSeq = seq
	}
}

// orderAccountSeq returns the account an order write goes to. A process such
// as `tossctl mcp` runs for days, so the value it resolved earlier is not
// trusted: the account is looked up again for every write, and the write is
// refused when the lookup fails, when several accounts exist, or when the
// account is not the one this process started with. That last refusal lasts
// until restart, because the user may have previewed against the old account.
//
// A sequence set by the user (openapi.account_seq) is explicit and used as is.
func (c *Client) orderAccountSeq(ctx context.Context) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pinned {
		return c.accountSeq, nil
	}
	seq, err := c.lookUpSoleAccount(ctx)
	if err != nil {
		return 0, trading.NotSent(fmt.Errorf("the request was not sent: could not confirm the account: %w", err))
	}
	c.noteFirstSeqLocked(seq)
	if seq != c.firstSeq {
		return 0, trading.NotSent(fmt.Errorf("the request was not sent: %w (was %d, now %d); restart the running tossctl process, check the account and preview the order again", ErrAccountChanged, c.firstSeq, seq))
	}
	c.accountSeq = seq
	return seq, nil
}

// accountsWaitingOutRateLimit is Accounts with one retry after a short 429.
// Every order command repeats this lookup (reads can use the disk cache), so
// back-to-back commands exceed the 1 request/second ACCOUNT limit. Only this read is
// retried; the account-scoped request that follows is sent once as before.
func (c *Client) accountsWaitingOutRateLimit(ctx context.Context) ([]domain.Account, error) {
	accts, err := c.Accounts(ctx)
	var limited *rateLimitError
	if !errors.As(err, &limited) || limited.retryAfter <= 0 || limited.retryAfter > maxAccountLookupWait {
		return accts, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(limited.retryAfter):
	}
	return c.Accounts(ctx)
}

// ResolveAccountSeq reports the X-Tossinvest-Account sequence this client
// sends on reads: the configured value, or the single account (possibly from
// the disk cache). It is for display only; orders resolve their own. It
// exists so surfaces (e.g. `openapi status`) can show which account is in
// use without duplicating the resolution logic.
func (c *Client) ResolveAccountSeq(ctx context.Context) (int, error) {
	seq, _, err := c.readAccountSeq(ctx)
	return seq, err
}

// postAcct is an order write: like post, but it confirms the account first and
// injects it as the X-Tossinvest-Account header.
func (c *Client) postAcct(ctx context.Context, path string, body any, out any) error {
	seq, err := c.orderAccountSeq(ctx)
	if err != nil {
		return err
	}
	return c.postWithHeaders(ctx, path, body, accountHeader(seq), out)
}

func accountHeader(seq int) map[string]string {
	return map[string]string{"X-Tossinvest-Account": strconv.Itoa(seq)}
}

// deleteAcct performs an authenticated DELETE with the account header, mirroring
// send runs the authenticated-request flow every verb shares: acquire a token,
// build the request, retry ONCE with a refreshed token on 401, classify non-2xx,
// and unwrap the `result` envelope into out (out may be nil).
//
// Callers supply makeReq because that is the only part that differs between
// verbs — method, body, query, and per-request headers. Keeping the retry here
// means the auth policy is decided in one place; it used to be hand-repeated in
// getWithHeaders, postWithHeaders and deleteAcct, where it could silently drift.
//
// makeReq must be callable twice: the retry rebuilds the request so the new
// token is applied (and so a consumed body reader is not reused).
func (c *Client) send(ctx context.Context, makeReq func(tok string) (*http.Request, error), out any) error {
	tok, err := c.tm.token(ctx)
	if err != nil {
		return trading.NotSent(err)
	}
	req, err := makeReq(tok)
	if err != nil {
		return trading.NotSent(err)
	}
	code, body, err := c.doRequest(req)
	if err != nil {
		return err
	}
	if code == http.StatusUnauthorized {
		// Force-refresh the token and retry once. Until the second request goes
		// out nothing has taken effect: the first was refused for its token.
		tok, err = c.tm.refresh(ctx, tok)
		if err != nil {
			return trading.NotSent(err)
		}
		req, err = makeReq(tok)
		if err != nil {
			return trading.NotSent(err)
		}
		code, body, err = c.doRequest(req)
		if err != nil {
			return err
		}
	}
	if code < 200 || code >= 300 {
		return classifyStatus(code, body)
	}
	return unwrapAndDecode(body, out)
}

// getWithHeaders' token/401-retry/unwrap flow.
func (c *Client) deleteAcct(ctx context.Context, path string, out any) error {
	seq, err := c.orderAccountSeq(ctx)
	if err != nil {
		return err
	}
	rawURL := c.base + path
	makeReq := func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, rawURL, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrTransport, err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Tossinvest-Account", strconv.Itoa(seq))
		return req, nil
	}
	return c.send(ctx, makeReq, out)
}

// getWithHeaders performs an authenticated GET request to path (relative to
// BaseURL), injecting any extraHeaders on top of the Authorization header.
// Query parameters q may be nil. On 401 the token is refreshed and the request
// is retried once. On non-2xx classifyStatus is returned. On 2xx the `result`
// envelope is unwrapped into out (out may be nil).
func (c *Client) getWithHeaders(ctx context.Context, path string, q url.Values, extraHeaders map[string]string, out any) error {
	rawURL := c.base + path
	if len(q) > 0 {
		rawURL += "?" + q.Encode()
	}

	makeReq := func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrTransport, err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		return req, nil
	}

	return c.send(ctx, makeReq, out)
}

// post performs an authenticated POST request to path (relative to BaseURL).
// body is JSON-encoded and sent with Content-Type: application/json. On 401
// the token is refreshed and the request is retried once. On non-2xx
// classifyStatus is returned. On 2xx the `result` envelope is unwrapped into
// out (out may be nil).
func (c *Client) post(ctx context.Context, path string, body any, out any) error {
	return c.postWithHeaders(ctx, path, body, nil, out)
}

// postWithHeaders is like post but also injects extraHeaders (e.g.
// X-Tossinvest-Account) on top of the Authorization header. extraHeaders may
// be nil. On 401 the token is refreshed and the request is retried once. On
// non-2xx classifyStatus is returned. On 2xx the `result` envelope is
// unwrapped into out (out may be nil).
func (c *Client) postWithHeaders(ctx context.Context, path string, body any, extraHeaders map[string]string, out any) error {
	rawURL := c.base + path

	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%w: marshalling request body: %w", ErrTransport, err)
	}

	makeReq := func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(encoded))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrTransport, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		return req, nil
	}

	return c.send(ctx, makeReq, out)
}
