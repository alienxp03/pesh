package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestVimModeUsesSeparateNavigationAndSearchKeys(t *testing.T) {
	var state atomic.Pointer[progress]
	state.Store(&progress{})
	m := &picker{ctx: context.Background(), shared: &state, input: textinput.New(), width: 100, height: 25, rows: []session{{ID: 1}, {ID: 2}}}
	key := func(code rune, text string) tea.Cmd {
		t.Helper()
		_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: code, Text: text}))
		return cmd
	}
	key('j', "j")
	if m.cursor != 1 || m.input.Value() != "" || m.input.Focused() {
		t.Fatal("j did not navigate in Normal mode")
	}
	key('k', "k")
	if m.cursor != 0 {
		t.Fatal("k did not navigate in Normal mode")
	}
	key('x', "x")
	if m.input.Value() != "" {
		t.Fatal("text entry worked in Normal mode")
	}
	key('/', "/")
	if !m.searchMode || !m.input.Focused() {
		t.Fatal("slash did not enter Search mode")
	}
	for _, ch := range "jq/k" {
		key(ch, string(ch))
	}
	if m.input.Value() != "jq/k" || m.cursor != 0 {
		t.Fatalf("search text: %q", m.input.Value())
	}
	m.pending = false // Results are ready, so Enter would otherwise resume a row.
	if cmd := key(tea.KeyEnter, ""); cmd != nil || m.searchMode || m.input.Focused() || m.input.Value() != "jq/k" {
		t.Fatal("Enter did not apply the query without resuming")
	}
	key('/', "/")
	key('x', "x")
	if cmd := key(tea.KeyEsc, ""); cmd == nil || m.searchMode || m.input.Focused() || m.input.Value() != "jq/k" {
		t.Fatal("Esc did not cancel the edit and restore the confirmed query")
	}
	key(tea.KeyTab, "")
	if !m.all || m.input.Value() != "jq/k" || m.searchMode {
		t.Fatal("scope change did not keep Normal mode and the query")
	}
	for _, quit := range []struct {
		code rune
		text string
	}{{'q', "q"}, {tea.KeyEsc, ""}} {
		cmd := key(quit.code, quit.text)
		if cmd == nil {
			t.Fatal("quit did not return a command")
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatal("expected quit message in Normal mode")
		}
	}
}

func TestFastDoubleEnterQueuesOnlyNormalModeResume(t *testing.T) {
	m := &picker{input: textinput.New(), pending: true, searchMode: true}
	enter := tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter})
	m.Update(enter)
	if m.searchMode || m.resumeAfterList {
		t.Fatal("applying the search queued a resume")
	}
	m.Update(enter)
	if !m.resumeAfterList {
		t.Fatal("normal Enter was lost while waiting for results")
	}
	m.enterSearch()
	if m.resumeAfterList {
		t.Fatal("reopening search did not cancel the queued resume")
	}
}

func TestNormalModePreviewShortcuts(t *testing.T) {
	m := &picker{width: 110, height: 28, preview: previewFrame{lines: make([]string, 100), matches: []int{4, 20, 60}}}
	key := func(code rune, text string, mod tea.KeyMod) {
		m.Update(tea.KeyPressMsg(tea.Key{Code: code, Text: text, Mod: mod}))
	}
	key('n', "n", 0)
	if m.matchCursor != 1 || m.scroll <= 4 {
		t.Fatalf("next did not jump: %d, %d", m.matchCursor, m.scroll)
	}
	key('N', "N", 0)
	if m.matchCursor != 0 || m.scroll > 4 {
		t.Fatalf("previous did not jump: %d, %d", m.matchCursor, m.scroll)
	}
	before := m.scroll
	key('d', "", tea.ModCtrl)
	if want := before + m.previewRoom()/2; m.scroll != want {
		t.Fatalf("half page down: got %d want %d", m.scroll, want)
	}
	key('u', "", tea.ModCtrl)
	if m.scroll != before {
		t.Fatalf("half page up: got %d want %d", m.scroll, before)
	}
}

func TestHotkeysGuideOpensScrollsAndCloses(t *testing.T) {
	m := &picker{width: 80, height: 13, input: textinput.New()}
	press := func(code rune, txt string) tea.Cmd {
		_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: code, Text: txt}))
		return cmd
	}
	press('?', "?")
	if !m.helpOpen || !strings.Contains(ansi.Strip(m.render()), "Hotkeys") {
		t.Fatal("hotkeys not visible")
	}
	press('j', "j")
	if m.helpTop != 1 {
		t.Fatal("compact help did not scroll")
	}
	press(tea.KeyEsc, "")
	if m.helpOpen {
		t.Fatal("Esc did not close the guide")
	}
	press('?', "?")
	if m.helpTop != 0 {
		t.Fatal("guide did not reopen at the top")
	}
	if cmd := press('q', "q"); cmd != nil || m.helpOpen {
		t.Fatal("q should close the guide without quitting")
	}
}

func TestHotkeysPopupKeepsThePickerVisible(t *testing.T) {
	m := &picker{width: 120, height: 32, helpOpen: true, input: textinput.New(), cwd: "/demo/checkout", rows: []session{{Title: "Existing row"}}}
	m.preview.lines = []string{"Existing conversation"}
	text := ansi.Strip(m.render())
	for _, label := range []string{"pesh · /demo/checkout", "Existing row", "Sessions", "? help", "Hotkeys", "Copy session ID"} {
		if !strings.Contains(text, label) {
			t.Fatalf("popup obscured %q", label)
		}
	}
	y := (m.height - m.helpRows() - 3) / 2
	header := strings.Split(text, "\n")[y]
	labelAt := strings.Index(header, "Hotkeys")
	if labelAt < 0 {
		t.Fatalf("popup is not vertically centered: %q", header)
	}
	edgeAt := strings.LastIndex(header[:labelAt], "╭─")
	if edgeAt < 0 || ansi.StringWidth(header[:edgeAt]) != (m.width-52)/2 {
		t.Fatalf("popup is not horizontally centered: %q", header)
	}
}

func TestHeaderShowsScopeOnOneLine(t *testing.T) {
	t.Setenv("HOME", "/home/demo")
	m := &picker{cwd: "/home/demo/workspace/aurora", input: textinput.New(), width: 80, height: 24}
	head := func() string { return strings.TrimSpace(ansi.Strip(strings.SplitN(m.render(), "\n", 2)[0])) }
	if got := head(); got != "pesh · ~/workspace/aurora" {
		t.Fatalf("current header: %q", got)
	}
	m.all = true
	if got := head(); got != "pesh · Global" {
		t.Fatalf("global header: %q", got)
	}
}
