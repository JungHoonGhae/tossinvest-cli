package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

func TestOrderItemsLabels(t *testing.T) {
	t.Parallel()

	items := orderItems([]domain.Order{
		{ID: "O1", Symbol: "005930", Name: "삼성전자", Side: "sell", Quantity: 1, Price: 1100, OrderDate: "2026-06-27"},
	})
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d: %+v", len(items), items)
	}
	if items[0].ID != "O1" {
		t.Fatalf("expected ID O1, got %q", items[0].ID)
	}
	if !strings.Contains(items[0].Label, "삼성전자") {
		t.Fatalf("label missing Name: %q", items[0].Label)
	}
	if !strings.Contains(items[0].Label, "1100") {
		t.Fatalf("label missing Price: %q", items[0].Label)
	}
}

func TestOrderItemsEmptyName(t *testing.T) {
	t.Parallel()

	// When Name is empty, Symbol should appear in the label.
	items := orderItems([]domain.Order{
		{ID: "O2", Symbol: "TSLA", Side: "buy", Quantity: 2, Price: 250.5, OrderDate: "2026-06-27"},
	})
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if !strings.Contains(items[0].Label, "TSLA") {
		t.Fatalf("label missing Symbol when Name empty: %q", items[0].Label)
	}
}

func TestOrderItemsLargePriceNotScientific(t *testing.T) {
	t.Parallel()

	// Large prices must render in plain decimal, never scientific notation.
	items := orderItems([]domain.Order{
		{ID: "O3", Symbol: "005930", Name: "삼성전자", Side: "buy", Quantity: 10, Price: 2700000, OrderDate: "2026-06-27"},
	})
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if strings.Contains(items[0].Label, "e+") {
		t.Fatalf("label should not use scientific notation: %q", items[0].Label)
	}
	if !strings.Contains(items[0].Label, "2700000") {
		t.Fatalf("label should contain plain price 2700000: %q", items[0].Label)
	}
}

func TestOrderItemsEmpty(t *testing.T) {
	t.Parallel()

	items := orderItems(nil)
	if len(items) != 0 {
		t.Fatalf("expected empty slice, got %+v", items)
	}
}

// TestOrderCancelNonTTYError checks that `order cancel` with no --order-id
// and a non-TTY stdin returns a clean error without blocking.
func TestOrderCancelNonTTYError(t *testing.T) {
	// Not parallel: temporarily replaces os.Stdin.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = old
		r.Close()
	})

	opts := &rootOptions{}
	cmd := newOrderCancelCmd(opts)
	gotErr := cmd.RunE(cmd, nil)
	if gotErr == nil {
		t.Fatal("expected error for missing --order-id in non-TTY mode, got nil")
	}
	if !strings.Contains(gotErr.Error(), "order-id") {
		t.Fatalf("error should mention order-id, got: %v", gotErr)
	}
}

// TestOrderAmendNonTTYError checks that `order amend` with no --order-id
// and a non-TTY stdin returns a clean error without blocking.
func TestOrderAmendNonTTYError(t *testing.T) {
	// Not parallel: temporarily replaces os.Stdin.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = old
		r.Close()
	})

	opts := &rootOptions{}
	cmd := newOrderAmendCmd(opts)
	gotErr := cmd.RunE(cmd, nil)
	if gotErr == nil {
		t.Fatal("expected error for missing --order-id in non-TTY mode, got nil")
	}
	if !strings.Contains(gotErr.Error(), "order-id") {
		t.Fatalf("error should mention order-id, got: %v", gotErr)
	}
}

// TestOrderShowNonTTYNoArgsError checks that `order show` with no argument
// and a non-TTY stdin returns a clean error without blocking.
func TestOrderShowNonTTYNoArgsError(t *testing.T) {
	// Not parallel: temporarily replaces os.Stdin.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = old
		r.Close()
	})

	opts := &rootOptions{}
	cmd := newOrderShowCmd(opts)
	gotErr := cmd.RunE(cmd, []string{}) // no args
	if gotErr == nil {
		t.Fatal("expected error for missing arg in non-TTY mode, got nil")
	}
	if !strings.Contains(gotErr.Error(), "order-id") {
		t.Fatalf("error should mention order-id, got: %v", gotErr)
	}
}

// `--type` defaults to "limit"; an unflagged `--fractional` preview must not
// trip NormalizePlace's explicit fractional+limit rejection (place already
// handled this; preview did not, so the preview→confirm flow broke).
func TestOrderPreviewFractionalWithoutTypeDefaultsToMarket(t *testing.T) {
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--config-dir", t.TempDir(), "order", "preview", "--symbol", "TSLL", "--side", "buy", "--fractional", "--amount", "10000"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("fractional preview without --type must succeed: %v", err)
	}
	if !strings.Contains(strings.ToLower(out.String()), "market") {
		t.Fatalf("expected a market preview, got %s", out.String())
	}
}

func conditionalPreviewArgs() map[string][]string {
	expire := time.Now().AddDate(0, 1, 0).Format("2006-01-02")
	shape := []string{"--qty", "2", "--first-side", "BUY", "--first-trigger", "70000", "--first-order-price", "69900", "--expire", expire}
	return map[string][]string{
		"conditional_place":  append([]string{"place", "--symbol", "005930"}, shape...),
		"conditional_modify": append([]string{"modify", "co-1"}, shape...),
		"conditional_cancel": {"cancel", "co-1"},
	}
}

func runConditionalPreview(t *testing.T, format string, args []string) string {
	t.Helper()
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--config-dir", t.TempDir(), "--output", format, "order", "conditional"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("conditional preview: %v", err)
	}
	return out.String()
}

// 에이전트는 확인 토큰을 JSON 에서 읽는다. 텍스트가 섞이면 파싱이 깨진다.
func TestConditionalPreviewHonorsOutputFormat(t *testing.T) {
	for kind, args := range conditionalPreviewArgs() {
		t.Run(kind, func(t *testing.T) {
			var preview trading.Preview
			raw := runConditionalPreview(t, "json", args)
			if err := json.Unmarshal([]byte(raw), &preview); err != nil {
				t.Fatalf("--output json is not JSON: %v\n%s", err, raw)
			}
			if preview.Kind != kind || preview.ConfirmToken == "" || preview.Canonical == "" {
				t.Fatalf("preview = %+v", preview)
			}
			rows, err := csv.NewReader(strings.NewReader(runConditionalPreview(t, "csv", args))).ReadAll()
			if err != nil || len(rows) != 2 || rows[1][1] != preview.ConfirmToken {
				t.Fatalf("csv rows = %v, %v", rows, err)
			}
			// 표 출력은 기존 문구 그대로다.
			table := runConditionalPreview(t, "table", args)
			if want := i18n.T("order.conditional.confirmToken") + ": " + preview.ConfirmToken + "\n"; !strings.HasSuffix(table, want) || strings.Contains(table, "Canonical") {
				t.Fatalf("table output changed:\n%s", table)
			}
		})
	}
}

func TestConditionalResultHonorsOutputFormat(t *testing.T) {
	want := trading.MutationResult{Kind: "conditional_modify", Status: "accepted", OriginalOrderID: "co-1", CurrentOrderID: "co-2"}
	var out bytes.Buffer
	if err := writeConditionalResult(&out, output.FormatJSON, want, "done: co-2"); err != nil {
		t.Fatal(err)
	}
	var got trading.MutationResult
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("json result = %s, %v", out.String(), err)
	}
	out.Reset()
	if err := writeConditionalResult(&out, output.FormatTable, want, "done: co-2"); err != nil || out.String() != "done: co-2\n" {
		t.Fatalf("table result = %q, %v", out.String(), err)
	}
}
