package ops

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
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

// strategyServer serves one strategy and counts what reaches it.
func strategyServer(t *testing.T, reads, deletes *int) *Deps {
	status := "ACTIVE"
	deps := newStrategyOpsDeps(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/strategies/strat-1":
			*deletes++
			status = "DELETED"
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/strategies/strat-1":
			*reads++
			_, _ = w.Write([]byte(`{"result":{"strategyId":"strat-1","name":"Dummy","status":"` + status + `","baseMarket":"KR","endDate":"2027-05-31","createdAt":"2026-11-25T09:00:00+09:00","tradingRules":{"rules":[]}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/strategies/strat-1/runs":
			*reads++
			_, _ = w.Write([]byte(`{"result":{"runs":[],"nextCursor":null,"hasNext":false}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return deps
}

func TestDeleteStrategyOperation(t *testing.T) {
	for name, tc := range map[string]struct {
		policy config.Trading
		ok     bool
	}{
		"allowed":     {config.Trading{StrategyDelete: true, AllowLiveOrderActions: true}, true},
		"setting off": {config.Trading{Cancel: true, Conditional: true, AllowLiveOrderActions: true}, false},
		"master off":  {config.Trading{StrategyDelete: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var reads, deletes int
			deps := strategyServer(t, &reads, &deletes)
			deps.Trading = trading.NewService(tc.policy, nil).WithStrategyBroker(hybrid.New(nil, deps.Client, hybrid.Policy{Prefer: "auto"}, nil))
			call := func(args map[string]any) (any, error) {
				return NewCatalog().Call(context.Background(), deps, "delete_strategy", args)
			}
			res, err := call(map[string]any{"strategy_id": "strat-1"})
			preview, ok := res.(trading.StrategyDeletePreview)
			if err != nil || !ok || preview.ConfirmToken == "" || preview.MutationReady != tc.ok || deletes != 0 {
				t.Fatalf("preview = %#v, %v, %d deletes", res, err, deletes)
			}
			if tc.ok {
				for _, confirm := range []string{"", "wrong"} {
					if _, err := call(map[string]any{"strategy_id": "strat-1", "execute": true, "confirm": confirm}); err == nil || deletes != 0 {
						t.Fatalf("confirm %q: err = %v, %d deletes", confirm, err, deletes)
					}
				}
			}
			reads = 0
			res, err = call(map[string]any{"strategy_id": "strat-1", "execute": true, "confirm": preview.ConfirmToken})
			if !tc.ok {
				if err == nil || deletes != 0 || reads != 0 {
					t.Fatalf("closed gate: err = %v, %d deletes, %d reads", err, deletes, reads)
				}
				return
			}
			if result, ok := res.(trading.StrategyDeleteResult); err != nil || !ok || !result.Confirmed || deletes != 1 {
				t.Fatalf("result = %#v, %v, %d deletes", res, err, deletes)
			}
		})
	}
}

func TestDeleteStrategyOperationRefusesBadIDs(t *testing.T) {
	var reads, deletes int
	deps := strategyServer(t, &reads, &deletes)
	deps.Trading = trading.NewService(config.Trading{}, nil)
	for _, args := range []map[string]any{{}, {"strategy_id": " "}, {"strategy_id": "."}, {"strategy_id": ".."}} {
		if _, err := NewCatalog().Call(context.Background(), deps, "delete_strategy", args); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%v: err = %v, want ErrInvalidInput", args, err)
		}
	}
}

// Creating strategies is not supported; only the delete may write.
func TestCatalogHasNoStrategyCreate(t *testing.T) {
	for _, op := range NewCatalog().List("", 0) {
		if op.Write && strings.Contains(op.Path, "/strategies") && op.ID != "delete_strategy" {
			t.Errorf("unexpected strategy write %s (%s %s)", op.ID, op.Method, op.Path)
		}
	}
}
