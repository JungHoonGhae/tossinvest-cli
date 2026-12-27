package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// At 00:30 KST on January 1st a UTC host is still in the previous year.
func TestTaxOverseasDefaultsToKoreanYear(t *testing.T) {
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	t.Setenv("TOSSCTL_OPENAPI_KEY", "")
	t.Setenv("TOSSCTL_OPENAPI_SECRET", "")
	dir := t.TempDir()
	session := `{"provider":"test","cookies":{"SESSION":"dummy"},"headers":{"App-Version":"v1","Browser-Tab-Id":"dummy"},"retrieved_at":"2000-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(session), 0o600); err != nil {
		t.Fatal(err)
	}
	var sent strings.Builder
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent.WriteString(r.URL.String() + "\n")
		if r.URL.Path == "/api/v1/account/list" {
			return jsonResponse(r, 200, `{"result":{"primaryKey":"test-account","accountList":[]}}`), nil
		}
		return nil, fmt.Errorf("blocked %s", r.URL)
	})
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2000, 12, 31, 15, 30, 0, 0, time.UTC)))
		cmd := newRootCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"--config-dir", dir, "tax", "overseas"})
		_ = cmd.Execute() // the report itself is blocked; only the request matters
	})
	if !strings.Contains(sent.String(), "2001") || strings.Contains(sent.String(), "2000") {
		t.Errorf("requests = %q, want the Korean year", sent.String())
	}
}
