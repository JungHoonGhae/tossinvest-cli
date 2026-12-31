package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
)

// Per-stock news, filings and analyst target prices (종목 상세 → 뉴스·공시·애널리스트).
//
// The contract was read once each for a Korean stock on 2026-12-31. US stocks
// were never observed, so they are refused instead of being guessed at.

const (
	DefaultStockNewsSize    = 10
	DefaultStockFilingsSize = 20
	// MaxStockListSize is the largest page the Toss web app itself asks for.
	MaxStockListSize = 20
)

var (
	koreanProductCode = regexp.MustCompile(`^A[0-9][0-9A-Z]{5}$`)
	companyCodeShape  = regexp.MustCompile(`^[0-9A-Za-z-]{1,32}$`)
	// DART filing IDs end in the 14-digit receipt number its viewer takes. KIND
	// IDs carry a shorter internal number that maps to no public address.
	dartFilingID = regexp.MustCompile(`^DART:.*-([0-9]{14})$`)
)

// ValidateStockListPage checks page and size before any request is made.
func ValidateStockListPage(page, size int) error {
	if page < 1 {
		return fmt.Errorf("--page must be 1 or greater")
	}
	if size < 1 || size > MaxStockListSize {
		return fmt.Errorf("--size must be between 1 and %d", MaxStockListSize)
	}
	return nil
}

func (c *Client) koreanStockCode(ctx context.Context, symbol string) (string, error) {
	if err := c.requireSession(); err != nil {
		return "", err
	}
	code, err := c.resolveProductCode(ctx, symbol)
	if err != nil {
		return "", err
	}
	if !koreanProductCode.MatchString(code) {
		return "", fmt.Errorf("종목별 뉴스·공시·목표가는 국내 종목만 지원합니다 (해외 종목은 응답을 확인하지 못했습니다): %s", symbol)
	}
	return code, nil
}

type stockCompany struct {
	productCode, name, companyCode string
}

// stockCompany looks up the company behind a stock: preferred shares have their
// own product code but share the common stock's company code.
func (c *Client) stockCompany(ctx context.Context, symbol string) (stockCompany, error) {
	code, err := c.koreanStockCode(ctx, symbol)
	if err != nil {
		return stockCompany{}, err
	}
	data, err := c.resultJSON(ctx, c.infoBaseURL+"/api/v2/stock-infos/"+code)
	if err != nil {
		return stockCompany{}, err
	}
	var info struct {
		Name        string `json:"name"`
		CompanyCode string `json:"companyCode"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return stockCompany{}, fmt.Errorf("invalid stock info: %w", err)
	}
	if info.CompanyCode == "" {
		return stockCompany{}, fmt.Errorf("회사 정보가 없는 종목이라 뉴스와 공시를 조회할 수 없습니다: %s", symbol)
	}
	if !companyCodeShape.MatchString(info.CompanyCode) {
		return stockCompany{}, fmt.Errorf("stock info has an unexpected company code")
	}
	return stockCompany{productCode: code, name: info.Name, companyCode: info.CompanyCode}, nil
}

// stockListPage fetches one numbered page and rejects a response whose shape or
// page state no longer matches, so drift never reads as "no news".
func stockListPage[T any](ctx context.Context, c *Client, path string, query url.Values, page, size int) ([]T, domain.StockListPage, error) {
	state := domain.StockListPage{Page: page}
	query.Set("number", strconv.Itoa(page))
	query.Set("size", strconv.Itoa(size))
	data, err := c.resultJSON(ctx, c.infoBaseURL+path+"?"+query.Encode())
	if err != nil {
		return nil, state, err
	}
	var raw struct {
		Paging *struct {
			Number int `json:"number"`
		} `json:"pagingParam"`
		Body     []T   `json:"body"`
		LastPage *bool `json:"lastPage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, state, fmt.Errorf("invalid list response: %w", err)
	}
	if raw.Body == nil || raw.LastPage == nil {
		return nil, state, fmt.Errorf("list response is missing body or lastPage")
	}
	// Toss's own clients also stop at an empty page.
	if *raw.LastPage || len(raw.Body) == 0 {
		return raw.Body, state, nil
	}
	if raw.Paging == nil || raw.Paging.Number != page+1 {
		return nil, state, fmt.Errorf("list response does not continue from page %d", page)
	}
	state.NextPage = &raw.Paging.Number
	return raw.Body, state, nil
}

func validListTime(value string) bool {
	if _, err := time.Parse("2006-01-02T15:04:05", value); err == nil {
		return true
	}
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

// tossStockContentURL builds the address the web app uses to open one news
// article or filing on top of the stock page.
func tossStockContentURL(productCode, kind string, params any) (string, error) {
	encoded, err := json.Marshal(params)
	if err != nil {
		return "", err
	}

	query := url.Values{"menu": {kind}, "contentType": {kind}, "contentParams": {string(encoded)}}
	return defaultWebBaseURL + "/stocks/" + productCode + "/news?" + query.Encode(), nil
}

// GetStockNews returns one page of a Korean company's headlines, newest first.
func (c *Client) GetStockNews(ctx context.Context, symbol string, page, size int) (domain.StockNews, error) {
	if err := ValidateStockListPage(page, size); err != nil {
		return domain.StockNews{}, err
	}
	company, err := c.stockCompany(ctx, symbol)
	if err != nil {
		return domain.StockNews{}, err
	}
	type newsRaw struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Source *struct {
			Name string `json:"name"`
		} `json:"source"`
		CreatedAt string `json:"createdAt"`
	}
	rows, state, err := stockListPage[newsRaw](ctx, c, "/api/v2/news/companies/"+company.companyCode, url.Values{"orderBy": {"latest"}}, page, size)
	if err != nil {
		return domain.StockNews{}, fmt.Errorf("stock news: %w", err)
	}
	out := domain.StockNews{
		ProductCode: company.productCode, Name: company.name, CompanyCode: company.companyCode,
		StockListPage: state, Items: make([]domain.StockNewsItem, 0, len(rows)), FetchedAt: time.Now().UTC(),
	}
	for _, r := range rows {
		if r.ID == "" || strings.TrimSpace(r.Title) == "" || !validListTime(r.CreatedAt) {
			return domain.StockNews{}, fmt.Errorf("stock news: item is missing its id, title or time")
		}
		link, err := tossStockContentURL(company.productCode, "news", map[string]string{"id": r.ID})
		if err != nil {
			return domain.StockNews{}, err
		}
		item := domain.StockNewsItem{ID: r.ID, Title: r.Title, CreatedAt: r.CreatedAt, URL: link}
		if r.Source != nil {
			if r.Source.Name == "" {
				return domain.StockNews{}, fmt.Errorf("stock news: source is missing its name")
			}
			item.Source = &r.Source.Name
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// GetStockFilings returns one page of a Korean company's DART and KIND filings.
func (c *Client) GetStockFilings(ctx context.Context, symbol string, page, size int) (domain.StockFilings, error) {
	if err := ValidateStockListPage(page, size); err != nil {
		return domain.StockFilings{}, err
	}
	company, err := c.stockCompany(ctx, symbol)
	if err != nil {
		return domain.StockFilings{}, err
	}
	type filingRaw struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		Summary     string `json:"summary"`
		CompanyCode string `json:"companyCode"`
		ReportItem  string `json:"reportItem"`
		CreatedAt   string `json:"createdAt"`
	}
	rows, state, err := stockListPage[filingRaw](ctx, c, "/api/v1/stock-detail/companies/"+company.companyCode+"/filings", url.Values{}, page, size)
	if err != nil {
		return domain.StockFilings{}, fmt.Errorf("stock filings: %w", err)
	}
	out := domain.StockFilings{
		ProductCode: company.productCode, Name: company.name, CompanyCode: company.companyCode,
		StockListPage: state, Items: make([]domain.StockFiling, 0, len(rows)), FetchedAt: time.Now().UTC(),
	}
	for _, r := range rows {
		source, _, ok := strings.Cut(r.ID, ":")
		if !ok || source == "" || strings.TrimSpace(r.Title) == "" || !validListTime(r.CreatedAt) {
			return domain.StockFilings{}, fmt.Errorf("stock filings: item is missing its id, title or time")
		}
		if r.CompanyCode != company.companyCode {
			return domain.StockFilings{}, fmt.Errorf("stock filings: item belongs to another company")
		}
		link, err := tossStockContentURL(company.productCode, "disclosure", struct {
			ID          string `json:"id"`
			ReportItem  string `json:"reportItem"`
			CompanyCode string `json:"companyCode"`
		}{r.ID, r.ReportItem, r.CompanyCode})
		if err != nil {
			return domain.StockFilings{}, err
		}
		item := domain.StockFiling{ID: r.ID, Title: r.Title, Summary: r.Summary, Source: source, CreatedAt: r.CreatedAt, URL: link}
		if m := dartFilingID.FindStringSubmatch(r.ID); m != nil {
			original := "https://dart.fss.or.kr/dsaf001/main.do?rcpNo=" + m[1]
			item.OriginalURL = &original
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// GetStockTargetPrice returns the analysts' one-year target price range for a
// Korean stock. These are brokerage opinions, not a recommendation.
func (c *Client) GetStockTargetPrice(ctx context.Context, symbol string) (domain.StockTargetPrice, error) {
	code, err := c.koreanStockCode(ctx, symbol)
	if err != nil {
		return domain.StockTargetPrice{}, err
	}
	data, err := c.resultJSON(ctx, c.infoBaseURL+"/api/v2/stock-infos/consensus/"+code)
	if err != nil {
		return domain.StockTargetPrice{}, err
	}
	out, err := parseTargetPrice(code, data)
	if err != nil {
		return domain.StockTargetPrice{}, fmt.Errorf("target price: %w", err)
	}
	return out, nil
}

func parseTargetPrice(code string, data json.RawMessage) (domain.StockTargetPrice, error) {
	out := domain.StockTargetPrice{ProductCode: code, FetchedAt: time.Now().UTC()}
	var raw struct {
		// RawMessage keeps "field gone" (nil) apart from "no coverage" (null).
		TargetPrice     json.RawMessage `json:"targetPrice"`
		PointDate       string          `json:"pointDate"`
		PastClosePrices []struct {
			Price *float64 `json:"price"`
			Date  string   `json:"date"`
		} `json:"pastClosePrices"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return out, fmt.Errorf("invalid response: %w", err)
	}
	if raw.TargetPrice == nil {
		return out, fmt.Errorf("response is missing targetPrice")
	}
	if string(raw.TargetPrice) == "null" {
		return out, nil
	}
	var target struct {
		StockCode string          `json:"stockCode"`
		Mean      json.RawMessage `json:"mean"`
		High      *float64        `json:"high"`
		Low       *float64        `json:"low"`
		Currency  string          `json:"currency"`
	}
	if err := json.Unmarshal(raw.TargetPrice, &target); err != nil {
		return out, fmt.Errorf("invalid response: %w", err)
	}
	if target.StockCode != code {
		return out, fmt.Errorf("response is for another stock")
	}
	if target.Mean == nil {
		return out, fmt.Errorf("response is missing the mean target")
	}
	if string(target.Mean) == "null" {
		return out, nil
	}
	price := domain.TargetPrice{High: target.High, Low: target.Low, Currency: target.Currency, AsOf: raw.PointDate}
	if err := json.Unmarshal(target.Mean, &price.Mean); err != nil {
		return out, fmt.Errorf("invalid response: %w", err)
	}
	if price.Mean <= 0 || (price.High != nil && *price.High < price.Mean) || (price.Low != nil && (*price.Low <= 0 || *price.Low > price.Mean)) {
		return out, fmt.Errorf("target range is inconsistent")
	}
	if _, err := time.Parse(time.DateOnly, price.AsOf); err != nil || price.Currency == "" {
		return out, fmt.Errorf("response is missing its date or currency")
	}
	for _, p := range raw.PastClosePrices {
		if _, err := time.Parse(time.DateOnly, p.Date); err != nil {
			return out, fmt.Errorf("past close has an invalid date")
		}
		if p.Price == nil || *p.Price <= 0 || (price.LastCloseDate != nil && p.Date <= *price.LastCloseDate) {
			continue
		}
		closePrice, date, gap := *p.Price, p.Date, price.Mean / *p.Price - 1
		price.LastClose, price.LastCloseDate, price.MeanGapRate = &closePrice, &date, &gap
	}
	out.TargetPrice = &price
	return out, nil
}
