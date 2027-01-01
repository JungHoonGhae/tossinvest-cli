package official

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
)

const maxStrategyLimit = 100

// StrategiesFilter selects one page of official auto-order strategies
// (GET /api/v1/strategies). Status is required ("OPEN" or "CLOSED").
type StrategiesFilter struct {
	Status string // "OPEN" (ACTIVE, PAUSED) or "CLOSED" (FINISHED, DELETED)
	Cursor string // NextCursor from the previous page, passed through untouched
	Limit  int    // rows per page, 1-100; 0 = API default (20)
}

// StrategyRunsFilter selects one page of strategy execution history
// (GET /api/v1/strategies/{strategyId}/runs).
type StrategyRunsFilter struct {
	TriggeredOnly bool   // when true, return only TRIGGERED runs
	Cursor        string // NextCursor from the previous page, passed through untouched
	Limit         int    // rows per page, 1-100; 0 = API default (20)
}

type apiStrategySummary struct {
	StrategyID string `json:"strategyId"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	BaseMarket string `json:"baseMarket"`
	EndDate    string `json:"endDate"`
	CreatedAt  string `json:"createdAt"`
}

type apiStrategyTradingRules struct {
	Rules []map[string]any `json:"rules"`
}

type apiStrategyDetail struct {
	StrategyID   string                   `json:"strategyId"`
	Name         string                   `json:"name"`
	Status       string                   `json:"status"`
	BaseMarket   string                   `json:"baseMarket"`
	EndDate      string                   `json:"endDate"`
	CreatedAt    string                   `json:"createdAt"`
	TradingRules *apiStrategyTradingRules `json:"tradingRules"`
}

type apiStrategyFailReason struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type apiStrategyRunOrder struct {
	OrderID   *string                `json:"orderId"`
	Symbol    string                 `json:"symbol"`
	OrderSide string                 `json:"orderSide"`
	Status    string                 `json:"status"`
	Reason    *apiStrategyFailReason `json:"reason"`
}

type apiStrategyRun struct {
	RunDate string                 `json:"runDate"`
	Status  string                 `json:"status"`
	Reason  *apiStrategyFailReason `json:"reason"`
	Orders  []apiStrategyRunOrder  `json:"orders"`
}

// Strategies fetches one page of official auto-order strategies for the
// authenticated account. Requires X-Tossinvest-Account (see WithAccountSeq).
func (c *Client) Strategies(ctx context.Context, filter StrategiesFilter) (domain.StrategyList, error) {
	q, err := filter.query()
	if err != nil {
		return domain.StrategyList{}, err
	}
	var raw struct {
		Strategies []apiStrategySummary `json:"strategies"`
		NextCursor *string              `json:"nextCursor"`
		HasNext    bool                 `json:"hasNext"`
	}
	if err := c.getAcct(ctx, "/api/v1/strategies", q, &raw); err != nil {
		return domain.StrategyList{}, err
	}
	if raw.Strategies == nil {
		return domain.StrategyList{}, fmt.Errorf("official strategies response has no strategy list")
	}
	out := domain.StrategyList{
		Strategies: make([]domain.StrategySummary, 0, len(raw.Strategies)),
		HasNext:    raw.HasNext,
		FetchedAt:  time.Now().UTC(),
	}
	if raw.NextCursor != nil {
		out.NextCursor = *raw.NextCursor
	}
	for _, s := range raw.Strategies {
		out.Strategies = append(out.Strategies, domain.StrategySummary{
			StrategyID: s.StrategyID,
			Name:       s.Name,
			Status:     s.Status,
			BaseMarket: s.BaseMarket,
			EndDate:    s.EndDate,
			CreatedAt:  s.CreatedAt,
		})
	}
	return out, nil
}

// Strategy fetches one strategy's metadata and trading rules by id.
// Uses a fresh account check (same as ConditionalOrder).
func (c *Client) Strategy(ctx context.Context, id string) (domain.StrategyDetail, error) {
	id, err := validateStrategyID(id)
	if err != nil {
		return domain.StrategyDetail{}, err
	}
	var raw apiStrategyDetail
	if err := c.getAcctFresh(ctx, "/api/v1/strategies/"+url.PathEscape(id), nil, &raw); err != nil {
		return domain.StrategyDetail{}, err
	}
	if raw.TradingRules == nil || raw.TradingRules.Rules == nil {
		return domain.StrategyDetail{}, fmt.Errorf("official strategy response has no trading rules")
	}
	rules := make([]map[string]any, len(raw.TradingRules.Rules))
	copy(rules, raw.TradingRules.Rules)
	return domain.StrategyDetail{
		StrategyID: raw.StrategyID,
		Name:       raw.Name,
		Status:     raw.Status,
		BaseMarket: raw.BaseMarket,
		EndDate:    raw.EndDate,
		CreatedAt:  raw.CreatedAt,
		TradingRules: domain.StrategyTradingRules{
			Rules: rules,
		},
		FetchedAt: time.Now().UTC(),
	}, nil
}

// StrategyRuns fetches one page of execution history for a strategy.
func (c *Client) StrategyRuns(ctx context.Context, id string, filter StrategyRunsFilter) (domain.StrategyRunList, error) {
	id, err := validateStrategyID(id)
	if err != nil {
		return domain.StrategyRunList{}, err
	}
	q, err := filter.query()
	if err != nil {
		return domain.StrategyRunList{}, err
	}
	var raw struct {
		Runs       []apiStrategyRun `json:"runs"`
		NextCursor *string          `json:"nextCursor"`
		HasNext    bool             `json:"hasNext"`
	}
	if err := c.getAcct(ctx, "/api/v1/strategies/"+url.PathEscape(id)+"/runs", q, &raw); err != nil {
		return domain.StrategyRunList{}, err
	}
	if raw.Runs == nil {
		return domain.StrategyRunList{}, fmt.Errorf("official strategy runs response has no runs list")
	}
	out := domain.StrategyRunList{
		Runs:      make([]domain.StrategyRun, 0, len(raw.Runs)),
		HasNext:   raw.HasNext,
		FetchedAt: time.Now().UTC(),
	}
	if raw.NextCursor != nil {
		out.NextCursor = *raw.NextCursor
	}
	for _, r := range raw.Runs {
		if r.Orders == nil {
			return domain.StrategyRunList{}, fmt.Errorf("official strategy runs response has no orders list")
		}
		orders := make([]domain.StrategyRunOrder, 0, len(r.Orders))
		for _, o := range r.Orders {
			orders = append(orders, domain.StrategyRunOrder{
				OrderID:   o.OrderID,
				Symbol:    o.Symbol,
				OrderSide: o.OrderSide,
				Status:    o.Status,
				Reason:    adaptStrategyFailReason(o.Reason),
			})
		}
		out.Runs = append(out.Runs, domain.StrategyRun{
			RunDate: r.RunDate,
			Status:  r.Status,
			Reason:  adaptStrategyFailReason(r.Reason),
			Orders:  orders,
		})
	}
	return out, nil
}

func validateStrategyID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("strategy_id is required")
	}
	if id == "." || id == ".." {
		return "", fmt.Errorf("strategy_id must not be a dot segment")
	}
	return id, nil
}

func adaptStrategyFailReason(r *apiStrategyFailReason) *domain.StrategyFailReason {
	if r == nil {
		return nil
	}
	return &domain.StrategyFailReason{
		Code:    r.Code,
		Message: r.Message,
	}
}

func (f StrategiesFilter) query() (url.Values, error) {
	status := strings.ToUpper(strings.TrimSpace(f.Status))
	if status != "OPEN" && status != "CLOSED" {
		return nil, fmt.Errorf("status must be OPEN or CLOSED, got %q", f.Status)
	}
	if f.Limit < 0 || f.Limit > maxStrategyLimit {
		return nil, fmt.Errorf("limit must be between 1 and %d, got %d", maxStrategyLimit, f.Limit)
	}
	q := url.Values{}
	q.Set("status", status)
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	return q, nil
}

func (f StrategyRunsFilter) query() (url.Values, error) {
	if f.Limit < 0 || f.Limit > maxStrategyLimit {
		return nil, fmt.Errorf("limit must be between 1 and %d, got %d", maxStrategyLimit, f.Limit)
	}
	q := url.Values{}
	if f.TriggeredOnly {
		q.Set("triggeredOnly", "true")
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	return q, nil
}
