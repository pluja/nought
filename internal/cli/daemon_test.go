// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"strings"
	"testing"

	"github.com/pluja/nought/internal/ops"
)

func TestReportSync(t *testing.T) {
	quiet := ops.SyncOut{Accounts: []ops.AccountSyncOut{{Account: "personal", Folders: []ops.FolderSyncOut{{Folder: "INBOX"}}}}}
	busy := ops.SyncOut{
		Accounts: []ops.AccountSyncOut{{Account: "personal", ArchivedElsewhere: 2, Folders: []ops.FolderSyncOut{
			{Folder: "INBOX", Fetched: 3, Expunged: 1},
			{Folder: "Evil\x1b[31m", Error: "fetch: connection reset"},
		}}},
		Outbox: ops.FlushOut{Sent: 1},
	}
	tests := []struct {
		name string
		out  ops.SyncOut
		json bool
		want string
	}{
		{"nothing happened", quiet, false, ""},
		{"counts and problems", busy, false, "synced: 3 new, 1 left the server; sent 1; on another device: " +
			ops.DescribeOtherDevices(2, 0, 0) + "\n  personal Evil: fetch: connection reset\n"},
		{"json, every sync", quiet, true, `"accounts":[{"account":"personal"`},
	}
	for _, tt := range tests {
		var b strings.Builder
		if err := (&app{json: tt.json}).reportSync(&b, tt.out); err != nil {
			t.Fatal(err)
		}
		if got := b.String(); tt.json && !strings.Contains(got, tt.want) || !tt.json && got != tt.want {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, got, tt.want)
		}
	}
}
