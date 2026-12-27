package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type ledgerRow struct{ date, stock string }

// Every synthetic trade has a null id and no time, like the documented
// response. The server keeps the newest `size` rows up to range.to and ignores
// range.from.
func ledgerPage(rows []ledgerRow, r *http.Request) string {
	q := r.URL.Query()
	size, _ := strconv.Atoi(q.Get("size"))
	body, matched := []string{}, 0
	for _, row := range rows {
		if row.date > q.Get("range.to") {
			continue
		}
		if matched++; matched <= size {
			body = append(body, fmt.Sprintf(`{"type":"1","stockCode":%q,"quantity":1,"amount":100,"adjustedAmount":-100,"date":%q,"compositeKey":{"orderDate":%q,"tradeType":"buy","id":null}}`, row.stock, row.date, row.date))
		}
	}
	return fmt.Sprintf(`{"result":{"pagingParam":{"number":0,"size":%d},"body":[%s],"lastPage":%t}}`, size, strings.Join(body, ","), matched <= size)
}

func runTransactions(t *testing.T, rows []ledgerRow, args ...string) (string, string) {
	t.Helper()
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
		if r.URL.Path != "/api/v3/my-assets/transactions/markets/kr" {
			t.Errorf("unexpected request: %s", r.URL)
			return nil, fmt.Errorf("blocked %s", r.URL)
		}
		return jsonResponse(r, 200, ledgerPage(rows, r)), nil
	})
	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"--config-dir", dir}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return stdout.String(), stderr.String()
}

// Trades that share a day all survive, and a list that may be cut off says so on
// stderr while stdout stays a bare list.
func TestTransactionsReportMissingRows(t *testing.T) {
	spread := []ledgerRow{{"2026-01-09", "A"}, {"2026-01-09", "B"}, {"2026-01-08", "C"}, {"2026-01-07", "D"}, {"2025-12-01", "OLD"}}
	busyDay := []ledgerRow{{"2026-01-09", "A"}, {"2026-01-08", "B"}, {"2026-01-08", "C"}, {"2026-01-08", "D"}, {"2026-01-07", "E"}}
	list := []string{"transactions", "list", "--from", "2026-01-01", "--to", "2026-01-10", "--output", "json"}
	for _, tc := range []struct {
		name  string
		rows  []ledgerRow
		args  []string
		count int
		want  []string
	}{
		{"complete", spread, append(list[:len(list):len(list)], "--all", "--size", "3"), 4, nil},
		{"page limit", spread, append(list[:len(list):len(list)], "--all", "--size", "3", "--page-limit", "1"), 3, []string{"2026-01-08", "--page-limit"}},
		{"busy day", busyDay, append(list[:len(list):len(list)], "--all", "--size", "2"), 3, []string{"2026-01-08", "--size"}},
		{"single page", spread, append(list[:len(list):len(list)], "--size", "3"), 3, []string{"--all"}},
		{"single page reaches from", spread, append(list[:len(list):len(list)], "--size", "5"), 4, nil},
		{"ops complete", spread, []string{"ops", "call", "transactions", "--params", `{"market":"kr","from":"2026-01-01","to":"2026-01-10","size":3}`}, 4, nil},
		{"ops page limit", spread, []string{"ops", "call", "transactions", "--params", `{"market":"kr","from":"2026-01-01","to":"2026-01-10","size":3,"page_limit":1}`}, 3, []string{"2026-01-08", "page_limit"}},
		{"ops busy day", busyDay, []string{"ops", "call", "transactions", "--params", `{"market":"kr","from":"2026-01-01","to":"2026-01-10","size":2}`}, 3, []string{"2026-01-08", "size"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := runTransactions(t, tc.rows, tc.args...)
			var items []map[string]any
			if err := json.Unmarshal([]byte(stdout), &items); err != nil || len(items) != tc.count {
				t.Errorf("got %d rows (%v), want %d", len(items), err, tc.count)
			}
			if len(tc.want) == 0 && stderr != "" {
				t.Errorf("complete list printed a notice: %q", stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want %q", stderr, want)
				}
			}
		})
	}
}
