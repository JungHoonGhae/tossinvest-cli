package output

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
)

func TestWriteStockFilingsFormats(t *testing.T) {
	i18n.SetLang("en")
	next, original := 2, "https://dart.example/original"
	data := domain.StockFilings{StockListPage: domain.StockListPage{Page: 1, NextPage: &next}, Items: []domain.StockFiling{
		{ID: "DART:1", Title: "더미, 보고서", Source: "DART", CreatedAt: "2026-01-02T00:00:00", URL: "https://toss.example/1", OriginalURL: &original},
		{ID: "KIND:2", Title: "더미 공시", Source: "KIND", CreatedAt: "2026-01-01T00:00:00", URL: "https://toss.example/2"},
	}}
	var table, csvOut, jsonOut bytes.Buffer
	for format, w := range map[Format]*bytes.Buffer{FormatTable: &table, FormatCSV: &csvOut, FormatJSON: &jsonOut} {
		if err := WriteStockFilings(w, format, data); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{original, "https://toss.example/2", "--page 2"} {
		if !strings.Contains(table.String(), want) {
			t.Errorf("table is missing %q:\n%s", want, table.String())
		}
	}
	rows, err := csv.NewReader(&csvOut).ReadAll()
	if err != nil || len(rows) != 3 || rows[1][2] != "더미, 보고서" || rows[1][5] != original || rows[2][5] != "" {
		t.Errorf("csv = %v, %v", rows, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &decoded); err != nil || decoded["next_page"] != 2.0 || decoded["page"] != 1.0 {
		t.Errorf("json = %v, %v", decoded, err)
	}
}

func TestStockResearchEmptyOutput(t *testing.T) {
	i18n.SetLang("en")
	for name, write := range map[string]func(*bytes.Buffer, Format) error{
		"No news": func(w *bytes.Buffer, f Format) error {
			return WriteStockNews(w, f, domain.StockNews{Items: []domain.StockNewsItem{}})
		},
		"No filings": func(w *bytes.Buffer, f Format) error {
			return WriteStockFilings(w, f, domain.StockFilings{Items: []domain.StockFiling{}})
		},
		"No analyst target price": func(w *bytes.Buffer, f Format) error { return WriteStockTargetPrice(w, f, domain.StockTargetPrice{}) },
	} {
		var table, csvOut bytes.Buffer
		if err := write(&table, FormatTable); err != nil || !strings.Contains(table.String(), name) {
			t.Errorf("%s: table = %q, %v", name, table.String(), err)
		}
		if err := write(&csvOut, FormatCSV); err != nil || strings.Count(csvOut.String(), "\n") != 1 {
			t.Errorf("%s: csv = %q, %v", name, csvOut.String(), err)
		}
	}
}

func TestWriteStockTargetPriceShowsNotice(t *testing.T) {
	i18n.SetLang("en")
	gap := 0.5
	var out bytes.Buffer
	if err := WriteStockTargetPrice(&out, FormatTable, domain.StockTargetPrice{ProductCode: "A000010", TargetPrice: &domain.TargetPrice{Mean: 1500, Currency: "KRW", MeanGapRate: &gap}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "50.00%") || !strings.Contains(out.String(), "not investment advice") {
		t.Errorf("table = %s", out.String())
	}
}

func TestStockListTablesDropTerminalControls(t *testing.T) {
	bad := "a\x1b]52;c;ZHVtbXk=\x07b\u009b31mc\x7f\nd"
	news := domain.StockNews{Items: []domain.StockNewsItem{{Title: bad, Source: &bad, CreatedAt: "2026-01-02T00:00:00"}}}
	filings := domain.StockFilings{Items: []domain.StockFiling{{Title: bad, Summary: bad, Source: bad}}}
	var out bytes.Buffer
	if err := WriteStockNews(&out, FormatTable, news); err != nil {
		t.Fatal(err)
	}
	if err := WriteStockFilings(&out, FormatTable, filings); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "\x1b\x07\x7f\u009b") || !strings.Contains(out.String(), "a ]52;") {
		t.Errorf("table = %q", out.String())
	}
}
