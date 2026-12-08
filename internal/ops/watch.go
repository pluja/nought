// SPDX-License-Identifier: AGPL-3.0-or-later

package ops

import (
	"context"
	"fmt"

	"github.com/pluja/nought/internal/imapsync"
	"github.com/pluja/nought/internal/secret"
)

// ErrNoIdle means an account's server cannot report changes as they happen
// (no IMAP IDLE): only a sync on a schedule finds them.
var ErrNoIdle = imapsync.ErrNoIdle

// WatchIn names the account to watch, and what to call.
type WatchIn struct {
	Account string `json:"account"`
	// Ready, if set, is called once the server is watching: what changed
	// before that is for a sync to find.
	Ready func() `json:"-"`
	// Changed is called each time messages arrive in or leave the inbox.
	Changed func() `json:"-"`
}

// AccountWatch logs in and watches the account's server INBOX with IMAP
// IDLE, calling Changed at each change, until ctx ends or the connection
// fails. Nothing on the server changes.
var AccountWatch = Op[WatchIn, struct{}]{
	Name:    "account.watch",
	Summary: "Watch an account's server inbox for mail arriving or leaving",
	Perm:    Read,
	Run: func(ctx context.Context, env *Env, in WatchIn) (struct{}, error) {
		if in.Changed == nil {
			return struct{}{}, fmt.Errorf("watch: nothing to call on a change: %w", ErrUsage)
		}
		a, err := account(env, in.Account)
		if err != nil {
			return struct{}{}, err
		}
		pw, err := secret.Password(ctx, env.Secrets, a.Name, a.PasswordCommand)
		if err != nil {
			return struct{}{}, err
		}
		conn, err := imapsync.Dial(ctx, a.IMAP, env.TLS, a.Login(), pw, env.IMAPTimeout)
		if err != nil {
			return struct{}{}, err
		}
		defer func() { _ = conn.Close() }()
		if err := conn.Watch("INBOX", in.Ready, in.Changed); err != nil {
			return struct{}{}, fmt.Errorf("watch %s: %w", a.Name, err)
		}
		return struct{}{}, nil
	},
}
