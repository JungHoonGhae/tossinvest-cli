package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestStrategyCommandsValidateFlagsBeforeAPI(t *testing.T) {
	cases := [][]string{
		{"strategy", "list", "--status", "INVALID"},
		{"strategy", "list", "--limit", "101"},
		{"strategy", "show"},
		{"strategy", "show", "   "},
		{"strategy", "show", "."},
		{"strategy", "show", ".."},
		{"strategy", "delete"},
		{"strategy", "delete", " "},
		{"strategy", "delete", ".."},
		{"strategy", "runs"},
		{"strategy", "runs", ".."},
		{"strategy", "runs", "strat-1", "--limit", "101"},
	}
	for _, args := range cases {
		cmd := newRootCmd()
		var out, errBuf bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(append([]string{"--config-dir", t.TempDir()}, args...))
		if err := cmd.Execute(); err == nil {
			t.Errorf("%v should fail validation", args)
		}
	}
}

func TestStrategyListShowRunsAgainstFakeOfficialServer(t *testing.T) {
	t.Setenv("TOSSCTL_OPENAPI_KEY", "dummy-key")
	t.Setenv("TOSSCTL_OPENAPI_SECRET", "dummy-secret")

	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "openapi.tossinvest.com" {
			t.Errorf("unexpected request outside Open API: %s", r.URL)
			return nil, fmt.Errorf("blocked host %s", r.URL.Host)
		}
		switch r.URL.Path {
		case "/oauth2/token":
			return jsonResponse(r, 200, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`), nil
		case "/api/v1/accounts":
			return jsonResponse(r, 200, `{"result":[{"accountNo":"00000000000","accountSeq":7,"accountType":"BROKERAGE"}]}`), nil
		case "/api/v1/strategies":
			if got := r.URL.Query().Get("status"); got != "CLOSED" {
				t.Errorf("status = %q, want CLOSED", got)
			}
			return jsonResponse(r, 200, `{"result":{"strategies":[{"strategyId":"strat-1","name":"Dummy RSI","status":"FINISHED","baseMarket":"KR","endDate":"2026-12-31","createdAt":"2026-11-25T09:00:00+09:00"}],"nextCursor":"cur-2","hasNext":true}}`), nil
		case "/api/v1/strategies/strat-1":
			return jsonResponse(r, 200, `{"result":{"strategyId":"strat-1","name":"Dummy RSI","status":"FINISHED","baseMarket":"KR","endDate":"2026-12-31","createdAt":"2026-11-25T09:00:00+09:00","tradingRules":{"rules":[{"type":"ORDER","side":"BUY","symbol":"000001","orderType":"MARKET","quantity":{"type":"CONST","value":1}}]}}}`), nil
		case "/api/v1/strategies/strat-1/runs":
			if got := r.URL.Query().Get("triggeredOnly"); got != "true" {
				t.Errorf("triggeredOnly = %q, want true", got)
			}
			return jsonResponse(r, 200, `{"result":{"runs":[{"runDate":"2026-11-26","status":"TRIGGERED","reason":null,"orders":[{"orderId":"ord-dummy-1","symbol":"000001","orderSide":"BUY","status":"ORDERED","reason":null}]}],"nextCursor":"run-2","hasNext":true}}`), nil
		default:
			t.Errorf("unexpected Open API path %s", r.URL.Path)
			return jsonResponse(r, 404, `{}`), nil
		}
	})

	cfgDir := t.TempDir()
	runCmd := func(args ...string) (string, string) {
		t.Helper()
		cmd := newRootCmd()
		var out, errBuf bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(append([]string{"--config-dir", cfgDir}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v (stderr: %s)", args, err, errBuf.String())
		}
		return out.String(), errBuf.String()
	}

	out, errOut := runCmd("--output", "csv", "strategy", "list", "--status", "CLOSED")
	if !strings.Contains(out, "strat-1,Dummy RSI,FINISHED,KR") {
		t.Errorf("list csv = %s", out)
	}
	if !strings.Contains(errOut, "--cursor cur-2") {
		t.Errorf("list csv stderr missing next cursor: %q", errOut)
	}

	out, _ = runCmd("--output", "json", "strategy", "show", "strat-1")
	var detail struct {
		StrategyID   string `json:"strategy_id"`
		TradingRules struct {
			Rules []map[string]any `json:"rules"`
		} `json:"trading_rules"`
	}
	if err := json.Unmarshal([]byte(out), &detail); err != nil {
		t.Fatalf("unmarshal show json: %v\n%s", err, out)
	}
	if detail.StrategyID != "strat-1" || len(detail.TradingRules.Rules) != 1 {
		t.Errorf("detail = %+v", detail)
	}

	out, errOut = runCmd("--output", "csv", "strategy", "runs", "strat-1", "--triggered-only")
	if !strings.Contains(out, "2026-11-26,TRIGGERED,,,ord-dummy-1,000001,BUY,ORDERED,,") {
		t.Errorf("runs csv = %s", out)
	}
	if !strings.Contains(errOut, "--cursor run-2") {
		t.Errorf("runs csv stderr missing next cursor: %q", errOut)
	}
}
