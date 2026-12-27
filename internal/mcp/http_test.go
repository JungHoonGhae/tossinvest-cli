package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

const testHTTPToken = "test-token-0123456789-0123456789-abcdef"

func newTestHTTPHandler(t *testing.T, routes map[string]string, opts HTTPOptions) *httpHandler {
	t.Helper()
	client := dummyClient(t, routes)
	// Trading is fully enabled on purpose: remote access must stay read-only anyway.
	policy := config.Trading{Place: true, Sell: true, Cancel: true, Amend: true, Conditional: true, AllowLiveOrderActions: true}
	s := NewReadOnlyServer(client, nil, Services{
		Trading:     trading.NewService(policy, OfficialBroker{Client: client}),
		Experiments: []string{featuregate.PaperTrading},
	}, "test", "0.0.0")
	opts.Token = testHTTPToken
	h, err := newHTTPHandler(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func legacyRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/mcp", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testHTTPToken)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	return r
}

func modernRequest(method, params string) *http.Request {
	if params != "" {
		params += ","
	}
	r := legacyRequest(`{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{` + params +
		`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`)
	r.Header.Set("MCP-Protocol-Version", modernVersion)
	r.Header.Set("Mcp-Method", method)
	return r
}

func serve(h http.Handler, r *http.Request) (int, http.Header, string) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code, rec.Header(), rec.Body.String()
}

func decodeRPC(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decoding %q: %v", body, err)
	}
	return m
}

func callBody(operation, params string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_operation","arguments":{"operation":%q,"params":%s}}}`, operation, params)
}

func TestHTTPRequestGuards(t *testing.T) {
	h := newTestHTTPHandler(t, nil, HTTPOptions{
		AllowedHosts: []string{"mcp.example.com"}, AllowedOrigins: []string{"https://app.example.com"},
	})
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for name, tc := range map[string]struct {
		edit func(*http.Request)
		want int
	}{
		"valid":                      {func(*http.Request) {}, 200},
		"no token":                   {func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		"wrong token":                {func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testHTTPToken+"x") }, 401},
		"token prefix":               {func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testHTTPToken[:20]) }, 401},
		"empty bearer":               {func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") }, 401},
		"basic scheme":               {func(r *http.Request) { r.Header.Set("Authorization", "Basic "+testHTTPToken) }, 401},
		"two authorization headers":  {func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+testHTTPToken) }, 401},
		"token in query only":        {func(r *http.Request) { r.Header.Del("Authorization"); r.URL.RawQuery = "access_token=" + testHTTPToken }, 401},
		"localhost":                  {func(r *http.Request) { r.Host = "localhost:9000" }, 200},
		"allowed tunnel host":        {func(r *http.Request) { r.Host = "MCP.example.com" }, 200},
		"rebound host":               {func(r *http.Request) { r.Host = "evil.example:8765" }, 403},
		"allowed host as subdomain":  {func(r *http.Request) { r.Host = "mcp.example.com.evil.example" }, 403},
		"empty host":                 {func(r *http.Request) { r.Host = "" }, 403},
		"forwarded host is ignored":  {func(r *http.Request) { r.Host = "evil.example"; r.Header.Set("X-Forwarded-Host", "127.0.0.1") }, 403},
		"allowed origin":             {func(r *http.Request) { r.Header.Set("Origin", "https://app.example.com") }, 200},
		"foreign origin":             {func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, 403},
		"loopback origin":            {func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:8765") }, 403},
		"null origin":                {func(r *http.Request) { r.Header.Set("Origin", "null") }, 403},
		"origin with another scheme": {func(r *http.Request) { r.Header.Set("Origin", "http://app.example.com") }, 403},
		"second origin foreign": {func(r *http.Request) {
			r.Header["Origin"] = []string{"https://app.example.com", "https://evil.example"}
		}, 403},
		"GET":              {func(r *http.Request) { r.Method = http.MethodGet }, 405},
		"DELETE":           {func(r *http.Request) { r.Method = http.MethodDelete }, 405},
		"other path":       {func(r *http.Request) { r.URL.Path = "/" }, 404},
		"text body":        {func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		"oversized body":   {func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", maxLineBytes+1))) }, 413},
		"no version":       {func(r *http.Request) { r.Header.Del("MCP-Protocol-Version") }, 400},
		"unserved version": {func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", "2024-11-05") }, 400},
	} {
		t.Run(name, func(t *testing.T) {
			r := legacyRequest(ping)
			tc.edit(r)
			status, header, body := serve(h, r)
			if status != tc.want {
				t.Fatalf("status = %d, want %d (%s)", status, tc.want, body)
			}
			if strings.Contains(body+fmt.Sprint(header), testHTTPToken[:20]) {
				t.Fatal("the token must never be echoed")
			}
			if status == 401 && header.Get("WWW-Authenticate") == "" {
				t.Error("401 needs WWW-Authenticate")
			}
			if header.Get("Cache-Control") != "no-store" {
				t.Error("account data must not be cached")
			}
		})
	}
}

func TestHTTPRejectsUnsafeSetup(t *testing.T) {
	readOnly := NewReadOnlyServer(nil, nil, Services{}, "test", "0.0.0")
	if _, err := newHTTPHandler(NewServer(nil, nil, Services{}, "test", "0.0.0"), HTTPOptions{Token: testHTTPToken}); err == nil {
		t.Error("a writable server must not be served over HTTP")
	}
	for _, token := range []string{"", "short-secret", strings.Repeat("a", 40) + " b", strings.Repeat("a", 40) + "\n"} {
		_, err := newHTTPHandler(readOnly, HTTPOptions{Token: token})
		if err == nil {
			t.Errorf("token of length %d must be refused", len(token))
		} else if token != "" && strings.Contains(err.Error(), token) {
			t.Error("the error must not repeat the token")
		}
	}
	for _, host := range []string{"", "*", "*.example.com", "https://mcp.example.com", "mcp.example.com:443", "mcp.example.com/x", "u@mcp.example.com"} {
		if _, err := newHTTPHandler(readOnly, HTTPOptions{Token: testHTTPToken, AllowedHosts: []string{host}}); err == nil {
			t.Errorf("allowed host %q must be refused", host)
		}
	}
	for _, origin := range []string{"", "*", "null", "app.example.com", "https://*.example.com", "https://app.example.com/", "file://x"} {
		if _, err := newHTTPHandler(readOnly, HTTPOptions{Token: testHTTPToken, AllowedOrigins: []string{origin}}); err == nil {
			t.Errorf("allowed origin %q must be refused", origin)
		}
	}
}

// Every state-changing operation in the registry — orders, settings, local
// history, paper trading, and their aliases — must be absent and refused.
func TestHTTPExposesOnlyReads(t *testing.T) {
	h := newTestHTTPHandler(t, map[string]string{"/api/v1/orders": `{"result":{"orderId":"ORD-777"}}`}, HTTPOptions{})
	_, _, body := serve(h, legacyRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_operations","arguments":{}}}`))
	text, _ := toolText(t, decodeRPC(t, body))
	var listed struct {
		Operations []ops.OperationListItem `json:"operations"`
	}
	if err := json.Unmarshal([]byte(text), &listed); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, item := range listed.Operations {
		names[item.ID] = true
	}
	writes, reads := 0, 0
	for _, op := range NewCatalog(featuregate.PaperTrading).List("", 0) {
		if !op.Write && op.Mutation == nil {
			reads++
			if !names[op.ID] {
				t.Errorf("read %s is missing", op.ID)
			}
			continue
		}
		writes++
		if names[op.ID] {
			t.Errorf("write %s is listed", op.ID)
		}
		for _, id := range append([]string{op.ID}, op.Aliases...) {
			for _, params := range []string{`{}`, `{"execute":true,"confirm":"x"}`} {
				_, _, body := serve(h, legacyRequest(callBody(id, params)))
				text, isErr := toolText(t, decodeRPC(t, body))
				if !isErr || !strings.Contains(text, "not available on this read-only server") {
					t.Errorf("%s %s was not refused: %s", id, params, text)
				}
			}
			_, _, body := serve(h, legacyRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"describe_operation","arguments":{"operation":"`+id+`"}}}`))
			if _, isErr := toolText(t, decodeRPC(t, body)); !isErr {
				t.Errorf("%s must not be described", id)
			}
		}
	}
	if writes == 0 || reads == 0 {
		t.Fatalf("registry sanity: %d writes, %d reads", writes, reads)
	}
}

func TestHTTPLegacyHandshakeAndRead(t *testing.T) {
	h := newTestHTTPHandler(t, map[string]string{
		"/api/v1/accounts": `{"result":[{"accountNo":"000-00","accountSeq":7,"accountType":"BROKERAGE"}]}`,
	}, HTTPOptions{})
	for requested, want := range map[string]string{"2025-06-18": "2025-06-18", "2025-11-25": "2025-11-25", "2024-11-05": "2025-11-25"} {
		r := legacyRequest(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"` + requested + `","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`)
		r.Header.Del("MCP-Protocol-Version")
		status, _, body := serve(h, r)
		result, _ := decodeRPC(t, body)["result"].(map[string]any)
		if status != 200 || result["protocolVersion"] != want {
			t.Errorf("initialize %s: status %d, result %v", requested, status, result)
		}
		if !strings.Contains(fmt.Sprint(result["instructions"]), "Read-only") {
			t.Error("instructions must say the server is read-only")
		}
	}
	status, _, body := serve(h, legacyRequest(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if status != 202 || body != "" {
		t.Errorf("notification: %d %q", status, body)
	}
	status, _, body = serve(h, legacyRequest(callBody("accounts", `{}`)))
	if text, isErr := toolText(t, decodeRPC(t, body)); status != 200 || isErr || !strings.Contains(text, "BROKERAGE") {
		t.Errorf("read: %d %s", status, body)
	}
}

func TestHTTPModernRevision(t *testing.T) {
	h := newTestHTTPHandler(t, map[string]string{
		"/api/v1/accounts": `{"result":[{"accountNo":"000-00","accountSeq":7,"accountType":"BROKERAGE"}]}`,
	}, HTTPOptions{})
	const call = `"name":"call_operation","arguments":{"operation":"accounts"}`

	status, _, body := serve(h, modernRequest("server/discover", ""))
	result, _ := decodeRPC(t, body)["result"].(map[string]any)
	if status != 200 || result["resultType"] != "complete" || result["cacheScope"] != "private" || result["ttlMs"] != 0.0 ||
		fmt.Sprint(result["supportedVersions"]) != "[2026-07-28 2025-11-25 2025-06-18]" {
		t.Errorf("discover: %d %s", status, body)
	}
	status, _, body = serve(h, modernRequest("tools/list", ""))
	result, _ = decodeRPC(t, body)["result"].(map[string]any)
	if tools, _ := result["tools"].([]any); status != 200 || len(tools) != 3 || result["resultType"] != "complete" {
		t.Errorf("tools/list: %d %s", status, body)
	}
	for _, name := range []string{"call_operation", "=?base64?" + base64.StdEncoding.EncodeToString([]byte("call_operation")) + "?="} {
		r := modernRequest("tools/call", call)
		r.Header.Set("Mcp-Name", name)
		status, _, body = serve(h, r)
		if text, isErr := toolText(t, decodeRPC(t, body)); status != 200 || isErr || !strings.Contains(text, "BROKERAGE") {
			t.Errorf("tools/call: %d %s", status, body)
		}
	}

	for name, tc := range map[string]struct {
		request *http.Request
		edit    func(*http.Request)
		status  int
		code    float64
	}{
		"missing Mcp-Name":    {modernRequest("tools/call", call), func(*http.Request) {}, 400, codeHeaderMismatch},
		"wrong Mcp-Name":      {modernRequest("tools/call", call), func(r *http.Request) { r.Header.Set("Mcp-Name", "list_operations") }, 400, codeHeaderMismatch},
		"missing Mcp-Method":  {modernRequest("tools/list", ""), func(r *http.Request) { r.Header.Del("Mcp-Method") }, 400, codeHeaderMismatch},
		"wrong Mcp-Method":    {modernRequest("tools/list", ""), func(r *http.Request) { r.Header.Set("Mcp-Method", "tools/call") }, 400, codeHeaderMismatch},
		"header/meta version": {modernRequest("tools/list", ""), func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", "2025-11-25") }, 400, codeHeaderMismatch},
		"no _meta":            {legacyRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", modernVersion) }, 400, codeHeaderMismatch},
		"unknown method":      {modernRequest("resources/list", ""), func(*http.Request) {}, 404, codeMethodNotFound},
		"future version": {legacyRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2099-01-01"}}}`),
			func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", "2099-01-01") }, 400, codeUnsupportedVersion},
	} {
		t.Run(name, func(t *testing.T) {
			tc.edit(tc.request)
			status, _, body := serve(h, tc.request)
			rpcErr, _ := decodeRPC(t, body)["error"].(map[string]any)
			if status != tc.status || rpcErr["code"] != tc.code {
				t.Fatalf("got %d %s, want %d with code %v", status, body, tc.status, tc.code)
			}
		})
	}
}

func TestHTTPRejectsMalformedMessages(t *testing.T) {
	h := newTestHTTPHandler(t, nil, HTTPOptions{})
	for _, body := range []string{``, `{`, `[]`, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, `{"id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`, `{"jsonrpc":"2.0","id":{},"method":"ping"}`, `{"jsonrpc":"2.0","id":1,"result":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":[]}`} {
		if status, _, got := serve(h, legacyRequest(body)); status != 400 {
			t.Errorf("%q: status %d %s", body, status, got)
		}
	}
}

// A call that cannot start before the deadline is answered, not queued forever.
func TestHTTPCallTimeout(t *testing.T) {
	h := newTestHTTPHandler(t, nil, HTTPOptions{})
	h.timeout = 20 * time.Millisecond
	h.slot <- struct{}{}
	if status, _, body := serve(h, legacyRequest(callBody("accounts", `{}`))); status != 503 {
		t.Fatalf("status %d %s", status, body)
	}
	<-h.slot
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, body := serve(h, legacyRequest(callBody("accounts", `{}`)).WithContext(ctx))
	if strings.Contains(body, "BROKERAGE") {
		t.Fatalf("a disconnected client's call must not complete: %s", body)
	}
}
