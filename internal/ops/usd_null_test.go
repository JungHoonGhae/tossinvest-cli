package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A null USD value must reach JSON and MCP callers as null, and a real zero as
// zero: nothing between the response and the result may turn one into the other.
func TestPortfolioOperationsKeepMissingUSDApartFromZero(t *testing.T) {
	t.Parallel()
	const (
		none  = `{"krw":100,"usd":null}`
		zero  = `{"krw":100,"usd":0}`
		point = `{"baseDate":"2026-09-03","principalAmount":` + zero + `,"evaluatedAmount":` + none + `,"profitLossAmount":` + none + `,"profitLossRate":` + none + `}`
		// The fields portfolio_folders validates, at every level.
		fees   = `"principalAmount":` + zero + `,"evaluatedAmount":` + none + `,"evaluatedAmountAfterFees":` + none + `,"profitLossAmountAfterFees":` + none + `,"profitLossRate":` + none
		item   = `{"stockCode":"A000000","purchaseAmount":` + zero + `,"commission":` + none + `,` + fees + `}`
		folder = `{"folderName":"x","folderType":"DEFAULT","items":[` + item + `],` + fees + `}`
		market = `{"principalAmount":` + zero + `,"evaluatedAmount":` + none + `,"items":[{"productCode":"A000000","purchaseAmount":` + zero + `,"evaluatedAmount":` + none + `}]}`
	)
	deps := discoveryWTSDeps(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sections/all"):
			_, _ = w.Write([]byte(`{"result":{"sections":[{"type":"FOLDER_OVERVIEW_V2","data":{"folders":[` + folder + `],"hiddenStock":{"count":0,"all":false,"amount":0},` + fees + `}}]}}`))
		case strings.Contains(r.URL.Path, "/chart/"):
			_, _ = w.Write([]byte(`{"result":{"evaluatedAmountDiff":` + none + `,"maxEvaluated":{"amount":` + none + `},"minEvaluated":{"amount":` + zero + `},"points":[` + point + `]}}`))
		case strings.HasSuffix(r.URL.Path, "/page"):
			_, _ = w.Write([]byte(`{"result":{"body":[` + point + `]}}`))
		case strings.HasSuffix(r.URL.Path, "/detail-by-date"):
			_, _ = w.Write([]byte(`{"result":{"principalAmount":` + zero + `,"evaluatedAmount":` + none + `,"kr":` + market + `}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	for _, tc := range []struct {
		id         string
		args       map[string]any
		null, zero []string
	}{
		{"portfolio_folders", map[string]any{"account": "synthetic"},
			[]string{"evaluated_amount", "evaluated_amount_after_fees", "profit_loss_after_fees", "profit_loss_rate", "folders.0.evaluated_amount_after_fees", "folders.0.items.0.evaluated_amount_after_fees", "folders.0.items.0.commission"},
			[]string{"principal_amount", "folders.0.principal_amount", "folders.0.items.0.purchase_amount"}},
		{"portfolio_performance", nil,
			[]string{"evaluated_amount_diff", "max_evaluated.amount", "points.0.evaluated_amount", "points.0.profit_loss_rate"},
			[]string{"min_evaluated.amount", "points.0.principal_amount"}},
		{"portfolio_snapshots", nil,
			[]string{"snapshots.0.evaluated_amount", "snapshots.0.profit_loss_amount", "snapshots.0.profit_loss_rate"},
			[]string{"snapshots.0.principal_amount"}},
		{"portfolio_snapshot", map[string]any{"date": "2026-09-03"},
			[]string{"evaluated_amount", "markets.0.evaluated_amount", "markets.0.holdings.0.evaluated_amount"},
			[]string{"principal_amount", "markets.0.principal_amount", "markets.0.holdings.0.purchase_amount"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			result, err := NewCatalog().Call(context.Background(), deps, tc.id, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range tc.null {
				if err := ExpectPath(body, path+".usd", "null"); err != nil {
					t.Error(err)
				}
			}
			for _, path := range tc.zero {
				if err := ExpectPath(body, path+".usd", "number"); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

func TestPortfolioFoldersProbeAcceptsNullUSDOnly(t *testing.T) {
	t.Parallel()
	op, _ := NewCatalog().Get("portfolio_folders")
	body := func(top, folder, item string) []byte {
		pair := func(v string) string {
			return `"evaluatedAmountAfterFees":` + v + `,"profitLossAmountAfterFees":` + v
		}
		return []byte(`{"result":{"sections":[{"type":"FOLDER_OVERVIEW_V2","data":{"hiddenStock":{"count":0,"all":false,"amount":0},` + pair(top) +
			`,"folders":[{"folderName":"x","folderType":"DEFAULT",` + pair(folder) + `,"items":[{"stockCode":"A000000",` + pair(item) + `}]}]}}]}}`)
	}
	const ok, null = `{"krw":1,"usd":1}`, `{"krw":1,"usd":null}`
	if err := op.Probe.Check(http.StatusOK, body(null, null, null)); err != nil {
		t.Errorf("null USD rejected: %v", err)
	}
	for _, bad := range []string{`{"krw":1}`, `{"krw":1,"usd":"1"}`, `{"krw":null,"usd":1}`} {
		for _, b := range [][]byte{body(bad, ok, ok), body(ok, bad, ok), body(ok, ok, bad)} {
			if op.Probe.Check(http.StatusOK, b) == nil {
				t.Errorf("accepted %s", b)
			}
		}
	}
}
