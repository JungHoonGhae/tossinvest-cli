package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

const (
	infoPath      = "/api/v2/stock-infos/A000010"
	newsPath      = "/api/v2/news/companies/000011"
	filingsPath   = "/api/v1/stock-detail/companies/000011/filings"
	consensusPath = "/api/v2/stock-infos/consensus/A000010"
	companyJSON   = `{"result":{"name":"더미전자우","companyCode":"000011"}}`
)

// fakeInfo serves dummy bodies by path; anything else fails the test, so no
// request can reach a real host unnoticed.
func fakeInfo(t *testing.T, bodies map[string]string) (*Client, *[]string) {
	t.Helper()
	calls := &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, r.Method+" "+r.URL.RequestURI())
		body, ok := bodies[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return New(Config{HTTPClient: server.Client(), APIBaseURL: server.URL, InfoBaseURL: server.URL, CertBaseURL: server.URL,
		Session: &session.Session{Cookies: map[string]string{"SESSION": "dummy"}}}), calls
}

func TestGetStockNewsUsesCompanyCodeAndPages(t *testing.T) {
	c, calls := fakeInfo(t, map[string]string{infoPath: companyJSON, newsPath: `{"result":{"pagingParam":{"number":3,"size":2,"key":null},"lastPage":false,"body":[
		{"id":"dummy_1","title":"더미 제목","contentText":"본문 금지","source":{"code":"d","name":"더미일보"},"createdAt":"2026-01-02T03:04:05"},
		{"id":"dummy_2","title":"더미 둘","source":null,"createdAt":"2026-01-02T03:04:05"}]}}`})
	got, err := c.GetStockNews(context.Background(), "000010", 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := "GET " + newsPath + "?number=2&orderBy=latest&size=2"; len(*calls) != 2 || (*calls)[1] != want {
		t.Fatalf("calls = %v, want %s", *calls, want)
	}
	if got.CompanyCode != "000011" || got.Page != 2 || got.NextPage == nil || *got.NextPage != 3 || len(got.Items) != 2 {
		t.Fatalf("news = %+v", got)
	}
	if got.Items[0].Source == nil || *got.Items[0].Source != "더미일보" || got.Items[1].Source != nil {
		t.Fatalf("sources = %+v", got.Items)
	}
	if want := "https://www.tossinvest.com/stocks/A000010/news?contentParams=%7B%22id%22%3A%22dummy_1%22%7D&contentType=news&menu=news"; got.Items[0].URL != want {
		t.Fatalf("url = %s", got.Items[0].URL)
	}
}

func TestGetStockFilingsLinksOriginals(t *testing.T) {
	c, _ := fakeInfo(t, map[string]string{infoPath: companyJSON, filingsPath: `{"result":{"pagingParam":{"number":2,"size":20,"key":null},"lastPage":true,"body":[
		{"id":"DART:A:000011-20260102000001","title":"더미 보고서","summary":"요약","companyCode":"000011","reportItem":"1.2.3","createdAt":"2026-01-02T00:00:00"},
		{"id":"KIND:1:000011-1234567890","title":"더미 공시","summary":"","companyCode":"000011","reportItem":"","createdAt":"2026-01-01T00:00:00"}]}}`})
	got, err := c.GetStockFilings(context.Background(), "000010", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	if got.NextPage != nil || len(got.Items) != 2 {
		t.Fatalf("filings = %+v", got)
	}
	dart, kind := got.Items[0], got.Items[1]
	if dart.Source != "DART" || dart.OriginalURL == nil || *dart.OriginalURL != "https://dart.fss.or.kr/dsaf001/main.do?rcpNo=20260102000001" {
		t.Fatalf("dart = %+v", dart)
	}
	if kind.Source != "KIND" || kind.OriginalURL != nil || !strings.Contains(kind.URL, "contentType=disclosure") || !strings.Contains(kind.URL, "KIND%3A1%3A000011-1234567890") {
		t.Fatalf("kind = %+v", kind)
	}
}

func TestStockListsEmptyPageIsNotAnError(t *testing.T) {
	empty := `{"result":{"pagingParam":{"number":2,"size":20,"key":null},"lastPage":true,"body":[]}}`
	c, _ := fakeInfo(t, map[string]string{infoPath: companyJSON, newsPath: empty, filingsPath: empty})
	news, err := c.GetStockNews(context.Background(), "000010", 1, 10)
	if err != nil || news.Items == nil || len(news.Items) != 0 || news.NextPage != nil {
		t.Fatalf("news = %+v, %v", news, err)
	}
	filings, err := c.GetStockFilings(context.Background(), "000010", 1, 10)
	if err != nil || filings.Items == nil || len(filings.Items) != 0 {
		t.Fatalf("filings = %+v, %v", filings, err)
	}
}

func TestStockListsRejectChangedResponses(t *testing.T) {
	item := `{"id":"DART:A:000011-20260102000001","title":"t","companyCode":"000011","createdAt":"2026-01-02T00:00:00"}`
	page := func(rest string) string {
		return `{"result":{"pagingParam":{"number":2},"lastPage":true,` + rest + `}}`
	}
	for name, body := range map[string]string{
		"no result":        `{}`,
		"null result":      `{"result":null}`,
		"renamed body":     page(`"items":[]`),
		"null body":        page(`"body":null`),
		"no lastPage":      `{"result":{"pagingParam":{"number":2},"body":[` + item + `]}}`,
		"page not honored": `{"result":{"pagingParam":{"number":1},"lastPage":false,"body":[` + item + `]}}`,
		"no paging":        `{"result":{"lastPage":false,"body":[` + item + `]}}`,
		"null item":        page(`"body":[null]`),
		"empty title":      page(`"body":[` + strings.Replace(item, `"t"`, `""`, 1) + `]`),
		"numeric title":    page(`"body":[` + strings.Replace(item, `"t"`, `1`, 1) + `]`),
		"renamed time":     page(`"body":[` + strings.Replace(item, "createdAt", "publishedAt", 1) + `]`),
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := fakeInfo(t, map[string]string{infoPath: companyJSON, newsPath: body, filingsPath: body})
			if got, err := c.GetStockNews(context.Background(), "000010", 1, 10); err == nil {
				t.Errorf("news accepted: %+v", got)
			}
			if got, err := c.GetStockFilings(context.Background(), "000010", 1, 10); err == nil {
				t.Errorf("filings accepted: %+v", got)
			}
		})
	}
	other := page(`"body":[` + strings.Replace(item, `"companyCode":"000011"`, `"companyCode":"000099"`, 1) + `]`)
	c, _ := fakeInfo(t, map[string]string{infoPath: companyJSON, filingsPath: other})
	if _, err := c.GetStockFilings(context.Background(), "000010", 1, 10); err == nil {
		t.Error("another company's filing accepted")
	}
}

func TestStockResearchWithoutCompanyCodeFails(t *testing.T) {
	for _, body := range []string{`{"result":{"name":"더미 ETF","companyCode":null}}`, `{"result":{"companyCode":"../x"}}`} {
		c, _ := fakeInfo(t, map[string]string{infoPath: body})
		if _, err := c.GetStockNews(context.Background(), "000010", 1, 10); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestStockResearchRefusesForeignStocks(t *testing.T) {
	c, calls := fakeInfo(t, nil)
	ctx := context.Background()
	_, newsErr := c.GetStockNews(ctx, "US19990101001", 1, 10)
	_, filingsErr := c.GetStockFilings(ctx, "US19990101001", 1, 10)
	_, targetErr := c.GetStockTargetPrice(ctx, "US19990101001")
	for _, err := range []error{newsErr, filingsErr, targetErr} {
		if err == nil || !strings.Contains(err.Error(), "국내 종목만") {
			t.Errorf("err = %v", err)
		}
	}
	if len(*calls) != 0 {
		t.Errorf("requests sent: %v", *calls)
	}
}

func TestStockResearchRequiresSessionBeforeRequests(t *testing.T) {
	c, calls := fakeInfo(t, nil)
	c.session = nil
	if _, err := c.GetStockTargetPrice(context.Background(), "000010"); !IsAuthError(err) {
		t.Errorf("err = %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("requests sent: %v", *calls)
	}
}

func TestGetStockTargetPrice(t *testing.T) {
	c, _ := fakeInfo(t, map[string]string{consensusPath: `{"result":{"targetPrice":{"stockCode":"A000010","mean":1500.0,"high":2000.0,"low":1100.0,"currency":"KRW"},
		"pointDate":"2026-01-03","pastClosePrices":[{"price":1000.0,"date":"2026-01-02"},{"price":900.0,"date":"2025-12-02"},{"price":null,"date":"2026-01-03"}]}}`})
	got, err := c.GetStockTargetPrice(context.Background(), "000010")
	if err != nil {
		t.Fatal(err)
	}
	p := got.TargetPrice
	if p == nil || p.Mean != 1500 || *p.High != 2000 || *p.Low != 1100 || *p.LastClose != 1000 || *p.LastCloseDate != "2026-01-02" || *p.MeanGapRate != 0.5 {
		t.Fatalf("target = %+v", p)
	}
}

func TestTargetPriceMissingCoverageAndDrift(t *testing.T) {
	for _, body := range []string{`{"targetPrice":null}`, `{"targetPrice":{"stockCode":"A000010","mean":null}}`} {
		if got, err := parseTargetPrice("A000010", []byte(body)); err != nil || got.TargetPrice != nil {
			t.Errorf("%s: %+v, %v", body, got, err)
		}
	}
	valid := `{"targetPrice":{"stockCode":"A000010","mean":2,"high":3,"low":1,"currency":"KRW"},"pointDate":"2026-01-03","pastClosePrices":[]}`
	if got, err := parseTargetPrice("A000010", []byte(valid)); err != nil || got.TargetPrice == nil || got.TargetPrice.MeanGapRate != nil {
		t.Fatalf("valid: %+v, %v", got, err)
	}
	for name, change := range map[string][2]string{
		"renamed object": {`"targetPrice"`, `"target"`},
		"renamed mean":   {`"mean"`, `"average"`},
		"text mean":      {`"mean":2`, `"mean":"2"`},
		"zero mean":      {`"mean":2`, `"mean":0`},
		"other stock":    {`A000010`, `A000099`},
		"range":          {`"high":3`, `"high":1`},
		"no currency":    {`"KRW"`, `""`},
		"no date":        {`"pointDate"`, `"date"`},
	} {
		if got, err := parseTargetPrice("A000010", []byte(strings.Replace(valid, change[0], change[1], 1))); err == nil {
			t.Errorf("%s accepted: %+v", name, got.TargetPrice)
		}
	}
}
