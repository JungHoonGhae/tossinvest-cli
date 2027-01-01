package output

import (
	"bytes"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

func strategyOrdersFixture(statuses ...string) trading.StrategyOrders {
	out := trading.StrategyOrders{Checked: true, RunsChecked: 2, Orders: []trading.StrategyOrder{}}
	for _, status := range statuses {
		o := trading.StrategyOrder{RunDate: "2026-12-31", StrategyRunOrder: domain.StrategyRunOrder{Symbol: "000001", OrderSide: "BUY", Status: status}}
		if status == "ORDERED" {
			id := "ord-dummy-1"
			o.OrderID = &id
		}
		out.Orders = append(out.Orders, o)
	}
	return out
}

func strategyDeletePreviewFixture() trading.StrategyDeletePreview {
	return trading.StrategyDeletePreview{
		Preview:      trading.Preview{Kind: "strategy_delete", ConfirmToken: "abc123def456", LiveReady: true, MutationReady: true, Warnings: []string{"w"}},
		Strategy:     domain.StrategySummary{StrategyID: "strat-1", Name: "Dummy", Status: "ACTIVE", BaseMarket: "KR", EndDate: "2027-05-31"},
		RuleCount:    1,
		RecentOrders: strategyOrdersFixture("ORDERED", "ORDERING", "SCHEDULED"),
	}
}

func strategyDeleteResultFixture(orders trading.StrategyOrders) trading.StrategyDeleteResult {
	return trading.StrategyDeleteResult{Kind: "strategy_delete", Status: "deleted", StrategyID: "strat-1", Name: "Dummy", StrategyStatus: "DELETED", Confirmed: true, RecentOrders: orders}
}

func renderKorean(t *testing.T, write func(*bytes.Buffer) error) string {
	t.Helper()
	previous := i18n.Lang()
	i18n.SetLang("ko")
	t.Cleanup(func() { i18n.SetLang(previous) })
	var b bytes.Buffer
	if err := write(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestStrategyDeletePreviewTable(t *testing.T) {
	p := strategyDeletePreviewFixture()
	render := func() string {
		return renderKorean(t, func(b *bytes.Buffer) error { return WriteStrategyDeletePreview(b, FormatTable, p) })
	}
	text := render()
	for _, want := range []string{"아직 삭제하지 않았습니다", "되돌릴 수 없습니다", "ORDERED 1건", "ord-dummy-1", "토스 문서에 없으니", "tossctl strategy delete --execute --confirm abc123def456 strat-1\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("preview misses %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "지금 설정으로는") {
		t.Errorf("a ready preview must not say config blocks it:\n%s", text)
	}
	p.MutationReady = false
	if text = render(); !strings.Contains(text, "trading.strategy_delete") {
		t.Errorf("a blocked preview must name the settings:\n%s", text)
	}
	p.LiveReady = false
	if text = render(); !strings.Contains(text, "이미 끝난 전략") || strings.Contains(text, "--execute") {
		t.Errorf("an ended strategy must not offer a delete command:\n%s", text)
	}
}

func TestStrategyDeleteResultNeverClaimsOrdersWereCanceled(t *testing.T) {
	unread := trading.StrategyOrders{}
	for name, tc := range map[string]struct {
		orders trading.StrategyOrders
		want   string
	}{
		"scheduled": {strategyOrdersFixture("SCHEDULED"), "나중에 주문될 수 있습니다"},
		"ordering":  {strategyOrdersFixture("ORDERING"), "지금 접수 중"},
		"ordered":   {strategyOrdersFixture("ORDERED"), "취소되지 않으며"},
		"none":      {strategyOrdersFixture(), "이력에 나온 주문이 없습니다"},
		"unread":    {unread, "남은 주문을 알 수 없습니다"},
	} {
		text := renderKorean(t, func(b *bytes.Buffer) error {
			return WriteStrategyDeleteResult(b, FormatTable, strategyDeleteResultFixture(tc.orders))
		})
		if !strings.Contains(text, tc.want) || !strings.Contains(text, "tossctl strategy runs strat-1") {
			t.Errorf("%s: misses %q:\n%s", name, tc.want, text)
		}
		for _, claim := range []string{"취소됨", "취소했습니다", "취소되었습니다", "취소됐습니다", "모두 취소"} {
			if strings.Contains(text, claim) {
				t.Errorf("%s: claims %q:\n%s", name, claim, text)
			}
		}
	}
	unconfirmed := strategyDeleteResultFixture(strategyOrdersFixture())
	unconfirmed.Confirmed, unconfirmed.Status, unconfirmed.StrategyStatus = false, "accepted", ""
	text := renderKorean(t, func(b *bytes.Buffer) error { return WriteStrategyDeleteResult(b, FormatTable, unconfirmed) })
	if !strings.Contains(text, "확인하지 못했습니다") || strings.Contains(text, "전략을 삭제했습니다") {
		t.Errorf("an unconfirmed delete must say so:\n%s", text)
	}
}

func TestStrategyDeleteCSVLeavesUnreadCountsBlank(t *testing.T) {
	var b bytes.Buffer
	if err := WriteStrategyDeleteResult(&b, FormatCSV, strategyDeleteResultFixture(trading.StrategyOrders{})); err != nil {
		t.Fatal(err)
	}
	if want := "strategy_delete,deleted,strat-1,Dummy,DELETED,true,false,,,,,,\n"; !strings.HasSuffix(b.String(), want) {
		t.Errorf("csv = %s", b.String())
	}
}

func TestStrategyDeleteCommandsAcceptAnIDThatLooksLikeAFlag(t *testing.T) {
	p, r := strategyDeletePreviewFixture(), strategyDeleteResultFixture(strategyOrdersFixture())
	p.Strategy.StrategyID, r.StrategyID, r.Confirmed = "-abc", "-abc", false
	text := renderKorean(t, func(b *bytes.Buffer) error {
		if err := WriteStrategyDeletePreview(b, FormatTable, p); err != nil {
			return err
		}
		return WriteStrategyDeleteResult(b, FormatTable, r)
	})
	for _, want := range []string{"--confirm abc123def456 -- -abc\n", "strategy show -- -abc\n", "strategy runs -- -abc\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("misses %q:\n%s", want, text)
		}
	}
}
