package main

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed skills/pesh/SKILL.md
var skillMarkdown string

const skillUsage = "pesh skill setup"

func runSkill(args []string, out io.Writer) error {
	setup := len(args) > 0 && args[0] == "setup"
	if setup {
		args = args[1:]
	}
	flags := flag.NewFlagSet("skill", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) || (err == nil && !setup && flags.NArg() == 0) {
		_, err := fmt.Fprintln(out, "Usage: "+skillUsage+`
Install the pesh skill at ~/.agents/skills/pesh/SKILL.md for user-wide Codex discovery.
Use $pesh in Codex to select the skill. Setup preserves an existing edited skill.`)
		return err
	}
	if err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q (see pesh skill --help)", flags.Arg(0))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := filepath.Join(home, ".agents", "skills", "pesh", "SKILL.md")
	installed, err := installSkill(path)
	if err != nil {
		return fmt.Errorf("install pesh skill: %w", err)
	}
	status := "Installed"
	if !installed {
		status = "Already installed"
	}
	_, err = fmt.Fprintf(out, "%s %s\n", status, path)
	return err
}

func installSkill(path string) (bool, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	file, err := os.CreateTemp(dir, ".skill-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(skillMarkdown)
	if err := errors.Join(err, file.Close()); err != nil {
		return false, err
	}
	if err := os.Link(file.Name(), path); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return false, err
		}
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Size() == int64(len(skillMarkdown)) {
			data, err := os.ReadFile(path)
			if err == nil && string(data) == skillMarkdown {
				return false, nil
			}
		}
		return false, fmt.Errorf("%s already exists with different content", path)
	}
	return true, nil
}
