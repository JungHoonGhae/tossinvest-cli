package monitor

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
)

var allowedHosts = []string{
	"wts-api.tossinvest.com",
	"wts-cert-api.tossinvest.com",
	"wts-info-api.tossinvest.com",
}

// readPosts are the only POST requests the monitor may send. Toss serves these
// lookups over POST; every order, transfer and settings change also uses a
// method other than GET, so anything not listed here is refused.
var readPosts = []string{
	"/api/v1/dashboard/all-accounts",
	"/api/v1/dashboard/common/stocks/mini-chart",
	"/api/v1/dashboard/wts/news",
	"/api/v1/dashboard/wts/overview/ai-signals",
	"/api/v1/profit/overview",
	"/api/v1/screener/filters/range",
	"/api/v2/dashboard/asset/sections/all",
	"/api/v2/dashboard/wts/overview/tics/1/stocks",
	"/api/v2/dashboard/wts/overview/tics/1/etfs",
	"/api/v2/search/stocks",
}

// calendarPost is the one listed read whose path carries a month.
var calendarPost = regexp.MustCompile(`^/api/v4/calendar/monthly/[0-9]{4}-[0-9]{2}$`)

func allowedRead(req *http.Request) bool {
	if req.URL.Scheme != "https" || !slices.Contains(allowedHosts, req.URL.Host) {
		return false
	}
	switch req.Method {
	case http.MethodGet:
		return true
	case http.MethodPost:
		return slices.Contains(readPosts, req.URL.Path) || calendarPost.MatchString(req.URL.Path)
	}
	return false
}

// readOnlyTransport refuses, before anything is sent, every request outside
// the read allowlist, including one a redirect leads to.
type readOnlyTransport struct{ base http.RoundTripper }

func (t readOnlyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !allowedRead(req) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, fmt.Errorf("blocked: %s %s is not an allowed read", req.Method, req.URL.Path)
	}
	return t.base.RoundTrip(req)
}
