# pesh

Search, preview, and resume saved Pi and Codex sessions. Use the terminal picker to browse or the JSON CLI to look up past work from scripts and agents.

![pesh showing grouped sessions and highlighted conversation matches](docs/screenshot.png)

## Install

On Apple Silicon or Intel macOS:

```sh
brew install alienxp03/tap/pesh
```

Run `brew update` if the formula is missing. The binary includes SQLite. To resume sessions, put the corresponding `pi` or `codex` command on your PATH.

## Terminal picker

`pesh` starts in the exact current folder. Use `pesh -g` to start in Global scope. Use `--source pi` or `--source codex` to select a source at startup.

| Key | Action |
| --- | --- |
| `/` | Search session names, prompts, and replies. Type at least three characters. |
| `Enter` / `Esc` while searching | Apply or cancel the query |
| `j` / `k` or `↑` / `↓` | Select a session |
| `Tab` / `Shift+Tab` | Cycle Folder, Repo, and Global forward / backward. Keep the query. |
| `s` | Cycle All, Pi, and Codex |
| `a` | Toggle archived Codex sessions |
| `n` / `N` | Jump to the next or previous match in the preview |
| `Ctrl+D` / `Ctrl+U` | Scroll the preview by half a page |
| `Enter` in Normal mode | Resume the selected session without moving your shell |
| `c` in Normal mode | Resume and move your shell to the session folder when it exits (requires setup below) |
| `y` / `Y` | Copy the session ID or resume command |
| `?` | Show all hotkeys |
| `q` / `Esc` in Normal mode | Quit |

Repo includes subfolders and linked Git worktrees. Global groups sessions by project or folder. Search includes linked subagent runs and shows their matches under the parent session. Unarchive a Codex session before resuming it.

### Switch to a running session

A launcher can set `PESH_SWITCH_COMMAND` to an executable and start `pesh -g --switch`. In this mode, Enter sends one JSON object on stdin, with the same fields as `pesh show` and up to 20 recent messages. The executable runs without a shell. Exit zero to close the picker after switching. On failure, print a short reason to stderr; Pesh stays open and does not resume. The `c` shortcut is disabled in this mode.

Plain `pesh` ignores `PESH_SWITCH_COMMAND` and resumes as usual. The Details pane shows the session source: **Pi**, **Codex Desktop**, or **Codex CLI**. If the Codex origin is unknown, pesh says so. When known, the JSON includes `origin: "app"` or `origin: "cli"`, which a switch handler can use to choose where to open it.

### Keep the session folder after resume

For Bash or Zsh, add this function to `~/.bashrc` or `~/.zshrc`, then start a new shell:

```sh
pesh() {
    local tmp dir='' rc=0
    tmp=$(mktemp -d "${TMPDIR:-/tmp}/pesh.XXXXXXXX") || return 1
    PESH_CHDIR_FILE="$tmp/cwd" command pesh "$@" || rc=$?
    if [ "$rc" -eq 0 ] && [ -f "$tmp/cwd" ]; then
        IFS= read -r -d '' dir < "$tmp/cwd" || dir=''
    fi
    rm -f -- "$tmp/cwd"
    rmdir -- "$tmp"
    if [ -n "$dir" ]; then
        builtin cd -- "$dir"
    else
        return "$rc"
    fi
}
```

Press `c` instead of `Enter`. The shell moves only after Pi or Codex exits successfully. Quitting the picker does not move the shell.

## JSON CLI

```sh
pesh search --repo . --since 7d --limit 10 "database migration" "rollback plan"
pesh show --source codex ID --last 20
```

Pass the `source` and `id` from a search result to `show`. For Pi, you can also pass the result’s `path`. `show` returns session metadata and a `messages` array in conversation order. The default is the last 20 user and assistant messages. Each message has a `role`, `text`, and UTC `timestamp`. Missing timestamps are `null`.

`search` returns the newest matches first as a JSON array. The default limit is 100. All terms must match in the session or its linked subagent runs. Quote multi-word phrases and put flags before terms. Term matches include one `excerpt` with the message `role` and `text`, up to 80 characters before and after the match. Use `match_start` (inclusive) and `match_end` (exclusive) as Unicode character offsets into `text`.

| Search flag | Effect |
| --- | --- |
| `--source pi\|codex` | Search one source. The default is both. |
| `--cwd DIR` | Match the exact folder |
| `--repo DIR` | Include the Git repo and its linked worktrees |
| `--since TIME` / `--until TIME` | Filter by modification time. Start is inclusive and end is exclusive. |
| `--limit N` | Cap the result count |
| `--archived` | Include archived Codex sessions. Also works with `show`. |

Time bounds accept UTC dates, RFC3339 timestamps, and ages such as `24h` or `7d`. You can omit search terms when you supply a folder, repo, or time bound. Run `pesh search --help` or `pesh show --help` for syntax.

## Codex skill

```sh
pesh skill setup
```

This installs `~/.agents/skills/pesh/SKILL.md`. Invoke it with `$pesh`, or ask Codex to find a past session, recover a decision, or read a transcript. The skill uses help from the installed CLI. Setup preserves an existing edited skill.

## Session data and cache

Pi sessions default to `~/.pi/agent/sessions`. Override that with `PI_CODING_AGENT_DIR` or `PI_CODING_AGENT_SESSION_DIR`. Codex history comes from SQLite under `CODEX_HOME` (default `~/.codex`) or `CODEX_SQLITE_HOME`. pesh can read local rollout logs when SQLite history is unavailable or a linked run has no projected text.

Both sources share a local SQLite search cache under `~/Library/Caches/pesh` on macOS or `$XDG_CACHE_HOME/pesh` if set. The cache contains conversation text. The first run builds the index and later runs refresh changed sessions. For Pi, pesh skips tool output and commits the first session before it batches the rest. Picker results may be incomplete while **Indexing…** is visible. `pesh search` waits for the refresh to finish before it returns JSON.

## Development

Requires Go 1.26 or newer.

```sh
go test -race ./...
go vet ./...
go build .
```

A version tag such as `v0.1.1` runs CI and publishes both macOS archives and `SHA256SUMS`. The Homebrew formula generator is `scripts/homebrew-formula.sh`.
