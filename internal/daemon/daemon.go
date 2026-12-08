// SPDX-License-Identifier: AGPL-3.0-or-later

// Package daemon runs nought in the background (nou daemon run): it syncs
// on a schedule, announces new inbox mail on the desktop, and runs the
// user's command after each sync that archived mail. Like the TUI it is a
// frontend: ops does the work.
package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/index"
	"github.com/pluja/nought/internal/ops"
)

// Options configure Run.
type Options struct {
	Perm   ops.Permission          // what the daemon may do; a sync needs ops.Delete
	GOOS   string                  // picks the system's notifier
	Stderr io.Writer               // the after_sync command's output, kept apart from the report
	Report func(ops.SyncOut) error // called at the end of each round: sync, notification, after_sync
}

const (
	busyRetry  = time.Minute // another sync (the TUI, a cron job) was running
	maxBackoff = time.Hour
	settle     = 2 * time.Second // after a change, for the rest of a burst
	// inbox is where a notification looks: unread mail new in it since
	// the last look is announced.
	inbox = "is:inbox"
)

// Run syncs at once and then on the configured schedule, until ctx is
// cancelled. Only errors a later try cannot fix end it: no permission, or
// nothing to sync.
func Run(ctx context.Context, env *ops.Env, opts Options) error {
	cfg, err := env.Config()
	if err != nil {
		return err
	}
	d := &daemon{
		every:  cfg.Daemon.SyncInterval(),
		mode:   cfg.Daemon.NotifyMode(),
		log:    env.Log,
		report: opts.Report,
		sync: func(ctx context.Context, accounts []string) (ops.SyncOut, error) {
			return ops.Call(ctx, env, opts.Perm, ops.SyncRun, ops.SyncIn{Accounts: accounts})
		},
		inbox: func(ctx context.Context) ([]ops.MessageOut, error) {
			// More mail than one page holds in the inbox is not Inbox
			// Zero; the rest is not announced.
			out, err := ops.Call(ctx, env, opts.Perm, ops.MsgSearch, ops.SearchIn{Query: inbox, Limit: index.MaxLimit})
			return out.Messages, err
		},
		notify:    newNotifier(opts.GOOS, cfg.Daemon.NotifyCommand),
		afterSync: newHook(opts.GOOS, cfg.Daemon.AfterSync, opts.Stderr),
	}
	if cfg.Daemon.UseIdle() {
		for _, a := range cfg.Accounts {
			d.accounts = append(d.accounts, a.Name)
		}
		d.watchInbox = func(ctx context.Context, account string, ready, changed func()) error {
			_, err := ops.Call(ctx, env, opts.Perm, ops.AccountWatch, ops.WatchIn{Account: account, Ready: ready, Changed: changed})
			return err
		}
	}
	return d.run(ctx)
}

type msgKey struct{ account, id string }

type daemon struct {
	every     time.Duration
	mode      string
	log       *slog.Logger
	report    func(ops.SyncOut) error
	sync      func(ctx context.Context, accounts []string) (ops.SyncOut, error)
	inbox     func(ctx context.Context) ([]ops.MessageOut, error)
	notify    notifier                                     // nil: no notifier on this system
	afterSync func(ctx context.Context, fetched int) error // nil: none configured
	accounts  []string                                     // watched for changes (IDLE); none: the schedule only
	// watchInbox watches an account's server inbox, calling changed at
	// each change, until ctx ends or the connection fails.
	watchInbox func(ctx context.Context, account string, ready, changed func()) error

	known        map[msgKey]bool // inbox mail already seen
	notifyFailed bool            // a failed notifier is logged once

	mu      sync.Mutex
	pending map[string]bool // accounts whose inbox changed since their last sync
	kick    chan struct{}   // (buffered, 1) pending has accounts
}

// run syncs everything at once and then on the schedule, and an account
// whenever its watcher sees its inbox change.
func (d *daemon) run(ctx context.Context) error {
	if err := d.lookAtInbox(ctx); err != nil {
		return err
	}
	if d.notify == nil && d.mode != config.NotifyOff {
		d.log.Warn("no desktop notifier on this system; set notify_command under [daemon]")
	}
	d.pending, d.kick = make(map[string]bool), make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(ctx)
	var watchers sync.WaitGroup
	defer watchers.Wait()
	defer cancel() // first: a fatal error stops the watchers too
	for _, account := range d.accounts {
		watchers.Go(func() { d.watch(ctx, account) })
	}

	failures := 0
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		var accounts []string // nil: all of them
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			d.takePending() // the full sync covers them
		case <-d.kick:
			// Changes come in bursts (the phone archiving one message
			// after another): one sync takes them all.
			if !sleep(ctx, settle) {
				return nil
			}
			if accounts = d.takePending(); len(accounts) == 0 {
				continue
			}
		}
		r, err := d.round(ctx, accounts)
		if err != nil {
			return err
		}
		switch {
		case r.busy: // all of them, soon
			timer.Reset(busyRetry)
		case accounts != nil: // a change; the schedule stays as it was
		case r.failed:
			failures++
			timer.Reset(backoff(d.every, failures))
		default:
			failures = 0
			timer.Reset(d.every)
		}
	}
}

// announcing: new mail is announced, so the inbox is looked at.
func (d *daemon) announcing() bool { return d.mode != config.NotifyOff && d.notify != nil }

// lookAtInbox remembers the inbox before the first sync, so mail that was
// already there is not announced as new.
func (d *daemon) lookAtInbox(ctx context.Context) error {
	if !d.announcing() {
		return nil
	}
	list, err := d.inbox(ctx)
	if err != nil {
		return err
	}
	d.known = keys(list)
	return nil
}

type outcome struct {
	failed bool // no account synced (offline?): wait longer next time
	busy   bool // another sync was running: try again soon
}

// round syncs, then announces new inbox mail and runs after_sync.
func (d *daemon) round(ctx context.Context, accounts []string) (outcome, error) {
	out, err := d.sync(ctx, accounts)
	switch {
	case stopping(ctx): // the sync was cut short by the shutdown
		return outcome{}, nil
	case errors.Is(err, ops.ErrBusy):
		return outcome{busy: true}, nil
	case errors.Is(err, ops.ErrPermission), errors.Is(err, ops.ErrUsage):
		return outcome{}, err
	case err != nil && !errors.Is(err, ops.ErrPartial):
		d.log.Warn("sync failed", "err", err)
		return outcome{failed: true}, nil
	}
	d.announce(ctx)
	if n := fetched(out); n > 0 && d.afterSync != nil {
		if err := d.afterSync(ctx, n); err != nil && !stopping(ctx) {
			d.log.Warn("after_sync command failed", "err", err)
		}
	}
	if d.report != nil {
		if err := d.report(out); err != nil {
			d.log.Warn("report the sync", "err", err)
		}
	}
	// One account that cannot sync must not slow down the others.
	return outcome{failed: err != nil && !slices.ContainsFunc(out.Accounts, func(a ops.AccountSyncOut) bool { return a.Error == "" })}, nil
}

// announce shows a notification for unread mail new in the inbox. Mail
// that was there before is not news, even when marked unread again.
func (d *daemon) announce(ctx context.Context) {
	if !d.announcing() {
		return
	}
	list, err := d.inbox(ctx)
	if err != nil {
		if !stopping(ctx) {
			d.log.Warn("list the inbox", "err", err)
		}
		return
	}
	var fresh []ops.MessageOut
	for _, m := range list {
		if !d.known[msgKey{m.Account, m.ID}] && slices.Contains(m.Tags, ops.TagUnread) {
			fresh = append(fresh, m)
		}
	}
	d.known = keys(list)
	if len(fresh) == 0 {
		return
	}
	if err := d.notify(ctx, notification(fresh, d.mode)); err != nil && !d.notifyFailed {
		d.notifyFailed = true
		d.log.Warn("desktop notification failed (not reported again)", "err", err)
	}
}

func stopping(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

func keys(list []ops.MessageOut) map[msgKey]bool {
	out := make(map[msgKey]bool, len(list))
	for _, m := range list {
		out[msgKey{m.Account, m.ID}] = true
	}
	return out
}

// fetched counts the messages a sync archived.
func fetched(out ops.SyncOut) int {
	n := 0
	for _, a := range out.Accounts {
		for _, f := range a.Folders {
			n += f.Fetched
		}
	}
	return n
}

// backoff doubles the wait for each failure in a row, up to an hour, so an
// offline laptop does not retry every few minutes.
func backoff(every time.Duration, failures int) time.Duration {
	d := every
	for range failures {
		if d >= maxBackoff {
			break
		}
		d *= 2
	}
	return min(d, max(every, maxBackoff))
}
