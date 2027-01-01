package output

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func strategyListFixture() domain.StrategyList {
	return domain.StrategyList{
		Strategies: []domain.StrategySummary{
			{
				StrategyID: "strat-1",
				Name:       "Dummy RSI",
				Status:     "ACTIVE",
				BaseMarket: "KR",
				EndDate:    "2027-05-31",
				CreatedAt:  "2026-11-25T09:00:00+09:00",
			},
		},
		NextCursor: "cur-2",
		HasNext:    true,
		FetchedAt:  time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
	}
}

func strategyDetailFixture() domain.StrategyDetail {
	return domain.StrategyDetail{
		StrategyID: "strat-1",
		Name:       "Dummy RSI",
		Status:     "ACTIVE",
		BaseMarket: "KR",
		EndDate:    "2027-05-31",
		CreatedAt:  "2026-11-25T09:00:00+09:00",
		TradingRules: domain.StrategyTradingRules{
			Rules: []map[string]any{
				{"type": "ORDER", "side": "BUY", "symbol": "000001", "orderType": "MARKET", "quantity": map[string]any{"type": "CONST", "value": 1}},
			},
		},
		FetchedAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
	}
}

func strategyRunListFixture() domain.StrategyRunList {
	orderID := "ord-dummy-1"
	return domain.StrategyRunList{
		Runs: []domain.StrategyRun{
			{
				RunDate: "2026-11-26",
				Status:  "TRIGGERED",
				Orders: []domain.StrategyRunOrder{
					{OrderID: &orderID, Symbol: "000001", OrderSide: "BUY", Status: "ORDERED"},
					{OrderID: nil, Symbol: "000002", OrderSide: "BUY", Status: "FAILED", Reason: &domain.StrategyFailReason{Code: "INSUFFICIENT_BUYING_POWER", Message: "insufficient cash"}},
				},
			},
			{
				RunDate: "2026-11-25",
				Status:  "FAILED",
				Reason:  &domain.StrategyFailReason{Code: "INSUFFICIENT_DATA", Message: "not enough candles"},
				Orders:  []domain.StrategyRunOrder{},
			},
		},
		NextCursor: "run-cur-2",
		HasNext:    true,
		FetchedAt:  time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
	}
}

func TestWriteStrategiesFormats(t *testing.T) {
	restore := setTestLang(t)
	defer restore()
	i18n.SetLang("en")

	var tableBuf bytes.Buffer
	if err := WriteStrategies(&tableBuf, FormatTable, strategyListFixture()); err != nil {
		t.Fatalf("table: %v", err)
	}
	for _, want := range []string{"strat-1", "Dummy RSI", "ACTIVE", "KR", "--cursor cur-2"} {
		if !strings.Contains(tableBuf.String(), want) {
			t.Errorf("table missing %q:\n%s", want, tableBuf.String())
		}
	}

	var emptyBuf bytes.Buffer
	if err := WriteStrategies(&emptyBuf, FormatTable, domain.StrategyList{HasNext: true, NextCursor: "cur-next"}); err != nil {
		t.Fatalf("empty page: %v", err)
	}
	if !strings.Contains(emptyBuf.String(), "no strategies") || !strings.Contains(emptyBuf.String(), "--cursor cur-next") {
		t.Errorf("empty page with has_next must print strategy empty-page message and cursor:\n%s", emptyBuf.String())
	}

	i18n.SetLang("ko")
	var koEmptyBuf bytes.Buffer
	if err := WriteStrategies(&koEmptyBuf, FormatTable, domain.StrategyList{HasNext: true, NextCursor: "cur-next"}); err != nil {
		t.Fatalf("ko empty page: %v", err)
	}
	if !strings.Contains(koEmptyBuf.String(), "전략이 없지만") || strings.Contains(koEmptyBuf.String(), "거래가 없지만") {
		t.Errorf("ko empty page must mention strategies, not transactions:\n%s", koEmptyBuf.String())
	}
	i18n.SetLang("en")

	var csvBuf bytes.Buffer
	if err := WriteStrategies(&csvBuf, FormatCSV, strategyListFixture()); err != nil {
		t.Fatalf("csv: %v", err)
	}
	if !strings.Contains(csvBuf.String(), "strategy_id,name,status,base_market,end_date,created_at") ||
		!strings.Contains(csvBuf.String(), "strat-1,Dummy RSI,ACTIVE,KR,2027-05-31,2026-11-25T09:00:00+09:00") {
		t.Errorf("unexpected csv:\n%s", csvBuf.String())
	}

	var jsonBuf bytes.Buffer
	if err := WriteStrategies(&jsonBuf, FormatJSON, strategyListFixture()); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.Contains(jsonBuf.String(), `"strategy_id": "strat-1"`) || !strings.Contains(jsonBuf.String(), `"next_cursor": "cur-2"`) {
		t.Errorf("unexpected json:\n%s", jsonBuf.String())
	}
}

func TestWriteStrategyFormats(t *testing.T) {
	restore := setTestLang(t)
	defer restore()
	i18n.SetLang("en")

	var tableBuf bytes.Buffer
	if err := WriteStrategy(&tableBuf, FormatTable, strategyDetailFixture()); err != nil {
		t.Fatalf("table: %v", err)
	}
	for _, want := range []string{"ID: strat-1", "Name: Dummy RSI", "End Date: 2027-05-31", "Created: 2026-11-25T09:00:00+09:00", `"rules"`, `"000001"`} {
		if !strings.Contains(tableBuf.String(), want) {
			t.Errorf("table missing %q:\n%s", want, tableBuf.String())
		}
	}

	i18n.SetLang("ko")
	var koBuf bytes.Buffer
	if err := WriteStrategy(&koBuf, FormatTable, strategyDetailFixture()); err != nil {
		t.Fatalf("ko table: %v", err)
	}
	if !strings.Contains(koBuf.String(), "생성시각: 2026-11-25T09:00:00+09:00") {
		t.Errorf("ko detail must separate label and value:\n%s", koBuf.String())
	}
	i18n.SetLang("en")

	var csvBuf bytes.Buffer
	if err := WriteStrategy(&csvBuf, FormatCSV, strategyDetailFixture()); err != nil {
		t.Fatalf("csv: %v", err)
	}
	if !strings.Contains(csvBuf.String(), "strategy_id,name,status,base_market,end_date,created_at,rule_count,trading_rules_json") {
		t.Errorf("unexpected csv:\n%s", csvBuf.String())
	}
}

func TestWriteStrategyRunsFormats(t *testing.T) {
	restore := setTestLang(t)
	defer restore()
	i18n.SetLang("en")

	var tableBuf bytes.Buffer
	if err := WriteStrategyRuns(&tableBuf, FormatTable, strategyRunListFixture()); err != nil {
		t.Fatalf("table: %v", err)
	}
	for _, want := range []string{
		"2026-11-26", "TRIGGERED", "BUY 000001 (ORDERED ord-dummy-1)",
		"BUY 000002 (FAILED: INSUFFICIENT_BUYING_POWER)",
		"INSUFFICIENT_DATA: not enough candles",
		"--cursor run-cur-2",
	} {
		if !strings.Contains(tableBuf.String(), want) {
			t.Errorf("table missing %q:\n%s", want, tableBuf.String())
		}
	}

	i18n.SetLang("ko")
	var koEmptyRuns bytes.Buffer
	if err := WriteStrategyRuns(&koEmptyRuns, FormatTable, domain.StrategyRunList{HasNext: true, NextCursor: "run-next"}); err != nil {
		t.Fatalf("ko empty runs page: %v", err)
	}
	if !strings.Contains(koEmptyRuns.String(), "실행 이력이 없지만") || strings.Contains(koEmptyRuns.String(), "거래가 없지만") {
		t.Errorf("ko empty runs page must mention runs, not transactions:\n%s", koEmptyRuns.String())
	}
	i18n.SetLang("en")

	var csvBuf bytes.Buffer
	if err := WriteStrategyRuns(&csvBuf, FormatCSV, strategyRunListFixture()); err != nil {
		t.Fatalf("csv: %v", err)
	}
	for _, want := range []string{
		"run_date,run_status,run_reason_code,run_reason_message,order_id,symbol,order_side,order_status,order_reason_code,order_reason_message",
		"2026-11-26,TRIGGERED,,,ord-dummy-1,000001,BUY,ORDERED,,",
		"2026-11-26,TRIGGERED,,,,000002,BUY,FAILED,INSUFFICIENT_BUYING_POWER,insufficient cash",
		"2026-11-25,FAILED,INSUFFICIENT_DATA,not enough candles,,,,,,",
	} {
		if !strings.Contains(csvBuf.String(), want) {
			t.Errorf("csv missing %q:\n%s", want, csvBuf.String())
		}
	}
}
