package main

import (
	"strings"

	"charm.land/lipgloss/v2"
)

var hotkeys = [...]struct{ key, description string }{
	{"", "Normal mode"},
	{"j / k", "Select next / previous session"},
	{"/", "Edit the search query"},
	{"Enter", "Resume selected session"},
	{"c", "Resume and move shell (wrapper needed)"},
	{"n / N", "Next / previous search match"},
	{"Ctrl+D / U", "Scroll preview half a page"},
	{"y", "Copy session ID"},
	{"Y", "Copy resume command"},
	{"s", "Cycle All / Pi / Codex"},
	{"a", "Toggle archived sessions"},
	{"q / Esc", "Quit pesh"},
	{"?", "Show hotkeys"},
	{"", "Search mode"},
	{"Enter", "Apply the query"},
	{"Esc", "Cancel edits"},
	{"", "Either mode"},
	{"Tab / Shift+Tab", "Cycle Folder / Repo / Global forward / backward"},
	{"↑ / ↓", "Select next / previous session"},
	{"PgUp / PgDn", "Scroll the preview by one page"},
}

func (m *picker) helpRows() int { return max(1, min(len(hotkeys), m.height-10)) }

func (m *picker) scrollHelp(delta int) {
	m.helpTop = max(0, min(m.helpTop+delta, len(hotkeys)-m.helpRows()))
}

func (m *picker) renderHelp(base string, g geometry, t theme) string {
	width := min(52, g.width-2)
	room := m.helpRows()
	start := min(m.helpTop, len(hotkeys)-room)
	body := make([]string, 0, room)
	for _, item := range hotkeys[start : start+room] {
		if item.key == "" {
			body = append(body, t.muted.Bold(true).Render(item.description))
			continue
		}
		description := item.description
		if m.switchCommand != "" {
			switch description {
			case "Resume selected session":
				description = "Switch to selected session"
			case "Resume and move shell (wrapper needed)":
				description = "Unavailable in switch mode"
			}
		}
		body = append(body, t.accent.Render(padded(item.key, 13))+description)
	}
	footer := keyHint(t, "Esc / ?", "close")
	if room < len(hotkeys) {
		footer += "  " + keyHint(t, "j/k", "scroll")
	}
	body = append(body, fit(footer, width-4))
	lines := panel(t.border, t.conversation, "Hotkeys", width, room+3, body)
	x, y := (m.width-width)/2, (m.height-len(lines))/2
	popup := lipgloss.NewLayer(strings.Join(lines, "\n")).X(x).Y(y).Z(1)
	// Only the popup covers cells. Do not dim or replace the surrounding UI.
	return lipgloss.NewCompositor(lipgloss.NewLayer(base), popup).Render()
}
