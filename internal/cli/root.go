// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/pluja/nought/internal/ops"
)

func newRootCmd(a *app) *cobra.Command {
	root := &cobra.Command{
		Use:   "nou",
		Short: "nought: a privacy-first Inbox Zero mail client",
		Long: "nought archives your mail locally (Maildir + SQLite) and keeps the server empty.\n" +
			"Every command supports --json for scripts and agents.",
		SilenceUsage:      true,
		SilenceErrors:     true,
		PersistentPreRunE: a.setup,
		Annotations:       map[string]string{noPaths: "true"},
		Args:              cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q (see 'nou --help'): %w", args[0], ops.ErrUsage)
			}
			// On a terminal, bare "nou" opens the TUI; scripts get help.
			if a.interactive() && !a.json && a.env.Paths.DataDir != "" {
				return a.runTUI(cmd)
			}
			return cmd.Help()
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return fmt.Errorf("%w: %w", err, ops.ErrUsage)
	})

	flags := root.PersistentFlags()
	flags.BoolVar(&a.json, "json", false, "print machine-readable JSON")
	flags.BoolVarP(&a.verbose, "verbose", "v", false, "log debug information to stderr")

	root.AddCommand(
		newTUICmd(a),
		newSyncCmd(a),
		newDaemonCmd(a),
		newSearchCmd(a),
		newMsgCmd(a),
		newComposeCmd(a),
		newDraftCmd(a),
		newOutboxCmd(a),
		newAccountCmd(a),
		newImportCmd(a),
		newReindexCmd(a),
		newTrashCmd(a),
		newTagsCmd(a),
		newPathsCmd(a),
		newVersionCmd(a),
	)
	return root
}

// exactArgs is cobra.ExactArgs with errors classified as usage errors.
func exactArgs(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(n)(cmd, args); err != nil {
			return fmt.Errorf("%w: %w", err, ops.ErrUsage)
		}
		return nil
	}
}

// rangeArgs is cobra.RangeArgs with errors classified as usage errors.
func rangeArgs(lo, hi int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := cobra.RangeArgs(lo, hi)(cmd, args); err != nil {
			return fmt.Errorf("%w: %w", err, ops.ErrUsage)
		}
		return nil
	}
}

// noArgs is cobra.NoArgs with errors classified as usage errors.
func noArgs(cmd *cobra.Command, args []string) error {
	return exactArgs(0)(cmd, args)
}
