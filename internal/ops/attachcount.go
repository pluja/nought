// SPDX-License-Identifier: AGPL-3.0-or-later

package ops

import (
	"context"
	"os"

	"github.com/pluja/nought/internal/mailmsg"
	"github.com/pluja/nought/internal/store"
)

// countBatch is how many counts countAttachments records per transaction:
// one commit per message would make a large archive wait on the disk.
const countBatch = 500

// countAttachments counts the attachments of mail archived before nou
// counted them, reading each file once. A file it cannot read is left for
// the next sync and reported.
func countAttachments(ctx context.Context, env *Env) error {
	ix, err := env.Index(ctx)
	if err != nil {
		return err
	}
	var afterID int64
	unreadable := 0
	for {
		msgs, err := ix.Uncounted(ctx, afterID, countBatch)
		if err != nil {
			return err
		}
		if len(msgs) == 0 {
			break
		}
		counts := make(map[int64]int, len(msgs))
		for _, m := range msgs {
			if err := ctx.Err(); err != nil {
				return err
			}
			afterID = m.ID
			raw, err := fileToCount(env, m.Account, m.Hash)
			if err != nil {
				unreadable++
				env.Log.Debug("cannot count attachments", "id", m.Hash[:IDLen], "err", err)
				continue
			}
			// A message that does not parse counts what was found, as when
			// it was archived.
			content, _ := mailmsg.Bodies(raw)
			counts[m.ID] = len(content.Attachments)
		}
		if err := ix.SetAttachments(ctx, counts); err != nil {
			return err
		}
	}
	if unreadable > 0 {
		env.Log.Warn("archived messages have no file to count their attachments from (nou reindex drops the missing ones from the index)",
			"count", unreadable)
	}
	return nil
}

// fileToCount reads a message's file. An account whose archive is gone
// (removed, then deleted by hand) is not created again, as opening its
// store would.
func fileToCount(env *Env, account, hash string) ([]byte, error) {
	for _, dir := range []string{env.Paths.AccountArchive(account), env.Paths.TransientArchive(account)} {
		if _, err := os.Stat(dir); err == nil {
			st, err := env.locate(account, hash)
			if err != nil {
				return nil, err
			}
			return st.Get(hash)
		}
	}
	return nil, store.ErrNotFound
}
