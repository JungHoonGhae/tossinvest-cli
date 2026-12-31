package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestIndexDetailOperationMonitorsPriceAndSessionMetadata(t *testing.T) {
	t.Parallel()
	op, ok := NewCatalog().Get("index_detail")
	if !ok {
		t.Fatal("index_detail operation missing")
	}
	if op.Probe == nil || op.Probe.Name != "index-prices" || len(op.ExtraProbes) != 1 {
		t.Fatalf("index_detail probes = %#v / %#v", op.Probe, op.ExtraProbes)
	}
	if err := op.Probe.Check(http.StatusOK, []byte(`{"result":{"open":1,"high":2,"low":0,"close":1,"base":1}}`)); err != nil {
		t.Fatalf("verified index price schema rejected: %v", err)
	}
	if err := op.Probe.Check(http.StatusOK, []byte(`{"result":{"close":1}}`)); err == nil {
		t.Fatal("incomplete index price schema was accepted")
	}
	probe := op.ExtraProbes[0]
	if probe.Name != "index-info" || probe.Method != http.MethodGet || newRequestPath(probe.URL) != "/api/v2/index-infos/KGG01P" {
		t.Fatalf("index info probe = %#v", probe)
	}
	good := []byte(`{"result":{"code":"KGG01P","priceFeedType":{"code":"REAL_TIME","description":"실시간"},"tradingStartAt":"2026-09-03T09:00:00+09:00","tradingEndAt":"2026-09-03T15:20:00+09:00","isMarketOpen":false}}`)
	if err := probe.Check(http.StatusOK, good); err != nil {
		t.Fatalf("verified index info schema rejected: %v", err)
	}
	if err := probe.Check(http.StatusOK, []byte(`{"result":{"code":"KGG01P"}}`)); err == nil {
		t.Fatal("incomplete index session schema was accepted")
	}
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"holiday without session info":   {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"}}}`, true},
		"no open state but a time":       {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"},"tradingEndAt":"2026-09-03T15:20:00+09:00"}}`, true},
		"open without start time":        {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"},"tradingEndAt":"2026-09-03T15:20:00+09:00","isMarketOpen":true}}`, false},
		"open without end time":          {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"},"tradingStartAt":"2026-09-03T09:00:00+09:00","isMarketOpen":true}}`, false},
		"closed without session times":   {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"},"isMarketOpen":false}}`, false},
		"no price feed":                  {`{"result":{"tradingStartAt":"2026-09-03T09:00:00+09:00","tradingEndAt":"2026-09-03T15:20:00+09:00","isMarketOpen":false}}`, false},
		"price feed without description": {`{"result":{"priceFeedType":{"code":"REAL_TIME"}}}`, false},
		"time of another type":           {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"},"tradingStartAt":1}}`, false},
		"open state of another type":     {`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"},"tradingStartAt":"2026-09-03T09:00:00+09:00","tradingEndAt":"2026-09-03T15:20:00+09:00","isMarketOpen":"false"}}`, false},
	} {
		if err := probe.Check(http.StatusOK, []byte(tc.body)); (err == nil) != tc.ok {
			t.Errorf("%s: err=%v, want ok=%v", name, err, tc.ok)
		}
	}
}

func TestIndexDetailReportsUnknownSessionAsNull(t *testing.T) {
	t.Parallel()
	deps := discoveryWTSDeps(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/indicator/index"):
			_, _ = w.Write([]byte(`{"result":{"majorIndicatorInfos":[{"code":"KGG01P","displayName":"코스피","nation":"kr","price":{"latestPrice":100,"basePrice":90}}]}}`))
		case strings.Contains(r.URL.Path, "/index-prices/"):
			_, _ = w.Write([]byte(`{"result":{"open":90,"high":100,"low":90,"close":100,"base":90}}`))
		case strings.Contains(r.URL.Path, "/index-infos/"):
			_, _ = w.Write([]byte(`{"result":{"priceFeedType":{"code":"REAL_TIME","description":"실시간"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	result, err := NewCatalog().Call(context.Background(), deps, "index_detail", map[string]any{"query": "KGG01P"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for path, kind := range map[string]string{"close": "number", "market_open": "null", "trading_start_at": "null", "trading_end_at": "null"} {
		if err := ExpectPath(body, path, kind); err != nil {
			t.Error(err)
		}
	}
}
