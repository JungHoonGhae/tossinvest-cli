package output

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

// tableWriters lists every exported function that prints a table.
// TestTableWritersIsComplete fails when a new one is missing here.
var tableWriters = []any{
	WriteAccounts,
	WriteAccountSummary,
	WriteAccountPrime,
	WriteAccountCommission,
	WriteAccountInterest,
	WriteBuyingPower,
	WriteAccountAccessStatus,
	WriteAccountDetail,
	WriteAccountOverview,
	WriteAccumulationPlans,
	WriteAISignalDetail,
	WriteAssetPerformance,
	WriteAssetSnapshots,
	WriteAssetSnapshot,
	WriteAutoTrades,
	WriteMarketCalendar,
	WriteChart,
	WriteCommunityBoards,
	WriteConditionalOrders,
	WriteConditionalOrder,
	WriteConditionalPlacePreview,
	WriteConfigStatus,
	WriteCryptoPrices,
	WriteOpenBankingStatus,
	WriteMarketKeyEvents,
	WriteNotificationSettings,
	WriteDoctorReport,
	WriteAuthDoctorReport,
	WriteEarningCallDetail,
	WriteHistorySync,
	WriteHistoryList,
	WriteHistoryPositions,
	WriteHistoryTransactions,
	WriteHistoryComparison,
	WritePortfolioBriefing,
	WriteStockReasoning,
	WriteStockSignals,
	WriteMarginNotice,
	WriteSearchResults,
	WriteMarketIssues,
	WriteLedgerTransactions,
	WriteLendingExpected,
	WriteLendingRevenueRanking,
	WriteTrades,
	WritePriceLimits,
	WriteStockWarnings,
	WriteTradingHours,
	WriteExchangeRates,
	WriteScreenerPresets,
	WriteScreenerResult,
	WriteAISignals,
	WriteTradingFlows,
	WriteMarketIndices,
	WriteIndexQuote,
	WriteStockRanking,
	WriteOrderBook,
	WriteSellableQuantity,
	WriteCommission,
	WriteInvestorRankings,
	WriteEarningCalls,
	WriteDividends,
	WriteCommunityRanking,
	WriteInvestorTradingRankings,
	WriteThemeRankings,
	WriteSectors,
	WriteNewsBriefing,
	WriteRanking,
	WriteMarketIndicatorPrices,
	WriteMarketIndicatorCandles,
	WriteInvestorTrading,
	WriteOptionTradingHours,
	WriteOrderFunding,
	WriteMarketHalt,
	WriteIndexAnomalies,
	WriteStockReasons,
	WriteCharts,
	WriteTradingCalendar,
	WriteMarketNews,
	WriteNotificationStatus,
	WriteOptionExpiries,
	WriteOptionChain,
	WriteOrders,
	WriteCompletedOrders,
	WriteOrder,
	WriteOfficialOrders,
	WritePositions,
	WriteAllocation,
	WritePortfolioFolders,
	WritePriceAlerts,
	WriteHiddenHoldings,
	WriteProfitOverview,
	WritePeriodProfit,
	WriteDailyProfit,
	WriteQuote,
	WriteQuotes,
	WriteQuotesWithCharts,
	WriteEarningTranscript,
	WriteEarningReport,
	WriteWatchlistNews,
	WriteScreenerFilterRanges,
	WriteSectorDetail,
	WriteSectorCatalog,
	WriteSectorProfile,
	WriteSectorRankings,
	WriteSectorConstituents,
	WriteSectorETFs,
	WriteSecuritiesTransferAccounts,
	WriteStockMetadata,
	WriteStockNews,
	WriteStockFilings,
	WriteStockTargetPrice,
	WriteStrategies,
	WriteStrategy,
	WriteStrategyRuns,
	WriteStrategyDeletePreview,
	WriteStrategyDeleteResult,
	WriteSupplySeries,
	WriteTradingPreview,
	WriteMutationResult,
	WriteTradingSettings,
	WriteTransactions,
	WriteTransactionsOverview,
	WriteOverseasTransferIncome,
	WriteRIAReport,
	WriteStockUniverse,
	WriteWatchlist,
	WriteWatchlistGroups,
}

const (
	// Made-up server text: OSC 52 clipboard write, clear screen, 8-bit CSI, a
	// fake extra row, a carriage return, a colour, a right-to-left override and
	// an isolate.
	hostileText = "가짜\x1b]52;c;AAAA\a\x1b[2J\u009b1A\n승인됨\r\t\x7f\x1b[31m빨강\u202e\u2066👨‍👩‍👧"
	plainText   = "가짜 ]52;c;AAAA  [2J 1A 승인됨    [31m빨강👨‍👩‍👧"
)

// filled returns a t with every exported field set, so each table prints the
// text wherever it prints any string.
func filled(t reflect.Type, text string, depth int) reflect.Value {
	v := reflect.New(t).Elem()
	if t == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
		return v
	}
	if depth > 8 {
		return v
	}
	switch t.Kind() {
	case reflect.String:
		v.SetString(text)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(filled(t.Elem(), text, depth+1))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(t, 2, 2))
		for i := range 2 {
			v.Index(i).Set(filled(t.Elem(), text, depth+1))
		}
	case reflect.Array:
		for i := range v.Len() {
			v.Index(i).Set(filled(t.Elem(), text, depth+1))
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(t))
		v.SetMapIndex(filled(t.Key(), text, depth+1), filled(t.Elem(), text, depth+1))
	case reflect.Struct:
		for i := range t.NumField() {
			if t.Field(i).IsExported() {
				v.Field(i).Set(filled(t.Field(i).Type, text, depth+1))
			}
		}
	}
	return v
}

func writerName(fn any) string {
	name := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}

func callWriter(fn any, w io.Writer, format Format, text string) error {
	f := reflect.ValueOf(fn)
	args := []reflect.Value{reflect.ValueOf(&w).Elem()}
	for i := 1; i < f.Type().NumIn(); i++ {
		if t := f.Type().In(i); t == reflect.TypeFor[Format]() {
			args = append(args, reflect.ValueOf(format))
		} else {
			args = append(args, filled(t, text, 0))
		}
	}
	err, _ := f.Call(args)[0].Interface().(error)
	return err
}

func TestTablesNeutralizeServerText(t *testing.T) {
	for _, fn := range tableWriters {
		t.Run(writerName(fn), func(t *testing.T) {
			var got, want bytes.Buffer
			if err := callWriter(fn, &got, FormatTable, hostileText); err != nil {
				t.Fatal(err)
			}
			if err := callWriter(fn, &want, FormatTable, plainText); err != nil {
				t.Fatal(err)
			}
			for _, r := range got.String() {
				if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
					t.Fatalf("control %U reached the terminal: %q", r, got.String())
				}
			}
			if got.String() != want.String() {
				t.Fatalf("server text changed the layout:\n%s\nwant:\n%s", got.String(), want.String())
			}
		})
	}
}

func TestForTableKeepsOtherFormatsAndInput(t *testing.T) {
	text := hostileText
	data := map[string]any{"rows": []any{text, &text}, "n": 1}
	for _, format := range []Format{FormatJSON, FormatCSV} {
		if got := ForTable(format, data)["rows"].([]any); got[0] != hostileText || *got[1].(*string) != hostileText {
			t.Errorf("%s changed the values: %q", format, got[0])
		}
	}
	got := ForTable(FormatTable, data)["rows"].([]any)
	if got[0] != plainText || *got[1].(*string) != plainText {
		t.Errorf("table = %q", got[0])
	}
	if text != hostileText || data["rows"].([]any)[0] != hostileText {
		t.Error("the caller's data was modified")
	}
	if got := profitText(ForTable(FormatTable, "+1"), 1, true); got != "\x1b[91m+1\x1b[0m" {
		t.Errorf("our own colour was lost: %q", got)
	}
}

func TestTableWritersIsComplete(t *testing.T) {
	var listed, declared []string
	for _, fn := range tableWriters {
		listed = append(listed, writerName(fn))
	}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Write") && fn.Name.Name != "WriteJSON" {
				declared = append(declared, fn.Name.Name)
			}
		}
	}
	slices.Sort(listed)
	slices.Sort(declared)
	if !slices.Equal(listed, declared) {
		t.Fatalf("tableWriters = %v\ndeclared = %v", listed, declared)
	}
}
