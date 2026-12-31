// Package monitor runs schema-invariant probes against the read-only Toss
// endpoints the CLI depends on, so that breaking server-side changes (like
// the body-contract change in #29) are caught by a cron job before users
// hit them.
//
// The checks are intentionally narrow: status 200 + a single critical
// JSON path with the expected JSON type. Schema flexibility on non-critical
// fields is allowed so Toss adding new fields does not trip alerts.
package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	tossclient "github.com/JungHoonGhae/tossinvest-cli/internal/client"
	"github.com/JungHoonGhae/tossinvest-cli/internal/ops"
	"github.com/JungHoonGhae/tossinvest-cli/internal/session"
)

// Probe describes one endpoint to validate.
type Probe struct {
	Name                 string
	Method               string
	URL                  string
	Body                 string
	AccountScoped        bool
	WatchlistGroupScoped bool
	Check                func(status int, body []byte) error
}

// Result of one probe execution.
type Result struct {
	Probe    Probe
	OK       bool
	Skipped  bool // valid state made a state-dependent probe inapplicable
	Status   int
	Duration time.Duration
	Detail   string // failure or skip detail; empty on an ordinary pass
}

// Probes returns the read-only endpoints we monitor.
//
// Most probes are declared next to their operation in the internal/ops
// registry (an operation owns probes for all of its HTTP dependencies) and
// remainder are CLI-surface probes with no registry operation (quote/market
// commands that call the WTS client directly) and stay hand-listed below.
//
// Each probe's Check is a schema invariant — the smallest assertion that
// catches a contract change like #29 without false-positiving on Toss
// adding/removing unrelated fields.
func Probes(enabledExperiments ...string) []Probe {
	const (
		api  = "https://wts-api.tossinvest.com"
		info = "https://wts-info-api.tossinvest.com"
	)
	var out []Probe
	for _, spec := range ops.NewCatalog(enabledExperiments...).Probes() {
		out = append(out, Probe{Name: spec.Name, Method: spec.Method, URL: spec.URL, Body: spec.Body, AccountScoped: spec.AccountScoped, WatchlistGroupScoped: spec.WatchlistGroupScoped, Check: spec.Check})
	}
	// CLI-surface probes without a registry operation (covered by cmd quote/market).
	out = append(out,
		Probe{
			Name:   "quote-product-prices",
			Method: "GET",
			URL:    info + "/api/v1/product/stock-prices?meta=true&productCodes=A005930",
			Check: func(status int, body []byte) error {
				if err := expectStatus(status, 200); err != nil {
					return err
				}
				for _, field := range []struct{ path, typ string }{
					{"result", "array"},
					{"result.0.productCode", "string"},
					{"result.0.close", "number"},
					{"result.0.currency", "string"},
				} {
					if err := expectPath(body, field.path, field.typ); err != nil {
						return err
					}
				}
				return nil
			},
		},
		Probe{
			Name:   "quote-stock-infos",
			Method: "GET",
			URL:    info + "/api/v2/stock-infos/A005930",
			Check: func(status int, body []byte) error {
				if err := expectStatus(status, 200); err != nil {
					return err
				}
				if err := expectPath(body, "result.symbol", "string"); err != nil {
					return err
				}
				return expectPath(body, "result.currency", "string")
			},
		},
		Probe{
			Name:   "quote-trades",
			Method: "GET",
			URL:    info + "/api/v2/stock-prices/A005930/ticks?viewType=krx_all&investMode=krx&count=1",
			Check:  statusAndPath("result", "array"),
		},
		Probe{
			Name:   "quote-orderbook",
			Method: "GET",
			URL:    info + "/api/v3/stock-prices/A005930/quotes",
			Check:  statusAndPath("result.offerPrices", "array"),
		},
		Probe{
			Name:   "quote-price-limits",
			Method: "GET",
			URL:    info + "/api/v2/stock-prices/A005930/upper-lower",
			Check:  statusAndPath("result.upperLimit", "number"),
		},
		Probe{
			Name:   "market-trading-hours",
			Method: "GET",
			URL:    api + "/api/v2/system/trading-hours/integrated",
			Check:  statusAndPath("result.kr", "object"),
		},
		Probe{
			Name:   "quote-stock-news",
			Method: "GET",
			URL:    info + "/api/v2/news/companies/005930?number=1&size=10&orderBy=latest",
			Check:  stockListCheck,
		},
		Probe{
			Name:   "quote-stock-filings",
			Method: "GET",
			URL:    info + "/api/v1/stock-detail/companies/005930/filings?number=1&size=20",
			Check:  stockListCheck,
		},
		Probe{
			Name:   "quote-target-price",
			Method: "GET",
			URL:    info + "/api/v2/stock-infos/consensus/A005930",
			Check:  statusAndPath("result.targetPrice.mean", "number"),
		},
	)
	return out
}

// stockListCheck covers what `quote news` and `quote filings` need to read a page.
// Samsung Electronics always has both, so an empty first page is a failure too.
func stockListCheck(status int, body []byte) error {
	if err := expectStatus(status, 200); err != nil {
		return err
	}
	for _, field := range []struct{ path, typ string }{
		{"result.lastPage", "bool"},
		{"result.pagingParam.number", "number"},
		{"result.body.0.id", "string"},
		{"result.body.0.title", "string"},
		{"result.body.0.createdAt", "string"},
	} {
		if err := expectPath(body, field.path, field.typ); err != nil {
			return err
		}
	}
	return nil
}

func statusAndPath(path, typ string) func(int, []byte) error {
	return func(status int, body []byte) error {
		if err := expectStatus(status, 200); err != nil {
			return err
		}
		return expectPath(body, path, typ)
	}
}

// maxConcurrentProbes bounds how many probes hit Toss at once. The probes are
// independent read-only GETs/POSTs, so running them concurrently turns a
// worst-case ~N×10s sequential wall-clock into roughly one 10s window, which
// matters most for the daily-monitor cron. Kept modest to stay polite to the
// upstream and avoid tripping rate limits.
const maxConcurrentProbes = 8

// maxProbeBodyBytes caps a single probe response body (diagnostics only
// needs status + Check snippet; API payloads are KBs).
const maxProbeBodyBytes = 1 << 20

// Run executes all probes concurrently (bounded by maxConcurrentProbes) using
// the session for auth. Results are returned in probe order regardless of
// completion order, so output stays stable.
func Run(ctx context.Context, sess *session.Session, enabledExperiments ...string) []Result {
	return runProbes(ctx, sess, Probes(enabledExperiments...), &http.Client{})
}

// runProbes owns prerequisite resolution and execution. The HTTP client is an
// internal transport seam: tests exercise this same path without live sessions
// or replacing global transports. Callers still use Run's catalog and defaults.
func runProbes(ctx context.Context, sess *session.Session, probes []Probe, httpClient *http.Client) []Result {
	results := make([]Result, len(probes))
	accountListIndex := -1
	watchlistGroupsIndex := -1
	accountKey := ""
	var watchlistGroupID int64
	for i, probe := range probes {
		if probe.Name == "account-list" {
			accountListIndex = i
			var body []byte
			results[i], body = executeProbe(ctx, sess, probe, "", httpClient)
			if results[i].OK {
				accountKey = accountKeyFromList(body)
			}
			break
		}
	}
	for i, probe := range probes {
		if probe.Name != "watchlist-groups" {
			continue
		}
		watchlistGroupsIndex = i
		var body []byte
		results[i], body = executeProbe(ctx, sess, probe, "", httpClient)
		if results[i].OK {
			watchlistGroupID = watchlistGroupIDFromList(body)
		}
		break
	}

	sem := make(chan struct{}, maxConcurrentProbes)
	var wg sync.WaitGroup
	for i, p := range probes {
		if i == accountListIndex || i == watchlistGroupsIndex {
			continue
		}
		if err := ctx.Err(); err != nil {
			results[i] = Result{Probe: p, Detail: "context: " + err.Error()}
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			results[i] = Result{Probe: p, Detail: "context: " + ctx.Err().Error()}
			continue
		}
		wg.Add(1)
		go func(i int, p Probe) {
			defer wg.Done()
			defer func() { <-sem }()
			if p.AccountScoped && (accountListIndex < 0 || !results[accountListIndex].OK) {
				results[i] = Result{Probe: p, Detail: "blocked by account-list: prerequisite did not succeed"}
				return
			}
			if p.AccountScoped && accountKey == "" {
				results[i] = Result{Probe: p, Detail: "account-list did not return a primary account key"}
				return
			}
			if p.WatchlistGroupScoped {
				// Only a successful, schema-checked empty list makes this probe
				// inapplicable. A failed or missing prerequisite is not empty.
				if watchlistGroupsIndex < 0 || !results[watchlistGroupsIndex].OK {
					results[i] = Result{Probe: p, Detail: "blocked by watchlist-groups: prerequisite did not succeed"}
					return
				}
				if watchlistGroupID == 0 {
					results[i] = Result{Probe: p, Skipped: true, Detail: "not applicable: account has no watchlist folders"}
					return
				}
				p.URL = strings.ReplaceAll(p.URL, "{watchlistGroupId}", strconv.FormatInt(watchlistGroupID, 10))
			}
			// The folder endpoint echoes IDs; folder-scoped news returns a news
			// section instead. Scope substitution must not impose that wrapper.
			if p.Name == "watchlist-group" && p.WatchlistGroupScoped {
				baseCheck := p.Check
				p.Check = func(status int, body []byte) error {
					if err := baseCheck(status, body); err != nil {
						return err
					}
					if !watchlistGroupResponseContains(body, watchlistGroupID) {
						return fmt.Errorf("result.watchlists does not contain requested folder %d", watchlistGroupID)
					}
					return nil
				}
			}
			results[i], _ = executeProbe(ctx, sess, p, accountKey, httpClient)
		}(i, p)
	}
	wg.Wait()
	return results
}

func watchlistGroupResponseContains(body []byte, wanted int64) bool {
	var envelope struct {
		Result struct {
			Watchlists []struct {
				ID int64 `json:"id"`
			} `json:"watchlists"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	for _, group := range envelope.Result.Watchlists {
		if group.ID == wanted {
			return true
		}
	}
	return false
}

func watchlistGroupIDFromList(body []byte) int64 {
	var envelope struct {
		Result struct {
			Watchlists []struct {
				ID int64 `json:"id"`
			} `json:"watchlists"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.Result.Watchlists) == 0 {
		return 0
	}
	return envelope.Result.Watchlists[0].ID
}

func executeProbe(ctx context.Context, sess *session.Session, p Probe, accountKey string, httpClient *http.Client) (Result, []byte) {
	res := Result{Probe: p}
	if err := ctx.Err(); err != nil {
		res.Detail = "context: " + err.Error()
		return res, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var bodyReader io.Reader
	if p.Body != "" {
		bodyReader = strings.NewReader(p.Body)
	}
	req, err := http.NewRequestWithContext(reqCtx, p.Method, p.URL, bodyReader)
	if err != nil {
		res.Detail = "build request: " + err.Error()
		return res, nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", tossclient.DefaultBrowserUserAgent)
	req.Header.Set("Referer", "https://www.tossinvest.com/")
	req.Header.Set("Origin", "https://www.tossinvest.com")
	if p.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if sess != nil {
		for k, v := range sess.Cookies {
			req.AddCookie(&http.Cookie{Name: k, Value: v})
		}
		for k, v := range sess.Headers {
			req.Header.Set(k, v)
		}
	}
	if p.AccountScoped && accountKey != "" {
		req.Header.Set("accountKey", accountKey)
	}

	start := time.Now()
	resp, err := httpClient.Do(req)
	res.Duration = time.Since(start)
	if err != nil {
		res.Detail = "transport: " + err.Error()
		return res, nil
	}
	defer resp.Body.Close()
	// Cap the probe body: diagnostics only needs status + a snippet for
	// Check(); an unbounded read lets one pathological endpoint pin the
	// monitor. Oversize bodies fail the probe instead of truncating
	// silently into Check.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes+1))
	res.Status = resp.StatusCode
	if err != nil {
		res.Detail = "read response: " + err.Error()
		return res, nil
	}
	if int64(len(body)) > maxProbeBodyBytes {
		res.Detail = fmt.Sprintf("response exceeds %d bytes", maxProbeBodyBytes)
		return res, nil
	}
	if checkErr := p.Check(resp.StatusCode, body); checkErr != nil {
		res.Detail = checkErr.Error()
		return res, body
	}
	res.OK = true
	return res, body
}

func accountKeyFromList(body []byte) string {
	var envelope struct {
		Result struct {
			PrimaryKey  string `json:"primaryKey"`
			AccountList []struct {
				Key string `json:"key"`
			} `json:"accountList"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return ""
	}
	if key := strings.TrimSpace(envelope.Result.PrimaryKey); key != "" {
		return key
	}
	if len(envelope.Result.AccountList) > 0 {
		return strings.TrimSpace(envelope.Result.AccountList[0].Key)
	}
	return ""
}

// expectStatus / expectPath moved to internal/ops (probe specs live next to
// their operations there); kept as aliases for the hand-listed probes above
// and the package tests.
var (
	expectStatus = ops.ExpectStatus
	expectPath   = ops.ExpectPath
)
