package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/official"
	"github.com/coder/websocket"
)

// conditionalFrame is a dummy event in the AsyncAPI 1.2.3 shape.
func conditionalFrame(event, status, id, second string) string {
	return fmt.Sprintf(`{"type":"message","topic":"personal:conditional-order:1","data":{"event":%q,"accountSeq":"1","conditionalOrder":{"conditionalOrderId":%q,"type":"OCO","status":%q,"symbol":"005930","market":"KR","quantity":"1","orderType":"LIMIT","expireDate":"2026-07-31","first":{"type":"STOP","orderSide":"SELL","status":%q,"triggerPrice":"80000","targetProfitRate":null,"orderPrice":"80000","triggeredOrderId":null},"second":%s,"createdAt":"2026-06-30T10:00:00+09:00"}}}`, event, id, status, status, second)
}

const secondLeg = `{"type":"STOP","orderSide":"SELL","status":"WATCHING","triggerPrice":"68000","targetProfitRate":null,"orderPrice":"67000","triggeredOrderId":null}`

// streamFixture runs the stream command body against a loopback server. Each
// connection gets the next set of frames and is then dropped; the run ends
// once the last set was printed.
func streamFixture(t *testing.T, req streamRequest, connections ...[]string) (stdout, stderr string, declarations []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			fmt.Fprint(w, `{"access_token":"AT","expires_in":3600,"token_type":"Bearer"}`)
			return
		case "/api/v1/accounts":
			fmt.Fprint(w, `{"result":[{"accountNo":"000-01","accountSeq":1,"accountType":"BROKERAGE"},{"accountNo":"000-02","accountSeq":2,"accountType":"BROKERAGE"}]}`)
			return
		case "/ws/v1":
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, declaration, err := conn.Read(ctx)
		if err != nil {
			return
		}
		n := len(declarations)
		declarations = append(declarations, string(declaration))
		if n >= len(connections) {
			cancel()
			return
		}
		for _, frame := range connections[n] {
			_ = conn.Write(ctx, websocket.MessageText, []byte(frame))
		}
		conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer srv.Close()

	client := official.New(official.Credentials{APIKey: "k", SecretKey: "s"}, filepath.Join(t.TempDir(), "t.json"),
		official.WithBaseURL(srv.URL), official.WithHTTPClient(srv.Client()),
		official.WithStreamURL("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/v1"))
	var out, errOut bytes.Buffer
	if err := runStream(ctx, client, req, &out, &errOut); err != nil && req.retry {
		t.Fatalf("runStream: %v", err)
	}
	return out.String(), errOut.String(), declarations
}

const conditionalAck = `{"type":"subscriptions","subscribed":["personal:conditional-order:1"],"rejected":[{"target":"personal:conditional-order:2","code":"account-not-found","message":"dummy"}]}`

func TestStreamConditionalOrderPrintsFramesAsReceived(t *testing.T) {
	// A modification that changes the id sends two events; an event code this
	// version does not know must still come through.
	stdout, stderr, declared := streamFixture(t, streamRequest{conditionalOrder: true}, []string{
		conditionalAck,
		conditionalFrame("MODIFIED", "CANCELED", "old", secondLeg),
		conditionalFrame("MODIFIED", "WATCHING", "new", "null"),
		conditionalFrame("SOMETHING_NEW", "SOMETHING_NEW", "new", "null"),
	})

	if want := `[{"type":"personal:conditional-order","codes":["1","2"]}]`; len(declared) != 1 || declared[0] != want {
		t.Errorf("declared %v, want one %s", declared, want)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 4 {
		t.Fatalf("want 4 JSON lines, got %d:\n%s", len(lines), stdout)
	}
	for i, want := range []string{"", "old", "new", "new"} {
		var frame struct {
			Data struct {
				Event            string
				ConditionalOrder struct{ ConditionalOrderID string }
			}
		}
		if err := json.Unmarshal([]byte(lines[i]), &frame); err != nil {
			t.Fatalf("line %d is not JSON: %v", i, err)
		}
		if frame.Data.ConditionalOrder.ConditionalOrderID != want {
			t.Errorf("line %d id = %q, want %q", i, frame.Data.ConditionalOrder.ConditionalOrderID, want)
		}
	}
	if !strings.Contains(lines[3], "SOMETHING_NEW") {
		t.Errorf("unknown event was not passed through: %s", lines[3])
	}
	if strings.Count(stderr, "account-not-found") != 1 || !strings.Contains(stderr, "personal:conditional-order:2") {
		t.Errorf("refused account not reported: %q", stderr)
	}
	if strings.Contains(stderr, "--status CLOSED") {
		t.Errorf("resync advice without a reconnect: %q", stderr)
	}
}

func TestStreamConditionalOrderTable(t *testing.T) {
	stdout, _, _ := streamFixture(t, streamRequest{conditionalOrder: true, table: true}, []string{
		conditionalFrame("WATCHING", "WATCHING", "c1", secondLeg),
		conditionalFrame("COMPLETED", "COMPLETED", "c1", "null"),
		`{"type":"message","topic":"personal:conditional-order:1","data":{"event":"WATCHING"}}`,
	})
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 4 {
		t.Fatalf("want header, 2 rows and the undecodable frame, got:\n%s", stdout)
	}
	for i, want := range [][]string{
		{"EVENT", "STATUS", "SYMBOL", "TYPE", "QTY", "FIRST", "SECOND", "ID"},
		{"WATCHING", "WATCHING", "005930", "OCO", "1", "SELL@80000", "WATCHING", "SELL@68000", "WATCHING", "c1"},
		{"COMPLETED", "COMPLETED", "005930", "OCO", "1", "SELL@80000", "COMPLETED", "-", "c1"},
	} {
		if got := strings.Fields(lines[i]); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("line %d = %v, want %v", i, got, want)
		}
	}
	// A payload without an order is shown raw rather than as an empty row.
	if !strings.HasPrefix(lines[3], "{") {
		t.Errorf("undecodable event hidden: %s", lines[3])
	}
}

func TestStreamConditionalOrderRedeclaresAndAdvisesResync(t *testing.T) {
	shutdown := `{"type":"error","error":{"code":"server-shutdown","message":"dummy"}}`
	_, stderr, declared := streamFixture(t, streamRequest{conditionalOrder: true, order: true, retry: true},
		[]string{conditionalAck, shutdown}, []string{conditionalAck, shutdown})
	if len(declared) != 3 || declared[0] != declared[1] || !strings.Contains(declared[1], `"personal:conditional-order"`) || !strings.Contains(declared[1], `"personal:order"`) {
		t.Errorf("declarations after reconnect = %v", declared)
	}
	if n := strings.Count(stderr, "order conditional list --status OPEN"); n != 1 {
		t.Errorf("resync advice printed %d times for one acknowledged reconnect, want 1:\n%s", n, stderr)
	}

	// Without the channel, reconnecting says nothing about conditional orders.
	_, stderr, _ = streamFixture(t, streamRequest{trade: []string{"AAPL"}, retry: true},
		[]string{`{"type":"subscriptions","subscribed":["trade:us:AAPL"]}`, shutdown}, []string{`{"type":"subscriptions","subscribed":["trade:us:AAPL"]}`, shutdown})
	if strings.Contains(stderr, "conditional") {
		t.Errorf("unrelated stream got conditional-order advice: %s", stderr)
	}
}
