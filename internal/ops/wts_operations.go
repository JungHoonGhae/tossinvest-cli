package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/privacy"
)

// Probe hosts — raw URLs on purpose (probes bypass the typed client so a
// server-side contract change is caught even when client code is in lockstep).
const (
	probeAPI  = "https://wts-api.tossinvest.com"
	probeCert = "https://wts-cert-api.tossinvest.com"
	probeInfo = "https://wts-info-api.tossinvest.com"
)

// sharedWTSProbes are runtime dependencies reused by multiple operations.
// Operations point at these names through ProbeRefs so the dependency graph is
// explicit without issuing the same health-check request more than once.
func sharedWTSProbes() []ProbeSpec {
	return []ProbeSpec{
		{Name: "holdings-news", Method: "POST", URL: probeInfo + "/api/v1/dashboard/wts/news", Body: `{"type":"PERSONALIZE_HOLD","size":1}`, Check: statusAndPath("result.news", "array")},
		{Name: "transactions-kr", Method: "GET", URL: probeAPI + "/api/v3/my-assets/transactions/markets/kr?size=1&filters=0&range.from=" + time.Now().In(tossclient.KoreaLocation).Format("2006-01-02") + "&range.to=" + time.Now().In(tossclient.KoreaLocation).Format("2006-01-02"), Check: statusAndPath("result.body", "array")},
		{Name: "transactions-us", Method: "GET", URL: probeAPI + "/api/v3/my-assets/transactions/markets/us?size=1&filters=0&range.from=" + time.Now().In(tossclient.KoreaLocation).Format("2006-01-02") + "&range.to=" + time.Now().In(tossclient.KoreaLocation).Format("2006-01-02"), Check: statusAndPath("result.body", "array")},

		{Name: "portfolio-positions", Method: "POST",
			URL:  probeCert + "/api/v2/dashboard/asset/sections/all",
			Body: `{"types":["SORTED_OVERVIEW"]}`,
			Check: func(status int, body []byte) error {
				if err := ExpectStatus(status, 200); err != nil {
					return err
				}
				if err := ExpectPath(body, "result.sections", "array"); err != nil {
					return err
				}
				var env struct {
					Result struct {
						Sections []struct {
							Type string `json:"type"`
							Data struct {
								Products json.RawMessage `json:"products"`
							} `json:"data"`
						} `json:"sections"`
					} `json:"result"`
				}
				if err := json.Unmarshal(body, &env); err != nil {
					return fmt.Errorf("decode sections: %v", err)
				}
				if len(env.Result.Sections) == 0 {
					return fmt.Errorf("result.sections is empty — likely body-contract regression (#29-class)")
				}
				if env.Result.Sections[0].Type != "SORTED_OVERVIEW" {
					return fmt.Errorf("expected section[0].type=SORTED_OVERVIEW, got %q", env.Result.Sections[0].Type)
				}
				if !bytes.HasPrefix(bytes.TrimSpace(env.Result.Sections[0].Data.Products), []byte("[")) {
					return fmt.Errorf("section[0].data.products is not an array")
				}
				return nil
			}},
		{Name: "pending-orders", Method: "GET",
			URL:   probeCert + "/api/v1/trading/orders/histories/all/pending",
			Check: statusAndPath("result", "array")},
		{Name: "earning-call", Method: "GET",
			URL:   probeInfo + "/api/v1/earning-call/upcoming",
			Check: statusAndPath("result", "array")},
		{
			Name:   "account-list",
			Method: "GET",
			URL:    probeAPI + "/api/v1/account/list",
			Check:  statusAndPath("result.accountList", "array"),
		},
		{
			Name:   "notification-settings",
			Method: "GET",
			URL:    probeCert + "/api/v1/user-alimies",
			Check:  statusAndNotificationSettings(),
		},
		{
			Name: "stock-search", Method: "POST",
			URL: probeInfo + "/api/v2/search/stocks", Body: `{"query":"AAPL"}`,
			Check: statusAndPath("result.stocks", "array"),
		},
		{
			Name: "watchlist-group", Method: "GET",
			URL:                  probeCert + "/api/v1/new-watchlists/groups?ids={watchlistGroupId}&includePrice=true",
			WatchlistGroupScoped: true,
			Check:                statusAndWatchlistGroup(),
		},
	}
}

func statusAndWatchlistGroup() func(int, []byte) error {
	return statusAndWatchlistFolders(true)
}

func statusAndWatchlistFolders(requireFolder bool) func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		if err := ExpectPath(body, "result.watchlists", "array"); err != nil {
			return err
		}
		var envelope struct {
			Result struct {
				Watchlists []struct {
					ID        *int64          `json:"id"`
					ItemCount *int            `json:"itemCount"`
					Items     json.RawMessage `json:"items"`
				} `json:"watchlists"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			return fmt.Errorf("decode watchlist folder: %v", err)
		}
		if requireFolder && len(envelope.Result.Watchlists) == 0 {
			return fmt.Errorf("result.watchlists must contain the requested folder")
		}
		for _, group := range envelope.Result.Watchlists {
			if group.ID == nil || *group.ID <= 0 {
				return fmt.Errorf("watchlist folder is missing a positive numeric id")
			}
			if group.ItemCount == nil || *group.ItemCount < 0 {
				return fmt.Errorf("watchlist folder %d is missing a valid itemCount", *group.ID)
			}
			var items []struct {
				Code string `json:"code"`
			}
			if len(group.Items) == 0 || string(group.Items) == "null" || json.Unmarshal(group.Items, &items) != nil || items == nil {
				return fmt.Errorf("watchlist folder %d is missing its items array", *group.ID)
			}
			if *group.ItemCount != len(items) {
				return fmt.Errorf("watchlist folder %d itemCount=%d but items has %d entries", *group.ID, *group.ItemCount, len(items))
			}
			for _, item := range items {
				if strings.TrimSpace(item.Code) == "" {
					return fmt.Errorf("watchlist folder %d contains an item without a product code", *group.ID)
				}
			}
		}
		return nil
	}
}

func statusAndWatchlistGroupsSimple() func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		if err := ExpectPath(body, "result.watchlists", "array"); err != nil {
			return err
		}
		var envelope struct {
			Result struct {
				Watchlists []struct {
					ID        *int64 `json:"id"`
					ItemCount *int   `json:"itemCount"`
				} `json:"watchlists"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			return fmt.Errorf("decode watchlist folders: %v", err)
		}
		for _, group := range envelope.Result.Watchlists {
			if group.ID == nil || *group.ID <= 0 || group.ItemCount == nil || *group.ItemCount < 0 {
				return fmt.Errorf("watchlist folder metadata requires a positive id and non-negative itemCount")
			}
		}
		return nil
	}
}

func statusAndNotificationSettings() func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		if err := ExpectPath(body, "result", "array"); err != nil {
			return err
		}
		var env struct {
			Result []struct {
				Type    *string `json:"type"`
				Enabled *bool   `json:"enabled"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			return fmt.Errorf("decode notification settings: %v", err)
		}
		seen := map[string]bool{}
		for index, setting := range env.Result {
			if setting.Enabled == nil {
				return fmt.Errorf("result[%d] requires enabled boolean", index)
			}
			if setting.Type == nil || strings.TrimSpace(*setting.Type) == "" {
				continue
			}
			seen[*setting.Type] = true
		}
		var missing []string
		for _, required := range []string{"AI_ISSUE_SNS_RELEASE", "FOMC_LIVE", "REASONING_SUBSCRIPTION"} {
			if !seen[required] {
				missing = append(missing, required)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("result missing required notification types: %s", strings.Join(missing, ", "))
		}
		return nil
	}
}

func statusAndPath(path, typ string) func(int, []byte) error {
	return statusAndPaths([2]string{path, typ})
}

func statusAndPaths(expected ...[2]string) func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		for _, item := range expected {
			if err := ExpectPath(body, item[0], item[1]); err != nil {
				return err
			}
		}
		return nil
	}
}

// checkIndexInfo accepts a response without session info, as seen on a holiday.
// When the open state is present, the session times must be too.
func checkIndexInfo(status int, body []byte) error {
	if err := statusAndPaths(
		[2]string{"result.priceFeedType.code", "string"},
		[2]string{"result.priceFeedType.description", "string"},
	)(status, body); err != nil {
		return err
	}
	var env struct {
		Result struct {
			TradingStartAt any `json:"tradingStartAt"`
			TradingEndAt   any `json:"tradingEndAt"`
			MarketOpen     any `json:"isMarketOpen"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("decode index info: %v", err)
	}
	info := env.Result
	for _, field := range []struct {
		path, kind string
		value      any
	}{
		{"result.isMarketOpen", "bool", info.MarketOpen},
		{"result.tradingStartAt", "string", info.TradingStartAt},
		{"result.tradingEndAt", "string", info.TradingEndAt},
	} {
		if field.value == nil && info.MarketOpen == nil {
			continue
		}
		if err := ExpectPath(body, field.path, field.kind); err != nil {
			return err
		}
	}
	return nil
}

// expectPathKind is ExpectPath with alternatives, such as "number|null" for a
// USD value Toss does not always have. The key itself must still be present.
func expectPathKind(body []byte, path, kinds string) error {
	var err error
	for _, kind := range strings.Split(kinds, "|") {
		if err = ExpectPath(body, path, kind); err == nil {
			return nil
		}
	}
	return err
}

func statusAndCursorPage() func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		if err := ExpectPath(body, "result.body", "array"); err != nil {
			return err
		}
		if err := ExpectPath(body, "result.nextCursorKey", "string"); err == nil {
			return nil
		}
		return ExpectPath(body, "result.nextCursorKey", "null")
	}
}

func statusAndOptionalArrayItemPaths(expected ...[2]string) func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		if err := ExpectPath(body, "result", "array"); err != nil {
			return err
		}
		var envelope struct {
			Result []json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			return fmt.Errorf("decode result array: %v", err)
		}
		if len(envelope.Result) == 0 {
			return nil
		}
		for _, item := range expected {
			if err := ExpectPath(envelope.Result[0], item[0], item[1]); err != nil {
				return err
			}
		}
		return nil
	}
}

func statusAndNullableResultPaths(expected ...[2]string) func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := ExpectStatus(status, 200); err != nil {
			return err
		}
		var envelope struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			return fmt.Errorf("decode body: %v", err)
		}
		result := bytes.TrimSpace(envelope.Result)
		if len(result) == 0 {
			return fmt.Errorf("missing result")
		}
		if bytes.Equal(result, []byte("null")) {
			return nil
		}
		for _, item := range expected {
			if err := ExpectPath(body, item[0], item[1]); err != nil {
				return err
			}
		}
		return nil
	}
}

// wtsOperations returns the catalog of WTS-only read operations — features the
// official Open API does not expose (rankings, flows, indices, AI signals,
// screener, sectors, earnings, briefing, community, dividends, Prime,
// transactions). They dispatch to the embedded web-session client (d.WTS) and
// are marked Backend "wts" so Catalog.Call verifies a session before running
// them (a missing session yields a "run tossctl auth login" error).
//
// These are read-only. Order execution stays on the official path (writes.go).
func wtsOperations() []Operation {
	todayKST := time.Now().In(time.FixedZone("KST", 9*60*60)).Format("2006-01-02")
	return []Operation{
		{
			ID: "market_indices", Method: "GET", Path: "wts:market/indices", Backend: "wts",
			Category: "market", Summary: "Major market indices (KOSPI/KOSDAQ/NASDAQ/S&P500/VIX etc).",
			Probe: &ProbeSpec{Name: "market-index", Method: "GET",
				URL:   probeCert + "/api/v1/dashboard/wts/overview/indicator/index",
				Check: statusAndPath("result.majorIndicatorInfos", "array")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetMarketIndices(ctx)
			},
		},
		{
			ID: "index_detail", Method: "GET", Path: "wts:market/index", Backend: "wts",
			Category: "market", Summary: "Index detail quote (OHLC, 52w range, session hours/open state, realtime or delayed feed) by code or name.",
			Params: []Param{{Name: "query", Type: "string", Required: true, Desc: `index code or name, e.g. "nasdaq" or "코스피"`}},
			Probe: &ProbeSpec{Name: "index-prices", Method: "GET",
				URL: probeInfo + "/api/v1/index-prices/KGG01P",
				Check: statusAndPaths(
					[2]string{"result.open", "number"},
					[2]string{"result.high", "number"},
					[2]string{"result.low", "number"},
					[2]string{"result.close", "number"},
					[2]string{"result.base", "number"},
				)},
			ExtraProbes: []ProbeSpec{{Name: "index-info", Method: "GET",
				URL:   probeInfo + "/api/v2/index-infos/KGG01P",
				Check: checkIndexInfo}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				query, err := argString(args, "query")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetIndexDetail(ctx, query)
			},
		},
		{
			ID: "stock_ranking", Method: "GET", Path: "wts:rankings/realtime/stock", Backend: "wts",
			Category: "market", Summary: "Realtime popularity ranking (most-viewed stocks).",
			Params: []Param{{Name: "size", Type: "integer", Desc: "number of rows (default 20)"}},
			Probe: &ProbeSpec{Name: "stock-ranking", Method: "GET",
				URL:   probeInfo + "/api/v1/rankings/realtime/stock?size=1",
				Check: statusAndPath("result.data", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockRanking(ctx, size)
			},
		},
		{
			ID: "investor_rankings", Method: "GET", Path: "wts:rankings/investor", Backend: "wts",
			Category: "market", Summary: "Top net-buy stocks by investor type, with names and quotes. investor_trading_rankings adds net-sell.",
			Params: []Param{{Name: "size", Type: "integer", Desc: "number of rows (default 10)"}},
			Probe: &ProbeSpec{Name: "investor-rankings", Method: "GET",
				URL:   probeInfo + "/api/v1/dashboard/wts/overview/rankings/by-investors",
				Check: statusAndPath("result.rankings", "object")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetInvestorRankings(ctx, size)
			},
		},
		{
			ID: "theme_rankings", Method: "GET", Path: "wts:rankings/theme", Backend: "wts",
			Category: "market", Summary: "Theme movement ranking (top-moving Toss themes today).",
			Params: []Param{{Name: "size", Type: "integer", Desc: "number of rows (0 = all)"}},
			Probe: &ProbeSpec{Name: "theme-rankings", Method: "GET",
				URL:   probeInfo + "/api/v1/tics/rankings",
				Check: statusAndPath("result.data", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetThemeRankings(ctx, size)
			},
		},
		{
			ID: "sectors", Method: "GET", Path: "wts:market/sectors", Backend: "wts",
			Category: "market", Summary: "Sector movement (39 top-level sectors, 1d/1mo/1y returns).",
			Probe: &ProbeSpec{Name: "sectors-tics", Method: "GET",
				URL:   probeInfo + "/api/v1/tics/all",
				Check: statusAndPath("result.ticsItems", "array")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetSectors(ctx)
			},
		},
		{
			ID: "sector_detail", Method: "GET", Path: "wts:market/sector", Backend: "wts", Domain: "securities",
			Category: "market", Summary: "One TICS sector's overview plus the server-default first page of constituent stocks, related ETFs, and news, with total counts.",
			Params: []Param{{Name: "id", Type: "integer", Required: true, Desc: "sector id from sectors"}},
			Probe: &ProbeSpec{Name: "sector-detail-overview", Method: "GET",
				URL:   probeInfo + "/api/v2/dashboard/wts/overview/tics/1/overview",
				Check: statusAndPath("result.ticsId", "number")},
			ExtraProbes: []ProbeSpec{
				{Name: "sector-detail-simple", Method: "GET", URL: probeInfo + "/api/v2/dashboard/wts/overview/tics/1/simple", Check: statusAndPaths([2]string{"result.ticsId", "number"}, [2]string{"result.changeRate", "number"})},
				{Name: "sector-detail-stocks", Method: "POST", URL: probeInfo + "/api/v2/dashboard/wts/overview/tics/1/stocks", Body: `{}`, Check: statusAndPaths([2]string{"result.stocks", "array"}, [2]string{"result.totalCount", "number"})},
				{Name: "sector-detail-etfs", Method: "POST", URL: probeInfo + "/api/v2/dashboard/wts/overview/tics/1/etfs", Body: `{}`, Check: statusAndPaths([2]string{"result.etfs", "array"}, [2]string{"result.totalCount", "number"})},
				{Name: "sector-detail-news", Method: "GET", URL: probeInfo + "/api/v2/dashboard/wts/overview/tics/1/news", Check: statusAndPaths([2]string{"result.body", "array"}, [2]string{"result.totalCount", "number"})},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				id, err := argInt(args, "id")
				if err != nil {
					return nil, err
				}
				if id <= 0 {
					return nil, fmt.Errorf("parameter %q must be greater than zero", "id")
				}
				return d.WTS.GetSectorDetail(ctx, id)
			},
		},
		{
			ID: "ai_signals", Method: "GET", Path: "wts:market/signals", Backend: "wts",
			Category: "market", Summary: "Toss AI trading signals.",
			Probe: &ProbeSpec{Name: "ai-signals", Method: "GET",
				URL:   probeInfo + "/api/v2/reasoning-contents/interest",
				Check: statusAndPath("result.data", "array")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetAISignals(ctx)
			},
		},
		{
			ID: "ai_signal_detail", Method: "GET", Path: "wts:market/signal", Backend: "wts", Domain: "securities",
			Category: "market", Summary: "Current AI reasoning for a stock, equity ETF or index, including evidence and source news.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "ticker or Toss product code"},
				{Name: "product_type", Type: "string", Desc: `stocks (default), equity_etf, or index (use a market index code)`},
			},
			// A product can legitimately have no current signal. The probe accepts
			// result:null, but validates the detail schema whenever a signal is active.
			// Runtime calls preserve the null case as Found=false.
			Probe: &ProbeSpec{Name: "ai-signal-detail", Method: "GET",
				URL: probeInfo + "/api/v1/dashboard/wts/overview/ai-signals/detail?productCode=A005930&productType=STOCKS",
				Check: statusAndNullableResultPaths(
					[2]string{"result.signalId", "string"},
					[2]string{"result.reasoning.issue.assetCode", "string"},
					[2]string{"result.reasoning.news.data", "array"},
					[2]string{"result.relatedReasoning.details", "array"},
				)},
			ExtraProbes: []ProbeSpec{{Name: "ai-index-detail", Method: "GET",
				URL: probeCert + "/api/v1/reasoning/indices/KGG01P/detail",
				Check: statusAndNullableResultPaths(
					[2]string{"result.signalId", "string"},
					[2]string{"result.reasoning.issue.assetCode", "string"},
					[2]string{"result.reasoning.news.data", "array"},
				)}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				productType, err := argString(args, "product_type")
				if err != nil {
					return nil, err
				}
				if productType == "" {
					productType = "stocks"
				}
				return d.WTS.GetAISignalDetail(ctx, symbol, productType)
			},
		},
		{
			ID: "screener_presets", Method: "GET", Path: "wts:market/screener", Backend: "wts",
			Category: "market", Summary: "Screener presets (value/dividend/growth condition searches).",
			Probe: &ProbeSpec{Name: "screener-presets", Method: "GET",
				URL:   probeCert + "/api/v2/screener/presets/common?useCustom=true",
				Check: statusAndPath("result", "array")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetScreenerPresets(ctx)
			},
		},
		{
			ID: "market_screener", Method: "POST", Path: "wts:market/screener/run", Backend: "wts",
			Category: "market", Summary: "Stocks matching one screener_presets condition set, or your own filters.",
			Params: []Param{
				{Name: "preset", Type: "string", Desc: "preset id from screener_presets; give this or filters"},
				{Name: "filters", Type: "string", Desc: "JSON array of filters, shaped like a preset's filters"},
				{Name: "nation", Type: "string", Desc: `"kr" (default) or "us"`},
				{Name: "size", Type: "integer", Desc: "max stocks (default 30)"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				preset, err := argString(args, "preset")
				if err != nil {
					return nil, err
				}
				filters, err := argString(args, "filters")
				if err != nil {
					return nil, err
				}
				if (preset == "") == (filters == "") {
					return nil, fmt.Errorf("give exactly one of preset and filters")
				}
				nation, err := argString(args, "nation")
				if err != nil {
					return nil, err
				}
				if nation != "" && nation != "kr" && nation != "us" {
					return nil, fmt.Errorf(`nation must be "kr" or "us"`)
				}
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				if preset != "" {
					return d.WTS.RunScreener(ctx, preset, nation, size)
				}
				var list []json.RawMessage
				if json.Unmarshal([]byte(filters), &list) != nil || len(list) == 0 {
					return nil, fmt.Errorf("filters must be a non-empty JSON array")
				}
				return d.WTS.RunScreenerRaw(ctx, filters, nation, size)
			},
		},
		{
			ID: "trading_flows", Method: "GET", Path: "wts:stock/trading-trend", Backend: "wts",
			Category: "market", Summary: "Per-stock investor net-buy flows (individual/foreign/institution, KRX only).",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "KR ticker, e.g. 005930"},
				{Name: "size", Type: "integer", Desc: "number of days (default 20)"},
			},
			Probe: &ProbeSpec{Name: "trading-flows", Method: "GET",
				URL:   probeInfo + "/api/v1/stock-infos/trade/trend/trading-trend?productCode=A005930&size=1",
				Check: statusAndPath("result.body", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetTradingFlows(ctx, symbol, size)
			},
		},
		{
			ID: "earning_calls", Method: "GET", Path: "wts:market/earnings", Backend: "wts",
			Category: "market", Summary: "Upcoming earnings-call schedule.",
			ProbeRefs: []string{"earning-call"},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetEarningCalls(ctx)
			},
		},
		{
			ID: "earning_call_detail", Method: "GET", Path: "wts:market/earnings/{event_id}", Backend: "wts", Domain: "securities",
			Category: "market", Summary: "Earnings-call report metadata and published audio, transcript, and slide links.",
			Params: []Param{{Name: "event_id", Type: "integer", Required: true, Desc: "event id returned by earning_calls"}},
			Probe: &ProbeSpec{Name: "earning-call-detail", Method: "GET",
				URL:   probeCert + "/api/v1/earning-call/events/228692/info",
				Check: statusAndPath("result.eventId", "number")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				eventID, err := argInt(args, "event_id")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetEarningCallDetail(ctx, int64(eventID))
			},
		},
		{
			ID: "news_briefing", Method: "GET", Path: "wts:market/briefing", Backend: "wts",
			Category: "market", Summary: "Personalized AI briefing enriched with the related holding/watchlist asset, return, signal direction, reasoning title, and source headlines.",
			Probe: &ProbeSpec{Name: "news-briefing", Method: "GET",
				URL:   probeCert + "/api/v2/reasoning/personalized",
				Check: statusAndPath("result.items", "array")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetNewsBriefing(ctx)
			},
		},
		{
			ID: "market_news_briefing", Method: "GET", Path: "wts:market/briefing/latest", Backend: "wts", Domain: "securities",
			Category: "market", Summary: "Latest non-personalized AI briefing for the Korean or US market.",
			Params: []Param{{Name: "market", Type: "string", Required: true, Desc: `"kr" or "us"`}},
			Probe: &ProbeSpec{Name: "market-news-briefing", Method: "GET",
				URL:   probeCert + "/api/v1/dashboard/wts/overview/ai-signals/latest?nationCode=KOR",
				Check: statusAndPath("result.items", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				market, err := argString(args, "market")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetMarketNewsBriefing(ctx, market)
			},
		},
		{
			ID: "community_rankings", Method: "GET", Path: "wts:community/rankings", Backend: "wts",
			Category: "market", Summary: "Toss community rankings (influencer / profit / followers).",
			Params: []Param{{Name: "type", Type: "string", Required: true, Desc: `"influencer", "profit", or "followers"`}},
			Probe: &ProbeSpec{Name: "community-rankings", Method: "GET",
				URL:   probeInfo + "/api/v1/community/top-rankings/INFLUENCER",
				Check: statusAndPath("result.items", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				rankType, err := argString(args, "type")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetCommunityRankings(ctx, rankType)
			},
		},
		{
			ID: "lending_expected", Method: "GET", Path: "wts:lending/revenue/expected", Backend: "wts",
			Category: "account", Summary: "Projected share-lending (대주) income for the account — monthly/yearly USD totals plus per-stock breakdown. Works even without an active lending agreement (zeros).",
			Probe: &ProbeSpec{Name: "lending-expected", Method: "GET",
				URL: probeCert + "/api/v1/lending/revenue/account/expected",
				Check: func(status int, _ []byte) error {
					return ExpectStatus(status, 200)
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetLendingExpected(ctx)
			},
		},
		{
			ID: "lending_top_revenue", Method: "GET", Path: "wts:lending/revenue/top", Backend: "wts", Domain: "securities",
			Category: "account", Summary: "Anonymized share-lending revenue ranking in server order.",
			Params: []Param{{Name: "size", Type: "integer", Desc: "number of rows (0 = all returned by server)"}},
			Probe: &ProbeSpec{Name: "lending-top-revenue", Method: "GET",
				URL:   probeCert + "/api/v1/lending/revenue/account/top-revenue",
				Check: statusAndPath("result.items", "array")},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				if size < 0 {
					return nil, fmt.Errorf("parameter %q must be zero or greater", "size")
				}
				return d.WTS.GetTopLendingRevenue(ctx, size)
			},
		},
		{
			ID: "accumulation_plans", Method: "GET", Path: "wts:autotrade/plan/find", Backend: "wts",
			Category: "portfolio", Summary: "All stock-accumulation (주식모으기) recurring-buy plans on the account — which stocks, Active vs Paused, amount/quantity, frequency, rounds completed.",
			Probe: &ProbeSpec{Name: "accumulation-plans", Method: "GET",
				URL:   probeAPI + "/api/v2/autotrade/plan/find",
				Check: statusAndPath("result", "array")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.ListAccumulationPlans(ctx)
			},
		},
		{
			ID: "accumulation_status", Method: "GET", Path: "wts:autotrade/plan/stock", Backend: "wts",
			Category: "portfolio", Summary: "Stock-accumulation (주식모으기) plan(s) for one stock — Active vs Paused, amount/quantity, frequency.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true, Desc: "ticker (e.g. 005930, AAPL) or Toss product code"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetAccumulationPlansByStock(ctx, symbol)
			},
		},
		{
			ID: "profit_overview", Method: "POST", Path: "wts:profit/overview", Backend: "wts",
			Category: "portfolio", Summary: "Cumulative realized profit by category (trading, dividends, share-lending, maturity, deposit interest) in KRW and USD.",
			Notes: "A cumulative view distinct from account summary (current valuation).",
			Probe: &ProbeSpec{Name: "profit-overview", Method: "POST",
				URL:  probeCert + "/api/v1/profit/overview",
				Body: `{}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.totalAssetAmount", "object")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetProfitOverview(ctx)
			},
		},
		{
			ID: "portfolio_performance", Method: "GET", Path: "wts:portfolio/performance", Backend: "wts", Domain: "securities",
			Category: "portfolio", Summary: "One-month daily portfolio valuation trend for one account or all.",
			Notes:  "Returns principal, evaluated amount, return, range high/low, and a realtime point. Omit account for the all-account aggregate. WTS-only; no web UI.",
			Params: []Param{{Name: "account", Type: "string", Desc: "specific Securities account key; omit for all accounts"}},
			Probe: &ProbeSpec{Name: "asset-performance-all", Method: "GET",
				URL: probeCert + "/api/v1/asset-snapshot/all-accounts/chart/ONE_MONTH/DAY",
				Check: statusAndPaths(
					[2]string{"result.points", "array"},
					[2]string{"result.evaluatedAmountDiff", "object"},
					[2]string{"result.maxEvaluated", "object"},
					[2]string{"result.minEvaluated", "object"},
				)},
			ExtraProbes: []ProbeSpec{{Name: "asset-performance-account", Method: "GET", AccountScoped: true,
				URL: probeCert + "/api/v1/asset-snapshot/chart/ONE_MONTH/DAY",
				Check: statusAndPaths(
					[2]string{"result.points", "array"},
					[2]string{"result.evaluatedAmountDiff", "object"},
				)}},
			ProbeRefs: []string{"account-list"},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				account, err := argString(args, "account")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetAssetPerformance(ctx, account)
			},
		},
		{
			ID: "portfolio_snapshots", Method: "GET", Path: "wts:portfolio/snapshots", Backend: "wts", Domain: "securities",
			Category: "portfolio", Summary: "Cursor page of dated portfolio valuations for one account or all.",
			Notes: "Rows carry principal, evaluated amount, profit/loss, return, and completeness. Omit account for all accounts. WTS-only; no web UI.",
			Params: []Param{
				{Name: "account", Type: "string", Desc: "specific Securities account key; omit for all accounts"},
				{Name: "cursor", Type: "string", Desc: "cursor from the previous next_cursor"},
				{Name: "limit", Type: "integer", Desc: "history rows per page; 0 = 20 (the current realtime point can be additional)"},
			},
			Probe: &ProbeSpec{Name: "asset-snapshots-all", Method: "GET",
				URL:   probeCert + "/api/v1/asset-snapshot/all-accounts/page?pageSize=1",
				Check: statusAndCursorPage()},
			ExtraProbes: []ProbeSpec{{Name: "asset-snapshots-account", Method: "GET", AccountScoped: true,
				URL:   probeCert + "/api/v1/asset-snapshot/page?pageSize=1",
				Check: statusAndCursorPage()}},
			ProbeRefs: []string{"account-list"},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				account, err := argString(args, "account")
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
				return d.WTS.ListAssetSnapshots(ctx, account, cursor, limit)
			},
		},
		{
			ID: "portfolio_snapshot", Method: "GET", Path: "wts:portfolio/snapshot/{date}", Backend: "wts", Domain: "securities",
			Category: "portfolio", Summary: "Complete dated valuation by market (KR stocks, US stocks, US options, bonds) and holding. Omit account for all accounts. WTS-only; no web UI.",
			Params: []Param{
				{Name: "date", Type: "string", Required: true, Desc: "base date in YYYY-MM-DD"},
				{Name: "account", Type: "string", Desc: "specific Securities account key; omit for all accounts"},
			},
			Probe: &ProbeSpec{Name: "asset-snapshot-detail-all", Method: "GET",
				URL: probeCert + "/api/v1/asset-snapshot/all-accounts/detail-by-date?baseDate=" + todayKST,
				Check: statusAndPaths(
					[2]string{"result.baseDate", "string"},
					[2]string{"result.kr.items", "array"},
					[2]string{"result.option.items", "array"},
					[2]string{"result.us.items", "array"},
					[2]string{"result.bond.items", "array"},
				)},
			ExtraProbes: []ProbeSpec{{Name: "asset-snapshot-detail-account", Method: "GET", AccountScoped: true,
				URL: probeCert + "/api/v1/asset-snapshot/detail-by-date?baseDate=" + todayKST,
				Check: statusAndPaths(
					[2]string{"result.baseDate", "string"},
					[2]string{"result.kr.items", "array"},
					[2]string{"result.us.items", "array"},
				)}},
			ProbeRefs: []string{"account-list"},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				date, err := argString(args, "date")
				if err != nil {
					return nil, err
				}
				account, err := argString(args, "account")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetAssetSnapshot(ctx, account, date)
			},
		},
		{
			ID: "portfolio_folders", Method: "POST", Path: "wts:POST /api/v2/dashboard/asset/sections/all", Backend: "wts", Domain: "securities",
			Category: "portfolio", Summary: "Grouped Securities holdings with default and user-defined folders, fees, and after-fee returns for one account. Session-bound folder and item keys are not returned.",
			Params: []Param{{Name: "account", Type: "string", Desc: "Securities account key; primary account when omitted"}},
			Probe: &ProbeSpec{
				Name: "portfolio-folders", Method: "POST", AccountScoped: true,
				URL: probeCert + "/api/v2/dashboard/asset/sections/all", Body: `{"types":["FOLDER_OVERVIEW_V2"]}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					var env struct {
						Result struct {
							Sections []struct {
								Type string          `json:"type"`
								Data json.RawMessage `json:"data"`
							} `json:"sections"`
						} `json:"result"`
					}
					if err := json.Unmarshal(body, &env); err != nil {
						return fmt.Errorf("decode sections: %v", err)
					}
					for _, section := range env.Result.Sections {
						if section.Type != "FOLDER_OVERVIEW_V2" {
							continue
						}
						for _, expected := range [][2]string{
							{"folders", "array"},
							{"hiddenStock.count", "number"},
							{"hiddenStock.all", "bool"},
							{"hiddenStock.amount", "number"},
							{"evaluatedAmountAfterFees.krw", "number"},
							{"evaluatedAmountAfterFees.usd", "number|null"},
							{"profitLossAmountAfterFees.krw", "number"},
							{"profitLossAmountAfterFees.usd", "number|null"},
						} {
							if err := expectPathKind(section.Data, expected[0], expected[1]); err != nil {
								return err
							}
						}
						var data struct {
							Folders []json.RawMessage `json:"folders"`
						}
						if err := json.Unmarshal(section.Data, &data); err != nil {
							return fmt.Errorf("decode portfolio folders: %v", err)
						}
						for index, folder := range data.Folders {
							for _, expected := range [][2]string{
								{"folderName", "string"},
								{"folderType", "string"},
								{"evaluatedAmountAfterFees.krw", "number"},
								{"evaluatedAmountAfterFees.usd", "number|null"},
								{"profitLossAmountAfterFees.krw", "number"},
								{"profitLossAmountAfterFees.usd", "number|null"},
							} {
								if err := expectPathKind(folder, expected[0], expected[1]); err != nil {
									return fmt.Errorf("folders[%d].%w", index, err)
								}
							}
							var folderData struct {
								Name  string          `json:"folderName"`
								Type  string          `json:"folderType"`
								Items json.RawMessage `json:"items"`
							}
							if err := json.Unmarshal(folder, &folderData); err != nil {
								return fmt.Errorf("decode folders[%d]: %v", index, err)
							}
							if strings.TrimSpace(folderData.Name) == "" || strings.TrimSpace(folderData.Type) == "" {
								return fmt.Errorf("folders[%d] folderName and folderType must be non-empty", index)
							}
							var items []json.RawMessage
							if len(folderData.Items) == 0 || string(folderData.Items) == "null" || json.Unmarshal(folderData.Items, &items) != nil || items == nil {
								return fmt.Errorf("folders[%d].items must be an array", index)
							}
							for itemIndex, item := range items {
								var identity struct {
									ProductCode string `json:"stockCode"`
								}
								if err := json.Unmarshal(item, &identity); err != nil || strings.TrimSpace(identity.ProductCode) == "" {
									return fmt.Errorf("folders[%d].items[%d] missing stockCode", index, itemIndex)
								}
								for _, expected := range [][2]string{
									{"evaluatedAmountAfterFees.krw", "number"},
									{"evaluatedAmountAfterFees.usd", "number|null"},
									{"profitLossAmountAfterFees.krw", "number"},
									{"profitLossAmountAfterFees.usd", "number|null"},
								} {
									if err := expectPathKind(item, expected[0], expected[1]); err != nil {
										return fmt.Errorf("folders[%d].items[%d].%w", index, itemIndex, err)
									}
								}
							}
						}
						return nil
					}
					return fmt.Errorf("FOLDER_OVERVIEW_V2 section not found")
				},
			},
			ProbeRefs: []string{"account-list"},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				account, err := argString(args, "account")
				if err != nil {
					return nil, err
				}
				return d.WTS.ListPortfolioFolders(ctx, account)
			},
		},
		{
			ID: "account_detail", Method: "GET", Path: "wts:account/detail", Backend: "wts",
			Category: "account", Summary: "Account identity, withdrawal capacity and credit-trading status (read-only half of 계좌관리): number, name, status, dates; withdrawable cash by settlement day (D+0/1/2) with caps and usage; 미수거래 per market. Full account number and holder name are returned — do not echo them into shared output.",
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetAccountDetail(ctx)
			},
		},
		{
			ID: "market_issues", Method: "GET", Path: "wts:lens/issues", Backend: "wts",
			Category: "market",
			Summary:  "Ranked market topics with rank movement, article counts and articles.",
			Notes:    "Rank movement is UP/DOWN. Unlike market_news headlines or news_briefing AI groups, this returns topic rankings. No parameters.",
			Probe: &ProbeSpec{Name: "market-issues", Method: "GET",
				URL: probeInfo + "/api/v1/lens/issues",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.issues", "array")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetMarketIssues(ctx)
			},
		},
		{
			ID: "auto_trades", Method: "GET", Path: "wts:trading/auto-trading/histories", Backend: "wts",
			Category: "order",
			Summary:  "Automated-trading rules armed on the account (STOP_LOSS, PROFIT_RATE, OCO, OTO) with trigger/order prices. Read-only — arm/cancel in the app. status is the enum name, status_code the raw code.",
			Probe: &ProbeSpec{Name: "auto-trades", Method: "GET",
				URL: probeInfo + "/api/v3/trading/auto-trading/histories",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.body", "array")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.ListAutoTrades(ctx)
			},
		},
		{
			// 공식 API 에 이미 market_calendar 가 있다(국가별 거래일 캘린더,
			// read_operations.go). 이쪽은 지표·실적·휴장 **이벤트** 캘린더라
			// 다른 기능이므로 id 를 나눈다.
			ID: "market_events", Method: "POST", Path: "wts:calendar/monthly/{month}", Backend: "wts",
			Category: "market",
			Summary:  "One month of market events: economic releases, KR/US earnings, holidays.",
			Notes:    "Economic releases carry forecast, actual, prior; earnings carry symbol and call time. month is YYYY-MM (default: current). Weekly AI summary only for the present month.",
			Params: []Param{
				{Name: "month", Type: "string", Desc: "YYYY-MM; empty = current month"},
			},
			// Probe asserts the events array: an empty month is possible, but
			// the key vanishing means the shape changed.
			Probe: &ProbeSpec{Name: "market-calendar", Method: "POST",
				URL:  probeInfo + "/api/v4/calendar/monthly/" + time.Now().In(tossclient.KoreaLocation).Format("2006-01"),
				Body: `{}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.events", "array")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				month, err := argString(args, "month")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetMarketCalendar(ctx, month)
			},
		},
		{
			ID: "market_key_events", Method: "GET", Path: "wts:calendar/ai-summary/key-events", Backend: "wts",
			Category: "market",
			Summary:  "Current curated earnings and economic releases, including estimates and actual/forecast/historical values.",
			Probe: &ProbeSpec{Name: "market-key-events", Method: "GET",
				URL: probeCert + "/api/v1/calendar/ai-summary/key-events",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					if err := ExpectPath(body, "result.earnings", "array"); err != nil {
						return err
					}
					return ExpectPath(body, "result.eci.indicators", "array")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetMarketKeyEvents(ctx)
			},
		},
		{
			ID: "market_anomalies", Method: "GET", Path: "wts:dashboard/wts/overview/indicator#badged", Backend: "wts",
			Category: "market", Summary: "Indices Toss flagged as moving unusually, each with its AI signal title, keyword and z-score (how far the move sits from that index's own recent distribution).",
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				return d.WTS.GetIndexAnomalies(ctx)
			},
		},
		{
			ID: "quote_charts", Method: "POST", Path: "wts:dashboard/common/stocks/mini-chart", Backend: "wts",
			Category: "quote", Summary: "Batch intraday candles, server-selected range/step (observed 1d/10m). Use quote_chart to select an interval. Found rows keep requested order; omitted symbols appear in missing.",
			Params: []Param{
				{Name: "symbols", Type: "string[]", Required: true, Desc: "symbols or names, e.g. [\"005930\", \"AAPL\"]"},
			},
			Probe: &ProbeSpec{Name: "quote-charts", Method: "POST",
				URL:  probeCert + "/api/v1/dashboard/common/stocks/mini-chart",
				Body: `{"codes":["A005930"]}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.miniCharts", "array")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbols, err := argStringSlice(args, "symbols")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockCharts(ctx, symbols)
			},
		},
		{
			ID: "quote_reasons", Method: "POST", Path: "wts:dashboard/wts/overview/ai-signals", Backend: "wts",
			Category: "quote", Summary: "Batch one-line AI explanations (web uses up to 100 symbols). Full single-stock card: quote_reasoning. Found rows keep requested order; omitted symbols appear in missing.",
			Params: []Param{
				{Name: "symbols", Type: "string[]", Required: true, Desc: "symbols or names, e.g. [\"005930\", \"AAPL\"]"},
			},
			Probe: &ProbeSpec{Name: "quote-reasons", Method: "POST",
				URL:  probeInfo + "/api/v1/dashboard/wts/overview/ai-signals",
				Body: `{"productCodes":["A005930"]}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.signals", "array")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbols, err := argStringSlice(args, "symbols")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockReasons(ctx, symbols)
			},
		},
		{
			ID: "market_halt", Method: "GET", Path: "wts:dashboard/wts/overview/indicator", Backend: "wts",
			Category: "market", Summary: "Whether a circuit breaker (서킷브레이커) or sidecar (사이드카) is firing on KOSPI/KOSDAQ now.",
			Notes: "Returns all four switches with an activated flag, so a normal market is distinguishable from a failed call.",
			Probe: &ProbeSpec{Name: "market-halt", Method: "GET",
				URL: probeCert + "/api/v4/dashboard/wts/overview/indicator",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.marketEvents", "array")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				return d.WTS.GetMarketHalt(ctx)
			},
		},
		{
			ID: "market_news", Method: "POST", Path: "wts:dashboard/wts/news", Backend: "wts",
			Category: "market", Summary: "Market news and related-stock moves. Scopes: all (no stock linkage), watchlist, holdings, soaring, recommended, latest. Maximum 50 items; no pagination or keyword search.",
			ProbeRefs: []string{"holdings-news"},
			Params: []Param{
				{Name: "scope", Type: "string", Desc: "all (default) | recommended | watchlist | holdings | latest | soaring; a raw server enum also works"},
				{Name: "limit", Type: "integer", Desc: "max items, server caps at 50; 0 = server default"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				alias, err := argString(args, "scope")
				if err != nil {
					return nil, err
				}
				scope, err := tossclient.NewsScope(alias)
				if err != nil {
					return nil, err
				}
				limit, err := argInt(args, "limit")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetMarketNews(ctx, scope, limit)
			},
		},
		{
			ID: "profit_period", Method: "POST", Path: "wts:profit/type/overview", Backend: "wts",
			Category: "portfolio", Summary: "Realized profit for ONE category over a date range, in KRW and USD. profit_overview has every category, all-time.",
			Notes: "Returns the earned amount, return rate, and purchase basis. Omit from/to for the whole history.",
			Params: []Param{
				{Name: "type", Type: "string", Desc: "category: sales | dividend | lending | account-interest (default sales)"},
				{Name: "from", Type: "string", Desc: "start date YYYY-MM-DD; omit for all time (must be paired with to)"},
				{Name: "to", Type: "string", Desc: "end date YYYY-MM-DD, not in the future; omit for all time"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				profitType, err := argString(args, "type")
				if err != nil {
					return nil, err
				}
				if profitType == "" {
					profitType = "sales"
				}
				if !slices.Contains(tossclient.ProfitTypes, profitType) {
					return nil, fmt.Errorf("type must be one of %s", strings.Join(tossclient.ProfitTypes, ", "))
				}
				from, to, err := profitRangeArgs(args)
				if err != nil {
					return nil, err
				}
				return d.WTS.GetPeriodProfit(ctx, profitType, from, to)
			},
		},
		{
			ID: "profit_daily", Method: "POST", Path: "wts:profit/wts/daily/market", Backend: "wts",
			Category: "portfolio", Summary: "Per-stock realized profit day by day, all pages combined.",
			Notes: "Rows carry symbol, quantity, P/L, return rate, and sell/buy amounts. currency selects the RATE BASIS (KRW folds in FX, USD does not), not a filter.",
			Params: []Param{
				{Name: "from", Type: "string", Desc: "start date YYYY-MM-DD; omit for all time (must be paired with to)"},
				{Name: "to", Type: "string", Desc: "end date YYYY-MM-DD, not in the future; omit for all time"},
				{Name: "currency", Type: "string", Desc: "rate basis: KRW (default) | USD — not a filter"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				currency, err := argString(args, "currency")
				if err != nil {
					return nil, err
				}
				if currency != "" {
					currency = strings.ToUpper(currency)
					if !slices.Contains(tossclient.ProfitCurrencies, currency) {
						return nil, fmt.Errorf("currency must be one of %s", strings.Join(tossclient.ProfitCurrencies, ", "))
					}
				}
				from, to, err := profitRangeArgs(args)
				if err != nil {
					return nil, err
				}
				return d.WTS.GetDailyProfit(ctx, from, to, currency)
			},
		},
		{
			ID: "tax_overseas", Method: "GET", Path: "wts:tax/transfer-income/overseas", Backend: "wts",
			Category: "portfolio", Summary: "Overseas-stock transfer income (해외주식 양도소득) for a tax year — tax summary (rate, deduction, tax due) plus per-stock profit/loss. For capital-gains tax filing (KRW).",
			Params: []Param{{Name: "year", Type: "integer", Desc: "tax year (0 = current)"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				year, err := argInt(args, "year")
				if err != nil {
					return nil, err
				}
				if year == 0 {
					year = time.Now().In(tossclient.KoreaLocation).Year()
				}
				return d.WTS.GetOverseasTransferIncome(ctx, year)
			},
		},
		{
			ID: "dividends", Method: "GET", Path: "wts:portfolio/dividends", Backend: "wts",
			Category: "portfolio", Summary: "Annual dividend history (received/scheduled, by region, monthly).",
			Params: []Param{
				{Name: "year", Type: "integer", Desc: "year (0 = current)"},
				{Name: "by_payment_date", Type: "boolean", Desc: "use payment date (incl. tax/fees) instead of ex-date"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				year, err := argInt(args, "year")
				if err != nil {
					return nil, err
				}
				byPay, err := argBool(args, "by_payment_date")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetDividends(ctx, year, byPay)
			},
		},
		{
			ID: "community_boards", Method: "GET", Path: "wts:community/boards", Backend: "wts",
			Category: "market", Summary: "Toss community lounges ranked by follower count, with comment counts and whether this account has joined. Server order is the ranking.",
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetPopularBoards(ctx)
			},
		},
		{
			ID: "quote_crypto", Method: "GET", Path: "wts:quote/crypto", Backend: "wts",
			Category: "market", Summary: "KRW crypto prices (BTC/ETH/SOL/XRP): OHLC, 52-week range, premium over the global market.",
			Notes:  "The premium is the gap against the global market at the current USD/KRW rate. Prices are a volume-weighted average across aggregated exchanges, not one venue.",
			Params: []Param{{Name: "symbols", Type: "string", Required: true, Desc: `comma-separated, e.g. "BTC,ETH" (full codes like VWAP.KRW-BTC also work)`}},
			Probe: &ProbeSpec{Name: "quote-crypto", Method: "GET",
				URL: probeInfo + "/api/v1/crypto-prices?productCodes=VWAP.KRW-BTC",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.0.close", "number")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbols, err := argString(args, "symbols")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetCryptoPrices(ctx, strings.Split(symbols, ","))
			},
		},
		{
			ID: "quote_reasoning", Method: "GET", Path: "wts:quote/reasoning", Backend: "wts",
			Category: "market", Summary: "Toss's AI explanation of why a stock moved today, plus the stocks it cites as connected. Narrative, unlike quote_signals which is short signal cards.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true, Desc: "ticker (e.g. 005930, AAPL) or Toss product code"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockReasoning(ctx, symbol)
			},
		},
		{
			ID: "quote_signals", Method: "GET", Path: "wts:quote/signals", Backend: "wts",
			// Summary must not name other operation ids: list_operations matches on
			// summary text too, so a cross-reference makes this entry surface on a
			// search for that other id.
			Category: "market", Summary: "Per-stock signal cards (호재/악재 labels with a one-line reason), for one symbol. The market-wide personalized signal feed is a separate operation.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true, Desc: "ticker (e.g. 005930, AAPL) or Toss product code"}},
			Probe: &ProbeSpec{Name: "quote-stock-signals", Method: "GET",
				URL: probeInfo + "/api/v1/dashboard/wts/overview/signals?codes=A005930",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.stockCode", "string")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockSignals(ctx, symbol)
			},
		},
		{
			ID: "account_receivable", Method: "GET", Path: "wts:account/receivable", Backend: "wts",
			Category: "account", Summary: "Receivable (미수금) and forced-liquidation warning for one currency: amount owed, deadline, liquidation time.",
			Notes:  "Also returns any trading-suspension window. All timestamps are null on a healthy account.",
			Params: []Param{{Name: "currency", Type: "string", Desc: `"KRW" (default) or "USD"`}},
			Probe: &ProbeSpec{Name: "account-receivable", Method: "GET",
				URL: probeCert + "/api/v1/margin/cert/notice/receivable?currency=KRW",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.depositNoticeType", "string")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				currency, _ := args["currency"].(string)
				return d.WTS.GetMarginNotice(ctx, currency)
			},
		},
		{
			ID: "search_stocks", Method: "GET", Path: "wts:search", Backend: "wts",
			Category: "market", Summary: "Unified search over Toss's catalog by name or ticker, returning product codes usable by every other operation.",
			Params: []Param{{Name: "query", Type: "string", Required: true, Desc: "name or ticker, e.g. 삼성 or AAPL"}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				query, err := argString(args, "query")
				if err != nil {
					return nil, err
				}
				return d.WTS.Search(ctx, query)
			},
		},
		{
			ID: "screener_filter_ranges", Method: "GET", Path: "wts:market/filters", Backend: "wts",
			Category: "market", Summary: "Min/max span and base date for screener filters so thresholds come from the live universe. Filter ids from screener_presets.",
			Params: []Param{
				{Name: "filter_ids", Type: "string", Required: true, Desc: `comma-separated filter ids, e.g. "PER,PBR"`},
				{Name: "nation", Type: "string", Desc: `"kr" (default) or "us"`},
			},
			Probe: &ProbeSpec{Name: "screener-filter-range", Method: "POST",
				URL: probeCert + "/api/v1/screener/filters/range", Body: `{"filter":{"id":"PER"},"nation":"kr"}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.max", "number")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				ids, err := argString(args, "filter_ids")
				if err != nil {
					return nil, err
				}
				nation, _ := args["nation"].(string)
				return d.WTS.GetScreenerFilterRanges(ctx, strings.Split(ids, ","), nation)
			},
		},
		{
			ID: "quote_option_expiries", Method: "GET", Path: "wts:quote/options", Backend: "wts",
			Category: "market", Summary: "Listed expiration dates for a US underlying's options, with each one's liquidation time. Pick one and pass it to quote_option_chain.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true, Desc: "US ticker (e.g. AAPL) or Toss product code"}},
			Probe: &ProbeSpec{Name: "option-expiries", Method: "GET",
				URL: probeInfo + "/api/v1/option-maturity-date/get-all?underlyingGuid=US19801212001",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.items.0.maturityDate", "string")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetOptionExpiries(ctx, symbol)
			},
		},
		{
			ID: "quote_option_chain", Method: "GET", Path: "wts:quote/options/chain", Backend: "wts",
			Category: "market", Summary: "Call/put option chain for one expiration: every strike with the contract identifiers and open interest on each side. Carries no prices. Get valid expiry values from quote_option_expiries.",
			Params: []Param{
				{Name: "symbol", Type: "string", Required: true, Desc: "US ticker (e.g. AAPL) or Toss product code"},
				{Name: "expiry", Type: "string", Required: true, Desc: "expiration date, YYYY-MM-DD"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				symbol, err := argString(args, "symbol")
				if err != nil {
					return nil, err
				}
				expiry, err := argString(args, "expiry")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetOptionChain(ctx, symbol, expiry)
			},
		},
		{
			ID: "market_trading_hours", Method: "GET", Path: "wts:market/hours", Backend: "wts",
			Category: "market", Summary: "KR and US equity session times, today and next. For holidays use market_calendar.",
			Probe: &ProbeSpec{Name: "market-trading-hours", Method: "GET",
				URL:   probeAPI + "/api/v2/system/trading-hours/integrated",
				Check: statusAndPath("result.kr", "object")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetTradingHours(ctx)
			},
		},
		{
			ID: "market_option_hours", Method: "GET", Path: "wts:market/option-hours", Backend: "wts",
			Category: "market", Summary: "US options session windows for the previous, current, and next business day. Equity hours are market_trading_hours; the two can diverge around holidays.",
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetOptionTradingHours(ctx)
			},
		},
		{
			ID: "order_funding", Method: "GET", Path: "wts:order/funding", Backend: "wts",
			Category: "order", Summary: "Whether buying is possible right now and, when blocked, the deposit or exchange amount still required. Reports the gap, unlike account_summary which reports what is already orderable.",
			Probe: &ProbeSpec{Name: "order-funding", Method: "GET",
				URL: probeInfo + "/api/v2/trading/order/buy-control/required-deposit-amount",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.requiredDepositAmount", "number")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetOrderFunding(ctx)
			},
		},
		{
			ID: "tax_ria", Method: "GET", Path: "wts:tax/ria", Backend: "wts",
			Category: "account", Summary: "RIA (해외주식 양도세 절세 계좌) report: estimated capital-gains tax before/after the deduction, remaining saving.",
			Notes: "Also has quarterly components and the sell limit. Complements tax_overseas. Mobile-app-only.",
			Probe: &ProbeSpec{Name: "ria-report", Method: "GET",
				URL: probeCert + "/api/v1/ria-calculator/report",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					if err := ExpectPath(body, "result.transferIncomeTax.estimatedTaxSaving", "number"); err != nil {
						return err
					}
					return ExpectPath(body, "result.transferIncomeTaxDetail.riaDeduction", "object")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetRIAReport(ctx)
			},
		},
		{
			ID: "account_interest", Method: "GET", Path: "wts:account/interest", Backend: "wts",
			Category: "account", Summary: "Deposit-interest (예탁금 이용료) payments for a year: date, pre-tax, tax, net, accrual period, estimate flag. profit_period type=account-interest is the period total.",
			Params: []Param{
				{Name: "year", Type: "integer", Desc: "Year to report (default: current year)"},
			},
			Probe: &ProbeSpec{Name: "account-interest-years", Method: "GET",
				URL: probeCert + "/api/v1/interest/accounts/annual/history/years",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result", "array")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				// year 는 선택 — 없으면 클라이언트가 올해로 채운다.
				year := 0
				if _, ok := args["year"]; ok {
					v, err := argInt(args, "year")
					if err != nil {
						return nil, err
					}
					year = v
				}
				return d.WTS.GetAccountInterest(ctx, year)
			},
		},
		{
			ID: "account_access_status", Method: "GET", Path: "wts:account/access-status", Backend: "wts", Domain: "securities",
			Category: "account",
			Summary:  "User-global last Toss Securities login context plus account-specific margin-freeze and accident-account signals. Read-only; does not unlock or modify the account.",
			Params:   []Param{{Name: "account", Type: "string", Desc: "Securities account key; omit for the primary account"}},
			Probe: &ProbeSpec{Name: "account-last-login", Method: "GET",
				URL: probeAPI + "/api/v1/user/last-login-info",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					for _, item := range [][2]string{{"channel", "string"}, {"osName", "string"}, {"agentName", "string"}, {"timestamp", "string"}} {
						if err := ExpectPath(body, "result."+item[0], item[1]); err != nil {
							return err
						}
					}
					return nil
				}},
			ExtraProbes: []ProbeSpec{
				{Name: "account-margin-frozen", Method: "GET", URL: probeCert + "/api/v1/margin/cert/frozen-account", AccountScoped: true,
					Check: statusAndPath("result.isFrozen", "bool")},
				{Name: "account-accident-count", Method: "GET", URL: probeAPI + "/api/v2/account/unlock/accident-account/count", AccountScoped: true,
					Check: statusAndPath("result", "number")},
			},
			ProbeRefs: []string{"account-list"},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				account, err := argString(args, "account")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetAccountAccessStatus(ctx, account)
			},
		},
		{
			ID: "account_commission", Method: "GET", Path: "wts:account/commission", Backend: "wts",
			Category: "account", Summary: "Commission schedule this account is charged, per market (KR equities, US equities, US options). Per-symbol rates: commissions.",
			Probe: &ProbeSpec{Name: "account-commission-info", Method: "GET",
				URL: probeAPI + "/api/v2/trading/commission-info",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					// v2 is what makes the US-options tier non-null; if this
					// path starts behaving like v1 the tier check catches it.
					if err := ExpectPath(body, "result.commissionInfoKr.commissionRate", "number"); err != nil {
						return err
					}
					return ExpectPath(body, "result.commissionInfoUsOpt", "object")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetCommissionSchedule(ctx)
			},
		},
		{
			ID: "prime_status", Method: "GET", Path: "wts:account/prime", Backend: "wts",
			Category: "account", Summary: "Toss Prime subscription status and this month's fee/interest benefits.",
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetPrimeStatus(ctx)
			},
		},
		{
			ID: "account_summary", Method: "GET", Path: "wts:account/summary", Backend: "wts",
			Category: "account", Summary: "Account summary (balance, holdings valuation, P&L).",
			Probe: &ProbeSpec{Name: "account-summary-overview", Method: "GET",
				URL: probeCert + "/api/v3/my-assets/summaries/markets/all/overview",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					if err := ExpectPath(body, "result.overviewByMarket", "object"); err != nil {
						return err
					}
					return ExpectPath(body, "result.totalAssetAmount", "number")
				}},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetAccountSummary(ctx)
			},
		},
		{
			ID: "account_overview", Method: "POST", Path: "wts:account/overview", Backend: "wts",
			Category: "account", Summary: "All-account asset rollup, including minor accounts and pending-order counts. Account numbers are masked unless full=true.",
			Params: []Param{{Name: "full", Type: "boolean", Desc: "reveal complete account numbers; false/omitted masks them"}},
			Probe: &ProbeSpec{Name: "account-all-overview", Method: "POST",
				URL:  probeInfo + "/api/v1/dashboard/all-accounts",
				Body: `{"sections":["SUMMARY_WITH_MINOR"]}`,
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					if err := ExpectPath(body, "result.0.data.accountOverviews", "array"); err != nil {
						return err
					}
					if err := ExpectPath(body, "result.0.data.minorAccountOverviews", "array"); err != nil {
						return err
					}
					return ExpectPath(body, "result.0.data.totalAssetAmount", "number")
				}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				full, err := argBool(args, "full")
				if err != nil {
					return nil, err
				}
				value, err := d.WTS.GetAccountOverview(ctx)
				if err != nil || full {
					return value, err
				}
				return privacy.RedactAccountOverview(value), nil
			},
		},
		{
			ID: "trading_settings", Method: "GET", Path: "wts:account/trading-settings", Backend: "wts", Domain: "securities",
			Category:  "settings",
			Summary:   "Read-only trading preferences: simple trade, KRX/NXT venue, ATS notifications, option real-time ticks.",
			Notes:     "Simple trade is account-specific; the KRX/NXT execution venue, ATS notifications, and option real-time tick subscription are user-wide. WTS-only; not general Toss Banking.",
			Params:    []Param{{Name: "account", Type: "string", Desc: "Securities account key; primary account when omitted"}},
			ProbeRefs: []string{"account-list"},
			Probe: &ProbeSpec{Name: "trading-exchange-choice", Method: "GET",
				URL:   probeCert + "/api/v2/trading/settings/investor-exchange-choice-type",
				Check: statusAndPath("result", "string")},
			ExtraProbes: []ProbeSpec{
				{Name: "trading-simple-trade", Method: "GET", AccountScoped: true,
					URL:   probeCert + "/api/v1/trading/settings/simple-trade",
					Check: statusAndPath("result", "bool")},
				{Name: "trading-ats-notification", Method: "GET",
					URL:   probeCert + "/api/v1/users/settings/me/ats-notification",
					Check: statusAndPath("result", "bool")},
				{Name: "option-real-time-tick", Method: "GET",
					URL: probeCert + "/api/v1/member-subscriptions/get-option-real-time-tick",
					Check: statusAndPaths(
						[2]string{"result.requested", "bool"},
						[2]string{"result.serviced", "bool"},
						[2]string{"result.shouldCharged", "bool"},
					)},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				account, err := argString(args, "account")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetTradingSettings(ctx, account)
			},
		},
		{
			ID: "securities_transfer_accounts", Method: "GET", Path: "wts:account/transfer-accounts", Backend: "wts", Domain: "securities",
			Category: "account",
			Summary:  "Own and recent destination accounts from the Securities stock-transfer flow. Read-only; account numbers are masked unless full=true. WTS-only; not general Toss Banking.",
			Params: []Param{
				{Name: "account", Type: "string", Desc: "Securities account key; primary account when omitted"},
				{Name: "full", Type: "boolean", Desc: "reveal complete account numbers; false/omitted masks them"},
			},
			ProbeRefs: []string{"account-list"},
			Probe: &ProbeSpec{Name: "securities-transfer-my-accounts", Method: "GET", AccountScoped: true,
				URL: probeCert + "/api/v1/securities-transfer/my-accounts",
				Check: statusAndOptionalArrayItemPaths(
					[2]string{"bankCode", "string"},
					[2]string{"accountNo", "string"},
					[2]string{"accountId", "string"},
				)},
			ExtraProbes: []ProbeSpec{
				{Name: "securities-transfer-recent-accounts", Method: "GET", AccountScoped: true,
					URL: probeCert + "/api/v1/securities-transfer/recent-accounts",
					Check: statusAndOptionalArrayItemPaths(
						[2]string{"bankCode", "string"},
						[2]string{"accountNo", "string"},
					)},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				account, err := argString(args, "account")
				if err != nil {
					return nil, err
				}
				full, err := argBool(args, "full")
				if err != nil {
					return nil, err
				}
				value, err := d.WTS.GetSecuritiesTransferAccounts(ctx, account)
				if err != nil || full {
					return value, err
				}
				return privacy.RedactSecuritiesTransferAccounts(value), nil
			},
		},
		{
			ID: "accumulation_funding_status", Aliases: []string{"banking_status"}, Method: "GET", Path: "wts:autotrade/open-banking/info/find", Backend: "wts", Domain: "securities",
			Category: "accumulate",
			Summary:  "Funding account for stock accumulation and its auto-order registration (not Toss Banking). Holder/account masked unless full=true.",
			Params:   []Param{{Name: "full", Type: "boolean", Desc: "reveal the account holder and complete account number; false/omitted masks them"}},
			Probe: &ProbeSpec{Name: "open-banking-status", Method: "GET",
				URL: probeAPI + "/api/v1/autotrade/open-banking/info/find",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					return ExpectPath(body, "result.savingCount", "number")
				}},
			ExtraProbes: []ProbeSpec{
				{Name: "open-banking-creatable", Method: "GET",
					URL:   probeAPI + "/api/v1/autotrade/open-banking/creatable",
					Check: statusAndPath("result", "bool")},
				{Name: "open-banking-registration", Method: "GET",
					URL:   probeAPI + "/api/v1/autotrade/open-banking/need-registration",
					Check: statusAndPath("result", "bool")},
				{Name: "auto-trading-open-banking", Method: "GET",
					URL: probeCert + "/api/v1/trading/open-banking/auto-trading",
					Check: func(status int, body []byte) error {
						if err := ExpectStatus(status, 200); err != nil {
							return err
						}
						if err := ExpectPath(body, "result.connectedAccountBankCode", "string"); err != nil {
							return err
						}
						return ExpectPath(body, "result.isRegistered", "bool")
					}},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				full, err := argBool(args, "full")
				if err != nil {
					return nil, err
				}
				value, err := d.WTS.GetOpenBankingStatus(ctx)
				if err != nil || full {
					return value, err
				}
				return privacy.RedactOpenBankingStatus(value), nil
			},
		},
		{
			ID: "notification_settings", Method: "GET", Path: "wts:user-alimies", Backend: "wts", Domain: "securities",
			Category:  "settings",
			Summary:   "Every WTS notification preference and its enabled state, including upstream untyped rows. Read-only; internal user ids are omitted.",
			ProbeRefs: []string{"notification-settings"},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetNotificationSettings(ctx)
			},
		},
		{
			ID: "notification_status", Method: "GET", Path: "wts:notifications/status", Backend: "wts", Domain: "securities",
			Category: "settings",
			Summary:  "Inbox and selected AI/FOMC notification states summarized from the generic settings list, plus reasoning agreement and a deprecated global news-count field. Read-only.",
			Probe: &ProbeSpec{Name: "notification-inbox-unread", Method: "GET",
				URL:   probeCert + "/api/v1/inbox-alimies/has-unread",
				Check: statusAndPath("result.unread", "bool")},
			ExtraProbes: []ProbeSpec{
				{Name: "notification-reasoning-agreement", Method: "GET",
					URL:   probeCert + "/api/v1/reasoning/agreement",
					Check: statusAndPath("result", "bool")},
				{Name: "notification-reasoning-news-count", Method: "GET",
					URL:   probeCert + "/api/v1/reasoning-news/count",
					Check: statusAndPath("result", "number")},
			},
			ProbeRefs: []string{"notification-settings"},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetNotificationStatus(ctx)
			},
		},
		{
			ID: "completed_orders", Method: "GET", Path: "wts:trading/my-orders/completed", Backend: "wts",
			Category: "order", Summary: "Completed orders, including canceled orders, with average execution price and executed quantity. Defaults to the current month; all_dates reads unified history without a date filter.",
			Params: []Param{
				{Name: "market", Type: "string", Desc: `"kr", "us", or "all" (default all)`},
				{Name: "from", Type: "string", Desc: "start date YYYY-MM-DD (default: current month start)"},
				{Name: "to", Type: "string", Desc: "end date YYYY-MM-DD (default: today)"},
				{Name: "all_dates", Type: "boolean", Desc: "read across all dates; incompatible with from/to (default false)"},
				{Name: "size", Type: "integer", Desc: "page size (default 50)"},
				{Name: "page", Type: "integer", Desc: "page number, 1-based (default 1); all_dates: size/page 1–100, preceding pages read for cursors. A notice outside the JSON result says when more pages exist"},
			},
			Probe: &ProbeSpec{
				Name: "completed-orders-all-dates", Method: "GET", AccountScoped: true,
				URL: probeCert + "/api/v3/trading/my-orders/completed?executedOnly=false&size=1&number=1",
				Check: func(status int, body []byte) error {
					if err := ExpectStatus(status, 200); err != nil {
						return err
					}
					for path, kind := range map[string]string{"result.body": "array", "result.lastPage": "bool", "result.pagingParam": "object"} {
						if err := ExpectPath(body, path, kind); err != nil {
							return err
						}
					}
					return nil
				},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				market, err := argString(args, "market")
				if err != nil {
					return nil, err
				}
				if market == "" {
					market = "all"
				}
				fromStr, err := argString(args, "from")
				if err != nil {
					return nil, err
				}
				toStr, err := argString(args, "to")
				if err != nil {
					return nil, err
				}
				allDates, err := argBool(args, "all_dates")
				if err != nil {
					return nil, err
				}
				if allDates && (fromStr != "" || toStr != "") {
					return nil, fmt.Errorf("all_dates cannot be combined with from or to")
				}
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				if _, set := args["size"]; allDates && set && size <= 0 {
					return nil, fmt.Errorf("all_dates requires a positive size")
				}
				if size <= 0 {
					size = 50
				}
				page, err := argInt(args, "page")
				if err != nil {
					return nil, err
				}
				if _, set := args["page"]; allDates && set && page <= 0 {
					return nil, fmt.Errorf("all_dates requires a positive page")
				}
				if page <= 0 {
					page = 1
				}
				if allDates {
					list, err := d.WTS.ListCompletedOrdersAllDates(ctx, market, size, page)
					return completedOrdersResult(list, page, err)
				}
				now := time.Now().In(tossclient.KoreaLocation)
				from, to := now, now
				if fromStr != "" {
					if from, err = time.ParseInLocation("2006-01-02", fromStr, now.Location()); err != nil {
						return nil, fmt.Errorf("invalid `from` date (want YYYY-MM-DD): %v", err)
					}
				} else {
					from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
				}
				if toStr != "" {
					if to, err = time.ParseInLocation("2006-01-02", toStr, now.Location()); err != nil {
						return nil, fmt.Errorf("invalid `to` date (want YYYY-MM-DD): %v", err)
					}
				}
				list, err := d.WTS.ListCompletedOrdersRange(ctx, market, from, to, size, page)
				return completedOrdersResult(list, page, err)
			},
		},
		{
			ID: "transactions_overview", Method: "GET", Path: "wts:transactions/overview", Backend: "wts",
			Category: "account", Summary: "Transaction history overview (deposits/withdrawals/trades summary).",
			Params: []Param{{Name: "market", Type: "string", Required: true, Desc: `"kr" or "us"`}},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				market, err := argString(args, "market")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetTransactionsOverview(ctx, market)
			},
		},
		{
			ID: "positions", Method: "GET", Path: "wts:portfolio/positions", Backend: "wts",
			Category: "account", Summary: "Current holdings with valuation and unrealized P&L (works without an official key).",
			// #29 재발 방지: 빈 `{}` body 는 빈 sections 를 돌려준다 — 진짜 sections
			// 배열에 SORTED_OVERVIEW 항목과 products[] 가 있어야 정상.
			ProbeRefs: []string{"portfolio-positions"},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.ListPositions(ctx)
			},
		},
		{
			ID: "pending_orders", Method: "GET", Path: "wts:trading/orders/pending", Backend: "wts",
			Category: "order", Summary: "Open (unfilled) pending orders (works without an official key).",
			ProbeRefs: []string{"pending-orders"},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.ListPendingOrders(ctx)
			},
		},
		{
			ID: "transactions", Method: "GET", Path: "wts:transactions/list", Backend: "wts",
			Category: "account", Summary: "Detailed transaction list (deposits/withdrawals/trades) aggregated across pages over a date range.",
			ProbeRefs: []string{"transactions-kr", "transactions-us"},
			Params: []Param{
				{Name: "market", Type: "string", Desc: `"kr", "us", or "all" (default all: KR rows, then US rows)`},
				{Name: "from", Type: "string", Desc: "start date YYYY-MM-DD (default: 30 days before to); a range is at most 200 days"},
				{Name: "to", Type: "string", Desc: "end date YYYY-MM-DD (default: today in Korea)"},
				{Name: "filter", Type: "string", Desc: "transaction type filter (optional)"},
				{Name: "size", Type: "integer", Desc: "page size (default 50)"},
				{Name: "page_limit", Type: "integer", Desc: "max pages to aggregate per market (default 20). A notice outside the JSON result says when transactions may be missing or a market could not be read"},
			},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				market, err := argString(args, "market")
				if err != nil {
					return nil, err
				}
				markets := []string{market}
				if m := strings.ToLower(strings.TrimSpace(market)); m == "" || m == "all" {
					markets = []string{"kr", "us"}
				}
				filter, err := argString(args, "filter")
				if err != nil {
					return nil, err
				}
				size, err := argInt(args, "size")
				if err != nil {
					return nil, err
				}
				if size <= 0 {
					size = 50
				}
				pageLimit, err := argInt(args, "page_limit")
				if err != nil {
					return nil, err
				}
				if pageLimit <= 0 {
					pageLimit = 20
				}
				to := time.Now().In(tossclient.KoreaLocation)
				toStr, err := argString(args, "to")
				if err != nil {
					return nil, err
				}
				if toStr != "" {
					if to, err = time.ParseInLocation("2006-01-02", toStr, tossclient.KoreaLocation); err != nil {
						return nil, fmt.Errorf("invalid `to` date (want YYYY-MM-DD): %v", err)
					}
				}
				from := to.AddDate(0, 0, -30)
				fromStr, err := argString(args, "from")
				if err != nil {
					return nil, err
				}
				if fromStr != "" {
					if from, err = time.ParseInLocation("2006-01-02", fromStr, tossclient.KoreaLocation); err != nil {
						return nil, fmt.Errorf("invalid `from` date (want YYYY-MM-DD): %v", err)
					}
				}
				return transactionsResult(ctx, markets, func(market string) (domain.TransactionList, error) {
					return d.WTS.ListAllTransactions(ctx, market, from, to, filter, size, pageLimit)
				})
			},
		},
		{
			ID: "watchlist", Method: "GET", Path: "wts:watchlist", Backend: "wts",
			Category: "watchlist", Summary: "Watchlist items. Pass group_id for one folder (see watchlist_groups); with no arguments it returns every folder's items, flat.",
			Params: []Param{
				{Name: "group_id", Type: "integer", Desc: "folder id (see watchlist_groups); omit to get all folders"},
				{Name: "all", Type: "boolean", Desc: "force the flat all-folders list (the default when group_id is omitted)"},
			},
			Probe: &ProbeSpec{Name: "watchlist", Method: "GET",
				URL:   probeCert + "/api/v1/new-watchlists?includePrice=true&lazyLoad=false",
				Check: statusAndWatchlistFolders(false)},
			ProbeRefs: []string{"watchlist-group"},
			handler: func(ctx context.Context, d *Deps, args map[string]any) (any, error) {
				allFlag, err := argBool(args, "all")
				if err != nil {
					return nil, err
				}
				if allFlag {
					return d.WTS.ListAllWatchlistItems(ctx)
				}
				groupID, err := argInt(args, "group_id")
				if err != nil {
					return nil, fmt.Errorf("group_id: %w", err)
				}
				if groupID == 0 {
					// 인자 없이 부르는 것이 이 오퍼레이션의 원래 동작이었다. 폴더를
					// 요구하면 에이전트가 watchlist_groups 를 먼저 부르도록 강제되고,
					// 기존 호출은 전부 깨진다.
					return d.WTS.ListAllWatchlistItems(ctx)
				}
				return d.WTS.GetWatchlistGroupItems(ctx, int64(groupID))
			},
		},
		{
			ID: "watchlist_groups", Method: "GET", Path: "wts:watchlist/groups", Backend: "wts",
			Category: "watchlist", Summary: "Watchlist folders/groups.",
			Probe: &ProbeSpec{Name: "watchlist-groups", Method: "GET",
				URL:   probeCert + "/api/v1/new-watchlists/groups/simple?includeItemInfo=true",
				Check: statusAndWatchlistGroupsSimple()},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.ListWatchlistGroups(ctx)
			},
		},
		{
			ID: "earnings_major", Method: "GET", Path: "wts:market/earnings/major", Backend: "wts",
			Category: "market", Summary: "Curated major-company earnings calls.",
			Probe: &ProbeSpec{Name: "earning-call-home", Method: "GET",
				URL:   probeInfo + "/api/v1/earning-call/home",
				Check: statusAndPath("result.majorCompanies", "object")},
			handler: func(ctx context.Context, d *Deps, _ map[string]any) (any, error) {
				return d.WTS.GetEarningCallHome(ctx)
			},
		},
	}
}

// profitRangeArgs reads the shared from/to pair and validates it through the
// same helper the CLI uses, so both surfaces reject the same inputs.
func profitRangeArgs(args map[string]any) (string, string, error) {
	from, err := argString(args, "from")
	if err != nil {
		return "", "", err
	}
	to, err := argString(args, "to")
	if err != nil {
		return "", "", err
	}
	return tossclient.ParseProfitRange(from, to)
}

// completedOrdersResult keeps the payload a bare order array and carries the
// next-page signal as a notice.
func completedOrdersResult(list domain.OrderList, page int, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if !list.HasNext {
		return list.Orders, nil
	}
	return notedResult{payload: list.Orders, notice: fmt.Sprintf(
		"This is not the full list: more completed orders exist. Call completed_orders again with page=%d and the same other parameters.", page+1)}, nil
}

// transactionsResult reads each market in turn and joins the rows into one bare
// array. Anything that may be missing, including a market that failed while the
// other was read, goes into the notice; it fails only when no market was read.
func transactionsResult(ctx context.Context, markets []string, read func(market string) (domain.TransactionList, error)) (any, error) {
	items := []domain.Transaction{}
	var notices []string
	var errs []error
	for _, market := range markets {
		list, err := read(market)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		label := strings.ToUpper(market)
		if err != nil {
			errs = append(errs, err)
			notices = append(notices, fmt.Sprintf("%s transactions are missing because the request failed: %v.", label, err))
			continue
		}
		items = append(items, list.Items...)
		if gap := transactionsGap(list); gap != "" {
			notices = append(notices, label+": "+gap)
		}
	}
	if len(errs) == len(markets) {
		if len(errs) == 1 || errs[0].Error() == errs[1].Error() {
			return nil, errs[0]
		}
		return nil, fmt.Errorf("%w; %w", errs[0], errs[1])
	}
	if len(notices) == 0 {
		return items, nil
	}
	return notedResult{payload: items, notice: "This is not the full list. " + strings.Join(notices, " ")}, nil
}

// transactionsGap says why a market's list may lack rows, or "".
func transactionsGap(list domain.TransactionList) string {
	switch list.Incomplete {
	case domain.TransactionsPageLimit:
		return fmt.Sprintf("the page limit was reached, so transactions on or before %s may be missing. Call transactions again with a larger page_limit or a shorter date range.", list.OldestDate)
	case domain.TransactionsBusyDay:
		return fmt.Sprintf("%s has more transactions than one page holds, so transactions on or before that date may be missing. Call transactions again with a larger size.", list.OldestDate)
	case domain.TransactionsNoDate:
		return "the server returned a page without a usable date, so older transactions may be missing. Call transactions again with a shorter date range."
	}
	return ""
}
