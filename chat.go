package main

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type chatPalette struct{ reply, prompt, source string }

func newChatPalette(dark bool, source string) chatPalette {
	rail := func(color string) string { return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render("│") }
	if dark {
		return chatPalette{reply: rail("#759caf"), prompt: rail("#6ba28b"), source: source}
	}
	return chatPalette{reply: rail("#486d85"), prompt: rail("#357859"), source: source}
}

func messageCaption(msg message, width int, t theme, source string) string {
	label, separator := "", ""
	if msg.role != "user" {
		label, separator = messageLabel(msg.role, source), " · "
	}
	head := ""
	if label != "" {
		head = t.role.Render(label)
	}
	if msg.sentAt <= 0 {
		return head
	}
	at := time.UnixMilli(msg.sentAt).Local()
	stamp := at.Format(modifiedTimeFormat)
	available := width - ansi.StringWidth(label+separator)
	if ansi.StringWidth(stamp) > available {
		stamp = at.Format("3:04 PM")
	}
	if ansi.StringWidth(stamp) <= available {
		if separator != "" {
			head += t.muted.Render(separator)
		}
		head += t.muted.Italic(true).Render(stamp)
	}
	return head
}

func layoutMessage(msg message, width int, t theme, palette chatPalette, cache *markdownCache) (lines []previewLine, footer bool) {
	const inset = 2
	isPrompt := msg.role == "user"
	maxWidth := width
	if width >= 32 {
		ratio := 90
		if isPrompt {
			ratio = 72
		}
		maxWidth = max(26, width*ratio/100)
	}
	available := max(1, maxWidth-inset)
	body := cache.render(msg, available, t)
	caption := messageCaption(msg, available, t, palette.source)
	contentWidth := ansi.StringWidth(caption)
	for _, line := range body {
		contentWidth = max(contentWidth, ansi.StringWidth(line.text))
	}
	contentWidth = min(available, contentWidth)
	prefix := palette.reply + " "
	if isPrompt {
		indent := strings.Repeat(" ", max(0, width-contentWidth-inset))
		prefix = indent + palette.prompt + " "
	}
	row := func(text string) string { return prefix + text }
	out := make([]previewLine, 0, len(body)+1)
	if !isPrompt && caption != "" {
		out = append(out, previewLine{text: row(caption)})
	}
	for _, line := range body {
		line.text = row(line.text)
		out = append(out, line)
	}
	if isPrompt && caption != "" {
		caption = strings.Repeat(" ", max(0, contentWidth-ansi.StringWidth(caption))) + caption
		out = append(out, previewLine{text: row(caption)})
	}
	return out, isPrompt && caption != ""
}
