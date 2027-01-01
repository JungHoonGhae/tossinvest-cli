package ops

import (
	"context"
	"fmt"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/orderintent"
	"strings"
)

// ---------------------------------------------------------------------------
// Argument coercion helpers.
//
// Catalog.Call normalizes declared primitive arguments before dispatch. These
// helpers apply handler-level defaults and retain clear errors for direct tests
// or future internal callers that bypass the catalog.
// ---------------------------------------------------------------------------

func argString(args map[string]any, name string) (string, error) {
	v, ok := args[name]
	if !ok {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("parameter %q must be a string", name)
	}
	return s, nil
}

func argInt(args map[string]any, name string) (int, error) {
	v, ok := args[name]
	if !ok {
		return 0, nil
	}
	switch n := v.(type) {
	case float64:
		return int(n), nil
	case int:
		return n, nil
	default:
		return 0, fmt.Errorf("parameter %q must be an integer", name)
	}
}

func argBool(args map[string]any, name string) (bool, error) {
	v, ok := args[name]
	if !ok {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("parameter %q must be a boolean", name)
	}
	return b, nil
}

func argStringSlice(args map[string]any, name string) ([]string, error) {
	v, ok := args[name]
	if !ok {
		return nil, nil
	}
	if values, ok := v.([]string); ok {
		return values, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("parameter %q must be an array of strings", name)
	}
	out := make([]string, 0, len(arr))
	for i, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, fmt.Errorf("parameter %q[%d] must be a string", name, i)
		}
		out = append(out, s)
	}
	return out, nil
}

// readOperations returns the catalog of read-only official API operations.
func readOperations() []Operation {
	return []Operation{
		{
			ID: "auth_status", Method: "GET", Path: "local:auth-status", Backend: "none", Domain: "system",
			Category: "system", Summary: "Which backends are connected and when they expire (WTS session, official key); no secrets. If one is missing run `tossctl auth login` (WTS) or `tossctl openapi login` (official).",
			handler: func(_ context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.Auth, nil
			},
		},
		{
			ID: "accounts", Method: "GET", Path: "/api/v1/accounts",
			Category: "account", Summary: "List brokerage accounts.",
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.Client.Accounts(ctx)
			},
		},
		{
			ID: "buying_power", Method: "GET", Path: "/api/v1/buying-power",
			Category: "account", Summary: "Cash buying power for a currency.",
			Params: []Param{{Name: "currency", Type: "string", Required: true, Desc: `"KRW" or "USD"`}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				currency, err := argString(args, "currency")
				if err != nil {
					return nil, err
				}
				return d.Client.BuyingPower(ctx, currency)
			},
		},
		{
			ID: "holdings", Method: "GET", Path: "/api/v1/holdings",
			Category: "account", Summary: "Current stock holdings; optionally filter by symbol.",
			Params: []Param{{Name: "symbol", Type: "string", Desc: "optional ticker filter"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.Client.Holdings(ctx, orderintent.OfficialSymbol(symbol))
			},
		},
		{
			ID: "transaction_ledger", Method: "GET", Path: "/api/v1/transactions",
			Category: "account", Summary: "One page of the KR+US transaction ledger, unsettled first; from/to are settlement dates. Unsigned decimal amounts; type and is_cancellation give direction. Pages can be empty: follow has_next.",
			Params: []Param{
				{Name: "types", Type: "string[]", Desc: "OR filter: BUY, SELL, SECURITIES_TRANSFER_IN, SECURITIES_TRANSFER_OUT, DEPOSIT, WITHDRAWAL, EXCHANGE_IN, EXCHANGE_OUT, DIVIDEND, INTEREST, FEE (omit for all)"},
				{Name: "from", Type: "string", Desc: "settlement date YYYY-MM-DD, KST, inclusive"},
				{Name: "to", Type: "string", Desc: "settlement date YYYY-MM-DD, KST, inclusive; unsettled trades match by expected settlement date; omit for no upper bound"},
				{Name: "cursor", Type: "string", Desc: "next_cursor from the previous call with the same filters"},
				{Name: "limit", Type: "integer", Desc: "rows per page, 1–100 (0 = API default 20)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				var f official.TransactionsFilter
				var err error
				if f.Types, err = argStringSlice(args, "types"); err != nil {
					return nil, err
				}
				if f.From, err = argString(args, "from"); err != nil {
					return nil, err
				}
				if f.To, err = argString(args, "to"); err != nil {
					return nil, err
				}
				if f.Cursor, err = argString(args, "cursor"); err != nil {
					return nil, err
				}
				if f.Limit, err = argInt(args, "limit"); err != nil {
					return nil, err
				}
				return d.Client.Transactions(ctx, f)
			},
		},
		{
			ID: "orders", Method: "GET", Path: "/api/v1/orders",
			Category: "order",
			Summary:  "One page of Open API-supported orders; an empty result does not prove no orders exist.",
			Notes:    "While has_next, pass next_cursor as cursor. Unsupported types, including pre/post-market closing-price orders, are absent from lists and detail.",
			Params: []Param{
				{Name: "status", Type: "string", Desc: `"OPEN" or "CLOSED"`},
				{Name: "symbol", Type: "string"},
				{Name: "from", Type: "string", Desc: "start date YYYY-MM-DD"},
				{Name: "to", Type: "string", Desc: "end date YYYY-MM-DD"},
				{Name: "cursor", Type: "string", Desc: "next_cursor from a previous call's response"},
				{Name: "limit", Type: "integer", Desc: "orders per page (0 = API default)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				var f official.OrdersFilter
				var err error
				if f.Status, err = argString(args, "status"); err != nil {
					return nil, err
				}
				if f.Symbol, err = argString(args, "symbol"); err != nil {
					return nil, err
				}
				if f.From, err = argString(args, "from"); err != nil {
					return nil, err
				}
				if f.To, err = argString(args, "to"); err != nil {
					return nil, err
				}
				if f.Cursor, err = argString(args, "cursor"); err != nil {
					return nil, err
				}
				if f.Limit, err = argInt(args, "limit"); err != nil {
					return nil, err
				}
				return d.Client.Orders(ctx, f)
			},
		},
		{
			ID: "order", Method: "GET", Path: "/api/v1/orders/{orderId}",
			Category: "order", Summary: "One Open API-supported order by id. Unsupported types, including pre/post-market closing-price orders, are absent as in the list.",
			Params: []Param{{Name: "order_id", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				orderID, err := argString(args, "order_id")
				if err != nil {
					return nil, err
				}
				return d.Client.OrderByID(ctx, orderID)
			},
		},
		{
			ID: "conditional_orders", Method: "GET", Path: "/api/v1/conditional-orders",
			Category: "order", Summary: "List conditional orders. Returns one page; pass next_cursor back as cursor when has_next is true.",
			Params: []Param{
				{Name: "status", Type: "string", Desc: `"OPEN" (default) or "CLOSED"`},
				{Name: "symbol", Type: "string"},
				{Name: "cursor", Type: "string", Desc: "next_cursor from a previous response"},
				{Name: "limit", Type: "integer", Desc: "orders per page (0 = API default)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				status, err := argString(args, "status")
				if err != nil {
					return nil, err
				}
				if status == "" {
					status = "OPEN"
				}
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				cursor, err := argString(args, "cursor")
				if err != nil {
					return nil, err
				}
				limit, err := argInt(args, "limit")
				if err != nil {
					return nil, err
				}
				return d.Client.ConditionalOrders(ctx, status, symbol, cursor, limit)
			},
		},
		{
			ID: "conditional_order", Method: "GET", Path: "/api/v1/conditional-orders/{conditionalOrderId}",
			Category: "order", Summary: "Fetch one conditional order by id.",
			Params: []Param{{Name: "conditional_order_id", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argString(args, "conditional_order_id")
				if err != nil {
					return nil, err
				}
				return d.Client.ConditionalOrder(ctx, id)
			},
		},
		{
			ID: "strategies", Method: "GET", Path: "/api/v1/strategies",
			Category: "order", Summary: "List auto-order strategies (OPEN or CLOSED), newest first. Returns one page; pass next_cursor as cursor while has_next.",
			Params: []Param{
				{Name: "status", Type: "string", Desc: `"OPEN" (default: ACTIVE, PAUSED) or "CLOSED" (FINISHED, DELETED)`},
				{Name: "cursor", Type: "string", Desc: "next_cursor from a previous response"},
				{Name: "limit", Type: "integer", Desc: "strategies per page, 1-100 (0 = API default 20)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				status, err := argString(args, "status")
				if err != nil {
					return nil, err
				}
				status = strings.ToUpper(strings.TrimSpace(status))
				if status == "" {
					status = "OPEN"
				}
				if status != "OPEN" && status != "CLOSED" {
					return nil, &callError{fmt.Sprintf("status must be OPEN or CLOSED, got %q", status), ErrInvalidInput}
				}
				cursor, err := argString(args, "cursor")
				if err != nil {
					return nil, err
				}
				limit, err := argInt(args, "limit")
				if err != nil {
					return nil, err
				}
				if limit < 0 || limit > 100 {
					return nil, &callError{fmt.Sprintf("limit must be between 1 and 100, got %d", limit), ErrInvalidInput}
				}
				return d.Client.Strategies(ctx, official.StrategiesFilter{
					Status: status,
					Cursor: cursor,
					Limit:  limit,
				})
			},
		},
		{
			ID: "strategy", Method: "GET", Path: "/api/v1/strategies/{strategyId}",
			Category: "order", Summary: "Fetch one auto-order strategy and its trading_rules by strategy_id.",
			Params: []Param{{Name: "strategy_id", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argString(args, "strategy_id")
				if err != nil {
					return nil, err
				}
				id = strings.TrimSpace(id)
				if id == "" || id == "." || id == ".." {
					return nil, &callError{"invalid strategy_id", ErrInvalidInput}
				}
				return d.Client.Strategy(ctx, id)
			},
		},
		{
			ID: "strategy_runs", Method: "GET", Path: "/api/v1/strategies/{strategyId}/runs",
			Category: "order", Summary: "List execution runs and generated orders for a strategy. Returns one page; pass next_cursor as cursor while has_next.",
			Notes: "Each order's order_id can be looked up via order; order_id is null before placement or on failure.",
			Params: []Param{
				{Name: "strategy_id", Type: "string", Required: true},
				{Name: "triggered_only", Type: "boolean", Desc: "when true, return only TRIGGERED runs"},
				{Name: "cursor", Type: "string", Desc: "next_cursor from a previous response"},
				{Name: "limit", Type: "integer", Desc: "runs per page, 1-100 (0 = API default 20)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argString(args, "strategy_id")
				if err != nil {
					return nil, err
				}
				id = strings.TrimSpace(id)
				if id == "" || id == "." || id == ".." {
					return nil, &callError{"invalid strategy_id", ErrInvalidInput}
				}
				triggeredOnly, err := argBool(args, "triggered_only")
				if err != nil {
					return nil, err
				}
				cursor, err := argString(args, "cursor")
				if err != nil {
					return nil, err
				}
				limit, err := argInt(args, "limit")
				if err != nil {
					return nil, err
				}
				if limit < 0 || limit > 100 {
					return nil, &callError{fmt.Sprintf("limit must be between 1 and 100, got %d", limit), ErrInvalidInput}
				}
				return d.Client.StrategyRuns(ctx, id, official.StrategyRunsFilter{
					TriggeredOnly: triggeredOnly,
					Cursor:        cursor,
					Limit:         limit,
				})
			},
		},
		{
			ID: "sellable_quantity", Method: "GET", Path: "/api/v1/sellable-quantity", Backend: "auto",
			Category: "order", Summary: "Sellable quantity for a symbol.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetSellableQuantity(ctx, symbol)
			},
		},
		{
			ID: "prices", Method: "GET", Path: "/api/v1/prices",
			Category: "market", Summary: "Latest prices for one or more symbols.",
			Params: []Param{{Name: "symbols", Type: "string[]", Required: true, Desc: "list of tickers"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbols, err := argStringSlice(args, "symbols")
				if err != nil {
					return nil, err
				}
				return d.Client.Prices(ctx, orderintent.OfficialSymbols(symbols))
			},
		},
		{
			ID: "stocks", Method: "GET", Path: "/api/v1/stocks",
			Category: "market", Summary: "Stock metadata/quotes for one or more symbols.",
			Params: []Param{{Name: "symbols", Type: "string[]", Required: true, Desc: "list of tickers"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbols, err := argStringSlice(args, "symbols")
				if err != nil {
					return nil, err
				}
				return d.Client.Stocks(ctx, orderintent.OfficialSymbols(symbols))
			},
		},
		{
			ID: "quote", Method: "GET", Path: "/api/v1/prices", Backend: "auto",
			Category: "market", Summary: "One stock's quote. Web-session answers add change, volume, 52-week range, market cap.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true, Desc: "ticker such as 005930 or AAPL, a product code such as A005930, or a Korean name"}},
			Probe: &ProbeSpec{Name: "quote-product-prices", Method: "GET",
				URL: probeInfo + "/api/v1/product/stock-prices?meta=true&productCodes=A005930",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					for _, field := range []struct{ path, typ string }{
						{"result", "array"},
						{"result.0.productCode", "string"},
						{"result.0.close", "number"},
						{"result.0.currency", "string"},
					} {
						if err := ExpectPath(body, field.path, field.typ); err != nil {
							return err
						}
					}
					return nil
				}},
			ExtraProbes: []ProbeSpec{{Name: "quote-stock-infos", Method: "GET",
				URL: probeInfo + "/api/v2/stock-infos/A005930",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					if err := ExpectPath(body, "result.symbol", "string"); err != nil {
						return err
					}
					return ExpectPath(body, "result.currency", "string")
				}}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetQuote(ctx, symbol)
			},
		},
		{
			ID: "quote_chart", Method: "GET", Path: "/api/v1/candles", Backend: "auto",
			Category: "market", Summary: "One stock's intraday candles (1m to 60m), oldest first. For daily bars or paging use candles.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "ticker such as 005930 or AAPL, a product code such as A005930, or a Korean name"},
				{Name: "interval", Type: "string", Desc: "1m, 3m (default), 5m, 10m, 15m, 30m, or 60m"},
				{Name: "count", Type: "integer", Desc: "number of candles (default 30)"},
			},
			Probe: &ProbeSpec{Name: "quote-chart", Method: "GET",
				URL:   probeInfo + "/api/v1/c-chart/kr-s/A005930/min:3?count=1&session=main&useAdjustedRate=true",
				Check: statusAndPath("result.candles", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				interval, err := argString(args, "interval")
				if err != nil {
					return nil, err
				}
				if interval == "" {
					interval = "3m"
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				if count <= 0 {
					count = 30
				}
				return d.WTS.GetChart(ctx, symbol, interval, count)
			},
		},
		{
			ID: "orderbook", Method: "GET", Path: "/api/v1/orderbook", Backend: "auto",
			Category: "market", Summary: "Order book (bids/asks) for a symbol.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetOrderBook(ctx, symbol)
			},
		},
		{
			ID: "trades", Method: "GET", Path: "/api/v1/trades", Backend: "auto",
			Category: "market", Summary: "Recent trades for a symbol.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true},
				{Name: "count", Type: "integer", Desc: "number of trades (0 = API default)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetTrades(ctx, symbol, count)
			},
		},
		{
			ID: "candles", Method: "GET", Path: "/api/v1/candles",
			Category: "market", Summary: "OHLC candles for a symbol, normalized to oldest-first chronological order (latest close last), unlike the newest-first official response.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true},
				{Name: "interval", Type: "string", Required: true, Desc: "e.g. 1d, 1w, 1m"},
				{Name: "count", Type: "integer", Desc: "number of candles (0 = API default)"},
				{Name: "before", Type: "string", Desc: "cursor: return candles before this timestamp"},
				{Name: "adjusted", Type: "boolean", Desc: "price adjusted for splits/dividends"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				interval, err := argString(args, "interval")
				if err != nil {
					return nil, err
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				before, err := argString(args, "before")
				if err != nil {
					return nil, err
				}
				adjusted, err := argBool(args, "adjusted")
				if err != nil {
					return nil, err
				}
				return d.Client.Candles(ctx, orderintent.OfficialSymbol(symbol), interval, count, before, adjusted)
			},
		},
		{
			ID: "price_limits", Method: "GET", Path: "/api/v1/price-limits", Backend: "auto",
			Category: "market", Summary: "Upper/lower price limits for a symbol.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetPriceLimits(ctx, symbol)
			},
		},
		{
			ID: "warnings", Method: "GET", Path: "/api/v1/stocks/{symbol}/warnings", Backend: "auto",
			Category: "market", Summary: "Trading warnings/designations for a symbol.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockWarnings(ctx, symbol)
			},
		},
		{
			ID: "exchange_rate", Method: "GET", Path: "/api/v1/exchange-rate",
			Category: "market", Summary: "Exchange rate between two currencies.",
			Params: []Param{
				{Name: "base", Type: "string", Required: true, Desc: `e.g. "USD"`},
				{Name: "quote", Type: "string", Required: true, Desc: `e.g. "KRW"`},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				base, err := argString(args, "base")
				if err != nil {
					return nil, err
				}
				quote, err := argString(args, "quote")
				if err != nil {
					return nil, err
				}
				return d.Client.ExchangeRate(ctx, base, quote)
			},
		},
		{
			ID: "commissions", Method: "GET", Path: "/api/v1/commissions", Backend: "auto",
			Category: "market", Summary: "Commission/fee schedule for a symbol.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetCommission(ctx, symbol)
			},
		},
		{
			ID: "market_stocks", Method: "GET", Path: "/api/v1/stocks/all",
			Category: "market", Summary: "Every tradable stock on one market, sorted by symbol — thousands of rows, no pagination, refreshed daily: cache it. Symbols feed the per-symbol operations.",
			Params: []Param{
				{Name: "market", Type: "string", Required: true, Desc: `"KOSPI", "KOSDAQ", "NYSE", "NASDAQ", "AMEX", "KR_ETC", or "US_ETC"`},
				{Name: "status", Type: "string", Desc: `"ACTIVE" (default), "SCHEDULED", or "DELISTED"`},
				{Name: "security_type", Type: "string", Desc: `"STOCK", "ETF", "REIT", "ETN", … (omit for all)`},
				{Name: "common_share", Type: "boolean", Desc: "common shares only"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				market, err := argString(args, "market")
				if err != nil {
					return nil, err
				}
				status, _ := args["status"].(string)
				secType, _ := args["security_type"].(string)
				common, _ := args["common_share"].(bool)
				return d.Client.ListStocks(ctx, market, status, secType, common)
			},
		},
		{
			ID: "sector_catalog", Method: "GET", Path: "/api/v1/sectors",
			Category: "market", Summary: "Official sector taxonomy: all sectors with depth (0–2) and parent id; ids feed the other sector_* ops. Not the WTS TICS tree.",
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.Client.Sectors(ctx)
			},
		},
		{
			ID: "investor_trading_rankings", Method: "GET", Path: "/api/v1/rankings/investor-trading",
			Category: "market", Summary: "KR net-buy and net-sell leaders per investor type, latest business day. Amounts are positive KRW; no names or quotes.",
			Params: []Param{{Name: "count", Type: "integer", Desc: "rows per list, 1–100 (default 10)"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				return d.Client.InvestorTradingRankings(ctx, count)
			},
		},
		{
			ID: "sector_rankings", Method: "GET", Path: "/api/v1/sectors/rankings",
			Category: "market", Summary: "Top-100 official sectors (depth 0–1) by change rate or trading amount. Rates are decimal ratios; KRW amounts null without data.",
			Params: []Param{
				{Name: "type", Type: "string", Required: true, Desc: `"TOP_GAINERS" or "MARKET_TRADING_AMOUNT"`},
				{Name: "market", Type: "string", Desc: `"KR" (default) or "US"`},
				{Name: "duration", Type: "string", Desc: `"1d" (default), "1w", "1mo", "3mo", "6mo", or "1y" — trading days`},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				typ, err := argString(args, "type")
				if err != nil {
					return nil, err
				}
				market, _ := args["market"].(string)
				duration, _ := args["duration"].(string)
				return d.Client.SectorRankings(ctx, typ, market, duration)
			},
		},
		{
			ID: "sector_profile", Method: "GET", Path: "/api/v1/sectors/{sectorId}",
			Category: "market", Summary: "One official sector's summary and 1d–1y change rates (decimal ratio, null = no constituents on that market).",
			Params: []Param{
				{Name: "sector_id", Type: "string", Required: true, Desc: "id from sector_catalog"},
				{Name: "market", Type: "string", Desc: `"KR" (default) or "US"`},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argString(args, "sector_id")
				if err != nil {
					return nil, err
				}
				market, _ := args["market"].(string)
				return d.Client.Sector(ctx, id, market)
			},
		},
		{
			ID: "sector_constituents", Method: "GET", Path: "/api/v1/sectors/{sectorId}/stocks",
			Category: "market", Summary: "Common stocks in an official sector (sub-sectors included), market cap desc. Today's volume/amount null without a quote.",
			Params: []Param{
				{Name: "sector_id", Type: "string", Required: true, Desc: "id from sector_catalog"},
				{Name: "market", Type: "string", Desc: `"KR" (default) or "US"`},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argString(args, "sector_id")
				if err != nil {
					return nil, err
				}
				market, _ := args["market"].(string)
				return d.Client.SectorStocks(ctx, id, market)
			},
		},
		{
			ID: "sector_etfs", Method: "GET", Path: "/api/v1/sectors/{sectorId}/etfs",
			Category: "market", Summary: "ETFs under an official sector (sub-sectors excluded): symbol and name only.",
			Params: []Param{
				{Name: "sector_id", Type: "string", Required: true, Desc: "id from sector_catalog"},
				{Name: "market", Type: "string", Desc: `"KR" (default) or "US"`},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argString(args, "sector_id")
				if err != nil {
					return nil, err
				}
				market, _ := args["market"].(string)
				return d.Client.SectorETFs(ctx, id, market)
			},
		},
		{
			// CLI 에만 있고 ops 에 빠져 있었다 — 에이전트는 시장 수급을 볼 수 없었다.
			// 종목별은 stock_supply 다. 이쪽은 지수(KOSPI/KOSDAQ) 단위다.
			ID: "market_investor_trading", Method: "GET", Path: "/api/v1/market-indicators/{symbol}/investor-trading",
			Category: "market", Summary: "Market-wide investor trading for an index (KOSPI/KOSDAQ) over time — individual, foreigner, institution, other. For a single stock's supply use stock_supply instead.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "index symbol, e.g. KOSPI or KOSDAQ"},
				{Name: "interval", Type: "string", Desc: `"1d" (default), "1w", "1mo", or "1y"`},
				{Name: "count", Type: "integer", Desc: "rows, up to 100"},
				{Name: "until", Type: "string", Desc: "cursor from a previous page"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				interval, _ := args["interval"].(string)
				until, _ := args["until"].(string)
				return d.Client.MarketInvestorTrading(ctx, symbol, interval, count, until)
			},
		},
		{
			ID: "market_rankings", Method: "GET", Path: "/api/v1/rankings",
			Category: "market", Summary: "Stock rankings by trading amount, volume, gain, or loss, market-wide or within Toss.",
			Params: []Param{
				{Name: "type", Type: "string", Desc: "MARKET_TRADING_AMOUNT (default) | MARKET_TRADING_VOLUME | TOP_GAINERS | TOP_LOSERS | TOSS_SECURITIES_TRADING_AMOUNT | TOSS_SECURITIES_TRADING_VOLUME"},
				{Name: "market", Type: "string", Desc: `"KR" (default) or "US"`},
				{Name: "duration", Type: "string", Desc: "realtime | 1d (default) | 1w | 1mo | 3mo | 6mo | 1y"},
				{Name: "exclude_caution", Type: "boolean", Desc: "leave out investment-caution stocks"},
				{Name: "count", Type: "integer", Desc: "rows, up to 100 (0 = API default 100)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				typ, err := argString(args, "type")
				if err != nil {
					return nil, err
				}
				if typ == "" {
					typ = "MARKET_TRADING_AMOUNT"
				}
				market, err := argString(args, "market")
				if err != nil {
					return nil, err
				}
				if market == "" {
					market = "KR"
				}
				duration, err := argString(args, "duration")
				if err != nil {
					return nil, err
				}
				if duration == "" {
					duration = "1d"
				}
				excludeCaution, err := argBool(args, "exclude_caution")
				if err != nil {
					return nil, err
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				return d.Client.Rankings(ctx, typ, market, duration, excludeCaution, count)
			},
		},
		{
			ID: "market_indicator_prices", Method: "GET", Path: "/api/v1/market-indicators/prices",
			Category: "market", Summary: "Latest KOSPI, KOSDAQ, and Korean treasury yield (KR_BOND_*) values.",
			Params: []Param{{Name: "symbols", Type: "string[]", Desc: "default KOSPI and KOSDAQ; up to 200, e.g. KR_BOND_10Y"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbols, err := argStringSlice(args, "symbols")
				if err != nil {
					return nil, err
				}
				if len(symbols) == 0 {
					symbols = []string{"KOSPI", "KOSDAQ"}
				}
				return d.Client.MarketIndicatorPrices(ctx, symbols)
			},
		},
		{
			ID: "market_indicator_candles", Method: "GET", Path: "/api/v1/market-indicators/{symbol}/candles",
			Category: "market", Summary: "Candles for one market_indicator_prices symbol, newest first. Page with next_before.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "KOSPI, KOSDAQ, or KR_BOND_*"},
				{Name: "interval", Type: "string", Desc: "1d (default) or 1m; bonds have 1d only"},
				{Name: "count", Type: "integer", Desc: "number of candles, up to 200 (0 = API default 100)"},
				{Name: "before", Type: "string", Desc: "next_before from the previous page"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				interval, err := argString(args, "interval")
				if err != nil {
					return nil, err
				}
				if interval == "" {
					interval = "1d"
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				before, err := argString(args, "before")
				if err != nil {
					return nil, err
				}
				return d.Client.MarketIndicatorCandles(ctx, symbol, interval, count, before)
			},
		},
		{
			ID: "stock_supply", Method: "GET", Path: "/api/v1/stocks/{symbol}/supply",
			Category: "market", Summary: "KR daily investor flows (7-way institutions, foreign holdings, CFD), short selling, credit, lending or program trades.",
			Notes: "Cursor pagination. Unavailable fields are omitted, distinct from zero. Short rates are decimal ratios of daily totals including pre/post-market closing-price sessions and after-market.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "KR ticker, e.g. 005930"},
				{Name: "type", Type: "string", Desc: `"investor" (default), "short", "credit", "lending", or "program"`},
				{Name: "count", Type: "integer", Desc: "rows per page (server default 10)"},
				{Name: "until", Type: "string", Desc: "cursor from a previous page's next_until"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				kindArg, _ := args["type"].(string)
				if kindArg == "" {
					kindArg = "investor"
				}
				var kind domain.SupplyKind
				for _, k := range official.SupplyKinds() {
					if string(k) == strings.ToLower(strings.TrimSpace(kindArg)) {
						kind = k
					}
				}
				if kind == "" {
					return nil, fmt.Errorf("unknown type %q", kindArg)
				}
				count, err := argInt(args, "count")
				if err != nil {
					return nil, err
				}
				until, _ := args["until"].(string)
				return d.Client.Supply(ctx, orderintent.OfficialSymbol(symbol), kind, count, until)
			},
		},
		{
			ID: "market_calendar", Method: "GET", Path: "/api/v1/market-calendar/{country}",
			Category: "market", Summary: "KR/US previous/today/next business-day sessions and holiday flag.",
			Notes: "KR after_market is the KRX/NXT union (absent only if both close); its single_price_auction_end is NXT-based and omitted if NXT closes. KR pre/post closing-price sessions excluded; US includes day_market.",
			Params: []Param{
				{Name: "country", Type: "string", Required: true, Desc: `"KR" or "US"`},
				{Name: "date", Type: "string", Desc: "reference date YYYY-MM-DD (default: today)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				country, err := argString(args, "country")
				if err != nil {
					return nil, err
				}
				date, err := argString(args, "date")
				if err != nil {
					return nil, err
				}
				return d.Client.MarketCalendar(ctx, country, date)
			},
		},
	}
}
