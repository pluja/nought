// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/ops"
)

// watched is a daemon watching two accounts, with a fake server for each:
// send to changes[account] to report a change, or fail the watch.
type watched struct {
	*fake
	d       *daemon
	changes map[string]chan error // nil: a change; else the watch fails
	mu      sync.Mutex
	synced  []string // the accounts of each sync ("" for all), with its time
}

func newWatched() *watched {
	w := &watched{fake: &fake{results: []error{nil}}, changes: map[string]chan error{
		"personal": make(chan error), "work": make(chan error)}}
	w.d = w.daemon(config.NotifyCount)
	w.d.accounts = []string{"personal", "work"}
	w.d.watchInbox = func(ctx context.Context, account string, ready, changed func()) error {
		ready()
		for {
			select {
			case err := <-w.changes[account]:
				if err != nil {
					return err
				}
				changed()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	fakeSync := w.d.sync
	w.d.sync = func(ctx context.Context, accounts []string) (ops.SyncOut, error) {
		w.mu.Lock()
		w.synced = append(w.synced, fmt.Sprintf("%v %s", time.Since(w.start), strings.Join(accounts, ",")))
		w.mu.Unlock()
		return fakeSync(ctx, accounts)
	}
	return w
}

func (w *watched) syncs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.synced...)
}

func TestChangeSyncsThatAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWatched()
		stop := start(w.d)
		time.Sleep(3 * time.Minute)
		w.changes["work"] <- nil
		time.Sleep(time.Minute)
		w.changes["work"] <- nil // the same watch, still there
		time.Sleep(time.Minute)
		synctest.Wait()
		_ = stop()
		// The schedule goes on as before: the next full sync is at 10m.
		want := []string{"0s ", "3m2s work", "4m2s work"}
		if got := w.syncs(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("syncs %q, want %q", got, want)
		}
	})
}

// A burst of changes, from one account or several, makes one sync.
func TestBurstMakesOneSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWatched()
		stop := start(w.d)
		time.Sleep(time.Minute)
		w.changes["work"] <- nil
		time.Sleep(500 * time.Millisecond)
		w.changes["work"] <- nil
		w.changes["personal"] <- nil
		time.Sleep(time.Minute)
		synctest.Wait()
		_ = stop()
		want := []string{"0s ", "1m2s personal,work"}
		if got := w.syncs(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("syncs %q, want %q", got, want)
		}
	})
}

// After a failed watch (offline), the account syncs as soon as the server
// watches again: mail may have come meanwhile. Once it watches, the next
// failure is retried after a minute again.
func TestWatchRecoversAndCatchesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWatched()
		stop := start(w.d)
		time.Sleep(time.Minute)
		w.changes["personal"] <- errors.New("connection reset")
		time.Sleep(4 * time.Minute) // tried again after a minute
		w.changes["personal"] <- errors.New("connection reset")
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		_ = stop()
		want := []string{"0s ", "2m2s personal", "6m2s personal"}
		if got := w.syncs(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("syncs %q, want %q", got, want)
		}
	})
}

// A server without IDLE leaves the account to the schedule.
func TestNoIdleLeavesTheSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWatched()
		var logged strings.Builder
		w.d.log = slog.New(slog.NewTextHandler(&logged, nil))
		stop := start(w.d)
		w.changes["work"] <- fmt.Errorf("watch work: %w", ops.ErrNoIdle)
		time.Sleep(15 * time.Minute)
		synctest.Wait()
		_ = stop()
		if want := []string{"0s ", "10m0s "}; fmt.Sprint(w.syncs()) != fmt.Sprint(want) {
			t.Errorf("syncs %q, want %q", w.syncs(), want)
		}
		if !strings.Contains(logged.String(), "no IDLE") || !strings.Contains(logged.String(), "account=work") {
			t.Errorf("log:\n%s", logged.String())
		}
	})
}

// A fatal error stops the watchers too: none is left behind (the bubble
// would report it).
func TestFatalErrorStopsWatchers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWatched()
		w.results = []error{fmt.Errorf("refused: %w", ops.ErrPermission)}
		if err := w.d.run(context.Background()); !errors.Is(err, ops.ErrPermission) {
			t.Errorf("run = %v", err)
		}
	})
}
