// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/imaptest"
	"github.com/pluja/nought/internal/ops"
	"github.com/pluja/nought/internal/secret"
)

var testNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// testEnv has one account on a fresh test server, and the daemon settings
// that edit makes.
func testEnv(t *testing.T, edit func(*config.Daemon)) (*ops.Env, *imaptest.Server) {
	t.Helper()
	home := t.TempDir()
	paths, err := config.ResolvePaths("linux", func(k string) string {
		if k == "NOUGHT_HOME" {
			return home
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	secrets := secret.Memory{} // shared: the password stored at setup is the daemon's
	newEnv := func() *ops.Env {
		env := ops.NewEnv(paths, slog.New(slog.DiscardHandler), func() time.Time { return testNow }, ops.BuildInfo{}, secrets)
		t.Cleanup(func() { _ = env.Close() })
		return env
	}
	srv := imaptest.Start(t, imaptest.Options{})
	setup := newEnv()
	setup.TLS = srv.Client
	if _, err := ops.Call(t.Context(), setup, ops.Delete, ops.AccountAdd, ops.AccountIn{Name: "personal", Email: imaptest.User,
		IMAPHost: srv.Host, IMAPPort: srv.Port, Password: imaptest.Password}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	edit(&cfg.Daemon)
	if err := config.Save(paths.ConfigFile, cfg); err != nil {
		t.Fatal(err)
	}
	env := newEnv() // reads the settings just saved
	env.TLS = srv.Client
	return env, srv
}

const testMail = "From: Alice <alice@example.org>\r\nTo: me@example.org\r\nSubject: Lunch\r\nMessage-ID: <lunch@x>\r\n" +
	"Date: Tue, 08 Dec 2026 11:00:00 +0000\r\n\r\nPizza?\r\n"

func TestRunSyncsNotifiesAndRunsAfterSync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake notifier and the after_sync command use sh")
	}
	dir := t.TempDir()
	notifier := filepath.Join(dir, "notify")
	if err := os.WriteFile(notifier, []byte("#!/bin/sh\nprintf '%s|%s' \"$1\" \"$2\" > \"$(dirname \"$0\")/notified\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env, srv := testEnv(t, func(d *config.Daemon) {
		d.Notify = config.NotifySender
		d.NotifyCommand = notifier
		d.AfterSync = `printf %s "$NOU_NEW" > "` + filepath.Join(dir, "hook") + `"`
	})
	srv.Append(t, "INBOX", testMail, testNow)

	reports := make(chan ops.SyncOut, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, env, Options{Perm: ops.Delete, GOOS: runtime.GOOS, Stderr: io.Discard,
			Report: func(out ops.SyncOut) error { reports <- out; return nil }})
	}()
	out := <-reports // the first sync, at start; the next is ten minutes away
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if fetched(out) != 1 {
		t.Errorf("fetched %d, want 1: %+v", fetched(out), out)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "notified")); err != nil || string(b) != "nought|1 new message from Alice (example.org)" {
		t.Errorf("notification %q (%v)", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "hook")); err != nil || string(b) != "1" {
		t.Errorf("after_sync saw NOU_NEW=%q (%v)", b, err)
	}
}

func TestRunNeedsPermissionToSync(t *testing.T) {
	env, _ := testEnv(t, func(d *config.Daemon) { d.Notify = config.NotifyOff })
	err := Run(t.Context(), env, Options{Perm: ops.Tag, GOOS: runtime.GOOS, Stderr: io.Discard})
	if !errors.Is(err, ops.ErrPermission) {
		t.Errorf("run under NOU_PERM=tag: %v, want a permission error", err)
	}
}

// With IDLE, mail is archived as it arrives, not at the next scheduled
// sync ten minutes later.
func TestRunSyncsNewMailAtOnce(t *testing.T) {
	env, srv := testEnv(t, func(d *config.Daemon) { d.Notify = config.NotifyOff })
	idling := make(chan struct{}, 1)
	srv.RewriteResponses(func(b []byte) []byte {
		if bytes.HasPrefix(b, []byte("+ ")) || bytes.Contains(b, []byte("\r\n+ ")) { // IDLE accepted
			select {
			case idling <- struct{}{}:
			default:
			}
		}
		return b
	})
	reports := make(chan ops.SyncOut, 2)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, env, Options{Perm: ops.Delete, GOOS: runtime.GOOS, Stderr: io.Discard,
			Report: func(out ops.SyncOut) error { reports <- out; return nil }})
	}()
	<-reports // the first sync
	<-idling
	srv.Append(t, "INBOX", testMail, testNow)
	out := <-reports
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if fetched(out) != 1 || len(out.Accounts) != 1 || out.Accounts[0].Account != "personal" {
		t.Errorf("the sync after the change: %+v", out)
	}
}
