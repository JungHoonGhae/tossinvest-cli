package output

import (
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func WriteQuote(w io.Writer, format Format, quote domain.Quote) error {
	quote = ForTable(format, quote)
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
	return writeJSON(w, newQuoteJSON(quote))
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
	quotes = ForTable(format, quotes)
	return WriteQuotesWithCharts(w, format, quotes, nil)
}

func WriteQuotesWithCharts(w io.Writer, format Format, quotes []domain.Quote, charts []domain.Chart) error {
	quotes, charts = ForTable(format, quotes), ForTable(format, charts)
	switch format {
	case FormatJSON:
		views := make([]quoteJSON, len(quotes))
		for i, q := range quotes {
			views[i] = newQuoteJSON(q)
		}
		return writeJSON(w, views)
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

// quoteJSON is domain.Quote as `quote get` and `quote batch` print it: same
// names, order and types, but a real 0 is printed and only unknown values are
// omitted. domain.Quote keeps its plain omitempty because MCP and `ops call`
// also emit it straight from the official API, where Unknown is not set.
type quoteJSON struct {
	ProductCode     string    `json:"product_code,omitempty"`
	Symbol          string    `json:"symbol"`
	Name            string    `json:"name,omitempty"`
	MarketCode      string    `json:"market_code,omitempty"`
	Market          string    `json:"market,omitempty"`
	Currency        string    `json:"currency,omitempty"`
	ReferencePrice  *float64  `json:"reference_price,omitempty"`
	Last            *float64  `json:"last,omitempty"`
	Change          *float64  `json:"change,omitempty"`
	ChangeRate      *float64  `json:"change_rate,omitempty"`
	Volume          *float64  `json:"volume,omitempty"`
	Open            *float64  `json:"open,omitempty"`
	High            *float64  `json:"high,omitempty"`
	Low             *float64  `json:"low,omitempty"`
	High52w         *float64  `json:"high_52w,omitempty"`
	Low52w          *float64  `json:"low_52w,omitempty"`
	MarketCap       *float64  `json:"market_cap,omitempty"`
	TradingValue    *float64  `json:"trading_value,omitempty"`
	TradingStrength *float64  `json:"trading_strength,omitempty"`
	PrevVolume      *float64  `json:"prev_volume,omitempty"`
	UpperLimit      *float64  `json:"upper_limit,omitempty"`
	LowerLimit      *float64  `json:"lower_limit,omitempty"`
	Status          string    `json:"status,omitempty"`
	BadgeCount      *int      `json:"badge_count,omitempty"`
	NoticeCount     *int      `json:"notice_count,omitempty"`
	Source          string    `json:"source,omitempty"`
	FetchedAt       time.Time `json:"fetched_at"`
}

func newQuoteJSON(q domain.Quote) quoteJSON {
	return quoteJSON{
		ProductCode:     q.ProductCode,
		Symbol:          q.Symbol,
		Name:            q.Name,
		MarketCode:      q.MarketCode,
		Market:          q.Market,
		Currency:        q.Currency,
		ReferencePrice:  knownValue(q, domain.QuoteReferencePrice, q.ReferencePrice),
		Last:            knownValue(q, domain.QuoteLast, q.Last),
		Change:          knownValue(q, domain.QuoteChange, q.Change),
		ChangeRate:      knownValue(q, domain.QuoteChangeRate, q.ChangeRate),
		Volume:          knownValue(q, domain.QuoteVolume, q.Volume),
		Open:            knownValue(q, domain.QuoteOpen, q.Open),
		High:            knownValue(q, domain.QuoteHigh, q.High),
		Low:             knownValue(q, domain.QuoteLow, q.Low),
		High52w:         knownValue(q, domain.QuoteHigh52w, q.High52w),
		Low52w:          knownValue(q, domain.QuoteLow52w, q.Low52w),
		MarketCap:       knownValue(q, domain.QuoteMarketCap, q.MarketCap),
		TradingValue:    knownValue(q, domain.QuoteTradingValue, q.TradingValue),
		TradingStrength: knownValue(q, domain.QuoteTradingStrength, q.TradingStrength),
		PrevVolume:      knownValue(q, domain.QuotePrevVolume, q.PrevVolume),
		UpperLimit:      knownValue(q, domain.QuoteUpperLimit, q.UpperLimit),
		LowerLimit:      knownValue(q, domain.QuoteLowerLimit, q.LowerLimit),
		Status:          q.Status,
		BadgeCount:      knownValue(q, domain.QuoteBadgeCount, q.BadgeCount),
		NoticeCount:     knownValue(q, domain.QuoteNoticeCount, q.NoticeCount),
		Source:          q.Source,
		FetchedAt:       q.FetchedAt,
	}
}

func knownValue[T any](q domain.Quote, field domain.QuoteField, value T) *T {
	if q.Unknown&field != 0 {
		return nil
	}
	return &value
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
