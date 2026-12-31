package official

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func priceServer(t *testing.T, answer func(call int, symbols []string, w http.ResponseWriter) bool) (*Client, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
			return
		}
		calls++
		symbols := strings.Split(r.URL.Query().Get("symbols"), ",")
		if answer(calls, symbols, w) {
			return
		}
		var rows []string
		for _, s := range symbols {
			if s != "GONE" {
				rows = append(rows, fmt.Sprintf(`{"symbol":%q,"lastPrice":"1","currency":"USD"}`, strings.ToUpper(s)))
			}
		}
		_, _ = fmt.Fprintf(w, `{"result":[%s]}`, strings.Join(rows, ","))
	}))
	t.Cleanup(srv.Close)
	return New(Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"),
		WithBaseURL(srv.URL), WithHTTPClient(srv.Client())), &calls
}

func TestPricesBatchAlignsDuplicatesCaseAndMissing(t *testing.T) {
	c, calls := priceServer(t, func(int, []string, http.ResponseWriter) bool { return false })
	quotes, errs := c.PricesBatch(context.Background(), []string{"aapl", "GONE", "MSFT", "AAPL"})
	if *calls != 1 {
		t.Errorf("requests = %d, want 1", *calls)
	}
	for i, want := range []string{"AAPL", "", "MSFT", "AAPL"} {
		if quotes[i].Symbol != want || (errs[i] == nil) != (want != "") {
			t.Errorf("[%d] = %q, %v; want %q", i, quotes[i].Symbol, errs[i], want)
		}
	}
}

func TestPricesBatchIsolatesRejectedSymbol(t *testing.T) {
	c, _ := priceServer(t, func(_ int, symbols []string, w http.ResponseWriter) bool {
		for _, s := range symbols {
			if s == "BAD" {
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
		}
		return false
	})
	quotes, errs := c.PricesBatch(context.Background(), []string{"A", "B", "BAD", "C", "D"})
	for i, want := range []string{"A", "B", "", "C", "D"} {
		var rejected *APIError
		if want == "" {
			if !errors.As(errs[i], &rejected) {
				t.Errorf("[%d] err = %v, want the API's rejection", i, errs[i])
			}
		} else if errs[i] != nil || quotes[i].Symbol != want {
			t.Errorf("[%d] = %q, %v; want %q", i, quotes[i].Symbol, errs[i], want)
		}
	}
}

func TestPricesBatchRateLimit(t *testing.T) {
	symbols := make([]string, 401)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%d", i)
	}
	limit := func(retryAfter string, times int) func(int, []string, http.ResponseWriter) bool {
		return func(call int, _ []string, w http.ResponseWriter) bool {
			if call > times {
				return false
			}
			w.Header().Set("Retry-After", retryAfter)
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
	}

	c, calls := priceServer(t, limit("1", 1))
	_, errs := c.PricesBatch(context.Background(), symbols)
	if err := errors.Join(errs...); err != nil || *calls != 4 {
		t.Errorf("short limit: requests = %d, err = %v; want 3 chunks and one retry", *calls, err)
	}

	c, calls = priceServer(t, limit("60", 99))
	_, errs = c.PricesBatch(context.Background(), symbols)
	if *calls != 1 {
		t.Errorf("long limit: requests = %d, want no further chunks", *calls)
	}
	for i, err := range errs {
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("[%d] err = %v, want ErrRateLimited", i, err)
		}
	}
}

// MCP and `ops call prices` print Prices as is: values the endpoint does not
// carry must stay out of that JSON instead of becoming 0.
func TestPricesJSONHasOnlyWhatTheEndpointSent(t *testing.T) {
	c, _ := priceServer(t, func(int, []string, http.ResponseWriter) bool { return false })
	quotes, err := c.Prices(context.Background(), []string{"AAPL"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(quotes[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got["symbol"] != "AAPL" || got["last"] != 1.0 || got["currency"] != "USD" || got["fetched_at"] == nil {
		t.Errorf("prices JSON = %s, want symbol, currency, last, fetched_at", data)
	}
}
