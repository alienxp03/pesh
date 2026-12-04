package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type codexRolloutHeader struct {
	Type    string
	Payload struct {
		ID, CWD, Originator string
		Source              json.RawMessage
	}
}

func (src codexSource) rolloutCatalog(ctx context.Context) (map[string]codexThread, error) {
	titles, err := codexRolloutTitles(filepath.Join(src.home, "session_index.jsonl"))
	if err != nil {
		return nil, err
	}
	threads := map[string]codexThread{}
	for _, archived := range []bool{false, true} {
		folder := "sessions"
		if archived {
			folder = "archived_sessions"
		}
		root := filepath.Join(src.home, folder)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !entry.Type().IsRegular() || !isRolloutName(entry.Name()) {
				return nil
			}
			thread, err := readCodexRolloutHeader(path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if thread.id != "" && threads[thread.id].id == "" {
				thread.archived, thread.title = archived, titles[thread.id]
				threads[thread.id] = thread
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return threads, nil
}

func isRolloutName(name string) bool {
	return strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl")
}

func (src codexSource) isRolloutPath(path string) bool {
	if !filepath.IsAbs(path) || !isRolloutName(filepath.Base(path)) {
		return false
	}
	for _, folder := range []string{"sessions", "archived_sessions"} {
		rel, err := filepath.Rel(filepath.Join(src.home, folder), path)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func codexRolloutTitles(path string) (map[string]string, error) {
	titles := map[string]string{}
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return titles, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		var item struct {
			ID   string
			Name string `json:"thread_name"`
		}
		if json.Unmarshal(line, &item) == nil && isCodexID(item.ID) {
			titles[item.ID] = strings.TrimSpace(item.Name)
		}
		if errors.Is(err, io.EOF) {
			return titles, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func readCodexRolloutHeader(path string) (codexThread, error) {
	f, err := os.Open(path)
	if err != nil {
		return codexThread{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return codexThread{}, err
	}
	reader := bufio.NewReader(io.LimitReader(f, info.Size()))
	header, err := readRolloutHeader(reader)
	if err != nil || header.Payload.ID == "" {
		return codexThread{}, err
	}
	var source struct {
		Subagent json.RawMessage
	}
	var parent string
	if json.Unmarshal(header.Payload.Source, &source) == nil && len(source.Subagent) > 0 {
		var subagent struct {
			Spawn struct {
				Parent string `json:"parent_thread_id"`
			} `json:"thread_spawn"`
		}
		_ = json.Unmarshal(source.Subagent, &subagent)
		parent = subagent.Spawn.Parent
		if !isCodexID(parent) {
			return codexThread{}, nil
		}
	}
	var sourceName string
	if json.Unmarshal(header.Payload.Source, &sourceName) != nil {
		sourceName = string(header.Payload.Source)
	}
	modified := info.ModTime()
	return codexThread{
		origin: codexOrigin(sourceName, header.Payload.Originator),
		id:     header.Payload.ID, parent: parent, path: path, cwd: filepath.Clean(header.Payload.CWD),
		recency: modified.UnixMilli(), updated: modified.UnixMilli(), offset: -1, ordinal: -1,
		stamp: stamp{modified.UnixNano(), info.Size()},
	}, nil
}

func readRolloutHeader(reader *bufio.Reader) (codexRolloutHeader, error) {
	var header codexRolloutHeader
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return header, err
	}
	if json.Unmarshal(line, &header) != nil || header.Type != "session_meta" ||
		!isCodexID(header.Payload.ID) || !filepath.IsAbs(header.Payload.CWD) {
		return codexRolloutHeader{}, nil
	}
	return header, nil
}

func rolloutCodexMessages(ctx context.Context, thread codexThread) ([]message, error) {
	f, err := os.Open(thread.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(io.LimitReader(f, thread.stamp.size), 64*1024)
	header, err := readRolloutHeader(reader)
	if err != nil || header.Payload.ID != thread.id {
		return nil, err
	}
	var messages []message
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, err := reader.ReadBytes('\n')
		var row struct {
			Type      string
			Timestamp time.Time
			Payload   struct {
				Type, Message string
				Item          codexItem
				Turns         uint64 `json:"num_turns"`
			}
		}
		if json.Unmarshal(line, &row) == nil && row.Type == "event_msg" {
			data := row.Payload
			at := int64(0)
			if !row.Timestamp.IsZero() {
				at = row.Timestamp.UnixMilli()
			}
			switch data.Type {
			case "item_completed":
				if msg, visible := data.Item.visible(at); visible && !seen[data.Item.ID] {
					messages = append(messages, msg)
					if data.Item.ID != "" {
						seen[data.Item.ID] = true
					}
				}
			case "user_message", "agent_message":
				role := "assistant"
				if data.Type == "user_message" {
					role = "user"
				}
				if strings.TrimSpace(data.Message) != "" {
					messages = append(messages, message{role: role, text: data.Message, sentAt: at})
				}
			case "thread_rolled_back":
				for turns := data.Turns; turns > 0 && len(messages) > 0; {
					if messages[len(messages)-1].role == "user" {
						turns--
					}
					messages = messages[:len(messages)-1]
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return messages, nil
		}
		if err != nil {
			return nil, err
		}
	}
}
