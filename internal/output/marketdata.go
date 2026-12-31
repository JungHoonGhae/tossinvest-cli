package output

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func WriteTrades(w io.Writer, format Format, list domain.TradeList) error {
	list = ForTable(format, list)
	switch format {
	case FormatJSON:
		return writeJSON(w, list)
	case FormatCSV:
		var csvRows [][]string
		for _, t := range list.Trades {
			csvRows = append(csvRows, []string{
				t.Time, formatFloat(t.Price), formatFloat(t.Volume),
				t.TradeType, formatFloat(t.CumulativeVolume),
			})
		}
		return writeCSV(w, []string{"time", "price", "volume", "trade_type", "cumulative_volume"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.trades.header.time"),
			i18n.T("output.trades.header.price"),
			i18n.T("output.trades.header.volume"),
			i18n.T("output.trades.header.side"),
		}
		rows := make([][]string, 0, len(list.Trades))
		for _, t := range list.Trades {
			side := t.TradeType
			switch t.TradeType {
			case "BUY":
				side = i18n.T("output.trades.side.buy")
			case "SELL":
				side = i18n.T("output.trades.side.sell")
			}
			rows = append(rows, []string{t.Time, formatKRW(t.Price), formatFloat(t.Volume), side})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WritePriceLimits(w io.Writer, format Format, pl domain.PriceLimits) error {
	pl = ForTable(format, pl)
	switch format {
	case FormatJSON:
		return writeJSON(w, pl)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"date", "upper_limit", "lower_limit"}); err != nil {
			return err
		}
		if err := cw.Write([]string{pl.Date, formatFloat(pl.UpperLimit), formatFloat(pl.LowerLimit)}); err != nil {
			return err
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		name := pl.Name
		if name == "" {
			name = pl.Symbol
		}
		_, err := fmt.Fprintf(w,
			"%s (%s) · %s\n"+i18n.T("output.priceLimits.upper")+": %s\n"+i18n.T("output.priceLimits.lower")+": %s\n",
			name, pl.ProductCode, pl.Date,
			formatKRW(pl.UpperLimit), formatKRW(pl.LowerLimit),
		)
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteStockWarnings(w io.Writer, format Format, sw domain.StockWarnings) error {
	sw = ForTable(format, sw)
	switch format {
	case FormatJSON:
		return writeJSON(w, sw)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range sw.Warnings {
			csvRows = append(csvRows, []string{x.Type, x.Title, x.Text, x.Level})
		}
		return writeCSV(w, []string{"type", "title", "text", "level"}, csvRows)
	case FormatTable:
		name := sw.Name
		if name == "" {
			name = sw.Symbol
		}
		if len(sw.Warnings) == 0 {
			_, err := fmt.Fprintf(w, i18n.T("output.warnings.none"), name, sw.ProductCode)
			return err
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.warnings.count"), name, sw.ProductCode, len(sw.Warnings)); err != nil {
			return err
		}
		for _, x := range sw.Warnings {
			label := x.Title
			if label == "" {
				label = x.Type
			}
			line := "• " + label
			if x.Text != "" {
				line += " — " + x.Text
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteTradingHours(w io.Writer, format Format, th domain.TradingHours) error {
	th = ForTable(format, th)
	switch format {
	case FormatJSON:
		return writeJSON(w, th)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"market", "session", "date", "start_time", "end_time"}); err != nil {
			return err
		}
		for _, row := range [][]string{
			{"KR", "today", th.KR.Date, th.KR.StartTime, th.KR.EndTime},
			{"US", "today", th.US.Date, th.US.StartTime, th.US.EndTime},
			{"KR", "next", th.NextKR.Date, th.NextKR.StartTime, th.NextKR.EndTime},
			{"US", "next", th.NextUS.Date, th.NextUS.StartTime, th.NextUS.EndTime},
		} {
			if err := cw.Write(row); err != nil {
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		headers := []string{
			i18n.T("output.hours.header.market"),
			i18n.T("output.hours.header.session"),
			i18n.T("output.hours.header.date"),
			i18n.T("output.hours.header.open"),
			i18n.T("output.hours.header.close"),
		}
		today := i18n.T("output.hours.session.today")
		next := i18n.T("output.hours.session.next")
		rows := [][]string{
			{"KR", today, th.KR.Date, sessionTime(th.KR.StartTime), sessionTime(th.KR.EndTime)},
			{"US", today, th.US.Date, sessionTime(th.US.StartTime), sessionTime(th.US.EndTime)},
		}
		// Also show the next business day when today's session is closed.
		if th.KR.StartTime == "" && th.NextKR.Date != "" {
			rows = append(rows, []string{"KR", next, th.NextKR.Date, sessionTime(th.NextKR.StartTime), sessionTime(th.NextKR.EndTime)})
		}
		if th.US.StartTime == "" && th.NextUS.Date != "" {
			rows = append(rows, []string{"US", next, th.NextUS.Date, sessionTime(th.NextUS.StartTime), sessionTime(th.NextUS.EndTime)})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteExchangeRates(w io.Writer, format Format, er domain.ExchangeRates) error {
	er = ForTable(format, er)
	switch format {
	case FormatJSON:
		return writeJSON(w, er)
	case FormatCSV:
		var csvRows [][]string
		for _, r := range er.Rates {
			csvRows = append(csvRows, []string{r.Code, r.Name, formatFloat(r.Base), formatFloat(r.Close)})
		}
		return writeCSV(w, []string{"code", "name", "base", "close"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.fx.header.name"),
			i18n.T("output.fx.header.base"),
			i18n.T("output.fx.header.current"),
		}
		rows := make([][]string, 0, len(er.Rates))
		for _, r := range er.Rates {
			rows = append(rows, []string{r.Name, formatFloat(r.Base), formatFloat(r.Close)})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteScreenerPresets(w io.Writer, format Format, sp domain.ScreenerPresets) error {
	sp = ForTable(format, sp)
	switch format {
	case FormatJSON:
		return writeJSON(w, sp)
	case FormatCSV:
		var csvRows [][]string
		for _, p := range sp.Presets {
			csvRows = append(csvRows, []string{p.ID, p.Name, p.Description})
		}
		return writeCSV(w, []string{"id", "name", "description"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.screener.presets.header.id"),
			i18n.T("output.screener.presets.header.name"),
			i18n.T("output.screener.presets.header.description"),
		}
		rows := make([][]string, 0, len(sp.Presets))
		for _, p := range sp.Presets {
			rows = append(rows, []string{p.ID, p.Name, p.Description})
		}
		if err := renderTable(w, headers, rows); err != nil {
			return err
		}
		_, err := fmt.Fprint(w, i18n.T("output.screener.presets.hint"))
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteScreenerResult(w io.Writer, format Format, sr domain.ScreenerResult) error {
	sr = ForTable(format, sr)
	switch format {
	case FormatJSON:
		return writeJSON(w, sr)
	case FormatCSV:
		var csvRows [][]string
		for _, s := range sr.Stocks {
			csvRows = append(csvRows, []string{
				s.ProductCode, s.Name, formatFloat(s.Close), formatFloat(s.Change), formatFloat(s.ChangeRate),
			})
		}
		return writeCSV(w, []string{"product_code", "name", "close", "change", "change_rate"}, csvRows)
	case FormatTable:
		if _, err := fmt.Fprintf(w, i18n.T("output.screener.result.header"),
			sr.PresetName, sr.Nation, sr.TotalCount, len(sr.Stocks)); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.screener.result.header.symbol"),
			i18n.T("output.screener.result.header.name"),
			i18n.T("output.screener.result.header.price"),
			i18n.T("output.screener.result.header.changeRate"),
		}
		rows := make([][]string, 0, len(sr.Stocks))
		for _, s := range sr.Stocks {
			rows = append(rows, []string{s.ProductCode, s.Name, formatFloat(s.Close), formatPct(s.ChangeRate)})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteAISignals(w io.Writer, format Format, sg domain.AISignals) error {
	sg = ForTable(format, sg)
	switch format {
	case FormatJSON:
		return writeJSON(w, sg)
	case FormatCSV:
		var csvRows [][]string
		for _, s := range sg.Signals {
			csvRows = append(csvRows, []string{s.AssetName, s.Title, s.Keyword, s.Fluctuation, s.StockCode})
		}
		return writeCSV(w, []string{"asset_name", "title", "keyword", "fluctuation", "stock_code"}, csvRows)
	case FormatTable:
		label := sg.Label
		if label == "" {
			label = i18n.T("output.signals.defaultLabel")
		}
		if _, err := fmt.Fprintf(w, "%s\n", label); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.signals.header.symbol"),
			i18n.T("output.signals.header.signal"),
			i18n.T("output.signals.header.keyword"),
			i18n.T("output.signals.header.change"),
		}
		rows := make([][]string, 0, len(sg.Signals))
		for _, s := range sg.Signals {
			rows = append(rows, []string{s.AssetName, s.Title, s.Keyword, s.Fluctuation})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteTradingFlows(w io.Writer, format Format, tf domain.TradingFlows) error {
	tf = ForTable(format, tf)
	switch format {
	case FormatJSON:
		return writeJSON(w, tf)
	case FormatCSV:
		var csvRows [][]string
		for _, f := range tf.Flows {
			csvRows = append(csvRows, []string{
				f.Date, formatFloat(f.NetIndividuals), formatFloat(f.NetForeigner), formatFloat(f.NetInstitution),
			})
		}
		return writeCSV(w, []string{"date", "net_individuals", "net_foreigner", "net_institution"}, csvRows)
	case FormatTable:
		name := tf.Name
		if name == "" {
			name = tf.Symbol
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.flows.title"), name, tf.ProductCode); err != nil {
			return err
		}
		headers := []string{
			i18n.T("output.flows.header.date"),
			i18n.T("output.flows.header.individual"),
			i18n.T("output.flows.header.foreign"),
			i18n.T("output.flows.header.institution"),
		}
		rows := make([][]string, 0, len(tf.Flows))
		for _, f := range tf.Flows {
			rows = append(rows, []string{
				f.Date, signedInt(f.NetIndividuals), signedInt(f.NetForeigner), signedInt(f.NetInstitution),
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// signedInt formats a net volume with explicit +/- sign and thousands commas.
func signedInt(v float64) string {
	s := formatKRW(v)
	if v > 0 {
		return "+" + s
	}
	return s
}

func WriteMarketIndices(w io.Writer, format Format, mi domain.MarketIndices) error {
	mi = ForTable(format, mi)
	switch format {
	case FormatJSON:
		return writeJSON(w, mi)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range mi.Indices {
			csvRows = append(csvRows, []string{
				x.Code, x.Name, x.Nation, formatFloat(x.Latest), formatFloat(x.Base),
				formatFloat(x.Change), formatFloat(x.ChangeRate),
			})
		}
		return writeCSV(w, []string{"code", "name", "nation", "latest", "base", "change", "change_rate"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.indices.header.index"),
			i18n.T("output.indices.header.code"),
			i18n.T("output.indices.header.current"),
			i18n.T("output.indices.header.change"),
			i18n.T("output.indices.header.changeRate"),
		}
		rows := make([][]string, 0, len(mi.Indices))
		for _, x := range mi.Indices {
			sign := ""
			if x.Change > 0 {
				sign = "+"
			}
			rows = append(rows, []string{
				x.Name,
				x.Code,
				fmt.Sprintf("%.2f", x.Latest),
				sign + fmt.Sprintf("%.2f", x.Change),
				formatPct(x.ChangeRate),
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteIndexQuote renders a single index's detailed quote.
func WriteIndexQuote(w io.Writer, format Format, q domain.IndexQuote) error {
	q = ForTable(format, q)
	marketOpen := ""
	if q.MarketOpen != nil {
		marketOpen = strconv.FormatBool(*q.MarketOpen)
	}
	switch format {
	case FormatJSON:
		return writeJSON(w, q)
	case FormatCSV:
		return writeCSV(w,
			// Keep the released ten-column prefix stable; append enrichment fields.
			[]string{"code", "name", "open", "high", "low", "close", "change", "change_rate", "high_52w", "low_52w", "nation", "base", "volume", "price_feed_code", "price_feed_description", "trading_start_at", "trading_end_at", "market_open"},
			[][]string{{
				q.Code, q.Name, formatFloat(q.Open), formatFloat(q.High), formatFloat(q.Low), formatFloat(q.Close),
				formatFloat(q.Change), formatFloat(q.ChangeRate), formatFloat(q.High52w), formatFloat(q.Low52w), q.Nation, formatFloat(q.Base), formatFloat(q.Volume),
				q.PriceFeed.Code, q.PriceFeed.Description, optionalText(q.TradingStartAt), optionalText(q.TradingEndAt), marketOpen,
			}},
		)
	case FormatTable:
		sign := ""
		if q.Change > 0 {
			sign = "+"
		}
		fmt.Fprintf(w, "%s (%s)\n", q.Name, q.Code)
		fmt.Fprintf(w, "  %-8s %.2f  (%s%.2f, %s)\n", i18n.T("output.indexQuote.current"), q.Close, sign, q.Change, formatPct(q.ChangeRate))
		fmt.Fprintf(w, "  %-8s %.2f / %.2f / %.2f\n", i18n.T("output.indexQuote.ohl"), q.Open, q.High, q.Low)
		if q.High52w != 0 || q.Low52w != 0 {
			fmt.Fprintf(w, "  %-8s %s %.2f / %s %.2f\n", i18n.T("output.indexQuote.week52"), i18n.T("output.indexQuote.week52.high"), q.High52w, i18n.T("output.indexQuote.week52.low"), q.Low52w)
		}
		if q.Volume != 0 {
			fmt.Fprintf(w, "  %-8s %s\n", i18n.T("output.indexQuote.volume"), formatFloat(q.Volume))
		}
		session := "-"
		if start, end := optionalText(q.TradingStartAt), optionalText(q.TradingEndAt); start != "" || end != "" {
			session = start + " - " + end
		}
		if marketOpen == "" {
			marketOpen = "-"
		}
		fmt.Fprintf(w, "  %-8s %s\n", i18n.T("output.indexQuote.session"), session)
		fmt.Fprintf(w, "  %-8s %s\n", i18n.T("output.indexQuote.marketOpen"), marketOpen)
		if q.PriceFeed.Code != "" || q.PriceFeed.Description != "" {
			fmt.Fprintf(w, "  %-8s %s (%s)\n", i18n.T("output.indexQuote.priceFeed"), q.PriceFeed.Code, q.PriceFeed.Description)
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteStockRanking(w io.Writer, format Format, sr domain.StockRanking) error {
	sr = ForTable(format, sr)
	switch format {
	case FormatJSON:
		return writeJSON(w, sr)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range sr.Stocks {
			csvRows = append(csvRows, []string{
				fmt.Sprintf("%d", x.Rank), x.Symbol, x.Name, x.Market, x.ProductCode,
			})
		}
		return writeCSV(w, []string{"rank", "symbol", "name", "market", "product_code"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.ranking.header.rank"),
			i18n.T("output.ranking.header.symbol"),
			i18n.T("output.ranking.header.name"),
			i18n.T("output.ranking.header.market"),
		}
		rows := make([][]string, 0, len(sr.Stocks))
		for _, x := range sr.Stocks {
			rows = append(rows, []string{fmt.Sprintf("%d", x.Rank), x.Symbol, x.Name, x.Market})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// sessionTime trims the "HH:MM:SS.mmm" wire format down to "HH:MM", and shows a
// dash for a closed/holiday session (null → empty string).
func sessionTime(s string) string {
	if s == "" {
		return i18n.T("output.session.closed")
	}
	if len(s) >= 5 {
		return s[:5]
	}
	return s
}

// WriteOrderBook renders the bid/ask depth ladder (호가). Offers (매도) are
// printed high-to-low above the spread, bids (매수) below, matching how a
// Korean orderbook ladder reads top-to-bottom.
func WriteOrderBook(w io.Writer, format Format, ob domain.OrderBook) error {
	ob = ForTable(format, ob)
	switch format {
	case FormatJSON:
		return writeJSON(w, ob)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"side", "level", "price", "volume"}); err != nil {
			return err
		}
		for i, lv := range ob.Offers {
			if err := cw.Write([]string{"offer", fmt.Sprintf("%d", i+1), formatFloat(lv.Price), formatFloat(lv.Volume)}); err != nil {
				return err
			}
		}
		for i, lv := range ob.Bids {
			if err := cw.Write([]string{"bid", fmt.Sprintf("%d", i+1), formatFloat(lv.Price), formatFloat(lv.Volume)}); err != nil {
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		name := ob.Name
		if name == "" {
			name = ob.Symbol
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.orderbook.title"), name, ob.ProductCode); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%-12s %12s  %s\n", i18n.T("output.orderbook.header.volume"), i18n.T("output.orderbook.header.price"), i18n.T("output.orderbook.asks")); err != nil {
			return err
		}
		// Offers high-to-low (worst ask at top, best ask just above spread).
		for i := len(ob.Offers) - 1; i >= 0; i-- {
			lv := ob.Offers[i]
			if _, err := fmt.Fprintf(w, "%12s  %12s\n", formatFloat(lv.Volume), formatKRW(lv.Price)); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "%s\n", "──────────────────────────"); err != nil {
			return err
		}
		// Bids best-first (highest bid just below spread).
		for _, lv := range ob.Bids {
			if _, err := fmt.Fprintf(w, "%12s  %12s  %s\n", formatKRW(lv.Price), formatFloat(lv.Volume), i18n.T("output.orderbook.bids")); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintf(w, i18n.T("output.orderbook.totalLine"), formatFloat(ob.TotalOffer), formatFloat(ob.TotalBid))
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteSellableQuantity renders how many shares can be sold now.
func WriteSellableQuantity(w io.Writer, format Format, sq domain.SellableQuantity) error {
	sq = ForTable(format, sq)
	switch format {
	case FormatJSON:
		return writeJSON(w, sq)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"product_code", "symbol", "sellable_quantity"}); err != nil {
			return err
		}
		if err := cw.Write([]string{sq.ProductCode, sq.Symbol, formatFloat(sq.Quantity)}); err != nil {
			return err
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		name := sq.Name
		if name == "" {
			name = sq.Symbol
		}
		_, err := fmt.Fprintf(w, i18n.T("output.sellable.line"), name, sq.ProductCode, formatFloat(sq.Quantity))
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteCommission renders the commission and tax rate for a symbol.
func WriteCommission(w io.Writer, format Format, c domain.Commission) error {
	c = ForTable(format, c)
	switch format {
	case FormatJSON:
		return writeJSON(w, c)
	case FormatCSV:
		cw := csv.NewWriter(w)
		// 헤더에 단위를 박는다. 값은 소수 비율(0.00015 = 0.015%)이라 이름만 보고
		// 퍼센트로 읽으면 100배 어긋난다 — 표는 퍼센트, CSV·JSON 은 원값이다.
		if err := cw.Write([]string{"product_code", "symbol", "commission_rate_ratio", "tax_rate_ratio"}); err != nil {
			return err
		}
		if err := cw.Write([]string{c.ProductCode, c.Symbol, formatFloat(c.CommissionRate), formatFloat(c.TaxRate)}); err != nil {
			return err
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		name := c.Name
		if name == "" {
			name = c.Symbol
		}
		_, err := fmt.Fprintf(w, i18n.T("output.commission.line"),
			name, c.ProductCode, formatPercent(c.CommissionRate), formatPercent(c.TaxRate))
		return err
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// formatPercent renders a fractional rate (0.002) as a percent string (0.2%).
func formatPercent(rate float64) string {
	return formatFloat(rate*100) + "%"
}

// WriteInvestorRankings renders per-investor-type net-buy rankings.
func WriteInvestorRankings(w io.Writer, format Format, ir domain.InvestorRankings) error {
	ir = ForTable(format, ir)
	switch format {
	case FormatJSON:
		return writeJSON(w, ir)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"investor_type", "rank", "product_code", "name", "net_buy_amount", "close"}); err != nil {
			return err
		}
		for _, r := range ir.Rankings {
			for _, s := range r.Stocks {
				if err := cw.Write([]string{r.InvestorType, fmt.Sprintf("%d", s.Rank), s.ProductCode, s.Name, formatFloat(s.NetBuyAmount), formatFloat(s.Close)}); err != nil {
					return err
				}
			}
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		for _, r := range ir.Rankings {
			if _, err := fmt.Fprintf(w, i18n.T("output.investorRankings.header"), r.InvestorType); err != nil {
				return err
			}
			headers := []string{
				i18n.T("output.investorRankings.header.rank"),
				i18n.T("output.investorRankings.header.name"),
				i18n.T("output.investorRankings.header.netBuy"),
			}
			var rows [][]string
			for _, s := range r.Stocks {
				rows = append(rows, []string{
					fmt.Sprintf("%d", s.Rank),
					s.Name,
					formatKRW(s.NetBuyAmount),
				})
			}
			aligns := []Align{AlignRight, AlignLeft, AlignRight}
			if err := renderTable(w, headers, rows, aligns...); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteEarningCalls renders the upcoming earnings-call calendar.
func WriteEarningCalls(w io.Writer, format Format, ec domain.EarningCalls) error {
	ec = ForTable(format, ec)
	switch format {
	case FormatJSON:
		return writeJSON(w, ec)
	case FormatCSV:
		var csvRows [][]string
		for _, e := range ec.Events {
			csvRows = append(csvRows, []string{strconv.FormatInt(e.EventID, 10), e.LiveAt, e.CompanyName, e.CompanyCode, e.Title, e.Status, e.Category})
		}
		return writeCSV(w, []string{"event_id", "live_at", "company_name", "company_code", "title", "status", "category"}, csvRows)
	case FormatTable:
		if len(ec.Events) == 0 {
			_, err := fmt.Fprint(w, i18n.T("output.earnings.empty"))
			return err
		}
		headers := []string{
			i18n.T("output.earnings.header.eventID"),
			i18n.T("output.earnings.header.dateTime"),
			i18n.T("output.earnings.header.company"),
			i18n.T("output.earnings.header.category"),
		}
		var rows [][]string
		for _, e := range ec.Events {
			when := e.LiveAt
			if len(when) >= 16 {
				when = when[:16]
			}
			rows = append(rows, []string{strconv.FormatInt(e.EventID, 10), when, e.CompanyName, e.Category})
		}

		return renderTable(w, headers, rows, AlignRight, AlignLeft, AlignLeft, AlignLeft)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// divAmt renders a dual-currency dividend amount (e.g. "1,234,567원  $1,234.56").
func divAmt(a domain.DividendAmount) string {
	s := formatKRW(a.KRW) + i18n.T("output.dividends.krwSuffix")
	if a.USD != 0 {
		s += fmt.Sprintf("  $%s", formatFloat(a.USD))
	}
	return s
}

// WriteDividends renders an annual dividend report.
func WriteDividends(w io.Writer, format Format, d domain.Dividends) error {
	d = ForTable(format, d)
	switch format {
	case FormatJSON:
		return writeJSON(w, d)
	case FormatCSV:
		var csvRows [][]string
		for _, m := range d.Monthly {
			csvRows = append(csvRows, []string{fmt.Sprintf("%d", m.Month), formatFloat(m.Summary.Total.KRW), formatFloat(m.Summary.Total.USD)})
		}
		return writeCSV(w, []string{"month", "total_krw", "total_usd"}, csvRows)
	case FormatTable:
		basis := i18n.T("output.dividends.basis.receivedEstimated")
		if d.ByPaymentDate {
			basis = i18n.T("output.dividends.basis.paymentDate")
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.dividends.yearHeader"), d.Year, basis); err != nil {
			return err
		}
		fmt.Fprintf(w, "  %-7s  %s\n", i18n.T("output.dividends.total"), divAmt(d.Summary.Total))
		fmt.Fprintf(w, "  %-7s  %s\n", i18n.T("output.dividends.paid"), divAmt(d.Summary.Paid))
		fmt.Fprintf(w, "  %-7s  %s\n", i18n.T("output.dividends.estimated"), divAmt(d.Summary.Estimated))
		if d.Summary.Tax != nil {
			fmt.Fprintf(w, "  %-7s  %s\n", i18n.T("output.dividends.tax"), divAmt(*d.Summary.Tax))
		}
		if len(d.Regions) > 0 {
			fmt.Fprint(w, i18n.T("output.dividends.byRegion"))
			for _, r := range d.Regions {
				fmt.Fprintf(w, "  %-3s  %s\n", strings.ToUpper(r.Region), divAmt(r.Summary.Total))
			}
		}
		if len(d.Monthly) > 0 {
			fmt.Fprint(w, i18n.T("output.dividends.byMonth"))
			for _, m := range d.Monthly {
				if m.Summary.Total.KRW == 0 && m.Summary.Total.USD == 0 {
					continue
				}
				fmt.Fprintf(w, "  %2d%s  %s\n", m.Month, i18n.T("output.dividends.monthSuffix"), divAmt(m.Summary.Total))
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteCommunityRanking renders a community leaderboard. Columns vary by type.
func WriteCommunityRanking(w io.Writer, format Format, r domain.CommunityRanking) error {
	r = ForTable(format, r)
	switch format {
	case FormatJSON:
		return writeJSON(w, r)
	case FormatCSV:
		var csvRows [][]string
		for _, u := range r.Users {
			csvRows = append(csvRows, []string{
				fmt.Sprintf("%d", u.Rank), u.Nickname, fmt.Sprintf("%d", u.UserProfileID), u.Description,
				formatFloat(u.ProfitAmountKRW), formatFloat(u.ProfitRate),
				fmt.Sprintf("%d", u.FollowingCount), fmt.Sprintf("%d", u.FollowingIncrease),
			})
		}
		return writeCSV(w, []string{"rank", "nickname", "user_profile_id", "description", "profit_amount_krw", "profit_rate", "following_count", "following_increase"}, csvRows)
	case FormatTable:
		if len(r.Users) == 0 {
			_, err := fmt.Fprint(w, i18n.T("output.community.empty"))
			return err
		}
		switch r.Type {
		case "TOP_10_PROFIT_ROSS_AMOUNT":
			headers := []string{
				i18n.T("output.community.header.rank"),
				i18n.T("output.community.header.nickname"),
				i18n.T("output.community.header.profit"),
				i18n.T("output.community.header.rate"),
			}
			aligns := []Align{AlignRight, AlignLeft, AlignRight, AlignRight}
			var rows [][]string
			for _, u := range r.Users {
				rows = append(rows, []string{
					fmt.Sprintf("%d", u.Rank),
					u.Nickname,
					formatKRW(u.ProfitAmountKRW) + i18n.T("output.community.krwSuffix"),
					fmt.Sprintf("%.1f%%", u.ProfitRate*100),
				})
			}
			return renderTable(w, headers, rows, aligns...)
		case "TOP_10_FOLLOWING_INCREASE":
			headers := []string{
				i18n.T("output.community.header.rank"),
				i18n.T("output.community.header.nickname"),
				i18n.T("output.community.header.followers"),
				i18n.T("output.community.header.change"),
			}
			aligns := []Align{AlignRight, AlignLeft, AlignRight, AlignRight}
			var rows [][]string
			for _, u := range r.Users {
				rows = append(rows, []string{
					fmt.Sprintf("%d", u.Rank),
					u.Nickname,
					fmt.Sprintf("%d", u.FollowingCount),
					fmt.Sprintf("+%d", u.FollowingIncrease),
				})
			}
			return renderTable(w, headers, rows, aligns...)
		default: // INFLUENCER
			headers := []string{
				i18n.T("output.community.header.rank"),
				i18n.T("output.community.header.nickname"),
				i18n.T("output.community.header.description"),
			}
			aligns := []Align{AlignRight, AlignLeft, AlignLeft}
			var rows [][]string
			for _, u := range r.Users {
				desc := strings.ReplaceAll(u.Description, "\n", " ")
				rows = append(rows, []string{
					fmt.Sprintf("%d", u.Rank),
					u.Nickname,
					desc,
				})
			}
			return renderTable(w, headers, rows, aligns...)
		}
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteSectors renders an industry (TICS) list with fluctuation rates.
// WriteInvestorTradingRankings renders official net-buy and net-sell leaders.
// Each list keeps its own rank column because the two are ranked independently.
func WriteInvestorTradingRankings(w io.Writer, format Format, r domain.InvestorTradingRankings) error {
	r = ForTable(format, r)
	switch format {
	case FormatJSON:
		return writeJSON(w, r)
	case FormatCSV:
		var rows [][]string
		for _, inv := range r.Investors {
			rankedAt := ""
			if inv.RankedAt != nil {
				rankedAt = *inv.RankedAt
			}
			rows = appendInvestorTradingCSV(rows, inv.Investor, rankedAt, "net_buy", inv.NetBuy)
			rows = appendInvestorTradingCSV(rows, inv.Investor, rankedAt, "net_sell", inv.NetSell)
		}
		return writeCSV(w, []string{"investor", "ranked_at", "side", "rank", "symbol", "currency", "amount"}, rows)
	case FormatTable:
		for _, inv := range r.Investors {
			rankedAt := i18n.T("output.investorTrading.noData")
			if inv.RankedAt != nil {
				rankedAt = *inv.RankedAt
			}
			if _, err := fmt.Fprintf(w, i18n.T("output.investorTrading.header"), i18n.T("output.investorTrading."+inv.Investor), rankedAt); err != nil {
				return err
			}
			var rows [][]string
			for i := 0; i < max(len(inv.NetBuy), len(inv.NetSell)); i++ {
				rows = append(rows, append(investorTradingCells(inv.NetBuy, i), investorTradingCells(inv.NetSell, i)...))
			}
			headers := []string{
				i18n.T("output.investorRankings.header.rank"), i18n.T("output.investorTrading.header.netBuy"), i18n.T("output.investorTrading.header.amount"),
				i18n.T("output.investorRankings.header.rank"), i18n.T("output.investorTrading.header.netSell"), i18n.T("output.investorTrading.header.amount"),
			}
			if err := renderTable(w, headers, rows, AlignRight, AlignLeft, AlignRight, AlignRight, AlignLeft, AlignRight); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func appendInvestorTradingCSV(rows [][]string, investor, rankedAt, side string, items []domain.InvestorTradingRankItem) [][]string {
	for _, x := range items {
		rows = append(rows, []string{investor, rankedAt, side, fmt.Sprintf("%d", x.Rank), x.Symbol, x.Currency, strconv.FormatFloat(x.Amount, 'f', -1, 64)})
	}
	return rows
}

func investorTradingCells(items []domain.InvestorTradingRankItem, i int) []string {
	if i >= len(items) {
		return []string{"", "", ""}
	}
	return []string{fmt.Sprintf("%d", items[i].Rank), items[i].Symbol, formatKRW(items[i].Amount)}
}

// WriteThemeRankings renders the TICS theme fluctuation ranking. Table output
// colours the change rate (KR convention: red up / blue down) only when the
// colour gate is on; JSON/CSV are byte-identical regardless.
func WriteThemeRankings(w io.Writer, format Format, r domain.ThemeRankings) error {
	r = ForTable(format, r)
	switch format {
	case FormatJSON:
		return writeJSON(w, r)
	case FormatCSV:
		var csvRows [][]string
		for _, t := range r.Items {
			csvRows = append(csvRows, []string{
				fmt.Sprintf("%d", t.Ranking), t.TicsID, t.Title,
				formatFloat(t.ChangeRate), fmt.Sprintf("%d", t.RiseCompanyCount), fmt.Sprintf("%d", t.TotalCount),
			})
		}
		return writeCSV(w, []string{"ranking", "tics_id", "title", "change_rate", "rise_company_count", "total_count"}, csvRows)
	case FormatTable:
		if len(r.Items) == 0 {
			_, err := fmt.Fprint(w, i18n.T("output.themes.empty"))
			return err
		}
		enabled := colorEnabled(w, format)
		headers := []string{
			i18n.T("output.themes.header.theme"),
			i18n.T("output.themes.header.changeRate"),
			i18n.T("output.themes.header.riseTotal"),
		}
		disp := make([][]string, 0, len(r.Items))
		for _, t := range r.Items {
			name := fmt.Sprintf("%2d. %s", t.Ranking, t.Title)
			rate := fmt.Sprintf("%+.2f%%", t.ChangeRate)
			rise := fmt.Sprintf("%d/%d", t.RiseCompanyCount, t.TotalCount)
			disp = append(disp, []string{name, profitText(rate, t.ChangeRate, enabled), rise})
		}
		return renderTable(w, headers, disp)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func WriteSectors(w io.Writer, format Format, sectors domain.Sectors) error {
	sectors = ForTable(format, sectors)
	list := sectors.Items
	switch format {
	case FormatJSON:
		return writeJSON(w, sectors)
	case FormatCSV:
		var csvRows [][]string
		for _, s := range list {
			csvRows = append(csvRows, []string{
				fmt.Sprintf("%d", s.ID), s.Title, fmt.Sprintf("%d", s.CompanyCount),
				formatFloat(s.OneDayRate), formatFloat(s.OneMonthRate), formatFloat(s.OneYearRate),
			})
		}
		return writeCSV(w, []string{"id", "title", "company_count", "one_day_rate", "one_month_rate", "one_year_rate"}, csvRows)
	case FormatTable:
		if len(list) == 0 {
			_, err := fmt.Fprint(w, i18n.T("output.sectors.empty"))
			return err
		}
		enabled := colorEnabled(w, format)
		headers := []string{
			i18n.T("output.sectors.header.sector"),
			i18n.T("output.sectors.header.count"),
			i18n.T("output.sectors.header.oneDay"),
			i18n.T("output.sectors.header.oneMonth"),
			i18n.T("output.sectors.header.oneYear"),
		}
		aligns := []Align{AlignLeft, AlignRight, AlignRight, AlignRight, AlignRight}
		disp := make([][]string, 0, len(list))
		for _, s := range list {
			dStr := fmt.Sprintf("%+.2f%%", s.OneDayRate)
			mStr := fmt.Sprintf("%+.2f%%", s.OneMonthRate)
			yStr := fmt.Sprintf("%+.2f%%", s.OneYearRate)
			disp = append(disp, []string{
				s.Title,
				fmt.Sprintf("%d", s.CompanyCount),
				profitText(dStr, s.OneDayRate, enabled),
				profitText(mStr, s.OneMonthRate, enabled),
				profitText(yStr, s.OneYearRate, enabled),
			})
		}
		return renderTable(w, headers, disp, aligns...)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteNewsBriefing renders the personalized AI news briefing.
func WriteNewsBriefing(w io.Writer, format Format, b domain.NewsBriefing) error {
	b = ForTable(format, b)
	switch format {
	case FormatJSON:
		return writeJSON(w, b)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"category", "title", "agency", "created_at"}); err != nil {
			return err
		}
		for _, it := range b.Items {
			for _, n := range it.News {
				if err := cw.Write([]string{it.CategoryType, n.Title, n.Agency, n.CreatedAt}); err != nil {
					return err
				}
			}
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		if len(b.Items) == 0 {
			_, err := fmt.Fprint(w, i18n.T("output.briefing.empty"))
			return err
		}
		for _, it := range b.Items {
			header := it.CategoryType
			if len(it.Keywords) > 0 {
				header += " · " + strings.Join(it.Keywords, ", ")
			}
			if _, err := fmt.Fprintf(w, "\n[%s]\n", header); err != nil {
				return err
			}
			if it.ReasoningTitle != "" || it.AssetName != "" {
				asset := it.AssetName
				if it.AssetCode != "" {
					asset += " (" + it.AssetCode + ")"
				}
				if _, err := fmt.Fprintf(w, "  %s · %.2f%% · %s\n", asset, it.ProfitLossRate, it.ReasoningTitle); err != nil {
					return err
				}
			}
			for _, n := range it.News {
				agency := n.Agency
				if agency != "" {
					agency = " (" + agency + ")"
				}
				if _, err := fmt.Fprintf(w, "  · %s%s\n", n.Title, agency); err != nil {
					return err
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteRanking renders the official stock ranking (거래대금/등락률 상위 등).
func WriteRanking(w io.Writer, format Format, r domain.Ranking) error {
	r = ForTable(format, r)
	switch format {
	case FormatJSON:
		return writeJSON(w, r)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range r.Items {
			csvRows = append(csvRows, []string{
				fmt.Sprintf("%d", x.Rank), x.Symbol, x.Currency,
				strconv.FormatFloat(x.LastPrice, 'f', -1, 64),
				strconv.FormatFloat(x.BasePrice, 'f', -1, 64),
				strconv.FormatFloat(x.ChangeRate, 'f', -1, 64),
				strconv.FormatFloat(x.TradingVolume, 'f', -1, 64),
				strconv.FormatFloat(x.TradingAmount, 'f', -1, 64),
			})
		}
		return writeCSV(w, []string{"rank", "symbol", "currency", "last_price", "base_price", "change_rate", "trading_volume", "trading_amount"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.officialRanking.header.rank"),
			i18n.T("output.officialRanking.header.symbol"),
			i18n.T("output.officialRanking.header.price"),
			i18n.T("output.officialRanking.header.changeRate"),
			i18n.T("output.officialRanking.header.amount"),
		}
		rows := make([][]string, 0, len(r.Items))
		for _, x := range r.Items {
			rows = append(rows, []string{
				fmt.Sprintf("%d", x.Rank),
				x.Symbol,
				strconv.FormatFloat(x.LastPrice, 'f', -1, 64),
				fmt.Sprintf("%.2f%%", x.ChangeRate*100),
				strconv.FormatFloat(x.TradingAmount, 'f', -1, 64),
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteMarketIndicatorPrices renders official market-indicator current prices.
func WriteMarketIndicatorPrices(w io.Writer, format Format, p domain.MarketIndicatorPrices) error {
	p = ForTable(format, p)
	switch format {
	case FormatJSON:
		return writeJSON(w, p)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range p.Indicators {
			csvRows = append(csvRows, []string{x.Symbol, strconv.FormatFloat(x.LastPrice, 'f', -1, 64), x.Timestamp})
		}
		return writeCSV(w, []string{"symbol", "last_price", "timestamp"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.marketIndicator.header.symbol"),
			i18n.T("output.marketIndicator.header.price"),
			i18n.T("output.marketIndicator.header.time"),
		}
		rows := make([][]string, 0, len(p.Indicators))
		for _, x := range p.Indicators {
			rows = append(rows, []string{x.Symbol, strconv.FormatFloat(x.LastPrice, 'f', -1, 64), x.Timestamp})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteMarketIndicatorCandles renders official market-indicator OHLCV candles.
func WriteMarketIndicatorCandles(w io.Writer, format Format, c domain.MarketIndicatorCandles) error {
	c = ForTable(format, c)
	switch format {
	case FormatJSON:
		return writeJSON(w, c)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range c.Candles {
			csvRows = append(csvRows, []string{
				x.Timestamp,
				strconv.FormatFloat(x.Open, 'f', -1, 64),
				strconv.FormatFloat(x.High, 'f', -1, 64),
				strconv.FormatFloat(x.Low, 'f', -1, 64),
				strconv.FormatFloat(x.Close, 'f', -1, 64),
				strconv.FormatFloat(x.Volume, 'f', -1, 64),
			})
		}
		return writeCSV(w, []string{"timestamp", "open", "high", "low", "close", "volume"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.indicatorCandle.header.time"),
			i18n.T("output.indicatorCandle.header.open"),
			i18n.T("output.indicatorCandle.header.high"),
			i18n.T("output.indicatorCandle.header.low"),
			i18n.T("output.indicatorCandle.header.close"),
			i18n.T("output.indicatorCandle.header.volume"),
		}
		rows := make([][]string, 0, len(c.Candles))
		for _, x := range c.Candles {
			rows = append(rows, []string{
				x.Timestamp,
				strconv.FormatFloat(x.Open, 'f', -1, 64),
				strconv.FormatFloat(x.High, 'f', -1, 64),
				strconv.FormatFloat(x.Low, 'f', -1, 64),
				strconv.FormatFloat(x.Close, 'f', -1, 64),
				strconv.FormatFloat(x.Volume, 'f', -1, 64),
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteInvestorTrading renders market-wide investor trading (net amounts).
func WriteInvestorTrading(w io.Writer, format Format, it domain.InvestorTrading) error {
	it = ForTable(format, it)
	switch format {
	case FormatJSON:
		return writeJSON(w, it)
	case FormatCSV:
		var csvRows [][]string
		for _, r := range it.Records {
			csvRows = append(csvRows, []string{
				r.Date,
				strconv.FormatFloat(r.Individual.NetAmount, 'f', -1, 64),
				strconv.FormatFloat(r.Foreigner.NetAmount, 'f', -1, 64),
				strconv.FormatFloat(r.Institution.NetAmount, 'f', -1, 64),
				strconv.FormatFloat(r.OtherCorporation.NetAmount, 'f', -1, 64),
			})
		}
		return writeCSV(w, []string{"date", "individual_net", "foreigner_net", "institution_net", "other_net"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.investorTrading.header.date"),
			i18n.T("output.investorTrading.header.individual"),
			i18n.T("output.investorTrading.header.foreigner"),
			i18n.T("output.investorTrading.header.institution"),
			i18n.T("output.investorTrading.header.other"),
		}
		rows := make([][]string, 0, len(it.Records))
		for _, r := range it.Records {
			rows = append(rows, []string{
				r.Date,
				strconv.FormatFloat(r.Individual.NetAmount, 'f', -1, 64),
				strconv.FormatFloat(r.Foreigner.NetAmount, 'f', -1, 64),
				strconv.FormatFloat(r.Institution.NetAmount, 'f', -1, 64),
				strconv.FormatFloat(r.OtherCorporation.NetAmount, 'f', -1, 64),
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteOptionTradingHours renders the US-options session windows for the
// previous, current, and next business day.
func WriteOptionTradingHours(w io.Writer, format Format, oh domain.OptionTradingHours) error {
	oh = ForTable(format, oh)
	rows := []struct {
		LabelKey string
		Session  domain.OptionSession
	}{
		{"output.optionHours.previous", oh.Previous},
		{"output.optionHours.today", oh.Today},
		{"output.optionHours.next", oh.Next},
	}
	switch format {
	case FormatJSON:
		return writeJSON(w, oh)
	case FormatCSV:
		var csvRows [][]string
		for _, row := range rows {
			csvRows = append(csvRows, []string{
				strings.TrimPrefix(row.LabelKey, "output.optionHours."),
				row.Session.Date, row.Session.Start, row.Session.End,
				row.Session.PreMarketStart, row.Session.PreMarketEnd,
				row.Session.AfterMarketStart, row.Session.AfterMarketEnd,
			})
		}
		return writeCSV(w, []string{"day", "date", "start", "end", "pre_market_start", "pre_market_end", "after_market_start", "after_market_end"}, csvRows)
	case FormatTable:
		if _, err := fmt.Fprint(w, i18n.T("output.optionHours.header")); err != nil {
			return err
		}
		for _, row := range rows {
			if _, err := fmt.Fprintf(w, i18n.T("output.optionHours.row"),
				i18n.T(row.LabelKey), row.Session.Date,
				shortTime(row.Session.Start), shortTime(row.Session.End)); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// shortTime trims an ISO datetime down to HH:MM for table display. The feed
// sends full offsets (2026-08-03T22:30:00.000+09:00); the date is already its
// own column, so only the clock time is new information here.
func shortTime(iso string) string {
	if len(iso) < 16 {
		return iso
	}
	return iso[11:16]
}

// WriteOrderFunding renders whether a buy can go through now and, if not, the
// deposit/exchange still required.
func WriteOrderFunding(w io.Writer, format Format, f domain.OrderFunding) error {
	f = ForTable(format, f)
	switch format {
	case FormatJSON:
		return writeJSON(w, f)
	case FormatCSV:
		writer := csv.NewWriter(w)
		if err := writer.Write([]string{"metric", "value"}); err != nil {
			return err
		}
		rows := [][2]string{
			{"buyable", strconv.FormatBool(f.Buyable)},
			{"receivable_currency", f.ReceivableCurrency},
			{"krw_amount", formatFloat(f.KRWAmount)},
			{"usd_amount", formatFloat(f.USDAmount)},
			{"usd_receivable_krw_equivalent", formatFloat(f.USDReceivableKRWEquiv)},
			{"krw_withdrawable", formatFloat(f.KRWWithdrawable)},
			{"required_deposit_amount", formatFloat(f.RequiredDepositAmount)},
			{"required_exchange_amount", formatFloat(f.RequiredExchangeAmount)},
		}
		for _, row := range rows {
			if err := writer.Write(row[:]); err != nil {
				return err
			}
		}
		writer.Flush()
		return writer.Error()
	case FormatTable:
		statusKey := "output.orderFunding.blocked"
		if f.Buyable {
			statusKey = "output.orderFunding.buyable"
		}
		if _, err := fmt.Fprint(w, i18n.T(statusKey)); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, i18n.T("output.orderFunding.balances"),
			formatFloat(f.KRWAmount), formatFloat(f.USDAmount)); err != nil {
			return err
		}
		// 부족분은 0일 때 찍지 않는다 — "0원 입금 필요" 는 매수 가능하다는 뜻이라
		// 상태 줄과 중복이고 오히려 막힌 것처럼 읽힌다.
		if f.RequiredDepositAmount > 0 {
			if _, err := fmt.Fprintf(w, i18n.T("output.orderFunding.deposit"), formatFloat(f.RequiredDepositAmount)); err != nil {
				return err
			}
		}
		if f.RequiredExchangeAmount > 0 {
			if _, err := fmt.Fprintf(w, i18n.T("output.orderFunding.exchange"), formatFloat(f.RequiredExchangeAmount)); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteMarketHalt renders the 서킷브레이커·사이드카 state.
//
// Every switch is listed, firing or not — a table that shows only active halts
// is indistinguishable from a failed fetch on a normal day, which is the one
// day a caller most needs to trust it.
func WriteMarketHalt(w io.Writer, format Format, m domain.MarketHalt) error {
	m = ForTable(format, m)
	switch format {
	case FormatJSON:
		return writeJSON(w, m)
	case FormatCSV:
		var csvRows [][]string
		for _, e := range m.Events {
			csvRows = append(csvRows, []string{e.Market, e.MarketName, e.Type, strconv.FormatBool(e.Activated)})
		}
		return writeCSV(w, []string{"market", "market_name", "type", "activated"}, csvRows)
	case FormatTable:
		headers := []string{
			i18n.T("output.halt.header.market"),
			i18n.T("output.halt.header.type"),
			i18n.T("output.halt.header.status"),
		}
		active := i18n.T("output.halt.status.activated")
		normal := i18n.T("output.halt.status.normal")
		rows := make([][]string, 0, len(m.Events))
		for _, e := range m.Events {
			status := normal
			if e.Activated {
				status = active
			}
			rows = append(rows, []string{e.MarketName, haltTypeLabel(e.Type), status})
		}
		if err := renderTable(w, headers, rows); err != nil {
			return err
		}
		if !m.Halted() {
			_, err := fmt.Fprintln(w, i18n.T("output.halt.allNormal"))
			return err
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// haltTypeLabel translates a known halt alias, leaving an unrecognized one as-is
// so a newly shipped type is still readable.
func haltTypeLabel(t string) string {
	switch t {
	case "circuit_breaker":
		return i18n.T("output.halt.type.circuitBreaker")
	case "sidecar":
		return i18n.T("output.halt.type.sidecar")
	default:
		return t
	}
}

// WriteIndexAnomalies renders indices Toss flagged as moving unusually.
func WriteIndexAnomalies(w io.Writer, format Format, a domain.IndexAnomalies) error {
	a = ForTable(format, a)
	switch format {
	case FormatJSON:
		return writeJSON(w, a)
	case FormatCSV:
		var csvRows [][]string
		for _, x := range a.Indices {
			csvRows = append(csvRows, []string{x.IndexCode, x.DisplayName, x.Category, x.Direction,
				strconv.FormatBool(x.IsAnomaly), strconv.FormatFloat(x.ChangeRate, 'f', -1, 64),
				strconv.FormatFloat(x.ZScore, 'f', -1, 64), x.Keyword, x.SignalTitle})
		}
		return writeCSV(w, []string{"index_code", "display_name", "category", "direction", "is_anomaly", "change_rate", "zscore", "keyword", "signal_title"}, csvRows)
	case FormatTable:
		if len(a.Indices) == 0 {
			_, err := fmt.Fprintln(w, i18n.T("output.anomalies.empty"))
			return err
		}
		headers := []string{
			i18n.T("output.anomalies.header.index"),
			i18n.T("output.anomalies.header.change"),
			i18n.T("output.anomalies.header.zscore"),
			i18n.T("output.anomalies.header.keyword"),
			i18n.T("output.anomalies.header.signal"),
		}
		rows := make([][]string, 0, len(a.Indices))
		for _, x := range a.Indices {
			name := x.DisplayName
			if x.IsAnomaly {
				// 이상 신호가 붙은 행을 눈으로 먼저 잡을 수 있어야 한다.
				name = "⚠ " + name
			}
			rows = append(rows, []string{
				name,
				fmt.Sprintf("%+.2f%%", x.ChangeRate),
				fmt.Sprintf("%.2f", x.ZScore),
				x.Keyword,
				x.SignalTitle,
			})
		}
		return renderTable(w, headers, rows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteStockReasons renders the batch AI-reasoning lines.
func WriteStockReasons(w io.Writer, format Format, r domain.StockReasons) error {
	r = ForTable(format, r)
	switch format {
	case FormatJSON:
		return writeJSON(w, r)
	case FormatCSV:
		var csvRows [][]string
		if len(r.Sequence) == 0 {
			for _, x := range r.Reasons {
				csvRows = append(csvRows, []string{x.Symbol, x.ProductCode, x.Description})
			}
			for _, missing := range r.Missing {
				csvRows = append(csvRows, []string{missing, "", ""})
			}
		} else {
			if err := replayBatchSequence(r.Sequence, r.Reasons,
				func(x domain.StockReason) error {
					csvRows = append(csvRows, []string{x.Symbol, x.ProductCode, x.Description})
					return nil
				},
				func(symbol string) error {
					csvRows = append(csvRows, []string{symbol, "", ""})
					return nil
				}); err != nil {
				return fmt.Errorf("stock reasons: %w", err)
			}
		}
		return writeCSV(w, []string{"symbol", "product_code", "description"}, csvRows)
	case FormatTable:
		if len(r.Reasons) == 0 {
			if _, err := fmt.Fprintln(w, i18n.T("output.reasons.empty")); err != nil {
				return err
			}
		} else {
			headers := []string{
				i18n.T("output.reasons.header.symbol"),
				i18n.T("output.reasons.header.reason"),
			}
			rows := make([][]string, 0, len(r.Reasons))
			for _, x := range r.Reasons {
				rows = append(rows, []string{x.Symbol, x.Description})
			}
			if err := renderTable(w, headers, rows); err != nil {
				return err
			}
		}
		if len(r.Missing) > 0 {
			_, err := fmt.Fprintf(w, i18n.T("output.reasons.missing"), strings.Join(r.Missing, ", "))
			return err
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// WriteCharts renders one row per symbol summarising its intraday session.
//
// A full candle table for many symbols would be unreadable in a terminal; JSON
// carries every candle for callers that want them.
func WriteCharts(w io.Writer, format Format, b domain.ChartBatch) error {
	b = ForTable(format, b)
	charts := b.Charts
	switch format {
	case FormatJSON:
		// b 통째로 — missing 이 JSON 에서 빠지면 자동화 쪽은 종목이 누락된 걸 알 수 없다.
		return writeJSON(w, b)
	case FormatCSV:
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"symbol", "product_code", "interval", "time", "open", "high", "low", "close", "base"}); err != nil {
			return err
		}
		writeChart := func(c domain.Chart) error {
			if len(c.Candles) == 0 {
				base := ""
				if c.Base != 0 {
					base = strconv.FormatFloat(c.Base, 'f', -1, 64)
				}
				return cw.Write([]string{c.Symbol, c.ProductCode, c.Interval, "", "", "", "", "", base})
			}
			for _, cd := range c.Candles {
				if err := cw.Write([]string{c.Symbol, c.ProductCode, c.Interval,
					cd.Time.Format(time.RFC3339),
					strconv.FormatFloat(cd.Open, 'f', -1, 64), strconv.FormatFloat(cd.High, 'f', -1, 64),
					strconv.FormatFloat(cd.Low, 'f', -1, 64), strconv.FormatFloat(cd.Close, 'f', -1, 64),
					strconv.FormatFloat(c.Base, 'f', -1, 64)}); err != nil {
					return err
				}
			}
			return nil
		}
		if len(b.Sequence) == 0 {
			for _, c := range charts {
				if err := writeChart(c); err != nil {
					return err
				}
			}
			// 데이터가 없던 종목도 행으로 남긴다 — CSV 만 읽는 쪽에서 조용히 사라지면 안 된다.
			for _, m := range b.Missing {
				if err := cw.Write([]string{m, "", "", "", "", "", "", "", ""}); err != nil {
					return err
				}
			}
		} else {
			if err := replayBatchSequence(b.Sequence, charts, writeChart,
				func(symbol string) error {
					return cw.Write([]string{symbol, "", "", "", "", "", "", "", ""})
				}); err != nil {
				return fmt.Errorf("charts: %w", err)
			}
		}
		cw.Flush()
		return cw.Error()
	case FormatTable:
		headers := []string{
			i18n.T("output.charts.header.symbol"),
			i18n.T("output.charts.header.interval"),
			i18n.T("output.charts.header.candles"),
			i18n.T("output.charts.header.close"),
			i18n.T("output.charts.header.change"),
		}
		rows := make([][]string, 0, len(charts))
		for _, c := range charts {
			last, change := "", ""
			if n := len(c.Candles); n > 0 {
				cl := c.Candles[n-1].Close
				last = formatKRW(cl)
				if c.Base > 0 {
					change = fmt.Sprintf("%+.2f%%", (cl-c.Base)/c.Base*100)
				}
			}
			rows = append(rows, []string{c.Symbol, c.Interval, strconv.Itoa(len(c.Candles)), last, change})
		}
		if err := renderTable(w, headers, rows); err != nil {
			return err
		}
		if len(b.Missing) > 0 {
			_, err := fmt.Fprintf(w, i18n.T("output.charts.missing"), strings.Join(b.Missing, ", "))
			return err
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func replayBatchSequence[T any](sequence []domain.BatchSequenceEntry, items []T, emitItem func(T) error, emitMissing func(string) error) error {
	itemIndex := 0
	for _, entry := range sequence {
		if entry.Missing {
			if err := emitMissing(entry.Symbol); err != nil {
				return err
			}
			continue
		}
		if itemIndex >= len(items) {
			return fmt.Errorf("sequence has more found entries than items")
		}
		if err := emitItem(items[itemIndex]); err != nil {
			return err
		}
		itemIndex++
	}
	if itemIndex != len(items) {
		return fmt.Errorf("sequence has fewer found entries than items")
	}
	return nil
}

// WriteTradingCalendar renders previous/today/next business days as one row per
// session.
//
// Flattening to (day × session) is what lets one table hold both markets: KR
// nests its sessions and adds a 단일가 column, US puts them flat and adds a day
// market. A row per session keeps the shared part aligned and leaves the
// market-specific extra as an empty cell rather than a second table.
func WriteTradingCalendar(w io.Writer, format Format, c domain.TradingCalendar) error {
	c = ForTable(format, c)
	type row struct {
		when string
		day  domain.BusinessDay
	}
	days := []row{
		{i18n.T("output.tradingCalendar.previous"), c.Previous},
		{i18n.T("output.tradingCalendar.today"), c.Today},
		{i18n.T("output.tradingCalendar.next"), c.Next},
	}
	switch format {
	case FormatJSON:
		return writeJSON(w, c)
	case FormatCSV:
		var rows [][]string
		for _, d := range days {
			if d.day.Holiday {
				rows = append(rows, []string{c.Country, d.day.Date, "", "", "", "", "", "true"})
				continue
			}
			for _, s := range d.day.Sessions {
				rows = append(rows, []string{
					c.Country, d.day.Date, s.Name, s.Start, s.End,
					s.SinglePriceAuctionStart, s.SinglePriceAuctionEnd, "false",
				})
			}
		}
		return writeCSV(w, []string{
			"country", "date", "session", "start", "end",
			"single_price_auction_start", "single_price_auction_end", "holiday",
		}, rows)
	case FormatTable:
		headers := []string{
			i18n.T("output.tradingCalendar.header.when"),
			i18n.T("output.tradingCalendar.header.date"),
			i18n.T("output.tradingCalendar.header.session"),
			i18n.T("output.tradingCalendar.header.open"),
			i18n.T("output.tradingCalendar.header.close"),
			i18n.T("output.tradingCalendar.header.auction"),
		}
		var rows [][]string
		for _, d := range days {
			if d.day.Holiday {
				rows = append(rows, []string{
					d.when, d.day.Date, i18n.T("output.tradingCalendar.holiday"), "", "", "",
				})
				continue
			}
			for i, s := range d.day.Sessions {
				when := ""
				if i == 0 {
					when = d.when
				}
				date := ""
				if i == 0 {
					date = d.day.Date
				}
				rows = append(rows, []string{
					when, date, tradingSessionLabel(s.Name),
					clockOf(s.Start), clockOf(s.End), auctionWindow(s),
				})
			}
		}
		return renderTable(w, headers, rows, AlignLeft, AlignLeft, AlignLeft)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// clockOf trims an RFC3339 timestamp to wall-clock time. The date already sits
// in its own column, so repeating it in every cell only makes the table wider.
func clockOf(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Format("15:04")
	}
	return ts
}

func auctionWindow(s domain.TradingSession) string {
	start, end := clockOf(s.SinglePriceAuctionStart), clockOf(s.SinglePriceAuctionEnd)
	switch {
	case start != "" && end != "":
		return start + "–" + end
	case start != "":
		return start + "–"
	case end != "":
		return "–" + end
	}
	return ""
}

func tradingSessionLabel(name string) string {
	if s := i18n.T("output.tradingCalendar.session." + name); s != "" && !strings.HasPrefix(s, "output.") {
		return s
	}
	return name
}
