// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/pluja/nought/internal/ops"
)

// watchRetry is the first wait after a watch failed; it doubles up to the
// sync interval.
const watchRetry = time.Minute

// watch watches an account's inbox, with IDLE, and asks for a sync of the
// account at each change. A watch that fails (offline, asleep) starts
// again. It ends with ctx, or when the server cannot watch: the schedule
// then covers the account.
func (d *daemon) watch(ctx context.Context, account string) {
	failures := 0
	for {
		ready := func() {
			// What changed while the account was not watched is synced as
			// soon as it is again.
			if failures > 0 {
				d.wakeUp(account)
			}
			failures = 0
		}
		err := d.watchInbox(ctx, account, ready, func() { d.wakeUp(account) })
		switch {
		case stopping(ctx):
			return
		case errors.Is(err, ops.ErrNoIdle):
			d.log.Warn("the server cannot report new mail as it arrives (no IDLE); it is synced on the schedule",
				"account", account)
			return
		}
		failures++
		if failures == 1 {
			d.log.Warn("watch for new mail; trying again", "account", account, "err", err)
		}
		if !sleep(ctx, min(backoff(watchRetry, failures-1), max(d.every, watchRetry))) {
			return
		}
	}
}

// wakeUp asks the main loop to sync account.
func (d *daemon) wakeUp(account string) {
	d.mu.Lock()
	d.pending[account] = true
	d.mu.Unlock()
	select {
	case d.kick <- struct{}{}:
	default: // a kick is waiting already; it takes this one too
	}
}

// takePending returns the accounts asked for, and forgets them.
func (d *daemon) takePending() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	accounts := slices.Sorted(maps.Keys(d.pending))
	clear(d.pending)
	return accounts
}

// sleep waits for d, or until ctx ends: false then.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
