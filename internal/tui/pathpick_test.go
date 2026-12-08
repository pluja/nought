// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// fakeHome makes a home directory to browse: two folders, a file and a
// hidden file.
func fakeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	for _, dir := range []string{"Documents", "Downloads"} {
		if err := os.Mkdir(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"notes.txt", ".hidden", filepath.Join("Downloads", "report.pdf")} {
		if err := os.WriteFile(filepath.Join(home, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// newReviewModel is on the review screen of a new message.
func newReviewModel(t *testing.T) Model {
	t.Helper()
	m, _ := newSendModel(t)
	m.editFile = fakeEditor(func(s string) string { return strings.Replace(s, "To: ", "To: bob@example.org", 1) })
	m = drive(t, m, key("c"))
	if m.composing == nil {
		t.Fatalf("no review screen:\n%s", screen(m))
	}
	return m
}

func attached(m Model) []string {
	if m.composing == nil {
		return nil
	}
	return m.composing.Draft.Attach
}

func TestAttachCompletesPathsWithTab(t *testing.T) {
	fakeHome(t)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	s := screen(m)
	if m.input.Value() != "~/" || !strings.Contains(s, "Documents/") || !strings.Contains(s, "notes.txt") ||
		strings.Contains(s, ".hidden") {
		t.Fatalf("a should list the home directory, hidden files aside:\n%s", s)
	}
	m = drive(t, m, keys("Do")...)
	m = drive(t, m, key("tab")) // Documents and Downloads agree on no more
	if m.input.Value() != "~/Do" || strings.Contains(screen(m), "notes.txt") {
		t.Fatalf("after Do + tab: %q\n%s", m.input.Value(), screen(m))
	}
	m = drive(t, m, key("w"), key("tab"))
	if m.input.Value() != "~/Downloads/" || !strings.Contains(screen(m), "report.pdf") {
		t.Fatalf("tab should open the only match: %q\n%s", m.input.Value(), screen(m))
	}
	m = drive(t, m, key("tab"), key("enter"))
	if got := attached(m); !slices.Equal(got, []string{"~/Downloads/report.pdf"}) || m.inputKind != inputNone {
		t.Fatalf("attached %q, input %d\n%s", got, m.inputKind, screen(m))
	}
	if !strings.Contains(screen(m), "Attach:  ~/Downloads/report.pdf") {
		t.Errorf("the review screen does not show the file:\n%s", screen(m))
	}
}

func TestAttachPicksWithArrows(t *testing.T) {
	fakeHome(t)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	down := tea.KeyPressMsg{Code: tea.KeyDown}
	m = drive(t, m, down, down, key("enter")) // Downloads: a folder opens
	if m.input.Value() != "~/Downloads/" || m.inputKind != inputAttach {
		t.Fatalf("enter on a folder should open it: %q", m.input.Value())
	}
	m = drive(t, m, down, key("enter"))
	if got := attached(m); !slices.Equal(got, []string{"~/Downloads/report.pdf"}) {
		t.Fatalf("attached %q", got)
	}
}

func TestAttachTypedFolderOpensIt(t *testing.T) {
	fakeHome(t)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m = drive(t, m, keys("Documents")...)
	m = drive(t, m, key("enter"))
	if m.input.Value() != "~/Documents/" || m.inputKind != inputAttach || len(attached(m)) != 0 {
		t.Fatalf("enter on a typed folder: %q, attached %q", m.input.Value(), attached(m))
	}
}

func TestAttachRelativePathBecomesAbsolute(t *testing.T) {
	home := fakeHome(t)
	t.Chdir(home)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m.input.SetValue("notes.txt")
	m = drive(t, m, key("enter"))
	if got := attached(m); !slices.Equal(got, []string{filepath.Join(home, "notes.txt")}) {
		t.Fatalf("attached %q, want the absolute path: a draft may be sent from elsewhere", got)
	}
}

func TestAttachDroppedFile(t *testing.T) {
	home := fakeHome(t)
	file := filepath.Join(home, "My File.pdf")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m = drive(t, m, tea.PasteMsg{Content: "'" + file + "' "}, key("enter"))
	if got := attached(m); !slices.Equal(got, []string{file}) {
		t.Fatalf("attached %q, want %q", got, file)
	}
}

func TestDroppedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("terminals on Windows paste plain paths")
	}
	tests := []struct {
		pasted, want string
		ok           bool
	}{
		{"'/home/me/My File.pdf' ", "/home/me/My File.pdf", true},
		{`"/home/me/a.pdf"`, "/home/me/a.pdf", true},
		{`/home/me/My\ File\ \(1\).pdf`, "/home/me/My File (1).pdf", true},
		{"file:///home/me/My%20File.pdf", "/home/me/My File.pdf", true},
		{"~/a.pdf", "~/a.pdf", true},
		{"Downloads", "", false},
		{"'/a.pdf'\n'/b.pdf'", "", false},
	}
	for _, tt := range tests {
		got, ok := droppedPath(tt.pasted)
		if got != tt.want || ok != tt.ok {
			t.Errorf("droppedPath(%q) = %q, %v; want %q, %v", tt.pasted, got, ok, tt.want, tt.ok)
		}
	}
}

// Text pasted that is not a whole path is typed where the cursor is.
func TestAttachPastedTextIsTyped(t *testing.T) {
	fakeHome(t)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m = drive(t, m, tea.PasteMsg{Content: "Downl"}, key("tab"))
	if m.input.Value() != "~/Downloads/" {
		t.Errorf("value %q", m.input.Value())
	}
}

func TestMatchPath(t *testing.T) {
	home := fakeHome(t)
	names := func(entries []pathEntry) []string {
		var out []string
		for _, e := range entries {
			out = append(out, e.name)
		}
		return out
	}
	tests := []struct {
		typed    string
		dirsOnly bool
		want     []string
	}{
		{"~/", false, []string{"Documents", "Downloads", "notes.txt"}},
		{"~/", true, []string{"Documents", "Downloads"}},
		{"~/.", false, []string{".hidden"}},
		{"~/no", false, []string{"notes.txt"}},
		{"~/NO", false, []string{"notes.txt"}},
		{home + "/Downloads/", false, []string{"report.pdf"}},
		{"~/missing/", false, nil},
	}
	for _, tt := range tests {
		if got := names(matchPath(tt.typed, tt.dirsOnly)); !slices.Equal(got, tt.want) {
			t.Errorf("matchPath(%q, %v) = %q, want %q", tt.typed, tt.dirsOnly, got, tt.want)
		}
	}
}

func TestMatchPathFollowsLinkedFolders(t *testing.T) {
	home := fakeHome(t)
	if err := os.Symlink(filepath.Join(home, "Documents"), filepath.Join(home, "docs")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	got := matchPath("~/do", true)
	if !slices.ContainsFunc(got, func(e pathEntry) bool { return e.name == "docs" && e.isDir }) {
		t.Errorf("a link to a folder should be offered as a folder: %+v", got)
	}
}

func TestCompletionStopsAtCharacterBoundary(t *testing.T) {
	home := fakeHome(t)
	for _, name := range []string{"café.txt", "cafè.txt"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m = drive(t, m, keys("ca")...)
	m = drive(t, m, key("tab"))
	if m.input.Value() != "~/caf" {
		t.Errorf("value %q, want ~/caf", m.input.Value())
	}
}

func TestPathListLeavesOutHostileNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow control characters in file names")
	}
	home := fakeHome(t)
	if err := os.WriteFile(filepath.Join(home, "evil\x1b]0;pwned\x07.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	if r := m.render(); strings.Contains(r, "\x1b]0;") || strings.Contains(screen(m), "evil") {
		t.Errorf("a file name with an escape sequence should not be listed:\n%q", r)
	}
}

func TestSaveDirListsFolders(t *testing.T) {
	fakeHome(t)
	m := newTestModel(t, 120, 30)
	m, cmd := m.startInput(inputSaveDir, "~/")
	m = drive(t, m, run(cmd)...)
	s := screen(m)
	if !strings.Contains(s, "Documents/") || strings.Contains(s, "notes.txt") || !strings.Contains(s, "enter save here") {
		t.Errorf("the save prompt should list folders only:\n%s", s)
	}
}

// A name with hidden characters could pass for another file once cleaned
// for the screen, and the text input drops the characters that tell them
// apart: such files are not offered.
func TestMatchPathSkipsDisguisedNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow control characters in file names")
	}
	home := fakeHome(t)
	for _, name := range []string{"zz\x07top.txt", "zztop.txt", "photo\u202efdp.exe"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for typed, want := range map[string][]string{"~/zz": {"zztop.txt"}, "~/photo": nil} {
		var got []string
		for _, e := range matchPath(typed, false) {
			got = append(got, e.name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("matchPath(%q) = %q, want %q", typed, got, want)
		}
	}
}

func TestDroppedPathEdgeCases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("terminals on Windows paste plain paths")
	}
	tests := []struct {
		pasted, want string
		ok           bool
	}{
		{"'/a.pdf' '/b.pdf' ", "", false},                      // several files
		{`/a\ b.pdf /c.pdf`, "", false},                        // several files, escaped
		{`'/home/me/it'\''s.pdf' `, "/home/me/it's.pdf", true}, // an apostrophe, as GNOME Terminal quotes it
		{"/home/me/photo\u202efdp.exe", "", false},             // a disguised name
		{"'/a.pdf\t'", "", false},
	}
	for _, tt := range tests {
		got, ok := droppedPath(tt.pasted)
		if got != tt.want || ok != tt.ok {
			t.Errorf("droppedPath(%q) = %q, %v; want %q, %v", tt.pasted, got, ok, tt.want, tt.ok)
		}
	}
}

// A path pasted as it is, unquoted, keeps its spaces and backslashes when
// that file exists.
func TestDroppedPathTakesExistingPathAsIs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("backslash is the separator on Windows")
	}
	dir := t.TempDir()
	for _, name := range []string{`a\b.pdf`, "My File.pdf"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, ok := droppedPath(path); got != path || !ok {
			t.Errorf("droppedPath(%q) = %q, %v", path, got, ok)
		}
	}
}

func TestPathListFitsNarrowScreen(t *testing.T) {
	home := fakeHome(t)
	for i := range 17 {
		if err := os.WriteFile(filepath.Join(home, "file"+strconv.Itoa(i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := newReviewModel(t)
	m = drive(t, m, tea.WindowSizeMsg{Width: 50, Height: 30}, key("a"))
	for _, line := range strings.Split(screen(m), "\n") {
		if w := ansi.StringWidth(line); w > 50 {
			t.Errorf("line %d columns wide on a 50-column screen: %q", w, line)
		}
	}
}

func TestAttachTildeOpensHome(t *testing.T) {
	fakeHome(t)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m.input.SetValue("~")
	m = drive(t, m, key("enter"))
	if m.input.Value() != "~/" || m.inputKind != inputAttach || len(attached(m)) != 0 {
		t.Errorf("~ + enter: %q, attached %q", m.input.Value(), attached(m))
	}
}

// Text pasted into the prompt is cleaned like any other text on screen.
func TestAttachPasteIsSanitized(t *testing.T) {
	fakeHome(t)
	m := newReviewModel(t)
	m = drive(t, m, key("a"))
	m = drive(t, m, tea.PasteMsg{Content: "photo\u202efdp"})
	if strings.ContainsRune(m.input.Value(), '\u202e') {
		t.Errorf("a bidi override reached the prompt: %q", m.input.Value())
	}
}
