// SPDX-License-Identifier: AGPL-3.0-or-later

package ops

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/pluja/nought/internal/imaptest"
)

func TestAccountWatchSeesNewMail(t *testing.T) {
	env, srv := syncEnv(t, imaptest.Options{}, false)
	ctx, cancel := context.WithCancel(t.Context())
	ready, changed := make(chan struct{}), make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := Call(ctx, env, Read, AccountWatch, WatchIn{
			Account: "personal",
			Ready:   func() { close(ready) },
			Changed: func() { changed <- struct{}{} },
		})
		done <- err
	}()
	<-ready
	srv.Append(t, "INBOX", "From: a@example.org\r\nSubject: hi\r\n\r\nbody\r\n", env.Now())
	<-changed
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("AccountWatch after cancel = %v", err)
	}
}

func TestAccountWatchWithoutIdle(t *testing.T) {
	env, srv := syncEnv(t, imaptest.Options{}, false)
	srv.RewriteResponses(func(b []byte) []byte { return bytes.ReplaceAll(b, []byte(" IDLE"), nil) })
	_, err := Call(t.Context(), env, Read, AccountWatch, WatchIn{Account: "personal", Changed: func() {}})
	if !errors.Is(err, ErrNoIdle) {
		t.Errorf("err = %v, want ErrNoIdle", err)
	}
}

func TestAccountWatchRefuses(t *testing.T) {
	env, _ := syncEnv(t, imaptest.Options{}, false)
	if _, err := Call(t.Context(), env, Read, AccountWatch, WatchIn{Account: "nope", Changed: func() {}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown account: err = %v, want ErrNotFound", err)
	}
	if _, err := Call(t.Context(), env, Read, AccountWatch, WatchIn{Account: "personal"}); !errors.Is(err, ErrUsage) {
		t.Errorf("no Changed: err = %v, want ErrUsage", err)
	}
}
