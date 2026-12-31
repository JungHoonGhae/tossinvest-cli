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

// Tables and error messages must agree on which characters are unsafe to print.
func TestPrintableText(t *testing.T) {
	for in, want := range map[string]string{
		"가\x1b]52;c;AA\a나\r\n다\t\u009b1A\u2028\u2029": "가 ]52;c;AA 나  다  1A  ",
		"승\u202e인\u2066됨\u200b\ufeff\u00ad":           "승인됨", // no width: dropped, not spaced
		"👨‍👩‍👧 ❤️ 　\u00a0é":                           "👨‍👩‍👧 ❤️ 　\u00a0é",
	} {
		if got := PrintableText(in); got != want {
			t.Errorf("PrintableText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestServerMessageCleansBeforeMasking(t *testing.T) {
	for in, want := range map[string]string{
		"사유\x1b[31m\n 두 줄\u202e":       "사유 [31m 두 줄",
		"계좌 1234\u202e5678\u200b90 오류": "계좌 *** 오류", // hidden characters must not split a number
		"\u200b{\"a\":1}":              "",
		"주문 👨‍👩‍👧 불가":                  "주문 👨‍👩‍👧 불가",
	} {
		if got := ServerMessage(in); got != want {
			t.Errorf("ServerMessage(%q) = %q, want %q", in, got, want)
		}
	}
}
