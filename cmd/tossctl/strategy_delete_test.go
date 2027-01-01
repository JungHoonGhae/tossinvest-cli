package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// fakeStrategy is one strategy on a fake Open API server.
type fakeStrategy struct {
	status       string
	runStatus    string
	deletes      int
	reads        int
	deleteStatus int // 0 = 204
	readStatus   int // 0 = 200
	acctStatus   int // 0 = 200
}

func (f *fakeStrategy) serve(t *testing.T) {
	t.Setenv("TOSSCTL_OPENAPI_KEY", "dummy-key")
	t.Setenv("TOSSCTL_OPENAPI_SECRET", "dummy-secret")
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "openapi.tossinvest.com" {
			t.Errorf("unexpected request outside Open API: %s", r.URL)
			return nil, fmt.Errorf("blocked host %s", r.URL.Host)
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /oauth2/token":
			return jsonResponse(r, 200, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`), nil
		case "GET /api/v1/accounts":
			if f.acctStatus != 0 {
				return jsonResponse(r, f.acctStatus, `{}`), nil
			}
			return jsonResponse(r, 200, `{"result":[{"accountNo":"00000000000","accountSeq":7,"accountType":"BROKERAGE"}]}`), nil
		case "GET /api/v1/strategies/strat-1":
			f.reads++
			if f.readStatus != 0 {
				return jsonResponse(r, f.readStatus, `{}`), nil
			}
			return jsonResponse(r, 200, `{"result":{"strategyId":"strat-1","name":"Dummy RSI","status":"`+f.status+`","baseMarket":"KR","endDate":"2027-05-31","createdAt":"2026-11-25T09:00:00+09:00","tradingRules":{"rules":[{"type":"ORDER","side":"BUY","symbol":"000001"}]}}}`), nil
		case "GET /api/v1/strategies/strat-1/runs":
			f.reads++
			return jsonResponse(r, 200, `{"result":{"runs":[{"runDate":"2026-12-31","status":"TRIGGERED","reason":null,"orders":[{"orderId":"ord-dummy-1","symbol":"000001","orderSide":"BUY","status":"ORDERED","reason":null},{"orderId":null,"symbol":"DUMY","orderSide":"BUY","status":"`+f.runStatus+`","reason":null}]}],"nextCursor":null,"hasNext":false}}`), nil
		case "DELETE /api/v1/strategies/strat-1":
			f.deletes++
			if f.deleteStatus != 0 {
				return jsonResponse(r, f.deleteStatus, `{"error":{"code":"order-blocked","message":"blocked"}}`), nil
			}
			f.status = "DELETED"
			return jsonResponse(r, 204, ``), nil
		default:
			t.Errorf("unexpected Open API request %s %s", r.Method, r.URL.Path)
			return jsonResponse(r, 404, `{}`), nil
		}
	})
}

func strategyCLI(t *testing.T, policy config.Trading) func(args ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := json.Marshal(config.File{SchemaVersion: config.SchemaVersion, Trading: policy, OpenAPI: config.OpenAPI{Enabled: true, Prefer: "auto"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	return func(args ...string) (string, error) {
		cmd := newRootCmd()
		var out, errBuf bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(append([]string{"--config-dir", dir}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
}

func TestStrategyDeletePreviewThenExecute(t *testing.T) {
	server := &fakeStrategy{status: "ACTIVE", runStatus: "SCHEDULED"}
	server.serve(t)
	run := strategyCLI(t, config.Trading{StrategyDelete: true, AllowLiveOrderActions: true})

	table, err := run("strategy", "delete", "strat-1")
	match := regexp.MustCompile(`--execute --confirm (\S+)`).FindStringSubmatch(table)
	if err != nil || match == nil || server.deletes != 0 {
		t.Fatalf("preview: %v, %d deletes\n%s", err, server.deletes, table)
	}
	for _, confirm := range [][]string{nil, {"--confirm", "wrong"}} {
		if _, err := run(append([]string{"strategy", "delete", "strat-1", "--execute"}, confirm...)...); err == nil || server.deletes != 0 {
			t.Fatalf("confirm %v: err = %v, %d deletes", confirm, err, server.deletes)
		}
	}
	done, err := run("strategy", "delete", "strat-1", "--execute", "--confirm", match[1])
	if err != nil || server.deletes != 1 || !strings.Contains(done, "strat-1") || !strings.Contains(done, "SCHEDULED") {
		t.Fatalf("delete: %v, %d deletes\n%s", err, server.deletes, done)
	}

	// The strategy has ended, so the old token must not delete again.
	if _, err := run("strategy", "delete", "strat-1", "--execute", "--confirm", match[1]); err == nil || server.deletes != 1 {
		t.Fatalf("repeat: err = %v, %d deletes", err, server.deletes)
	}
}

func TestStrategyDeleteJSON(t *testing.T) {
	server := &fakeStrategy{status: "PAUSED", runStatus: "FAILED"}
	server.serve(t)
	run := strategyCLI(t, config.Trading{StrategyDelete: true, AllowLiveOrderActions: true})
	out, err := run("--output", "json", "strategy", "delete", "strat-1")
	var preview trading.StrategyDeletePreview
	if err != nil || json.Unmarshal([]byte(out), &preview) != nil || preview.ConfirmToken == "" || len(preview.RecentOrders.Orders) != 1 {
		t.Fatalf("preview: %v\n%s", err, out)
	}
	out, err = run("--output", "json", "strategy", "delete", "strat-1", "--execute", "--confirm", preview.ConfirmToken)
	var result trading.StrategyDeleteResult
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Status != "deleted" || !result.Confirmed {
		t.Fatalf("result: %v\n%s", err, out)
	}
}

func TestStrategyDeleteStaysOffUntilConfigured(t *testing.T) {
	for name, policy := range map[string]config.Trading{
		"default":     {},
		"other gates": {Place: true, Sell: true, Cancel: true, Amend: true, Conditional: true, AllowLiveOrderActions: true},
		"master off":  {StrategyDelete: true},
	} {
		server := &fakeStrategy{status: "ACTIVE", runStatus: "FAILED"}
		server.serve(t)
		_, err := strategyCLI(t, policy)("strategy", "delete", "strat-1", "--execute", "--confirm", "x")
		if err == nil || server.deletes != 0 || server.reads != 0 {
			t.Errorf("%s: err = %v, %d deletes, %d reads", name, err, server.deletes, server.reads)
		}
	}
}

func TestStrategyDeleteFailures(t *testing.T) {
	for status, want := range map[int]string{403: "broker_rejected", 503: "order_unconfirmed"} {
		server := &fakeStrategy{status: "ACTIVE", runStatus: "FAILED"}
		server.serve(t)
		run := strategyCLI(t, config.Trading{StrategyDelete: true, AllowLiveOrderActions: true})
		out, err := run("--output", "json", "strategy", "delete", "strat-1")
		var preview trading.StrategyDeletePreview
		if err != nil || json.Unmarshal([]byte(out), &preview) != nil {
			t.Fatalf("preview: %v\n%s", err, out)
		}
		server.deleteStatus = status
		_, err = run("strategy", "delete", "strat-1", "--execute", "--confirm", preview.ConfirmToken)
		if err == nil || server.deletes != 1 {
			t.Fatalf("%d: err = %v, %d deletes", status, err, server.deletes)
		}
		report := describeFailure(parsedCommand(t, "strategy", "delete", "strat-1"), err, true)
		if string(report.Code) != want || report.Retryable {
			t.Errorf("%d: report = %+v", status, report)
		}
	}
}

// Failures before the DELETE must not read as "may already be deleted", in the
// CLI or over MCP.
func TestStrategyDeleteFailuresBeforeSendingSaySo(t *testing.T) {
	op, _ := ops.NewCatalog().Get("delete_strategy")
	for name, tc := range map[string]struct {
		read, acct int
		code       telemetry.Error
	}{
		"strategy not found": {404, 0, telemetry.ErrClientStatus},
		"strategy read 503":  {503, 0, telemetry.ErrServerStatus},
		"account check 503":  {0, 503, telemetry.ErrServerStatus},
	} {
		for _, execute := range []bool{false, true} {
			server := &fakeStrategy{status: "ACTIVE", runStatus: "FAILED", readStatus: tc.read, acctStatus: tc.acct}
			server.serve(t)
			args := []string{"strategy", "delete", "strat-1"}
			if execute {
				args = append(args, "--execute", "--confirm", "x")
			}
			_, err := strategyCLI(t, config.Trading{StrategyDelete: true, AllowLiveOrderActions: true})(args...)
			if err == nil || server.deletes != 0 {
				t.Fatalf("%s: err = %v, %d deletes", name, err, server.deletes)
			}
			for _, got := range []errorReport{
				describeFailure(parsedCommand(t, args...), err, true),
				describeFailure(parsedCommand(t, "ops", "call", "delete_strategy"), err, true),
				describeOperationFailure(&op, map[string]any{"execute": execute}, err),
			} {
				if got.Code != tc.code || got.Retryable || strings.Contains(got.Next, "already be deleted") || !strings.Contains(got.Next, "No delete was sent") {
					t.Errorf("%s execute=%v: %+v", name, execute, got)
				}
			}
		}
	}
}
