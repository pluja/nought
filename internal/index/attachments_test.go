// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pluja/nought/internal/query"
)

// openVersion6 makes an index as nou v0.3.0 left it (schema version 6),
// holding one message, and returns its path.
func openVersion6(t *testing.T) string {
	t.Helper()
	if err := registerFold(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil || len(names) < 6 {
		t.Fatalf("migrations = %v, %v", names, err)
	}
	slices.Sort(names)
	for _, name := range names[:6] {
		script, err := migrations.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), string(script)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, q := range []string{
		"PRAGMA user_version = 6",
		"INSERT INTO accounts (id, name) VALUES (1, 'personal')",
		"INSERT INTO messages (id, account_id, hash, subject, size, indexed_at) VALUES (1, 1, '" + hash(1) + "', 'old', 10, 0)",
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func subjects(t *testing.T, ix *Index, q string) []string {
	t.Helper()
	parsed, err := query.Parse(q)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := ix.Search(t.Context(), parsed, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		out = append(out, m.Subject)
	}
	return out
}

// Mail archived before attachments were counted is counted once, later;
// until then it matches neither has:attachment nor -has:attachment, so a
// delete by query cannot take it for mail without files.
func TestAttachmentsOfMailFromBefore(t *testing.T) {
	ix, err := Open(t.Context(), openVersion6(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ix.Close() })
	add(t, ix, Message{Account: "personal", Hash: hash(2), Subject: "new, without"}, "")
	add(t, ix, Message{Account: "personal", Hash: hash(3), Subject: "new, with", Attachments: 1}, "")

	old, err := ix.Uncounted(t.Context(), 0, 10)
	if err != nil || len(old) != 1 || old[0].Subject != "old" {
		t.Fatalf("uncounted = %+v, %v; want the old message alone", old, err)
	}
	if got := subjects(t, ix, "has:attachment"); !slices.Equal(got, []string{"new, with"}) {
		t.Errorf("has:attachment before counting = %q", got)
	}
	if got := subjects(t, ix, "-has:attachment"); !slices.Equal(got, []string{"new, without"}) {
		t.Errorf("-has:attachment before counting = %q", got)
	}

	if err := ix.SetAttachments(t.Context(), map[int64]int{old[0].ID: 3}); err != nil {
		t.Fatal(err)
	}
	if left, err := ix.Uncounted(t.Context(), 0, 10); err != nil || len(left) != 0 {
		t.Errorf("uncounted after counting = %+v, %v", left, err)
	}
	if m, err := ix.Get(t.Context(), old[0].ID); err != nil || m.Attachments != 3 {
		t.Errorf("counted = %d, %v; want 3", m.Attachments, err)
	}
	if got := subjects(t, ix, "has:attachment"); len(got) != 2 {
		t.Errorf("has:attachment after counting = %q", got)
	}
}

// Uncounted goes by ID, so a message that cannot be counted now does not
// hold up the ones after it.
func TestUncountedPages(t *testing.T) {
	ix, _ := openIndex(t)
	for n := 1; n <= 3; n++ {
		add(t, ix, Message{Account: "personal", Hash: hash(n)}, "")
	}
	if _, err := ix.db.ExecContext(t.Context(), "UPDATE messages SET attachments = NULL"); err != nil {
		t.Fatal(err)
	}
	first, err := ix.Uncounted(t.Context(), 0, 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("first page = %d, %v", len(first), err)
	}
	rest, err := ix.Uncounted(t.Context(), first[1].ID, 2)
	if err != nil || len(rest) != 1 || rest[0].ID <= first[1].ID {
		t.Errorf("second page = %+v, %v", rest, err)
	}
}

func TestAttachmentsRoundTrip(t *testing.T) {
	ix, _ := openIndex(t)
	sample(t, ix)
	m, err := ix.Resolve(t.Context(), "", hash(3)[:8])
	if err != nil || m.Attachments != 2 {
		t.Errorf("attachments = %d, %v; want 2", m.Attachments, err)
	}
}
