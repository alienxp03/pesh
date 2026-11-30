package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
)

type copyMsg struct {
	notice string
	err    error
}

func resumeCommandText(id string) string {
	if strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("-._", r))
	}) >= 0 {
		id = "'" + strings.ReplaceAll(id, "'", "'\"'\"'") + "'"
	}
	return "pi --session " + id
}

func copySession(ctx context.Context, row session, id string, command bool) tea.Cmd {
	return func() tea.Msg {
		if row.Source == sourceCodex {
			id = row.NativeID
			if !isCodexID(id) {
				return copyMsg{err: errors.New("this session has no usable Codex thread ID")}
			}
			if command && row.Archived {
				return copyMsg{err: errors.New("unarchive this Codex session before resuming it")}
			}
		} else if id == "" {
			id = readSessionID(row.Path)
		}
		if strings.TrimSpace(id) == "" || strings.IndexFunc(id, unicode.IsControl) >= 0 {
			return copyMsg{err: errors.New("this session has no usable Pi session ID")}
		}
		payload, notice := id, "Copied session ID"
		if command {
			payload, notice = resumeCommandText(id), "Copied resume command"
			if row.Source == sourceCodex {
				payload = "codex resume " + id
			}
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "pbcopy")
		cmd.Stdin = strings.NewReader(payload)
		if err := cmd.Run(); err != nil {
			return copyMsg{err: fmt.Errorf("copy to clipboard: %w", err)}
		}
		return copyMsg{notice: notice}
	}
}
