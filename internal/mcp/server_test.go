package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hybrid"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/openapiip"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// runServer feeds request lines through a server whose trading is fully
// disabled (the default config posture).
func runServer(t *testing.T, client *official.Client, lines ...string) []map[string]any {
	t.Helper()
	return runServerPolicy(t, client, config.Trading{}, lines...)
}

// runServerPolicy is like runServer but with an explicit trading policy, used to
// exercise the write gate.
func runServerPolicy(t *testing.T, client *official.Client, policy config.Trading, lines ...string) []map[string]any {
	t.Helper()
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out bytes.Buffer
	tradingSvc := trading.NewService(policy, OfficialBroker{Client: client})
	s := NewServer(client, nil, Services{Trading: tradingSvc}, "test", "0.0.0")
	if err := s.Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if raw == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("decoding response %q: %v", raw, err)
		}
		resps = append(resps, m)
	}
	return resps
}

// dummyClient builds an official.Client pointed at an httptest server that
// serves the token endpoint plus any provided path→body responses (dummy data).
func dummyClient(t *testing.T, routes map[string]string) *official.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
			return
		}
		if body, ok := routes[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return official.New(
		official.Credentials{APIKey: "k", SecretKey: "s"},
		filepath.Join(t.TempDir(), "t.json"),
		official.WithBaseURL(srv.URL),
		official.WithHTTPClient(srv.Client()),
	)
}

func resultOf(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response has no result object: %v", resp)
	}
	return res
}

// toolText extracts the text of the first content block from a tools/call result.
func toolText(t *testing.T, resp map[string]any) (string, bool) {
	t.Helper()
	res := resultOf(t, resp)
	isErr, _ := res["isError"].(bool)
	content, ok := res["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("result has no content: %v", res)
	}
	block := content[0].(map[string]any)
	return block["text"].(string), isErr
}

func TestInitializeEchoesProtocolVersion(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
	)
	if len(resps) != 1 {
		t.Fatalf("want 1 response, got %d", len(resps))
	}
	res := resultOf(t, resps[0])
	if res["protocolVersion"] != "2025-03-26" {
		t.Errorf("protocolVersion = %v, want echoed 2025-03-26", res["protocolVersion"])
	}
	if _, ok := res["capabilities"].(map[string]any)["tools"]; !ok {
		t.Errorf("capabilities missing tools: %v", res["capabilities"])
	}
}

func TestNotificationProducesNoResponse(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	)
	// Only the ping (which has an id) should get a response.
	if len(resps) != 1 {
		t.Fatalf("want 1 response (ping only), got %d: %v", len(resps), resps)
	}
	if resps[0]["id"].(float64) != 2 {
		t.Errorf("response id = %v, want 2", resps[0]["id"])
	}
}

func TestToolsListExposesThreeCatalogTools(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := resultOf(t, resps[0])["tools"].([]any)
	got := map[string]bool{}
	for _, tl := range tools {
		definition := tl.(map[string]any)
		name := definition["name"].(string)
		description := definition["description"].(string)
		got[name] = true
		if name == "list_operations" && !strings.Contains(description, "mutation policy") {
			t.Error("list_operations description must tell agents where write authorization policy lives")
		}
		if name == "list_operations" && (!strings.Contains(description, "environment") || !strings.Contains(description, "experimental")) {
			t.Error("list_operations description must explain paper-environment and experimental discovery fields")
		}
		if name == "call_operation" && (!strings.Contains(description, "simulation_execute") || !strings.Contains(description, "never authorizes a live order")) {
			t.Error("call_operation description must distinguish simulation execution from live confirmation")
		}
	}
	for _, want := range []string{"list_operations", "describe_operation", "call_operation"} {
		if !got[want] {
			t.Errorf("tools/list missing %q; got %v", want, got)
		}
	}
	if len(tools) != 3 {
		t.Errorf("want exactly 3 always-on tools, got %d", len(tools))
	}
}

func TestListOperationsFiltersByQuery(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{"query":"orderbook"}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if isErr {
		t.Fatalf("unexpected error result: %s", text)
	}
	var payload struct {
		Count      int `json:"count"`
		Operations []struct {
			ID string `json:"id"`
		} `json:"operations"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || payload.Operations[0].ID != "orderbook" {
		t.Fatalf("query orderbook: got %+v", payload)
	}
}

func TestListOperationsFindsLegacyAliasButReturnsCanonicalID(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{"query":"banking_status"}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if isErr {
		t.Fatalf("unexpected error result: %s", text)
	}
	var payload struct {
		Count      int `json:"count"`
		Operations []struct {
			ID      string   `json:"id"`
			Aliases []string `json:"aliases"`
		} `json:"operations"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || payload.Operations[0].ID != "accumulation_funding_status" ||
		len(payload.Operations[0].Aliases) != 1 || payload.Operations[0].Aliases[0] != "banking_status" {
		t.Fatalf("alias query payload = %+v", payload)
	}
}

func TestDescribeUnknownOperationIsToolError(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"describe_operation","arguments":{"operation":"nope"}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if !isErr {
		t.Fatalf("want isError for unknown operation, got: %s", text)
	}
	if !strings.Contains(text, "unknown operation") {
		t.Errorf("error text = %q", text)
	}
}

func TestCallOperationAccountsDispatches(t *testing.T) {
	c := dummyClient(t, map[string]string{
		"/api/v1/accounts": `{"result":[{"accountNo":"123-45","accountSeq":7,"accountType":"BROKERAGE"}]}`,
	})
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"accounts"}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if isErr {
		t.Fatalf("unexpected error: %s", text)
	}
	if !strings.Contains(text, "123-45") {
		t.Errorf("account payload missing dummy data: %s", text)
	}
}

func TestCallOperationMissingRequiredParam(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"buying_power"}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if !isErr {
		t.Fatalf("want isError for missing currency, got: %s", text)
	}
	if !strings.Contains(text, "currency") {
		t.Errorf("error should name the missing param: %q", text)
	}
}

func TestCallOperationRejectsNullParams(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"auth_status","params":null}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if !isErr || !strings.Contains(text, "JSON object") {
		t.Fatalf("explicit null params must not satisfy the object contract, got isError=%v text=%q", isErr, text)
	}
}

func TestListOperationsRejectsInvalidIntegerLimit(t *testing.T) {
	c := dummyClient(t, nil)
	for _, limit := range []string{"null", "1.9", "9223372036854775808"} {
		t.Run(limit, func(t *testing.T) {
			line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{"limit":` + limit + `}}}`
			resps := runServer(t, c, line)
			errPayload, ok := resps[0]["error"].(map[string]any)
			if !ok {
				t.Fatalf("invalid integer limit must return an RPC error: %v", resps[0])
			}
			if int(errPayload["code"].(float64)) != codeInvalidParams || !strings.Contains(errPayload["message"].(string), "limit") {
				t.Fatalf("unexpected invalid-limit error: %v", errPayload)
			}
		})
	}
}

func TestListOperationsRejectsNullQuery(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{"query":null}}}`,
	)
	errPayload, ok := resps[0]["error"].(map[string]any)
	if !ok {
		t.Fatalf("explicit null query must return an RPC error: %v", resps[0])
	}
	if int(errPayload["code"].(float64)) != codeInvalidParams || !strings.Contains(errPayload["message"].(string), "query") {
		t.Fatalf("unexpected invalid-query error: %v", errPayload)
	}
}

func TestListOperationsKeepsWriteDetailsInDescribe(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{"query":"place_order"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"describe_operation","arguments":{"operation":"place_order"}}}`,
	)
	text, _ := toolText(t, resps[0])
	var payload struct {
		Operations []map[string]any `json:"operations"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Operations) != 1 || payload.Operations[0]["write"] != true {
		t.Fatalf("place_order should be listed as a write op: %s", text)
	}
	for _, detail := range []string{"method", "path", "mutation"} {
		if _, exists := payload.Operations[0][detail]; exists {
			t.Fatalf("%s belongs in describe_operation, not list_operations: %s", detail, text)
		}
	}

	described, isErr := toolText(t, resps[1])
	if isErr {
		t.Fatalf("describe_operation failed: %s", described)
	}
	var operation struct {
		Method   string              `json:"method"`
		Path     string              `json:"path"`
		Mutation *ops.MutationPolicy `json:"mutation"`
	}
	if err := json.Unmarshal([]byte(described), &operation); err != nil {
		t.Fatal(err)
	}
	if operation.Method == "" || operation.Path == "" || operation.Mutation == nil ||
		operation.Mutation.RiskLevel != ops.MutationRiskFinancial ||
		operation.Mutation.AuthorizationMode != ops.MutationAuthorizationIntent ||
		operation.Mutation.RequiresFreshConfirmation {
		t.Fatalf("describe_operation lost write policy: %s", described)
	}
}

func TestUnfilteredListOperationsFitsWithoutOmission(t *testing.T) {
	for name, experiments := range map[string][]string{"default": nil, "paper trading": {"paper-trading"}} {
		t.Run(name, func(t *testing.T) {
			server := NewServer(nil, nil, Services{Experiments: experiments}, "test", "0.0.0")
			res, rerr := server.handleToolsCall(context.Background(), json.RawMessage(`{"name":"list_operations","arguments":{}}`))
			if rerr != nil {
				t.Fatal(rerr)
			}
			text := res.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
			var payload struct {
				Count      int              `json:"count"`
				Operations []map[string]any `json:"operations"`
			}
			if err := json.Unmarshal([]byte(text), &payload); err != nil {
				t.Fatal(err)
			}
			t.Logf("%d operations in %d bytes", payload.Count, len(text))
			if payload.Count != NewCatalog(experiments...).Count() || len(payload.Operations) != payload.Count {
				t.Fatalf("catalog was truncated: count=%d operations=%d bytes=%d", payload.Count, len(payload.Operations), len(text))
			}
			if strings.Contains(text, omittedKey) || len(text) > maxResultBytes {
				t.Fatalf("catalog should fit without omission: bytes=%d", len(text))
			}
			for _, op := range payload.Operations {
				if op["domain"] != nil || op["id"] == nil || op["summary"] == nil || op["category"] == nil {
					t.Fatalf("index item = %v", op)
				}
			}
		})
	}
}

func TestPaperOperationsRequireMCPExperimentOptIn(t *testing.T) {
	t.Parallel()
	stable := NewServer(nil, nil, Services{}, "test", "0.0.0")
	if _, ok := stable.catalog.Get("get_paper_trading_status"); ok {
		t.Fatal("paper operation leaked into default MCP catalog")
	}
	enabled := NewServer(nil, nil, Services{Experiments: []string{"paper-trading"}}, "test", "0.0.0")
	op, ok := enabled.catalog.Get("get_paper_trading_status")
	if !ok || op.Experimental != "paper-trading" {
		t.Fatalf("enabled MCP operation = %#v, found=%v", op, ok)
	}
	stableInstructions := strings.ToLower(stable.instructions)
	enabledInstructions := strings.ToLower(enabled.instructions)
	if strings.Contains(stableInstructions, "isolated paper") || !strings.Contains(enabledInstructions, "isolated paper") {
		t.Fatalf("instructions did not follow experiment gate: stable=%q enabled=%q", stable.instructions, enabled.instructions)
	}
}

func TestNewServerWiresOpenAPIIPManager(t *testing.T) {
	t.Parallel()
	routed := hybrid.New(tossclient.New(tossclient.Config{}), nil, hybrid.Policy{}, io.Discard)
	manager := openapiip.NewService(nil, nil)
	server := NewServer(nil, routed, Services{OpenAPIIP: manager}, "test", "0.0.0")
	if server.deps.OpenAPIIP != manager {
		t.Fatal("MCP server must preserve the injected Open API IP manager")
	}
}

func TestPlaceOrderPreviewDoesNotExecute(t *testing.T) {
	// No routes: a live POST would 404. Preview must not hit the network.
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_order","params":{"symbol":"AAPL","side":"buy","market":"us","quantity":1,"price":100,"currency_mode":"USD"}}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if isErr {
		t.Fatalf("preview should not error: %s", text)
	}
	var preview struct {
		Kind          string `json:"kind"`
		ConfirmToken  string `json:"confirm_token"`
		MutationReady bool   `json:"mutation_ready"`
	}
	if err := json.Unmarshal([]byte(text), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Kind != "place" || preview.ConfirmToken == "" {
		t.Fatalf("unexpected preview: %s", text)
	}
	if preview.MutationReady {
		t.Errorf("mutation_ready must be false when config disables trading")
	}
}

func TestConditionalOrderOperationsAreVisibleAndPreviewable(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{"query":"conditional"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_conditional_order","params":{"symbol":"005930","quantity":1,"expire_date":"`+time.Now().AddDate(0, 1, 0).Format("2006-01-02")+`","first_side":"BUY","first_trigger":70000,"first_order_price":69900}}}}`,
	)

	listText, listErr := toolText(t, resps[0])
	if listErr {
		t.Fatalf("list conditional operations: %s", listText)
	}
	var listed struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(listText), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Count != 5 {
		t.Fatalf("conditional operation count = %d, want 5: %s", listed.Count, listText)
	}

	previewText, previewErr := toolText(t, resps[1])
	if previewErr {
		t.Fatalf("conditional preview: %s", previewText)
	}
	var preview struct {
		Kind         string `json:"kind"`
		ConfirmToken string `json:"confirm_token"`
	}
	if err := json.Unmarshal([]byte(previewText), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Kind != "conditional_place" || preview.ConfirmToken == "" {
		t.Fatalf("unexpected conditional preview: %s", previewText)
	}
}

func TestCallOperationPreservesLargeJSONIntegerForValidation(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_order","params":{"symbol":"AAPL","side":"buy","price":9007199254740993}}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if !isErr || !strings.Contains(text, "precision loss") {
		t.Fatalf("large JSON integer must be rejected without rounding, got isError=%v text=%q", isErr, text)
	}
}

func TestPlaceOrderExecuteBlockedWhenDisabled(t *testing.T) {
	c := dummyClient(t, nil) // disabled policy (default)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_order","params":{"symbol":"AAPL","side":"buy","market":"us","quantity":1,"price":100,"currency_mode":"USD","execute":true,"confirm":"whatever"}}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if !isErr {
		t.Fatalf("execute with trading disabled must be an error, got: %s", text)
	}
}

func TestPlaceOrderExecuteSubmitsWhenEnabled(t *testing.T) {
	c := dummyClient(t, map[string]string{
		"/api/v1/accounts": `{"result":[{"accountNo":"123-45","accountSeq":7,"accountType":"BROKERAGE"}]}`,
		"/api/v1/orders":   `{"result":{"orderId":"ORD-777"}}`,
	})
	policy := config.Trading{Place: true, AllowLiveOrderActions: true}

	// Step 1: preview to obtain the confirm token.
	preResp := runServerPolicy(t, c, policy,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_order","params":{"symbol":"AAPL","side":"buy","market":"us","quantity":1,"price":100,"currency_mode":"USD"}}}}`,
	)
	preText, _ := toolText(t, preResp[0])
	var preview struct {
		ConfirmToken  string `json:"confirm_token"`
		MutationReady bool   `json:"mutation_ready"`
	}
	if err := json.Unmarshal([]byte(preText), &preview); err != nil {
		t.Fatal(err)
	}
	if !preview.MutationReady {
		t.Fatalf("mutation_ready should be true with enabling policy: %s", preText)
	}

	// Step 2: execute with the token.
	line := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_order","params":{"symbol":"AAPL","side":"buy","market":"us","quantity":1,"price":100,"currency_mode":"USD","execute":true,"confirm":"` + preview.ConfirmToken + `"}}}}`
	execResp := runServerPolicy(t, c, policy, line)
	execText, isErr := toolText(t, execResp[0])
	if isErr {
		t.Fatalf("execute with valid token should succeed: %s", execText)
	}
	if !strings.Contains(execText, "ORD-777") {
		t.Errorf("expected order id in result: %s", execText)
	}
}

func TestPlaceOrderExecuteWrongTokenFails(t *testing.T) {
	c := dummyClient(t, map[string]string{
		"/api/v1/accounts": `{"result":[{"accountNo":"123-45","accountSeq":7,"accountType":"BROKERAGE"}]}`,
		"/api/v1/orders":   `{"result":{"orderId":"ORD-777"}}`,
	})
	policy := config.Trading{Place: true, AllowLiveOrderActions: true}
	resps := runServerPolicy(t, c, policy,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"place_order","params":{"symbol":"AAPL","side":"buy","market":"us","quantity":1,"price":100,"currency_mode":"USD","execute":true,"confirm":"bad-token"}}}}`,
	)
	text, isErr := toolText(t, resps[0])
	if !isErr {
		t.Fatalf("execute with wrong confirm token must fail, got: %s", text)
	}
}

func TestUnknownMethodReturnsRPCError(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c, `{"jsonrpc":"2.0","id":9,"method":"does/not/exist"}`)
	if _, ok := resps[0]["error"]; !ok {
		t.Fatalf("want JSON-RPC error, got: %v", resps[0])
	}
	code := resps[0]["error"].(map[string]any)["code"].(float64)
	if int(code) != codeMethodNotFound {
		t.Errorf("code = %v, want %d", code, codeMethodNotFound)
	}
}

// TestToolResultCapsOversizedPayload verifies an oversized read (a synthetic
// dummy news briefing, well past maxResultBytes) comes back under the cap, still
// as valid JSON, and says out loud that items were dropped — a silent truncation
// would let the model read a partial list as complete.
func TestToolResultCapsOversizedPayload(t *testing.T) {
	items := make([]map[string]any, 0, 40)
	for i := 0; i < 40; i++ {
		news := make([]map[string]any, 0, 40)
		for j := 0; j < 40; j++ {
			news = append(news, map[string]any{
				"title":      strings.Repeat("더미 헤드라인 ", 6),
				"agencyName": "더미통신",
				"source":     "https://example.invalid/dummy",
				"createdAt":  "2026-01-01T00:00:00",
			})
		}
		items = append(items, map[string]any{
			"category": map[string]any{"type": "DUMMY_THEME", "keywords": []string{"더미", "합성"}},
			"news":     news,
		})
	}
	body, err := json.Marshal(map[string]any{"result": map[string]any{"createdAt": "2026-01-01T00:00:00", "items": items}})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	wts := tossclient.New(tossclient.Config{
		CertBaseURL: srv.URL,
		Session:     &session.Session{Cookies: map[string]string{"SESSION": "s"}},
	})
	resps := driveWTS(t, wts,
		initLine,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"news_briefing"}}}`,
	)
	res, _ := resps[1]["result"].(map[string]any)
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("unexpected tool error: %v", res)
	}
	content, _ := res["content"].([]any)
	text, _ := content[0].(map[string]any)["text"].(string)

	if len(text) > maxResultBytes {
		t.Errorf("result is %d bytes, want <= %d", len(text), maxResultBytes)
	}
	var decoded any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("capped result is not valid JSON: %v", err)
	}
	if !strings.Contains(text, omittedKey) || !strings.Contains(text, "items omitted") {
		t.Errorf("capped result must state that items were dropped, got %q", text[:200])
	}
}

// TestToolResultKeepsSmallPayload verifies a payload under the cap is passed
// through byte-for-byte (no placeholder, no reordering).
func TestToolResultKeepsSmallPayload(t *testing.T) {
	payload := map[string]any{"items": []any{map[string]any{"symbol": "005930"}, map[string]any{"symbol": "000660"}}}
	want, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	res, rerr := toolResult(payload, false)
	if rerr != nil {
		t.Fatalf("toolResult: %v", rerr)
	}
	got := res.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if got != string(want) {
		t.Errorf("small payload was modified:\n got %s\nwant %s", got, want)
	}
}

func TestToolResultPreservesLargeIntegerWhenTrimming(t *testing.T) {
	items := make([]any, 1000)
	for index := range items {
		items[index] = strings.Repeat("x", 100)
	}
	payload := map[string]any{
		"id":    int64(9007199254740993),
		"items": items,
	}
	res, rerr := toolResult(payload, false)
	if rerr != nil {
		t.Fatalf("toolResult: %v", rerr)
	}
	got := res.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(got, `"id":9007199254740993`) {
		t.Fatalf("large integer changed while trimming: %s", got[:min(len(got), 300)])
	}
	if !strings.Contains(got, omittedKey) {
		t.Fatalf("test payload did not exercise trimming: %s", got[:min(len(got), 300)])
	}
}

// orderRows builds dummy rows shaped like the order and stock lists that hit
// the cap in practice.
func orderRows(n int) []any {
	rows := make([]any, n)
	for i := range rows {
		rows[i] = map[string]any{
			"symbol": fmt.Sprintf("%06d", i), "name": "더미종목", "market": "KOSPI",
			"price": 12345, "change_rate": 0.0123, "volume": 987654,
		}
	}
	return rows
}

func resultText(t *testing.T, payload any) string {
	t.Helper()
	res, rerr := toolResult(payload, false)
	if rerr != nil {
		t.Fatalf("toolResult: %v", rerr)
	}
	text := res.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if len(text) > maxResultBytes {
		t.Fatalf("result is %d bytes, want <= %d", len(text), maxResultBytes)
	}
	return text
}

// A capped list must be as long as the cap allows, and a bigger input must not
// return fewer rows than a smaller one (2,500 rows used to come back empty).
func TestToolResultKeepsAsManyRowsAsFit(t *testing.T) {
	rowBytes, err := json.Marshal(orderRows(1)[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{100, 200, 300, 500, 1000, 2500, 10000} {
		text := resultText(t, map[string]any{"count": n, "stocks": orderRows(n)})
		var got struct {
			Stocks []map[string]any `json:"stocks"`
		}
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatal(err)
		}
		kept := len(got.Stocks)
		if marker := got.Stocks[kept-1]; marker[omittedKey] != nil {
			kept--
			if want := float64(n - kept); marker[omittedKey] != want {
				t.Errorf("%d rows: omitted count = %v, want %v", n, marker[omittedKey], want)
			}
			if spare := maxResultBytes - len(text); spare > len(rowBytes) {
				t.Errorf("%d rows: kept %d with %d bytes to spare, enough for another %d-byte row", n, kept, spare, len(rowBytes))
			}
		} else if kept != n {
			t.Errorf("%d rows: %d returned without an omission marker", n, kept)
		}
		t.Logf("%d rows: kept %d in %d bytes", n, kept, len(text))
	}
}

// One oversized row must lose its own nested rows, not disappear with them, and
// several big lists must all keep something.
func TestToolResultTrimsNestedAndParallelLists(t *testing.T) {
	var nested struct {
		Items []struct {
			Name string `json:"name"`
			Rows []any  `json:"rows"`
		} `json:"items"`
	}
	text := resultText(t, map[string]any{"items": []any{map[string]any{"name": "one", "rows": orderRows(2500)}}})
	if err := json.Unmarshal([]byte(text), &nested); err != nil {
		t.Fatal(err)
	}
	if len(nested.Items) != 1 || nested.Items[0].Name != "one" || len(nested.Items[0].Rows) < 100 {
		t.Errorf("nested rows were not kept: %.300s", text)
	}

	var parallel map[string][]any
	text = resultText(t, map[string]any{"a": orderRows(800), "b": orderRows(800), "c": orderRows(800)})
	if err := json.Unmarshal([]byte(text), &parallel); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c"} {
		if len(parallel[key]) < 20 {
			t.Errorf("list %q kept only %d rows", key, len(parallel[key]))
		}
	}
}

// Following next_cursor after a trimmed page skips the omitted rows, so the
// result has to say so and how to avoid it, and only when rows were omitted.
func TestTrimmedResultWarnsAboutNextCursor(t *testing.T) {
	blocks := func(rows int) []map[string]any {
		res, rerr := toolResult(map[string]any{"orders": orderRows(rows), "next_cursor": "dummy", "has_next": true}, false)
		if rerr != nil {
			t.Fatalf("toolResult: %v", rerr)
		}
		return res.(map[string]any)["content"].([]map[string]any)
	}
	if got := blocks(200); len(got) != 1 {
		t.Errorf("complete result carries advice: %v", got[1:])
	}
	got := blocks(1000)
	if len(got) != 2 {
		t.Fatalf("trimmed result has %d content blocks, want data and advice", len(got))
	}
	for _, want := range []string{"next_cursor", "skip", "smaller limit", "fields"} {
		if !strings.Contains(got[1]["text"].(string), want) {
			t.Errorf("advice does not mention %q: %s", want, got[1]["text"])
		}
	}
}

// Many small lists: markers must not eat the budget and blank the whole result.
func TestToolResultKeepsManySmallLists(t *testing.T) {
	payload := map[string]any{}
	for i := range 100 {
		payload[fmt.Sprintf("list%03d", i)] = orderRows(4)
	}
	if text := resultText(t, payload); strings.Contains(text, omittedResultKey) || !strings.Contains(text, `"symbol"`) {
		t.Fatalf("nothing survived: %.300s", text)
	}
}

func TestKeepableDoesNotTrustUpstreamOmissionLikeMap(t *testing.T) {
	t.Parallel()
	rows := []any{map[string]any{omittedKey: 999, "value": "upstream data"}}
	if got := keepable(rows); got != 1 {
		t.Fatalf("upstream map was mistaken for a private omission marker: got %d", got)
	}
	rows = append(rows, omittedItems{Count: 1, Note: "transport marker"})
	if got := keepable(rows); got != 1 {
		t.Fatalf("private omission marker was not recognized: got %d", got)
	}
}

func TestToolResultCapsLargeScalarPayload(t *testing.T) {
	payload := map[string]any{"body": strings.Repeat("x", maxResultBytes+1)}
	res, rerr := toolResult(payload, false)
	if rerr != nil {
		t.Fatalf("toolResult: %v", rerr)
	}
	got := res.(map[string]any)["content"].([]map[string]any)[0]["text"].(string)
	if len(got) > maxResultBytes {
		t.Fatalf("scalar result is %d bytes, want <= %d", len(got), maxResultBytes)
	}
	if !strings.Contains(got, omittedResultKey) {
		t.Fatalf("scalar omission must be explicit: %s", got[:min(len(got), 300)])
	}
}

// TestToolsCallNotificationExecutesNothing guards issue #13: an id-less
// tools/call must be ignored BEFORE dispatch — the backend must see zero
// requests even though the operation and params are valid.
func TestToolsCallNotificationExecutesNothing(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/token" {
			_, _ = w.Write([]byte(`{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`))
			return
		}
		calls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	c := official.New(official.Credentials{APIKey: "k", SecretKey: "s"},
		filepath.Join(t.TempDir(), "t.json"),
		official.WithBaseURL(srv.URL), official.WithHTTPClient(srv.Client()))
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"accounts"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"ping"}`,
	)
	if calls.Load() != 0 {
		t.Fatalf("notification must not reach any backend, got %d calls", calls.Load())
	}
	if len(resps) != 1 || resps[0]["id"].(float64) != 9 {
		t.Fatalf("only the ping should be answered, got %v", resps)
	}
}

// TestMalformedFrameReturnsParseError guards issue #13: an unparseable frame
// answers -32700 with a null id instead of leaving the host hanging.
func TestMalformedFrameReturnsParseError(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`{"jsonrpc":"2.0","id":1, BROKEN`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	)
	if len(resps) != 2 {
		t.Fatalf("want 2 responses (parse error + ping), got %d: %v", len(resps), resps)
	}
	errObj, ok := resps[0]["error"].(map[string]any)
	if !ok || errObj["code"].(float64) != -32700 {
		t.Fatalf("want -32700 parse error, got %v", resps[0])
	}
	if _, hasID := resps[0]["id"]; hasID && resps[0]["id"] != nil {
		t.Fatalf("parse error id must be null, got %v", resps[0]["id"])
	}
}

// TestHandleRecoversFromPanic guards issue #13: one bad handler must not take
// down the server process — the host gets -32603 and the loop continues.
func TestHandleRecoversFromPanic(t *testing.T) {
	var s *Server // nil receiver panics inside dispatch
	resp, ok := s.handle(context.Background(),
		[]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":"accounts"}}}`))
	if !ok {
		t.Fatal("panic must still produce a response for requests with an id")
	}
	if resp.Error == nil || resp.Error.Code != -32603 {
		t.Fatalf("want -32603 internal error, got %+v", resp)
	}
	var id float64
	if err := json.Unmarshal(resp.ID, &id); err != nil || id != 7 {
		t.Fatalf("panic response must echo id 7, got %s", string(resp.ID))
	}
}

// TestOversizedFrameIsRejected: a frame past the line cap gets -32700 and the
// server keeps serving the next line.
func TestOversizedFrameIsRejected(t *testing.T) {
	c := dummyClient(t, nil)
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":` + strings.Repeat(`"x",`, maxLineBytes) + `"y"}`
	resps := runServer(t, c, big, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(resps) != 2 {
		t.Fatalf("want 2 responses (oversize error + ping), got %d", len(resps))
	}
	errObj, ok := resps[0]["error"].(map[string]any)
	if !ok || errObj["code"].(float64) != -32700 {
		t.Fatalf("want -32700 for oversize frame, got %v", resps[0])
	}
}

// TestTrimKeepsNewestForAscendingCandles guards issue #13: chart candles
// (oldest-first) drop from the front so the newest bars survive; everything
// else keeps the status quo (drop tail).
func TestTrimKeepsNewestForAscendingCandles(t *testing.T) {
	row := func(ts string) map[string]any { return map[string]any{"time": ts, "close": 1.0} }
	ascending := []any{row("2026-03-11T09:00:00+09:00"), row("2026-03-11T09:01:00+09:00"), row("2026-03-11T09:02:00+09:00")}
	got := trim(ascending, 2, true)
	lastReal := got[len(got)-2].(map[string]any)
	if lastReal["time"] != "2026-03-11T09:02:00+09:00" {
		t.Fatalf("front trim must keep the newest tail, got %v", got)
	}
	got = trim(ascending, 2, false)
	if got[0].(map[string]any)["time"] != "2026-03-11T09:00:00+09:00" {
		t.Fatalf("tail trim must keep the head, got %v", got)
	}
	if _, ok := got[len(got)-1].(omittedItems); !ok {
		t.Fatalf("trim must end with an omission marker, got %v", got)
	}
	if !ascendingByTime(ascending) {
		t.Fatal("ascending candles must be detected")
	}
	descending := []any{row("2026-03-11T09:02:00+09:00"), row("2026-03-11T09:01:00+09:00"), row("2026-03-11T09:00:00+09:00")}
	if ascendingByTime(descending) {
		t.Fatal("newest-first candles must not drop from the front")
	}
}

// shrinkWith builds a payload with one oversized dated array under key, rows
// ascending by both `time` and `date`.
func shrinkWith(key string) []any {
	rows := make([]any, 0, 400)
	for i := range 400 {
		ts := fmt.Sprintf("2026-03-%02dT%02d:%02d:00+09:00", 1+i/96, (i/4)%24, (i%4)*15)
		rows = append(rows, map[string]any{"time": ts, "date": ts[:10], "title": strings.Repeat("x", 200)})
	}
	out := shrinkToCap(map[string]any{key: rows}).(map[string]any)[key].([]any)
	return out
}

// A non-candle dated array (e.g. a market calendar) over the cap must keep its
// head — the earliest, most relevant events — even when rows ascend by time.
func TestShrinkKeepsHeadForNonCandleDatedArray(t *testing.T) {
	got := shrinkWith("events")
	if _, ok := got[len(got)-1].(omittedItems); !ok {
		t.Fatal("expected the array to be trimmed")
	}
	if first := got[0].(map[string]any)["time"]; first != "2026-03-01T00:00:00+09:00" {
		t.Fatalf("non-candle array must keep the head, first row = %v", first)
	}
	got = shrinkWith("candles")
	if first := got[0].(map[string]any)["time"]; first == "2026-03-01T00:00:00+09:00" {
		t.Fatal("ascending candles must drop the oldest bars")
	}
}

// Valid JSON with the wrong shape is Invalid Request (-32600), not a parse error.
func TestWrongShapeFrameReturnsInvalidRequest(t *testing.T) {
	c := dummyClient(t, nil)
	resps := runServer(t, c,
		`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`,
		`{"jsonrpc":"2.0","id":3,"method":42}`,
	)
	if len(resps) != 2 {
		t.Fatalf("want 2 responses, got %d: %v", len(resps), resps)
	}
	for _, r := range resps {
		if errObj, ok := r["error"].(map[string]any); !ok || errObj["code"].(float64) != -32600 {
			t.Fatalf("want -32600 invalid request, got %v", r)
		}
	}
	if resps[1]["id"] != float64(3) {
		t.Fatalf("invalid request must echo a recoverable id, got %v", resps[1]["id"])
	}
}

// A request right at the line cap still works; the bounded reader only rejects
// what is past it.
func TestFrameAtCapIsServed(t *testing.T) {
	c := dummyClient(t, nil)
	head := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"`
	tail := `"}}`
	line := head + strings.Repeat("x", maxLineBytes-len(head)-len(tail)) + tail
	resps := runServer(t, c, line)
	if len(resps) != 1 || resps[0]["error"] != nil {
		t.Fatalf("frame at the cap must be served, got %v", resps)
	}
}

// A long-running server appends the update notice to a successful
// call_operation result as one extra text block; the payload block is intact.
func TestCallOperationAppendsUpdateNotice(t *testing.T) {
	s := NewServer(nil, nil, Services{}, "test", "0.0.0")
	s.SetUpdateNotice(func(context.Context) string { return "Update available: tossctl v9.9.9" })
	res, rerr := s.handleToolsCall(context.Background(), json.RawMessage(`{"name":"call_operation","arguments":{"operation":"auth_status"}}`))
	if rerr != nil {
		t.Fatal(rerr.Message)
	}
	content := res.(map[string]any)["content"].([]map[string]any)
	if len(content) != 2 || content[1]["text"] != "Update available: tossctl v9.9.9" {
		t.Fatalf("want payload + notice blocks, got %v", content)
	}
	if !json.Valid([]byte(content[0]["text"].(string))) {
		t.Fatalf("the payload block must stay valid JSON: %v", content[0]["text"])
	}
}

// Backends may be swapped while calls run; each call must see one whole set.
func TestSetBackendsDuringCalls(t *testing.T) {
	routed := hybrid.New(tossclient.New(tossclient.Config{}), nil, hybrid.Policy{}, io.Discard)
	trading := trading.NewService(config.Trading{}, nil)
	server := NewReadOnlyServer(nil, routed, Services{Trading: trading}, "test", "0.0.0")
	on := AuthStatus{WTS: BackendStatus{Connected: true}}
	server.SetBeforeCall(func() { server.SetBackends(routed, Services{Trading: trading}, on) })
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				server.SetAuthStatus(on)
				res, rerr := server.handleToolsCall(context.Background(), json.RawMessage(`{"name":"call_operation","arguments":{"operation":"auth_status"}}`))
				if rerr != nil || res.(map[string]any)["isError"] != false {
					t.Errorf("call failed: %v %v", res, rerr)
				}
			}
		})
	}
	wg.Wait()
	if server.callDeps().Trading != nil {
		t.Error("a read-only server must not regain a trading service")
	}
}
