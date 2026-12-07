package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	"github.com/charmbracelet/x/ansi"
)

func TestRenderFitsTerminal(t *testing.T) {
	for _, size := range [][2]int{{106, 26}, {75, 17}, {74, 26}, {48, 28}, {48, 19}, {32, 13}} {
		input := textinput.New()
		input.SetValue("refund")
		m := &picker{input: input, width: size[0], height: size[1], dark: true, location: scopeGlobal,
			rows: []session{{Title: "Long sample with 界 emoji 🌈 and newline\nnext line", CWD: "/a/long/path/to/project/folder"}},
		}
		m.preview = layoutTranscript(context.Background(), transcript{messages: []message{{role: "assistant", text: "Refund policy: use the original payment method to return the eligible amount. This sentence wraps.", marked: "Refund policy: use the " + matchOpen + "original payment method" + matchClose + " to return the eligible amount. This sentence wraps."}}}, "refund", m.previewWidth(), pickerTheme(true), nil)
		rows := strings.Split(m.render(), "\n")
		if len(rows) != size[1] {
			t.Fatalf("%v: unexpected height %d", size, len(rows))
		}
		for i, row := range rows {
			if n := ansi.StringWidth(row); n > size[0] {
				t.Errorf("%v: row %d wider than terminal: %d", size, i, n)
			}
		}
	}
}

func TestHeaderShowsActiveScopeAndMode(t *testing.T) {
	for _, dark := range []bool{false, true} {
		style := pickerTheme(dark)
		p := &picker{cwd: "/work/checkout", project: projectRef{key: "git:checkout", name: "checkout"}, dark: dark}
		for _, tc := range []struct {
			scope         locationScope
			strip, active string
		}{
			{scopeFolder, "[Folder] Repo Global", "[Folder]"},
			{scopeRepo, "Folder [Repo] Global", "[Repo]"},
			{scopeGlobal, "Folder Repo [Global]", "[Global]"},
		} {
			p.location = tc.scope
			header := p.renderHeader(80, style)
			if !strings.Contains(ansi.Strip(header), tc.strip) || !strings.Contains(header, style.active.Render(tc.active)) || !strings.HasSuffix(ansi.Strip(header), "[Normal]") {
				t.Errorf("dark=%v, scope=%v: %q", dark, tc.scope, header)
			}
		}
		p.searchMode = true
		p.progress.busy = true
		header := p.renderHeader(30, style)
		if got := strings.Fields(ansi.Strip(header)); strings.Join(got, " ") != "pesh [Global] [Search]" || ansi.StringWidth(header) != 30 || !strings.Contains(header, style.warn.Reverse(true).Render("[Search]")) {
			t.Errorf("dark=%v: compact search header: %q", dark, header)
		}
		p.project = projectRef{}
		header = ansi.Strip(p.renderHeader(80, style))
		if !strings.Contains(header, "Folder [Global]") || strings.Contains(header, "Repo") || !strings.Contains(header, "Indexing…") {
			t.Errorf("dark=%v: non-Git header: %q", dark, header)
		}
	}
}

func TestPanelHeadersHaveDistinctBadges(t *testing.T) {
	for _, dark := range []bool{false, true} {
		m := &picker{width: 110, height: 26, dark: dark}
		theme := pickerTheme(dark)
		styleSamples := map[string]bool{}
		view := m.render()
		for _, item := range []struct{ label, sample, badge string }{
			{"Sessions", theme.sessions.Render("sample"), theme.sessions.Render(" Sessions · 0 ")},
			{"Details", theme.details.Render("sample"), theme.details.Render(" Details ")},
			{"Conversation", theme.conversation.Render("sample"), theme.conversation.Render(" Conversation ")},
		} {
			if styleSamples[item.sample] || !strings.Contains(view, item.badge) {
				t.Fatalf("dark=%v: %s missing or not distinct", dark, item.label)
			}
			styleSamples[item.sample] = true
		}
	}
}

func TestDetailsFollowSelection(t *testing.T) {
	m := &picker{width: 110, height: 26, rows: []session{
		{Title: "First", CWD: "/work/checkout", Path: "/sessions/first.jsonl", Modified: time.Date(2026, time.November, 30, 17, 5, 0, 0, time.Local)},
		{Title: "Second", CWD: "/work/payments", Path: "/sessions/second.jsonl"},
	}, projects: map[string]projectRef{"/work/checkout": {name: "checkout-repo"}}, sessionIDs: map[string]string{"/sessions/first.jsonl": "first-session-id", "/sessions/second.jsonl": "second-session-id"}}
	g := pickerGeometry(m.width, m.height)
	from := func() string { return ansi.Strip(strings.Join(m.renderDetails(g, pickerTheme(true)), "\n")) }
	if got := from(); !strings.Contains(got, "checkout-repo") || !strings.Contains(got, "/work/checkout") || !strings.Contains(got, "first-session-id") || !strings.Contains(got, "5:05 PM") || strings.Contains(got, "first.jsonl") {
		t.Fatalf("first details: %s", got)
	}
	m.cursor = 1
	if got := from(); !strings.Contains(got, "second-session-id") || !strings.Contains(got, "/work/payments") || strings.Contains(got, "checkout-repo") {
		t.Fatalf("second details: %s", got)
	}
}

func TestDetailsShowSelectedSessionSource(t *testing.T) {
	m := &picker{width: 110, height: 26, rows: []session{
		{Source: sourceCodex, Origin: "app", NativeID: "desktop-id"},
		{Source: sourceCodex, Origin: "cli"},
		{Source: sourceCodex},
		{Source: sourcePi},
	}}
	for i, want := range []string{"Codex Desktop", "Codex CLI", "Codex · Origin unknown", "Pi"} {
		m.cursor = i
		got := ansi.Strip(m.render())
		if !strings.Contains(got, "Source   "+want) || strings.Count(got, want) != 1 {
			t.Fatalf("expected one Details source %q: %s", want, got)
		}
	}
	m.cursor, m.height = 0, 16 // Smallest Details pane: keep Source and ID visible.
	got := ansi.Strip(m.render())
	if !strings.Contains(got, "Source   Codex Desktop") || !strings.Contains(got, "desktop-id") {
		t.Fatalf("compact Details lost source or ID: %s", got)
	}
	m.height = 15
	got = ansi.Strip(m.render())
	if strings.Contains(got, "Source   Codex Desktop") || !strings.Contains(got, "Codex Desktop") {
		t.Fatalf("missing footer fallback without Details: %s", got)
	}
}

func TestProjectColorsAndLongNames(t *testing.T) {
	if got := middleFit("customer-confirmation-email", 13); got != "custom…-email" {
		t.Fatalf("long project displayed as %q", got)
	}
	if got := middleFit("alpha界界界-final", 10); ansi.StringWidth(got) > 10 || !strings.Contains(got, "…") {
		t.Fatalf("wide characters overflow: %q", got)
	}
	const name = "customer-communications-booking-confirmation-email"
	m := &picker{width: 106, height: 24, location: scopeGlobal, dark: true, rows: []session{{CWD: "/repo/" + name, Title: "Readable session title after grouping"}}}
	g := pickerGeometry(m.width, m.height)
	heading := projectHeading(name, g.listWidth-4, g.listHeight-2)
	var parts []string
	for _, part := range heading {
		parts = append(parts, strings.TrimPrefix(strings.TrimPrefix(part, "─ "), "  "))
	}
	if len(parts) < 2 || strings.Join(parts, "") != name {
		t.Fatalf("long heading was not wrapped: %q", heading)
	}
	list := strings.Join(m.renderList(g, pickerTheme(true)), "\n")
	if !strings.Contains(list, projectStyle(name, true).Render(heading[0])) || strings.Contains(list, projectStyle(name, true).Render("› Readable")) {
		t.Fatalf("project heading styling not found: %q", ansi.Strip(list))
	}
	if projectStyle("checkout", true).Render("text") == projectStyle("payments", true).Render("text") {
		t.Fatal("sample projects should have different colors")
	}
}

func TestPreviewJumpsToMatchAndRetainsContext(t *testing.T) {
	data := transcript{best: 1, messages: []message{
		{role: "user", text: "Before the match"},
		{role: "assistant", text: strings.Repeat("An earlier sentence. ", 40) + "original payment method", marked: strings.Repeat("An earlier sentence. ", 40) + matchOpen + "original payment method" + matchClose},
		{role: "user", text: "After the match"},
	}}
	theme := pickerTheme(true)
	m := &picker{width: 80, height: 24}
	m.preview = layoutTranscript(context.Background(), data, "original", m.previewWidth(), theme, nil)
	m.jumpPreview()
	text := func(lines []string) string { return ansi.Strip(strings.Join(lines, "\n")) }
	visible := text(m.preview.lines[m.scroll:min(len(m.preview.lines), m.scroll+m.previewRoom())])
	if !strings.Contains(visible, "original") || !strings.Contains(visible, "After the match") || strings.Contains(visible, "Before the match") ||
		!strings.Contains(text(m.preview.lines), "Before the match") {
		t.Fatalf("wrong match viewport: %q [offset %d anchor %d]", visible, m.scroll, m.preview.anchor)
	}
	if !strings.Contains(m.preview.lines[m.preview.anchor], "\x1b[") {
		t.Fatal("match was not styled")
	}
}

func TestConversationUsesLeadingRails(t *testing.T) {
	const width = 50
	data := transcript{best: -1, messages: []message{
		{role: "user", text: "A **short** question", sentAt: time.Date(2026, 11, 30, 18, 21, 0, 0, time.Local).UnixMilli()},
		{role: "assistant", text: "This **longer** reply fits beside the rail."},
	}}
	theme := pickerTheme(true)
	palette := newChatPalette(true, sourcePi)
	lines := layoutTranscript(context.Background(), data, "", width, theme, nil).lines
	if len(lines) != 5 || lines[2] != "" || !strings.HasSuffix(strings.TrimSpace(ansi.Strip(lines[1])), "30 Nov 2026 · 6:21 PM") || ansi.StringWidth(lines[1]) != width || strings.Contains(lines[1], "You") {
		t.Fatalf("caption alignment or spacing: %q", lines)
	}
	prompt, stamp := ansi.Strip(lines[0]), ansi.Strip(lines[1])
	if !strings.HasPrefix(prompt, " ") || !strings.HasPrefix(strings.TrimLeft(prompt, " "), "│ A short question") || strings.Index(prompt, "│") != strings.Index(stamp, "│") || !strings.Contains(lines[0], palette.prompt) || !strings.HasPrefix(ansi.Strip(lines[3]), "│ Pi") || !strings.HasPrefix(lines[4], palette.reply) {
		t.Fatalf("missing rails or alignment: %q", lines)
	}
	for i, line := range lines {
		if got := ansi.StringWidth(line); got > width {
			t.Fatalf("line %d has width %d", i, got)
		}
	}
}

func TestPromptRailSurvivesActiveMatch(t *testing.T) {
	style := pickerTheme(true)
	palette := newChatPalette(true, sourcePi)
	data := transcript{best: 0, messages: []message{{role: "user", text: "refund in a long prompt", marked: matchOpen + "refund" + matchClose + " in a long prompt"}}}
	frame := layoutTranscript(context.Background(), data, "refund", 55, style, nil)
	if len(frame.matches) != 1 {
		t.Fatalf("matches: %v", frame.matches)
	}
	row := frame.matches[0]
	hit := frame.matchLines[row]
	line := decorateMatchLine(frame.lines[row], hit.next, 0, hit.continued, style)
	focus, _, _ := strings.Cut(style.match.Reverse(true).Render("x"), "x")
	if !strings.Contains(line, palette.prompt+" ") || !strings.Contains(line, focus+"r") || !strings.HasPrefix(strings.TrimLeft(ansi.Strip(line), " "), "│ refund in a long prompt") || ansi.StringWidth(line) != 55 {
		t.Fatalf("active match broke the prompt rail: %q", line)
	}
}

func TestMessageCaptionUsesLocalTwelveHourTime(t *testing.T) {
	at := time.Date(2026, time.November, 30, 17, 5, 0, 0, time.Local).UnixMilli()
	theme := pickerTheme(true)
	msg := message{role: "user", sentAt: at}
	styled := messageCaption(msg, 44, theme, sourcePi)
	full := ansi.Strip(styled)
	narrow := ansi.Strip(messageCaption(msg, 20, theme, sourcePi))
	msg.role = "assistant"
	pi := ansi.Strip(messageCaption(msg, 44, theme, sourcePi))
	if full != "30 Nov 2026 · 5:05 PM" || narrow != "5:05 PM" || pi != "Pi · 30 Nov 2026 · 5:05 PM" || styled != theme.muted.Italic(true).Render(full) {
		t.Fatalf("time labels: %q, %q, %q", full, narrow, pi)
	}
}

func TestEachMessageShowsItsOwnDate(t *testing.T) {
	at := time.Date(2026, 11, 30, 23, 55, 0, 0, time.Local)
	data := transcript{best: -1, messages: []message{
		{role: "user", text: "one", sentAt: at.UnixMilli()},
		{role: "assistant", text: "two", sentAt: at.Add(time.Minute).UnixMilli()},
		{role: "user", text: "three", sentAt: at.Add(9 * time.Minute).UnixMilli()},
	}}
	frame := layoutTranscript(context.Background(), data, "", 70, pickerTheme(true), nil)
	plain := ansi.Strip(strings.Join(frame.lines, "\n"))
	if strings.Count(plain, "30 Nov 2026") != 2 || strings.Contains(plain, "─") || !strings.Contains(plain, "Pi · 30 Nov 2026 · 11:56 PM") || !strings.Contains(plain, "01 Dec 2026 · 12:04 AM") {
		t.Fatalf("date/time layout: %q", plain)
	}
}

func TestPreviewCountsAndFocusesOccurrencesOnSameLine(t *testing.T) {
	mark := matchOpen + "refund" + matchClose
	data := transcript{best: 0, matchedTitle: "A " + mark, messages: []message{{role: "assistant", text: "A **refund** then refund again", marked: "A **" + mark + "** then " + mark + " again"}}}
	style := pickerTheme(true)
	m := &picker{width: 100, height: 24}
	m.preview = layoutTranscript(context.Background(), data, "refund", m.previewWidth(), style, nil)
	m.jumpPreview()
	if hits := m.preview.matches; len(hits) != 3 || hits[0] != -1 || hits[1] != hits[2] || m.matchCursor != 1 {
		t.Fatalf("match positions: %v; selected=%d", hits, m.matchCursor)
	}
	m.stepMatch(true)
	row := m.preview.matches[m.matchCursor]
	info := m.preview.matchLines[row]
	line := decorateMatchLine(m.preview.lines[row], info.next, m.matchCursor, info.continued, style)
	focus, _, _ := strings.Cut(style.match.Reverse(true).Render("x"), "x")
	if m.matchCursor != 2 || strings.Count(line, focus) != 1 || !strings.Contains(line, "then "+focus+"refund") || strings.Contains(line, matchStartMarker) || strings.Contains(line, matchEndMarker) {
		t.Fatalf("incorrect active occurrence: %q", line)
	}
	m.stepMatch(true)
	if m.matchCursor != 0 {
		t.Fatal("next match did not wrap to the title")
	}
	m.stepMatch(false)
	if m.matchCursor != 2 {
		t.Fatal("previous match did not wrap")
	}
}

func TestPaintMatchSanitizesTerminalControls(t *testing.T) {
	style := pickerTheme(true).match
	raw := "prefix\x1b[2J " + matchOpen + "needle" + matchClose + " tail"
	got := paintMatch(raw, style)
	if strings.Contains(got, "\x1b[2J") || !strings.Contains(got, style.Render("needle")) || ansi.Strip(got) != "prefix[2J needle tail" {
		t.Fatalf("match text: %q", got)
	}
}
