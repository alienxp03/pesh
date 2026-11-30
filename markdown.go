package main

import (
	"container/list"
	"sort"
	"strconv"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

var markdownParser = goldmark.New().Parser()

type markdownStyle uint8

const (
	mdBold markdownStyle = 1 << iota
	mdItalic
	mdCode
	mdLink
	mdHeading
	mdMatch
)

type sourceRange struct{ start, end int }
type markdownWriter struct {
	source   string
	marks    []sourceRange
	covered  []int
	theme    theme
	out      strings.Builder
	current  markdownStyle
	reset    string
	codes    map[markdownStyle][2]string
	overflow bool
}

func highlightRanges(raw, marked string) ([]sourceRange, bool) {
	if marked == "" {
		return nil, true
	}
	var hits []sourceRange
	at, open := 0, -1
	for i := 0; i < len(marked); i++ {
		switch {
		case at < len(raw) && marked[i] == raw[at]:
			at++
		case marked[i] == matchOpen[0] && open < 0:
			open = at
		case marked[i] == matchClose[0] && open >= 0 && open < at:
			hits = append(hits, sourceRange{open, at})
			open = -1
		default:
			return nil, false
		}
	}
	return hits, at == len(raw) && open < 0
}

func (w *markdownWriter) style(code markdownStyle) lipgloss.Style {
	switch {
	case code&mdMatch != 0:
		return w.theme.match
	case code&mdCode != 0:
		return w.theme.accent.Bold(false)
	case code&mdLink != 0:
		return w.theme.role.Bold(code&mdBold != 0).Underline(true).Italic(code&mdItalic != 0)
	case code&mdHeading != 0:
		return w.theme.accent.Italic(code&mdItalic != 0)
	default:
		return lipgloss.NewStyle().Bold(code&mdBold != 0).Italic(code&mdItalic != 0)
	}
}

func (w *markdownWriter) write(value string, style markdownStyle) {
	if value == "" {
		return
	}
	if style != w.current {
		w.out.WriteString(w.reset)
		w.current = style
		w.reset = ""
		if style != 0 {
			codes, ok := w.codes[style]
			if !ok {
				start, end, _ := strings.Cut(w.style(style).Render("x"), "x")
				codes = [2]string{start, end}
				w.codes[style] = codes
			}
			w.out.WriteString(codes[0])
			w.reset = codes[1]
		}
	}
	w.out.WriteString(value)
}

func (w *markdownWriter) raw(seg text.Segment, style markdownStyle) {
	if seg.Padding > 0 {
		w.write(strings.Repeat(" ", seg.Padding), style)
	}
	at := seg.Start
	first := sort.Search(len(w.marks), func(i int) bool { return w.marks[i].end > at })
	for i := first; i < len(w.marks); i++ {
		hit := w.marks[i]
		if hit.start >= seg.Stop {
			break
		}
		begin, end := max(hit.start, at), min(hit.end, seg.Stop)
		w.write(clean(w.source[at:begin]), style)
		if w.covered[i] == 0 {
			w.out.WriteString(matchStartMarker)
		}
		w.write(clean(w.source[begin:end]), mdMatch)
		w.covered[i] += end - begin
		if w.covered[i] == hit.end-hit.start {
			w.out.WriteString(w.reset)
			w.current, w.reset = 0, ""
			w.out.WriteString(matchEndMarker)
		}
		at = end
	}
	w.write(clean(w.source[at:seg.Stop]), style)
}

func (w *markdownWriter) inline(node ast.Node, style markdownStyle, depth int) {
	if depth > 96 {
		w.overflow = true
		return
	}
	switch n := node.(type) {
	case *ast.Text:
		w.raw(n.Segment, style)
		if n.HardLineBreak() || n.SoftLineBreak() {
			w.write("\n", 0)
		}
		return
	case *ast.String:
		w.write(clean(string(n.Value)), style)
		return
	case *ast.CodeSpan:
		style |= mdCode
	case *ast.Link, *ast.Image:
		style |= mdLink
	case *ast.Emphasis:
		if n.Level == 2 {
			style |= mdBold
		} else {
			style |= mdItalic
		}
	case *ast.AutoLink:
		w.write(clean(string(n.Label([]byte(w.source)))), style|mdLink)
		return
	case *ast.RawHTML:
		for i := 0; i < n.Segments.Len(); i++ {
			w.raw(n.Segments.At(i), style)
		}
		return
	}
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		w.inline(child, style, depth+1)
	}
}

func (w *markdownWriter) block(node ast.Node, depth int) {
	if depth > 96 {
		w.overflow = true
		return
	}
	switch n := node.(type) {
	case *ast.Heading:
		w.inline(node, mdHeading, depth)
	case *ast.Paragraph, *ast.TextBlock:
		w.inline(node, 0, depth)
	case *ast.List:
		for item, i := n.FirstChild(), 0; item != nil; item, i = item.NextSibling(), i+1 {
			if i > 0 {
				w.write("\n", 0)
			}
			label := "• "
			if n.IsOrdered() {
				label = strconv.Itoa(n.Start+i) + ". "
			}
			w.write(strings.Repeat("  ", max(0, depth-1))+label, 0)
			for child := item.FirstChild(); child != nil; child = child.NextSibling() {
				if child != item.FirstChild() {
					w.write("\n", 0)
				}
				w.block(child, depth+1)
			}
		}
	case *ast.CodeBlock, *ast.FencedCodeBlock:
		for i := 0; i < node.Lines().Len(); i++ {
			seg := node.Lines().At(i)
			w.write("  ", mdCode)
			if seg.Stop > seg.Start && w.source[seg.Stop-1] == '\n' {
				seg.Stop--
			}
			w.raw(seg, mdCode)
			if i+1 < node.Lines().Len() {
				w.write("\n", 0)
			}
		}
	case *ast.HTMLBlock:
		for i := 0; i < n.Lines().Len(); i++ {
			w.raw(n.Lines().At(i), 0)
		}
		if n.HasClosure() {
			w.raw(n.ClosureLine, 0)
		}
	case *ast.ThematicBreak:
		w.write("────", 0)
	default:
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			if child != node.FirstChild() {
				w.write("\n\n", 0)
			}
			if _, ok := node.(*ast.Blockquote); ok {
				w.write("› ", 0)
			}
			w.block(child, depth+1)
		}
	}
}

func renderMarkdown(msg message, t theme) string {
	plain := func() string {
		if msg.marked != "" {
			return paintMatches(msg.marked, t.match, true)
		}
		return clean(msg.text)
	}
	if !strings.ContainsAny(msg.text, "*_`#[]<>-+~") {
		return plain()
	}
	hits, valid := highlightRanges(msg.text, msg.marked)
	if !valid {
		return plain()
	}
	tree := markdownParser.Parse(text.NewReader([]byte(msg.text)))
	w := markdownWriter{source: msg.text, marks: hits, covered: make([]int, len(hits)), theme: t, codes: make(map[markdownStyle][2]string)}
	w.block(tree, 0)
	// Matches inside a hidden URL destination or Markdown syntax must remain
	// visible. Fall back to the source for that message, not the whole preview.
	for i, hit := range hits {
		if w.covered[i] != hit.end-hit.start {
			return plain()
		}
	}
	if w.overflow || w.out.Len() == 0 {
		return plain()
	}
	w.out.WriteString(w.reset)
	return w.out.String()
}

// Zero-width sentinels survive ANSI wrapping, then the viewport removes them.
const (
	matchStartMarker = "\x1b[0;0m"
	matchEndMarker   = "\x1b[0;0;0m"
)

var stripMatchMarkers = strings.NewReplacer(matchStartMarker, "", matchEndMarker, "")

type previewLine struct {
	text      string
	match     bool
	starts    int
	continued bool
}

func wrapMarkdown(text string, width int, t theme) []previewLine {
	matchStart, _, _ := strings.Cut(t.match.Render("x"), "x")
	active := ""
	inside := false
	var lines []previewLine
	for _, part := range strings.Split(ansi.Wrap(text, max(1, width), ""), "\n") {
		starts := strings.Count(part, matchStartMarker)
		continued := inside
		lastStart, lastEnd := strings.LastIndex(part, matchStartMarker), strings.LastIndex(part, matchEndMarker)
		if lastStart >= 0 || lastEnd >= 0 {
			inside = lastStart > lastEnd
		}
		line := active + part
		plain := part
		if starts > 0 || lastEnd >= 0 {
			plain = stripMatchMarkers.Replace(part)
		}
		matched := matchStart != "" && (active == matchStart || strings.Contains(plain, matchStart))
		// The renderer emits only complete SGR styles and resets. The last
		// one on a wrapped line determines the style carried to the next line.
		if at := strings.LastIndex(plain, "\x1b["); at >= 0 {
			if end := strings.IndexByte(plain[at:], 'm'); end >= 0 {
				active = plain[at : at+end+1]
				if active == "\x1b[m" || active == "\x1b[0m" {
					active = ""
				}
			}
		}
		if active != "" {
			line += "\x1b[0m"
		}
		lines = append(lines, previewLine{text: line, match: matched, starts: starts, continued: continued})
	}
	return lines
}

// Turn the selected occurrence into reverse video and remove internal markers.
func decorateMatchLine(line string, next, selected int, continued bool, t theme) string {
	if selected < 0 {
		return stripMatchMarkers.Replace(line)
	}
	inside := continued && next-1 == selected
	if !continued && !strings.Contains(line, matchStartMarker) && !strings.Contains(line, matchEndMarker) {
		return line
	}
	style, _, _ := strings.Cut(t.match.Render("x"), "x")
	focus, _, _ := strings.Cut(t.match.Reverse(true).Render("x"), "x")
	var out strings.Builder
	write := func(part string) {
		if inside && style != "" {
			part = strings.ReplaceAll(part, style, focus)
		}
		out.WriteString(part)
	}
	for {
		a, b := strings.Index(line, matchStartMarker), strings.Index(line, matchEndMarker)
		if a < 0 && b < 0 {
			write(line)
			break
		}
		if a >= 0 && (b < 0 || a < b) {
			write(line[:a])
			inside = next == selected
			next++
			line = line[a+len(matchStartMarker):]
		} else {
			write(line[:b])
			inside = false
			line = line[b+len(matchEndMarker):]
		}
	}
	return out.String()
}

type markdownKey struct {
	raw, marked string
	width       int
	dark        bool
}
type markdownEntry struct {
	key   markdownKey
	lines []previewLine
	size  int
}
type markdownCache struct {
	mu      sync.Mutex
	lru     list.List
	entries map[markdownKey]*list.Element
	bytes   int
}

func (c *markdownCache) render(msg message, width int, t theme) []previewLine {
	if c == nil {
		return wrapMarkdown(renderMarkdown(msg, t), width, t)
	}
	key := markdownKey{raw: msg.text, marked: msg.marked, width: width, dark: t.dark}
	c.mu.Lock()
	if entry := c.entries[key]; entry != nil {
		c.lru.MoveToFront(entry)
		lines := entry.Value.(markdownEntry).lines
		c.mu.Unlock()
		return lines
	}
	c.mu.Unlock()
	lines := wrapMarkdown(renderMarkdown(msg, t), width, t)
	const capacity = 2 << 20
	size := len(key.raw) + len(key.marked) + len(lines)*32
	for _, line := range lines {
		size += len(line.text)
	}
	if size > capacity {
		return lines
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[markdownKey]*list.Element)
	}
	if c.entries[key] != nil {
		return lines
	}
	c.entries[key] = c.lru.PushFront(markdownEntry{key, lines, size})
	c.bytes += size
	for c.bytes > capacity || len(c.entries) > 1024 {
		tail := c.lru.Back()
		entry := tail.Value.(markdownEntry)
		delete(c.entries, entry.key)
		c.bytes -= entry.size
		c.lru.Remove(tail)
	}
	return lines
}
