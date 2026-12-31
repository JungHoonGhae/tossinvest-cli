package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/auth"
	"github.com/JungHoonGhae/tossinvest-cli/internal/hiddenholding"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/openapiip"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/JungHoonGhae/tossinvest-cli/internal/pricealert"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
	"github.com/JungHoonGhae/tossinvest-cli/internal/watchlist"
)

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

// Previews and confirmations are what a person approves, so server text must
// not be able to add or hide a line there.
func TestPlansNeutralizeServerText(t *testing.T) {
	const hostile, plain = "가짜\x1b[2J\nStatus: applied\r\u009b1A\u202e👨‍👩‍👧", "가짜 [2J Status: applied  1A👨‍👩‍👧"
	for name, render := range map[string]func(w io.Writer, format output.Format, text string) error{
		"conditional": func(w io.Writer, format output.Format, text string) error {
			return writeConditionalResult(w, format, trading.MutationResult{OrderID: text}, "done: "+text)
		},
		"watchlist": func(w io.Writer, format output.Format, text string) error {
			return renderWatchlistPlan(w, format, watchlist.Plan{
				GroupName: text, NewName: text, ProductCode: text, Irreversible: true,
				AffectedItems: []watchlist.PreviewItem{{ProductCode: text, Name: text}},
			})
		},
		"price alert": func(w io.Writer, format output.Format, text string) error {
			return renderPriceAlertPlan(w, format, pricealert.Plan{ProductCode: text, Currency: text})
		},
		"hidden holding": func(w io.Writer, format output.Format, text string) error {
			return renderHiddenHoldingPlan(w, format, hiddenholding.Plan{ProductCode: text, AccountScope: text})
		},
		"allowed IPs": func(w io.Writer, format output.Format, text string) error {
			return renderOpenAPIIPList(w, format, []string{text})
		},
		"IP replacement": func(w io.Writer, format output.Format, text string) error {
			return renderOpenAPIIPPlan(w, format, openapiip.Plan{CurrentIP: text, DeleteIPs: []string{text}})
		},
		"key status": func(w io.Writer, format output.Format, text string) error {
			return renderStatusReport(w, format, statusReport{KeyMetaError: text, AllowedIPs: []string{text}, ConnectionDetail: text})
		},
		"key check": func(w io.Writer, format output.Format, text string) error {
			return writeProbeResult(w, format, probeResult{Message: text})
		},
		"session": func(w io.Writer, format output.Format, text string) error {
			return writeAuthStatus(w, format, auth.Status{Active: true, RetrievedAt: &time.Time{}, ValidationError: text})
		},
	} {
		t.Run(name, func(t *testing.T) {
			var got, want, raw bytes.Buffer
			if err := errors.Join(render(&got, output.FormatTable, hostile), render(&want, output.FormatTable, plain), render(&raw, output.FormatJSON, hostile)); err != nil {
				t.Fatal(err)
			}
			if got.String() != want.String() || !strings.Contains(got.String(), plain) {
				t.Errorf("table = %q, want %q", got.String(), want.String())
			}
			if !strings.Contains(raw.String(), `\u001b[2J\nStatus: applied\r`) {
				t.Errorf("json lost the original value: %s", raw.String())
			}
		})
	}
}
