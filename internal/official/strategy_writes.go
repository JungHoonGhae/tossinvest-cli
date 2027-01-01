package official

import (
	"context"
	"errors"
	"net/url"

	"github.com/JungHoonGhae/tossinvest-cli/internal/trading"
)

// DeleteStrategy deletes an auto-order strategy (DELETE, 204 without a body).
// Orders the strategy already placed stay open; the API says nothing about its
// SCHEDULED ones. The request is never resent: when the answer is lost the error
// is a *trading.OutcomeUnknownError.
func (c *Client) DeleteStrategy(ctx context.Context, id string) error {
	id, err := validateStrategyID(id)
	if err != nil {
		return trading.NotSent(err)
	}
	err = c.deleteAcct(ctx, "/api/v1/strategies/"+url.PathEscape(id), nil)
	if !errors.Is(err, trading.ErrNotSent) && (errors.Is(err, ErrTransport) || errors.Is(err, ErrServer)) {
		return &trading.OutcomeUnknownError{Action: trading.ActionStrategyDelete, Err: err}
	}
	return err
}
