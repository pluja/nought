// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"encoding/json"
	"io"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pluja/nought/internal/daemon"
	"github.com/pluja/nought/internal/ops"
)

func newDaemonCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Sync in the background, with a notification for new mail",
		Args:  noArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newDaemonRunCmd(a))
	return cmd
}

func newDaemonRunCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "run",
		Short: "Sync now and on a schedule until stopped",
		Long: "Sync now and on a schedule until stopped (Ctrl-C, or the service manager).\n\n" +
			"After each sync, new inbox mail is announced on the desktop, and the after_sync\n" +
			"command runs if the sync archived mail. Settings, under [daemon] in the config\n" +
			"(read at start: restart the daemon after changing it):\n\n" +
			"  sync_every     = \"10m\"    time between syncs\n" +
			"  notify         = \"count\"  \"count\", \"sender\" (who it is from) or \"off\"\n" +
			"  notify_command = \"\"       run as: <command> <title> <text>; default notify-send,\n" +
			"                            or osascript on macOS\n" +
			"  after_sync     = \"\"       shell command; NOU_NEW holds the number archived;\n" +
			"                            its output goes to stderr\n" +
			"  idle           = true     between syncs, wait on each server for new mail (IMAP\n" +
			"                            IDLE) and sync an account as its inbox changes\n\n" +
			"Each sync that changed something prints a line, and its problems; with --json,\n" +
			"each sync that finished prints its result as one JSON line. A sync that could\n" +
			"not run at all is logged on stderr.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			return daemon.Run(cmd.Context(), a.env, daemon.Options{
				Perm: a.perm, GOOS: runtime.GOOS, Stderr: cmd.ErrOrStderr(),
				Report: func(out ops.SyncOut) error { return a.reportSync(w, out) },
			})
		},
	}
}

// reportSync prints one sync of the daemon: a JSON line, or a line of
// counts and its problems when something changed.
func (a *app) reportSync(w io.Writer, out ops.SyncOut) error {
	if a.json {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(out)
	}
	var fetched, expunged, archived, deleted, back int
	var problems []string
	for _, acct := range out.Accounts {
		archived, deleted, back = archived+acct.ArchivedElsewhere, deleted+acct.DeletedElsewhere, back+acct.BackInInbox
		expunged += acct.TrashCleaned
		if acct.Error != "" {
			problems = append(problems, acct.Account+": "+acct.Error)
		}
		if acct.RemovalsHeld {
			problems = append(problems, acct.Account+": many messages disappeared at once and were kept; "+
				"if that was you, run nou sync --accept-removals")
		}
		for _, f := range acct.Folders {
			fetched, expunged = fetched+f.Fetched, expunged+f.Expunged
			if f.Error != "" {
				problems = append(problems, acct.Account+" "+f.Folder+": "+f.Error)
			}
		}
	}
	if out.Outbox.Failed > 0 {
		problems = append(problems, strconv.Itoa(out.Outbox.Failed)+" messages were not sent (see nou outbox list)")
	}
	other := ops.DescribeOtherDevices(archived, deleted, back)
	if fetched+expunged+out.Outbox.Sent+len(problems) == 0 && other == "" {
		return nil
	}
	line := "synced: " + strconv.Itoa(fetched) + " new, " + strconv.Itoa(expunged) + " left the server"
	if out.Outbox.Sent > 0 {
		line += "; sent " + strconv.Itoa(out.Outbox.Sent)
	}
	if other != "" {
		line += "; on another device: " + other
	}
	var b strings.Builder
	b.WriteString(line + "\n")
	for _, p := range problems {
		b.WriteString("  " + sanitize(p) + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
