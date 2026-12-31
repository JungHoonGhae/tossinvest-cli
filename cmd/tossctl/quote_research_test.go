package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

func TestStockResearchCommandsAreReadOnly(t *testing.T) {
	for _, name := range []string{"news", "filings", "target-price"} {
		cmd, _, err := newRootCmd().Find([]string{"quote", name})
		if err != nil || cmd.Name() != name || cmd.Annotations["source"] != "wts" || cmd.Annotations["mutating"] != "" || cmd.Annotations["writes_state"] != "" {
			t.Errorf("%s: %+v, %v", name, cmd.Annotations, err)
		}
	}
}

func TestStockListCommandsRejectBadPages(t *testing.T) {
	for _, args := range [][]string{{"news", "000010", "--page", "0"}, {"filings", "000010", "--size", "21"}} {
		root := newRootCmd()
		root.SilenceErrors, root.SilenceUsage = true, true
		root.SetArgs(append([]string{"--config-dir", t.TempDir(), "quote"}, args...))
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), args[2]) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// Runs the real binary path against a fake backend with a dummy session.
func TestQuoteTargetPriceProcess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/stock-infos/consensus/A000010" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"result":{"targetPrice":{"stockCode":"A000010","mean":1500,"high":2000,"low":1100,"currency":"KRW"},"pointDate":"2026-01-03","pastClosePrices":[]}}`)
	}))
	defer server.Close()
	cmd := cliProcess(t, server.URL, "", "quote", "target-price", "000010", "--output", "json")
	dir := cmd.Args[2]
	if err := session.WriteFile(filepath.Join(dir, "session.json"), &session.Session{Provider: "dummy", Cookies: map[string]string{"SESSION": "dummy"}}); err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		TargetPrice struct{ Mean float64 } `json:"target_price"`
	}
	if err := json.Unmarshal(out, &got); err != nil || got.TargetPrice.Mean != 1500 {
		t.Fatalf("output = %s, %v", out, err)
	}
}
