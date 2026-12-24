package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

// runOfficialOrders runs `orders official` with only a dummy official key: there
// is no web session, and any request outside the Open API fails the test.
func runOfficialOrders(t *testing.T, handler func(url.Values) (int, string), args ...string) (string, string, error) {
	t.Helper()
	t.Setenv("TOSSCTL_OPENAPI_KEY", "dummy-key")
	t.Setenv("TOSSCTL_OPENAPI_SECRET", "dummy-secret")

	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "openapi.tossinvest.com" {
			t.Errorf("unexpected request outside the Open API: %s", r.URL)
			return nil, fmt.Errorf("blocked host %s", r.URL.Host)
		}
		switch r.URL.Path {
		case "/oauth2/token":
			return jsonResponse(r, 200, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`), nil
		case "/api/v1/accounts":
			return jsonResponse(r, 200, `{"result":[{"accountNo":"00000000000","accountSeq":1,"accountType":"BROKERAGE"}]}`), nil
		case "/api/v1/orders":
			if r.Method != http.MethodGet {
				t.Errorf("method = %s, want GET", r.Method)
			}
			status, body := handler(r.URL.Query())
			return jsonResponse(r, status, body), nil
		}
		t.Errorf("unexpected Open API path %s", r.URL.Path)
		return jsonResponse(r, 404, `{}`), nil
	})

	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{"--config-dir", t.TempDir(), "orders", "official"}, args...))
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func officialOrderJSON(id, status string) string {
	return fmt.Sprintf(`{"orderId":%q,"symbol":"DUMMY","side":"BUY","orderType":"LIMIT","timeInForce":"DAY","status":%q,"quantity":"3","price":"12.34","currency":"USD","orderedAt":"2026-01-02T09:30:00+09:00","canceledAt":null,"orderAmount":null,"execution":{"filledQuantity":"1","averageFilledPrice":"12.3","filledAmount":null,"commission":null,"tax":null,"filledAt":null,"settlementDate":null}}`, id, status)
}

func officialOrderPage(next string, orders ...string) string {
	cursor, hasNext := "null", "false"
	if next != "" {
		cursor, hasNext = fmt.Sprintf("%q", next), "true"
	}
	return fmt.Sprintf(`{"result":{"orders":[%s],"nextCursor":%s,"hasNext":%s}}`, strings.Join(orders, ","), cursor, hasNext)
}

func TestOrdersOfficialShowsEveryStatusVerbatim(t *testing.T) {
	groups := map[string][]string{
		"OPEN":   {"PENDING", "PARTIAL_FILLED", "PENDING_CANCEL", "PENDING_REPLACE"},
		"CLOSED": {"FILLED", "CANCELED", "REJECTED", "REPLACED", "CANCEL_REJECTED", "REPLACE_REJECTED", "PARTIAL_FILLED"},
	}
	for group, statuses := range groups {
		for _, format := range []string{"table", "json", "csv"} {
			t.Run(group+"/"+format, func(t *testing.T) {
				var rows []string
				for i, status := range statuses {
					rows = append(rows, officialOrderJSON(fmt.Sprintf("order-%d", i), status))
				}
				out, _, err := runOfficialOrders(t, func(q url.Values) (int, string) {
					if q.Get("status") != group {
						t.Errorf("status query = %q, want %q", q.Get("status"), group)
					}
					return 200, officialOrderPage("", rows...)
				}, "--status", strings.ToLower(group), "--output", format)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]string{}
				switch format {
				case "json":
					var page struct {
						Orders []struct{ ID, Status string } `json:"orders"`
					}
					if err := json.Unmarshal([]byte(out), &page); err != nil {
						t.Fatal(err)
					}
					for _, o := range page.Orders {
						got[o.ID] = o.Status
					}
				case "csv":
					records, err := csv.NewReader(strings.NewReader(out)).ReadAll()
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range records[1:] {
						got[r[0]] = r[3]
					}
				case "table":
					for _, line := range strings.Split(out, "\n") {
						fields := strings.Fields(line)
						if len(fields) > 4 && strings.HasPrefix(fields[len(fields)-1], "order-") {
							got[fields[len(fields)-1]] = fields[3]
						}
					}
				}
				for i, want := range statuses {
					if id := fmt.Sprintf("order-%d", i); got[id] != want {
						t.Errorf("%s status = %q, want %q\n%s", id, got[id], want, out)
					}
				}
			})
		}
	}
}

func TestOrdersOfficialDefaultsToOpenAndForwardsFilters(t *testing.T) {
	_, _, err := runOfficialOrders(t, func(q url.Values) (int, string) {
		if q.Encode() != "status=OPEN" {
			t.Errorf("default query = %q, want status=OPEN", q.Encode())
		}
		return 200, officialOrderPage("")
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = runOfficialOrders(t, func(q url.Values) (int, string) {
		want := "cursor=C-1&from=2026-01-01&limit=2&status=CLOSED&symbol=DUMMY&to=2026-01-31"
		if q.Encode() != want {
			t.Errorf("query = %q, want %q", q.Encode(), want)
		}
		return 200, officialOrderPage("")
	}, "--status", "CLOSED", "--symbol", "DUMMY", "--from", "2026-01-01", "--to", "2026-01-31", "--limit", "2", "--cursor", "C-1")
	if err != nil {
		t.Fatal(err)
	}
}

func TestOrdersOfficialPaging(t *testing.T) {
	pages := func(q url.Values) (int, string) {
		if q.Get("cursor") == "C-2" {
			return 200, officialOrderPage("", officialOrderJSON("order-b", "CANCELED"))
		}
		return 200, officialOrderPage("C-2", officialOrderJSON("order-a", "FILLED"))
	}
	out, _, err := runOfficialOrders(t, pages, "--status", "CLOSED")
	if err != nil || !strings.Contains(out, "order-a") || !strings.Contains(out, "--cursor C-2") {
		t.Fatalf("first page must name the next cursor: %v\n%s", err, out)
	}
	out, _, err = runOfficialOrders(t, pages, "--status", "CLOSED", "--cursor", "C-2")
	if err != nil || !strings.Contains(out, "order-b") || strings.Contains(out, "--cursor") {
		t.Fatalf("last page must not offer a cursor: %v\n%s", err, out)
	}
	// CSV rows have no place for the cursor; it must not vanish silently.
	out, stderr, err := runOfficialOrders(t, pages, "--status", "CLOSED", "--output", "csv")
	if err != nil || strings.Contains(out, "C-2") || !strings.Contains(stderr, "--cursor C-2") {
		t.Fatalf("csv must report the next page on stderr: %v\nstdout=%s\nstderr=%s", err, out, stderr)
	}
	out, _, err = runOfficialOrders(t, pages, "--status", "CLOSED", "--output", "json")
	if err != nil || !strings.Contains(out, `"next_cursor": "C-2"`) || !strings.Contains(out, `"has_next": true`) {
		t.Fatalf("json must carry paging: %v\n%s", err, out)
	}
}

func TestOrdersOfficialEmptyListWarnsAboutUnlistedTypes(t *testing.T) {
	empty := func(url.Values) (int, string) { return 200, officialOrderPage("") }
	out, _, err := runOfficialOrders(t, empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "No matching orders") || !strings.Contains(out, "closing-price orders are not listed") {
		t.Errorf("an empty list must not read as proof that no order exists:\n%s", out)
	}
	out, _, err = runOfficialOrders(t, empty, "--output", "json")
	if err != nil || !strings.Contains(out, `"orders": []`) {
		t.Errorf("empty json: %v\n%s", err, out)
	}
}

func TestOrdersOfficialWithoutKeyReturnsLoginHint(t *testing.T) {
	t.Setenv("TOSSCTL_OPENAPI_KEY", "")
	t.Setenv("TOSSCTL_OPENAPI_SECRET", "")
	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--config-dir", t.TempDir(), "orders", "official"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "tossctl openapi login") {
		t.Fatalf("want an openapi login hint, got %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestOrdersOfficialFailureNeverLooksEmptyOrFallsBack(t *testing.T) {
	for name, resp := range map[string]struct {
		status int
		body   string
	}{
		"server error":   {500, `{"error":{"code":"internal","message":"dummy failure"}}`},
		"bad request":    {400, `{"error":{"code":"invalid-request","message":"dummy failure"}}`},
		"missing orders": {200, `{"result":{"nextCursor":null,"hasNext":false}}`},
		"null orders":    {200, `{"result":{"orders":null,"nextCursor":null,"hasNext":false}}`},
	} {
		t.Run(name, func(t *testing.T) {
			out, _, err := runOfficialOrders(t, func(url.Values) (int, string) { return resp.status, resp.body })
			if err == nil {
				t.Fatalf("want an error, got output:\n%s", out)
			}
			if out != "" {
				t.Errorf("failed read wrote stdout: %q", out)
			}
		})
	}
}

func TestOrdersOfficialRejectsBadFlagsBeforeRequest(t *testing.T) {
	for _, args := range [][]string{{"--status", "FILLED"}, {"--status", ""}, {"--limit", "101"}, {"--limit", "-1"}} {
		_, _, err := runOfficialOrders(t, func(url.Values) (int, string) {
			t.Errorf("%v reached the server", args)
			return 200, officialOrderPage("")
		}, args...)
		if err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
}

func TestOrdersOfficialTableKeepsUSDCentsAndMarketPrice(t *testing.T) {
	market := strings.Replace(officialOrderJSON("order-m", "FILLED"), `"price":"12.34"`, `"price":null`, 1)
	out, _, err := runOfficialOrders(t, func(url.Values) (int, string) {
		return 200, officialOrderPage("", officialOrderJSON("order-l", "FILLED"), market)
	}, "--status", "CLOSED")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "order-l") && (!strings.Contains(line, "12.34") || !strings.Contains(line, "USD")) {
			t.Errorf("limit row lost its price or currency: %s", line)
		}
		if f := strings.Fields(line); strings.Contains(line, "order-m") && f[6] != "-" {
			t.Errorf("a market order has no price, got %q: %s", f[6], line)
		}
	}
}
