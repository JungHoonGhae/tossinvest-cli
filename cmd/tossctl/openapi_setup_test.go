package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
)

// Dummy key material only.
const setupTestKey = "tsck_live_DUMMYKEY0000000000000"

func TestClassifyKeySetup(t *testing.T) {
	ok := &probeResult{OK: true}
	ipBlocked := &probeResult{ErrorKind: "ip_not_allowed"}
	badSecret := &probeResult{ErrorKind: "auth"}
	same := &official.Credentials{APIKey: setupTestKey, SecretKey: "s"}
	other := &official.Credentials{APIKey: "tsck_live_OTHER", SecretKey: "s"}
	cases := []struct {
		name   string
		server string
		local  *official.Credentials
		probe  *probeResult
		want   keySetupState
	}{
		{"no key at Toss", "", same, ok, keyMissing},
		{"saved key works", setupTestKey, same, ok, keyConnected},
		{"saved key, IP blocked", setupTestKey, same, ipBlocked, keyConnectedIP},
		{"saved key, wrong secret", setupTestKey, same, badSecret, keyServerOnly},
		{"nothing saved", setupTestKey, nil, nil, keyServerOnly},
		{"another key saved", setupTestKey, other, nil, keyServerOnly},
	}
	for _, tc := range cases {
		if got := classifyKeySetup(tc.server, tc.local, tc.probe); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

type fakeIssueClient struct {
	statuses []string
	calls    int
	started  int
	issued   tossclient.IssuedOpenAPIKey
}

func (f *fakeIssueClient) OpenAPIClientInfo(context.Context) (tossclient.OpenAPIClientInfo, error) {
	return tossclient.OpenAPIClientInfo{}, nil
}
func (f *fakeIssueClient) OpenAPIKeyTerms(context.Context) ([]tossclient.OpenAPITerm, error) {
	return nil, nil
}
func (f *fakeIssueClient) StartOpenAPIKeyIssue(context.Context, tossclient.OpenAPIIssueKind) error {
	f.started++
	return nil
}
func (f *fakeIssueClient) OpenAPIKeyIssueStatus(context.Context, tossclient.OpenAPIIssueKind) (tossclient.ExtensionStatus, error) {
	i := f.calls
	f.calls++
	if i >= len(f.statuses) {
		i = len(f.statuses) - 1
	}
	if f.statuses[i] == "ERR" {
		return tossclient.ExtensionStatus{}, errors.New("transient")
	}
	return tossclient.ExtensionStatus{Status: f.statuses[i]}, nil
}
func (f *fakeIssueClient) CompleteOpenAPIKeyIssue(context.Context, tossclient.OpenAPIIssueKind) (tossclient.IssuedOpenAPIKey, error) {
	return f.issued, nil
}

func TestWaitForKeyIssueApproval(t *testing.T) {
	ctx := context.Background()
	approved := &fakeIssueClient{statuses: []string{"REQUESTED", "ERR", "COMPLETED"}}
	if err := waitForKeyIssueApproval(ctx, approved, tossclient.OpenAPIReissue, time.Second, time.Millisecond); err != nil {
		t.Fatalf("approval after a transient error must succeed, got %v", err)
	}
	rejected := &fakeIssueClient{statuses: []string{"REQUESTED", "EXPIRED"}}
	if err := waitForKeyIssueApproval(ctx, rejected, tossclient.OpenAPIReissue, time.Second, time.Millisecond); !errors.Is(err, errKeyIssueRejected) {
		t.Fatalf("want rejected, got %v", err)
	}
	pending := &fakeIssueClient{statuses: []string{"REQUESTED"}}
	if err := waitForKeyIssueApproval(ctx, pending, tossclient.OpenAPIReissue, 20*time.Millisecond, time.Millisecond); !errors.Is(err, errKeyIssueTimeout) {
		t.Fatalf("want timeout, got %v", err)
	}
}

// An issued pair is saved even when the connection check fails: Toss never
// shows the secret again. The stale token cache is dropped.
func TestSaveIssuedCredentialsKeepsThePairAndDropsTheTokenCache(t *testing.T) {
	dir := t.TempDir()
	credFile := filepath.Join(dir, "openapi-credentials.json")
	tokenFile := filepath.Join(dir, "openapi-token.json")
	if err := os.WriteFile(tokenFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	creds := official.Credentials{APIKey: setupTestKey, SecretKey: "tssk_live_DUMMYSECRET000000000"}
	if err := saveIssuedCredentials(&out, creds, credFile, tokenFile, probeResult{ErrorKind: "server_error", Message: "down"}); err != nil {
		t.Fatal(err)
	}
	saved, err := official.LoadCredentials(func(string) string { return "" }, credFile)
	if err != nil || saved == nil || saved.APIKey != creds.APIKey || saved.SecretKey != creds.SecretKey {
		t.Fatalf("issued pair must be saved, got %+v, %v", saved, err)
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("token cache must be dropped, stat err=%v", err)
	}
	if bytes.Contains(out.Bytes(), []byte("DUMMYSECRET")) {
		t.Fatalf("the secret must never be printed: %q", out.String())
	}
}

// Toss shows a new secret once: it must be on disk before the connection check
// starts, so an interrupted check cannot lose it.
func TestCompleteKeyIssueSavesBeforeVerifying(t *testing.T) {
	dir := t.TempDir()
	credFile := filepath.Join(dir, "openapi-credentials.json")
	tokenFile := filepath.Join(dir, "openapi-token.json")
	issued := tossclient.IssuedOpenAPIKey{APIKey: setupTestKey, SecretKey: "tssk_live_DUMMYSECRET000000000"}

	var requests, savedFirst atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		saved, err := official.LoadCredentials(func(string) string { return "" }, credFile)
		if err == nil && saved != nil && saved.SecretKey == issued.SecretKey {
			savedFirst.Add(1)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	var out bytes.Buffer
	err := completeKeyIssue(context.Background(), &out, &fakeIssueClient{issued: issued}, tossclient.OpenAPIReissue, credFile, tokenFile, official.WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() == 0 || savedFirst.Load() != requests.Load() {
		t.Fatalf("the pair must be saved before any verification request: %d of %d saw it", savedFirst.Load(), requests.Load())
	}
	if bytes.Contains(out.Bytes(), []byte("DUMMYSECRET")) {
		t.Fatal("the secret must never be printed")
	}
}

// Issuing (and revoking the old key) must not start when the result could not
// be saved.
func TestIssueOpenAPIKeyStopsWhenCredentialsCannotBeSaved(t *testing.T) {
	dir := t.TempDir()
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	isADir := filepath.Join(dir, "openapi-credentials.json")
	if err := os.Mkdir(isADir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, credFile := range []string{filepath.Join(notADir, "openapi-credentials.json"), isADir} {
		c := &fakeIssueClient{statuses: []string{"COMPLETED"}}
		var out bytes.Buffer
		err := issueOpenAPIKey(context.Background(), &out, c, tossclient.OpenAPIReissue, "old", credFile, filepath.Join(dir, "token.json"))
		if err == nil || c.started != 0 {
			t.Fatalf("%s: want an error before the request, got err=%v started=%d", credFile, err, c.started)
		}
		if out.Len() != 0 {
			t.Fatalf("%s: must stop before showing the terms, got %q", credFile, out.String())
		}
	}
}

// The writability check leaves an existing credentials file alone and cleans up.
func TestCheckCredentialsWritableLeavesFilesAlone(t *testing.T) {
	dir := t.TempDir()
	credFile := filepath.Join(dir, "openapi-credentials.json")
	if err := os.WriteFile(credFile, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkCredentialsWritable(credFile); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(credFile); err != nil || string(data) != "existing" {
		t.Fatalf("existing credentials changed: %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the check must leave nothing behind: %v, %v", entries, err)
	}
}

func TestPhoneLoginValidationAndEnvPath(t *testing.T) {
	if _, err := newPhoneLogin("홍길동", "900230", "01000000000"); err == nil {
		t.Fatal("an impossible birth date (Feb 30) must be rejected")
	}
	if _, err := newPhoneLogin("홍길동", "900101", "02-123-4567"); err == nil {
		t.Fatal("a landline must be rejected")
	}
	login, err := newPhoneLogin(" 홍길동 ", "900101", "010-0000-0000")
	if err != nil || login.Name != "홍길동" || login.Number != "01000000000" {
		t.Fatalf("want trimmed name and digits-only phone, got %+v, %v", login, err)
	}
	// Tests run without a TTY: the environment path is the one exercised.
	env := map[string]string{envLoginName: "홍길동", envLoginBirth: "900101", envLoginPhone: "01000000000"}
	got, ok, err := resolvePhoneLogin(&bytes.Buffer{}, func(k string) string { return env[k] })
	if err != nil || !ok || got.Birth != "900101" {
		t.Fatalf("env path: %+v, %v, %v", got, ok, err)
	}
	if _, _, err := resolvePhoneLogin(&bytes.Buffer{}, func(string) string { return "" }); err == nil {
		t.Fatal("missing env must explain how to provide the details")
	}
}
