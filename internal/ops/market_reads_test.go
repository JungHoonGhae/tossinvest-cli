package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

// marketFake answers both the official API and the web API, recording each data
// request as "METHOD path?query body".
func marketFake(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	responses := map[string]string{
		"/api/v1/prices":                          `{"result":[{"symbol":"005930","lastPrice":"100","currency":"KRW"}]}`,
		"/api/v1/candles":                         `{"result":{"candles":[]}}`,
		"/api/v1/rankings":                        `{"result":{"rankings":[]}}`,
		"/api/v1/market-indicators/prices":        `{"result":[{"symbol":"KOSPI","lastPrice":"3000"}]}`,
		"/api/v1/market-indicators/KOSPI/candles": `{"result":{"candles":[],"nextBefore":"2026-01-01T00:00:00+09:00"}}`,
		"/api/v2/stock-infos/A005930":             `{"result":{"symbol":"005930","name":"더미종목","currency":"KRW"}}`,
		"/api/v1/product/stock-prices":            `{"result":[{"productCode":"A005930","base":90,"close":100,"currency":"KRW"}]}`,
		"/api/v1/c-chart/kr-s/A005930/min:3":      `{"result":{"code":"A005930","candles":[]}}`,
		"/api/v1/c-chart/kr-s/A005930/min:5":      `{"result":{"code":"A005930","candles":[]}}`,
		"/api/v2/system/trading-hours/integrated": `{"result":{"kr":{},"us":{}}}`,
		"/api/v2/screener/presets/common":         `{"result":[{"id":"dummy-preset","name":"더미","filters":[{"id":"PER"}]}]}`,
		"/api/v2/screener/screen":                 `{"result":{"totalCount":1,"stocks":[{"stockCode":"A005930","name":"더미종목"}]}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = io.WriteString(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, strings.TrimSpace(r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(body)))
		mu.Unlock()
		response, ok := responses[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := requests
		requests = nil
		return got
	}
}

func marketDeps(t *testing.T, srv *httptest.Server, withOfficial bool) *Deps {
	t.Helper()
	wts := tossclient.New(tossclient.Config{
		HTTPClient: srv.Client(), APIBaseURL: srv.URL, InfoBaseURL: srv.URL, CertBaseURL: srv.URL, WebBaseURL: srv.URL,
		Session: &session.Session{Cookies: map[string]string{"SESSION": "dummy"}},
	})
	var off *official.Client
	if withOfficial {
		off = officialClientFor(t, srv)
	}
	return &Deps{
		Client: off,
		WTS:    hybrid.New(wts, off, hybrid.Policy{Prefer: "auto", Fallback: true}, &bytes.Buffer{}),
		Auth:   AuthStatus{WTS: BackendStatus{Connected: true}, Official: BackendStatus{Connected: withOfficial}},
	}
}

func TestMarketReadsSendTheRequestTheCLISends(t *testing.T) {
	t.Parallel()
	srv, take := marketFake(t)
	both, webOnly := marketDeps(t, srv, true), marketDeps(t, srv, false)
	noSession := marketDeps(t, srv, true)
	noSession.WTS = hybrid.New(tossclient.New(tossclient.Config{
		HTTPClient: srv.Client(), APIBaseURL: srv.URL, InfoBaseURL: srv.URL, CertBaseURL: srv.URL, WebBaseURL: srv.URL,
	}), noSession.Client, hybrid.Policy{Prefer: "auto", Fallback: true}, &bytes.Buffer{})
	for _, tc := range []struct {
		name, operation string
		deps            *Deps
		args            map[string]any
		want            string // the request that must be sent
	}{
		{"quote, web first", "quote", both, map[string]any{"symbol": "005930"},
			"GET /api/v1/product/stock-prices?meta=true&productCodes=A005930"},
		{"quote, official without a web session", "quote", noSession, map[string]any{"symbol": "005930"},
			"GET /api/v1/prices?symbols=005930"},
		{"quote, web session", "quote", webOnly, map[string]any{"symbol": "005930"},
			"GET /api/v1/product/stock-prices?meta=true&productCodes=A005930"},
		{"chart defaults", "quote_chart", both, map[string]any{"symbol": "005930"},
			"GET /api/v1/c-chart/kr-s/A005930/min:3?count=30&session=main&useAdjustedRate=true"},
		{"chart interval and count", "quote_chart", both, map[string]any{"symbol": "005930", "interval": "5m", "count": 7},
			"GET /api/v1/c-chart/kr-s/A005930/min:5?count=7&session=main&useAdjustedRate=true"},
		{"chart, official 1m", "quote_chart", both, map[string]any{"symbol": "005930", "interval": "1m"},
			"GET /api/v1/candles?adjusted=true&count=30&interval=1m&symbol=005930"},
		{"trading hours", "market_trading_hours", webOnly, nil,
			"GET /api/v2/system/trading-hours/integrated?"},
		{"screener preset", "market_screener", webOnly, map[string]any{"preset": "dummy-preset"},
			`POST /api/v2/screener/screen? {"filters":[{"id":"PER"}],"nation":"kr","pagingParam":{"key":null,"number":1,"size":30}}`},
		{"screener filters", "market_screener", webOnly, map[string]any{"filters": `[{"id":"PBR"}]`, "nation": "us", "size": 5},
			`POST /api/v2/screener/screen? {"filters":[{"id":"PBR"}],"nation":"us","pagingParam":{"key":null,"number":1,"size":5}}`},
		{"rankings defaults", "market_rankings", both, nil,
			"GET /api/v1/rankings?duration=1d&marketCountry=KR&type=MARKET_TRADING_AMOUNT"},
		{"rankings options", "market_rankings", both, map[string]any{"type": "TOP_GAINERS", "market": "US", "duration": "1w", "exclude_caution": true, "count": 3},
			"GET /api/v1/rankings?count=3&duration=1w&excludeInvestmentCaution=true&marketCountry=US&type=TOP_GAINERS"},
		{"indicator defaults", "market_indicator_prices", both, nil,
			"GET /api/v1/market-indicators/prices?symbols=KOSPI%2CKOSDAQ"},
		{"indicator symbols", "market_indicator_prices", both, map[string]any{"symbols": []any{"KR_BOND_10Y"}},
			"GET /api/v1/market-indicators/prices?symbols=KR_BOND_10Y"},
		{"indicator candles defaults", "market_indicator_candles", both, map[string]any{"symbol": "KOSPI"},
			"GET /api/v1/market-indicators/KOSPI/candles?interval=1d"},
		{"indicator candles page", "market_indicator_candles", both, map[string]any{"symbol": "KOSPI", "interval": "1m", "count": 2, "before": "2026-01-01T00:00:00Z"},
			"GET /api/v1/market-indicators/KOSPI/candles?before=2026-01-01T00%3A00%3A00Z&count=2&interval=1m"},
	} {
		result, err := NewCatalog().Call(context.Background(), tc.deps, tc.operation, tc.args)
		requests := take()
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !slices.Contains(requests, tc.want) {
			t.Errorf("%s: requests = %q, want %q", tc.name, requests, tc.want)
		}
		if _, err := json.Marshal(result); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestMarketScreenerRejectsBadInputBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	srv, take := marketFake(t)
	deps := marketDeps(t, srv, false)
	for want, args := range map[string]map[string]any{
		"exactly one of preset and filters": nil,
		"exactly one of":                    {"preset": "a", "filters": "[]"},
		"non-empty JSON array":              {"filters": `{"id":"PER"}`},
		"non-empty":                         {"filters": "[]"},
		`must be "kr" or "us"`:              {"preset": "a", "nation": "jp"},
	} {
		if _, err := NewCatalog().Call(context.Background(), deps, "market_screener", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: error = %v, want %q", args, err, want)
		}
	}
	if got := take(); len(got) != 0 {
		t.Errorf("requests = %q", got)
	}
}
