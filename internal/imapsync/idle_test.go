// SPDX-License-Identifier: AGPL-3.0-or-later

package imapsync

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/pluja/nought/internal/imaptest"
)

// watching runs Watch on INBOX: ready is closed once the server watches,
// each change arrives on changed, and Watch's error on done.
func watching(c *Conn) (ready <-chan struct{}, changed <-chan struct{}, done <-chan error) {
	r, ch, d := make(chan struct{}), make(chan struct{}, 10), make(chan error, 1)
	go func() {
		d <- c.Watch("INBOX", func() { close(r) }, func() { ch <- struct{}{} })
	}()
	return r, ch, d
}

func within(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Watch did not return")
		return nil
	}
}

func TestWatchReportsEachChange(t *testing.T) {
	s := imaptest.Start(t, imaptest.Options{})
	uid := s.Append(t, "INBOX", raw, time.Now()) // already there: not a change
	c := dial(t, s)
	ready, changed, done := watching(c)
	<-ready
	s.Append(t, "INBOX", raw, time.Now())
	<-changed
	s.Expunge(t, "INBOX", uid) // what the phone does when it archives
	<-changed
	select {
	case err := <-done:
		t.Fatalf("Watch ended after a change: %v", err)
	default:
	}
}

// The watch outlives the connection's read timeout: a quiet server is what
// IDLE expects, not a dead one.
func TestWatchOutlivesTheReadTimeout(t *testing.T) {
	s := imaptest.Start(t, imaptest.Options{})
	c, err := Dial(t.Context(), s.Config(), s.Client, imaptest.User, imaptest.Password, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ready, changed, done := watching(c)
	<-ready
	time.Sleep(300 * time.Millisecond) // six times the read timeout
	s.Append(t, "INBOX", raw, time.Now())
	select {
	case <-changed:
	case err := <-done:
		t.Fatalf("Watch = %v; want it still watching", err)
	}
}

func TestWatchEndsOnCancel(t *testing.T) {
	s := imaptest.Start(t, imaptest.Options{})
	ctx, cancel := context.WithCancel(t.Context())
	c, err := Dial(ctx, s.Config(), s.Client, imaptest.User, imaptest.Password, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ready, _, done := watching(c)
	<-ready
	cancel()
	if err := within(t, done); !errors.Is(err, context.Canceled) {
		t.Errorf("Watch after cancel = %v", err)
	}
}

// A dropped connection ends the watch at once, not at the next timeout.
func TestWatchEndsWhenTheConnectionDrops(t *testing.T) {
	srv, client := fakeServer(t, func(w io.Writer, tag, line string) {
		if line == "IDLE" {
			_, _ = io.WriteString(w, "+ idling\r\n")
			_ = w.(net.Conn).Close()
		}
	})
	c, err := Dial(t.Context(), srv, client, "u", "p", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_, _, done := watching(c)
	if err := within(t, done); err == nil || errors.Is(err, ErrNoIdle) || errors.Is(err, context.Canceled) {
		t.Errorf("Watch = %v; want a connection error", err)
	}
}

func TestWatchNeedsIdle(t *testing.T) {
	s := imaptest.Start(t, imaptest.Options{})
	s.RewriteResponses(func(b []byte) []byte { return bytes.ReplaceAll(b, []byte(" IDLE"), nil) })
	c := dial(t, s)
	if err := c.Watch("INBOX", nil, func() {}); !errors.Is(err, ErrNoIdle) {
		t.Errorf("err = %v, want ErrNoIdle", err)
	}
}

// A server that does not say what it supports when logging in is asked;
// if the connection drops then, that is not a server without IDLE (which
// would stop watching the account for good).
func TestWatchUnknownCapabilitiesAreNoVerdict(t *testing.T) {
	srv, client := tlsServer(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "* OK fake\r\n")
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			tag, line, _ := strings.Cut(sc.Text(), " ")
			switch {
			case line == "CAPABILITY":
				_, _ = io.WriteString(conn, "* CAPABILITY IMAP4rev1 IDLE\r\n"+tag+" OK done\r\n")
			case strings.HasPrefix(line, "LOGIN"):
				_, _ = io.WriteString(conn, tag+" OK logged in\r\n")
				return // drops the connection
			}
		}
	})
	c, err := Dial(t.Context(), srv, client, "u", "p", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Watch("INBOX", nil, func() {}); err == nil || errors.Is(err, ErrNoIdle) {
		t.Errorf("err = %v; want a connection error, not ErrNoIdle", err)
	}
}

func TestChangesIgnoreARepeatedCount(t *testing.T) {
	ch := newChanges()
	h := ch.handler()
	ch.count.Store(3)
	exists := func(n uint32) bool {
		h.Mailbox(&imapclient.UnilateralDataMailbox{NumMessages: &n})
		select {
		case <-ch.signal:
			return true
		default:
			return false
		}
	}
	if exists(3) {
		t.Error("EXISTS 3 with 3 known: reported a change")
	}
	if !exists(4) {
		t.Error("EXISTS 4 with 3 known: no change")
	}
	h.Expunge(1)
	if _, ok := <-ch.signal; !ok {
		t.Error("EXPUNGE: no change")
	}
	if exists(3) {
		t.Error("EXISTS 3 after the expunge: reported a change")
	}
}

// A new limit applies to a read already waiting: go-imap always has one,
// so raising it for IDLE, or lowering it to log out, would otherwise wait
// for the old deadline.
func TestLimitAppliesToAWaitingRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = server.Close() }()
		d := &deadlineConn{Conn: client}
		d.limit(time.Hour)
		done := make(chan error, 1)
		go func() {
			_, err := d.Read(make([]byte, 1))
			done <- err
		}()
		synctest.Wait()
		start := time.Now()
		d.limit(time.Minute)
		err := <-done
		if elapsed := time.Since(start); elapsed != time.Minute || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("read ended after %v with %v; want a timeout after 1m", elapsed, err)
		}
	})
}
