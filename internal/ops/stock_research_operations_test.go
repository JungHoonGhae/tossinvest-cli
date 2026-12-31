package ops

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
)

func TestStockResearchOperations(t *testing.T) {
	t.Parallel()
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/api/v2/stock-infos/A000010":
			_, _ = io.WriteString(w, `{"result":{"name":"더미종목","companyCode":"000010"}}`)
		case "/api/v2/news/companies/000010":
			_, _ = io.WriteString(w, `{"result":{"pagingParam":{"number":3},"body":[{"id":"n1","title":"더미 뉴스","createdAt":"2026-01-02T03:04:05"}],"lastPage":false}}`)
		case "/api/v1/stock-detail/companies/000010/filings":
			_, _ = io.WriteString(w, `{"result":{"body":[{"id":"KIND:1","title":"더미 공시","companyCode":"000010","createdAt":"2026-01-02T03:04:05"}],"lastPage":true}}`)
		case "/api/v2/stock-infos/consensus/A000010":
			_, _ = io.WriteString(w, `{"result":{"targetPrice":{"stockCode":"A000010","mean":1500,"high":2000,"low":1100,"currency":"KRW"},"pointDate":"2026-01-03","pastClosePrices":[]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	deps := marketDeps(t, srv, false)
	call := func(id string, args map[string]any) (any, error) {
		requests = nil
		return NewCatalog().Call(context.Background(), deps, id, args)
	}

	got, err := call("quote_news", map[string]any{"symbol": "000010", "page": 2, "size": 5})
	if err != nil {
		t.Fatal(err)
	}
	if news := got.(domain.StockNews); news.Items[0].Title != "더미 뉴스" || news.NextPage == nil || *news.NextPage != 3 {
		t.Errorf("news = %+v", news)
	}
	if want := "GET /api/v2/news/companies/000010?number=2&orderBy=latest&size=5"; !slices.Contains(requests, want) {
		t.Errorf("requests = %q, want %q", requests, want)
	}

	if _, err = call("quote_news", map[string]any{"symbol": "000010"}); err == nil {
		t.Error("a page that does not continue from page 1 must not pass") // the dummy always answers next=3
	}
	if want := "GET /api/v2/news/companies/000010?number=1&orderBy=latest&size=10"; !slices.Contains(requests, want) {
		t.Errorf("news defaults: requests = %q, want %q", requests, want)
	}

	if got, err = call("quote_filings", map[string]any{"symbol": "000010"}); err != nil || got.(domain.StockFilings).Items[0].Source != "KIND" {
		t.Errorf("filings = %+v, %v", got, err)
	}
	if want := "GET /api/v1/stock-detail/companies/000010/filings?number=1&size=20"; !slices.Contains(requests, want) {
		t.Errorf("filings defaults: requests = %q, want %q", requests, want)
	}

	if got, err = call("quote_target_price", map[string]any{"symbol": "000010"}); err != nil || got.(domain.StockTargetPrice).TargetPrice.Mean != 1500 {
		t.Errorf("target price = %+v, %v", got, err)
	}

	for _, args := range []map[string]any{
		{"symbol": "000010", "page": 0},
		{"symbol": "000010", "size": 21},
	} {
		for _, id := range []string{"quote_news", "quote_filings"} {
			_, err := call(id, args)
			if !errors.Is(err, ErrInvalidInput) || strings.Contains(err.Error(), "--") || len(requests) != 0 {
				t.Errorf("%s %v: error = %v, requests = %q", id, args, err, requests)
			}
		}
	}
	for _, id := range []string{"quote_news", "quote_filings", "quote_target_price"} {
		if _, err := call(id, map[string]any{"symbol": "US20220809012"}); err == nil || len(requests) != 0 {
			t.Errorf("%s: a foreign stock must be refused before any request: %v %q", id, err, requests)
		}
	}
}
