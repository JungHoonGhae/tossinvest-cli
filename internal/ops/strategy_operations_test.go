package ops

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
)

func newStrategyOpsDeps(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *Deps {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		default:
			handle(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	off := official.New(
		official.Credentials{APIKey: "k", SecretKey: "s"},
		filepath.Join(t.TempDir(), "t.json"),
		official.WithBaseURL(srv.URL),
		official.WithHTTPClient(srv.Client()),
		official.WithAccountSeq(7),
	)
	return &Deps{
		Client: off,
		Auth:   AuthStatus{Official: BackendStatus{Connected: true}},
	}
}

func TestStrategiesOperationDefaultsToOpen(t *testing.T) {
	deps := newStrategyOpsDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/strategies" || r.URL.Query().Get("status") != "OPEN" {
			t.Errorf("unexpected request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"result":{"strategies":[{"strategyId":"strat-1","name":"Dummy","status":"ACTIVE","baseMarket":"KR","endDate":"2027-05-31","createdAt":"2026-11-25T09:00:00+09:00"}],"nextCursor":null,"hasNext":false}}`))
	})

	res, err := NewCatalog().Call(context.Background(), deps, "strategies", nil)
	if err != nil {
		t.Fatalf("strategies: %v", err)
	}
	page, ok := res.(domain.StrategyList)
	if !ok || len(page.Strategies) != 1 || page.Strategies[0].StrategyID != "strat-1" {
		t.Fatalf("unexpected result: %#v", res)
	}
}

func TestStrategyOperationCallsOfficialClient(t *testing.T) {
	deps := newStrategyOpsDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/strategies/strat-1" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"result":{"strategyId":"strat-1","name":"Dummy","status":"ACTIVE","baseMarket":"KR","endDate":"2027-05-31","createdAt":"2026-11-25T09:00:00+09:00","tradingRules":{"rules":[]}}}`))
	})

	res, err := NewCatalog().Call(context.Background(), deps, "strategy", map[string]any{"strategy_id": "strat-1"})
	if err != nil {
		t.Fatalf("strategy: %v", err)
	}
	detail, ok := res.(domain.StrategyDetail)
	if !ok || detail.StrategyID != "strat-1" {
		t.Fatalf("unexpected result: %#v", res)
	}
}

func TestStrategyRunsOperationForwardsFilters(t *testing.T) {
	deps := newStrategyOpsDeps(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/strategies/strat-1/runs" ||
			r.URL.Query().Get("triggeredOnly") != "true" ||
			r.URL.Query().Get("cursor") != "c-1" ||
			r.URL.Query().Get("limit") != "10" {
			t.Errorf("unexpected request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"result":{"runs":[{"runDate":"2026-11-26","status":"TRIGGERED","reason":null,"orders":[]}],"nextCursor":null,"hasNext":false}}`))
	})

	res, err := NewCatalog().Call(context.Background(), deps, "strategy_runs", map[string]any{
		"strategy_id":    "strat-1",
		"triggered_only": true,
		"cursor":         "c-1",
		"limit":          10,
	})
	if err != nil {
		t.Fatalf("strategy_runs: %v", err)
	}
	runs, ok := res.(domain.StrategyRunList)
	if !ok || len(runs.Runs) != 1 || runs.Runs[0].Status != "TRIGGERED" {
		t.Fatalf("unexpected result: %#v", res)
	}
}

func TestStrategyOperationsReturnInvalidInputOnBadParams(t *testing.T) {
	deps := newStrategyOpsDeps(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	})
	cat := NewCatalog()
	cases := []struct {
		op   string
		args map[string]any
	}{
		{"strategies", map[string]any{"status": "INVALID"}},
		{"strategies", map[string]any{"limit": 101}},
		{"strategies", map[string]any{"limit": -1}},
		{"strategy", map[string]any{"strategy_id": "  "}},
		{"strategy", map[string]any{"strategy_id": ".."}},
		{"strategy_runs", map[string]any{"strategy_id": "."}},
		{"strategy_runs", map[string]any{"strategy_id": "strat-1", "limit": 101}},
	}
	for _, tc := range cases {
		_, err := cat.Call(context.Background(), deps, tc.op, tc.args)
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s(%v): want ErrInvalidInput, got %v", tc.op, tc.args, err)
		}
	}
}
