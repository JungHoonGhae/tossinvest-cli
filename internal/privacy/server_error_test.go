package privacy

import (
	"strings"
	"testing"
)

// Every value is synthetic.
func TestServerError(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"request id":         {`{"error":{"code":"a-b","message":"사유","requestId":"01HXYZABCDEFG123456789"}}`, "a-b: 사유 [requestId: 01HXYZABCDEFG123456789]"},
		"request id only":    {`{"error":{"requestId":"req-1"}}`, "[requestId: req-1]"},
		"digits are no id":   {`{"error":{"code":"a-b","requestId":"999-99-999999"}}`, "a-b"},
		"unsafe request id":  {`{"error":{"code":"a-b","requestId":"x\u001b[2J"}}`, "a-b"},
		"oauth":              {`{"error":"invalid_client","error_description":"dummy failure"}`, "invalid_client: dummy failure"},
		"plain text dropped": {"not found 9999999999", ""},
	} {
		if got := ServerError(tc.body); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestErrorTextKeepsOnlyAShownRequestID(t *testing.T) {
	const id = "[requestId: 550e8400-e29b-41d4-a716-446655440000]"
	got := ErrorText("order 99999999 failed: a-b " + id + " token=abc")
	if got != "order *** failed: a-b "+id+" token=***" {
		t.Errorf("got %q", got)
	}
	if got := ServerMessage("[requestId: 9999999999]"); strings.Contains(got, "9999") {
		t.Errorf("a server message must not borrow the exemption: %q", got)
	}
}
