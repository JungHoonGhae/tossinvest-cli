package domain

import "time"

// StockListPage is the page state shared by the per-stock news and filing lists.
type StockListPage struct {
	Page     int  `json:"page"`
	NextPage *int `json:"next_page"` // null on the last page
}

// StockNews is one page of headlines linked to a company. Article bodies are
// deliberately not carried; URL opens the article on Toss Securities.
type StockNews struct {
	ProductCode string `json:"product_code"`
	Name        string `json:"name"`
	CompanyCode string `json:"company_code"`
	StockListPage
	Items     []StockNewsItem `json:"items"`
	FetchedAt time.Time       `json:"fetched_at"`
}

type StockNewsItem struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Source    *string `json:"source"`     // publisher; null when Toss names none
	CreatedAt string  `json:"created_at"` // as sent by Toss, without a time zone
	URL       string  `json:"url"`
}

// StockFilings is one page of a company's regulatory filings.
type StockFilings struct {
	ProductCode string `json:"product_code"`
	Name        string `json:"name"`
	CompanyCode string `json:"company_code"`
	StockListPage
	Items     []StockFiling `json:"items"`
	FetchedAt time.Time     `json:"fetched_at"`
}

type StockFiling struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Summary     string  `json:"summary"`
	Source      string  `json:"source"`       // DART or KIND, from the filing ID
	CreatedAt   string  `json:"created_at"`   // as sent by Toss, without a time zone
	URL         string  `json:"url"`          // the filing on Toss Securities
	OriginalURL *string `json:"original_url"` // DART viewer; null when the ID holds no DART receipt number
}

// StockTargetPrice is the analysts' one-year target price. TargetPrice is nil
// when no analyst covers the stock, which is not the same as a zero target.
type StockTargetPrice struct {
	ProductCode string       `json:"product_code"`
	TargetPrice *TargetPrice `json:"target_price"`
	FetchedAt   time.Time    `json:"fetched_at"`
}

type TargetPrice struct {
	Mean     float64  `json:"mean"`
	High     *float64 `json:"high"`
	Low      *float64 `json:"low"`
	Currency string   `json:"currency"`
	AsOf     string   `json:"as_of"`
	// LastClose is the newest close sent with the targets, not a live quote.
	LastClose     *float64 `json:"last_close"`
	LastCloseDate *string  `json:"last_close_date"`
	MeanGapRate   *float64 `json:"mean_gap_rate"` // mean / last_close - 1
}
