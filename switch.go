package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

type switchMsg struct{ err error }

func switchSession(ctx context.Context, db *sql.DB, command string, row session) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("read switch payload: %w", err)
	}
	defer tx.Rollback()
	messages, err := readLastMessages(ctx, tx, row.ID, 20)
	if err != nil {
		return fmt.Errorf("read switch payload: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("read switch payload: %w", err)
	}

	var input bytes.Buffer
	if err := json.NewEncoder(&input).Encode(showResult{sessionResult: sessionOutput(row), Messages: messages}); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, command)
	cmd.Stdin = &input
	_, err = cmd.Output()
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("switch timed out")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if detail := strings.Join(strings.Fields(ansi.Strip(string(exit.Stderr))), " "); detail != "" {
			return fmt.Errorf("switch: %s", detail)
		}
	}
	return fmt.Errorf("switch: %w", err)
}
