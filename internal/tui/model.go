// SPDX-License-Identifier: AGPL-3.0-or-later

// Package tui is nought's terminal interface: a keyboard-first view for
// Inbox Zero triage. Like the CLI, it is a frontend over internal/ops and
// contains no mail logic of its own. It always shows where a message lives:
// still on a server, leaving soon, or only in the local archive.
package tui

import (
	"context"
	"image/color"
	"io"
	"slices"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/pluja/nought/internal/config"
	"github.com/pluja/nought/internal/ops"
	"github.com/pluja/nought/internal/render"
)

// Permissions: the TUI acts for the local user. Everyday actions use the
// tag level; sync, the trash and deleting for good (all of which delete
// mail, some later) use the highest.
const (
	permTag    = ops.Tag
	permDelete = ops.Delete
)

// Default views.
const (
	queryInbox   = "tag:inbox"
	queryUnread  = "is:unread"
	queryFlagged = "is:flagged"
	queryAll     = ""
	queryTrash   = "tag:deleted"
	queryArchive = "-tag:inbox" // dealt with (searches leave the trash out)
)

type focus int

const (
	focusList focus = iota
	focusReader
	focusSidebar
)

type inputKind int

const (
	inputNone inputKind = iota
	inputSearch
	inputTags
	inputPalette
	inputLinkNumber
	inputConfirmDelete
	inputConfirmEmptyTrash
	inputTo             // the review screen's To line
	inputAttach         // a file to attach
	inputConfirmDiscard // discard a draft (m.discarding)
	inputSaveDir        // where to save the open message's attachments
)

// sideItem is one entry in the sidebar.
type sideItem struct {
	label   string
	query   string
	count   int    // -1 when not counted
	heading string // shown above this item, to start a section
}

// undoEntry reverts one tag change, on one message or many: a step for
// each group of messages that changed alike, so each gets back exactly
// the tags it had.
type undoEntry struct {
	steps []undoStep
	what  string
}

type undoStep struct {
	msgs        []ops.MessageRef
	add, remove []string
}

// tagReq is a queued tag change, on one message or on the marked ones.
// Changes run one at a time, in the order the keys were pressed.
type tagReq struct {
	msgs        []ops.MessageOut
	add, remove []string
	what        string // "" for changes that are not undoable (mark read on open)
	note        string // said after what, once done
	noteAccount string // the account note is about
	undo        *undoEntry
}

// msgKey identifies a message: ids are unique within an account only.
type msgKey struct{ id, account string }

func keyOf(msg ops.MessageOut) msgKey { return msgKey{msg.ID, msg.Account} }

// styles use the terminal's own 16-color palette, so they follow the
// user's theme (light or dark) instead of imposing one.
type styles struct {
	plain, title, accent, dim, bold, warn, errText lipgloss.Style
	unreadDot, flag, tag, italic, link             lipgloss.Style
	local, server, leaving                         lipgloss.Style   // where a message lives
	quote                                          []lipgloss.Style // quote levels (bars, attributions), repeating
	selBG, markBG                                  color.Color
}

func newStyles() styles {
	c := lipgloss.Color
	s := lipgloss.NewStyle()
	return styles{
		plain:     s,
		title:     s.Bold(true).Foreground(c("6")),
		accent:    s.Foreground(c("6")),
		dim:       s.Faint(true),
		bold:      s.Bold(true),
		warn:      s.Foreground(c("3")),
		errText:   s.Foreground(c("1")).Bold(true),
		unreadDot: s.Foreground(c("4")).Bold(true),
		flag:      s.Foreground(c("3")).Bold(true),
		tag:       s.Foreground(c("5")),
		italic:    s.Italic(true),
		link:      s.Foreground(c("4")).Underline(true),
		local:     s.Foreground(c("2")),
		server:    s.Foreground(c("4")),
		leaving:   s.Foreground(c("3")),
		// Blue, magenta, cyan, green: four hues apart in most themes, so a
		// level can be followed down the screen; never yellow, the warning.
		quote:  []lipgloss.Style{s.Foreground(c("4")), s.Foreground(c("5")), s.Foreground(c("6")), s.Foreground(c("2"))},
		selBG:  c("8"),
		markBG: c("4"), // marked rows: blue, apart from the cursor's grey
	}
}

// Model is the whole TUI state. Bubble Tea passes it by value.
//
// It keeps the program's context: a Bubble Tea model lives as long as the
// program, and its commands must stop when the program is cancelled. This
// is the one deliberate exception to "never store a context".
type Model struct {
	ctx  context.Context
	env  *ops.Env
	send func(tea.Msg) // delivers progress from background work
	now  func() time.Time
	st   styles

	width, height int
	prefs         config.TUI

	query     string
	searchGen int // results of older searches are ignored
	msgs      []ops.MessageOut
	searchErr string // why the last search failed, shown in the empty list
	more      bool
	cursor    int
	offset    int

	focus   focus
	sidebar bool
	side    []sideItem
	sideIdx int

	open         *ops.ShowOut
	openKey      string // message, width and tags the reader content was built for
	links        []render.Link
	showLinks    bool
	linkPick     int // >0: the confirmation box for this link is open
	openURL      func(string) error
	showGen      int    // results of older show requests are ignored
	bodyPrefer   string // "html" or "plain" once the user switched with v; "" follows the config
	previewSeq   int    // debounces previews while moving
	previewWait  time.Duration
	reader       viewport.Model
	inputKind    inputKind
	input        textinput.Model
	inputTargets []ops.MessageOut // the messages a tag or save prompt acts on
	pathEntries  []pathEntry      // the attach and save prompts: entries matching the typed path
	pathPick     int              // >0: the highlighted entry in pathEntries, counted from 1
	tagQueue     []tagReq
	tagBusy      bool
	status       []ops.AccountStatusOut
	notice       string
	noticeErr    bool             // the notice reports a failure
	deleting     []ops.MessageOut // the messages D asks about
	// marked: messages chosen for a batch action (x, V, *), as they were
	// when marked. ranging: V is on, marking from the anchor message to
	// the cursor.
	marked      map[msgKey]ops.MessageOut
	ranging     bool
	rangeAnchor msgKey
	markGen     int  // results of an older * are ignored
	markingAll  bool // a * is loading: actions wait for it
	trashDays   int  // how long the trash keeps mail (for its header)
	deletionOn  bool // some account deletes handled mail from its server (for the help)
	// deletionNoted: accounts for which the user was told this session that
	// archiving leaves mail on the server (deletion is off).
	deletionNoted map[string]bool
	syncing       bool
	syncAuto      bool // the running sync was started by the schedule
	syncAccept    bool // the running sync applies held mass removals
	syncEvery     time.Duration
	// syncSchedule numbers schedules: a manual sync starts a new one, and
	// ticks of older ones are ignored.
	syncSchedule int
	syncFailures int // in a row; the wait doubles with each
	syncCancel   context.CancelFunc
	quitting     bool
	syncLines    []string
	help         bool
	helpTop      int // first help line shown
	pendingG     bool
	undo         []undoEntry
	// Waiting for queued tag changes to be saved before acting.
	quitAfterSaves, undoAfterSaves bool

	// Writing mail.
	composing      *ops.DraftOut // the review screen shows while set
	editing        string        // the draft open in the editor
	startingDraft  bool          // a draft is being created (r, R, f, c)
	discarding     string        // the draft the discard question is about
	editFile       func(path string) tea.Cmd
	sendingID      string // the outbox entry in its undo window
	sendingSubject string
	sendingAfter   time.Time // the end of its undo window
	quitSending    bool      // quitting waits for the queued mail to go
	suggestions    []string  // addresses for the To input
	drafts         []ops.DraftInfo
	outbox         []ops.OutboxEntry
	draftIdx       int
	// after runs a timer (tea.Tick); tests replace it.
	after func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
}

// Options configure Run.
type Options struct {
	Input  io.Reader
	Output io.Writer
	// OpenURL opens a link in the user's browser; nil uses the system's
	// default handler.
	OpenURL func(string) error
	// Editor is the command that edits drafts, e.g. ["vim"]; nil uses vi.
	Editor []string
}

// Run starts the TUI and returns when the user quits.
func Run(ctx context.Context, env *ops.Env, opts Options) error {
	m := newModel(ctx, env)
	progOpts := []tea.ProgramOption{tea.WithContext(ctx)}
	if opts.Input != nil {
		progOpts = append(progOpts, tea.WithInput(opts.Input))
	}
	if opts.Output != nil {
		progOpts = append(progOpts, tea.WithOutput(opts.Output))
	}
	if opts.OpenURL != nil {
		m.openURL = opts.OpenURL
	}
	m.editFile = execEditor(opts.Editor)
	sender := &sendBox{}
	m.send = sender.send
	p := tea.NewProgram(m, progOpts...)
	sender.p = p
	_, err := p.Run()
	if err != nil && ctx.Err() != nil {
		return nil //nolint:nilerr // interrupted (Ctrl-C): a normal way to leave
	}
	return err
}

// sendBox lets background work reach the program after it is created.
type sendBox struct{ p *tea.Program }

func (s *sendBox) send(msg tea.Msg) {
	if s.p != nil {
		s.p.Send(msg)
	}
}

func newModel(ctx context.Context, env *ops.Env) Model {
	in := textinput.New()
	in.Prompt = ""
	m := Model{
		ctx:         ctx,
		env:         env,
		send:        func(tea.Msg) {},
		now:         env.Now,
		st:          newStyles(),
		previewWait: previewDelay,
		trashDays:   config.DefaultTrashDays,
		query:       queryInbox,
		sidebar:     true,
		input:       in,
		reader:      viewport.New(),
		editFile:    execEditor(nil),
		openURL:     openInBrowser,
		after:       tea.Tick,
	}
	if cfg, err := env.Config(); err == nil {
		m.prefs = cfg.TUI
		m.trashDays = cfg.TrashKeepDays()
		m.deletionOn = slices.ContainsFunc(cfg.Accounts, func(a config.Account) bool { return a.DeletionEnabled() })
		if len(cfg.Accounts) > 0 {
			m.syncEvery = cfg.TUI.SyncInterval()
		}
	}
	return m
}

// Init loads the first view.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.search(m.query, m.searchGen), m.loadStatus(), m.loadSidebar()}
	if m.syncEvery > 0 {
		gen := m.syncSchedule
		cmds = append(cmds, func() tea.Msg { return autoSyncMsg{gen: gen} }) // sync on start
	}
	return tea.Batch(cmds...)
}
