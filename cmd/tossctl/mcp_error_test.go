package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/mcp"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/telemetry"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// Every operation in the catalog, failing in every published way.
func TestDescribeOperationFailure(t *testing.T) {
	for _, op := range ops.NewCatalog(featuregate.PaperTrading).List("", 0) {
		order := op.Mutation != nil && op.Mutation.RiskLevel == ops.MutationRiskFinancial
		for _, tc := range failures {
			preview := describeOperationFailure(&op, nil, tc.err)
			executed := describeOperationFailure(&op, map[string]any{"execute": true}, tc.err)
			for _, got := range []errorReport{preview, executed} {
				if got.Message == "" || got.Next == "" || got.HTTPStatus != tc.status {
					t.Errorf("%s %s: got %+v", op.ID, tc.code, got)
				}
				if wantRetry := tc.retryRead && !op.Write && op.Backend != "none"; got.Retryable != wantRetry {
					t.Errorf("%s %s: retryable = %v", op.ID, tc.code, got.Retryable)
				}
			}
			wantCode := tc.code
			if order {
				wantCode = tc.orderCode
				check := "pending_orders"
				if op.ID == deleteStrategyOperation {
					check = "First check strategy and strategy_runs"
				}
				if !notSubmitted[executed.Code] && !strings.Contains(executed.Next, check) {
					t.Errorf("%s %s: must point at %q first: %q", op.ID, tc.code, check, executed.Next)
				}
			}
			if executed.Code != wantCode {
				t.Errorf("%s %s: executed code = %s, want %s", op.ID, tc.code, executed.Code, wantCode)
			}
		}
	}
	if got := describeOperationFailure(nil, nil, ops.InvalidInputf("dummy")); got.Code != telemetry.ErrUsage || got.Retryable || !strings.Contains(got.Next, "describe_operation") {
		t.Errorf("no operation: got %+v", got)
	}
}

type toolErrorResult struct {
	Content           []struct{ Type, Text string }
	IsError           bool
	StructuredContent struct{ Error *errorReport }
}

func callTool(t *testing.T, server *mcp.Server, name, arguments string) toolErrorResult {
	t.Helper()
	var out strings.Builder
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + arguments + `}}` + "\n"
	if err := server.Serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var response struct{ Result toolErrorResult }
	if err := json.Unmarshal([]byte(out.String()), &response); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	return response.Result
}

func TestMCPErrorsCarryTheCLIClassification(t *testing.T) {
	var orders int
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
		case "/api/v1/accounts":
			_, _ = w.Write([]byte(`{"result":[{"accountNo":"000","accountSeq":1,"accountType":"BROKERAGE"}]}`))
		case "/api/v1/orders":
			if r.Method == http.MethodPost {
				orders++
			}
			http.Error(w, `{}`, http.StatusBadGateway)
		default:
			http.Error(w, `{}`, http.StatusServiceUnavailable)
		}
	}))
	defer backend.Close()
	client := official.New(official.Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "token.json"),
		official.WithBaseURL(backend.URL), official.WithHTTPClient(backend.Client()))
	tradingService := trading.NewService(config.Trading{Place: true, AllowLiveOrderActions: true}, mcp.OfficialBroker{Client: client})
	server := mcp.NewServer(client, nil, mcp.Services{Trading: tradingService}, "test", "0")
	server.SetErrorReporter(reportOperationFailure)

	const order = `"symbol":"005930","side":"buy","market":"kr","quantity":1,"price":1000`
	preview := callTool(t, server, "call_operation", `{"operation":"place_order","params":{`+order+`}}`)
	var token struct {
		ConfirmToken string `json:"confirm_token"`
	}
	if preview.IsError || json.Unmarshal([]byte(preview.Content[0].Text), &token) != nil || token.ConfirmToken == "" {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.StructuredContent.Error != nil {
		t.Error("a success must not carry an error")
	}

	for name, tc := range map[string]struct {
		tool, arguments string
		code            telemetry.Error
		retryable       bool
		next            string
	}{
		"read":          {"call_operation", `{"operation":"prices","params":{"symbols":["005930"]}}`, telemetry.ErrServerStatus, true, "retry"},
		"order":         {"call_operation", `{"operation":"place_order","params":{` + order + `,"execute":true,"confirm":"` + token.ConfirmToken + `"}}`, telemetry.ErrOrderUnconfirmed, false, "pending_orders"},
		"wrong token":   {"call_operation", `{"operation":"place_order","params":{` + order + `,"execute":true,"confirm":"nope"}}`, telemetry.ErrTradingGate, false, "preview"},
		"no session":    {"call_operation", `{"operation":"watchlist"}`, telemetry.ErrNoSession, false, "tossctl auth login"},
		"bad parameter": {"call_operation", `{"operation":"prices","params":{"bogus":1}}`, telemetry.ErrUsage, false, "describe_operation"},
		"unknown":       {"call_operation", `{"operation":"nope"}`, telemetry.ErrUsage, false, "describe_operation"},
		"null params":   {"call_operation", `{"operation":"prices","params":null}`, telemetry.ErrUsage, false, "describe_operation"},
		"no operation":  {"describe_operation", `{}`, telemetry.ErrUsage, false, "describe_operation"},
	} {
		got := callTool(t, server, tc.tool, tc.arguments)
		report := got.StructuredContent.Error
		if !got.IsError || report == nil || len(got.Content) != 2 {
			t.Errorf("%s: got %+v", name, got)
			continue
		}
		if report.Code != tc.code || report.Retryable != tc.retryable || !strings.Contains(report.Next, tc.next) {
			t.Errorf("%s: report = %+v", name, report)
		}
		if strings.HasPrefix(got.Content[0].Text, "{") || got.Content[0].Text == "" {
			t.Errorf("%s: the first block must stay the plain message: %q", name, got.Content[0].Text)
		}
		var mirrored struct{ Error errorReport }
		if err := json.Unmarshal([]byte(got.Content[1].Text), &mirrored); err != nil || !reflect.DeepEqual(&mirrored.Error, report) {
			t.Errorf("%s: second block = %q (%v)", name, got.Content[1].Text, err)
		}
	}
	if orders != 1 {
		t.Errorf("sent %d orders, want 1", orders)
	}
}

// A result that cannot be delivered after an order was sent is not a failed order.
func TestMCPOrderIsNeverRetryableAfterItWasSent(t *testing.T) {
	op, _ := ops.NewCatalog().Get("place_order")
	got := describeOperationFailure(&op, map[string]any{"execute": true}, errors.New("encoding failed"))
	if got.Retryable || !strings.Contains(got.Next, "Do not resend") {
		t.Errorf("got %+v", got)
	}
}
