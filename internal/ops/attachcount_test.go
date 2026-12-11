// SPDX-License-Identifier: AGPL-3.0-or-later

package ops

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/pluja/nought/internal/imaptest"
	"github.com/pluja/nought/internal/store"
)

func searchOut(t *testing.T, env *Env, q string) []MessageOut {
	t.Helper()
	out, err := Call(t.Context(), env, Read, MsgSearch, SearchIn{Query: q})
	if err != nil {
		t.Fatalf("search %q: %v", q, err)
	}
	return out.Messages
}

func TestAttachmentsCountedWhenArchived(t *testing.T) {
	env := draftEnv(t)
	id := attachmentMail(t, env)
	if got := searchOut(t, env, "has:attachment"); len(got) != 1 || got[0].ID != id || got[0].Attachments != 2 {
		t.Errorf("has:attachment = %+v; want %s, with 2", got, id)
	}
	without := searchOut(t, env, "-has:attachment")
	if len(without) == 0 {
		t.Fatal("-has:attachment found nothing")
	}
	for _, m := range without {
		if m.ID == id || m.Attachments != 0 {
			t.Errorf("-has:attachment = %+v", m)
		}
	}
}

// forgetCounts makes every message look archived before attachments were
// counted, as the migration leaves an index from v0.3.0.
func forgetCounts(t *testing.T, env *Env) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(env.Paths.IndexFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), "UPDATE messages SET attachments = NULL"); err != nil {
		t.Fatal(err)
	}
}

// trashedFile is a message with one attachment, in the trash.
const trashedFile = "From: a@example.org\r\nMessage-ID: <trashed@x>\r\nSubject: trashed file\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nhi\r\n" +
	"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\n%PDF\r\n--b--\r\n"

// Sync counts the attachments of mail archived before they were counted,
// once, in the trash too. A message without a file is reported and left
// for the next sync, and an account whose archive was deleted by hand is
// not created again.
func TestSyncCountsMailArchivedBefore(t *testing.T) {
	env, _ := syncEnv(t, imaptest.Options{}, false)
	var log bytes.Buffer
	env.Log = slog.New(slog.NewTextHandler(&log, nil))
	id := attachmentMail(t, env)
	if _, _, err := archive(t.Context(), env, "personal", []byte(trashedFile), "S", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), env, Delete, MsgDelete, DeleteIn{Query: `subject:"trashed file"`}); err != nil {
		t.Fatal(err)
	}
	lost := []byte(mail("lost@x", "lost"))
	if _, _, err := archive(t.Context(), env, "personal", lost, "S", nil); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(env.Paths.AccountArchive("personal"), "*", store.Hash(lost)+"*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the lost message's file: %v, %v", files, err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	// An account removed from the config, its archive then deleted.
	if _, _, err := archive(t.Context(), env, "gone", []byte(mail("gone@x", "gone")), "S", nil); err != nil {
		t.Fatal(err)
	}
	// What a new process finds: nothing open yet. Windows also removes no
	// folder a store still holds.
	if err := env.Close(); err != nil {
		t.Fatal(err)
	}
	gone := []string{env.Paths.AccountArchive("gone"), env.Paths.TransientArchive("gone")}
	for _, dir := range gone {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	forgetCounts(t, env)
	if shown, err := Call(t.Context(), env, Read, MsgShow, ShowIn{ID: id}); err != nil || shown.Message.Attachments != 2 {
		t.Errorf("msg show before counting: %d, %v; want 2, from the file", shown.Message.Attachments, err)
	}

	if _, err := Call(t.Context(), env, Delete, SyncRun, SyncIn{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if got := searchOut(t, env, "has:attachment"); len(got) != 0 {
		t.Errorf("after a dry run: has:attachment = %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := countAttachments(ctx, env); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}

	if _, err := Call(t.Context(), env, Delete, SyncRun, SyncIn{}); err != nil {
		t.Fatal(err)
	}
	if got := searchOut(t, env, "has:attachment"); len(got) != 1 || got[0].ID != id || got[0].Attachments != 2 {
		t.Errorf("after the sync: has:attachment = %+v; want %s, with 2", got, id)
	}
	if got := searchOut(t, env, "has:attachment tag:deleted"); len(got) != 1 || got[0].Attachments != 1 {
		t.Errorf("after the sync, in the trash: %+v; want one, with 1", got)
	}
	ix, err := env.Index(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	left, err := ix.Uncounted(t.Context(), 0, 10)
	if err != nil || len(left) != 2 || left[0].Hash != store.Hash(lost) || left[1].Account != "gone" {
		t.Errorf("uncounted = %+v, %v; want the lost message and the removed account's", left, err)
	}
	if !regexp.MustCompile(`level=WARN msg="[^"]*no file[^"]*nou reindex[^"]*" count=2`).MatchString(log.String()) {
		t.Errorf("the messages without a file were not reported:\n%s", log.String())
	}
	for _, dir := range gone {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was created again: %v", dir, err)
		}
	}
}
