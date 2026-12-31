package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// quoteBackends fakes both upstreams behind http.DefaultTransport, so no test
// request can leave the process: an unknown host is an error.
type quoteBackends struct {
	latency   time.Duration
	webStatus int                       // non-zero: every WTS request answers this
	webFail   map[string]int            // status per product code
	noDetails bool                      // the optional OHLC/market-cap lookup fails
	chart     func(call int) (int, int) // status, Retry-After seconds
	official  func(symbols []string) (int, string)

	mu         sync.Mutex
	web        int
	charts     int
	prices     int
	inflight   int
	maxCharts  int
	priceSizes []int
}

func (b *quoteBackends) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(b.latency)
	switch r.URL.Host {
	case "openapi.tossinvest.com":
		if r.URL.Path == "/oauth2/token" {
			return jsonResponse(r, 200, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`), nil
		}
		if r.URL.Path != "/api/v1/prices" {
			return nil, fmt.Errorf("unexpected official path %s", r.URL.Path)
		}
		symbols := strings.Split(r.URL.Query().Get("symbols"), ",")
		b.mu.Lock()
		b.prices++
		b.priceSizes = append(b.priceSizes, len(symbols))
		b.mu.Unlock()
		if b.official != nil {
			if status, body := b.official(symbols); status != 0 {
				return jsonResponse(r, status, body), nil
			}
		}
		rows := make([]string, len(symbols))
		for i, s := range symbols {
			rows[i] = fmt.Sprintf(`{"symbol":%q,"lastPrice":"1000","currency":"KRW","timestamp":null}`, s)
		}
		return jsonResponse(r, 200, `{"result":[`+strings.Join(rows, ",")+`]}`), nil
	case "wts-info-api.tossinvest.com":
		return b.webResponse(r)
	}
	return nil, fmt.Errorf("blocked host %s", r.URL.Host)
}

func (b *quoteBackends) webResponse(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	b.web++
	b.mu.Unlock()
	if b.webStatus != 0 {
		return jsonResponse(r, b.webStatus, `{}`), nil
	}
	path := r.URL.Path
	code := r.URL.Query().Get("productCodes")
	if after, ok := strings.CutPrefix(path, "/api/v2/stock-infos/"); ok {
		code = after
	}
	if status := b.webFail[code]; status != 0 {
		return jsonResponse(r, status, `{}`), nil
	}
	switch {
	case strings.HasPrefix(path, "/api/v2/stock-infos/"):
		return jsonResponse(r, 200, fmt.Sprintf(`{"result":{"symbol":%q,"name":"더미종목","currency":"KRW","status":"N","market":{"code":"KSP","displayName":"코스피"}}}`, strings.TrimPrefix(code, "A"))), nil
	case path == "/api/v1/product/stock-prices":
		return jsonResponse(r, 200, fmt.Sprintf(`{"result":[{"productCode":%q,"currency":"KRW","base":1000,"close":1000,"volume":0}]}`, code)), nil
	case path == "/api/v3/stock-prices/details" && b.noDetails:
		return jsonResponse(r, 500, `{}`), nil
	case path == "/api/v3/stock-prices/details":
		return jsonResponse(r, 200, fmt.Sprintf(`{"result":[{"code":%q,"open":990,"high":1010,"low":980,"high52w":2000,"low52w":500,"marketCap":1,"value":1,"tradingStrength":1,"preDayVolume":1,"upperLimit":1300,"lowerLimit":700}]}`, code)), nil
	case strings.HasPrefix(path, "/api/v1/stock-detail/ui/"):
		return jsonResponse(r, 200, `{"result":{"badges":[],"notices":[]}}`), nil
	case strings.HasPrefix(path, "/api/v1/c-chart/"):
		b.mu.Lock()
		b.charts++
		call := b.charts
		b.inflight++
		b.maxCharts = max(b.maxCharts, b.inflight)
		b.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		b.mu.Lock()
		b.inflight--
		b.mu.Unlock()
		if b.chart != nil {
			if status, after := b.chart(call); status != 200 {
				resp := jsonResponse(r, status, `{}`)
				resp.Header.Set("Retry-After", fmt.Sprint(after))
				return resp, nil
			}
		}
		return jsonResponse(r, 200, `{"result":{"candles":[{"dt":"2026-01-02T09:00:00+09:00","open":1,"high":2,"low":1,"close":2,"volume":1}]}}`), nil
	}
	return nil, fmt.Errorf("unexpected WTS path %s", path)
}

type quoteAuth struct {
	session  bool
	expired  bool
	official bool
}

// runQuote runs `quote ...` with an isolated config dir and dummy credentials.
func runQuote(t *testing.T, b *quoteBackends, auth quoteAuth, args ...string) (string, string, error) {
	t.Helper()
	key, secret := "", ""
	if auth.official {
		key, secret = "dummy-key", "dummy-secret"
	}
	t.Setenv("TOSSCTL_OPENAPI_KEY", key)
	t.Setenv("TOSSCTL_OPENAPI_SECRET", secret)

	dir := t.TempDir()
	if auth.session {
		expires := time.Now().Add(72 * time.Hour)
		if auth.expired {
			expires = time.Now().Add(-time.Hour)
		}
		data, err := json.Marshal(map[string]any{
			"provider": "dummy", "cookies": map[string]string{"SESSION": "dummy"},
			"retrieved_at": time.Now(), "server_expires_at": expires,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	previous := http.DefaultTransport
	http.DefaultTransport = b
	defer func() { http.DefaultTransport = previous }()

	// GetQuote writes its notice to the process stderr.
	realStderr := os.Stderr
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = pw
	defer func() { os.Stderr = realStderr }()

	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"--config-dir", dir, "quote"}, args...))
	runErr := cmd.Execute()
	pw.Close()
	processStderr, _ := io.ReadAll(pr)
	return stdout.String(), stderr.String() + string(processStderr), runErr
}

// The five credential states must agree on where a quote comes from, how many
// items it has, and what the user is told.
func TestQuoteGetSourceByCredentials(t *testing.T) {
	cases := []struct {
		name      string
		auth      quoteAuth
		webStatus int
		args      []string
		source    string
		items     int
		web       int
		prices    int
		notice    string
	}{
		{name: "web only", auth: quoteAuth{session: true}, source: "wts", items: 27, web: 4},
		{name: "official only", auth: quoteAuth{official: true}, source: "official", items: 5, prices: 1, notice: "no active web session"},
		{name: "both", auth: quoteAuth{session: true, official: true}, source: "wts", items: 27, web: 4},
		{name: "expired web", auth: quoteAuth{session: true, expired: true, official: true}, source: "official", items: 5, prices: 1, notice: "no active web session"},
		{name: "web rejects session", auth: quoteAuth{session: true, official: true}, webStatus: 401, source: "official", items: 5, web: 4, prices: 1, notice: "web quote failed for 005930"},
		{name: "web fails", auth: quoteAuth{session: true, official: true}, webStatus: 500, source: "official", items: 5, web: 4, prices: 1, notice: "web quote failed for 005930"},
		{name: "backend openapi", auth: quoteAuth{session: true, official: true}, args: []string{"--backend", "openapi"}, source: "official", items: 5, prices: 1},
		{name: "backend wts", auth: quoteAuth{session: true, official: true}, args: []string{"--backend", "wts"}, source: "wts", items: 27, web: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &quoteBackends{webStatus: tc.webStatus}
			out, stderr, err := runQuote(t, b, tc.auth, append([]string{"get", "005930", "--output", "json"}, tc.args...)...)
			if err != nil {
				t.Fatalf("quote get: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if got["source"] != tc.source || len(got) != tc.items {
				t.Errorf("source = %v with %d items, want %s with %d: %v", got["source"], len(got), tc.source, tc.items, got)
			}
			if b.web != tc.web || b.prices != tc.prices {
				t.Errorf("requests = %d web, %d official; want %d, %d", b.web, b.prices, tc.web, tc.prices)
			}
			if tc.notice == "" && stderr != "" || !strings.Contains(stderr, tc.notice) {
				t.Errorf("stderr = %q, want %q", stderr, tc.notice)
			}
		})
	}
}

func TestQuoteBackendOpenAPINeverUsesWeb(t *testing.T) {
	b := &quoteBackends{official: func([]string) (int, string) { return 500, `{}` }}
	if _, _, err := runQuote(t, b, quoteAuth{session: true, official: true}, "get", "005930", "삼성전자", "--backend", "openapi"); err == nil {
		t.Error("a name the official API cannot look up must fail")
	}
	if _, _, err := runQuote(t, b, quoteAuth{session: true, official: true}, "get", "005930", "--backend", "openapi"); err == nil {
		t.Error("official failure must surface")
	}
	if _, _, err := runQuote(t, b, quoteAuth{session: true}, "get", "005930", "--backend", "openapi"); err == nil {
		t.Error("missing official credentials must fail")
	}
	if b.web != 0 {
		t.Errorf("--backend openapi made %d web requests", b.web)
	}
}

func TestQuoteOfficialOnlyStillFallsBackToWeb(t *testing.T) {
	b := &quoteBackends{official: func([]string) (int, string) { return 500, `{}` }}
	out, stderr, err := runQuote(t, b, quoteAuth{official: true}, "get", "005930", "--output", "json")
	if err != nil || !strings.Contains(out, `"source": "wts"`) || !strings.Contains(stderr, "falling back to web session") {
		t.Fatalf("out=%s stderr=%s err=%v", out, stderr, err)
	}
}

func TestQuoteBatchKeepsOrderAndRestOnPartialFailure(t *testing.T) {
	missing := func(symbols []string) (int, string) {
		for _, s := range symbols {
			if s == "000002" {
				return 404, `{"error":{"code":"stock-not-found"}}`
			}
		}
		return 0, ""
	}
	for _, tc := range []struct {
		name    string
		auth    quoteAuth
		webFail map[string]int
		sources string
	}{
		{"official", quoteAuth{official: true}, nil, "official,official,official"},
		{"web", quoteAuth{session: true}, map[string]int{"A000002": 404}, "wts,wts,wts"},
		{"mixed", quoteAuth{session: true, official: true}, map[string]int{"A000002": 404, "A000003": 500}, "wts,official,wts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &quoteBackends{webFail: tc.webFail, official: missing}
			out, _, err := runQuote(t, b, tc.auth, "batch", "000001,000002,000003,000004", "--output", "json")
			if err == nil || !strings.Contains(err.Error(), "1 of 4 symbols failed (000002)") {
				t.Errorf("err = %v, want the failed symbol named", err)
			}
			var got []struct{ Symbol, Source string }
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			var symbols, sources []string
			for _, q := range got {
				symbols = append(symbols, q.Symbol)
				sources = append(sources, q.Source)
			}
			if strings.Join(symbols, ",") != "000001,000003,000004" || strings.Join(sources, ",") != tc.sources {
				t.Errorf("got %v from %v, want sources %s", symbols, sources, tc.sources)
			}
		})
	}
}

// A real 0 (flat price, no trades yet) stays 0; a value the backend did not
// send is blank.
func TestQuoteUnknownIsBlankAndZeroIsZero(t *testing.T) {
	for _, tc := range []struct {
		auth        quoteAuth
		get, batch  string
		table, chng string
	}{
		{quoteAuth{session: true}, "1000,1000,0,0,0,N,0,0", "1000,0,0,0", "Volume: 0\n", "0.00%"},
		{quoteAuth{official: true}, ",1000,,,,,,", "1000,,,", "Volume: \n", ""},
	} {
		run := func(args ...string) string {
			t.Helper()
			out, _, err := runQuote(t, &quoteBackends{}, tc.auth, args...)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		row := func(out string) []string {
			t.Helper()
			rows, err := csv.NewReader(strings.NewReader(out)).ReadAll()
			if err != nil || len(rows) != 2 {
				t.Fatalf("rows = %v, err = %v", rows, err)
			}
			return rows[1]
		}
		if got := strings.Join(row(run("get", "005930", "--output", "csv"))[6:14], ","); got != tc.get {
			t.Errorf("get csv = %q, want %q", got, tc.get)
		}
		if got := strings.Join(row(run("batch", "005930", "--output", "csv"))[4:], ","); got != tc.batch {
			t.Errorf("batch csv = %q, want %q", got, tc.batch)
		}
		if out := run("get", "005930"); !strings.Contains(out, tc.table) {
			t.Errorf("get table lacks %q:\n%s", tc.table, out)
		}
		if out := run("batch", "005930"); strings.Contains(out, "0.00%") != (tc.chng != "") {
			t.Errorf("batch table change rate, want %q:\n%s", tc.chng, out)
		}
	}
}

// JSON follows the same rule: a real 0 is printed, an unknown value is omitted.
func TestQuoteJSONKeepsZeroAndOmitsUnknown(t *testing.T) {
	numeric := []string{
		"reference_price", "last", "change", "change_rate", "volume", "open", "high", "low",
		"high_52w", "low_52w", "market_cap", "trading_value", "trading_strength", "prev_volume",
		"upper_limit", "lower_limit", "badge_count", "notice_count",
	}
	zero := []string{"change", "change_rate", "volume", "badge_count", "notice_count"}
	for _, tc := range []struct {
		name      string
		auth      quoteAuth
		noDetails bool
		have      []string
		zero      []string
	}{
		{"web", quoteAuth{session: true}, false, numeric, zero},
		{"web without details", quoteAuth{session: true}, true, append([]string{"reference_price", "last"}, zero...), zero},
		{"official only", quoteAuth{official: true}, false, []string{"last"}, nil},
	} {
		for _, command := range []string{"get", "batch"} {
			t.Run(tc.name+" "+command, func(t *testing.T) {
				out, _, err := runQuote(t, &quoteBackends{noDetails: tc.noDetails}, tc.auth, command, "005930", "--output", "json")
				if err != nil {
					t.Fatal(err)
				}
				if command == "get" {
					out = "[" + out + "]"
				}
				var rows []map[string]any
				if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 {
					t.Fatalf("rows = %v, err = %v", rows, err)
				}
				for _, field := range numeric {
					value, present := rows[0][field]
					if present != slices.Contains(tc.have, field) {
						t.Errorf("%s present = %t, value %v", field, present, value)
					}
					if slices.Contains(tc.zero, field) && value != 0.0 {
						t.Errorf("%s = %v, want 0", field, value)
					}
				}
			})
		}
	}
}
