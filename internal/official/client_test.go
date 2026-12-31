package official

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestRevokedTokenRefreshesOnlyOnce(t *testing.T) {
	for _, stillRevoked := range []bool{false, true} {
		t.Run(fmt.Sprint(stillRevoked), func(t *testing.T) {
			tokens, calls := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					tokens++
					fmt.Fprintf(w, `{"access_token":"AT%d","expires_in":3600,"token_type":"Bearer"}`, tokens)
					return
				}
				calls++
				if r.Header.Get("Authorization") != fmt.Sprintf("Bearer AT%d", calls) {
					t.Errorf("stale authorization: %q", r.Header.Get("Authorization"))
				}
				if calls == 1 || stillRevoked {
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, `{"error":{"code":"token-revoked","message":"새로 발급된 토큰으로 대체되어 더 이상 유효하지 않은 토큰입니다.","requestId":"test"}}`)
					return
				}
				fmt.Fprint(w, `{"result":{"ok":true}}`)
			}))
			defer srv.Close()
			c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "token.json"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
			var result struct {
				OK bool `json:"ok"`
			}
			err := c.get(context.Background(), "/api/v1/ping", nil, &result)
			if stillRevoked {
				if !errors.Is(err, ErrAuth) {
					t.Fatalf("want ErrAuth, got %v", err)
				}
			} else if err != nil || !result.OK {
				t.Fatalf("refresh failed: %+v %v", result, err)
			}
			if calls != 2 || tokens != 2 {
				t.Fatalf("unbounded retry: requests=%d tokens=%d", calls, tokens)
			}
		})
	}
}

func TestGetUnwrapsEnvelopeAndRetriesOn401(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		case "/api/v1/ping":
			calls++
			if calls == 1 {
				w.WriteHeader(401)
				return
			} // 첫 호출 401 → 갱신 후 재시도
			if r.Header.Get("Authorization") != "Bearer AT" {
				t.Fatalf("auth %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"result":{"ok":true}}`))
		}
	}))
	defer srv.Close()
	c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.get(context.Background(), "/api/v1/ping", nil, &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK {
		t.Fatal("envelope not unwrapped")
	}
	if calls != 2 {
		t.Fatalf("expected retry, calls=%d", calls)
	}
}

func TestPostSendsJSONAndUnwrapsEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		case "/api/v1/echo":
			if ct := r.Header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			if r.Header.Get("Authorization") != "Bearer AT" {
				t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"result":{"val":42}}`))
		}
	}))
	defer srv.Close()
	c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	var out struct {
		Val int `json:"val"`
	}
	if err := c.post(context.Background(), "/api/v1/echo", map[string]string{"x": "y"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Val != 42 {
		t.Fatalf("expected val=42, got %d", out.Val)
	}
}

func TestClientBaseURL(t *testing.T) {
	c := New(Credentials{APIKey: "k", SecretKey: "s"}, "/tmp/cache.json", WithBaseURL("https://example.com"))
	if got := c.BaseURL(); got != "https://example.com" {
		t.Fatalf("BaseURL() = %q, want https://example.com", got)
	}
}

func TestClientDefaultBaseURL(t *testing.T) {
	c := New(Credentials{APIKey: "k", SecretKey: "s"}, "/tmp/cache.json")
	if got := c.BaseURL(); got != "https://openapi.tossinvest.com" {
		t.Fatalf("BaseURL() = %q, want https://openapi.tossinvest.com", got)
	}
}

// TestEnsureAccountSeqLazyResolutionAndCaching verifies that a Client with no
// WithAccountSeq resolves its accountSeq by calling /api/v1/accounts exactly
// once, even when account-scoped endpoints are called multiple times.
func TestEnsureAccountSeqLazyResolutionAndCaching(t *testing.T) {
	accountsCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		case "/api/v1/accounts":
			accountsCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"accountNo":"111-11","accountSeq":42,"accountType":"BROKERAGE"}]}`))
		case "/api/v1/echo-account":
			acct := r.Header.Get("X-Tossinvest-Account")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":{"acct":"` + acct + `"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// No WithAccountSeq — lazy resolution expected.
	c := New(
		Credentials{APIKey: "k", SecretKey: "s"},
		filepath.Join(t.TempDir(), "t.json"),
		WithBaseURL(srv.URL),
		WithHTTPClient(srv.Client()),
	)

	ctx := context.Background()
	var out1, out2 struct {
		Acct string `json:"acct"`
	}

	// First account-scoped call — should trigger /api/v1/accounts once.
	if err := c.getAcct(ctx, "/api/v1/echo-account", nil, &out1); err != nil {
		t.Fatal(err)
	}
	if out1.Acct != "42" {
		t.Fatalf("first call: X-Tossinvest-Account want %q, got %q", "42", out1.Acct)
	}

	// Second account-scoped call — must use cached seq, no additional /accounts fetch.
	if err := c.getAcct(ctx, "/api/v1/echo-account", nil, &out2); err != nil {
		t.Fatal(err)
	}
	if out2.Acct != "42" {
		t.Fatalf("second call: X-Tossinvest-Account want %q, got %q", "42", out2.Acct)
	}

	if accountsCalls != 1 {
		t.Fatalf("/api/v1/accounts must be called exactly once (caching), got %d", accountsCalls)
	}
}

func TestGetNon2xxReturnsClassifiedError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		case "/api/v1/fail":
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`server gone`))
		}
	}))
	defer srv.Close()
	c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	err := c.get(context.Background(), "/api/v1/fail", nil, nil)
	if err == nil {
		t.Fatal("expected error for 500")
	}
	if !ShouldFallback(err) {
		t.Fatalf("expected ShouldFallback=true for server error, got false; err=%v", err)
	}
}

// TestDeleteAcctRetriesOn401 locks the DELETE leg of the shared send() flow.
// Before send() existed each verb hand-rolled its own token/401-retry loop and
// only the GET one was covered, so a divergence in the DELETE loop would have
// gone unnoticed. It also asserts the account header still rides along, since
// that is the part deleteAcct adds on top of send().
func TestDeleteAcctRetriesOn401(t *testing.T) {
	var calls int
	var gotAccount string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		case "/api/v1/accounts":
			_, _ = w.Write([]byte(`{"result":{"accounts":[{"accountNo":"1","accountSeq":7}]}}`))
		case "/api/v1/orders/abc":
			if r.Method != http.MethodDelete {
				t.Errorf("method = %q, want DELETE", r.Method)
			}
			calls++
			if calls == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			gotAccount = r.Header.Get("X-Tossinvest-Account")
			if r.Header.Get("Authorization") != "Bearer AT" {
				t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"result":{"cancelled":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"),
		WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithAccountSeq(7))

	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	if err := c.deleteAcct(context.Background(), "/api/v1/orders/abc", &out); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected one retry after 401, calls=%d", calls)
	}
	if !out.Cancelled {
		t.Fatal("envelope not unwrapped")
	}
	if gotAccount != "7" {
		t.Fatalf("X-Tossinvest-Account = %q, want 7", gotAccount)
	}
}

// Each CLI run builds a new Client, so back-to-back commands repeat the account
// lookup and hit the ACCOUNT limit (1 request/second).
func TestAccountLookupWaitsOutRateLimit(t *testing.T) {
	const orders = "/api/v1/orders"
	for _, tc := range []struct {
		name       string
		retryAfter string
		rejections int // 429s the account lookup returns before succeeding
		wantLookup int
		wantErr    bool
	}{
		{"retries once after Retry-After", "1", 1, 2, false},
		{"gives up when still limited", "1", 2, 2, true},
		{"no Retry-After", "", 1, 1, true},
		{"long Retry-After", "60", 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookups, orderCalls := 0, 0
			var rejectedAt time.Time
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth2/token":
					fmt.Fprint(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
				case "/api/v1/accounts":
					lookups++
					if lookups <= tc.rejections {
						rejectedAt = time.Now()
						if tc.retryAfter != "" {
							w.Header().Set("Retry-After", tc.retryAfter)
						}
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					if waited := time.Since(rejectedAt); waited < 900*time.Millisecond {
						t.Errorf("retried after %s, want Retry-After respected", waited)
					}
					fmt.Fprint(w, `{"result":[{"accountNo":"000-00","accountSeq":1,"accountType":"BROKERAGE"}]}`)
				case orders:
					orderCalls++
					fmt.Fprint(w, `{"result":{}}`)
				}
			}))
			defer srv.Close()
			c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))

			err := c.postAcct(context.Background(), orders, struct{}{}, nil)
			if tc.wantErr != errors.Is(err, ErrRateLimited) || (!tc.wantErr && err != nil) {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if lookups != tc.wantLookup {
				t.Errorf("account lookups = %d, want %d", lookups, tc.wantLookup)
			}
			if want := map[bool]int{false: 1, true: 0}[tc.wantErr]; orderCalls != want {
				t.Errorf("order calls = %d, want %d", orderCalls, want)
			}
		})
	}
}

// Only the account lookup is retried. A rate-limited order must never be resent.
func TestRateLimitedOrderIsNotRetried(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			fmt.Fprint(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
			return
		}
		calls++
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"), WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithAccountSeq(1))
	if err := c.postAcct(context.Background(), "/api/v1/orders", struct{}{}, nil); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if calls != 1 {
		t.Fatalf("order sent %d times, want 1", calls)
	}
}

// Two CLI runs in a row: separate Clients sharing only the on-disk token.
func TestBackToBackClientsSurviveAccountRateLimit(t *testing.T) {
	var lastLookup time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
		case "/api/v1/accounts":
			if time.Since(lastLookup) < time.Second {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			lastLookup = time.Now()
			fmt.Fprint(w, `{"result":[{"accountNo":"000-00","accountSeq":1,"accountType":"BROKERAGE"}]}`)
		default:
			fmt.Fprint(w, `{"result":{}}`)
		}
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "t.json")
	for run := 1; run <= 2; run++ {
		c := New(Credentials{APIKey: "k", SecretKey: "s"}, tokenFile, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
		if err := c.getAcctFresh(context.Background(), "/api/v1/orders", nil, nil); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
	}
}
