// SPDX-License-Identifier: AGPL-3.0-or-later

package imapsync

import (
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// ErrNoIdle means the server cannot tell when a folder changes (no IDLE).
var ErrNoIdle = errors.New("server does not support IDLE")

// idleTimeout bounds a read while idling. go-imap re-issues IDLE every 28
// minutes (RFC 2177 asks for less than 29), and the server answers that at
// once: a connection silent for longer is gone.
const idleTimeout = 30 * time.Minute

// changes turns what the server reports unasked (messages arriving or
// leaving) into signals for Watch.
type changes struct {
	signal chan struct{} // buffered, 1: one pending signal says it all
	count  atomic.Int64  // the examined folder's message count, as last reported
}

func newChanges() *changes { return &changes{signal: make(chan struct{}, 1)} }

func (ch *changes) handler() *imapclient.UnilateralDataHandler {
	return &imapclient.UnilateralDataHandler{
		Expunge: func(uint32) {
			ch.count.Add(-1)
			ch.notify()
		},
		Mailbox: func(data *imapclient.UnilateralDataMailbox) {
			// A server may repeat EXISTS with the count unchanged.
			if n := data.NumMessages; n != nil && ch.count.Swap(int64(*n)) != int64(*n) {
				ch.notify()
			}
		},
	}
}

func (ch *changes) notify() {
	select {
	case ch.signal <- struct{}{}:
	default:
	}
}

// Watch examines folder and waits there with IDLE, calling changed each
// time the server reports messages arriving or leaving, until the
// connection fails or its context ends (context.Canceled). ready, if not
// nil, is called once the server is watching: what changed before that is
// for a sync to find.
func (c *Conn) Watch(folder string, ready, changed func()) error {
	if err := c.live(); err != nil {
		return err
	}
	caps := c.c.Caps()
	if caps == nil {
		return errors.New("the server's capabilities could not be read")
	}
	if !caps.Has(imap.CapIdle) {
		return ErrNoIdle
	}
	select {
	case <-c.changes.signal: // from before the folder was examined
	default:
	}
	mb, err := c.Select(folder, true)
	if err != nil {
		return err
	}
	c.changes.count.Store(int64(mb.Messages))
	idle, err := c.c.Idle()
	if err != nil {
		return fmt.Errorf("idle: %w", err)
	}
	c.raw.limit(idleTimeout) // a quiet server is what IDLE expects
	ended := make(chan error, 1)
	go func() { ended <- idle.Wait() }() // returns once the connection closes, at the latest
	if ready != nil {
		ready()
	}
	for {
		select {
		case <-c.changes.signal:
			changed()
		case err := <-ended:
			if err == nil {
				err = errors.New("the server ended it")
			}
			return fmt.Errorf("idle: %w", err)
		case <-c.done:
			return c.live()
		}
	}
}
