package ops

import (
	"context"
	"fmt"
	"strings"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
)

func researchOperations() []Operation {
	return []Operation{
		{ID: "earning_call_transcript", Method: "GET", Path: "wts:market/earnings/{event_id}/transcript", Backend: "wts", Category: "market", Summary: "Earnings paragraphs with timestamps, original text, nullable translation and summary.",
			Params: []Param{{Name: "event_id", Type: "integer", Required: true, Desc: "positive event ID from earning_calls"}},
			Probe:  &ProbeSpec{Name: "earning-call-transcript", Method: "GET", URL: probeCert + "/api/v1/company-events/228692/transcripts/paragraph-inferences", Check: statusAndPath("result", "array")},
			handler: func(ctx context.Context, d *Deps, a map[string]any) (any, error) {
				id, err := argInt(a, "event_id")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetEarningTranscript(ctx, int64(id))
			},
		},
		{ID: "earning_call_report", Method: "GET", Path: "wts:market/earnings/{event_id}/report", Backend: "wts", Category: "market", Summary: "Earnings analysis, watch points and source IDs. Unavailable sections remain null.",
			Params: []Param{{Name: "event_id", Type: "integer", Required: true, Desc: "positive event ID from earning_calls"}},
			Probe:  &ProbeSpec{Name: "earning-call-report", Method: "GET", URL: probeCert + "/api/v2/company-events/228692/report", Check: statusAndPath("result.eventId", "number")},
			handler: func(ctx context.Context, d *Deps, a map[string]any) (any, error) {
				id, err := argInt(a, "event_id")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetEarningReport(ctx, int64(id))
			},
		},
		{ID: "watchlist_news", Method: "GET", Path: "wts:watchlist/news", Backend: "wts", Category: "portfolio", Summary: "Recommended news for one existing watchlist folder, with related stock moves. One server-limited page.",
			Params:    []Param{{Name: "folder_id", Type: "integer", Required: true, Desc: "positive folder ID from watchlist_groups"}},
			ProbeRefs: []string{"watchlist-group"},
			Probe:     &ProbeSpec{Name: "watchlist-news", Method: "GET", URL: probeCert + "/api/v1/new-watchlists/recommend/news?watchlistId={watchlistGroupId}", WatchlistGroupScoped: true, Check: statusAndPath("result.newsList", "array")},
			handler: func(ctx context.Context, d *Deps, a map[string]any) (any, error) {
				id, err := argInt(a, "folder_id")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetWatchlistNews(ctx, int64(id))
			},
		},
		{ID: "quote_news", Method: "GET", Path: "wts:quote/news", Backend: "wts", Category: "market", Summary: "One Korean stock's news headlines, newest first, with links. No article text.",
			Notes:  "Pages are numbered: pass next_page back as page. Foreign stocks are refused.",
			Params: stockListParams(tossclient.DefaultStockNewsSize),
			Probe:  &ProbeSpec{Name: "quote-stock-news", Method: "GET", URL: probeInfo + "/api/v2/news/companies/005930?number=1&size=10&orderBy=latest", Check: stockListCheck},
			handler: func(ctx context.Context, d *Deps, a map[string]any) (any, error) {
				symbol, page, size, err := stockListArgs(a, tossclient.DefaultStockNewsSize)
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockNews(ctx, symbol, page, size)
			},
		},
		{ID: "quote_filings", Method: "GET", Path: "wts:quote/filings", Backend: "wts", Category: "market", Summary: "One Korean stock's regulatory filings (DART, KIND) with links, newest first.",
			Notes:  "original_url is the DART document; it is null for KIND filings, whose url opens the Toss page. Pages are numbered: pass next_page back as page. Foreign stocks are refused.",
			Params: stockListParams(tossclient.DefaultStockFilingsSize),
			Probe:  &ProbeSpec{Name: "quote-stock-filings", Method: "GET", URL: probeInfo + "/api/v1/stock-detail/companies/005930/filings?number=1&size=20", Check: stockListCheck},
			handler: func(ctx context.Context, d *Deps, a map[string]any) (any, error) {
				symbol, page, size, err := stockListArgs(a, tossclient.DefaultStockFilingsSize)
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockFilings(ctx, symbol, page, size)
			},
		},
		{ID: "quote_target_price", Method: "GET", Path: "wts:quote/target-price", Backend: "wts", Category: "market", Summary: "Analysts' target price for one Korean stock: mean, high, low. Brokerage opinions, not advice.",
			Notes:  "target_price is null when no analyst covers the stock. Earnings estimates are not included. Foreign stocks are refused.",
			Params: []Param{{Name: "symbol", Type: "string", Required: true, Desc: stockSymbolDesc}},
			Probe:  &ProbeSpec{Name: "quote-target-price", Method: "GET", URL: probeInfo + "/api/v2/stock-infos/consensus/A005930", Check: statusAndPath("result.targetPrice.mean", "number")},
			handler: func(ctx context.Context, d *Deps, a map[string]any) (any, error) {
				symbol, err := argString(a, "symbol")
				if err != nil {
					return nil, err
				}
				return d.WTS.GetStockTargetPrice(ctx, symbol)
			},
		},
	}
}

const stockSymbolDesc = "Korean stock: ticker (e.g. 005930), name, or product code"

func stockListParams(defaultSize int) []Param {
	return []Param{
		{Name: "symbol", Type: "string", Required: true, Desc: stockSymbolDesc},
		{Name: "page", Type: "integer", Desc: "page number from 1 (default 1)"},
		{Name: "size", Type: "integer", Desc: fmt.Sprintf("items per page, 1 to %d (default %d)", tossclient.MaxStockListSize, defaultSize)},
	}
}

func stockListArgs(a map[string]any, defaultSize int) (symbol string, page, size int, err error) {
	page, size = 1, defaultSize
	if symbol, err = argString(a, "symbol"); err != nil {
		return
	}
	if _, given := a["page"]; given {
		if page, err = argInt(a, "page"); err != nil {
			return
		}
	}
	if _, given := a["size"]; given {
		if size, err = argInt(a, "size"); err != nil {
			return
		}
	}
	if invalid := tossclient.ValidateStockListPage(page, size); invalid != nil {
		// The shared message names the CLI flags.
		err = &callError{strings.TrimPrefix(invalid.Error(), "--"), ErrInvalidInput}
	}
	return
}

// stockListCheck covers what quote_news and quote_filings need to read a page.
// Samsung Electronics always has both, so an empty first page is a failure too.
func stockListCheck(status int, body []byte) error {
	if err := ExpectStatus(status, 200); err != nil {
		return err
	}
	for _, field := range []struct{ path, typ string }{
		{"result.lastPage", "bool"},
		{"result.pagingParam.number", "number"},
		{"result.body.0.id", "string"},
		{"result.body.0.title", "string"},
		{"result.body.0.createdAt", "string"},
	} {
		if err := ExpectPath(body, field.path, field.typ); err != nil {
			return err
		}
	}
	return nil
}
