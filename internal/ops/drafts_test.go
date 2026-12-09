// SPDX-License-Identifier: AGPL-3.0-or-later

package ops

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pluja/nought/internal/compose"
	"github.com/pluja/nought/internal/smtptest"
)

// draftEnv is a test env with an account "personal" (me@example.org) and
// the sample mail imported.
func draftEnv(t *testing.T) *Env {
	t.Helper()
	env := newTestEnv(t)
	addAccount(t, env, AccountIn{Name: "personal", Email: "me@example.org", IMAPHost: "imap.example.org", IMAPPort: 993,
		Password: "x"})
	importSample(t, env)
	return env
}

func TestDraftReplyLifecycle(t *testing.T) {
	env := draftEnv(t)
	id := idOf(t, env, `subject:"read one"`)
	out, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Draft.To, []string{"alice@example.org"}) || out.Draft.Subject != "Re: read one" ||
		out.InReplyTo != "1@x" || !strings.Contains(out.Draft.Body, "> hello read one") || out.Draft.From != "me@example.org" {
		t.Errorf("reply draft = %+v", out)
	}
	info, err := os.Stat(out.Path)
	// Windows has no Unix modes: it reports 0666.
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 || !strings.HasPrefix(out.Path, env.Paths.DraftsDir) {
		t.Fatalf("editor file %s: %v %v", out.Path, info, err)
	}
	// The user edits the file.
	text, _ := os.ReadFile(out.Path)
	edited := strings.Replace(string(text), "\n\n", "\n\nSee you there.", 1)
	if err := os.WriteFile(out.Path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	up, err := Call(t.Context(), env, Draft, DraftUpdate, DraftIDIn{ID: out.ID})
	if err != nil || !strings.HasPrefix(up.Draft.Body, "See you there.") || up.InReplyTo != "1@x" {
		t.Errorf("update = %+v, %v", up, err)
	}
	list, _ := Call(t.Context(), env, Read, DraftList, struct{}{})
	if len(list) != 1 || list[0].ID != out.ID || list[0].Subject != "Re: read one" {
		t.Errorf("list = %+v", list)
	}
	if _, err := Call(t.Context(), env, Draft, DraftDiscard, DraftIDIn{ID: out.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out.Path); !errors.Is(err, os.ErrNotExist) {
		t.Error("discard left the file")
	}
	if _, err := Call(t.Context(), env, Read, DraftShow, DraftIDIn{ID: "../../etc/passwd"}); !errors.Is(err, ErrUsage) {
		t.Errorf("a bad draft id: %v", err)
	}
}

func TestDraftNewAndForward(t *testing.T) {
	env := draftEnv(t)
	n, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{To: []string{"bob@example.org"}, Subject: "Hi", Body: "Hello\n"})
	if err != nil || n.Draft.Subject != "Hi" || n.Draft.Body != "Hello\n" || n.Kind != "new" {
		t.Errorf("new = %+v, %v", n, err)
	}
	if slices.ContainsFunc(n.Problems, func(p compose.Problem) bool { return p.Blocking }) {
		t.Errorf("new draft has blocking problems: %+v", n.Problems)
	}
	f, err := Call(t.Context(), env, Draft, DraftForward, DraftForwardIn{ID: idOf(t, env, `subject:"read one"`)})
	if err != nil || f.Draft.Subject != "Fwd: read one" || f.Kind != "forward" || f.SourceHash == "" {
		t.Errorf("forward = %+v, %v", f, err)
	}
}

func TestReplyToHTMLOnlyQuotesText(t *testing.T) { // Review Focus 2
	env := draftEnv(t)
	root := filepath.Join(t.TempDir(), "export")
	writeFile(t, filepath.Join(root, "Inbox", "cur", maildirName("1", "S")), "From: a@example.org\r\nMessage-ID: <h@x>\r\n"+
		"Subject: html\r\nContent-Type: text/html\r\n\r\n<p>Hello <b>there</b></p><script>x()</script>\r\n")
	if _, err := Call(t.Context(), env, Delete, ImportRun, ImportIn{Path: root, Account: "personal"}); err != nil {
		t.Fatal(err)
	}
	out, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: idOf(t, env, "subject:html")})
	if err != nil || !strings.Contains(out.Draft.Body, "> Hello there") || strings.Contains(out.Draft.Body, "<") {
		t.Errorf("quote = %q, %v", out.Draft.Body, err)
	}
}

func TestDraftsNeedDraftPermission(t *testing.T) {
	env := draftEnv(t)
	if _, err := Call(t.Context(), env, Tag, DraftNew, DraftNewIn{}); !errors.Is(err, ErrPermission) {
		t.Errorf("tag-level draft: %v", err)
	}
}

func TestAddressSuggest(t *testing.T) {
	env := draftEnv(t)
	got, err := Call(t.Context(), env, Read, AddressSuggest, SuggestIn{Prefix: "ALI"})
	if err != nil || len(got) == 0 || got[0].Address != "alice@example.org" {
		t.Errorf("suggest = %+v, %v", got, err)
	}
}

// Scripts and agents write the whole message in one call.
func TestDraftsFromScripts(t *testing.T) {
	env := draftEnv(t)
	n, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{To: []string{"a@x.org"}, Cc: []string{"c@x.org"}, Bcc: []string{"b@x.org"}, Subject: "s"})
	if err != nil || !slices.Equal(n.Draft.Cc, []string{"c@x.org"}) || !slices.Equal(n.Draft.Bcc, []string{"b@x.org"}) {
		t.Errorf("new = %+v, %v", n.Draft, err)
	}
	id := idOf(t, env, `subject:"read one"`)
	r, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id, Body: "Sounds good.\n"})
	if err != nil || !strings.HasPrefix(r.Draft.Body, "Sounds good.\n\n") || !strings.Contains(r.Draft.Body, "> hello read one") {
		t.Errorf("reply body = %q, %v", r.Draft.Body, err)
	}
	f, err := Call(t.Context(), env, Draft, DraftForward, DraftForwardIn{ID: id, To: []string{"bob@x.org"}, Body: "FYI"})
	if err != nil || !slices.Equal(f.Draft.To, []string{"bob@x.org"}) || !strings.HasPrefix(f.Draft.Body, "FYI\n\n") ||
		!strings.Contains(f.Draft.Body, "hello read one") {
		t.Errorf("forward = %+v, %v", f.Draft, err)
	}
	if got, err := Call(t.Context(), env, Read, DraftShow, DraftIDIn{ID: f.ID}); err != nil || !slices.Equal(got.Draft.To, f.Draft.To) {
		t.Errorf("forward recipients not saved: %+v, %v", got.Draft, err)
	}
}

// Frontends change recipients and attachments without editing the file.
func TestDraftSet(t *testing.T) {
	env := draftEnv(t)
	d, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{Subject: "s", Body: "Hello\n"})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Call(t.Context(), env, Draft, DraftSet, DraftSetIn{ID: d.ID, To: `bob@x.org, "Doe, Jane" <jane@x.org>`, Attach: []string{file}})
	if err != nil || !slices.Equal(out.Draft.To, []string{"bob@x.org", `"Doe, Jane" <jane@x.org>`}) || !slices.Equal(out.Draft.Attach, []string{file}) ||
		!strings.HasPrefix(out.Draft.Body, "Hello\n") || len(out.To) != 2 {
		t.Fatalf("set = %+v, %v", out, err)
	}
	again, err := Call(t.Context(), env, Read, DraftShow, DraftIDIn{ID: d.ID})
	if err != nil || !slices.Equal(again.Draft.Attach, []string{file}) || again.Draft.Body != out.Draft.Body {
		t.Errorf("not saved: %+v, %v", again.Draft, err)
	}
	if _, err := Call(t.Context(), env, Tag, DraftSet, DraftSetIn{ID: d.ID}); !errors.Is(err, ErrPermission) {
		t.Errorf("tag-level set = %v", err)
	}
}

// A file given relative to the working directory is kept by where it is: a
// draft may be sent from another directory, where that name is another
// file or none.
func TestDraftAttachRelativePaths(t *testing.T) {
	env := draftEnv(t)
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	t.Chdir(dir)
	id := idOf(t, env, `subject:"read one"`)
	n, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{To: []string{"bob@x.org"}, Subject: "s", Attach: []string{"a.txt", "~/menu.pdf"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id, Attach: []string{"b.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Call(t.Context(), env, Draft, DraftForward, DraftForwardIn{ID: id, To: []string{"bob@x.org"}, Attach: []string{"c.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Call(t.Context(), env, Draft, DraftSet, DraftSetIn{ID: n.ID, Attach: []string{"./d.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{at("a.txt"), "~/menu.pdf", at("d.txt")}; !slices.Equal(s.Draft.Attach, want) { // ~/ stays as typed
		t.Errorf("new, then set: attach = %q; want %q", s.Draft.Attach, want)
	}
	text, err := os.ReadFile(n.Path) // the user adds one in the editor
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.Path, []byte(strings.Replace(string(text), "d.txt\n", "d.txt, e.txt\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), env, Draft, DraftUpdate, DraftIDIn{ID: n.ID}); err != nil {
		t.Fatal(err)
	}

	t.Chdir(t.TempDir())
	for _, want := range []struct {
		id     string
		attach []string
	}{
		{n.ID, []string{at("a.txt"), "~/menu.pdf", at("d.txt"), at("e.txt")}},
		{r.ID, []string{at("b.txt")}},
		{f.ID, []string{at("c.txt")}},
	} {
		got, err := Call(t.Context(), env, Read, DraftShow, DraftIDIn{ID: want.id})
		if err != nil || !slices.Equal(got.Draft.Attach, want.attach) {
			t.Errorf("attach = %q, %v; want %q", got.Draft.Attach, err, want.attach)
		}
		for _, p := range got.Problems {
			if strings.Contains(p.Text, ".txt") {
				t.Errorf("from another directory: %s", p.Text)
			}
		}
	}
}

// The editor file separates files with commas: a path holding one would
// come back as two other paths.
func TestDraftAttachRefusesAComma(t *testing.T) {
	env := draftEnv(t)
	if _, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{Attach: []string{"/tmp/a,b.txt"}}); !errors.Is(err, ErrUsage) {
		t.Errorf("a comma in the name: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "x,y")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if _, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{Attach: []string{"a.txt"}}); !errors.Is(err, ErrUsage) {
		t.Errorf("a comma in the working directory: %v", err)
	}
}

// Quitting the editor without saving drops a draft nothing was written in.
func TestDraftUpdateDiscardsUntouchedDraft(t *testing.T) {
	env := draftEnv(t)
	n, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := Call(t.Context(), env, Draft, DraftUpdate, DraftIDIn{ID: n.ID}); err != nil || !out.Discarded {
		t.Errorf("untouched new draft: %+v, %v", out, err)
	}
	r, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: idOf(t, env, `subject:"read one"`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.Path, []byte(strings.Replace(compose.Render(r.Draft), "\n\n", "\n\nOK.", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // written once: kept, even when later left untouched
		if out, err := Call(t.Context(), env, Draft, DraftUpdate, DraftIDIn{ID: r.ID}); err != nil || out.Discarded {
			t.Fatalf("edited reply: %+v, %v", out, err)
		}
	}
	if list, _ := Call(t.Context(), env, Read, DraftList, struct{}{}); len(list) != 1 || list[0].ID != r.ID {
		t.Errorf("drafts = %+v", list)
	}
}

// Review: text given up front (a script, --body-file) is never dropped as
// "untouched".
func TestDraftWithGivenTextIsKept(t *testing.T) {
	env := draftEnv(t)
	inputs := []func() (DraftOut, error){
		func() (DraftOut, error) {
			return Call(t.Context(), env, Draft, DraftNew, DraftNewIn{Body: "Dear Bob\n"})
		},
		func() (DraftOut, error) {
			return Call(t.Context(), env, Draft, DraftNew, DraftNewIn{To: []string{"bob@x.org"}})
		},
		func() (DraftOut, error) {
			return Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: idOf(t, env, `subject:"read one"`), Body: "OK"})
		},
		func() (DraftOut, error) {
			return Call(t.Context(), env, Draft, DraftForward, DraftForwardIn{ID: idOf(t, env, `subject:"read one"`), To: []string{"bob@x.org"}})
		},
	}
	for i, start := range inputs {
		d, err := start()
		if err != nil {
			t.Fatal(err)
		}
		if out, err := Call(t.Context(), env, Draft, DraftUpdate, DraftIDIn{ID: d.ID}); err != nil || out.Discarded {
			t.Errorf("input %d: discarded (%v)", i, err)
		}
	}
}

// Review: a line break in a header value would make a header of its own in
// the editor file (a hidden Bcc).
func TestDraftInputsRefuseControlCharacters(t *testing.T) {
	env := draftEnv(t)
	bad := []DraftNewIn{
		{Subject: "hi\nBcc: evil@x.org"},
		{To: []string{"a@x.org\nBcc: evil@x.org"}},
		{Cc: []string{"a@x.org\r"}},
		{Attach: []string{"/tmp/a\nBcc: evil@x.org"}},
	}
	for _, in := range bad {
		if _, err := Call(t.Context(), env, Draft, DraftNew, in); !errors.Is(err, ErrUsage) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	d, err := Call(t.Context(), env, Draft, DraftNew, DraftNewIn{Subject: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), env, Draft, DraftSet, DraftSetIn{ID: d.ID, To: "a@x.org\nBcc: evil@x.org"}); !errors.Is(err, ErrUsage) {
		t.Errorf("draft.set: %v", err)
	}
	id := idOf(t, env, `subject:"read one"`)
	if _, err := Call(t.Context(), env, Draft, DraftForward, DraftForwardIn{ID: id, To: []string{"b@x.org\nBcc: e@x.org"}}); !errors.Is(err, ErrUsage) {
		t.Errorf("forward: %v", err)
	}
}

// Mail arrives with CRLF line endings: the quote in the editor file must
// not show them (^M in vim), nor invisible characters from a hostile mail.
func TestReplyQuoteIsCleanText(t *testing.T) {
	env := draftEnv(t)
	out, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: idOf(t, env, `subject:"read one"`)})
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(out.Path)
	if err != nil || strings.ContainsRune(string(file), '\r') || !strings.Contains(string(file), "> hello read one") {
		t.Errorf("editor file %q, %v", file, err)
	}
}

// Deferred (e): scripts add copies and files to replies and forwards.
func TestReplyAndForwardWithCcAndFiles(t *testing.T) {
	env := draftEnv(t)
	id := idOf(t, env, `subject:"read one"`)
	file := filepath.Join(t.TempDir(), "notes.txt")
	writeFile(t, file, "notes")
	r, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id, Cc: []string{"carol@x.org"}, Attach: []string{file}})
	if err != nil || !slices.Contains(r.Draft.Cc, "carol@x.org") || !slices.Equal(r.Draft.Attach, []string{file}) {
		t.Errorf("reply = %+v, %v", r.Draft, err)
	}
	f, err := Call(t.Context(), env, Draft, DraftForward, DraftForwardIn{ID: id, To: []string{"bob@x.org"}, Cc: []string{"dan@x.org"}, Attach: []string{file}})
	if err != nil || !slices.Equal(f.Draft.Cc, []string{"dan@x.org"}) || !slices.Equal(f.Draft.Attach, []string{file}) {
		t.Errorf("forward = %+v, %v", f.Draft, err)
	}
	if _, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id, Cc: []string{"a@x.org\nBcc: e@x.org"}}); !errors.Is(err, ErrUsage) {
		t.Errorf("control character in Cc: %v", err)
	}
}

// Review: the quote's attribution and a forward's header give the time in
// UTC: in local time they told the original sender the replier's offset
// from UTC (outgoing Date headers are UTC for the same reason).
func TestQuotedDatesAreUTC(t *testing.T) {
	t.Setenv("TZ", "Asia/Kolkata") // +05:30
	env := draftEnv(t)
	r, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: idOf(t, env, `subject:"read one"`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Draft.Body, "09:30 UTC") {
		t.Errorf("attribution not in UTC:\n%s", r.Draft.Body)
	}
}

// A name completes by any of its words, from the word's start only.
func TestAddressSuggestMatchesNameWords(t *testing.T) {
	env := draftEnv(t)
	root := filepath.Join(t.TempDir(), "more")
	writeFile(t, filepath.Join(root, "Inbox", "cur", maildirName("9", "S")),
		strings.Replace(mail("9@x", "hi"), "alice@example.org", `"Dana Smith" <ds@corp.example>`, 1))
	if _, err := Call(t.Context(), env, Delete, ImportRun, ImportIn{Path: root, Account: "personal"}); err != nil {
		t.Fatal(err)
	}
	for prefix, want := range map[string]int{"smi": 1, "Dana": 1, "mith": 0, "ds@": 1} {
		got, err := Call(t.Context(), env, Read, AddressSuggest, SuggestIn{Prefix: prefix})
		if err != nil || len(got) != want || (want == 1 && got[0].Address != "ds@corp.example") {
			t.Errorf("suggest %q = %+v, %v", prefix, got, err)
		}
	}
}

// A second reply to the same message resumes the draft already written,
// rather than start another from zero; one on its way (in the outbox) is
// left alone. Without Resume (scripts), a reply is always a new draft.
func TestReplyResumesItsDraft(t *testing.T) {
	env, _ := sendEnv(t, smtptest.Options{})
	id := idOf(t, env, `subject:"read one"`)
	first, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []DraftReplyIn{{ID: id, Resume: true}, {ID: id, All: true, Resume: true}} {
		again, err := Call(t.Context(), env, Draft, DraftReply, in)
		if err != nil || again.ID != first.ID || !again.Resumed {
			t.Errorf("reply %+v = %s (resumed %v), %v; want draft %s", in, again.ID, again.Resumed, err, first.ID)
		}
	}
	if fresh, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id}); err != nil || fresh.ID == first.ID || fresh.Resumed {
		t.Errorf("reply without Resume = %s, %v", fresh.ID, err)
	}
	other := idOf(t, env, `subject:"unread two"`)
	if out, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: other, Resume: true}); err != nil || out.Resumed {
		t.Errorf("reply to another message resumed %s, %v", out.ID, err)
	}
	if _, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id, Resume: true, Body: "x"}); !errors.Is(err, ErrUsage) {
		t.Errorf("resume with a body = %v", err)
	}

	// Queue every reply to it: the next one starts afresh.
	list, err := Call(t.Context(), env, Read, DraftList, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.SourceHash != "" && strings.HasPrefix(d.SourceHash, id) {
			if _, err := Call(t.Context(), env, Send, MsgSend, SendIn{DraftID: d.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if out, err := Call(t.Context(), env, Draft, DraftReply, DraftReplyIn{ID: id, Resume: true}); err != nil || out.Resumed {
		t.Errorf("resumed a draft in the outbox: %s, %v", out.ID, err)
	}
}
