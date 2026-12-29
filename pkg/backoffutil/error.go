// Package backoffutil complements github.com/cenkalti/backoff.
package backoffutil

import (
	"context"
	"errors"

	"github.com/cenkalti/backoff/v7"
)

// LastError returns the error of a backoff.Retry bounded by ctx. It is the operation's last error,
// or ctx.Err() when the end of ctx stopped the retry. The latter keeps errors.Is working for
// context.Canceled and context.DeadlineExceeded when ctx has a cancellation cause.
func LastError(ctx context.Context, err error) error {
	if re := backoff.AsRetryError(err); re != nil && errors.Is(re.Cause, context.Cause(ctx)) {
		return ctx.Err()
	}
	return backoff.LastError(err)
}
