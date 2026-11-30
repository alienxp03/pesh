package main

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type sessionGroup struct {
	project  projectRef
	sessions []int
}

type listLine struct {
	session int // -1 for a project heading
	heading string
	project string
}

func (m *picker) sessionGroups() []sessionGroup {
	// Search results are already newest first. The first appearance of a
	// project gives its latest visible date; appending preserves session order.
	var groups []sessionGroup
	byProject := make(map[string]int)
	for i, row := range m.rows {
		project, ok := m.projects[row.CWD]
		if !ok {
			project = folderProject(row.CWD)
		}
		group, ok := byProject[project.key]
		if !ok {
			group = len(groups)
			byProject[project.key] = group
			groups = append(groups, sessionGroup{project: project})
		}
		groups[group].sessions = append(groups[group].sessions, i)
	}
	return groups
}

func projectHeading(name string, width, height int) []string {
	// Even in a short window, reserve one row for the first session.
	width = max(1, width-2)
	height = max(1, height-1)
	name = middleFit(line(name), max(1, (width-1)*height))
	lines := strings.Split(ansi.Wrap(name, width, "-_/"), "\n")
	if len(lines) > height {
		// Wrapping on words can use extra rows. Hard-wrap rather than dropping the suffix.
		lines = strings.Split(ansi.Hardwrap(name, width, true), "\n")
	}
	for i, text := range lines {
		prefix := "  "
		if i == 0 {
			prefix = "─ "
		}
		lines[i] = prefix + text
	}
	return lines[:min(len(lines), height)]
}

func (m *picker) listLines(g geometry) []listLine {
	out := make([]listLine, 0, len(m.rows))
	if m.location != scopeGlobal {
		for i := range m.rows {
			out = append(out, listLine{session: i})
		}
		return out
	}
	for _, group := range m.sessionGroups() {
		for _, heading := range projectHeading(group.project.name, g.listWidth-4, g.listHeight-2) {
			out = append(out, listLine{session: -1, heading: heading, project: group.project.name})
		}
		for _, i := range group.sessions {
			out = append(out, listLine{session: i})
		}
	}
	return out
}

func (m *picker) keepSelectionVisible() {
	g := pickerGeometry(m.width, m.height)
	m.keepListLineVisible(m.listLines(g), g.listHeight-2)
}

func (m *picker) keepListLineVisible(lines []listLine, height int) {
	m.listTop = min(m.listTop, max(0, len(lines)-height))
	for i, entry := range lines {
		if entry.session != m.cursor {
			continue
		}
		first := i
		for first > 0 && lines[first-1].session < 0 {
			first--
		}
		m.listTop = max(i-height+1, min(m.listTop, first))
		return
	}
}

func (m *picker) moveSelection(forward bool) bool {
	g := pickerGeometry(m.width, m.height)
	lines := m.listLines(g)
	step := -1
	if forward {
		step = 1
	}
	for i, entry := range lines {
		if entry.session != m.cursor {
			continue
		}
		for j := i + step; j >= 0 && j < len(lines); j += step {
			if next := lines[j].session; next >= 0 {
				m.cursor = next
				m.keepListLineVisible(lines, g.listHeight-2)
				return true
			}
		}
		break
	}
	return false
}
