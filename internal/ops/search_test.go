package ops

import (
	"slices"
	"testing"
	"unicode"

	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
)

// Queries people and agents actually type, and an operation each must find.
func TestListFindsOperationsByEverydayWords(t *testing.T) {
	t.Parallel()
	catalog := NewCatalog()
	for query, want := range map[string]string{
		"환율":                "exchange_rate",
		"배당":                "dividends",
		"보유종목":              "positions",
		"보유 종목":             "holdings",
		"현재가":               "prices",
		"관심종목":              "watchlist",
		"주문 내역":             "completed_orders",
		"체결내역":              "completed_orders",
		"양도세":               "tax_overseas",
		"수급":                "stock_supply",
		"stock price":       "prices",
		"price stock":       "prices",
		"market hours":      "market_calendar",
		"trading hours":     "market_calendar",
		"order history":     "completed_orders",
		"sector etf":        "sector_etfs",
		"dividend history":  "dividends",
		"order book":        "orderbook",
		"  Exchange  RATE ": "exchange_rate",
	} {
		found := catalog.List(query, 0)
		if !slices.ContainsFunc(found, func(o Operation) bool { return o.ID == want }) {
			t.Errorf("query %q does not find %s (%d results)", query, want, len(found))
		}
		if len(found) > 30 {
			t.Errorf("query %q is not selective: %d results", query, len(found))
		}
	}
	if found := catalog.List("order zebra", 0); len(found) != 0 {
		t.Errorf("every word must match, got %d results", len(found))
	}
}

// An exact phrase stays ahead of operations that merely contain its words, so a
// small limit keeps the best match.
func TestListPutsPhraseMatchesFirst(t *testing.T) {
	t.Parallel()
	if found := NewCatalog().List("order book", 1); len(found) != 1 || found[0].ID != "orderbook" {
		t.Fatalf("order book, limit 1 = %v", found)
	}
}

// Summaries are English, so an operation without Korean keywords cannot be
// found in Korean. New operations must bring theirs.
func TestEveryOperationHasKoreanKeywords(t *testing.T) {
	t.Parallel()
	catalog := NewCatalog(featuregate.PaperTrading)
	for _, op := range catalog.List("", 0) {
		if !slices.ContainsFunc([]rune(searchKeywords[op.ID]), func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) {
			t.Errorf("%s: add Korean search keywords to searchKeywords", op.ID)
		}
	}
	for id := range searchKeywords {
		if _, ok := catalog.Get(id); !ok {
			t.Errorf("searchKeywords names unknown operation %q", id)
		}
	}
}
