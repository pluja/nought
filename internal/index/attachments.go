// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"database/sql"
	"fmt"
)

// Uncounted returns messages archived before attachments were counted, in
// ID order from after afterID, at most limit of them.
func (ix *Index) Uncounted(ctx context.Context, afterID int64, limit int) ([]Message, error) {
	return ix.selectMessages(ctx, "m.attachments IS NULL AND m.id > ?", []any{afterID}, "m.id", limit)
}

// SetAttachments records how many attachments messages have, by ID, in
// one transaction.
func (ix *Index) SetAttachments(ctx context.Context, counts map[int64]int) error {
	return ix.tx(ctx, func(tx *sql.Tx) error {
		for id, n := range counts {
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET attachments = ? WHERE id = ?`, n, id); err != nil {
				return fmt.Errorf("record attachments: %w", err)
			}
		}
		return nil
	})
}
