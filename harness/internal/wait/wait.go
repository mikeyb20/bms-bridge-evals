// Package wait implements "eventually within" assertions (design/13 rule 3).
//
// Every wait has a budget computed from the config in use, never a
// hand-tuned sleep: budget = on_delay + 3 x poll interval + webhook budget.
// A condition that isn't true when the budget runs out fails with the last
// reason it gave, so the failure says what was actually observed.
package wait

import (
	"context"
	"fmt"
	"time"
)

// Cond reports whether the expectation holds, and if not, why not (what was
// observed). Errors from the system under test count as "not yet".
type Cond func(ctx context.Context) (ok bool, observed string)

// Budget is the eventually-within budget from design/13.
func Budget(onDelay, poll, webhook time.Duration) time.Duration {
	return onDelay + 3*poll + webhook
}

// Within polls cond every interval until it holds or budget runs out.
func Within(ctx context.Context, budget, interval time.Duration, what string, cond Cond) error {
	deadline := time.Now().Add(budget)
	ctx, cancel := context.WithDeadline(ctx, deadline.Add(interval))
	defer cancel()
	last := "never evaluated"
	for {
		ok, obs := cond(ctx)
		if ok {
			return nil
		}
		last = obs
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: not true within %s; last observed: %s", what, budget, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %v; last observed: %s", what, ctx.Err(), last)
		case <-time.After(interval):
		}
	}
}

// Holds checks that cond stays true for the whole window (used for "no
// extra work orders appeared", "bridge did not restart"). It fails at the
// first observation that breaks it.
func Holds(ctx context.Context, window, interval time.Duration, what string, cond Cond) error {
	end := time.Now().Add(window)
	for {
		ok, obs := cond(ctx)
		if !ok {
			return fmt.Errorf("%s: broke during the %s window: %s", what, window, obs)
		}
		if time.Now().After(end) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
