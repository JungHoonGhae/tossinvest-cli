package main

import (
	"fmt"
	"strconv"
	"strings"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/spf13/cobra"
)

// findSector returns the sub-sectors of the sector with the given id, searching
// the full tree. The returned slice is the matched sector's children.
func findSector(items []domain.Sector, id int) ([]domain.Sector, bool) {
	for _, s := range items {
		if s.ID == id {
			return s.SubSectors, true
		}
		if sub, found := findSector(s.SubSectors, id); found {
			return sub, true
		}
	}
	return nil, false
}

func newMarketCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "market",
		Short: i18n.T("market.short"),
	}

	hoursCmd := &cobra.Command{
		Use:         "hours",
		Short:       i18n.T("market.hours.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			th, err := app.client.GetTradingHours(cmd.Context())
			if err != nil {
				return err
			}
			return output.WriteTradingHours(cmd.OutOrStdout(), app.format, th)
		},
	}

	haltCmd := &cobra.Command{
		Use:         "halt",
		Short:       i18n.T("market.halt.short"),
		Long:        i18n.T("market.halt.long"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			h, err := app.client.GetMarketHalt(cmd.Context())
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteMarketHalt(cmd.OutOrStdout(), app.format, h)
		},
	}

	var businessDaysDate string
	businessDaysCmd := &cobra.Command{
		Use:         "business-days <KR|US>",
		Short:       i18n.T("market.businessDays.short"),
		Long:        i18n.T("market.businessDays.long"),
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			c, err := app.client.MarketCalendar(cmd.Context(), args[0], businessDaysDate)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteTradingCalendar(cmd.OutOrStdout(), app.format, c)
		},
	}
	businessDaysCmd.Flags().StringVar(&businessDaysDate, "date", "", "reference date YYYY-MM-DD (default: today)")

	anomaliesCmd := &cobra.Command{
		Use:         "anomalies",
		Short:       i18n.T("market.anomalies.short"),
		Long:        i18n.T("market.anomalies.long"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			a, err := app.client.GetIndexAnomalies(cmd.Context())
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteIndexAnomalies(cmd.OutOrStdout(), app.format, a)
		},
	}

	fxCmd := &cobra.Command{
		Use:         "fx",
		Short:       i18n.T("market.fx.short"),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			er, err := app.client.GetExchangeRates(cmd.Context())
			if err != nil {
				return err
			}
			return output.WriteExchangeRates(cmd.OutOrStdout(), app.format, er)
		},
	}

	indexCmd := &cobra.Command{
		Use:         "index [code|name]",
		Short:       i18n.T("market.index.short"),
		Long:        i18n.T("market.index.long"),
		Args:        cobra.MaximumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				q, err := app.client.GetIndexDetail(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				return output.WriteIndexQuote(cmd.OutOrStdout(), app.format, q)
			}
			mi, err := app.client.GetMarketIndices(cmd.Context())
			if err != nil {
				return err
			}
			return output.WriteMarketIndices(cmd.OutOrStdout(), app.format, mi)
		},
	}

	var rankingSize int
	rankingCmd := &cobra.Command{
		Use:         "ranking",
		Short:       i18n.T("market.ranking.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			sr, err := app.client.GetStockRanking(cmd.Context(), rankingSize)
			if err != nil {
				return err
			}
			return output.WriteStockRanking(cmd.OutOrStdout(), app.format, sr)
		},
	}
	rankingCmd.Flags().IntVar(&rankingSize, "size", 20, "number of ranked stocks")

	signalsCmd := &cobra.Command{
		Use:         "signals",
		Short:       i18n.T("market.signals.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			sg, err := app.client.GetAISignals(cmd.Context())
			if err != nil {
				return err
			}
			return output.WriteAISignals(cmd.OutOrStdout(), app.format, sg)
		},
	}

	var signalType string
	signalCmd := &cobra.Command{
		Use:         "signal <symbol>",
		Short:       i18n.T("market.signal.short"),
		Long:        i18n.T("market.signal.long"),
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"source": "wts", "domain": "securities"},
		RunE: func(cmd *cobra.Command, args []string) error {
			productType, err := tossclient.AISignalProductType(signalType)
			if err != nil {
				return err
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			detail, err := app.client.GetAISignalDetail(cmd.Context(), args[0], productType)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteAISignalDetail(cmd.OutOrStdout(), app.format, detail)
		},
	}
	signalCmd.Flags().StringVar(&signalType, "type", "stocks", "product type: stocks, equity_etf, or index")

	var investorsSize int
	investorsCmd := &cobra.Command{
		Use:         "investors",
		Short:       i18n.T("market.investors.short"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			ir, err := app.client.GetInvestorRankings(cmd.Context(), investorsSize)
			if err != nil {
				return err
			}
			return output.WriteInvestorRankings(cmd.OutOrStdout(), app.format, ir)
		},
	}
	investorsCmd.Flags().IntVar(&investorsSize, "size", 10, "top stocks per investor type")

	var investorRankingsCount int
	investorRankingsCmd := &cobra.Command{
		Use:         "investor-rankings",
		Short:       i18n.T("market.investorRankings.short"),
		Long:        i18n.T("market.investorRankings.long"),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			r, err := app.client.InvestorTradingRankings(cmd.Context(), investorRankingsCount)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteInvestorTradingRankings(cmd.OutOrStdout(), app.format, r)
		},
	}
	investorRankingsCmd.Flags().IntVar(&investorRankingsCount, "count", 10, "rows per list (1-100)")

	var earningsMajor bool
	earningsCmd := &cobra.Command{
		Use:         "earnings [event-id]",
		Short:       i18n.T("market.earnings.short"),
		Long:        i18n.T("market.earnings.long"),
		Args:        cobra.MaximumNArgs(1),
		Annotations: map[string]string{"source": "wts", "domain": "securities"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && earningsMajor {
				return invalidInputf("--major cannot be used with an event id")
			}
			var eventID int64
			if len(args) == 1 {
				var parseErr error
				eventID, parseErr = strconv.ParseInt(args[0], 10, 64)
				if parseErr != nil || eventID <= 0 {
					return invalidInputf("invalid event id %q: expected a positive integer", args[0])
				}
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			if len(args) == 1 {
				detail, detailErr := app.client.GetEarningCallDetail(cmd.Context(), eventID)
				if detailErr != nil {
					return userFacingCommandError(detailErr)
				}
				return output.WriteEarningCallDetail(cmd.OutOrStdout(), app.format, detail)
			}
			get := app.client.GetEarningCalls
			if earningsMajor {
				get = app.client.GetEarningCallHome
			}
			ec, err := get(cmd.Context())
			if err != nil {
				return err
			}
			return output.WriteEarningCalls(cmd.OutOrStdout(), app.format, ec)
		},
	}
	earningsCmd.Flags().BoolVar(&earningsMajor, "major", false, "show only major companies' earnings calls (curated)")
	earningsCmd.AddCommand(newEarningContentCmd(opts, false), newEarningContentCmd(opts, true))

	sectorsCmd := &cobra.Command{
		Use:         "sectors [id]",
		Short:       i18n.T("market.sectors.short"),
		Long:        i18n.T("market.sectors.long"),
		Args:        cobra.MaximumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			sectors, err := app.client.GetSectors(cmd.Context())
			if err != nil {
				return err
			}
			if len(args) == 1 {
				id, perr := strconv.Atoi(args[0])
				if perr != nil {
					return invalidInputf("invalid sector id %q", args[0])
				}
				sub, found := findSector(sectors.Items, id)
				if !found {
					return invalidInputf("sector id %d not found (run `market sectors` to list)", id)
				}
				sectors.Items = sub
			}
			return output.WriteSectors(cmd.OutOrStdout(), app.format, sectors)
		},
	}
	sectorCmd := &cobra.Command{
		Use:         "sector <id>",
		Short:       i18n.T("market.sector.short"),
		Long:        i18n.T("market.sector.long"),
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"source": "wts", "domain": "securities"},
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.Atoi(args[0])
			if err != nil || id <= 0 {
				return invalidInputf("invalid sector id %q (run `market sectors` to list ids)", args[0])
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			detail, err := app.client.GetSectorDetail(cmd.Context(), id)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteSectorDetail(cmd.OutOrStdout(), app.format, detail)
		},
	}

	var newsScope string
	var newsLimit int
	var newsFull bool
	newsCmd := &cobra.Command{
		Use:         "news",
		Short:       i18n.T("market.news.short"),
		Long:        i18n.T("market.news.long"),
		Annotations: map[string]string{"source": "wts"},
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			scope, err := tossclient.NewsScope(newsScope)
			if err != nil {
				return err
			}
			if newsLimit < 0 {
				return invalidInputf("--limit 은 0 보다 커야 합니다")
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			n, err := app.client.GetMarketNews(cmd.Context(), scope, newsLimit)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteMarketNews(cmd.OutOrStdout(), app.format, n, newsFull)
		},
	}
	newsCmd.Flags().StringVar(&newsScope, "type", "",
		"news scope: "+strings.Join(tossclient.NewsScopeAliases(), " | ")+
			" (default "+tossclient.DefaultNewsScope+"); a raw server enum also works")
	newsCmd.Flags().IntVar(&newsLimit, "limit", 0,
		fmt.Sprintf("max items (server caps at %d); 0 = server default", tossclient.MaxNewsLimit))
	newsCmd.Flags().BoolVar(&newsFull, "full", false, "include each article's summary")

	var calendarMonth string
	calendarCmd := &cobra.Command{
		Use:         "calendar",
		Short:       i18n.T("market.calendar.short"),
		Long:        i18n.T("market.calendar.long"),
		Annotations: map[string]string{"source": "wts"},
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			c, err := app.client.GetMarketCalendar(cmd.Context(), calendarMonth)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteMarketCalendar(cmd.OutOrStdout(), app.format, c)
		},
	}
	calendarCmd.Flags().StringVar(&calendarMonth, "month", "",
		"month to show as YYYY-MM (default: current month)")

	var issuesFull bool
	issuesCmd := &cobra.Command{
		Use:         "issues",
		Short:       i18n.T("market.issues.short"),
		Long:        i18n.T("market.issues.long"),
		Annotations: map[string]string{"source": "wts"},
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			m, err := app.client.GetMarketIssues(cmd.Context())
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteMarketIssues(cmd.OutOrStdout(), app.format, m, issuesFull)
		},
	}
	issuesCmd.Flags().BoolVar(&issuesFull, "full", false, "include the articles behind each topic")

	var briefingScope string
	briefingCmd := &cobra.Command{
		Use:         "briefing",
		Short:       i18n.T("market.briefing.short"),
		Long:        i18n.T("market.briefing.long"),
		Annotations: map[string]string{"source": "wts", "domain": "securities"},
		Args:        cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			scope := strings.ToLower(strings.TrimSpace(briefingScope))
			if scope != "personalized" && scope != "kr" && scope != "us" {
				return invalidInputf("invalid --scope %q: use personalized, kr, or us", briefingScope)
			}
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			var b domain.NewsBriefing
			switch scope {
			case "personalized":
				b, err = app.client.GetNewsBriefing(cmd.Context())
			case "kr", "us":
				b, err = app.client.GetMarketNewsBriefing(cmd.Context(), scope)
			}
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteNewsBriefing(cmd.OutOrStdout(), app.format, b)
		},
	}
	briefingCmd.Flags().StringVar(&briefingScope, "scope", "personalized", "briefing scope: personalized, kr, or us")

	var (
		screenerNation string
		screenerSize   int
		screenerFilter string
	)
	screenerCmd := &cobra.Command{
		Use:         "screener [preset-id]",
		Short:       i18n.T("market.screener.short"),
		Long:        i18n.T("market.screener.long"),
		Args:        cobra.MaximumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			// --filter (custom raw) takes priority
			if screenerFilter != "" {
				res, err := app.client.RunScreenerRaw(cmd.Context(), screenerFilter, screenerNation, screenerSize)
				if err != nil {
					return err
				}
				return output.WriteScreenerResult(cmd.OutOrStdout(), app.format, res)
			}
			if len(args) == 0 {
				presets, err := app.client.GetScreenerPresets(cmd.Context())
				if err != nil {
					return err
				}
				return output.WriteScreenerPresets(cmd.OutOrStdout(), app.format, presets)
			}
			res, err := app.client.RunScreener(cmd.Context(), args[0], screenerNation, screenerSize)
			if err != nil {
				return err
			}
			return output.WriteScreenerResult(cmd.OutOrStdout(), app.format, res)
		},
	}
	screenerCmd.Flags().StringVar(&screenerNation, "nation", "kr", "market: kr | us")
	screenerCmd.Flags().IntVar(&screenerSize, "size", 30, "max stocks to return")
	screenerCmd.Flags().StringVar(&screenerFilter, "filter", "", "custom raw filter JSON array (instead of a preset)")

	var (
		universeStatus     string
		universeSecType    string
		universeCommonOnly bool
	)
	stocksCmd := &cobra.Command{
		Use:         "stocks <MARKET>",
		Short:       i18n.T("market.stocks.short"),
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			u, err := app.client.ListStocks(cmd.Context(), args[0], universeStatus, universeSecType, universeCommonOnly)
			if err != nil {
				return err
			}
			return output.WriteStockUniverse(cmd.OutOrStdout(), app.format, u)
		},
	}
	stocksCmd.Flags().StringVar(&universeStatus, "status", "", "SCHEDULED | ACTIVE (default) | DELISTED")
	stocksCmd.Flags().StringVar(&universeSecType, "security-type", "", "STOCK | ETF | REIT | ETN | ...")
	stocksCmd.Flags().BoolVar(&universeCommonOnly, "common-share", false, "common shares only")

	var filtersNation string
	filtersCmd := &cobra.Command{
		Use:         "filters <filter-id> [filter-id...]",
		Short:       i18n.T("market.filters.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			// 필터 id 는 `market screener --output json` 의 프리셋 filters 배열에서
			// 나온다. 번들에서 긁는 방법은 신뢰할 수 없다(이슈 #141).
			r, err := app.client.GetScreenerFilterRanges(cmd.Context(), parseBatchSymbols(args), filtersNation)
			if err != nil {
				return err
			}
			return output.WriteScreenerFilterRanges(cmd.OutOrStdout(), app.format, r)
		},
	}
	filtersCmd.Flags().StringVar(&filtersNation, "nation", "kr", "market: kr | us")

	var themesSize int
	themesCmd := &cobra.Command{
		Use:         "themes",
		Short:       i18n.T("market.themes.short"),
		Long:        i18n.T("market.themes.long"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			tr, err := app.client.GetThemeRankings(cmd.Context(), themesSize)
			if err != nil {
				return err
			}
			return output.WriteThemeRankings(cmd.OutOrStdout(), app.format, tr)
		},
	}
	themesCmd.Flags().IntVar(&themesSize, "size", 20, "number of ranked themes (0 = all)")

	var rankingsType, rankingsMarket, rankingsDuration string
	var rankingsCount int
	var rankingsExcludeCaution bool
	rankingsCmd := &cobra.Command{
		Use:         "rankings",
		Short:       i18n.T("market.rankings.short"),
		Long:        i18n.T("market.rankings.long"),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			r, err := app.client.Rankings(cmd.Context(), rankingsType, rankingsMarket, rankingsDuration, rankingsExcludeCaution, rankingsCount)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteRanking(cmd.OutOrStdout(), app.format, r)
		},
	}
	rankingsCmd.Flags().StringVar(&rankingsType, "type", "MARKET_TRADING_AMOUNT", "ranking type (MARKET_TRADING_AMOUNT|MARKET_TRADING_VOLUME|TOP_GAINERS|TOP_LOSERS|TOSS_SECURITIES_TRADING_AMOUNT|TOSS_SECURITIES_TRADING_VOLUME)")
	rankingsCmd.Flags().StringVar(&rankingsMarket, "market", "KR", "market country (KR|US)")
	rankingsCmd.Flags().StringVar(&rankingsDuration, "duration", "1d", "duration (realtime|1d|1w|1mo|3mo|6mo|1y)")
	rankingsCmd.Flags().IntVar(&rankingsCount, "count", 0, "number of rows (max 100; 0 = API default)")
	rankingsCmd.Flags().BoolVar(&rankingsExcludeCaution, "exclude-caution", false, "exclude investment-caution stocks")

	indicatorCmd := &cobra.Command{
		Use:         "indicator [symbols]",
		Short:       i18n.T("market.indicator.short"),
		Long:        i18n.T("market.indicator.long"),
		Args:        cobra.ArbitraryArgs,
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			symbols := args
			if len(symbols) == 0 {
				symbols = []string{"KOSPI", "KOSDAQ"}
			} else if len(symbols) == 1 {
				// allow comma-separated single arg: "KOSPI,KOSDAQ"
				symbols = strings.Split(symbols[0], ",")
			}
			p, err := app.client.MarketIndicatorPrices(cmd.Context(), symbols)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteMarketIndicatorPrices(cmd.OutOrStdout(), app.format, p)
		},
	}

	var candleInterval, candleBefore string
	var candleCount int
	indicatorCandlesCmd := &cobra.Command{
		Use:         "indicator-candles <symbol>",
		Short:       i18n.T("market.indicatorCandles.short"),
		Long:        i18n.T("market.indicatorCandles.long"),
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			c, err := app.client.MarketIndicatorCandles(cmd.Context(), args[0], candleInterval, candleCount, candleBefore)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteMarketIndicatorCandles(cmd.OutOrStdout(), app.format, c)
		},
	}
	indicatorCandlesCmd.Flags().StringVar(&candleInterval, "interval", "1d", "candle interval (1m|1d)")
	indicatorCandlesCmd.Flags().IntVar(&candleCount, "count", 0, "number of candles (max 200; 0 = API default)")
	indicatorCandlesCmd.Flags().StringVar(&candleBefore, "before", "", "pagination upper bound (ISO 8601; pass previous nextBefore)")

	var investorTradingInterval, investorTradingUntil string
	var investorTradingCount int
	investorTradingCmd := &cobra.Command{
		Use:         "investor-trading <symbol>",
		Short:       i18n.T("market.investorTrading.short"),
		Long:        i18n.T("market.investorTrading.long"),
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			it, err := app.client.MarketInvestorTrading(cmd.Context(), args[0], investorTradingInterval, investorTradingCount, investorTradingUntil)
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteInvestorTrading(cmd.OutOrStdout(), app.format, it)
		},
	}
	investorTradingCmd.Flags().StringVar(&investorTradingInterval, "interval", "1d", "aggregation interval (1d|1w|1mo|1y)")
	investorTradingCmd.Flags().IntVar(&investorTradingCount, "count", 0, "number of records (max 100; 0 = API default)")
	investorTradingCmd.Flags().StringVar(&investorTradingUntil, "until", "", "inclusive upper-bound date (YYYY-MM-DD)")

	optionHoursCmd := &cobra.Command{
		Use:         "option-hours",
		Short:       i18n.T("market.optionHours.short"),
		Long:        i18n.T("market.optionHours.long"),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			hours, err := app.client.GetOptionTradingHours(cmd.Context())
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteOptionTradingHours(cmd.OutOrStdout(), app.format, hours)
		},
	}

	cmd.AddCommand(hoursCmd, haltCmd, businessDaysCmd, anomaliesCmd, fxCmd, indexCmd, rankingCmd, signalsCmd, signalCmd, investorsCmd, investorRankingsCmd, earningsCmd, briefingCmd, newsCmd, sectorsCmd, sectorCmd, themesCmd, screenerCmd, filtersCmd, stocksCmd, rankingsCmd, indicatorCmd, indicatorCandlesCmd, investorTradingCmd, calendarCmd, newMarketKeyEventsCmd(opts), issuesCmd, optionHoursCmd)
	return cmd
}
