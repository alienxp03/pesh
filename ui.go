package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

type tickMsg time.Time
type listMsg struct {
	seq          uint64
	rows         []session
	repoFolders  []string
	repoRevision uint64
	err          error
}
type previewMsg struct {
	seq   uint64
	frame previewFrame
	jump  bool
	err   error
}
type projectMsg map[string]projectRef
type sessionIDMsg struct{ path, id string }

type resumeMsg struct {
	err error
	cwd string
}
type expireNoticeMsg uint64

type resumeAction uint8

const (
	resumeNone resumeAction = iota
	resumeOnly
	resumeAndChangeDir
)

type locationScope uint8

const (
	scopeFolder locationScope = iota
	scopeRepo
	scopeGlobal
)

type picker struct {
	ctx                           context.Context
	db                            *sql.DB
	cwd                           string
	location                      locationScope
	project                       projectRef
	repoFolders                   []string
	repoRevision                  uint64
	scope                         searchScope
	shared                        *atomic.Pointer[progress]
	progress                      progress
	input                         textinput.Model
	searchMode                    bool
	queryBeforeSearch             string
	rows                          []session
	cursor, scroll, width, height int
	matchCursor                   int
	listSeq, previewSeq           uint64
	requestedRevision             uint64
	listCancel, previewCancel     context.CancelFunc
	pending, previewLoading       bool
	resumeAfterList               resumeAction
	chdirFile, switchCommand      string
	switching                     bool
	preview                       previewFrame
	markdown                      *markdownCache
	projects                      map[string]projectRef
	sessionIDs                    map[string]string
	dark                          bool
	listTop                       int
	helpOpen                      bool
	helpTop                       int
	notice                        string
	noticeID                      uint64
	err                           error
}

func runUI(ctx context.Context, db *sql.DB, cwd string, global bool, scope searchScope, state *atomic.Pointer[progress], switchCommand string) error {
	input := textinput.New()
	input.Prompt = "Search  "
	input.Placeholder = "/ to search names, prompts, and replies"
	input.CharLimit = 512
	m := &picker{ctx: ctx, db: db, cwd: cwd, project: resolveProject(cwd), scope: scope, shared: state, progress: *state.Load(), input: input, width: 80, height: 24, dark: true, markdown: &markdownCache{}}
	m.chdirFile = os.Getenv("PESH_CHDIR_FILE")
	m.switchCommand = switchCommand
	if global {
		m.location = scopeGlobal
	}
	m.styleInput()
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (m *picker) Init() tea.Cmd {
	return tea.Batch(m.loadList(false), tick(), tea.RequestBackgroundColor)
}

func tick() tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *picker) loadList(reset bool) tea.Cmd {
	if m.listCancel != nil {
		m.listCancel()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.listCancel = cancel
	m.listSeq++
	revision := m.shared.Load().revision
	m.requestedRevision = revision
	seq, query := m.listSeq, strings.TrimSpace(m.input.Value())
	scope := m.scope
	location, project := m.location, m.project
	if location == scopeFolder {
		scope.cwd = m.cwd
	}
	if location == scopeRepo && m.repoRevision == revision {
		scope.repoFolders = m.repoFolders
	}
	if reset {
		m.pending = true
		m.resumeAfterList = resumeNone
		m.preview, m.previewLoading = previewFrame{}, false
		m.cursor, m.listTop = 0, 0
		m.scroll, m.matchCursor = 0, 0
		m.previewSeq++
		if m.previewCancel != nil {
			m.previewCancel()
		}
	}
	return func() tea.Msg {
		defer cancel()
		if reset {
			timer := time.NewTimer(20 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return nil
			}
		}
		result := listMsg{seq: seq}
		if location == scopeRepo && scope.repoFolders == nil {
			result.repoFolders, result.err = repoSessionFolders(ctx, m.db, project)
			if result.err != nil {
				return result
			}
			result.repoRevision = revision
			scope.repoFolders = result.repoFolders
		}
		result.rows, result.err = searchSessions(ctx, m.db, query, scope)
		if ctx.Err() != nil {
			return nil
		}
		return result
	}
}

func (m *picker) loadPreview(jump bool) tea.Cmd {
	if m.previewCancel != nil {
		m.previewCancel()
	}
	m.previewSeq++
	if jump {
		m.scroll = 0
		m.preview = previewFrame{}
	}
	if m.pending || len(m.rows) == 0 {
		m.previewLoading = false
		return nil
	}
	jump = jump || (m.previewLoading && len(m.preview.lines) == 0)
	m.previewLoading = true
	ctx, cancel := context.WithCancel(m.ctx)
	m.previewCancel = cancel
	seq, row, query := m.previewSeq, m.rows[m.cursor], strings.TrimSpace(m.input.Value())
	includeArchive := m.scope.includeArchive
	width, theme, cache := m.previewWidth(), pickerTheme(m.dark), m.markdown
	return func() tea.Msg {
		defer cancel()
		data, err := previewSession(ctx, m.db, row.ID, query, includeArchive)
		var frame previewFrame
		if err == nil {
			data.source = row.Source
			frame = layoutTranscript(ctx, data, query, width, theme, cache)
		}
		if ctx.Err() != nil {
			return nil
		}
		return previewMsg{seq, frame, jump, err}
	}
}

func (m *picker) loadProjects() tea.Cmd {
	if len(m.rows) == 0 {
		return nil
	}
	rows := m.rows
	if m.location != scopeGlobal {
		rows = rows[m.cursor : m.cursor+1]
	}
	if m.projects == nil {
		m.projects = make(map[string]projectRef)
	}
	var paths []string
	for _, row := range rows {
		if _, known := m.projects[row.CWD]; !known {
			m.projects[row.CWD] = folderProject(row.CWD)
			paths = append(paths, row.CWD)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	return func() tea.Msg {
		names := make(projectMsg, len(paths))
		for _, path := range paths {
			names[path] = resolveProject(path)
		}
		return names
	}
}

func (m *picker) loadSessionID() tea.Cmd {
	if m.pending || len(m.rows) == 0 {
		return nil
	}
	if m.rows[m.cursor].Source == sourceCodex {
		return nil
	}
	path := m.rows[m.cursor].Path
	if m.sessionIDs == nil {
		m.sessionIDs = make(map[string]string)
	}
	if _, ok := m.sessionIDs[path]; ok {
		return nil
	}
	m.sessionIDs[path] = ""
	return func() tea.Msg { return sessionIDMsg{path, readSessionID(path)} }
}

func resumeCommand(s session, action resumeAction) tea.Cmd {
	fail := func(err error) tea.Cmd { return func() tea.Msg { return resumeMsg{err: err} } }
	name, args, err := resumeInvocation(s)
	if err != nil {
		return fail(err)
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return fail(fmt.Errorf("%s is not on PATH", name))
	}
	cmd := exec.Command(path, args...)
	cmd.Dir = s.CWD
	// The shell handoff belongs to this picker, not to nested pickers.
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "PESH_CHDIR_FILE=")
	})
	var cwd string
	if action == resumeAndChangeDir {
		cwd, err = filepath.Abs(s.CWD)
		if err != nil {
			return fail(err)
		}
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return resumeMsg{err: err, cwd: cwd} })
}

func resumeInvocation(s session) (string, []string, error) {
	if s.Archived {
		return "", nil, fmt.Errorf("unarchive this Codex session before resuming it")
	}
	if info, err := os.Stat(s.CWD); err != nil || !info.IsDir() {
		return "", nil, fmt.Errorf("session folder is missing or inaccessible: %s", s.CWD)
	}
	if s.Source == sourceCodex {
		if !isCodexID(s.NativeID) {
			return "", nil, fmt.Errorf("this session has no usable Codex thread ID")
		}
		return "codex", []string{"resume", s.NativeID}, nil
	}
	if info, err := os.Stat(s.Path); err != nil || !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("session file is missing or inaccessible: %s", s.Path)
	}
	return "pi", []string{"--session", s.Path}, nil
}

func (m *picker) enterSearch() tea.Cmd {
	m.resumeAfterList = resumeNone
	m.searchMode = true
	m.queryBeforeSearch = m.input.Value()
	m.input.Placeholder = "Search names, prompts, and replies"
	m.input.CursorEnd()
	return m.input.Focus()
}

func (m *picker) leaveSearch(apply bool) tea.Cmd {
	m.searchMode = false
	m.input.Placeholder = "/ to search names, prompts, and replies"
	m.input.Blur()
	previous := m.queryBeforeSearch
	m.queryBeforeSearch = ""
	if !apply && previous != m.input.Value() {
		m.err = nil
		m.input.SetValue(previous)
		return m.loadList(true)
	}
	return nil
}

func (m *picker) selectNext(forward bool) tea.Cmd {
	if m.pending || len(m.rows) == 0 || !m.moveSelection(forward) {
		return nil
	}
	return tea.Batch(m.loadPreview(true), m.loadSessionID())
}

func (m *picker) copySelected(command bool) tea.Cmd {
	if m.pending || len(m.rows) == 0 {
		return nil
	}
	row := m.rows[m.cursor]
	return copySession(m.ctx, row, m.sessionIDs[row.Path], command)
}

func (m *picker) resumeSelected(action resumeAction) tea.Cmd {
	if m.switching {
		return nil
	}
	if action == resumeAndChangeDir && m.switchCommand != "" {
		m.err = fmt.Errorf("resume and change folder is unavailable in switch mode")
		return nil
	}
	if action == resumeAndChangeDir && m.chdirFile == "" {
		m.err = fmt.Errorf("changing the shell folder requires the pesh shell wrapper (see README)")
		return nil
	}
	if m.pending {
		m.resumeAfterList = action
		return nil
	}
	if len(m.rows) > 0 {
		row := m.rows[m.cursor]
		if m.switchCommand != "" {
			m.switching = true
			m.err = nil
			ctx, db, command := m.ctx, m.db, m.switchCommand
			return func() tea.Msg { return switchMsg{switchSession(ctx, db, command, row)} }
		}
		return resumeCommand(row, action)
	}
	return nil
}

func (m *picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		oldWidth := m.previewWidth()
		m.width, m.height = msg.Width, msg.Height
		// Leave room for the panel, prompt, and textinput's trailing cursor.
		m.input.SetWidth(max(1, msg.Width-15))
		m.keepSelectionVisible()
		if oldWidth != m.previewWidth() {
			return m, m.loadPreview(false)
		}
		return m, nil
	case tea.BackgroundColorMsg:
		if dark := msg.IsDark(); dark != m.dark {
			m.dark = dark
			m.styleInput()
			return m, m.loadPreview(false)
		}
		return m, nil
	case tickMsg:
		m.progress = *m.shared.Load()
		if m.progress.revision != m.requestedRevision && !m.pending {
			return m, tea.Batch(tick(), m.loadList(false))
		}
		return m, tick()
	case listMsg:
		if msg.seq != m.listSeq {
			return m, nil
		}
		action := m.resumeAfterList
		m.resumeAfterList = resumeNone
		if msg.err != nil {
			m.pending = false
			m.rows = nil
			m.preview, m.previewLoading = previewFrame{}, false
			m.err = msg.err
			return m, nil
		}
		if msg.repoFolders != nil {
			m.repoFolders, m.repoRevision = msg.repoFolders, msg.repoRevision
		}
		var selected session
		if !m.pending && len(m.rows) > 0 {
			selected = m.rows[m.cursor]
		}
		m.rows = msg.rows
		m.pending = false
		m.cursor = max(0, min(m.cursor, len(m.rows)-1))
		if action != resumeNone && len(m.rows) > 0 {
			m.keepSelectionVisible()
			return m, tea.Batch(m.loadPreview(true), m.loadProjects(), m.loadSessionID(), m.resumeSelected(action))
		}
		for i, s := range m.rows {
			if s.ID == selected.ID {
				m.cursor = i
				if s.Modified.Equal(selected.Modified) {
					m.keepSelectionVisible()
					var reload tea.Cmd
					if s.hasMessageTimes != selected.hasMessageTimes || s.sourceRevision != selected.sourceRevision ||
						s.hasSubagentMatch || selected.hasSubagentMatch {
						reload = m.loadPreview(false)
					}
					return m, tea.Batch(reload, m.loadProjects(), m.loadSessionID())
				}
				break
			}
		}
		m.keepSelectionVisible()
		return m, tea.Batch(m.loadPreview(true), m.loadProjects(), m.loadSessionID())
	case sessionIDMsg:
		m.sessionIDs[msg.path] = msg.id
		return m, nil
	case projectMsg:
		for path, project := range msg {
			m.projects[path] = project
		}
		m.keepSelectionVisible()
		return m, nil
	case previewMsg:
		if msg.seq == m.previewSeq {
			m.preview, m.previewLoading = msg.frame, false
			if msg.jump {
				m.jumpPreview()
			} else {
				m.matchCursor = min(m.matchCursor, max(0, len(m.preview.matches)-1))
			}
			if msg.err != nil {
				m.err = msg.err
			}
		}
		return m, nil
	case copyMsg:
		m.notice = msg.notice
		m.err = msg.err
		m.noticeID++
		if msg.err != nil {
			return m, nil
		}
		id := m.noticeID
		return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return expireNoticeMsg(id) })
	case expireNoticeMsg:
		if uint64(msg) == m.noticeID {
			m.notice = ""
		}
		return m, nil
	case switchMsg:
		m.switching = false
		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}
		return m, tea.Quit
	case resumeMsg:
		if msg.err != nil {
			m.err = msg.err
			return m, nil
		}
		if msg.cwd != "" {
			if err := os.WriteFile(m.chdirFile, []byte(msg.cwd+"\x00"), 0o600); err != nil {
				m.err = fmt.Errorf("pass folder to shell: %w", err)
				return m, nil
			}
		}
		return m, tea.Quit
	case tea.KeyPressMsg:
		key := msg.String()
		if m.helpOpen {
			switch key {
			case "?", "esc", "q":
				m.helpOpen = false
			case "ctrl+c":
				return m, tea.Quit
			case "j", "down":
				m.scrollHelp(1)
			case "k", "up":
				m.scrollHelp(-1)
			case "pgdown":
				m.scrollHelp(m.helpRows())
			case "pgup":
				m.scrollHelp(-m.helpRows())
			}
			return m, nil
		}
		if !m.searchMode {
			switch key {
			case "/":
				return m, m.enterSearch()
			case "?":
				m.helpOpen, m.helpTop = true, 0
				return m, nil
			case "y", "Y":
				return m, m.copySelected(key == "Y")
			case "c":
				return m, m.resumeSelected(resumeAndChangeDir)
			case "s":
				switch m.scope.source {
				case sourcePi:
					m.scope.source = sourceCodex
				case sourceCodex:
					m.scope.source = ""
				default:
					m.scope.source = sourcePi
				}
				m.err = nil
				return m, m.loadList(true)
			case "a":
				m.scope.includeArchive = !m.scope.includeArchive
				m.err = nil
				return m, m.loadList(true)
			case "q":
				return m, tea.Quit
			case "j", "k":
				return m, m.selectNext(key == "j")
			case "n", "N":
				m.stepMatch(key == "n")
				return m, nil
			case "ctrl+d", "ctrl+u":
				m.scrollPreview(key == "ctrl+d", true)
				return m, nil
			}
		}
		switch key {
		case "esc":
			if m.searchMode {
				return m, m.leaveSearch(false)
			}
			return m, tea.Quit
		case "ctrl+c":
			return m, tea.Quit
		case "tab", "shift+tab":
			switch {
			case key == "shift+tab" && m.location == scopeGlobal && m.project.isGit():
				m.location = scopeRepo
			case key == "shift+tab" && m.location == scopeRepo:
				m.location = scopeFolder
			case m.location == scopeGlobal:
				m.location = scopeFolder
			case key == "tab" && m.location == scopeFolder && m.project.isGit():
				m.location = scopeRepo
			default:
				m.location = scopeGlobal
			}
			m.err = nil
			return m, m.loadList(true)
		case "up", "down":
			return m, m.selectNext(key == "down")
		case "pgup", "pgdown":
			m.scrollPreview(key == "pgdown", false)
			return m, nil
		case "enter":
			if m.searchMode {
				return m, m.leaveSearch(true)
			}
			return m, m.resumeSelected(resumeOnly)
		}
	}
	if !m.searchMode {
		return m, nil
	}
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if before != m.input.Value() {
		m.err = nil
		return m, tea.Batch(cmd, m.loadList(true))
	}
	return m, cmd
}

func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r == '\n' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}
