package orderintent

import (
	"math"
	"strings"
	"testing"
)

func TestNormalizePlace(t *testing.T) {
	intent, err := NormalizePlace(PlaceInput{
		Symbol:       "tsll",
		Market:       "US",
		Side:         "BUY",
		OrderType:    "limit",
		Quantity:     1,
		Price:        500,
		CurrencyMode: "krw",
	})
	if err != nil {
		t.Fatalf("NormalizePlace returned error: %v", err)
	}

	if intent.Symbol != "TSLL" {
		t.Fatalf("expected uppercase symbol, got %q", intent.Symbol)
	}
	if intent.Side != "buy" {
		t.Fatalf("expected normalized side, got %q", intent.Side)
	}
	if intent.Market != "us" {
		t.Fatalf("expected normalized market, got %q", intent.Market)
	}
	if intent.CurrencyMode != "KRW" {
		t.Fatalf("expected normalized currency mode, got %q", intent.CurrencyMode)
	}
}

func TestNormalizeAmendRequiresMutationField(t *testing.T) {
	if _, err := NormalizeAmend("5", nil, nil); err == nil {
		t.Fatal("expected error when amend does not change quantity or price")
	}
}

func TestNormalizeCancelRequiresSymbol(t *testing.T) {
	intent, err := NormalizeCancel("5", "tsll")
	if err != nil {
		t.Fatalf("NormalizeCancel returned error: %v", err)
	}
	if intent.Symbol != "TSLL" {
		t.Fatalf("expected uppercase symbol, got %q", intent.Symbol)
	}
}

func TestNormalizePlaceKRSymbolWithDefaultMarketAutoRoutesToKR(t *testing.T) {
	// A 6-digit Korean code under the default "us" market is auto-routed to kr
	// rather than rejected — a KR code is never a valid US ticker.
	intent, err := NormalizePlace(PlaceInput{
		Symbol:       "005930",
		Market:       "us",
		Side:         "buy",
		OrderType:    "limit",
		Quantity:     1,
		Price:        200000,
		CurrencyMode: "KRW",
	})
	if err != nil {
		t.Fatalf("expected KR symbol to auto-route, got error: %v", err)
	}
	if intent.Market != "kr" {
		t.Fatalf("expected auto-routed market kr, got %q", intent.Market)
	}
}

func TestNormalizePlaceFractionalKRSymbolStillRejected(t *testing.T) {
	// Auto-routing a KR code to kr must not silently enable fractional (US-only).
	_, err := NormalizePlace(PlaceInput{
		Symbol:       "005930",
		Market:       "us",
		Side:         "buy",
		OrderType:    "market",
		Amount:       10000,
		CurrencyMode: "KRW",
		Fractional:   true,
	})
	if err == nil {
		t.Fatal("expected fractional KR order to be rejected after auto-route")
	}
}

func TestNormalizePlaceKRSymbolWithKRMarketSucceeds(t *testing.T) {
	intent, err := NormalizePlace(PlaceInput{
		Symbol:       "005930",
		Market:       "kr",
		Side:         "buy",
		OrderType:    "limit",
		Quantity:     1,
		Price:        200000,
		CurrencyMode: "KRW",
	})
	if err != nil {
		t.Fatalf("NormalizePlace returned error: %v", err)
	}
	if intent.Market != "kr" {
		t.Fatalf("expected market kr, got %q", intent.Market)
	}
}

func TestNormalizePlaceFractionalAutoMarketOrder(t *testing.T) {
	intent, err := NormalizePlace(PlaceInput{Symbol: "TSLL", Side: "buy", Amount: 18000, Fractional: true})
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if intent.OrderType != "market" {
		t.Fatalf("expected market, got %q", intent.OrderType)
	}
	if intent.Quantity != 0 {
		t.Fatalf("expected quantity 0, got %v", intent.Quantity)
	}
}

func TestNormalizePlaceFractionalKRRejects(t *testing.T) {
	_, err := NormalizePlace(PlaceInput{Symbol: "290080", Market: "kr", Side: "buy", Amount: 8000, Fractional: true})
	if err == nil {
		t.Fatal("expected error for KR fractional")
	}
}

func TestNormalizePlaceFractionalRequiresAmount(t *testing.T) {
	_, err := NormalizePlace(PlaceInput{Symbol: "TSLL", Side: "buy", Fractional: true})
	if err == nil {
		t.Fatal("expected error when amount is zero")
	}
}

func TestNormalizePlaceFractionalSellAcceptsDecimalQuantity(t *testing.T) {
	// Official Open API (≥1.1.5): US MARKET SELL takes a decimal quantity.
	intent, err := NormalizePlace(PlaceInput{Symbol: "TSLL", Side: "sell", Quantity: 0.5, Fractional: true})
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if intent.OrderType != "market" {
		t.Fatalf("expected market, got %q", intent.OrderType)
	}
	if intent.Quantity != 0.5 {
		t.Fatalf("expected quantity 0.5, got %v", intent.Quantity)
	}
	if intent.Amount != 0 {
		t.Fatalf("expected amount 0, got %v", intent.Amount)
	}
}

func TestNormalizePlaceFractionalSellRequiresQuantity(t *testing.T) {
	if _, err := NormalizePlace(PlaceInput{Symbol: "TSLL", Side: "sell", Fractional: true}); err == nil {
		t.Fatal("expected error when fractional sell quantity is zero")
	}
}

func TestNormalizePlaceFractionalSellRejectsExcessScale(t *testing.T) {
	// More than 6 decimal places must be rejected (official limit).
	if _, err := NormalizePlace(PlaceInput{Symbol: "TSLL", Side: "sell", Quantity: 0.1234567, Fractional: true}); err == nil {
		t.Fatal("expected error for quantity with >6 decimal places")
	}
}

func TestAmendCurrencyMode(t *testing.T) {
	price, quantity := 200.0, 1.0
	base, err := NormalizeAmend("13", nil, &price)
	if err != nil {
		t.Fatal(err)
	}
	usd, err := base.WithCurrencyMode(" usd ")
	if err != nil || usd.CurrencyMode != "USD" {
		t.Fatalf("WithCurrencyMode(usd) = %+v, %v", usd, err)
	}
	krw, err := base.WithCurrencyMode("KRW")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.WithCurrencyMode("EUR"); err == nil {
		t.Error("unsupported currency must be rejected")
	}

	// 통화가 다르면 토큰도 달라야 한다. 지정하지 않으면 기존 토큰 그대로다.
	if got := CanonicalAmend(base); got != "kind=amend|order_id=13|price=200" {
		t.Errorf("canonical without currency changed: %s", got)
	}
	tokens := map[string]bool{}
	for _, intent := range []AmendIntent{base, usd, krw} {
		tokens[ConfirmToken(CanonicalAmend(intent))] = true
	}
	if len(tokens) != 3 {
		t.Errorf("currency must be bound to the confirm token, got %d distinct tokens", len(tokens))
	}

	quantityOnly, err := NormalizeAmend("13", &quantity, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, currency string
		intent         AmendIntent
		wantOK         bool
	}{
		{"US without currency", "USD", base, false},
		{"US in USD", "USD", usd, true},
		{"US in KRW", "USD", krw, true},
		{"US quantity only", "USD", quantityOnly, true},
		{"KR without currency", "KRW", base, true},
		{"KR in KRW", "KRW", krw, true},
		{"KR in USD", "KRW", usd, false},
	} {
		if err := tc.intent.CheckOrderCurrency(tc.currency); (err == nil) != tc.wantOK {
			t.Errorf("%s: err=%v, want ok=%t", tc.name, err, tc.wantOK)
		}
	}
}

func TestInferMarketFromStockCode(t *testing.T) {
	cases := []struct {
		code   string
		expect string
	}{
		{"A290080", "kr"},
		{"A005930", "kr"},
		{"A0101N0", "kr"},
		{"005930", "kr"},
		{"AABCDEF", "us"},
		{"US20220809012", "us"},
		{"AMX0240221001", "us"},
		{"NAS0241211006", "us"},
	}
	for _, tc := range cases {
		got := InferMarketFromStockCode(tc.code)
		if got != tc.expect {
			t.Errorf("InferMarketFromStockCode(%q) = %q, want %q", tc.code, got, tc.expect)
		}
	}
}

func TestConfirmTokenIsDeterministic(t *testing.T) {
	canonical := CanonicalPlace(PlaceIntent{
		Symbol:       "TSLL",
		Market:       "us",
		Side:         "buy",
		OrderType:    "limit",
		Quantity:     1,
		Price:        500,
		CurrencyMode: "KRW",
	})

	first := ConfirmToken(canonical)
	second := ConfirmToken(canonical)
	if first != second {
		t.Fatalf("expected stable token, got %q and %q", first, second)
	}
}
func TestNormalizePlaceRejectsNonFiniteNumbers(t *testing.T) {
	nan := math.NaN()
	inf := math.Inf(1)
	cases := []PlaceInput{
		{Symbol: "AAPL", Side: "buy", Quantity: nan, Price: 10},
		{Symbol: "AAPL", Side: "buy", Quantity: inf, Price: 10},
		{Symbol: "AAPL", Side: "buy", Quantity: 1, Price: nan},
		{Symbol: "AAPL", Side: "buy", Quantity: 1, Price: inf},
		{Symbol: "AAPL", Side: "buy", Quantity: 1.5, Price: 10},
		{Symbol: "AAPL", Side: "buy", Amount: nan, Fractional: true},
		{Symbol: "TSLL", Side: "buy", OrderType: "limit", Fractional: true, Amount: 10000},
	}
	for i, in := range cases {
		if _, err := NormalizePlace(in); err == nil {
			t.Fatalf("case %d (%+v) must be rejected", i, in)
		}
	}
}

func TestNormalizePlaceFractionalDefaultsToMarket(t *testing.T) {
	// Omitted type keeps the historical behavior (market); only an
	// explicit limit is rejected.
	intent, err := NormalizePlace(PlaceInput{Symbol: "TSLL", Side: "buy", Amount: 10000, Fractional: true})
	if err != nil {
		t.Fatalf("omitted type with fractional must default to market: %v", err)
	}
	if intent.OrderType != "market" {
		t.Fatalf("expected market, got %q", intent.OrderType)
	}
}

// The idempotency key is caller-supplied only: without one the canonical form
// (and so every existing confirm token) is unchanged, and two identical
// orders stay two orders. With one, it is bound to the token.
func TestPlaceClientOrderIDIsOptInAndBound(t *testing.T) {
	in := PlaceInput{Symbol: "AAPL", Market: "us", Side: "buy", OrderType: "limit", Quantity: 1, Price: 100, CurrencyMode: "USD"}
	plain, err := NormalizePlace(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(CanonicalPlace(plain), "client_order_id") {
		t.Fatalf("no key given, canonical must not carry one: %s", CanonicalPlace(plain))
	}
	in.ClientOrderID = " retry-001 "
	keyed, err := NormalizePlace(in)
	if err != nil {
		t.Fatal(err)
	}
	if keyed.ClientOrderID != "retry-001" || !strings.Contains(CanonicalPlace(keyed), "client_order_id=retry-001") {
		t.Fatalf("key must be trimmed and bound, got %q / %s", keyed.ClientOrderID, CanonicalPlace(keyed))
	}
	for _, bad := range []string{"has space", "slash/no", strings.Repeat("a", 37)} {
		in.ClientOrderID = bad
		if _, err := NormalizePlace(in); err == nil {
			t.Fatalf("client order id %q must be rejected", bad)
		}
	}
}

// 영문이 섞인 국내 코드(ETF·ETN 등)와 A 접두 코드를 미국 종목으로 보면 원화
// 가격이 환율로 나뉘어 나간다.
func TestNormalizePlaceRoutesAlphanumericKRCodes(t *testing.T) {
	for input, want := range map[string]string{
		"0101N0": "0101N0", "a0101n0": "0101N0", "A005930": "005930", "005930": "005930",
	} {
		intent, err := NormalizePlace(PlaceInput{Symbol: input, Side: "buy", Quantity: 1, Price: 10000})
		if err != nil {
			t.Fatalf("NormalizePlace(%q): %v", input, err)
		}
		if intent.Market != "kr" || intent.Symbol != want {
			t.Errorf("NormalizePlace(%q) = %s/%s, want kr/%s", input, intent.Market, intent.Symbol, want)
		}
	}
	for _, ticker := range []string{"AAPL", "GOOGLE", "ABCDEFG", "US.AAPL", "OPT_AAPL260805C00230000_20260722"} {
		intent, err := NormalizePlace(PlaceInput{Symbol: ticker, Side: "buy", Quantity: 1, Price: 10})
		if err != nil {
			t.Fatalf("NormalizePlace(%q): %v", ticker, err)
		}
		if intent.Market != "us" || intent.Symbol != ticker {
			t.Errorf("NormalizePlace(%q) = %s/%s, want us and unchanged", ticker, intent.Market, intent.Symbol)
		}
	}
}

func TestNormalizeAmendRejectsInvalidNumbers(t *testing.T) {
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -1} {
		if _, err := NormalizeAmend("5", nil, &bad); err == nil {
			t.Errorf("price %v must be rejected", bad)
		}
		if _, err := NormalizeAmend("5", &bad, nil); err == nil {
			t.Errorf("quantity %v must be rejected", bad)
		}
	}
	quantity, price := 1.5, 150.25
	if _, err := NormalizeAmend("5", &quantity, nil); err == nil {
		t.Error("fractional quantity must be rejected")
	}
	if _, err := NormalizeAmend("5", nil, &price); err != nil {
		t.Errorf("decimal price must be accepted: %v", err)
	}
}
