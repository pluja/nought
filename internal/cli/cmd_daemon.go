// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	cmd.AddCommand(newDaemonRunCmd(a), newDaemonInstallCmd(a), newDaemonUninstallCmd(a))
	return cmd
}

func newDaemonInstallCmd(a *app) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Start the daemon at login, and now",
		Long: "Start nou daemon run at login, and now: a systemd user service on Linux, a\n" +
			"LaunchAgent on macOS. The service runs this nou, with this shell's PATH and\n" +
			"NOUGHT_HOME, so it finds the same data and commands. Run it again after moving\n" +
			"nou or changing PATH; restart the service after changing the config.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := a.service(dryRun)
			if err != nil {
				return err
			}
			out, err := daemon.Install(cmd.Context(), s, runService(cmd.ErrOrStderr()))
			if err != nil {
				return err
			}
			return a.emit(cmd, out, func(w io.Writer) error { return printService(w, out, "write", "wrote") })
		},
	}
	cmd.Flags().BoolVarP(&dryRun, "dry-run", "n", false, "show the service file and commands without changing anything")
	return cmd
}

func newDaemonUninstallCmd(a *app) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Stop the daemon and no longer start it at login",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := a.service(dryRun)
			if err != nil {
				return err
			}
			out, err := daemon.Uninstall(cmd.Context(), s, runService(cmd.ErrOrStderr()))
			if err != nil {
				return err
			}
			return a.emit(cmd, out, func(w io.Writer) error { return printService(w, out, "remove", "removed") })
		},
	}
	cmd.Flags().BoolVarP(&dryRun, "dry-run", "n", false, "show the file and commands without changing anything")
	return cmd
}

// service describes this user and system to install the daemon for. The
// daemon syncs with every permission, so NOU_PERM (a script acting on mail
// content) cannot set it up or take it down. Development runs (NOU_DEV=1)
// only look: the service manager is the user's real one.
func (a *app) service(dryRun bool) (daemon.Service, error) {
	if a.perm < ops.Delete {
		return daemon.Service{}, fmt.Errorf("the daemon runs with every permission: unset NOU_PERM (%s): %w", a.perm, ops.ErrPermission)
	}
	if a.opts.Getenv("NOU_DEV") == "1" && !dryRun {
		return daemon.Service{}, fmt.Errorf("NOU_DEV=1: this would change your real login services; use --dry-run: %w", ops.ErrUsage)
	}
	exe, err := os.Executable()
	if err != nil {
		return daemon.Service{}, fmt.Errorf("find nou: %w", err)
	}
	return daemon.Service{GOOS: runtime.GOOS, Getenv: a.opts.Getenv, LookPath: exec.LookPath,
		Exe: exe, UID: os.Getuid(), DryRun: dryRun}, nil
}

// runService runs systemctl or launchctl with their output on stderr, so
// stdout holds only nou's own (JSON) output.
func runService(stderr io.Writer) daemon.Runner {
	return func(ctx context.Context, argv []string) error {
		c := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: systemctl or launchctl, with the arguments daemon.Install builds
		c.Stdout, c.Stderr = stderr, stderr
		return c.Run()
	}
}

// printService tells what install or uninstall did to the service file
// (verb, done: "write", "wrote"), or would do.
func printService(w io.Writer, out daemon.ServiceOut, verb, done string) error {
	var b strings.Builder
	if out.DryRun {
		b.WriteString("would " + verb + " " + out.Path)
		if out.Content != "" {
			b.WriteString(":\n\n" + out.Content)
		}
		b.WriteString("\nwould run:\n")
		for _, argv := range out.Commands {
			b.WriteString("  " + strings.Join(argv, " ") + "\n")
		}
	} else {
		b.WriteString(done + " " + out.Path + "\n")
		for _, argv := range out.Commands {
			b.WriteString("ran " + strings.Join(argv, " ") + "\n")
		}
	}
	if out.Log != "" && !out.DryRun {
		b.WriteString("nou daemon starts at login, and is running now; its log: " + out.Log + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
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
