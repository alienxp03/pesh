package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const modifiedTimeFormat = "02 Jan 2006 · 3:04 PM"

type theme struct {
	accent, muted, border, active, role, match, warn lipgloss.Style
	sessions, details, conversation                  lipgloss.Style
	dark                                             bool
}

var projectColors = [...]struct{ light, dark string }{
	{"#854d0e", "#fde68a"}, {"#1e40af", "#bfdbfe"},
	{"#6b21a8", "#e9d5ff"}, {"#166534", "#bbf7d0"},
	{"#9d174d", "#fbcfe8"}, {"#075985", "#a5f3fc"},
	{"#9a3412", "#fed7aa"}, {"#3730a3", "#c7d2fe"},
}

func projectStyle(name string, dark bool) lipgloss.Style {
	hash := uint32(2166136261)
	for i := 0; i < len(name); i++ {
		hash = (hash ^ uint32(name[i])) * 16777619
	}
	pair := projectColors[hash%uint32(len(projectColors))]
	pick := pair.light
	if dark {
		pick = pair.dark
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(pick)).Bold(true)
}

func pickerTheme(dark bool) theme {
	color := func(light, night string) lipgloss.Style {
		pick := light
		if dark {
			pick = night
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color(pick))
	}
	badge := func(lightFG, lightBG, darkFG, darkBG string) lipgloss.Style {
		bg := lightBG
		if dark {
			bg = darkBG
		}
		return color(lightFG, darkFG).Background(lipgloss.Color(bg)).Bold(true)
	}
	return theme{
		dark:         dark,
		sessions:     badge("#115e59", "#ccfbf1", "#99f6e4", "#134e4a"),
		details:      badge("#92400e", "#fef3c7", "#fde68a", "#713f12"),
		conversation: badge("#5b21b6", "#ede9fe", "#ddd6fe", "#4c1d95"),
		accent:       color("#0f766e", "#5eead4").Bold(true),
		muted:        color("#475569", "#94a3b8"),
		border:       color("#64748b", "#536475"),
		active:       lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Background(lipgloss.Color("#155e75")).Bold(true),
		role:         color("#1d4ed8", "#93c5fd").Bold(true),
		match:        color("#92400e", "#fde68a").Bold(true).Underline(true),
		warn:         color("#9a3412", "#fdba74").Bold(true),
	}
}

func (m *picker) styleInput() {
	t := pickerTheme(m.dark)
	styles := textinput.DefaultStyles(m.dark)
	styles.Focused.Prompt = t.accent
	styles.Focused.Placeholder = t.muted
	styles.Blurred.Prompt = t.muted
	styles.Blurred.Placeholder = t.muted
	m.input.SetStyles(styles)
}

func line(text string) string           { return strings.Join(strings.Fields(clean(text)), " ") }
func fit(text string, width int) string { return ansi.Truncate(text, max(1, width), "…") }
func middleFit(text string, width int) string {
	length := ansi.StringWidth(text)
	if length <= width {
		return text
	}
	if width <= 1 {
		return "…"
	}
	head := width / 2
	tail := width - head - 1
	return ansi.Truncate(text, head, "") + "…" + ansi.TruncateLeft(text, length-tail, "")
}

func padded(text string, width int) string {
	text = fit(text, width)
	return text + strings.Repeat(" ", max(0, width-ansi.StringWidth(text)))
}

type geometry struct {
	width, listWidth, previewWidth           int
	listHeight, detailsHeight, previewHeight int
	stacked                                  bool
}

func pickerGeometry(width, height int) geometry {
	total := max(5, height-7)
	g := geometry{width: max(25, width-2), listHeight: total, previewHeight: total}
	if width < 75 && height >= 19 {
		g.stacked = true
		g.listWidth, g.previewWidth = g.width, g.width
		g.listHeight = min(10, max(6, total/3))
		g.previewHeight = total - g.listHeight
		if g.previewHeight >= 12 {
			g.detailsHeight = min(8, g.previewHeight-8)
			g.previewHeight -= g.detailsHeight
		}
		return g
	}
	g.listWidth = min(58, max(14, (g.width-1)*2/5))
	g.previewWidth = g.width - 1 - g.listWidth
	if width >= 75 && total >= 9 {
		g.detailsHeight = min(8, total-5)
		g.listHeight -= g.detailsHeight
	}
	return g
}

func (m *picker) previewWidth() int { return pickerGeometry(m.width, m.height).previewWidth - 4 }

func (g geometry) previewHeaderRows() int {
	if g.previewHeight < 6 {
		return 0
	}
	if g.detailsHeight > 0 {
		return 2
	}
	return 3
}

func (m *picker) previewRoom() int {
	g := pickerGeometry(m.width, m.height)
	return max(1, g.previewHeight-2-g.previewHeaderRows())
}

func (m *picker) jumpPreview() {
	m.matchCursor = max(0, m.preview.bestMatch)
	m.jumpToPreviewLine(m.preview.anchor)
}

func (m *picker) stepMatch(forward bool) {
	count := len(m.preview.matches)
	if count == 0 {
		return
	}
	step := -1
	if forward {
		step = 1
	}
	m.matchCursor = (m.matchCursor + step + count) % count
	m.jumpToPreviewLine(max(0, m.preview.matches[m.matchCursor]))
}

func (m *picker) jumpToPreviewLine(anchor int) {
	room := m.previewRoom()
	limit := max(0, len(m.preview.lines)-room)
	m.scroll = limit
	if anchor >= 0 {
		m.scroll = min(limit, max(0, anchor-min(4, room/3)))
		for _, entry := range m.preview.footers {
			if m.scroll == entry.last && entry.last > entry.first && entry.last < anchor {
				// Keep the caption with its message when the match still fits.
				if anchor-entry.first < room {
					m.scroll = entry.first
				} else if entry.last+2 <= limit {
					m.scroll = entry.last + 2
				}
				break
			}
		}
	}
}

func (m *picker) scrollPreview(forward, half bool) {
	room := m.previewRoom()
	delta := max(1, room-1)
	if half {
		delta = max(1, room/2)
	}
	if !forward {
		delta = -delta
	}
	limit := max(0, len(m.preview.lines)-room)
	m.scroll = max(0, min(limit, min(m.scroll, limit)+delta))
}

func (m *picker) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	return view
}

func panel(style, caption lipgloss.Style, label string, width, height int, content []string) []string {
	top := style.Render("╭" + strings.Repeat("─", width-2) + "╮")
	if label != "" {
		title := " " + fit(label, width-6) + " "
		top = style.Render("╭─") + caption.Render(title) + style.Render(strings.Repeat("─", width-3-ansi.StringWidth(title))+"╮")
	}
	edge := style.Render("│")
	out := make([]string, 0, height)
	out = append(out, top)
	for i := 0; i < height-2; i++ {
		text := ""
		if i < len(content) {
			text = content[i]
		}
		out = append(out, edge+" "+padded(text, width-4)+" "+edge)
	}
	return append(out, style.Render("╰"+strings.Repeat("─", width-2)+"╯"))
}

func keyHint(t theme, key, label string) string {
	return t.accent.Render(key) + " " + t.muted.Render(label)
}

func (m *picker) renderHeader(width int, t theme) string {
	mode := t.muted.Render("[Normal]")
	if m.searchMode {
		mode = t.warn.Reverse(true).Render("[Search]")
	}
	leftWidth := width - ansi.StringWidth(mode) - 1
	name := t.accent.Render("pesh") + " "
	var tabs []string
	var active string
	for _, scope := range []struct {
		location locationScope
		label    string
	}{{scopeFolder, "Folder"}, {scopeRepo, "Repo"}, {scopeGlobal, "Global"}} {
		if scope.location == m.location {
			active = t.active.Render("[" + scope.label + "]")
			tabs = append(tabs, active)
		} else if scope.location != scopeRepo || m.project.isGit() {
			tabs = append(tabs, t.muted.Render(scope.label))
		}
	}
	head := name + strings.Join(tabs, " ")
	if ansi.StringWidth(head) > leftWidth {
		head = name + active
	}

	var details []string
	if m.scope.source == sourcePi {
		details = append(details, "Pi")
	} else if m.scope.source == sourceCodex {
		details = append(details, "Codex")
	}
	if m.scope.includeArchive {
		details = append(details, "+Archived")
	}
	if m.location == scopeFolder && m.cwd != "" {
		details = append(details, line(shortHome(m.cwd)))
	} else if m.location == scopeRepo && m.project.name != "" {
		details = append(details, line(m.project.name))
	}
	if m.progress.busy && leftWidth-ansi.StringWidth(head) >= 11 {
		head += "  " + t.warn.Render("Indexing…")
	}
	if room := leftWidth - ansi.StringWidth(head) - 2; room >= 4 && len(details) > 0 {
		head += "  " + t.muted.Render(middleFit(strings.Join(details, " · "), room))
	}
	return padded(head, leftWidth) + " " + mode
}

func (m *picker) render() string {
	if m.width < 32 || m.height < 13 {
		return "pesh: enlarge the terminal (Esc quits)"
	}
	g := pickerGeometry(m.width, m.height)
	t := pickerTheme(m.dark)
	lines := []string{m.renderHeader(g.width, t)}
	lines = append(lines, panel(t.border, t.muted, "", g.width, 3, []string{m.input.View()})...)
	lines = append(lines, "")
	list := m.renderList(g, t)
	if g.detailsHeight > 0 {
		list = append(list, m.renderDetails(g, t)...)
	}
	preview := m.renderPreview(g, t)
	if g.stacked {
		lines = append(lines, list...)
		lines = append(lines, preview...)
	} else {
		for i, row := range list {
			lines = append(lines, row+" "+preview[i])
		}
	}
	scopeHint := keyHint(t, "⇧Tab/Tab", "scope")
	enterAction := "resume"
	if m.switchCommand != "" {
		enterAction = "switch"
	}
	hints := []string{keyHint(t, "/", "search"), scopeHint, keyHint(t, "j/k", "move"), keyHint(t, "?", "help"), keyHint(t, "Enter", enterAction), keyHint(t, "y/Y", "copy")}
	if m.searchMode {
		hints = []string{keyHint(t, "Enter", "apply"), keyHint(t, "Esc", "cancel"), scopeHint, keyHint(t, "↑↓", "move")}
	} else {
		if m.chdirFile != "" && m.switchCommand == "" {
			hints = append(hints, keyHint(t, "c", "resume + cd"))
		}
		hints = append(hints, keyHint(t, "q/Esc", "quit"), keyHint(t, "s", "source"), keyHint(t, "a", "archives"))
	}
	if !m.searchMode && len(m.preview.matches) > 0 {
		hints = append(hints, keyHint(t, "n/N", "matches"))
	}
	if !m.searchMode {
		hints = append(hints, keyHint(t, "Ctrl+U/D", "preview"))
	} else {
		hints = append(hints, keyHint(t, "PgUp/PgDn", "preview"))
	}
	var shown []string
	used := 0
	for _, hint := range hints {
		size := ansi.StringWidth(hint)
		if len(shown) > 0 {
			size += 2
		}
		if used+size > g.width {
			break
		}
		shown = append(shown, hint)
		used += size
	}
	footer := strings.Join(shown, "  ")
	status := ""
	if m.err != nil {
		status = t.warn.Render("Error: " + line(m.err.Error()))
	} else if m.switching {
		status = t.accent.Render("Switching…")
	} else if m.notice != "" {
		status = t.accent.Render(m.notice)
	} else if m.progress.err != nil {
		status = t.warn.Render("Index: " + line(m.progress.err.Error()))
	} else if g.detailsHeight == 0 && !m.pending && len(m.rows) > 0 && m.rows[m.cursor].Source == sourceCodex {
		status = t.muted.Render(sessionSourceLabel(m.rows[m.cursor]))
	}
	lines = append(lines, fit(status, g.width), fit(footer, g.width))
	base := " " + strings.Join(lines, "\n ")
	if m.helpOpen {
		return m.renderHelp(base, g, t)
	}
	return base
}

func (m *picker) renderList(g geometry, t theme) []string {
	count := fmt.Sprint(len(m.rows))
	if len(m.rows) == 100 {
		count = "100 max"
	}
	if m.pending {
		count = "…"
	}
	contentWidth := g.listWidth - 4
	body := make([]string, 0, g.listHeight-2)
	query := strings.TrimSpace(m.input.Value())
	switch {
	case shortQuery(query):
		body = append(body, t.muted.Render("Type 3+ characters to search"))
	case m.pending:
		body = append(body, t.muted.Render("Searching…"))
	case len(m.rows) == 0:
		body = append(body, t.muted.Render("No sessions found"))
		if m.location != scopeGlobal && query == "" {
			body = append(body, keyHint(t, "Tab", "change scope"))
		}
	default:
		lines := m.listLines(g)
		start := min(m.listTop, len(lines))
		end := min(len(lines), start+g.listHeight-2)
		for _, entry := range lines[start:end] {
			if entry.session < 0 {
				body = append(body, projectStyle(entry.project, m.dark).Render(entry.heading))
				continue
			}
			row := m.rows[entry.session]
			selected := entry.session == m.cursor
			prefix := "  "
			if selected {
				prefix = "› "
			}
			if m.location == scopeGlobal {
				prefix = " " + prefix
			}
			if row.Archived {
				prefix += "Archived · "
			}
			if row.Source == sourceCodex {
				prefix += "Codex · "
			}
			title := prefix + line(row.Title)
			if contentWidth >= 37 {
				title = padded(title, contentWidth-8) + "  " + row.Modified.Format("Jan 02")
			}
			if selected {
				title = t.active.Render(padded(title, contentWidth))
			}
			body = append(body, title)
		}
	}
	return panel(t.border, t.sessions, "Sessions · "+count, g.listWidth, g.listHeight, body)
}

func sessionSourceLabel(row session) string {
	switch row.Source {
	case sourcePi:
		return "Pi"
	case sourceCodex:
		switch row.Origin {
		case "app":
			return "Codex Desktop"
		case "cli":
			return "Codex CLI"
		default:
			return "Codex · Origin unknown"
		}
	}
	return "—"
}

func (m *picker) renderDetails(g geometry, t theme) []string {
	room := g.detailsHeight - 2
	width := g.listWidth - 4
	var body []string
	if m.pending || len(m.rows) == 0 {
		body = append(body, t.muted.Render("Select a session for details"))
	} else {
		row := m.rows[m.cursor]
		const labelWidth = 9
		available := width - labelWidth
		add := func(label, value string, wrap bool) {
			prefix := t.muted.Render(padded(label, labelWidth))
			if wrap && ansi.StringWidth(value) > available {
				first := ansi.Truncate(value, available, "")
				rest := strings.TrimPrefix(value, first)
				indent := labelWidth
				if ansi.StringWidth(rest) > available {
					indent = 2
				}
				body = append(body, prefix+first, strings.Repeat(" ", indent)+middleFit(rest, width-indent))
			} else {
				body = append(body, prefix+middleFit(value, available))
			}
		}
		id := line(row.NativeID)
		if id == "" {
			id = line(m.sessionIDs[row.Path])
		}
		if id == "" {
			id = "—"
		}
		// Save the extra row for the ID first, so a UUID fits on most screens.
		spare := max(0, room-5)
		wrapID := spare > 0 && ansi.StringWidth(id) > available
		if wrapID {
			spare--
		}
		add("Source", sessionSourceLabel(row), false)
		if room >= 5 {
			project, ok := m.projects[row.CWD]
			if !ok {
				project = folderProject(row.CWD)
			}
			add("Project", line(project.name), false)
		}
		if room >= 3 {
			add("Folder", line(shortHome(row.CWD)), spare > 0)
		}
		if room >= 4 {
			add("Modified", row.Modified.Format(modifiedTimeFormat), false)
		}
		add("ID", id, wrapID)
	}
	return panel(t.border, t.details, "Details", g.listWidth, g.detailsHeight, body)
}

func (m *picker) renderPreview(g geometry, t theme) []string {
	width := g.previewWidth - 4
	label := "Conversation"
	if m.pending || len(m.rows) == 0 {
		return panel(t.border, t.conversation, label, g.previewWidth, g.previewHeight, []string{t.muted.Render("Select a session to preview")})
	}
	subagentMatch := m.preview.onlySubagents ||
		(m.preview.firstSubagentMatch > 0 && m.matchCursor+1 >= m.preview.firstSubagentMatch)
	if subagentMatch {
		label = "Match in subagent run"
		if ansi.StringWidth(label) > g.previewWidth-6 {
			label = "Subagent"
		}
	}
	var head []string
	if g.previewHeaderRows() > 0 {
		row := m.rows[m.cursor]
		title := t.accent.Render(line(row.Title))
		if m.preview.title != "" {
			title = decorateMatchLine(m.preview.title, 0, m.matchCursor, false, t)
		}
		head = append(head, fit(title, width))
		if g.detailsHeight == 0 {
			stamp := row.Modified.Format(modifiedTimeFormat)
			if m.location != scopeFolder {
				path := line(shortHome(row.CWD))
				const separator = "  ·  "
				if available := width - ansi.StringWidth(stamp+separator); available >= 8 {
					stamp += separator + middleFit(path, available)
				}
			}
			head = append(head, t.muted.Render(fit(stamp, width)))
		}
		head = append(head, "")
	}
	text := m.preview.lines
	room := m.previewRoom()
	offset := min(m.scroll, max(0, len(text)-room))
	if len(text) == 0 {
		status := "No conversation text"
		if m.previewLoading {
			status = "Loading conversation…"
		}
		head = append(head, t.muted.Render(status))
	} else {
		for i := offset; i < min(len(text), offset+room); i++ {
			row := text[i]
			if hit, ok := m.preview.matchLines[i]; ok {
				row = decorateMatchLine(row, hit.next, m.matchCursor, hit.continued, t)
			}
			head = append(head, row)
		}
	}
	if count := len(m.preview.matches); count > 0 {
		counter := fmt.Sprintf("%d/%d", min(m.matchCursor, count-1)+1, count)
		label += " · " + counter + " matches"
		if subagentMatch && ansi.StringWidth(label) > g.previewWidth-6 {
			label = "Subagent · " + counter
			if ansi.StringWidth(label) > g.previewWidth-6 {
				label = "Subagent"
			}
		} else if ansi.StringWidth(label) > g.previewWidth-6 {
			label = counter + " matches"
		}
		if ansi.StringWidth(label) > g.previewWidth-6 {
			label = counter
		}
	} else if len(text) > room && width >= 28 {
		label += fmt.Sprintf(" · %d/%d", offset+1, len(text))
	}
	return panel(t.border, t.conversation, label, g.previewWidth, g.previewHeight, head)
}

type previewFrame struct {
	lines              []string
	footers            []messageRows
	title              string
	anchor             int   // display line to jump to, or -1 for the end
	matches            []int // one row per occurrence; -1 means the pinned session title
	bestMatch          int
	matchLines         map[int]matchLine
	onlySubagents      bool
	firstSubagentMatch int // one-based, or zero when no child matches
}

type matchLine struct {
	next      int
	continued bool
}

type messageRows struct{ first, last int }

// Wrap once in the preview command; drawing and scrolling only read visible lines.
func layoutTranscript(ctx context.Context, data transcript, query string, width int, t theme, cache *markdownCache) previewFrame {
	frame := previewFrame{anchor: -1, bestMatch: -1, onlySubagents: data.onlySubagents}
	if query != "" {
		frame.anchor = 0
	}
	if data.matchedTitle != "" {
		frame.title = paintMatches(strings.ReplaceAll(data.matchedTitle, "\n", " "), t.match, true)
		for range strings.Count(frame.title, matchStartMarker) {
			frame.matches = append(frame.matches, -1)
		}
	}
	palette := newChatPalette(t.dark, data.source)
	for i, msg := range data.messages {
		if ctx.Err() != nil {
			return frame
		}
		if msg.role == "subagent" && frame.firstSubagentMatch == 0 {
			frame.firstSubagentMatch = len(frame.matches) + 1
		}
		if i > 0 {
			frame.lines = append(frame.lines, "")
		}
		if query != "" && i == data.best {
			frame.anchor = len(frame.lines)
		}
		found := false
		first := len(frame.lines)
		lines, footer := layoutMessage(msg, width, t, palette, cache)
		for _, line := range lines {
			row := len(frame.lines)
			if line.starts > 0 || line.continued {
				if frame.matchLines == nil {
					frame.matchLines = make(map[int]matchLine)
				}
				frame.matchLines[row] = matchLine{len(frame.matches), line.continued}
				if !found && i == data.best && line.starts > 0 {
					frame.anchor, frame.bestMatch = row, len(frame.matches)
					found = true
				}
				for range line.starts {
					frame.matches = append(frame.matches, row)
				}
			}
			frame.lines = append(frame.lines, line.text)
		}
		if footer {
			frame.footers = append(frame.footers, messageRows{first, len(frame.lines) - 1})
		}
	}
	if frame.bestMatch < 0 && len(frame.matches) > 0 {
		frame.bestMatch = 0
		frame.anchor = max(0, frame.matches[0])
	}
	return frame
}

func paintMatch(text string, style lipgloss.Style) string { return paintMatches(text, style, false) }

func paintMatches(text string, style lipgloss.Style, markers bool) string {
	var b strings.Builder
	for {
		before, rest, found := strings.Cut(text, matchOpen)
		b.WriteString(clean(before))
		if !found {
			return b.String()
		}
		match, after, closed := strings.Cut(rest, matchClose)
		if !closed {
			b.WriteString(clean(rest))
			return b.String()
		}
		if markers {
			b.WriteString(matchStartMarker)
		}
		// Render each logical line independently. A match can span a newline.
		for i, line := range strings.Split(clean(match), "\n") {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(style.Render(line))
		}
		if markers {
			b.WriteString(matchEndMarker)
		}
		text = after
	}
}

func shortHome(path string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home+"/"); ok {
		return "~/" + rest
	}
	if path == home {
		return "~"
	}
	return path
}
