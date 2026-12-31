package monitor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func mustShape(t *testing.T, body string) *Shape {
	t.Helper()
	s := shapeOf([]byte(body))
	if s == nil {
		t.Fatalf("no shape for %s", body)
	}
	return s
}

// describe renders changes as "path kind level" lines.
func describe(changes []Change) string {
	var lines []string
	for _, c := range changes {
		lines = append(lines, c.Path+" "+c.Kind+" "+c.Level)
	}
	return strings.Join(lines, "\n")
}

func TestCompareShapes(t *testing.T) {
	t.Parallel()
	const holdings = `{"result":{"total":10,"name":"a","ok":true,"items":[{"price":1,"memo":null},{"price":2,"memo":null}]}}`
	for _, tc := range []struct{ name, base, now, want string }{
		{"same", holdings, holdings, ""},
		{"other values", holdings, `{"result":{"total":0,"name":"b","ok":false,"items":[{"price":9,"memo":null}]}}`, ""},
		{"field added", holdings, `{"result":{"total":10,"name":"a","ok":true,"extra":{"x":1},"items":[{"price":1,"memo":"m","z":1}]}}`, ""},
		{"field removed", holdings, `{"result":{"name":"a","ok":true,"items":[{"price":1,"memo":null}]}}`, "result.total missing changed"},
		{"field removed inside a list", holdings, `{"result":{"total":10,"name":"a","ok":true,"items":[{"memo":null},{"memo":null}]}}`, "result.items[].price missing changed"},
		{"field removed from some items", holdings, `{"result":{"total":10,"name":"a","ok":true,"items":[{"price":1,"memo":null},{"memo":null}]}}`, "result.items[].price missing_in_some review"},
		{"always-null field removed", holdings, `{"result":{"total":10,"name":"a","ok":true,"items":[{"price":1}]}}`, "result.items[].memo missing review"},
		{"number to string", holdings, `{"result":{"total":"10","name":"a","ok":true,"items":[{"price":1,"memo":null}]}}`, "result.total type_changed changed"},
		{"list to object", holdings, `{"result":{"total":10,"name":"a","ok":true,"items":{"price":1}}}`, "result.items type_changed changed"},
		{"filled to null", holdings, `{"result":{"total":null,"name":"a","ok":true,"items":[{"price":1,"memo":null}]}}`, "result.total null review"},
		{"filled to empty string", holdings, `{"result":{"total":10,"name":"","ok":true,"items":[{"price":1,"memo":null}]}}`, "result.name empty review"},
		// 보유 종목이 없거나 장이 닫혀도 목록은 빈다. 고장으로 단정하지 않는다.
		{"list now empty", holdings, `{"result":{"total":10,"name":"a","ok":true,"items":[]}}`, "result.items empty review"},
		{"list was already empty", `{"result":{"items":[]}}`, `{"result":{"items":[]}}`, ""},
		{"list filled after an empty baseline", `{"result":{"items":[]}}`, holdings, ""},
		{"object now empty", `{"result":{"a":{"b":1}}}`, `{"result":{"a":{}}}`, "result.a empty review"},
		{"parent null reports once", holdings, `{"result":null}`, "result null review"},
		{"root changed", `[{"a":1}]`, `{"a":1}`, "$ type_changed changed"},
		{"map with other data keys", `{"result":{"A005930":{"price":1}}}`, `{"result":{"A000660":{"price":1}}}`, ""},
		{"change below a data key", `{"result":{"A005930":{"price":1}}}`, `{"result":{"A000660":{"price":"1"}}}`, "result.*.price type_changed changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := describe(compareShapes(mustShape(t, tc.base), mustShape(t, tc.now))); got != tc.want {
				t.Errorf("changes = %q, want %q", got, tc.want)
			}
		})
	}
}

// 다시 저장하면 정상으로 확인한 변화를 배운다. 순서와 무관해야 한다.
func TestMergedBaselineAcceptsBothShapes(t *testing.T) {
	t.Parallel()
	open := `{"result":{"price":1,"items":[{"a":1}],"note":"x"}}`
	closed := `{"result":{"price":null,"items":[]}}`
	for _, merged := range []*Shape{
		mergeShapes(mustShape(t, open), mustShape(t, closed)),
		mergeShapes(mustShape(t, closed), mustShape(t, open)),
	} {
		for _, body := range []string{open, closed} {
			if got := describe(compareShapes(merged, mustShape(t, body))); got != "" {
				t.Errorf("%s: %s", body, got)
			}
		}
		if got := describe(compareShapes(merged, mustShape(t, `{"result":{"price":"1","items":[{"a":1}],"note":"x"}}`))); got != "result.price type_changed changed" {
			t.Errorf("a real change went unnoticed: %q", got)
		}
	}
}

func TestShapeKeepsNoValuesAndNoDataKeys(t *testing.T) {
	t.Parallel()
	body := `{"result":{
		"accountNo":"123-45-678901","amount":987654321,"holder":"홍길동",
		"byAccount":{"12345678901":{"amount":1}},
		"byCode":{"A005930":{"amount":1},"000660":{"amount":2}},
		"byTicker":{"AAPL":{"amount":1},"brk":{"amount":2}},
		"byDate":{"2026-12-30":{"amount":1},"20261231":{"amount":1}},
		"byId":{"3f2a9c1e-77aa-4b1c-9d2e-0123456789ab":{"amount":1}},
		"byName":{"홍길동":{"amount":1}},
		"byMail":{"someone@example.com":{"amount":1}},
		"byMarket":{"us-bnd":{"amount":1},"kr":{"amount":1}}}}`
	data, err := json.Marshal(mustShape(t, body))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, secret := range []string{"123-45", "987654321", "홍길동", "12345678901", "A005930", "000660", "AAPL", "brk", "2026", "3f2a9c1e", "example"} {
		if strings.Contains(got, secret) {
			t.Errorf("shape leaks %q: %s", secret, got)
		}
	}
	for _, name := range []string{"accountNo", "byAccount", `"*"`, "us-bnd", "kr"} {
		if !strings.Contains(got, name) {
			t.Errorf("shape lost %q: %s", name, got)
		}
	}
}

func TestBaselineRoundTrip(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "conf", BaselineFile)
	if b, err := LoadBaseline(path); err != nil || b != nil {
		t.Fatalf("missing file = %v, %v; want nil, nil", b, err)
	}
	check := statusAndPath("result", "object")
	run := func(status int, body string) []Result {
		return runProbes(context.Background(), nil, []Probe{{Name: "p", Method: "GET", URL: "https://monitor.invalid/p", Check: check}},
			&http.Client{Transport: probeTransport(func(*http.Request) (*http.Response, error) { return probeResponse(status, body), nil })})
	}

	base := &Baseline{}
	if n := base.Learn(run(500, `{"result":{"secret":1}}`)); n != 0 {
		t.Fatalf("learned %d shapes from a failed probe", n)
	}
	if n := base.Learn(run(200, `{"result":{"price":41999}}`)); n != 1 {
		t.Fatalf("learned %d shapes, want 1", n)
	}
	if err := base.Save(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "41999") {
		t.Errorf("baseline holds a value: %s", data)
	}

	loaded, err := LoadBaseline(path)
	if err != nil {
		t.Fatal(err)
	}
	results := run(200, `{"result":{"price":"41999"}}`)
	if n := loaded.Compare(results); n != 1 || describe(results[0].Changes) != "result.price type_changed changed" {
		t.Errorf("compared %d, changes %q", n, describe(results[0].Changes))
	}

	for _, bad := range []string{`{`, `{"version":99,"probes":{}}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadBaseline(path); err == nil {
			t.Errorf("%s: unreadable baseline accepted", bad)
		}
	}
}

func TestReadOnlyTransportRefusesWrites(t *testing.T) {
	t.Parallel()
	sent := 0
	client := &http.Client{Transport: readOnlyTransport{probeTransport(func(*http.Request) (*http.Response, error) {
		sent++
		return probeResponse(200, `{"result":{}}`), nil
	})}}
	for _, r := range [][2]string{
		{"POST", "https://wts-cert-api.tossinvest.com/api/v2/wts/trading/order/create"},
		{"POST", "https://wts-cert-api.tossinvest.com/api/v2/wts/trading/order/cancel/2026-01-01/1"},
		{"POST", "https://wts-cert-api.tossinvest.com/api/v2/wts/trading/order/correct/2026-01-01/1"},
		{"POST", "https://wts-api.tossinvest.com/api/v1/securities-transfer/request"},
		{"POST", "https://wts-api.tossinvest.com/api/v1/some-future-endpoint"},
		{"POST", "https://wts-info-api.tossinvest.com/api/v2/search/stocks/delete"},
		{"PUT", "https://wts-api.tossinvest.com/api/v1/trading/settings/simple-trade"},
		{"PATCH", "https://wts-api.tossinvest.com/api/v1/user-alimies"},
		{"DELETE", "https://wts-api.tossinvest.com/api/v1/new-watchlists"},
		{"GET", "https://example.com/api/v1/account/list"},
		{"GET", "http://wts-api.tossinvest.com/api/v1/account/list"},
	} {
		results := runProbes(context.Background(), nil, []Probe{{Name: "w", Method: r[0], URL: r[1], Body: "{}", Check: statusAndPath("result", "object")}}, client)
		if results[0].OK || !strings.Contains(results[0].Detail, "not an allowed read") {
			t.Errorf("%s %s: OK=%t detail=%q", r[0], r[1], results[0].OK, results[0].Detail)
		}
	}
	if sent != 0 {
		t.Fatalf("%d refused requests were sent", sent)
	}

	// Every shipped probe must pass the guard; a new POST probe has to be listed.
	for _, p := range Probes("paper-trading") {
		req, err := http.NewRequest(p.Method, p.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !allowedRead(req) {
			t.Errorf("%s: %s %s is not on the read allowlist", p.Name, p.Method, req.URL.Path)
		}
	}
}

// 저장소의 정리된 픽스처가 자기 자신과는 다르지 않고, 필드를 지우면 잡힌다.
func TestFixtureShapes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"asset-overview.json", "account-list.json", "asset-sections-v2.json"} {
		f, err := os.Open(filepath.Join("..", "..", "fixtures", "responses", "auth-sanitized", name))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		base := mustShape(t, string(body))
		if got := describe(compareShapes(base, mustShape(t, string(body)))); got != "" {
			t.Errorf("%s differs from itself: %s", name, got)
		}
		var doc map[string]map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatal(err)
		}
		for key := range doc["result"] {
			delete(doc["result"], key)
			doc["result"]["added"] = 1
			cut, _ := json.Marshal(doc)
			if got := describe(compareShapes(base, mustShape(t, string(cut)))); !strings.Contains(got, "result."+key+" missing") {
				t.Errorf("%s: removing %s gave %q", name, key, got)
			}
			break
		}
	}
}
