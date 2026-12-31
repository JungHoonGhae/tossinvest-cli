package output

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

// withoutControls keeps third-party headlines from sending escape sequences to
// the terminal or breaking a table row.
func withoutControls(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

// writeStockList prints one page of links; the table also says how to go on.
func writeStockList(w io.Writer, format Format, header []string, rows [][]string, empty string, next *int) error {
	if format == FormatTable && len(rows) == 0 {
		_, err := fmt.Fprintln(w, i18n.T(empty))
		return err
	}
	if format == FormatTable {
		for _, row := range rows {
			for i := range row {
				row[i] = withoutControls(row[i])
			}
		}
	}
	if err := writeResearchRows(w, format, header, rows); err != nil || format != FormatTable || next == nil {
		return err
	}
	_, err := fmt.Fprintf(w, i18n.T("output.stockList.more")+"\n", *next)
	return err
}

func WriteStockNews(w io.Writer, format Format, data domain.StockNews) error {
	if format == FormatJSON {
		return writeJSON(w, data)
	}
	rows := make([][]string, 0, len(data.Items))
	for _, n := range data.Items {
		rows = append(rows, []string{n.CreatedAt, deref(n.Source), n.Title, n.URL})
	}
	return writeStockList(w, format, []string{"created_at", "source", "title", "url"}, rows, "output.stockNews.empty", data.NextPage)
}

func WriteStockFilings(w io.Writer, format Format, data domain.StockFilings) error {
	if format == FormatJSON {
		return writeJSON(w, data)
	}
	header := []string{"created_at", "source", "title", "summary", "url"}
	if format == FormatCSV {
		header = append(header, "original_url")
	}
	rows := make([][]string, 0, len(data.Items))
	for _, f := range data.Items {
		row := []string{f.CreatedAt, f.Source, f.Title, f.Summary, f.URL}
		if format == FormatCSV {
			row = append(row, deref(f.OriginalURL))
		} else if f.OriginalURL != nil {
			row[4] = *f.OriginalURL
		}
		rows = append(rows, row)
	}
	return writeStockList(w, format, header, rows, "output.stockFilings.empty", data.NextPage)
}

func WriteStockTargetPrice(w io.Writer, format Format, data domain.StockTargetPrice) error {
	if format == FormatJSON {
		return writeJSON(w, data)
	}
	t := data.TargetPrice
	if t == nil && format == FormatTable {
		_, err := fmt.Fprintln(w, i18n.T("output.stockTargetPrice.empty"))
		return err
	}
	rows := [][]string{}
	if t != nil {
		gap := "-"
		if t.MeanGapRate != nil {
			gap = strconv.FormatFloat(*t.MeanGapRate, 'f', 4, 64)
			if format == FormatTable {
				gap = strconv.FormatFloat(*t.MeanGapRate*100, 'f', 2, 64) + "%"
			}
		}
		rows = append(rows, []string{data.ProductCode, t.AsOf, formatFloat(t.Mean), optionalFloat(t.High), optionalFloat(t.Low), t.Currency, optionalFloat(t.LastClose), deref(t.LastCloseDate), gap})
	}
	if err := writeResearchRows(w, format, []string{"product_code", "as_of", "mean", "high", "low", "currency", "last_close", "last_close_date", "mean_gap_rate"}, rows); err != nil || format != FormatTable {
		return err
	}
	_, err := fmt.Fprintln(w, i18n.T("output.stockTargetPrice.notice"))
	return err
}
