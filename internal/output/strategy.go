package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

// WriteStrategies renders one page of official auto-order strategies.
func WriteStrategies(w io.Writer, format Format, page domain.StrategyList) error {
	page = ForTable(format, page)
	switch format {
	case FormatJSON:
		return writeJSON(w, page)
	case FormatCSV:
		rows := make([][]string, 0, len(page.Strategies))
		for _, s := range page.Strategies {
			rows = append(rows, []string{
				s.StrategyID, s.Name, s.Status, s.BaseMarket, s.EndDate, s.CreatedAt,
			})
		}
		return writeCSV(w, []string{
			"strategy_id", "name", "status", "base_market", "end_date", "created_at",
		}, rows)
	case FormatTable:
		if len(page.Strategies) == 0 {
			key := "output.strategy.empty"
			if page.HasNext {
				key = "output.strategy.emptyPage"
			}
			if _, err := fmt.Fprint(w, i18n.T(key)); err != nil {
				return err
			}
			return writeCursorNext(w, page.HasNext, page.NextCursor)
		}
		if _, err := fmt.Fprint(w, i18n.Tf("output.strategy.count", len(page.Strategies))); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.strategy.header.id"),
			i18n.T("output.strategy.header.name"),
			i18n.T("output.strategy.header.status"),
			i18n.T("output.strategy.header.market"),
			i18n.T("output.strategy.header.endDate"),
			i18n.T("output.strategy.header.createdAt"),
		}
		rows := make([][]string, 0, len(page.Strategies))
		for _, s := range page.Strategies {
			rows = append(rows, []string{
				s.StrategyID, s.Name, s.Status, s.BaseMarket, s.EndDate, s.CreatedAt,
			})
		}
		if err := renderTable(w, headers, rows,
			AlignLeft, AlignLeft, AlignLeft, AlignLeft, AlignLeft, AlignLeft,
		); err != nil {
			return err
		}
		return writeCursorNext(w, page.HasNext, page.NextCursor)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteStrategy renders one official auto-order strategy with its trading rules.
func WriteStrategy(w io.Writer, format Format, s domain.StrategyDetail) error {
	s = ForTable(format, s)
	switch format {
	case FormatJSON:
		return writeJSON(w, s)
	case FormatCSV:
		rulesJSON, err := json.Marshal(s.TradingRules)
		if err != nil {
			return err
		}
		return writeCSV(w, []string{
			"strategy_id", "name", "status", "base_market", "end_date", "created_at", "rule_count", "trading_rules_json",
		}, [][]string{{
			s.StrategyID, s.Name, s.Status, s.BaseMarket, s.EndDate, s.CreatedAt,
			strconv.Itoa(len(s.TradingRules.Rules)), string(rulesJSON),
		}})
	case FormatTable:
		fields := [][2]string{
			{i18n.T("output.strategy.header.id"), s.StrategyID},
			{i18n.T("output.strategy.header.name"), s.Name},
			{i18n.T("output.strategy.header.status"), s.Status},
			{i18n.T("output.strategy.header.market"), s.BaseMarket},
			{i18n.T("output.strategy.header.endDate"), s.EndDate},
			{i18n.T("output.strategy.header.createdAt"), s.CreatedAt},
			{i18n.T("output.strategy.detail.rules"), strconv.Itoa(len(s.TradingRules.Rules))},
		}
		for _, f := range fields {
			if _, err := fmt.Fprintf(w, "%s: %s\n", f[0], f[1]); err != nil {
				return err
			}
		}
		rulesText, err := json.MarshalIndent(s.TradingRules, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "\n%s\n", string(rulesText))
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteStrategyRuns renders one page of strategy execution history.
func WriteStrategyRuns(w io.Writer, format Format, page domain.StrategyRunList) error {
	page = ForTable(format, page)
	switch format {
	case FormatJSON:
		return writeJSON(w, page)
	case FormatCSV:
		rows := make([][]string, 0, len(page.Runs))
		for _, r := range page.Runs {
			runCode, runMsg := splitFailReason(r.Reason)
			if len(r.Orders) == 0 {
				rows = append(rows, []string{
					r.RunDate, r.Status, runCode, runMsg, "", "", "", "", "", "",
				})
				continue
			}
			for _, o := range r.Orders {
				ordCode, ordMsg := splitFailReason(o.Reason)
				rows = append(rows, []string{
					r.RunDate, r.Status, runCode, runMsg,
					deref(o.OrderID), o.Symbol, o.OrderSide, o.Status, ordCode, ordMsg,
				})
			}
		}
		return writeCSV(w, []string{
			"run_date", "run_status", "run_reason_code", "run_reason_message",
			"order_id", "symbol", "order_side", "order_status", "order_reason_code", "order_reason_message",
		}, rows)
	case FormatTable:
		if len(page.Runs) == 0 {
			key := "output.strategy.runs.empty"
			if page.HasNext {
				key = "output.strategy.runs.emptyPage"
			}
			if _, err := fmt.Fprint(w, i18n.T(key)); err != nil {
				return err
			}
			return writeCursorNext(w, page.HasNext, page.NextCursor)
		}
		if _, err := fmt.Fprint(w, i18n.Tf("output.strategy.runs.count", len(page.Runs))); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.strategy.runs.header.date"),
			i18n.T("output.strategy.runs.header.status"),
			i18n.T("output.strategy.runs.header.orders"),
			i18n.T("output.strategy.runs.header.reason"),
		}
		rows := make([][]string, 0, len(page.Runs))
		for _, r := range page.Runs {
			rows = append(rows, []string{
				r.RunDate,
				r.Status,
				formatStrategyRunOrders(r.Orders),
				formatStrategyFailReason(r.Reason),
			})
		}
		if err := renderTable(w, headers, rows,
			AlignLeft, AlignLeft, AlignLeft, AlignLeft,
		); err != nil {
			return err
		}
		return writeCursorNext(w, page.HasNext, page.NextCursor)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func writeCursorNext(w io.Writer, hasNext bool, nextCursor string) error {
	if !hasNext || nextCursor == "" {
		return nil
	}
	_, err := fmt.Fprint(w, i18n.Tf("output.ledger.next", nextCursor))
	return err
}

func splitFailReason(r *domain.StrategyFailReason) (string, string) {
	if r == nil {
		return "", ""
	}
	return r.Code, r.Message
}

func formatStrategyFailReason(r *domain.StrategyFailReason) string {
	if r == nil {
		return "-"
	}
	if r.Message == "" {
		return dashIfEmpty(r.Code)
	}
	if r.Code == "" {
		return r.Message
	}
	return r.Code + ": " + r.Message
}

func formatStrategyRunOrders(orders []domain.StrategyRunOrder) string {
	if len(orders) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(orders))
	for _, o := range orders {
		entry := strings.TrimSpace(o.OrderSide + " " + o.Symbol)
		detail := o.Status
		if o.OrderID != nil && *o.OrderID != "" {
			detail += " " + *o.OrderID
		} else if o.Reason != nil && o.Reason.Code != "" {
			detail += ": " + o.Reason.Code
		}
		if detail != "" {
			entry += " (" + detail + ")"
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, ", ")
}
