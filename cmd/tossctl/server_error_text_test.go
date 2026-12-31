package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The same failed official call through every surface. Every value is synthetic.
func TestOfficialErrorBodyIsNeverPrintedRaw(t *testing.T) {
	const requestID = "01HXYZABCDEFG123456789"
	long := strings.Repeat("Ab1", 12)
	body, err := json.Marshal(map[string]any{
		"holder": "Synthetic Holder",
		"error": map[string]any{
			"code": "invalid-request", "requestId": requestID, "accessToken": dummyToken,
			"message": "주문 조회 실패\n\x1b[2J" + dummyAccount + " nobody@example.invalid " + long + "\u202e",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	toss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			_, _ = io.WriteString(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
		case "/api/v1/accounts":
			_, _ = io.WriteString(w, `{"result":[{"accountNo":"000-00","accountSeq":7,"accountType":"BROKERAGE"}]}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(body)
		}
	}))
	defer toss.Close()

	read := []string{"orders", "official"}
	plain := runProcess(t, toss.URL, nil, read...)
	want := "Error: official: API error 400: invalid-request: 주문 조회 실패 [2J*** *** *** [requestId: " + requestID + "]\n"
	if plain != (processError{"", want, 1}) {
		t.Errorf("plain: got %q, want %q", plain.stderr, want)
	}
	mcpReply := stdioCall(t, toss.URL, callOperation("orders", ""))
	for name, text := range map[string]string{
		"plain":   plain.stderr,
		"json":    runProcess(t, toss.URL, []string{errorFormatEnv + "=json"}, read...).stderr,
		"ops":     runProcess(t, toss.URL, nil, "ops", "call", "orders").stderr,
		"mcp":     mcpReply,
		"openapi": runProcess(t, toss.URL, nil, "openapi", "test").stderr,
	} {
		if name != "openapi" && (!strings.Contains(text, "invalid-request: 주문 조회 실패") || !strings.Contains(text, requestID)) {
			t.Errorf("%s lost the code, message, or request id: %q", name, text)
		}
		for _, leak := range []string{dummyAccount, "example.invalid", long, dummyToken, "Synthetic Holder", "\x1b", `\u001b`, "\u202e", `\u202e`} {
			if strings.Contains(text, leak) {
				t.Errorf("%s leaks %q: %q", name, leak, text)
			}
		}
	}
}
