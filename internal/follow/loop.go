package follow

import "context"

// Run calls CheckOnce once per check interval until ctx is cancelled. The
// first check happens after one interval, so a caller that wants an immediate
// check (follow startup) calls CheckOnce first. The interval and every index
// timeout use the injected clock.
func (f *Follower) Run(ctx context.Context) error {
	interval := f.interval()
	for {
		timer := f.clock.After(interval)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer:
		}
		_, _ = f.CheckOnce(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// Run is Run with a new Follower.
func Run(ctx context.Context, opts Options) error {
	follower, err := New(opts)
	if err != nil {
		return err
	}
	return follower.Run(ctx)
}
