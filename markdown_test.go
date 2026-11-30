package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

const sampleMarkdown = "## Changes\n\n**Important:** keep the *refund* visible. See [review notes](https://example.test/reviews/123).\n\n- Store the status\n- Test the retry\n\n```go\n  if a < b {\n    return b\n  }\n```"

func TestMarkdownRendersReadableContent(t *testing.T) {
	render := renderMarkdown(message{text: sampleMarkdown}, pickerTheme(true))
	plain := ansi.Strip(render)
	for _, part := range []string{"Changes\n\nImportant:", "keep the refund visible. See review notes.", "• Store the status\n• Test the retry", "if a < b {", "    return b"} {
		if !strings.Contains(plain, part) {
			t.Fatalf("missing %q in %q", part, plain)
		}
	}
	for _, raw := range []string{"##", "**", "https://example.test", "```"} {
		if strings.Contains(plain, raw) {
			t.Fatalf("raw syntax %q in %q", raw, plain)
		}
	}
	if plain == render {
		t.Fatal("no terminal formatting applied")
	}
}

func TestMarkdownKeepsSearchMatchesVisible(t *testing.T) {
	theme := pickerTheme(true)
	raw := "**refund** once, then show [all notes](https://example.test/reviews/123)."
	visible := message{text: raw, marked: strings.Replace(raw, "refund", matchOpen+"refund"+matchClose, 1)}
	found := renderMarkdown(visible, theme)
	if !wrapMarkdown(found, 70, theme)[0].match || strings.Contains(ansi.Strip(found), "**") {
		t.Fatalf("formatted match lost: %q", found)
	}
	hidden := message{text: raw, marked: strings.Replace(raw, "reviews/123", matchOpen+"reviews/123"+matchClose, 1)}
	found = renderMarkdown(hidden, theme)
	if !wrapMarkdown(found, 90, theme)[0].match || !strings.Contains(ansi.Strip(found), "https://example.test/reviews/123") {
		t.Fatalf("URL match not visible: %q", found)
	}
}

func TestMarkdownWrappedStylesDoNotLeak(t *testing.T) {
	tTheme := pickerTheme(true)
	raw := "**important words can span several lines** followed by plain text"
	match := "important words can span several lines"
	lines := wrapMarkdown(renderMarkdown(message{text: raw, marked: strings.Replace(raw, match, matchOpen+match+matchClose, 1)}, tTheme), 17, tTheme)
	start, _, _ := strings.Cut(tTheme.match.Render("x"), "x")
	if len(lines) < 3 || !lines[0].match || !lines[1].match || !strings.HasPrefix(lines[1].text, start) || lines[len(lines)-1].match {
		t.Fatalf("highlight not preserved or leaked: %+v", lines)
	}
}

func TestMatchNavigationSurvivesWrapping(t *testing.T) {
	theme := pickerTheme(true)
	raw := "prefix before the refund word and two more"
	msg := message{text: raw, marked: strings.Replace(raw, "refund", matchOpen+"refund"+matchClose, 1)}
	for width := 8; width <= 20; width++ {
		lines := wrapMarkdown(renderMarkdown(msg, theme), width, theme)
		count := 0
		for _, line := range lines {
			count += line.starts
			if line.starts > 0 && !strings.Contains(ansi.Strip(line.text), "refund") {
				t.Fatalf("width %d: match targeted the wrong row: %+v", width, lines)
			}
		}
		if count != 1 {
			t.Fatalf("width %d: got %d matches", width, count)
		}
	}
}

func TestMarkdownTreatsTerminalControlsAndHTMLAsText(t *testing.T) {
	raw := "<script>danger</script>\n\n**Text** \x1b]52;clipboard\x07"
	rendered := renderMarkdown(message{text: raw}, pickerTheme(true))
	if !strings.Contains(ansi.Strip(rendered), "<script>danger</script>") || strings.Contains(rendered, "\x1b]") || strings.ContainsRune(rendered, '\x07') {
		t.Fatalf("unexpected terminal output: %q", rendered)
	}
}

func TestMarkdownCacheKeyIncludesWidthAndSearch(t *testing.T) {
	theme := pickerTheme(true)
	cache := &markdownCache{}
	raw := "**Important refund note**: keep the conversation nearby."
	msg := message{text: raw}
	wide := cache.render(msg, 70, theme)
	narrow := cache.render(msg, 13, theme)
	msg.marked = strings.Replace(raw, "refund", matchOpen+"refund"+matchClose, 1)
	matches := cache.render(msg, 70, theme)
	if len(wide) != 1 || len(narrow) <= 1 || wide[0].match || !matches[0].match {
		t.Fatalf("wrong cache frames: %+v %+v %+v", wide, narrow, matches)
	}
}

func BenchmarkMarkdownPreview(b *testing.B) {
	source := strings.Repeat(sampleMarkdown+"\n\n", 3)
	for _, count := range []int{8, 40, 128, 576} {
		data := transcript{best: -1}
		for i := 0; i < count; i++ {
			data.messages = append(data.messages, message{role: "assistant", text: source + strconv.Itoa(i)})
		}
		theme := pickerTheme(true)
		b.Run(strconv.Itoa(len(source)*count/1024)+"KiB", func(b *testing.B) {
			b.Run("cold", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					_ = layoutTranscript(context.Background(), data, "", 110, theme, nil)
				}
			})
			b.Run("cached", func(b *testing.B) {
				cache := &markdownCache{}
				_ = layoutTranscript(context.Background(), data, "", 110, theme, cache)
				if len(cache.entries) != count {
					b.Skip("transcript exceeds the bounded cache")
				}
				b.ReportAllocs()
				for b.Loop() {
					_ = layoutTranscript(context.Background(), data, "", 110, theme, cache)
				}
			})
		})
	}
}

func TestRenderOptionalTranscript(t *testing.T) {
	if os.Getenv("PESH_BENCH_REAL") != "1" {
		t.Skip("uses a local private cache")
	}
	_, _, cachePath, legacy, err := paths()
	if err != nil {
		t.Fatal(err)
	}
	db, err := openUserIndex(context.Background(), cachePath, legacy)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id int64
	var size int
	if err := db.QueryRow(`SELECT session_id,sum(length(cast(text as blob))) AS b FROM message_text WHERE role!='title' GROUP BY session_id ORDER BY b DESC LIMIT 1`).Scan(&id, &size); err != nil {
		t.Fatal(err)
	}
	data, err := previewSession(context.Background(), db, id, "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("largest local transcript: %d messages, %d KiB", len(data.messages), size/1024)
	builder := &markdownCache{}
	_ = layoutTranscript(context.Background(), data, "", 110, pickerTheme(true), builder)
	result := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			_ = layoutTranscript(context.Background(), data, "", 110, pickerTheme(true), nil)
		}
	})
	t.Logf("cold Markdown layout: %s", result)
}
