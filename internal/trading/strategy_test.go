package trading

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/config"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
)

type strategyBrokerStub struct {
	detail     domain.StrategyDetail
	runs       domain.StrategyRunList
	detailErr  error
	runsErr    error
	deleteErr  error
	afterErr   error  // detail read after the delete
	afterState string // status after the delete; "" = DELETED
	reads      int
	deletes    int
}

func (b *strategyBrokerStub) Strategy(context.Context, string) (domain.StrategyDetail, error) {
	b.reads++
	if b.deletes > 0 && b.afterErr != nil {
		return domain.StrategyDetail{}, b.afterErr
	}
	return b.detail, b.detailErr
}

func (b *strategyBrokerStub) RecentStrategyRuns(context.Context, string) (domain.StrategyRunList, error) {
	b.reads++
	return b.runs, b.runsErr
}

func (b *strategyBrokerStub) DeleteStrategy(context.Context, string) error {
	b.deletes++
	b.detail.Status = "DELETED"
	if b.afterState != "" {
		b.detail.Status = b.afterState
	}
	return b.deleteErr
}

var strategyPolicy = config.Trading{StrategyDelete: true, AllowLiveOrderActions: true}

func newStrategyStub() *strategyBrokerStub {
	id := "ord-dummy-1"
	return &strategyBrokerStub{
		detail: domain.StrategyDetail{
			StrategyID: "strat-1", Name: "Dummy", Status: "ACTIVE", BaseMarket: "KR", EndDate: "2027-05-31",
			TradingRules: domain.StrategyTradingRules{Rules: []map[string]any{{"type": "ORDER", "symbol": "000001"}}},
		},
		runs: domain.StrategyRunList{HasNext: true, Runs: []domain.StrategyRun{{RunDate: "2026-12-31", Status: "TRIGGERED", Orders: []domain.StrategyRunOrder{
			{OrderID: &id, Symbol: "000001", OrderSide: "BUY", Status: "ORDERED"},
			{Symbol: "DUMY", OrderSide: "BUY", Status: "SCHEDULED"},
			{Symbol: "000002", OrderSide: "SELL", Status: "ORDERING"},
			{Symbol: "000003", OrderSide: "SELL", Status: "FAILED"},
		}}}},
	}
}

func previewToken(t *testing.T, s *Service) string {
	t.Helper()
	p, err := s.PreviewStrategyDelete(context.Background(), "strat-1")
	if err != nil {
		t.Fatal(err)
	}
	return p.ConfirmToken
}

func TestStrategyDeletePreviewShowsWhatStays(t *testing.T) {
	b := newStrategyStub()
	p, err := NewService(config.Trading{}, nil).WithStrategyBroker(b).PreviewStrategyDelete(context.Background(), "strat-1")
	if err != nil {
		t.Fatal(err)
	}
	if b.deletes != 0 || p.MutationReady || !p.LiveReady || p.ConfirmToken == "" || p.RuleCount != 1 {
		t.Errorf("preview = %+v, deletes = %d", p, b.deletes)
	}
	if o := p.RecentOrders; !o.Checked || !o.MoreRuns || len(o.Orders) != 3 || o.Count("SCHEDULED") != 1 || o.Count("ORDERED") != 1 || o.Count("ORDERING") != 1 {
		t.Errorf("recent orders = %+v", o)
	}
	text := strings.Join(p.Warnings, "\n")
	for _, want := range []string{"cannot be undone", "trading.strategy_delete", "does not document", "does not cancel orders"} {
		if !strings.Contains(text, want) {
			t.Errorf("warnings miss %q:\n%s", want, text)
		}
	}
}

// Every gate refuses before the server is even read.
func TestStrategyDeleteGatesSendNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		policy config.Trading
		opts   ExecuteOptions
		want   error
	}{
		"all off":       {config.Trading{}, ExecuteOptions{Execute: true}, nil},
		"other toggles": {config.Trading{Cancel: true, Conditional: true, AllowLiveOrderActions: true}, ExecuteOptions{Execute: true}, nil},
		"master off":    {config.Trading{StrategyDelete: true}, ExecuteOptions{Execute: true}, ErrLiveActionsDisabled},
		"no execute":    {strategyPolicy, ExecuteOptions{}, ErrExecuteRequired},
	} {
		b := newStrategyStub()
		s := NewService(tc.policy, nil).WithStrategyBroker(b)
		tc.opts.Confirm = previewToken(t, s)
		b.reads = 0
		_, err := s.DeleteStrategy(context.Background(), "strat-1", tc.opts)
		var disabled *DisabledActionError
		if tc.want == nil && (!errors.As(err, &disabled) || disabled.Action != ActionStrategyDelete) {
			t.Errorf("%s: err = %v, want disabled", name, err)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
		if b.deletes != 0 || b.reads != 0 {
			t.Errorf("%s: deletes = %d, reads = %d", name, b.deletes, b.reads)
		}
	}
}

func TestStrategyDeleteTokenBindsTheStrategyButNotItsOrders(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*strategyBrokerStub)
		ok     bool
	}{
		"unchanged": {func(*strategyBrokerStub) {}, true},
		"new order": {func(b *strategyBrokerStub) { b.runs.Runs[0].Orders[1].Status = "ORDERED" }, true},
		"name":      {func(b *strategyBrokerStub) { b.detail.Name = "Other" }, false},
		"status":    {func(b *strategyBrokerStub) { b.detail.Status = "PAUSED" }, false},
		"market":    {func(b *strategyBrokerStub) { b.detail.BaseMarket = "US" }, false},
		"end date":  {func(b *strategyBrokerStub) { b.detail.EndDate = "2027-06-30" }, false},
		"rules":     {func(b *strategyBrokerStub) { b.detail.TradingRules.Rules[0]["symbol"] = "000009" }, false},
	} {
		b := newStrategyStub()
		s := NewService(strategyPolicy, nil).WithStrategyBroker(b)
		token := previewToken(t, s)
		tc.change(b)
		_, err := s.DeleteStrategy(context.Background(), "strat-1", ExecuteOptions{Execute: true, Confirm: token})
		if tc.ok && (err != nil || b.deletes != 1) {
			t.Errorf("%s: err = %v, deletes = %d", name, err, b.deletes)
		}
		if !tc.ok && (!errors.Is(err, ErrConfirmMismatch) || b.deletes != 0) {
			t.Errorf("%s: err = %v, deletes = %d", name, err, b.deletes)
		}
	}
}

func TestStrategyDeleteReportsWhatItReadBack(t *testing.T) {
	lost := &OutcomeUnknownError{Action: ActionStrategyDelete, Err: context.DeadlineExceeded}
	refused := errors.New("refused")
	for name, tc := range map[string]struct {
		set       func(*strategyBrokerStub)
		status    string // "" = error expected
		confirmed bool
		err       error
	}{
		"confirmed":                {func(*strategyBrokerStub) {}, "deleted", true, nil},
		"history unreadable":       {func(b *strategyBrokerStub) { b.runsErr = refused }, "deleted", true, nil},
		"read back failed":         {func(b *strategyBrokerStub) { b.afterErr = refused }, "accepted", false, nil},
		"still active":             {func(b *strategyBrokerStub) { b.afterState = "ACTIVE" }, "accepted", false, nil},
		"lost answer, deleted":     {func(b *strategyBrokerStub) { b.deleteErr = lost }, "deleted", true, nil},
		"lost answer, active":      {func(b *strategyBrokerStub) { b.deleteErr = lost; b.afterState = "ACTIVE" }, "", false, lost},
		"lost answer, read failed": {func(b *strategyBrokerStub) { b.deleteErr = lost; b.afterErr = refused }, "", false, lost},
		"refused":                  {func(b *strategyBrokerStub) { b.deleteErr = refused }, "", false, refused},
	} {
		b := newStrategyStub()
		s := NewService(strategyPolicy, nil).WithStrategyBroker(b)
		token := previewToken(t, s)
		tc.set(b)
		r, err := s.DeleteStrategy(context.Background(), "strat-1", ExecuteOptions{Execute: true, Confirm: token})
		if !errors.Is(err, tc.err) || r.Status != tc.status || r.Confirmed != tc.confirmed {
			t.Errorf("%s: err = %v, result = %+v", name, err, r)
		}
		if b.deletes != 1 {
			t.Errorf("%s: %d deletes, must be sent once", name, b.deletes)
		}
		if err == nil && r.RecentOrders.Checked != (b.runsErr == nil) {
			t.Errorf("%s: history checked = %v", name, r.RecentOrders.Checked)
		}
	}
}

func TestStrategyDeleteRefusesWrongOrEndedTargets(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*strategyBrokerStub)
		want error
	}{
		"finished":     {func(b *strategyBrokerStub) { b.detail.Status = "FINISHED" }, ErrStrategyEnded},
		"deleted":      {func(b *strategyBrokerStub) { b.detail.Status = "DELETED" }, ErrStrategyEnded},
		"unreadable":   {func(b *strategyBrokerStub) { b.detailErr = context.DeadlineExceeded }, context.DeadlineExceeded},
		"different id": {func(b *strategyBrokerStub) { b.detail.StrategyID = "strat-2" }, nil},
	} {
		b := newStrategyStub()
		s := NewService(strategyPolicy, nil).WithStrategyBroker(b)
		token := previewToken(t, s)
		tc.set(b)
		_, err := s.DeleteStrategy(context.Background(), "strat-1", ExecuteOptions{Execute: true, Confirm: token})
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || b.deletes != 0 {
			t.Errorf("%s: err = %v, deletes = %d", name, err, b.deletes)
		}
	}
}
