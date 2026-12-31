package hybrid

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

// strictOfficial answers only for the symbols the official API knows, like the
// real one, and records every data request it got.
func strictOfficial(t *testing.T, requests *[]string) *official.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
			return
		}
		if r.URL.Path == "/api/v1/accounts" {
			_, _ = w.Write([]byte(`{"result":[{"accountNo":"000","accountSeq":1,"accountType":"BROKERAGE"}]}`))
			return
		}
		*requests = append(*requests, r.URL.String())
		q := r.URL.Query()
		symbol := q.Get("symbol") + q.Get("symbols")
		if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/stocks/"); ok {
			symbol, _, _ = strings.Cut(rest, "/")
		}
		if symbol != "005930" && symbol != "0101N0" {
			http.Error(w, `{"error":{"code":"stock-not-found"}}`, http.StatusNotFound)
			return
		}
		if r.URL.Path == "/api/v1/prices" || r.URL.Path == "/api/v1/stocks" {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{map[string]any{"symbol": symbol, "lastPrice": "1000", "currency": "KRW"}}})
			return
		}
		if r.URL.Path == "/api/v1/trades" || r.URL.Path == "/api/v1/commissions" || strings.HasSuffix(r.URL.Path, "/warnings") {
			_, _ = w.Write([]byte(`{"result":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"result":{}}`))
	}))
	t.Cleanup(srv.Close)
	return official.New(official.Credentials{APIKey: "k", SecretKey: "s"},
		filepath.Join(t.TempDir(), "token.json"), official.WithBaseURL(srv.URL), official.WithHTTPClient(srv.Client()))
}

func wtsRecording(t *testing.T, requests *[]string) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests = append(*requests, r.URL.String())
		http.Error(w, `{}`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return client.New(client.Config{HTTPClient: srv.Client(), APIBaseURL: srv.URL, InfoBaseURL: srv.URL, CertBaseURL: srv.URL,
		Session: &session.Session{Cookies: map[string]string{"SESSION": "x"}}})
}

// symbolReads is every hybrid read that takes one stock and can use the official API.
var symbolReads = map[string]func(context.Context, *Client, string) error{
	"GetOrderBook": func(ctx context.Context, c *Client, s string) error { _, err := c.GetOrderBook(ctx, s); return err },
	"GetTrades":    func(ctx context.Context, c *Client, s string) error { _, err := c.GetTrades(ctx, s, 1); return err },
	"GetChart": func(ctx context.Context, c *Client, s string) error {
		_, err := c.GetChart(ctx, s, "1d", 1)
		return err
	},
	"GetPriceLimits": func(ctx context.Context, c *Client, s string) error {
		_, err := c.GetPriceLimits(ctx, s)
		return err
	},
	"GetStockWarnings": func(ctx context.Context, c *Client, s string) error {
		_, err := c.GetStockWarnings(ctx, s)
		return err
	},
	"GetCommission": func(ctx context.Context, c *Client, s string) error {
		_, err := c.GetCommission(ctx, s)
		return err
	},
	"GetSellableQuantity": func(ctx context.Context, c *Client, s string) error {
		_, err := c.GetSellableQuantity(ctx, s)
		return err
	},
	"GetTradingFlows": func(ctx context.Context, c *Client, s string) error {
		_, err := c.GetTradingFlows(ctx, s, 1)
		return err
	},
}

// search_stocks and the watchlist hand out Toss product codes. The official API
// knows a Korean stock only by its bare code.
func TestSymbolReadsSendTheOfficialSpellingOfAProductCode(t *testing.T) {
	reads := map[string]func(context.Context, *Client, string) error{
		"Stocks": func(ctx context.Context, c *Client, s string) error { _, err := c.Stocks(ctx, []string{s}); return err },
		"Supply": func(ctx context.Context, c *Client, s string) error {
			_, err := c.Supply(ctx, s, domain.SupplyShort, 1, "")
			return err
		},
	}
	for name, read := range symbolReads {
		reads[name] = read
	}
	for name, read := range reads {
		for _, code := range []string{"A005930", " a005930", "A0101N0", "005930"} {
			var off, wts []string
			c := New(wtsRecording(t, &wts), strictOfficial(t, &off), Policy{Prefer: "auto", Fallback: true}, io.Discard)
			if err := read(context.Background(), c, code); err != nil {
				t.Errorf("%s(%q): %v (official %v, web %v)", name, code, err, off, wts)
			}
			if len(off) != 1 || len(wts) != 0 {
				t.Errorf("%s(%q): official %v, web %v; want one official request", name, code, off, wts)
			}
		}
	}
}

// Other product codes name a stock the official API cannot look up. The web
// session can, so they must not die on an official 404.
func TestSymbolReadsLeaveOtherProductCodesToTheWeb(t *testing.T) {
	for name, read := range symbolReads {
		for _, code := range []string{"US20220809012", "NAS20200101036", "US.AAPL", "OPT_AAPL260805C00230000_20260722", "삼성전자"} {
			var off, wts []string
			c := New(wtsRecording(t, &wts), strictOfficial(t, &off), Policy{Prefer: "auto", Fallback: true}, io.Discard)
			err := read(context.Background(), c, code)
			if err != nil && strings.Contains(err.Error(), "국내(KRX) 종목만") {
				continue // the web client's own answer for these two reads
			}
			if len(off) != 0 || len(wts) == 0 {
				t.Errorf("%s(%q): official %v, web %v; want web only", name, code, off, wts)
			}
		}
	}
}

func TestPinnedWebKeepsTheCallersSpelling(t *testing.T) {
	var off, wts []string
	c := New(wtsRecording(t, &wts), strictOfficial(t, &off), Policy{Prefer: "wts"}, io.Discard)
	_, _ = c.GetOrderBook(context.Background(), "A005930")
	if len(off) != 0 || len(wts) == 0 || !strings.Contains(strings.Join(wts, " "), "A005930") {
		t.Errorf("official %v, web %v", off, wts)
	}
}

func TestQuotesTranslateProductCodes(t *testing.T) {
	var off, wts []string
	c := New(wtsRecording(t, &wts), strictOfficial(t, &off), Policy{Prefer: "openapi"}, io.Discard)
	quotes, errs := c.GetQuotes(context.Background(), []string{"A005930", "US20220809012"}, nil)
	if errs[0] != nil || quotes[0].Symbol != "005930" || quotes[0].Last != 1000 {
		t.Errorf("A005930 = %+v, %v", quotes[0], errs[0])
	}
	if errs[1] == nil || !strings.Contains(errs[1].Error(), "US20220809012") {
		t.Errorf("US20220809012 error = %v", errs[1])
	}
	if len(off) != 1 {
		t.Errorf("official requests = %v; the unknown code must not be sent", off)
	}
}

func TestOfficialSymbol(t *testing.T) {
	for in, want := range map[string]string{
		"A005930": "005930", "a00680k": "00680K", " 005930 ": "005930", "aapl": "AAPL",
		"A": "A", "BRK.B": "BRK.B", "BF.B": "BF.B", "TSLA-X": "TSLA-X", "ABCDEF": "ABCDEF",
		"US20220809012": "", "AMX20200101008": "", "US.AAPL": "", "OPT_X_1": "", "삼성전자": "", "": "",
	} {
		got, ok := officialSymbol(in)
		if ok != (want != "") || got != want {
			t.Errorf("officialSymbol(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}
