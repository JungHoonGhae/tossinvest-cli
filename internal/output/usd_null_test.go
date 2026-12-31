package output

import (
	"bytes"
	"encoding/csv"
	"io"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
)

func TestPortfolioWritersShowMissingUSDApartFromZero(t *testing.T) {
	t.Parallel()
	none, noRate := domain.AssetAmount{KRW: 100}, domain.AssetRate{KRW: 0.1}
	zero := domain.AssetAmount{KRW: 100, USD: f64(0)}
	point := domain.AssetSnapshotPoint{PrincipalAmount: zero, EvaluatedAmount: none, ProfitLossAmount: none, ProfitLossRate: noRate}
	sum := domain.PortfolioFolderSummary{EvaluatedAmount: zero, EvaluatedAmountAfterFees: none, ProfitLossAmount: none, ProfitLossAfterFees: none, ProfitLossRate: noRate, ProfitLossRateAfterFees: noRate}
	for name, tc := range map[string]struct {
		write func(io.Writer, Format) error
		blank []string
		zero  string
	}{
		"folders": {func(w io.Writer, f Format) error {
			return WritePortfolioFolders(w, f, domain.PortfolioFolders{PortfolioFolderSummary: sum, Folders: []domain.PortfolioFolder{{PortfolioFolderSummary: sum}}})
		}, []string{"evaluated_after_fees_usd", "profit_loss_usd", "profit_loss_rate_usd"}, "evaluated_usd"},
		"performance": {func(w io.Writer, f Format) error {
			return WriteAssetPerformance(w, f, domain.AssetPerformance{EvaluatedAmountDiff: none, Points: []domain.AssetSnapshotPoint{point}})
		}, []string{"evaluated_usd", "profit_loss_rate_usd"}, "principal_usd"},
		"snapshots": {func(w io.Writer, f Format) error {
			return WriteAssetSnapshots(w, f, domain.AssetSnapshotPage{Snapshots: []domain.AssetSnapshotPoint{point}})
		}, []string{"evaluated_usd", "profit_loss_usd", "profit_loss_rate_usd"}, "principal_usd"},
		"snapshot": {func(w io.Writer, f Format) error {
			return WriteAssetSnapshot(w, f, domain.AssetSnapshotDetail{PrincipalAmount: zero, EvaluatedAmount: none, ProfitLossAmount: none, ProfitLossRate: noRate})
		}, []string{"evaluated_usd", "profit_loss_usd", "profit_loss_rate_usd"}, "principal_or_purchase_usd"},
	} {
		t.Run(name, func(t *testing.T) {
			var table, out bytes.Buffer
			if err := tc.write(&table, FormatTable); err != nil {
				t.Fatal(err)
			}
			// Exactly the real zero is a dollar amount; the rest are dashes.
			if got := table.String(); strings.Count(got, "$") != 1 || !strings.Contains(got, "$0.00") || !strings.Contains(got, "-") {
				t.Errorf("table:\n%s", got)
			}
			if err := tc.write(&out, FormatCSV); err != nil {
				t.Fatal(err)
			}
			records, err := csv.NewReader(&out).ReadAll()
			if err != nil || len(records) < 2 {
				t.Fatalf("csv: %v %v", err, records)
			}
			cell := make(map[string]string)
			for i, column := range records[0] {
				cell[column] = records[1][i]
			}
			for _, column := range tc.blank {
				if value, ok := cell[column]; !ok || value != "" {
					t.Errorf("%s = %q, want blank", column, value)
				}
			}
			if cell[tc.zero] != "0" {
				t.Errorf("%s = %q, want 0", tc.zero, cell[tc.zero])
			}
		})
	}
}
