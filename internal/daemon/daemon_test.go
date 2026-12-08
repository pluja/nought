// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/ops"
)

// fake stands in for ops and the desktop. Each sync takes its result from
// results (the last one repeats), and archives the next mail in arriving.
type fake struct {
	mu        sync.Mutex
	results   []error
	syncs     []time.Duration // when each sync ran, since the start
	start     time.Time
	inbox     []ops.MessageOut // the inbox
	arriving  [][]ops.MessageOut
	notified  []string
	hooks     []int
	notifyErr error
}

func (f *fake) daemon(mode string) *daemon {
	f.start = time.Now() // the synctest bubble's fake clock
	return &daemon{
		every: 10 * time.Minute,
		mode:  mode,
		log:   slog.New(slog.DiscardHandler),
		sync: func(context.Context, []string) (ops.SyncOut, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.syncs = append(f.syncs, time.Since(f.start))
			err := f.results[min(len(f.syncs), len(f.results))-1]
			n := 0
			if (err == nil || errors.Is(err, ops.ErrPartial)) && len(f.arriving) > 0 {
				n = len(f.arriving[0])
				f.inbox = append(f.inbox, f.arriving[0]...)
				f.arriving = f.arriving[1:]
			}
			return ops.SyncOut{Accounts: []ops.AccountSyncOut{{Folders: []ops.FolderSyncOut{{Folder: "INBOX", Fetched: n}}}}}, err
		},
		inbox: func(context.Context) ([]ops.MessageOut, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return append([]ops.MessageOut(nil), f.inbox...), nil
		},
		notify: func(_ context.Context, text string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.notified = append(f.notified, text)
			return f.notifyErr
		},
		afterSync: func(_ context.Context, n int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.hooks = append(f.hooks, n)
			return nil
		},
	}
}

// seen returns, under the lock, what the daemon did so far.
func (f *fake) seen() (syncs []time.Duration, notified []string, hooks []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.syncs), slices.Clone(f.notified), slices.Clone(f.hooks)
}

// msg is new, unread mail.
func msg(id, from string) ops.MessageOut {
	return ops.MessageOut{ID: id, Account: "personal", From: from, Tags: []string{ops.TagUnread}}
}

// start runs the daemon in the bubble; stop cancels it and returns what
// Run returned.
func start(d *daemon) (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.run(ctx) }()
	synctest.Wait()
	return func() error {
		cancel()
		return <-done
	}
}

func TestSyncsOnStartAndOnSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil}}
		stop := start(f.daemon(config.NotifyCount))
		time.Sleep(25 * time.Minute)
		synctest.Wait()
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		syncs, _, _ := f.seen()
		want := []time.Duration{0, 10 * time.Minute, 20 * time.Minute}
		if fmt.Sprint(syncs) != fmt.Sprint(want) {
			t.Errorf("syncs at %v, want %v", syncs, want)
		}
	})
}

func TestAnnouncesOnlyNewInboxMail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil},
			inbox:    []ops.MessageOut{msg("old", "Old <old@example.org>")},
			arriving: [][]ops.MessageOut{nil, {msg("a", "Alice <alice@example.org>"), msg("b", "Bob <bob@example.org>")}}}
		stop := start(f.daemon(config.NotifyCount))
		if _, notified, _ := f.seen(); len(notified) != 0 {
			t.Fatalf("mail unread before the start was announced: %q", notified)
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		_ = stop()
		_, notified, hooks := f.seen()
		if len(notified) != 1 || notified[0] != "2 new messages" {
			t.Errorf("notified %q, want one \"2 new messages\"", notified)
		}
		if fmt.Sprint(hooks) != "[2]" {
			t.Errorf("after_sync ran with %v, want once with 2", hooks)
		}
	})
}

func TestNotifyOffListsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil}, arriving: [][]ops.MessageOut{{msg("a", "a@example.org")}}}
		d := f.daemon(config.NotifyOff)
		d.inbox = func(context.Context) ([]ops.MessageOut, error) {
			return nil, errors.New("the index should not be searched")
		}
		stop := start(d)
		err := stop()
		if _, notified, _ := f.seen(); err != nil || len(notified) != 0 {
			t.Errorf("err %v, notified %q", err, notified)
		}
	})
}

func TestFailuresBackOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{errors.New("offline"), errors.New("offline"), nil}}
		stop := start(f.daemon(config.NotifyCount))
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		_ = stop()
		syncs, _, _ := f.seen()
		// 20m after the first failure, 40m after the second, then every 10m.
		want := []time.Duration{0, 20 * time.Minute, time.Hour, 70 * time.Minute, 80 * time.Minute, 90 * time.Minute,
			100 * time.Minute, 110 * time.Minute, 120 * time.Minute}
		if fmt.Sprint(syncs) != fmt.Sprint(want) {
			t.Errorf("syncs at %v, want %v", syncs, want)
		}
	})
}

func TestBusyRetriesSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{fmt.Errorf("a sync is running: %w", ops.ErrBusy), nil}}
		stop := start(f.daemon(config.NotifyCount))
		time.Sleep(90 * time.Second)
		synctest.Wait()
		_ = stop()
		syncs, _, _ := f.seen()
		if want := []time.Duration{0, time.Minute}; fmt.Sprint(syncs) != fmt.Sprint(want) {
			t.Errorf("syncs at %v, want %v", syncs, want)
		}
	})
}

func TestPartialSyncStillAnnounces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil, fmt.Errorf("1 folder did not finish: %w", ops.ErrPartial)},
			arriving: [][]ops.MessageOut{nil, {msg("a", "a@example.org")}}}
		stop := start(f.daemon(config.NotifyCount))
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		_ = stop()
		if _, notified, _ := f.seen(); len(notified) != 1 {
			t.Errorf("notified %q after a partial sync that archived mail", notified)
		}
	})
}

func TestFatalErrorsEndRun(t *testing.T) {
	for _, fatal := range []error{ops.ErrPermission, ops.ErrUsage} {
		synctest.Test(t, func(t *testing.T) {
			f := &fake{results: []error{fmt.Errorf("refused: %w", fatal)}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := f.daemon(config.NotifyCount).run(ctx); !errors.Is(err, fatal) {
				t.Errorf("run = %v, want %v", err, fatal)
			}
		})
	}
}

// A notifier that fails (no notification server) is reported once, and
// the daemon goes on syncing.
func TestNotifierFailureLoggedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil}, notifyErr: errors.New("exit status 1"),
			arriving: [][]ops.MessageOut{nil, {msg("a", "a@x")}, {msg("b", "b@x")}}}
		d := f.daemon(config.NotifyCount)
		var logged strings.Builder
		d.log = slog.New(slog.NewTextHandler(&logged, nil))
		stop := start(d)
		time.Sleep(25 * time.Minute)
		synctest.Wait()
		_ = stop()
		if _, notified, _ := f.seen(); len(notified) != 2 || strings.Count(logged.String(), "notification failed") != 1 {
			t.Errorf("notified %d times; log:\n%s", len(notified), logged.String())
		}
	})
}

// Stopping the daemon in the middle of a sync ends it quietly.
func TestStopDuringSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil}}
		d := f.daemon(config.NotifyCount)
		var logged strings.Builder
		d.log = slog.New(slog.NewTextHandler(&logged, nil))
		d.sync = func(ctx context.Context, _ []string) (ops.SyncOut, error) {
			<-ctx.Done()
			return ops.SyncOut{}, ctx.Err()
		}
		stop := start(d)
		if err := stop(); err != nil || logged.Len() != 0 {
			t.Errorf("run = %v; log:\n%s", err, logged.String())
		}
	})
}

// Mail already in the inbox is not news when it becomes unread again.
func TestMarkedUnreadIsNotNew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		read := ops.MessageOut{ID: "r", Account: "personal", From: "a@x"}
		f := &fake{results: []error{nil}, inbox: []ops.MessageOut{read}}
		stop := start(f.daemon(config.NotifyCount))
		f.mu.Lock()
		f.inbox[0].Tags = []string{ops.TagUnread} // u in the TUI
		f.mu.Unlock()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		_ = stop()
		if _, notified, _ := f.seen(); len(notified) != 0 {
			t.Errorf("notified %q", notified)
		}
	})
}

// One account that cannot sync does not slow down the others; all of
// them failing (offline) does.
func TestBacksOffOnlyWhenNoAccountSynced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{fmt.Errorf("1 account did not finish: %w", ops.ErrPartial)}}
		d := f.daemon(config.NotifyCount)
		fakeSync := d.sync
		accounts := []ops.AccountSyncOut{{Account: "work", Error: "log in: no route to host"}, {Account: "personal"}}
		d.sync = func(ctx context.Context, names []string) (ops.SyncOut, error) {
			out, err := fakeSync(ctx, names)
			f.mu.Lock()
			defer f.mu.Unlock()
			out.Accounts = accounts
			return out, err
		}
		stop := start(d)
		time.Sleep(25 * time.Minute)
		synctest.Wait()
		f.mu.Lock()
		accounts = []ops.AccountSyncOut{{Account: "work", Error: "offline"}, {Account: "personal", Error: "offline"}}
		f.mu.Unlock()
		time.Sleep(50 * time.Minute)
		synctest.Wait()
		_ = stop()
		syncs, _, _ := f.seen()
		// Every 10m while personal syncs; from 30m all fail: 20m, then 40m.
		want := []time.Duration{0, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 50 * time.Minute}
		if fmt.Sprint(syncs) != fmt.Sprint(want) {
			t.Errorf("syncs at %v, want %v", syncs, want)
		}
	})
}

// Without a notifier, there is nothing to look for.
func TestNoNotifierListsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{results: []error{nil}}
		d := f.daemon(config.NotifyCount)
		d.notify = nil
		d.inbox = func(context.Context) ([]ops.MessageOut, error) {
			return nil, errors.New("the index should not be searched")
		}
		stop := start(d)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
}
