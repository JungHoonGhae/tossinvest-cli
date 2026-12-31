package hybrid

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/JungHoonGhae/tossinvest-cli/internal/routing"
)

// Quote.Source values.
const (
	quoteSourceWTS      = "wts"
	quoteSourceOfficial = "official"
)

// maxConcurrentQuotes bounds how many symbols are fetched from WTS at once.
// Each GetQuote fans out into several HTTP calls, so a sequential loop over
// many symbols is slow. Modest fan-out keeps it polite to the upstream.
const maxConcurrentQuotes = 6

// GetQuote is GetQuotes for a single symbol.
func (c *Client) GetQuote(ctx context.Context, symbol string) (domain.Quote, error) {
	quotes, errs := c.GetQuotes(ctx, []string{symbol}, c.stderr)
	return quotes[0], errs[0]
}

// GetQuotes fetches symbols and returns quotes and errors index-aligned with
// them, so one bad symbol never costs the others. notice receives a line when
// the official API stands in for WTS.
//
// The official price endpoint knows only the last price and currency; WTS also
// has the name, change, volume and ranges. So, like GetExchangeRates, auto leads
// with WTS and uses official as the floor:
//
//   - auto, live web session: WTS, then official for the symbols that failed.
//   - auto, no or expired session: official, then WTS under the usual fallback rule.
//   - openapi: official only.
//   - wts, or no official credentials: WTS only.
func (c *Client) GetQuotes(ctx context.Context, symbols []string, notice io.Writer) ([]domain.Quote, []error) {
	quotes := make([]domain.Quote, len(symbols))
	errs := make([]error, len(symbols))
	if notice == nil {
		notice = io.Discard
	}
	all := make([]int, len(symbols))
	for i := range symbols {
		all[i] = i
	}

	switch off := c.Official(); {
	case c.pol.Prefer == routing.OpenAPI:
		if off == nil {
			for i := range errs {
				errs[i] = ErrOfficialAccessRequired
			}
			return quotes, errs
		}
		expressible, rest := splitOfficialSymbols(symbols, all)
		for _, i := range rest {
			errs[i] = fmt.Errorf("the official API cannot look up %q; use a ticker, or --backend auto", symbols[i])
		}
		c.officialQuotes(ctx, symbols, expressible, quotes, errs)

	case off == nil:
		c.webQuotes(ctx, symbols, all, quotes, errs, false)

	case c.Client.HasLiveSession(time.Now()):
		c.webQuotes(ctx, symbols, all, quotes, errs, true)
		if ctx.Err() == nil {
			c.fillFromOfficial(ctx, symbols, quotes, errs, notice)
		}

	default:
		expressible, rest := splitOfficialSymbols(symbols, all)
		c.officialQuotes(ctx, symbols, expressible, quotes, errs)
		if len(succeeded(expressible, errs)) > 0 {
			fmt.Fprintln(notice, "tossctl: no active web session, showing official prices only (no name, change or volume)")
		}
		c.fillFromWeb(ctx, symbols, rest, quotes, errs, notice)
	}
	return quotes, errs
}

// fillFromOfficial retries the symbols WTS failed. When official fails too, the
// WTS error stays: that is the one the user can act on.
func (c *Client) fillFromOfficial(ctx context.Context, symbols []string, quotes []domain.Quote, errs []error, notice io.Writer) {
	var failed []int
	for i, err := range errs {
		if err != nil {
			failed = append(failed, i)
		}
	}
	retry, _ := splitOfficialSymbols(symbols, failed)
	if len(retry) == 0 {
		return
	}
	webErrs := append([]error(nil), errs...)
	c.officialQuotes(ctx, symbols, retry, quotes, errs)
	filled := succeeded(retry, errs)
	for _, i := range retry {
		if errs[i] != nil {
			errs[i] = webErrs[i]
		}
	}
	if len(filled) > 0 {
		names := make([]string, len(filled))
		for n, i := range filled {
			names[n] = symbols[i]
		}
		fmt.Fprintf(notice, "tossctl: web quote failed for %s, showing official price only (%v)\n",
			strings.Join(names, ", "), webErrs[filled[0]])
	}
}

// fillFromWeb serves the symbols official cannot express (rest) and those whose
// official failure is fallback-eligible.
func (c *Client) fillFromWeb(ctx context.Context, symbols []string, rest []int, quotes []domain.Quote, errs []error, notice io.Writer) {
	offErrs := append([]error(nil), errs...)
	retry := append([]int(nil), rest...)
	var cause error
	for i, err := range offErrs {
		if err != nil && c.pol.Fallback && official.ShouldFallback(err) {
			retry = append(retry, i)
			if cause == nil {
				cause = err
			}
		}
	}
	if cause != nil {
		fmt.Fprintf(notice, "tossctl: official path unavailable, falling back to web session (%v)\n", cause)
	}
	c.webQuotes(ctx, symbols, retry, quotes, errs, false)
	for _, i := range retry {
		if errs[i] != nil {
			errs[i] = errors.Join(offErrs[i], errs[i])
		}
	}
}

// webQuotes fetches symbols[i] for each i in idx from WTS. With stopWhenDown,
// a failure that would hit every symbol alike ends the run early and is
// reported for the symbols not yet started, so the caller can move on.
func (c *Client) webQuotes(ctx context.Context, symbols []string, idx []int, quotes []domain.Quote, errs []error, stopWhenDown bool) {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		down error
	)
	sem := make(chan struct{}, maxConcurrentQuotes)
	for _, i := range idx {
		sem <- struct{}{}
		mu.Lock()
		stop := down
		mu.Unlock()
		if stop != nil {
			errs[i] = stop
			<-sem
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			quotes[i], errs[i] = c.Client.GetQuote(ctx, symbols[i])
			quotes[i].Source = quoteSourceWTS
			if stopWhenDown && webDown(errs[i]) {
				mu.Lock()
				down = errs[i]
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

// webDown reports whether a WTS failure is about the session or the connection
// rather than the one symbol.
func webDown(err error) bool {
	var status *client.StatusError
	var transport *url.Error
	return client.IsAuthError(err) ||
		errors.As(err, &status) && status.StatusCode == http.StatusTooManyRequests ||
		errors.As(err, &transport)
}

// officialQuotes fetches symbols[i] for each i in idx from the official API.
func (c *Client) officialQuotes(ctx context.Context, symbols []string, idx []int, quotes []domain.Quote, errs []error) {
	for _, i := range idx {
		got, err := c.off.Prices(ctx, []string{symbols[i]})
		if err == nil && len(got) == 0 {
			// Official answered: a definitive "not found".
			err = fmt.Errorf("hybrid: no quote found for %s", symbols[i])
		}
		quotes[i], errs[i] = domain.Quote{}, err
		if err == nil {
			quotes[i] = officialQuote(got[0])
		}
	}
}

// officialQuote labels a price-only official answer: everything it does not
// carry is unknown, not 0.
func officialQuote(q domain.Quote) domain.Quote {
	q.Source = quoteSourceOfficial
	q.Unknown = ^domain.QuoteLast
	if q.Last == 0 { // a missing or unreadable price; nothing trades at 0
		q.Unknown |= domain.QuoteLast
	}
	return q
}

// splitOfficialSymbols divides idx into symbols the official API accepts and
// the rest (Korean names, option contract guids).
func splitOfficialSymbols(symbols []string, idx []int) (expressible, rest []int) {
	for _, i := range idx {
		if officialSymbolPattern.MatchString(symbols[i]) {
			expressible = append(expressible, i)
		} else {
			rest = append(rest, i)
		}
	}
	return expressible, rest
}

func succeeded(idx []int, errs []error) []int {
	var ok []int
	for _, i := range idx {
		if errs[i] == nil {
			ok = append(ok, i)
		}
	}
	return ok
}
