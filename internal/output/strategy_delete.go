package output

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

var strategyOrderCSVHeader = []string{"history_checked", "runs_checked", "more_runs", "scheduled", "ordering", "ordered"}

func strategyOrderCSV(orders trading.StrategyOrders) []string {
	counts := []string{"", "", "", "", ""} // blank, not 0, when the history could not be read
	if orders.Checked {
		counts = []string{
			strconv.Itoa(orders.RunsChecked), strconv.FormatBool(orders.MoreRuns),
			strconv.Itoa(orders.Count("SCHEDULED")), strconv.Itoa(orders.Count("ORDERING")), strconv.Itoa(orders.Count("ORDERED")),
		}
	}
	return append([]string{strconv.FormatBool(orders.Checked)}, counts...)
}

// WriteStrategyDeletePreview renders what deleting a strategy would stop and
// what it would leave behind.
func WriteStrategyDeletePreview(w io.Writer, format Format, p trading.StrategyDeletePreview) error {
	p = ForTable(format, p)
	switch format {
	case FormatJSON:
		return writeJSON(w, p)
	case FormatCSV:
		return writeCSV(w, append([]string{
			"kind", "confirm_token", "live_ready", "mutation_ready",
			"strategy_id", "name", "status", "base_market", "end_date", "rule_count",
		}, append(strategyOrderCSVHeader, "warnings")...), [][]string{append([]string{
			p.Kind, p.ConfirmToken, strconv.FormatBool(p.LiveReady), strconv.FormatBool(p.MutationReady),
			p.Strategy.StrategyID, p.Strategy.Name, p.Strategy.Status, p.Strategy.BaseMarket, p.Strategy.EndDate, strconv.Itoa(p.RuleCount),
		}, append(strategyOrderCSV(p.RecentOrders), strings.Join(p.Warnings, " "))...)})
	case FormatTable:
		var b strings.Builder
		b.WriteString(i18n.T("output.strategy.delete.preview.title"))
		for _, f := range [][2]string{
			{i18n.T("output.strategy.header.id"), p.Strategy.StrategyID},
			{i18n.T("output.strategy.header.name"), p.Strategy.Name},
			{i18n.T("output.strategy.header.status"), p.Strategy.Status},
			{i18n.T("output.strategy.header.market"), p.Strategy.BaseMarket},
			{i18n.T("output.strategy.header.endDate"), p.Strategy.EndDate},
			{i18n.T("output.strategy.detail.rules"), strconv.Itoa(p.RuleCount)},
		} {
			fmt.Fprintf(&b, "%s: %s\n", f[0], f[1])
		}
		if !p.LiveReady {
			b.WriteString(i18n.T("output.strategy.delete.preview.ended"))
			_, err := io.WriteString(w, b.String())
			return err
		}
		b.WriteString(i18n.T("output.strategy.delete.preview.irreversible"))
		if err := writeStrategyOrders(&b, p.RecentOrders, false); err != nil {
			return err
		}
		if !p.MutationReady {
			b.WriteString(i18n.T("output.strategy.delete.preview.disabled"))
		}
		b.WriteString(i18n.Tf("output.strategy.delete.preview.confirm", p.ConfirmToken, p.ConfirmToken, idArg(p.Strategy.StrategyID)))
		_, err := io.WriteString(w, b.String())
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteStrategyDeleteResult renders an accepted delete. It never says that
// remaining orders were canceled: the API does not say so.
func WriteStrategyDeleteResult(w io.Writer, format Format, r trading.StrategyDeleteResult) error {
	r = ForTable(format, r)
	switch format {
	case FormatJSON:
		return writeJSON(w, r)
	case FormatCSV:
		return writeCSV(w, append([]string{
			"kind", "status", "strategy_id", "name", "strategy_status", "confirmed",
		}, append(strategyOrderCSVHeader, "warnings")...), [][]string{append([]string{
			r.Kind, r.Status, r.StrategyID, r.Name, r.StrategyStatus, strconv.FormatBool(r.Confirmed),
		}, append(strategyOrderCSV(r.RecentOrders), strings.Join(r.Warnings, " "))...)})
	case FormatTable:
		var b strings.Builder
		if r.Confirmed {
			b.WriteString(i18n.Tf("output.strategy.delete.done", r.Name, r.StrategyID))
		} else {
			b.WriteString(i18n.Tf("output.strategy.delete.unconfirmed", r.Name, r.StrategyID, dashIfEmpty(r.StrategyStatus), idArg(r.StrategyID)))
		}
		if err := writeStrategyOrders(&b, r.RecentOrders, true); err != nil {
			return err
		}
		b.WriteString(i18n.Tf("output.strategy.delete.recheck", idArg(r.StrategyID)))
		_, err := io.WriteString(w, b.String())
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func writeStrategyOrders(w io.Writer, orders trading.StrategyOrders, deleted bool) error {
	if !orders.Checked {
		_, err := io.WriteString(w, i18n.T("output.strategy.delete.orders.unchecked"))
		return err
	}
	more := ""
	if orders.MoreRuns {
		more = i18n.T("output.strategy.delete.orders.more")
	}
	if _, err := io.WriteString(w, i18n.Tf("output.strategy.delete.orders.scope", orders.RunsChecked, more)); err != nil {
		return err
	}
	if len(orders.Orders) == 0 {
		_, err := io.WriteString(w, i18n.T("output.strategy.delete.orders.none"))
		return err
	}
	rows := make([][]string, 0, len(orders.Orders))
	for _, o := range orders.Orders {
		rows = append(rows, []string{o.RunDate, o.Symbol, o.OrderSide, o.Status, dashIfEmpty(deref(o.OrderID))})
	}
	if err := renderTable(w, []string{
		i18n.T("output.strategy.runs.header.date"), i18n.T("output.strategy.delete.header.symbol"), i18n.T("output.strategy.delete.header.side"),
		i18n.T("output.strategy.header.status"), i18n.T("output.strategy.delete.header.orderId"),
	}, rows, AlignLeft, AlignLeft, AlignLeft, AlignLeft, AlignLeft); err != nil {
		return err
	}
	for _, note := range []struct{ status, key string }{
		{"ORDERED", "output.strategy.delete.orders.ordered"},
		{"ORDERING", "output.strategy.delete.orders.ordering"},
		{"SCHEDULED", "output.strategy.delete.orders.scheduled"},
	} {
		n := orders.Count(note.status)
		if n == 0 {
			continue
		}
		key := note.key
		if deleted && note.status == "SCHEDULED" {
			key += "After"
		}
		if _, err := io.WriteString(w, i18n.Tf(key, n)); err != nil {
			return err
		}
	}
	return nil
}

// idArg is id as the last argument of a printed command, where a leading "-"
// would otherwise be read as a flag.
func idArg(id string) string {
	if strings.HasPrefix(id, "-") {
		return "-- " + id
	}
	return id
}
