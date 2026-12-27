package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const completedRow = `{"orderId":"dummy-order","orderNo":1,"userOrderDate":"2026-01-02","stockCode":"DUMMY","symbol":"DUMMY","market":"us","tradeType":"buy","status":"체결완료","orderQuantity":1,"executedQuantity":1}`

// runCompletedOrders runs one command with a dummy web session. more lists the
// markets that have a further page; every request is answered in process.
func runCompletedOrders(t *testing.T, more string, args ...string) (string, string) {
	t.Helper()
	stdout, stderr, _ := captureCompletedOrders(t, more, args...)
	return stdout, stderr
}

// captureCompletedOrders also returns the date ranges requested upstream.
func captureCompletedOrders(t *testing.T, more string, args ...string) (string, string, []string) {
	t.Helper()
	var ranges []string
	t.Setenv("TOSSCTL_OPENAPI_KEY", "")
	t.Setenv("TOSSCTL_OPENAPI_SECRET", "")
	dir := t.TempDir()
	session := `{"provider":"test","cookies":{"SESSION":"dummy"},"headers":{"App-Version":"v1","Browser-Tab-Id":"dummy"},"retrieved_at":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(session), 0o600); err != nil {
		t.Fatal(err)
	}

	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if q.Has("range.from") {
			ranges = append(ranges, q.Get("range.from")+".."+q.Get("range.to"))
		}
		page := func(market, key string) string {
			return fmt.Sprintf(`{"result":{"body":[%s],"lastPage":%t,"pagingParam":{"number":%s,"size":%s,"key":%s}}}`,
				completedRow, !strings.Contains(more, market), q.Get("number"), q.Get("size"), key)
		}
		switch r.URL.Path {
		case "/api/v1/account/list":
			return jsonResponse(r, 200, `{"result":{"primaryKey":"test-account","accountList":[]}}`), nil
		case "/api/v2/trading/my-orders/markets/us/by-date/completed":
			return jsonResponse(r, 200, page("us", "null")), nil
		case "/api/v2/trading/my-orders/markets/kr/by-date/completed":
			return jsonResponse(r, 200, page("kr", "null")), nil
		case "/api/v3/trading/my-orders/completed":
			return jsonResponse(r, 200, page("us", `"cursor-`+q.Get("number")+`"`)), nil
		}
		t.Errorf("unexpected request: %s", r.URL)
		return nil, fmt.Errorf("blocked %s", r.URL)
	})

	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"--config-dir", dir}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return stdout.String(), stderr.String(), ranges
}

// A cut-off list says so on stderr; stdout stays byte-identical to a full one.
func TestCompletedOrdersReportNextPageOnStderr(t *testing.T) {
	for _, tc := range []struct {
		name, more, want string
		args             []string
	}{
		{"table", "us", "--page 2", []string{"orders", "completed", "--market", "us", "--size", "1"}},
		{"json", "us", "--page 2", []string{"orders", "completed", "--market", "us", "--size", "1", "--output", "json"}},
		{"csv", "us", "--page 2", []string{"orders", "completed", "--market", "us", "--size", "1", "--output", "csv"}},
		{"one of two markets", "kr", "--page 4", []string{"orders", "completed", "--page", "3", "--output", "json"}},
		{"all dates", "us", "--page 3", []string{"orders", "completed", "--all-dates", "--size", "1", "--page", "2", "--output", "json"}},
		{"export", "kr", "orders completed --page 2 --output csv", []string{"export", "orders"}},
		{"ops call", "us", "page=2", []string{"ops", "call", "completed_orders", "--params", `{"market":"us","size":1}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cut, notice := runCompletedOrders(t, tc.more, tc.args...)
			if !strings.Contains(notice, tc.want) {
				t.Errorf("stderr = %q, want %q", notice, tc.want)
			}
			if tc.name == "all dates" {
				return // page 2 is only reachable when page 1 has a successor
			}
			full, quiet := runCompletedOrders(t, "", tc.args...)
			if quiet != "" {
				t.Errorf("last page printed a notice: %q", quiet)
			}
			if cut != full || !strings.Contains(cut, "DUMMY") {
				t.Errorf("stdout changed:\n%s\nwant:\n%s", cut, full)
			}
		})
	}
}

// At 00:30 KST on the 1st a UTC host is still in the previous month, so its own
// date would miss every order placed so far that day.
func TestCompletedOrdersUseKoreanDate(t *testing.T) {
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	for _, args := range [][]string{
		{"orders", "completed", "--market", "us"},
		{"export", "orders", "--market", "us"},
		{"ops", "call", "completed_orders", "--params", `{"market":"us"}`},
	} {
		t.Run(args[0], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(time.Until(time.Date(2000, 1, 31, 15, 30, 0, 0, time.UTC)))
				_, _, ranges := captureCompletedOrders(t, "", args...)
				if len(ranges) != 1 || ranges[0] != "2000-02-01..2000-02-01" {
					t.Errorf("requested ranges = %v, want the Korean date", ranges)
				}
			})
		})
	}
}
