package official

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func newStrategyTestClient(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) (*Client, *int) {
	t.Helper()
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		default:
			requests++
			handle(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := New(
		Credentials{APIKey: "k", SecretKey: "s"},
		filepath.Join(t.TempDir(), "t.json"),
		WithBaseURL(srv.URL),
		WithHTTPClient(srv.Client()),
		WithAccountSeq(7),
	)
	return c, &requests
}

func TestStrategiesDecodesContractAndPagination(t *testing.T) {
	var gotPath string
	var gotQuery url.Values
	c, _ := newStrategyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Tossinvest-Account"); got != "7" {
			t.Errorf("account header = %q, want 7", got)
		}
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte(`{"result":{"strategies":[
			{"strategyId":"strat-1","name":"Dummy RSI","status":"ACTIVE","baseMarket":"KR","endDate":"2027-05-31","createdAt":"2026-11-25T09:00:00+09:00"},
			{"strategyId":"strat-2","name":"Dummy Cross","status":"FUTURE_STATUS","baseMarket":"US","endDate":"2027-03-31","createdAt":"2026-11-20T22:30:00+09:00"}
		],"nextCursor":"cursor_2","hasNext":true}}`))
	})

	page, err := c.Strategies(context.Background(), StrategiesFilter{
		Status: "open",
		Cursor: "cursor_1",
		Limit:  50,
	})
	if err != nil {
		t.Fatalf("Strategies: %v", err)
	}
	if gotPath != "/api/v1/strategies" {
		t.Errorf("path = %q, want /api/v1/strategies", gotPath)
	}
	for k, want := range map[string]string{"status": "OPEN", "cursor": "cursor_1", "limit": "50"} {
		if got := gotQuery.Get(k); got != want {
			t.Errorf("query %s = %q, want %q", k, got, want)
		}
	}
	if !page.HasNext || page.NextCursor != "cursor_2" || len(page.Strategies) != 2 {
		t.Fatalf("page = %+v", page)
	}
	if page.Strategies[0].StrategyID != "strat-1" || page.Strategies[0].Status != "ACTIVE" {
		t.Errorf("first strategy = %+v", page.Strategies[0])
	}
	if page.Strategies[1].Status != "FUTURE_STATUS" {
		t.Errorf("unknown status must pass through: %+v", page.Strategies[1])
	}
}

func TestStrategiesValidatesFilterLocally(t *testing.T) {
	c, reqs := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	cases := []StrategiesFilter{
		{Status: ""},
		{Status: "ACTIVE"},
		{Status: "OPEN", Limit: -1},
		{Status: "CLOSED", Limit: 101},
	}
	for _, f := range cases {
		if _, err := c.Strategies(context.Background(), f); err == nil {
			t.Errorf("filter %+v should fail validation", f)
		}
	}
	if *reqs != 0 {
		t.Fatalf("validation failed after %d requests, want 0", *reqs)
	}
}

func TestStrategiesRejectsMissingListAndPassesThrough400(t *testing.T) {
	c, _ := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"hasNext":false}}`))
	})
	if _, err := c.Strategies(context.Background(), StrategiesFilter{Status: "OPEN"}); err == nil {
		t.Fatal("missing strategies list must error")
	}

	c400, _ := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid-request","message":"유효하지 않은 커서입니다."}}`))
	})
	_, err := c400.Strategies(context.Background(), StrategiesFilter{Status: "OPEN", Cursor: "bad"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest || ShouldFallback(err) {
		t.Fatalf("want 400 APIError without fallback, got %v", err)
	}
}

func TestStrategyDecodesDetailAndRules(t *testing.T) {
	var gotRawPath string
	c, _ := newStrategyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Tossinvest-Account"); got != "7" {
			t.Errorf("account header = %q, want 7", got)
		}
		gotRawPath = r.URL.EscapedPath()
		_, _ = w.Write([]byte(`{"result":{
			"strategyId":"strat/1",
			"name":"Dummy RSI",
			"status":"ACTIVE",
			"baseMarket":"KR",
			"endDate":"2027-05-31",
			"createdAt":"2026-11-25T09:00:00+09:00",
			"tradingRules":{"rules":[
				{"type":"IF","condition":{"type":"COMPARE","op":"LT","left":{"type":"RSI","symbol":"000001","period":14},"right":{"type":"CONST","value":30}},
				 "then":[{"type":"ORDER","side":"BUY","symbol":"000001","orderType":"MARKET","quantity":{"type":"CONST","value":10}}]}
			]}
		}}`))
	})

	detail, err := c.Strategy(context.Background(), "strat/1")
	if err != nil {
		t.Fatalf("Strategy: %v", err)
	}
	if gotRawPath != "/api/v1/strategies/strat%2F1" {
		t.Errorf("escaped path = %q, want /api/v1/strategies/strat%%2F1", gotRawPath)
	}
	if detail.StrategyID != "strat/1" || len(detail.TradingRules.Rules) != 1 {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.TradingRules.Rules[0]["type"] != "IF" {
		t.Errorf("rule[0].type = %v, want IF", detail.TradingRules.Rules[0]["type"])
	}
}

func TestStrategyValidationAndErrors(t *testing.T) {
	c, reqs := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"strategy-not-found","message":"전략을 찾을 수 없습니다."}}`))
	})
	if _, err := c.Strategy(context.Background(), "  "); err == nil {
		t.Fatal("empty strategy_id must error")
	}
	for _, bad := range []string{".", ".."} {
		if _, err := c.Strategy(context.Background(), bad); err == nil {
			t.Fatalf("dot-segment strategy_id %q must error", bad)
		}
	}
	if *reqs != 0 {
		t.Fatalf("invalid strategy_id sent %d requests", *reqs)
	}

	_, err := c.Strategy(context.Background(), "missing")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound || ShouldFallback(err) {
		t.Fatalf("want 404 APIError without fallback, got %v", err)
	}

	cMissingRules, _ := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"strategyId":"strat-1","name":"No Rules","status":"ACTIVE","baseMarket":"KR","endDate":"2027-05-31","createdAt":"2026-11-25T09:00:00+09:00"}}`))
	})
	if _, err := cMissingRules.Strategy(context.Background(), "strat-1"); err == nil {
		t.Fatal("missing tradingRules must error")
	}
}

func TestStrategyRunsDecodesContractNullsAndUnknownCodes(t *testing.T) {
	var gotPath string
	var gotQuery url.Values
	c, _ := newStrategyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte(`{"result":{"runs":[
			{"runDate":"2026-11-27","status":"RUNNING","reason":null,"orders":[]},
			{"runDate":"2026-11-26","status":"TRIGGERED","reason":null,"orders":[
				{"orderId":"ord-dummy-1","symbol":"000001","orderSide":"BUY","status":"ORDERED","reason":null},
				{"orderId":null,"symbol":"000002","orderSide":"BUY","status":"FAILED","reason":{"code":"INSUFFICIENT_BUYING_POWER","message":"주문 가능 금액이 부족합니다."}},
				{"orderId":null,"symbol":"DUMY","orderSide":"SELL","status":"SCHEDULED","reason":null}
			]},
			{"runDate":"2026-11-25","status":"FUTURE_RUN_STATUS","reason":{"code":"FUTURE_REASON_CODE","message":"새로운 사유"},"orders":[]}
		],"nextCursor":"run_cursor_2","hasNext":true}}`))
	})

	page, err := c.StrategyRuns(context.Background(), "strat-1", StrategyRunsFilter{
		TriggeredOnly: true,
		Cursor:        "run_cursor_1",
		Limit:         25,
	})
	if err != nil {
		t.Fatalf("StrategyRuns: %v", err)
	}
	if gotPath != "/api/v1/strategies/strat-1/runs" {
		t.Errorf("path = %q", gotPath)
	}
	for k, want := range map[string]string{"triggeredOnly": "true", "cursor": "run_cursor_1", "limit": "25"} {
		if got := gotQuery.Get(k); got != want {
			t.Errorf("query %s = %q, want %q", k, got, want)
		}
	}
	if !page.HasNext || page.NextCursor != "run_cursor_2" || len(page.Runs) != 3 {
		t.Fatalf("page = %+v", page)
	}
	if page.Runs[0].Orders == nil || len(page.Runs[0].Orders) != 0 {
		t.Errorf("empty orders must be non-nil slice: %#v", page.Runs[0].Orders)
	}
	triggered := page.Runs[1]
	if len(triggered.Orders) != 3 {
		t.Fatalf("orders len = %d", len(triggered.Orders))
	}
	if triggered.Orders[0].OrderID == nil || *triggered.Orders[0].OrderID != "ord-dummy-1" || triggered.Orders[0].Reason != nil {
		t.Errorf("ordered row = %+v", triggered.Orders[0])
	}
	if triggered.Orders[1].OrderID != nil || triggered.Orders[1].Reason == nil || triggered.Orders[1].Reason.Code != "INSUFFICIENT_BUYING_POWER" {
		t.Errorf("failed row = %+v", triggered.Orders[1])
	}
	if triggered.Orders[2].OrderID != nil || triggered.Orders[2].Status != "SCHEDULED" {
		t.Errorf("scheduled row = %+v", triggered.Orders[2])
	}
	if page.Runs[2].Status != "FUTURE_RUN_STATUS" || page.Runs[2].Reason == nil || page.Runs[2].Reason.Code != "FUTURE_REASON_CODE" {
		t.Errorf("unknown status/reason must pass through: %+v", page.Runs[2])
	}

	b, err := json.Marshal(triggered.Orders[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"order_id":null`) {
		t.Errorf("JSON %s must keep order_id:null", b)
	}
}

func TestStrategyRunsValidationAndMissingList(t *testing.T) {
	c, reqs := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"hasNext":false}}`))
	})
	if _, err := c.StrategyRuns(context.Background(), "", StrategyRunsFilter{}); err == nil {
		t.Fatal("empty id must fail")
	}
	for _, bad := range []string{".", ".."} {
		if _, err := c.StrategyRuns(context.Background(), bad, StrategyRunsFilter{}); err == nil {
			t.Fatalf("dot-segment id %q must fail", bad)
		}
	}
	if _, err := c.StrategyRuns(context.Background(), "strat-1", StrategyRunsFilter{Limit: 101}); err == nil {
		t.Fatal("limit > 100 must fail")
	}
	if _, err := c.StrategyRuns(context.Background(), "strat-1", StrategyRunsFilter{Limit: -1}); err == nil {
		t.Fatal("limit < 0 must fail")
	}
	if *reqs != 0 {
		t.Fatalf("validation sent %d requests", *reqs)
	}
	if _, err := c.StrategyRuns(context.Background(), "strat-1", StrategyRunsFilter{}); err == nil {
		t.Fatal("missing runs list must fail")
	}

	cNilOrders, _ := newStrategyTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"runs":[{"runDate":"2026-11-26","status":"NOT_TRIGGERED","reason":null}],"hasNext":false}}`))
	})
	if _, err := cNilOrders.StrategyRuns(context.Background(), "strat-1", StrategyRunsFilter{}); err == nil {
		t.Fatal("missing orders list inside run must fail")
	}
}
