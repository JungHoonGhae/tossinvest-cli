package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatusErrorShowsServerReason(t *testing.T) {
	t.Parallel()
	const prefix = "unexpected status 400 for /x"
	for name, tc := range map[string]struct{ body, want string }{
		"code and message": {`{"error":{"statusCode":400,"code":"invalid.period","message":"조회 기간이\n올바르지 않습니다"}}`, prefix + " (invalid.period: 조회 기간이 올바르지 않습니다)"},
		"code only":        {`{"error":{"code":"invalid.period"}}`, prefix + " (invalid.period)"},
		"message only":     {`{"error":{"message":"dummy failure"}}`, prefix + " (dummy failure)"},
		"top level":        {`{"code":"invalid.period","message":"dummy failure"}`, prefix + " (invalid.period: dummy failure)"},
		"error string":     {`{"error":"unsupported"}`, prefix + " (unsupported)"},
		"dates kept":       {`{"message":"2026-01-02 이후만 조회할 수 있습니다"}`, prefix + " (2026-01-02 이후만 조회할 수 있습니다)"},
		"empty":            {``, prefix},
		"html":             {`<html>dummy</html>`, prefix},
		"no known field":   {`{"error":{"accountNo":"9999999999"}}`, prefix},
		"embedded payload": {`{"message":"{\"accountNo\":\"9999999999\"}"}`, prefix},
		"unsafe code":      {`{"error":{"code":"user@example.invalid"}}`, prefix},
	} {
		t.Run(name, func(t *testing.T) {
			if got := newStatusError(400, "/x", []byte(tc.body)).Error(); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// All values are synthetic.
func TestStatusErrorDoesNotLeakBody(t *testing.T) {
	t.Parallel()
	body := `{"accountNo":"9999999999","error":{"code":"dummy.code","token":"sentinel-token",` +
		`"message":"계좌 999-99-999999 (9999999999) user@example.invalid ` + strings.Repeat("Ab1", 12) + ` \u001b[31m확인"}}`
	got := newStatusError(500, "/x", []byte(body)).Error()
	for _, leak := range []string{"999", "sentinel", "example", "Ab1Ab1", "\x1b"} {
		if strings.Contains(got, leak) {
			t.Errorf("leaks %q: %q", leak, got)
		}
	}
	if !strings.Contains(got, "dummy.code: 계좌 ***") {
		t.Errorf("expected code and masked message, got %q", got)
	}

	long := newStatusError(500, "", []byte(`{"message":"`+strings.Repeat("가 ", 500)+`"}`)).Error()
	if n := len([]rune(long)); n > 200 || !strings.HasSuffix(long, "…)") {
		t.Errorf("long message must be truncated, got %d runes", n)
	}
}

func TestAuthErrorStillOmitsServerReason(t *testing.T) {
	t.Parallel()
	for _, status := range []int{401, 403} {
		if got := newStatusError(status, "/x", []byte(`{"error":{"code":"dummy.code","message":"dummy"}}`)).Error(); strings.Contains(got, "dummy") {
			t.Errorf("status %d: auth errors must not carry the body, got %q", status, got)
		}
	}
}

func TestGetJSONErrorShowsServerReason(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid.symbol","message":"dummy failure"}}`)
	}))
	defer server.Close()

	c := New(Config{HTTPClient: server.Client(), APIBaseURL: server.URL, InfoBaseURL: server.URL, CertBaseURL: server.URL})
	err := c.getJSON(context.Background(), server.URL+"/x", &struct{}{})
	if err == nil || !strings.Contains(err.Error(), "(invalid.symbol: dummy failure)") {
		t.Fatalf("expected server reason, got %v", err)
	}
}
