// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package ops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/imaptest"
)

// Mail that cannot be purged does not keep the rest from being counted.
func TestSyncCountsWhenPurgeFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	env, _ := syncEnv(t, imaptest.Options{}, false)
	id := attachmentMail(t, env)
	if _, _, err := archive(t.Context(), env, "personal", []byte(mail("due@x", "due")), "S", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), env, Delete, MsgDelete, DeleteIn{Query: "subject:due"}); err != nil {
		t.Fatal(err)
	}
	later := env.Now().AddDate(0, 0, config.DefaultTrashDays)
	env.Now = func() time.Time { return later }
	trash := filepath.Join(env.Paths.TransientArchive("personal"), "cur")
	if err := os.Chmod(trash, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(trash, 0o700) })
	forgetCounts(t, env)

	if _, err := Call(t.Context(), env, Delete, SyncRun, SyncIn{}); err == nil || errors.Is(err, ErrPartial) {
		t.Fatalf("sync = %v; want the purge's error", err)
	}
	if got := searchOut(t, env, "has:attachment"); len(got) != 1 || got[0].ID != id {
		t.Errorf("has:attachment = %+v; want %s, counted despite the purge", got, id)
	}
}
