package output

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func WriteQuote(w io.Writer, format Format, quote domain.Quote) error {
	switch format {
	case FormatTable:
		enabled := colorEnabled(w, format)
		return writeQuoteTable(w, quote, enabled)
	case FormatJSON:
		return writeQuoteJSON(w, quote)
	case FormatCSV:
		return writeQuoteCSV(w, quote)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

func writeQuoteJSON(w io.Writer, quote domain.Quote) error {
	return writeJSON(w, quote)
}

func writeQuoteCSV(w io.Writer, quote domain.Quote) error {
	writer := csv.NewWriter(w)
	if err := writer.Write([]string{
		"product_code",
		"symbol",
		"name",
		"market_code",
		"market",
		"currency",
		"reference_price",
		"last",
		"change",
		"change_rate",
		"volume",
		"status",
		"badge_count",
		"notice_count",
		"fetched_at",
	}); err != nil {
		return err
	}

	if err := writer.Write([]string{
		quote.ProductCode,
		quote.Symbol,
		quote.Name,
		quote.MarketCode,
		quote.Market,
		quote.Currency,
		known(quote, domain.QuoteReferencePrice, formatFloat(quote.ReferencePrice)),
		known(quote, domain.QuoteLast, formatFloat(quote.Last)),
		known(quote, domain.QuoteChange, formatFloat(quote.Change)),
		known(quote, domain.QuoteChangeRate, formatFloat(quote.ChangeRate)),
		known(quote, domain.QuoteVolume, formatFloat(quote.Volume)),
		quote.Status,
		known(quote, domain.QuoteBadgeCount, strconv.Itoa(quote.BadgeCount)),
		known(quote, domain.QuoteNoticeCount, strconv.Itoa(quote.NoticeCount)),
		quote.FetchedAt.Format("2006-01-02T15:04:05Z07:00"),
	}); err != nil {
		return err
	}

	writer.Flush()
	return writer.Error()
}

func writeQuoteTable(w io.Writer, quote domain.Quote, enabled bool) error {
	changeStr := known(quote, domain.QuoteChange, formatFloat(quote.Change))
	changeRateStr := known(quote, domain.QuoteChangeRate, formatPct(quote.ChangeRate))
	market := quote.Market
	if quote.MarketCode != "" {
		market += " (" + quote.MarketCode + ")"
	}
	if _, err := fmt.Fprintf(
		w,
		i18n.T("output.quote.summary"),
		quote.ProductCode,
		quote.Symbol,
		quote.Name,
		market,
		quote.Currency,
		known(quote, domain.QuoteReferencePrice, formatFloat(quote.ReferencePrice)),
		known(quote, domain.QuoteLast, formatFloat(quote.Last)),
		profitText(changeStr, quote.Change, enabled),
		profitText(changeRateStr, quote.ChangeRate, enabled),
		known(quote, domain.QuoteVolume, formatFloat(quote.Volume)),
	); err != nil {
		return err
	}

	// Same-day OHLC + 52-week range + market cap/trading value/strength (only
	// populated when the v3 details endpoint filled them in).
	if quote.Open != 0 || quote.High != 0 || quote.Low != 0 {
		if _, err := fmt.Fprintf(w, i18n.T("output.quote.ohlc"),
			known(quote, domain.QuoteOpen, formatFloat(quote.Open)), known(quote, domain.QuoteHigh, formatFloat(quote.High)), known(quote, domain.QuoteLow, formatFloat(quote.Low)), known(quote, domain.QuoteLast, formatFloat(quote.Last))); err != nil {
			return err
		}
	}
	if quote.High52w != 0 || quote.Low52w != 0 {
		if _, err := fmt.Fprintf(w, i18n.T("output.quote.week52"), known(quote, domain.QuoteHigh52w, formatFloat(quote.High52w)), known(quote, domain.QuoteLow52w, formatFloat(quote.Low52w))); err != nil {
			return err
		}
	}
	if quote.MarketCap != 0 {
		if _, err := fmt.Fprintf(w, i18n.T("output.quote.marketCap"), formatFloat(quote.MarketCap)); err != nil {
			return err
		}
	}
	if quote.TradingValue != 0 {
		if _, err := fmt.Fprintf(w, i18n.T("output.quote.tradingValue"), formatFloat(quote.TradingValue)); err != nil {
			return err
		}
	}
	if quote.TradingStrength != 0 {
		if _, err := fmt.Fprintf(w, i18n.T("output.quote.tradingStrength"), quote.TradingStrength); err != nil {
			return err
		}
	}
	if quote.UpperLimit != 0 || quote.LowerLimit != 0 {
		if _, err := fmt.Fprintf(w, i18n.T("output.quote.limits"), known(quote, domain.QuoteUpperLimit, formatFloat(quote.UpperLimit)), known(quote, domain.QuoteLowerLimit, formatFloat(quote.LowerLimit))); err != nil {
			return err
		}
	}

	_, err := fmt.Fprintf(w, i18n.T("output.quote.footer"),
		quote.Status,
		known(quote, domain.QuoteBadgeCount, strconv.Itoa(quote.BadgeCount)),
		known(quote, domain.QuoteNoticeCount, strconv.Itoa(quote.NoticeCount)),
		quote.FetchedAt.Format("2006-01-02 15:04:05Z07:00"))
	return err
}

func WriteQuotes(w io.Writer, format Format, quotes []domain.Quote) error {
	return WriteQuotesWithCharts(w, format, quotes, nil)
}

func WriteQuotesWithCharts(w io.Writer, format Format, quotes []domain.Quote, charts []domain.Chart) error {
	switch format {
	case FormatJSON:
		return writeJSON(w, quotes)
	case FormatCSV:
		var csvRows [][]string
		for _, q := range quotes {
			csvRows = append(csvRows, []string{
				q.Symbol, q.Name, q.Market, q.Currency,
				known(q, domain.QuoteLast, formatFloat(q.Last)), known(q, domain.QuoteChange, formatFloat(q.Change)), known(q, domain.QuoteChangeRate, formatFloat(q.ChangeRate)), known(q, domain.QuoteVolume, formatFloat(q.Volume)),
			})
		}
		return writeCSV(w, []string{
			"symbol", "name", "market", "currency", "last", "change", "change_rate", "volume",
		}, csvRows)
	case FormatTable:
		enabled := colorEnabled(w, format)
		showCharts := charts != nil
		headers := []string{
			i18n.T("output.quotes.header.symbol"),
			i18n.T("output.quotes.header.name"),
			i18n.T("output.quotes.header.price"),
			i18n.T("output.quotes.header.change"),
			i18n.T("output.quotes.header.changeRate"),
		}
		if showCharts {
			headers = append(headers, i18n.T("output.quotes.header.chart"))
		}
		var coloredRows [][]string
		for i, q := range quotes {
			changeStr := known(q, domain.QuoteChange, formatKRW(q.Change))
			if q.Change > 0 {
				changeStr = "+" + changeStr
			}
			rateStr := known(q, domain.QuoteChangeRate, formatPct(q.ChangeRate))
			colored := []string{
				q.Symbol,
				q.Name,
				known(q, domain.QuoteLast, formatKRW(q.Last)),
				profitText(changeStr, q.Change, enabled),
				profitText(rateStr, q.ChangeRate, enabled),
			}
			if showCharts {
				sparkline := ""
				if i < len(charts) && len(charts[i].Candles) > 0 {
					sparkline = renderSparkline(charts[i].Candles, 20)
				}
				colored = append(colored, sparkline)
			}
			coloredRows = append(coloredRows, colored)
		}
		return renderTable(w, headers, coloredRows)
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}
}

// known returns text, or "" when the backend did not provide field: a blank
// must not be mistaken for a real 0.
func known(quote domain.Quote, field domain.QuoteField, text string) string {
	if quote.Unknown&field != 0 {
		return ""
	}
	return text
}

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
