package official

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/JungHoonGhae/tossinvest-cli/internal/domain"
)

// maxPriceSymbols is the most symbols GET /api/v1/prices accepts (1~200).
const maxPriceSymbols = 200

// maxPriceWait caps how long a price request waits out a 429. MARKET_DATA is a
// per-second limit, so a longer Retry-After is not that limit.
const maxPriceWait = 3 * time.Second

// PricesBatch fetches prices for any number of symbols, 200 per request, and
// returns quotes and errors index-aligned with symbols. A symbol the API
// rejects or leaves out fails alone.
func (c *Client) PricesBatch(ctx context.Context, symbols []string) ([]domain.Quote, []error) {
	quotes := make([]domain.Quote, len(symbols))
	errs := make([]error, len(symbols))

	var unique []string
	seen := make(map[string]bool, len(symbols))
	for _, s := range symbols {
		if key := strings.ToUpper(s); !seen[key] {
			seen[key] = true
			unique = append(unique, s)
		}
	}

	found := make(map[string]domain.Quote, len(unique))
	failed := make(map[string]error)
	var stop error
	for start := 0; start < len(unique); start += maxPriceSymbols {
		chunk := unique[start:min(start+maxPriceSymbols, len(unique))]
		if stop == nil {
			stop = c.priceChunk(ctx, chunk, found, failed)
			continue
		}
		for _, s := range chunk {
			failed[strings.ToUpper(s)] = stop
		}
	}

	for i, s := range symbols {
		key := strings.ToUpper(s)
		if q, ok := found[key]; ok {
			quotes[i] = q
		} else if err := failed[key]; err != nil {
			errs[i] = err
		} else {
			errs[i] = fmt.Errorf("official: no quote found for %s", s)
		}
	}
	return quotes, errs
}

// priceChunk fetches one request's worth of symbols. When the API rejects the
// request itself (4xx), it halves the chunk to isolate the symbol at fault. It
// returns an error only when further requests would fail the same way.
func (c *Client) priceChunk(ctx context.Context, symbols []string, found map[string]domain.Quote, failed map[string]error) error {
	got, err := c.pricesWaitingOutRateLimit(ctx, symbols)
	if err == nil {
		for _, q := range got {
			found[strings.ToUpper(q.Symbol)] = q
		}
		return nil
	}

	var rejected *APIError
	if errors.As(err, &rejected) && len(symbols) > 1 {
		half := len(symbols) / 2
		if stop := c.priceChunk(ctx, symbols[:half], found, failed); stop != nil {
			for _, s := range symbols[half:] {
				failed[strings.ToUpper(s)] = stop
			}
			return stop
		}
		return c.priceChunk(ctx, symbols[half:], found, failed)
	}

	for _, s := range symbols {
		failed[strings.ToUpper(s)] = err
	}
	if rejected != nil || errors.Is(err, ErrServer) {
		return nil
	}
	return err
}

// pricesWaitingOutRateLimit is Prices with one retry after a short 429.
func (c *Client) pricesWaitingOutRateLimit(ctx context.Context, symbols []string) ([]domain.Quote, error) {
	got, err := c.Prices(ctx, symbols)
	var limited *rateLimitError
	if !errors.As(err, &limited) || limited.retryAfter <= 0 || limited.retryAfter > maxPriceWait {
		return got, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(limited.retryAfter):
	}
	return c.Prices(ctx, symbols)
}
