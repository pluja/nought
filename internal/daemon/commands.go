// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/ops"
	"github.com/pluja/nought/internal/render"
)

// notifier shows text in a desktop notification.
type notifier func(ctx context.Context, text string) error

const (
	notifyTitle   = "nought"
	notifyTimeout = 10 * time.Second
	hookTimeout   = 15 * time.Minute
	maxSenders    = 3
)

// newNotifier runs notify_command if set, else the system's notifier.
// nil: none here.
func newNotifier(goos, custom string) notifier {
	argv := notifyArgv(goos, custom)
	if argv == nil {
		return nil
	}
	return func(ctx context.Context, text string) error {
		ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
		defer cancel()
		args := argv(text)
		return exec.CommandContext(ctx, args[0], args[1:]...).Run() //nolint:gosec // G204: the user's notifier or the system's; mail text is one argument
	}
}

// notifyArgv builds the notifier's command line: notify_command, else
// notify-send, or osascript on macOS. Mail text is only ever an argument,
// never read by a shell or spliced into a script.
func notifyArgv(goos, custom string) func(text string) []string {
	switch {
	case custom != "":
		words := strings.Fields(custom)
		return func(text string) []string { return slices.Concat(words, []string{notifyTitle, text}) }
	case goos == "darwin":
		return func(text string) []string {
			return []string{"osascript", "-e", "on run argv", "-e",
				"display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", notifyTitle, text}
		}
	case goos == "windows":
		return nil
	}
	return func(text string) []string { return []string{"notify-send", notifyTitle, text} }
}

// notification is "3 new messages", and with the sender mode who they are
// from. Subjects are never shown: they would stay in the notification
// history.
func notification(fresh []ops.MessageOut, mode string) string {
	text := strconv.Itoa(len(fresh)) + " new message"
	if len(fresh) > 1 {
		text += "s"
	}
	if mode != config.NotifySender {
		return text
	}
	var senders []string
	for _, m := range fresh {
		if s := sender(m.From); !slices.Contains(senders, s) {
			senders = append(senders, s)
		}
	}
	more := len(senders) - maxSenders
	senders = senders[:min(len(senders), maxSenders)]
	text += " from " + strings.Join(senders, ", ")
	if more > 0 {
		text += " and " + strconv.Itoa(more) + " more"
	}
	return text
}

// sender says who a message is from without letting the display name
// pretend: "Name (domain)", the address alone when there is no name, and
// "unknown sender" without an address. The domain is spelled in ASCII, so
// look-alike letters show, and shortened from the front, so its end shows.
func sender(from string) string {
	from = render.SanitizeLine(from)
	name, addr := "", from
	// The name is free text and may hold "<...>" itself: the address is
	// the last one.
	if i := strings.LastIndex(from, " <"); i >= 0 && strings.HasSuffix(from, ">") {
		name, addr = from[:i], from[i+2:len(from)-1]
	}
	at := strings.LastIndex(addr, "@")
	if at < 1 || at == len(addr)-1 || strings.ContainsAny(addr, " <>") {
		return "unknown sender"
	}
	domain := render.ASCIIHost(addr[at+1:])
	if strings.ContainsFunc(domain, func(r rune) bool { return r > unicode.MaxASCII }) {
		return "unknown sender"
	}
	if r := []rune(domain); len(r) > 40 {
		domain = "…" + string(r[len(r)-39:])
	}
	if name = withoutMarkup(strings.Trim(name, `"`)); name == "" {
		return truncate(withoutMarkup(addr[:at]), 30) + "@" + domain
	}
	return truncate(name, 40) + " (" + domain + ")"
}

// withoutMarkup drops what notification servers would read as markup:
// they show the body as simple HTML.
func withoutMarkup(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if strings.ContainsRune("<>&", r) {
			return -1
		}
		return r
	}, s)), " ")
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// newHook runs after_sync through the shell, as password_command is run,
// with NOU_NEW set to the number of messages archived and its output on
// out. The daemon waits for it, so it can tag new mail before the next
// sync; one that runs too long is stopped with everything it started.
// nil: none set.
func newHook(goos, command string, out io.Writer) func(ctx context.Context, fetched int) error {
	if command == "" {
		return nil
	}
	return func(ctx context.Context, fetched int) error {
		ctx, cancel := context.WithTimeout(ctx, hookTimeout)
		defer cancel()
		cmd := shell(ctx, goos, command)
		cmd.Env = append(os.Environ(), "NOU_NEW="+strconv.Itoa(fetched))
		cmd.Stdout, cmd.Stderr = out, out
		setProcessGroup(cmd)
		cmd.WaitDelay = 10 * time.Second // a child that escaped the group may hold the output open
		return cmd.Run()
	}
}

func shell(ctx context.Context, goos, command string) *exec.Cmd {
	if goos == "windows" {
		return exec.CommandContext(ctx, "cmd", "/C", command) //nolint:gosec // G204: the user's own command, from their config
	}
	return exec.CommandContext(ctx, "sh", "-c", command) //nolint:gosec // G204: the user's own command, from their config
}
