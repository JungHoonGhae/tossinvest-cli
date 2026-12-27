package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// inProcessWTSDeps answers every request from respond, so nothing can reach the
// network and the test clock keeps working.
func inProcessWTSDeps(respond func(*http.Request) (int, string)) *Deps {
	wts := tossclient.New(tossclient.Config{
		HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			status, body := respond(r)
			return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})},
		APIBaseURL: "http://wts.invalid", InfoBaseURL: "http://wts.invalid", CertBaseURL: "http://wts.invalid",
		Session: &session.Session{Cookies: map[string]string{"SESSION": "test"}},
	})
	return &Deps{
		WTS:  hybrid.New(wts, nil, hybrid.Policy{Prefer: routing.WTS}, &bytes.Buffer{}),
		Auth: AuthStatus{WTS: BackendStatus{Connected: true}},
	}
}

// atKoreanNewYear runs f at 00:30 KST on 2001-01-01, when a UTC host is still in
// the previous day, month and year.
func atKoreanNewYear(t *testing.T, f func(*testing.T)) {
	t.Helper()
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2000, 12, 31, 15, 30, 0, 0, time.UTC)))
		f(t)
	})
}

func ledgerMarket(r *http.Request) string {
	return strings.TrimPrefix(r.URL.Path, "/api/v3/my-assets/transactions/markets/")
}

func TestTransactionsDefaults(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"no arguments", nil, "kr 2000-12-02..2001-01-01, us 2000-12-02..2001-01-01"},
		{"all", map[string]any{"market": "all"}, "kr 2000-12-02..2001-01-01, us 2000-12-02..2001-01-01"},
		{"market only", map[string]any{"market": "kr"}, "kr 2000-12-02..2001-01-01"},
		{"to only", map[string]any{"market": "us", "to": "2000-06-30"}, "us 2000-05-31..2000-06-30"},
		{"from only", map[string]any{"market": "us", "from": "2000-12-20"}, "us 2000-12-20..2001-01-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			atKoreanNewYear(t, func(t *testing.T) {
				var requests, want []string
				deps := inProcessWTSDeps(func(r *http.Request) (int, string) {
					q := r.URL.Query()
					requests = append(requests, fmt.Sprintf("%s %s..%s", ledgerMarket(r), q.Get("range.from"), q.Get("range.to")))
					return 200, fmt.Sprintf(`{"result":{"body":[{"type":"1","stockCode":%q,"amount":1,"adjustedAmount":1,"date":%q}],"lastPage":true}}`, ledgerMarket(r), q.Get("range.to"))
				})
				result, err := NewCatalog().Call(context.Background(), deps, "transactions", tc.args)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Join(requests, ", "); got != tc.want {
					t.Errorf("requests = %q, want %q", got, tc.want)
				}
				for _, request := range requests {
					want = append(want, request[:2])
				}
				if got := transactionMarkets(t, result); got != strings.Join(want, " ") || Notice(result) != "" {
					t.Errorf("rows = %q, notice = %q", got, Notice(result))
				}
			})
		})
	}
}

// transactionMarkets checks the payload is still a bare array and lists the
// market of each row.
func transactionMarkets(t *testing.T, result any) string {
	t.Helper()
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Market string `json:"market"`
	}
	if err := json.Unmarshal(encoded, &rows); err != nil || rows == nil {
		t.Fatalf("payload is not an array: %s", encoded)
	}
	markets := []string{}
	for _, row := range rows {
		markets = append(markets, row.Market)
	}
	return strings.Join(markets, " ")
}

func TestTransactionsAllReportsWhatIsMissing(t *testing.T) {
	const (
		complete = `{"result":{"body":[{"type":"1","amount":1,"adjustedAmount":1,"date":"2026-01-08"}],"lastPage":true}}`
		cutOff   = `{"result":{"body":[{"type":"1","amount":1,"adjustedAmount":1,"date":"2026-01-08"}],"lastPage":false}}`
		empty    = `{"result":{"body":[],"lastPage":true}}`
		failure  = `{"error":{"code":"dummy.failure"}}`
	)
	for _, tc := range []struct {
		name, kr, us, rows string
		notice             []string // nil: a complete result
		fails              bool
	}{
		{name: "both complete", kr: complete, us: complete, rows: "kr us"},
		{name: "kr fails", kr: failure, us: complete, rows: "us", notice: []string{"KR", "dummy.failure"}},
		{name: "us fails", kr: complete, us: failure, rows: "kr", notice: []string{"US", "dummy.failure"}},
		{name: "us fails, kr empty", kr: empty, us: failure, notice: []string{"US", "dummy.failure"}},
		{name: "us cut off", kr: complete, us: cutOff, rows: "kr us", notice: []string{"US", "page_limit", "2026-01-08"}},
		{name: "both cut off", kr: cutOff, us: cutOff, rows: "kr us", notice: []string{"KR", "US", "page_limit"}},
		{name: "kr cut off, us fails", kr: cutOff, us: failure, rows: "kr", notice: []string{"KR", "page_limit", "US", "dummy.failure"}},
		{name: "both fail", kr: failure, us: failure, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := inProcessWTSDeps(func(r *http.Request) (int, string) {
				body := map[string]string{"kr": tc.kr, "us": tc.us}[ledgerMarket(r)]
				if body == failure {
					return 500, body
				}
				return 200, body
			})
			result, err := NewCatalog().Call(context.Background(), deps, "transactions",
				map[string]any{"from": "2026-01-01", "to": "2026-01-10", "page_limit": 1})
			if tc.fails {
				if err == nil || !strings.Contains(err.Error(), "dummy.failure") {
					t.Fatalf("err = %v, want the upstream failure", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := transactionMarkets(t, result); got != tc.rows {
				t.Errorf("rows = %q, want %q", got, tc.rows)
			}
			if tc.notice == nil && Notice(result) != "" {
				t.Errorf("complete result has a notice: %q", Notice(result))
			}
			for _, want := range tc.notice {
				if !strings.Contains(Notice(result), want) {
					t.Errorf("notice = %q, want %q", Notice(result), want)
				}
			}
		})
	}
}

// A cancelled call must not pass off the first market as a partial success.
func TestTransactionsAllStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	deps := inProcessWTSDeps(func(r *http.Request) (int, string) {
		if ledgerMarket(r) == "us" {
			cancel()
			return 500, `{}`
		}
		return 200, `{"result":{"body":[],"lastPage":true}}`
	})
	if result, err := NewCatalog().Call(ctx, deps, "transactions", nil); err == nil {
		t.Fatalf("got %v, want an error", result)
	}
}

func TestTransactionsRejectsBadInputOnce(t *testing.T) {
	deps := inProcessWTSDeps(func(r *http.Request) (int, string) {
		t.Errorf("unexpected request: %s", r.URL)
		return 500, `{}`
	})
	for _, args := range []map[string]any{{"market": "jp"}, {"filter": "bogus"}, {"from": "2020-01-01", "to": "2026-01-01"}} {
		_, err := NewCatalog().Call(context.Background(), deps, "transactions", args)
		if err == nil || strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: err = %v, want one message", args, err)
		}
	}
}

func TestTransactionsOverviewRequiresMarket(t *testing.T) {
	op, _ := NewCatalog().Get("transactions_overview")
	if got := strings.Join(op.RequiredNames(), ","); got != "market" {
		t.Errorf("required = %q, want market", got)
	}
	_, err := NewCatalog().Call(context.Background(), inProcessWTSDeps(nil), "transactions_overview", nil)
	if err == nil || !strings.Contains(err.Error(), "missing required parameter(s): market") {
		t.Errorf("err = %v, want the missing parameter named", err)
	}
}
