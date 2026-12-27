package ops

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// "Today", "this month" and "this year" are Korean dates on any host.
func TestDefaultDatesAreKorean(t *testing.T) {
	for _, tc := range []struct {
		op   string
		args map[string]any
		want string
	}{
		{"dividends", nil, "year=2001"},
		{"account_interest", nil, "year=2001"},
		{"tax_overseas", nil, "2001"},
		{"market_events", nil, "/calendar/monthly/2001-01"},
		// The weekly note only accompanies the present month.
		{"market_events", map[string]any{"month": "2001-01"}, "/ai/summary/weekly"},
		{"profit_daily", map[string]any{"from": "2001-01-01", "to": "2001-01-01"}, "20010101"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			atKoreanNewYear(t, func(t *testing.T) {
				var sent strings.Builder
				deps := inProcessWTSDeps(func(r *http.Request) (int, string) {
					sent.WriteString(r.URL.String() + "\n")
					if r.Body != nil {
						_, _ = io.Copy(&sent, r.Body)
					}
					if r.URL.Path == "/api/v1/account/list" {
						return 200, `{"result":{"primaryKey":"test-account","accountList":[]}}`
					}
					return 200, `{"result":{}}`
				})
				_, err := NewCatalog().Call(context.Background(), deps, tc.op, tc.args)
				if !strings.Contains(sent.String(), tc.want) {
					t.Errorf("requests = %q (err %v), want %q", sent.String(), err, tc.want)
				}
			})
		})
	}
}

func TestProfitRangeRejectsTomorrowInKorea(t *testing.T) {
	atKoreanNewYear(t, func(t *testing.T) {
		if _, _, err := profitRangeArgs(map[string]any{"from": "2001-01-02", "to": "2001-01-02"}); err == nil {
			t.Error("a future Korean date was accepted")
		}
	})
}

func TestCalendarProbeUsesKoreanMonth(t *testing.T) {
	atKoreanNewYear(t, func(t *testing.T) {
		op, _ := NewCatalog().Get("market_events")
		if !strings.HasSuffix(op.Probe.URL, "/2001-01") {
			t.Errorf("probe URL = %s", op.Probe.URL)
		}
	})
}
