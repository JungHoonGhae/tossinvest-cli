package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func dummySymbols(n int) string {
	symbols := make([]string, n)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("%06d", i+1)
	}
	return strings.Join(symbols, ",")
}

func TestQuoteBatchOfficialUsesOneRequestPer200(t *testing.T) {
	for n, want := range map[int]string{20: "[20]", 201: "[200 1]"} {
		b := &quoteBackends{}
		out, _, err := runQuote(t, b, quoteAuth{official: true}, "batch", dummySymbols(n), "--output", "json")
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(b.priceSizes); got != want {
			t.Errorf("%d symbols: request sizes = %s, want %s", n, got, want)
		}
		if got := strings.Count(out, `"symbol"`); got != n {
			t.Errorf("rows = %d, want %d", got, n)
		}
	}
}

// One 401 means the session is gone: the rest must not each ask again.
func TestQuoteBatchStopsAskingRejectedSession(t *testing.T) {
	b := &quoteBackends{webStatus: 401, latency: 5 * time.Millisecond}
	if _, _, err := runQuote(t, b, quoteAuth{session: true, official: true}, "batch", dummySymbols(20)); err != nil {
		t.Fatal(err)
	}
	if b.web >= 20*4 || b.prices != 1 {
		t.Errorf("requests = %d web, %d official", b.web, b.prices)
	}
}

func TestQuoteBatchChartsAreBoundedAndOrdered(t *testing.T) {
	b := &quoteBackends{}
	out, stderr, err := runQuote(t, b, quoteAuth{session: true}, "batch", dummySymbols(20), "--chart")
	if err != nil || stderr != "" {
		t.Fatalf("stderr=%q err=%v", stderr, err)
	}
	if b.maxCharts < 2 || b.maxCharts > 6 {
		t.Errorf("max concurrent charts = %d, want 2..6", b.maxCharts)
	}
	last := -1
	for i := range 20 {
		at := strings.Index(out, fmt.Sprintf("%06d", i+1))
		if at <= last {
			t.Fatalf("symbol %d out of order:\n%s", i+1, out)
		}
		last = at
	}
}

func TestQuoteBatchChartsWaitOutRateLimit(t *testing.T) {
	var limitedAt, resumedAt time.Time
	var mu sync.Mutex
	b := &quoteBackends{}
	b.chart = func(call int) (int, int) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case call == 7:
			limitedAt = time.Now()
			return 429, 1
		case !limitedAt.IsZero() && resumedAt.IsZero() && time.Since(limitedAt) > 500*time.Millisecond:
			resumedAt = time.Now()
		}
		return 200, 0
	}
	_, stderr, err := runQuote(t, b, quoteAuth{session: true}, "batch", dummySymbols(20), "--chart")
	if err != nil || strings.Contains(stderr, "chart unavailable") {
		t.Fatalf("stderr=%q err=%v", stderr, err)
	}
	if b.charts != 21 {
		t.Errorf("chart requests = %d, want 20 plus one retry", b.charts)
	}
	if wait := resumedAt.Sub(limitedAt); wait < 990*time.Millisecond {
		t.Errorf("resumed after %v, want the 1s the server asked for", wait)
	}
}

func TestQuoteBatchChartsGiveUpOnLongRateLimit(t *testing.T) {
	b := &quoteBackends{chart: func(int) (int, int) { return 429, 60 }}
	start := time.Now()
	out, stderr, err := runQuote(t, b, quoteAuth{session: true}, "batch", dummySymbols(20), "--chart")
	if err != nil || !strings.Contains(out, "000020") {
		t.Fatalf("quotes must still print: err=%v", err)
	}
	if b.charts > 6 || time.Since(start) > 4*time.Second {
		t.Errorf("chart requests = %d in %v, want at most 6 without waiting", b.charts, time.Since(start))
	}
	if got := strings.Count(stderr, "chart unavailable"); got != 20 {
		t.Errorf("warnings = %d, want 20", got)
	}
}
