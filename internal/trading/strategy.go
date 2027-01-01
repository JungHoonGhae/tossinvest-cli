package trading

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
)

// StrategyBroker reads and deletes official auto-order strategies. The reads are
// part of it because a delete is previewed, confirmed, and reported against the
// strategy's current server state.
type StrategyBroker interface {
	Strategy(ctx context.Context, id string) (domain.StrategyDetail, error)
	// RecentStrategyRuns returns the newest page of execution history.
	RecentStrategyRuns(ctx context.Context, id string) (domain.StrategyRunList, error)
	DeleteStrategy(ctx context.Context, id string) error
}

// WithStrategyBroker attaches the official-only strategy adapter.
func (s *Service) WithStrategyBroker(b StrategyBroker) *Service {
	s.strategy = b
	return s
}

// StrategyOrder is an order from a strategy run that did not fail.
type StrategyOrder struct {
	RunDate string `json:"run_date"`
	domain.StrategyRunOrder
}

// StrategyOrders is what the newest page of execution history shows. It is not
// proof of what is left: older runs are not read, and ORDERED orders may have
// been filled or canceled since.
type StrategyOrders struct {
	Checked     bool            `json:"checked"` // false = the history could not be read
	RunsChecked int             `json:"runs_checked"`
	MoreRuns    bool            `json:"more_runs"`
	Orders      []StrategyOrder `json:"orders"`
}

// Count returns how many of the orders have the given status.
func (o StrategyOrders) Count(status string) int {
	n := 0
	for _, order := range o.Orders {
		if order.Status == status {
			n++
		}
	}
	return n
}

type StrategyDeletePreview struct {
	Preview
	Strategy     domain.StrategySummary `json:"strategy"`
	RuleCount    int                    `json:"rule_count"`
	RecentOrders StrategyOrders         `json:"recent_orders"`
}

// StrategyDeleteResult reports a delete the server accepted. Confirmed is true
// only when reading the strategy back showed DELETED.
type StrategyDeleteResult struct {
	Kind           string         `json:"kind"`
	Status         string         `json:"status"` // "deleted", or "accepted" when not confirmed
	StrategyID     string         `json:"strategy_id"`
	Name           string         `json:"name"`
	StrategyStatus string         `json:"strategy_status"` // last status read from the server, "" = could not be read
	Confirmed      bool           `json:"confirmed"`
	RecentOrders   StrategyOrders `json:"recent_orders"`
	Warnings       []string       `json:"warnings,omitempty"`
}

const (
	strategyDeleteKind    = "strategy_delete"
	strategyStatusDeleted = "DELETED"
)

// PreviewStrategyDelete reads the strategy and its recent orders. A failed
// history read is reported, not fatal: it must not block stopping a strategy.
func (s *Service) PreviewStrategyDelete(ctx context.Context, id string) (StrategyDeletePreview, error) {
	if s.strategy == nil {
		return StrategyDeletePreview{}, ErrLiveMutationPending
	}
	detail, preview, err := s.strategyDeletePlan(ctx, id)
	if err != nil {
		return StrategyDeletePreview{}, err
	}
	orders := s.recentStrategyOrders(ctx, id)
	preview.Warnings = append(preview.Warnings, strategyOrderWarnings(orders, false)...)
	return StrategyDeletePreview{
		Preview: preview,
		Strategy: domain.StrategySummary{
			StrategyID: detail.StrategyID, Name: detail.Name, Status: detail.Status,
			BaseMarket: detail.BaseMarket, EndDate: detail.EndDate, CreatedAt: detail.CreatedAt,
		},
		RuleCount:    len(detail.TradingRules.Rules),
		RecentOrders: orders,
	}, nil
}

// DeleteStrategy deletes the previewed strategy once. Config gates are checked
// before anything is read, and the token against the state read just now.
func (s *Service) DeleteStrategy(ctx context.Context, id string, opts ExecuteOptions) (StrategyDeleteResult, error) {
	if err := s.guardPolicy(ActionStrategyDelete, opts); err != nil {
		return StrategyDeleteResult{}, err
	}
	if s.strategy == nil {
		return StrategyDeleteResult{}, ErrLiveMutationPending
	}
	detail, preview, err := s.strategyDeletePlan(ctx, id)
	if err != nil {
		return StrategyDeleteResult{}, err
	}
	if strategyEnded(detail.Status) {
		return StrategyDeleteResult{}, fmt.Errorf("%w (status %s)", ErrStrategyEnded, detail.Status)
	}
	if err := matchConfirm(preview, opts); err != nil {
		return StrategyDeleteResult{}, err
	}

	deleteErr := s.strategy.DeleteStrategy(ctx, id)
	var unknown *OutcomeUnknownError
	if deleteErr != nil && !errors.As(deleteErr, &unknown) {
		return StrategyDeleteResult{}, deleteErr
	}
	result := StrategyDeleteResult{
		Kind: strategyDeleteKind, Status: "accepted", StrategyID: id, Name: detail.Name,
	}
	if after, err := s.strategy.Strategy(ctx, id); err == nil {
		result.StrategyStatus = after.Status
		result.Confirmed = after.Status == strategyStatusDeleted
	}
	if result.Confirmed {
		result.Status = "deleted"
	} else if unknown != nil {
		return StrategyDeleteResult{}, deleteErr
	} else {
		result.Warnings = append(result.Warnings, "The server accepted the delete, but reading the strategy back did not show DELETED. Check it again before assuming it has stopped.")
	}
	result.RecentOrders = s.recentStrategyOrders(ctx, id)
	result.Warnings = append(result.Warnings, strategyOrderWarnings(result.RecentOrders, true)...)
	return result, nil
}

// strategyDeletePlan reads the strategy and binds the token to everything that
// identifies what is being stopped. Order state is left out on purpose: an order
// placed after the preview must not get in the way of stopping the strategy.
func (s *Service) strategyDeletePlan(ctx context.Context, id string) (domain.StrategyDetail, Preview, error) {
	detail, err := s.strategy.Strategy(ctx, id)
	if err != nil {
		return domain.StrategyDetail{}, Preview{}, NotSent(err)
	}
	if detail.StrategyID != id {
		return domain.StrategyDetail{}, Preview{}, NotSent(fmt.Errorf("asked for strategy %q but the server answered with %q; nothing was sent", id, detail.StrategyID))
	}
	rules, err := json.Marshal(detail.TradingRules)
	if err != nil {
		return domain.StrategyDetail{}, Preview{}, err
	}
	rulesSum := sha256.Sum256(rules)
	canonical, err := json.Marshal(struct {
		Kind        string `json:"kind"`
		StrategyID  string `json:"strategy_id"`
		Name        string `json:"name"`
		Status      string `json:"status"`
		BaseMarket  string `json:"base_market"`
		EndDate     string `json:"end_date"`
		RulesSHA256 string `json:"rules_sha256"`
	}{strategyDeleteKind, detail.StrategyID, detail.Name, detail.Status, detail.BaseMarket, detail.EndDate, hex.EncodeToString(rulesSum[:])})
	if err != nil {
		return domain.StrategyDetail{}, Preview{}, err
	}

	warnings := []string{
		"Deleting a strategy cannot be undone; using it again means creating a new one.",
		"A lost response can leave the outcome unknown; read the strategy back before trying again.",
	}
	liveReady := !strategyEnded(detail.Status)
	if !liveReady {
		warnings = append(warnings, fmt.Sprintf("This strategy is already %s; only ACTIVE or PAUSED strategies can be deleted.", detail.Status))
	}
	if !s.policy.StrategyDelete {
		warnings = append(warnings, "Config currently disables strategy deletion (trading.strategy_delete).")
	}
	if !s.policy.AllowLiveOrderActions {
		warnings = append(warnings, "Config currently disables live order actions.")
	}
	return detail, Preview{
		Kind:          strategyDeleteKind,
		Canonical:     string(canonical),
		ConfirmToken:  orderintent.ConfirmToken(string(canonical)),
		Warnings:      warnings,
		LiveReady:     liveReady,
		MutationReady: liveReady && s.policy.StrategyDelete && s.policy.AllowLiveOrderActions,
	}, nil
}

// strategyEnded lists only the statuses the spec says are refused; an unknown
// status is left for the server to judge.
func strategyEnded(status string) bool {
	return status == "FINISHED" || status == strategyStatusDeleted
}

func (s *Service) recentStrategyOrders(ctx context.Context, id string) StrategyOrders {
	out := StrategyOrders{Orders: []StrategyOrder{}}
	page, err := s.strategy.RecentStrategyRuns(ctx, id)
	if err != nil {
		return out
	}
	out.Checked, out.RunsChecked, out.MoreRuns = true, len(page.Runs), page.HasNext
	for _, run := range page.Runs {
		for _, order := range run.Orders {
			if order.Status != "FAILED" {
				out.Orders = append(out.Orders, StrategyOrder{RunDate: run.RunDate, StrategyRunOrder: order})
			}
		}
	}
	return out
}

func strategyOrderWarnings(orders StrategyOrders, deleted bool) []string {
	warnings := []string{"Deleting a strategy does not cancel orders it already placed (ORDERED). Check them in the order list; they may have been filled."}
	if !orders.Checked {
		return append(warnings, "The execution history could not be read, so remaining orders are unknown.")
	}
	if n := orders.Count("SCHEDULED"); n > 0 {
		if deleted {
			warnings = append(warnings, fmt.Sprintf("%d order(s) still show SCHEDULED and may be placed later. Read strategy_runs again.", n))
		} else {
			warnings = append(warnings, fmt.Sprintf("%d order(s) are SCHEDULED. Toss does not document whether deleting the strategy cancels them; read strategy_runs again afterwards.", n))
		}
	}
	if n := orders.Count("ORDERING"); n > 0 {
		warnings = append(warnings, fmt.Sprintf("%d order(s) are being placed right now (ORDERING). Read strategy_runs again shortly.", n))
	}
	return warnings
}
