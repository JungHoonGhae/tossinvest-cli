package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/i18n"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/output"
	"github.com/spf13/cobra"
)

func newQuoteCmd(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "quote",
		Short: i18n.T("quote.short"),
	}

	getCmd := &cobra.Command{
		Use:         "get <symbol or name>",
		Short:       i18n.T("quote.get.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}

			symbol := strings.Join(args, " ")
			quote, err := app.client.GetQuote(cmd.Context(), symbol)
			if err != nil {
				return err
			}

			return output.WriteQuote(cmd.OutOrStdout(), app.format, quote)
		},
	}

	var (
		batchChart    bool
		batchLive     bool
		batchInterval int
	)
	batchCmd := &cobra.Command{
		Use:         "batch <symbol>[,symbol,...] [...]",
		Short:       i18n.T("quote.batch.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}

			symbols := parseBatchSymbols(args)

			fetchAndRender := func(ctx context.Context, w io.Writer) error {
				warnW := io.Writer(cmd.ErrOrStderr())
				if batchLive {
					warnW = w
				}

				fetched, errs := app.client.GetQuotes(ctx, symbols, warnW)
				quotes, failed := failedQuotes(symbols, fetched, errs)
				if len(quotes) == 0 {
					return failed
				}
				if failed != nil && batchLive {
					// Returning it would throw away this frame's good rows.
					fmt.Fprintf(warnW, "warning: %v\n", failed)
					failed = nil
				}

				if !batchChart {
					return errors.Join(output.WriteQuotes(w, app.format, quotes), failed)
				}

				charts, chartErrs := fetchCharts(ctx, app.client, quotes)
				for i, err := range chartErrs {
					if err != nil {
						fmt.Fprintf(warnW, "warning: chart unavailable for %s: %v\n", quotes[i].Symbol, err)
					}
				}
				return errors.Join(output.WriteQuotesWithCharts(w, app.format, quotes, charts), failed)
			}

			if !batchLive {
				return fetchAndRender(cmd.Context(), cmd.OutOrStdout())
			}

			if !isTerminal(cmd.OutOrStdout()) {
				return invalidInputf("--live requires an interactive terminal")
			}

			if batchInterval < 1 {
				batchInterval = 1
			}

			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()

			w := cmd.OutOrStdout()
			fmt.Fprint(w, "\033[?1049h\033[?25l")
			defer fmt.Fprint(w, "\033[?25h\033[?1049l")

			fmt.Fprintf(w, "\033[H\033[JEvery %ds | Fetching...\n", batchInterval)

			var lastGood string
			interval := time.Duration(batchInterval) * time.Second
			for {
				var buf strings.Builder
				fmt.Fprintf(&buf, "Every %ds | %s\n\n",
					batchInterval, time.Now().Local().Format("2006-01-02 15:04:05"))

				if err := fetchAndRender(ctx, &buf); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					fmt.Fprintf(&buf, "%s\n\033[31merror: %v\033[0m\n", lastGood, err)
				} else {
					lastGood = buf.String()
				}

				fmt.Fprint(w, "\033[H"+buf.String()+"\033[J")

				select {
				case <-ctx.Done():
					return nil
				case <-time.After(interval):
				}
			}
		},
	}
	batchCmd.Flags().BoolVar(&batchChart, "chart", false, "show sparkline chart for each symbol")
	batchCmd.Flags().BoolVar(&batchLive, "live", false, "continuously refresh (like watch/viddy)")
	batchCmd.Flags().IntVar(&batchInterval, "interval", 2, "refresh interval in seconds (used with --live)")

	metadataCmd := &cobra.Command{
		Use:         "metadata <symbol>[,symbol,...] [...]",
		Short:       i18n.T("quote.metadata.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			stocks, err := app.client.Stocks(cmd.Context(), parseBatchSymbols(args))
			if err != nil {
				return err
			}
			return output.WriteStockMetadata(cmd.OutOrStdout(), app.format, stocks)
		},
	}

	var (
		chartInterval string
		chartCount    int
	)
	chartCmd := &cobra.Command{
		Use:         "chart <symbol or name>",
		Short:       i18n.T("quote.chart.short"),
		Long:        i18n.T("quote.chart.long"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}

			symbol := strings.Join(args, " ")
			chart, err := app.client.GetChart(cmd.Context(), symbol, chartInterval, chartCount)
			if err != nil {
				return err
			}

			return output.WriteChart(cmd.OutOrStdout(), app.format, chart)
		},
	}
	chartCmd.Flags().StringVar(&chartInterval, "interval", "3m", "candle interval: 1m, 3m, 5m, 10m, 15m, 30m, 60m")
	chartCmd.Flags().IntVar(&chartCount, "count", 30, "number of candles to fetch")

	var tradesCount int
	tradesCmd := &cobra.Command{
		Use:         "trades <symbol or name>",
		Short:       i18n.T("quote.trades.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			list, err := app.client.GetTrades(cmd.Context(), strings.Join(args, " "), tradesCount)
			if err != nil {
				return err
			}
			return output.WriteTrades(cmd.OutOrStdout(), app.format, list)
		},
	}
	tradesCmd.Flags().IntVar(&tradesCount, "count", 30, "number of recent ticks to fetch")

	limitsCmd := &cobra.Command{
		Use:         "limits <symbol or name>",
		Short:       i18n.T("quote.limits.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			pl, err := app.client.GetPriceLimits(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WritePriceLimits(cmd.OutOrStdout(), app.format, pl)
		},
	}

	warningsCmd := &cobra.Command{
		Use:         "warnings <symbol or name>",
		Short:       i18n.T("quote.warnings.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			sw, err := app.client.GetStockWarnings(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WriteStockWarnings(cmd.OutOrStdout(), app.format, sw)
		},
	}

	var flowsSize int
	flowsCmd := &cobra.Command{
		Use:         "flows <symbol or name>",
		Short:       i18n.T("quote.flows.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			tf, err := app.client.GetTradingFlows(cmd.Context(), strings.Join(args, " "), flowsSize)
			if err != nil {
				return err
			}
			return output.WriteTradingFlows(cmd.OutOrStdout(), app.format, tf)
		},
	}
	flowsCmd.Flags().IntVar(&flowsSize, "size", 20, "number of recent days")

	orderbookCmd := &cobra.Command{
		Use:         "orderbook <symbol or name>",
		Short:       i18n.T("quote.orderbook.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			ob, err := app.client.GetOrderBook(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WriteOrderBook(cmd.OutOrStdout(), app.format, ob)
		},
	}

	sellableCmd := &cobra.Command{
		Use:         "sellable <symbol or name>",
		Short:       i18n.T("quote.sellable.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			sq, err := app.client.GetSellableQuantity(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WriteSellableQuantity(cmd.OutOrStdout(), app.format, sq)
		},
	}

	commissionCmd := &cobra.Command{
		Use:         "commission <symbol or name>",
		Short:       i18n.T("quote.commission.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "both"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			c, err := app.client.GetCommission(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WriteCommission(cmd.OutOrStdout(), app.format, c)
		},
	}

	cryptoCmd := &cobra.Command{
		Use:         "crypto <symbol>[,symbol,...] [...]",
		Short:       i18n.T("quote.crypto.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			// One request covers every symbol — no fan-out needed here, unlike
			// `batch` where each quote costs several calls.
			p, err := app.client.GetCryptoPrices(cmd.Context(), parseBatchSymbols(args))
			if err != nil {
				return err
			}
			return output.WriteCryptoPrices(cmd.OutOrStdout(), app.format, p)
		},
	}

	reasoningCmd := &cobra.Command{
		Use:         "reasoning <symbol or name>",
		Short:       i18n.T("quote.reasoning.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			r, err := app.client.GetStockReasoning(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WriteStockReasoning(cmd.OutOrStdout(), app.format, r)
		},
	}

	chartsCmd := &cobra.Command{
		Use:         "charts <symbol>[,symbol,...] [...]",
		Short:       i18n.T("quote.charts.short"),
		Long:        i18n.T("quote.charts.long"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			batch, err := app.client.GetStockCharts(cmd.Context(), parseBatchSymbols(args))
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteCharts(cmd.OutOrStdout(), app.format, batch)
		},
	}

	reasonsCmd := &cobra.Command{
		Use:         "reasons <symbol>[,symbol,...] [...]",
		Short:       i18n.T("quote.reasons.short"),
		Long:        i18n.T("quote.reasons.long"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			r, err := app.client.GetStockReasons(cmd.Context(), parseBatchSymbols(args))
			if err != nil {
				return userFacingCommandError(err)
			}
			return output.WriteStockReasons(cmd.OutOrStdout(), app.format, r)
		},
	}

	signalsCmd := &cobra.Command{
		Use:         "signals <symbol or name>",
		Short:       i18n.T("quote.signals.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			s, err := app.client.GetStockSignals(cmd.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			return output.WriteStockSignals(cmd.OutOrStdout(), app.format, s)
		},
	}

	var optionExpiry string
	optionsCmd := &cobra.Command{
		Use:         "options <symbol or name>",
		Short:       i18n.T("quote.options.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "wts"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			symbol := strings.Join(args, " ")
			// 만기를 안 주면 만기일 목록을 낸다: 체인은 만기를 하나 골라야만
			// 부를 수 있으므로, 목록이 그 다음 명령의 인자가 된다.
			if optionExpiry == "" {
				e, err := app.client.GetOptionExpiries(cmd.Context(), symbol)
				if err != nil {
					return err
				}
				return output.WriteOptionExpiries(cmd.OutOrStdout(), app.format, e)
			}
			c, err := app.client.GetOptionChain(cmd.Context(), symbol, optionExpiry)
			if err != nil {
				return err
			}
			return output.WriteOptionChain(cmd.OutOrStdout(), app.format, c)
		},
	}
	optionsCmd.Flags().StringVar(&optionExpiry, "expiry", "", "Expiration date (YYYY-MM-DD); omit to list available expiries")

	var (
		supplyType  string
		supplyCount int
		supplyUntil string
	)
	supplyCmd := &cobra.Command{
		Use:         "supply <symbol or name>",
		Short:       i18n.T("quote.supply.short"),
		Args:        cobra.MinimumNArgs(1),
		Annotations: map[string]string{"source": "official"},
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := newAppContext(opts)
			if err != nil {
				return err
			}
			kind, err := parseSupplyKind(supplyType)
			if err != nil {
				return err
			}
			s, err := app.client.Supply(cmd.Context(), strings.Join(args, " "), kind, supplyCount, supplyUntil)
			if err != nil {
				return err
			}
			return output.WriteSupplySeries(cmd.OutOrStdout(), app.format, s)
		},
	}
	supplyCmd.Flags().StringVar(&supplyType, "type", "investor", "investor | short | credit | lending | program")
	supplyCmd.Flags().IntVar(&supplyCount, "count", 0, "rows per page (server default 10)")
	supplyCmd.Flags().StringVar(&supplyUntil, "until", "", "cursor from a previous page's next_until")

	cmd.AddCommand(getCmd, batchCmd, metadataCmd, chartCmd, tradesCmd, limitsCmd, warningsCmd, flowsCmd, orderbookCmd, sellableCmd, commissionCmd, cryptoCmd, reasoningCmd, reasonsCmd, chartsCmd, signalsCmd, optionsCmd, supplyCmd, newPriceAlertCmd(opts))
	cmd.AddCommand(newStockResearchCmds(opts)...)

	return cmd
}

func parseBatchSymbols(args []string) []string {
	var symbols []string
	for _, arg := range args {
		for _, s := range strings.Split(arg, ",") {
			s = strings.TrimSpace(s)
			if s != "" {
				symbols = append(symbols, s)
			}
		}
	}
	return symbols
}

type chartFetcher interface {
	GetChart(ctx context.Context, symbol, interval string, count int) (domain.Chart, error)
}

const (
	maxConcurrentCharts = 6
	// defaultChartWait applies when a 429 carries no Retry-After.
	defaultChartWait = time.Second
	// maxChartWait is the longest Retry-After worth waiting for a sparkline.
	maxChartWait = 5 * time.Second
)

// fetchCharts fetches each quote's sparkline candles, up to six at a time, and
// returns charts and errors index-aligned with quotes.
//
// A 429 ends the parallel phase: no new request starts until the wait the
// server asked for has passed, and the charts still missing are then fetched
// one by one. A second 429 in a row, or a wait over maxChartWait, gives up on
// the rest.
func fetchCharts(ctx context.Context, c chartFetcher, quotes []domain.Quote) ([]domain.Chart, []error) {
	charts := make([]domain.Chart, len(quotes))
	errs := make([]error, len(quotes))
	fetch := func(i int) (time.Duration, bool) {
		// Symbol is populated by both adapters; ProductCode is empty on
		// official-sourced quotes.
		charts[i], errs[i] = c.GetChart(ctx, quotes[i].Symbol, "3m", 30)
		wait, limited := tossclient.RateLimited(errs[i])
		if limited && wait == 0 {
			wait = defaultChartWait
		}
		return wait, limited
	}

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		next     int
		pending  []int
		resumeAt time.Time
	)
	for range min(maxConcurrentCharts, len(quotes)) {
		wg.Go(func() {
			for {
				mu.Lock()
				if next == len(quotes) || len(pending) > 0 {
					mu.Unlock()
					return
				}
				i := next
				next++
				mu.Unlock()

				if wait, limited := fetch(i); limited {
					mu.Lock()
					pending = append(pending, i)
					if at := time.Now().Add(wait); at.After(resumeAt) {
						resumeAt = at
					}
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if len(pending) == 0 {
		return charts, errs
	}

	limitErr := errs[pending[0]]
	slices.Sort(pending)
	for ; next < len(quotes); next++ {
		pending = append(pending, next)
	}
	giveUp := func(rest []int, err error) ([]domain.Chart, []error) {
		for _, i := range rest {
			charts[i], errs[i] = domain.Chart{}, err
		}
		return charts, errs
	}
	for n := 0; n < len(pending); {
		if wait := time.Until(resumeAt); wait > maxChartWait {
			return giveUp(pending[n:], limitErr)
		} else if wait > 0 {
			select {
			case <-ctx.Done():
				return giveUp(pending[n:], ctx.Err())
			case <-time.After(wait):
			}
		}
		wait, limited := fetch(pending[n])
		if limited && !resumeAt.IsZero() {
			return giveUp(pending[n:], errs[pending[n]])
		}
		if limited {
			resumeAt = time.Now().Add(wait)
			limitErr = errs[pending[n]]
			continue
		}
		resumeAt = time.Time{}
		n++
	}
	return charts, errs
}

// failedQuotes splits a batch result into the quotes that arrived, in input
// order, and one error naming the symbols that did not. The error is non-nil
// whenever any symbol failed, so a partial batch still exits non-zero.
func failedQuotes(symbols []string, quotes []domain.Quote, errs []error) ([]domain.Quote, error) {
	var (
		ok     []domain.Quote
		failed []string
		first  error
	)
	for i, err := range errs {
		if err == nil {
			ok = append(ok, quotes[i])
			continue
		}
		failed = append(failed, symbols[i])
		if first == nil {
			first = fmt.Errorf("%s: %w", symbols[i], err)
		}
	}
	if len(ok) == 0 || first == nil {
		return ok, first
	}
	return ok, fmt.Errorf("%d of %d symbols failed (%s): %w", len(failed), len(symbols), strings.Join(failed, ", "), first)
}

// parseSupplyKind maps the --type flag onto a domain kind. Unknown values fail
// with the full list rather than a bare error: the vocabulary is the only thing
// a caller has to know here.
func parseSupplyKind(v string) (domain.SupplyKind, error) {
	for _, k := range official.SupplyKinds() {
		if string(k) == strings.ToLower(strings.TrimSpace(v)) {
			return k, nil
		}
	}
	var names []string
	for _, k := range official.SupplyKinds() {
		names = append(names, string(k))
	}
	return "", invalidInputf("unknown --type %q (want one of: %s)", v, strings.Join(names, ", "))
}
