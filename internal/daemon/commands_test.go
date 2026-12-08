// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/ops"
)

func TestNotification(t *testing.T) {
	alice := msg("1", `"Alice" <alice@example.org>`)
	tests := []struct {
		name  string
		fresh []ops.MessageOut
		mode  string
		want  string
	}{
		{"one", []ops.MessageOut{alice}, config.NotifyCount, "1 new message"},
		{"count only", []ops.MessageOut{alice, msg("2", "Bob <bob@example.org>")}, config.NotifyCount, "2 new messages"},
		{"senders, each once", []ops.MessageOut{alice, msg("2", "Bob <bob@example.org>"), alice}, config.NotifySender,
			"3 new messages from Alice (example.org), Bob (example.org)"},
		{"bare address", []ops.MessageOut{msg("1", "noreply@shop.example")}, config.NotifySender,
			"1 new message from noreply@shop.example"},
		{"at most three senders", []ops.MessageOut{msg("1", "A <a@x.org>"), msg("2", "B <b@x.org>"), msg("3", "C <c@x.org>"),
			msg("4", "D <d@x.org>"), msg("5", "E <e@x.org>")}, config.NotifySender,
			"5 new messages from A (x.org), B (x.org), C (x.org) and 2 more"},
		// A display name can claim to be anyone; the domain tells.
		{"impersonation", []ops.MessageOut{msg("1", "PayPal <scam@evil.example>")}, config.NotifySender,
			"1 new message from PayPal (evil.example)"},
		{"hostile name", []ops.MessageOut{msg("1", "Eve\x1b]0;pwned\x07\u202e <eve@x.org>")}, config.NotifySender,
			"1 new message from Eve (x.org)"},
		// The end of a domain says whose it is.
		{"long domain", []ops.MessageOut{msg("1", "PayPal <x@paypal.com.secure-account-verification.evil.example>")},
			config.NotifySender, "1 new message from PayPal (…ecure-account-verification.evil.example)"},
		{"look-alike letters", []ops.MessageOut{msg("1", "PayPal <x@p\u0430ypal.com>")}, config.NotifySender,
			"1 new message from PayPal (xn--pypal-4ve.com)"},
		// A From header that did not parse is shown as it was written.
		{"no address", []ops.MessageOut{msg("1", "PayPal (paypal.com)")}, config.NotifySender,
			"1 new message from unknown sender"},
		{"an address in the name", []ops.MessageOut{msg("1", "PayPal <service@paypal.com> <x@evil.example>")},
			config.NotifySender, "1 new message from PayPal service@paypal.com (evil.example)"},
		// Notification servers read markup, whatever the notifier.
		{"markup", []ops.MessageOut{msg("1", "<a href='https://evil.example'>Bank</a> & co <x@evil.example>")},
			config.NotifySender, "1 new message from a href='https://evil.example'Bank/a co (evil.example)"},
	}
	for _, tt := range tests {
		if got := notification(tt.fresh, tt.mode); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestNotifyArgv(t *testing.T) {
	text := `1 new message from Eve "co" (x.org)`
	tests := []struct {
		goos, custom string
		want         []string
	}{
		{"linux", "", []string{"notify-send", "nought", text}},
		{"freebsd", "", []string{"notify-send", "nought", text}},
		{"darwin", "", []string{"osascript", "-e", "on run argv", "-e",
			"display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", "nought", text}},
		{"linux", "ntfy  publish mail", []string{"ntfy", "publish", "mail", "nought", text}},
	}
	for _, tt := range tests {
		if got := notifyArgv(tt.goos, tt.custom)(text); !slices.Equal(got, tt.want) {
			t.Errorf("%s %q:\n got %q\nwant %q", tt.goos, tt.custom, got, tt.want)
		}
	}
	if notifyArgv("windows", "") != nil || newNotifier("windows", "") != nil {
		t.Error("Windows has no notifier unless notify_command is set")
	}
}

// The custom command is reused for every notification; one call's
// arguments must not leak into the next.
func TestNotifyArgvIsFreshEachTime(t *testing.T) {
	argv := notifyArgv("linux", "notify")
	first, second := argv("one"), argv("two")
	if first[2] != "one" || second[2] != "two" {
		t.Errorf("first %q, second %q", first, second)
	}
}

func TestHookGetsCountAndOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	out := filepath.Join(t.TempDir(), "count")
	hook := newHook(runtime.GOOS, `printf %s "$NOU_NEW" > "`+out+`"`, io.Discard)
	if err := hook(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(out); err != nil || string(b) != "3" {
		t.Errorf("NOU_NEW = %q (%v), want 3", b, err)
	}
	if newHook(runtime.GOOS, "", io.Discard) != nil {
		t.Error("no hook without a command")
	}
	if err := newHook(runtime.GOOS, "exit 7", io.Discard)(t.Context(), 1); err == nil {
		t.Error("a failing command should report its failure")
	}
}

// A command that outlives its time is stopped with everything it started,
// not left running a little more at every sync.
func TestHookTimeoutStopsItsChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh and process groups")
	}
	var output strings.Builder // not a file: the children hold its pipe open while they live
	hook := newHook(runtime.GOOS, "sleep 30 & wait", &output)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := hook(ctx, 1); err == nil {
		t.Fatal("a command that timed out should report it")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %v for the command's children", d)
	}
}
