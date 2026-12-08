// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"cmp"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/pluja/nought/internal/render"
)

// pathEntry is a file or directory offered while a path is typed.
type pathEntry struct {
	name  string
	isDir bool
}

// maxPathRows is how many entries the list shows at once.
const maxPathRows = 10

func (m Model) pathInput() bool { return m.inputKind == inputAttach || m.inputKind == inputSaveDir }

// listPath lists the entries matching the typed path. It reads at once,
// not in the background, so Tab and Enter always act on what was typed: a
// local directory reads in far less than a frame.
func (m Model) listPath() Model {
	m.pathEntries, m.pathPick = matchPath(m.input.Value(), m.inputKind == inputSaveDir), 0
	return m
}

// matchPath lists the entries of the typed path's directory whose names
// start with its last part, ignoring case, directories first. Hidden
// entries are offered once the last part starts with a dot. A directory
// that cannot be read offers nothing: the path may be half typed.
func matchPath(typed string, dirsOnly bool) []pathEntry {
	dir, base := splitPath(typed)
	dir = expandHome(cmp.Or(dir, "."))
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	lowerBase := strings.ToLower(base)
	var out []pathEntry
	for _, e := range list {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") ||
			!strings.HasPrefix(strings.ToLower(name), lowerBase) || !plainName(name) {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(dir, name))
			isDir = err == nil && info.IsDir()
		}
		if isDir || !dirsOnly {
			out = append(out, pathEntry{name: name, isDir: isDir})
		}
	}
	slices.SortStableFunc(out, func(a, b pathEntry) int {
		if a.isDir != b.isDir {
			if a.isDir {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	return out
}

// plainName: the name has no control, hidden or direction-changing
// characters. Such a name is not offered: cleaned for the screen it could
// pass for another file, and the text input drops the characters that tell
// them apart.
func plainName(name string) bool {
	return render.Sanitize(name) == name && !strings.ContainsAny(name, "\t\n")
}

// splitPath cuts a typed path after its last separator.
func splitPath(typed string) (dir, base string) {
	i := strings.LastIndexAny(typed, "/"+string(filepath.Separator))
	return typed[:i+1], typed[i+1:]
}

// expandHome expands a leading "~/", as the attach and save operations
// do, and a bare "~".
func expandHome(p string) string {
	if p == "~" {
		p = "~/"
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// pathKey handles the keys that pick a path; handled is false for the keys
// left to the text input.
func (m Model) pathKey(key string) (_ Model, _ tea.Cmd, handled bool) {
	switch key {
	case "up", "ctrl+p":
		m.pathPick = max(m.pathPick-1, 0)
	case "down", "ctrl+n":
		m.pathPick = min(m.pathPick+1, len(m.pathEntries))
	case "tab":
		return m.completePath(), nil, true
	case "enter":
		m, cmd := m.submitPath()
		return m, cmd, true
	default:
		return m, nil, false
	}
	return m, nil, true
}

// completePath completes the typed path, as a shell does: to the
// highlighted or only entry, else as far as all entries agree.
func (m Model) completePath() Model {
	if len(m.pathEntries) == 0 {
		return m
	}
	switch {
	case m.pathPick > 0:
		return m.setPath(m.pathEntries[m.pathPick-1])
	case len(m.pathEntries) == 1:
		return m.setPath(m.pathEntries[0])
	}
	dir, base := splitPath(m.input.Value())
	shared := m.pathEntries[0].name
	for _, e := range m.pathEntries[1:] {
		for !strings.HasPrefix(e.name, shared) {
			shared = shared[:len(shared)-1]
		}
	}
	for !utf8.ValidString(shared) { // cut inside a character the names differ in
		shared = shared[:len(shared)-1]
	}
	if len(shared) <= len(base) {
		return m
	}
	return m.typePath(dir + shared)
}

// setPath puts an entry in the prompt; a directory then lists its own.
func (m Model) setPath(e pathEntry) Model {
	dir, _ := splitPath(m.input.Value())
	if e.isDir {
		return m.typePath(dir + e.name + "/")
	}
	return m.typePath(dir + e.name)
}

func (m Model) typePath(path string) Model {
	m.input.SetValue(path)
	m.input.CursorEnd()
	return m.listPath()
}

// submitPath acts on the highlighted entry, or else on the typed path. A
// directory cannot be attached, so the attach prompt opens it instead.
func (m Model) submitPath() (Model, tea.Cmd) {
	kind, value := m.inputKind, strings.TrimSpace(m.input.Value())
	if m.pathPick > 0 {
		e := m.pathEntries[m.pathPick-1]
		if kind == inputAttach && e.isDir {
			return m.setPath(e), nil
		}
		dir, _ := splitPath(value)
		value = dir + e.name
	} else if kind == inputAttach && isDir(value) {
		return m.typePath(strings.TrimSuffix(value, "/") + "/"), nil
	}
	m.inputKind = inputNone
	m.input.Blur()
	m.pathEntries, m.pathPick = nil, 0
	if kind == inputAttach && value != "" {
		// The draft keeps the path, and may be sent from another directory.
		abs, err := absPath(value)
		if err != nil {
			m.notice, m.noticeErr = "attach: "+err.Error(), true
			return m, nil
		}
		value = abs
	}
	return m.submit(kind, value)
}

func isDir(path string) bool {
	info, err := os.Stat(expandHome(path))
	return err == nil && info.IsDir()
}

// absPath makes a path typed relative to the working directory absolute;
// "~/" paths stay as typed.
func absPath(p string) (string, error) {
	if strings.HasPrefix(p, "~/") {
		return p, nil
	}
	return filepath.Abs(p)
}

// pastePath takes a path pasted into a path prompt. A whole path, such as
// a terminal pastes for a file dropped on it, replaces what was typed;
// other text is cleaned and typed where the cursor is.
func (m Model) pastePath(msg tea.PasteMsg) (Model, tea.Cmd) {
	if p, ok := droppedPath(msg.Content); ok {
		return m.typePath(p), nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(tea.PasteMsg{Content: render.Sanitize(msg.Content)})
	return m.listPath(), cmd
}

// droppedPath reads the path a terminal pastes for a file dropped on it:
// as it is, quoted ('/a b.pdf'), escaped (/a\ b.pdf) or as a file:// URL.
// ok is false for anything else, such as part of a path, several files or
// a name that is not plain.
func droppedPath(text string) (_ string, ok bool) {
	s := strings.TrimSpace(text)
	if !plainName(s) {
		return "", false
	}
	var p string
	switch {
	case exists(s):
		p, ok = s, true
	case strings.HasPrefix(s, "file://"):
		u, err := url.Parse(s)
		p, ok = filepath.FromSlash(u.Path), err == nil
	case len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'':
		// An apostrophe in the name is quoted as '\''; any other quote
		// means several quoted files.
		inner := s[1 : len(s)-1]
		p, ok = strings.ReplaceAll(inner, `'\''`, "'"), !strings.Contains(strings.ReplaceAll(inner, `'\''`, ""), "'")
	case len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"':
		p = s[1 : len(s)-1]
		ok = !strings.Contains(p, `"`)
	case filepath.Separator == '/':
		p, ok = unescapeShell(s)
	}
	if !ok || !filepath.IsAbs(p) && !strings.HasPrefix(p, "~/") {
		return "", false
	}
	return p, true
}

func exists(path string) bool {
	_, err := os.Stat(expandHome(path))
	return err == nil
}

// unescapeShell drops the backslashes a shell-style escape puts before
// spaces and other special characters. ok is false for a space left
// unescaped: that separates several files.
func unescapeShell(s string) (_ string, ok bool) {
	var b strings.Builder
	escaped := false
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
			continue
		case r == ' ':
			return "", false
		}
		b.WriteRune(r)
	}
	return b.String(), true
}

// overPathList draws the entries matching the typed path over the bottom
// of the main area, just above the prompt.
func (m Model) overPathList(body string) string {
	if !m.pathInput() {
		return body
	}
	lines := strings.Split(body, "\n")
	rows := max(min(len(m.pathEntries), maxPathRows, len(lines)-1), 0)
	first := min(max(m.pathPick-rows, 0), len(m.pathEntries)-rows)
	list := []string{m.pathListHeader(rows)}
	for i, e := range m.pathEntries[first : first+rows] {
		list = append(list, m.pathRow(e, first+i+1 == m.pathPick))
	}
	copy(lines[len(lines)-len(list):], list)
	return strings.Join(lines, "\n")
}

func (m Model) pathListHeader(rows int) string {
	verb := "attach"
	if m.inputKind == inputSaveDir {
		verb = "save here"
	}
	var text string
	switch n := len(m.pathEntries); {
	case n == 0:
		text = "nothing matches · enter " + verb
	case n > rows:
		text = strconv.Itoa(n) + " matches, " + strconv.Itoa(rows) + " shown · tab completes · ↑↓ pick · enter " + verb
	default:
		text = "tab completes · ↑↓ pick · enter " + verb
	}
	line := m.st.dim.Render("── " + text + " ")
	return fit(line+m.st.dim.Render(strings.Repeat("─", max(m.width-ansi.StringWidth(line), 0))), m.width, 1)
}

func (m Model) pathRow(e pathEntry, picked bool) string {
	name, style := render.SanitizeLine(e.name), m.st.plain
	if e.isDir {
		name, style = name+"/", m.st.accent
	}
	row := pad(ansi.Truncate("  "+name, m.width, "…"), m.width)
	if picked {
		return style.Background(m.st.selBG).Render(row)
	}
	return style.Render(row)
}
