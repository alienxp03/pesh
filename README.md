# pesh

A terminal picker to search, preview, and resume saved [Pi](https://pi.dev) and Codex sessions.

![pesh showing grouped sessions, session details, and highlighted conversation matches in a synthetic session store](docs/screenshot.png)

## Install

On macOS (Apple Silicon or Intel):

```sh
brew install alienxp03/tap/pesh
```

If Homebrew reports **No available formula**, run `brew tap alienxp03/tap` and `brew update`, then retry the install.

The Homebrew install uses a prebuilt binary. SQLite is included. Put `pi` or `codex` on your `PATH` to resume sessions from that tool.

```sh
pesh                             # Pi and Codex in the current folder
pesh -g                          # Pi and Codex across all folders
pesh -g --source pi              # Pi only
pesh -g --source codex           # Codex only
pesh -g --source codex --archived # Also show archived Codex sessions
```

## Use

The picker opens in Normal mode. Press `/` to search, `Enter` to apply the query, then `Enter` again to resume the selected session. Press `?` for the hotkey guide.

| Key | Action |
| --- | --- |
| `/` | Enter Search mode. Type at least three characters to match session names, prompts, and replies. |
| `Enter` while searching | Apply the query and return to Normal mode without opening a session |
| `Esc` while searching | Cancel edits and restore the previous query |
| `j` / `k` in Normal mode, or `↑` / `↓` | Select the next or previous session |
| `Tab` | Switch between the exact current folder and Global; keep the query |
| `n` / `N` in Normal mode | Jump to the next or previous search match in the conversation |
| `Ctrl+D` / `Ctrl+U` in Normal mode | Scroll the preview down or up half a page |
| `PgUp` / `PgDn` | Scroll the preview by a page |
| `Enter` in Normal mode | Open the selected session in its original tool and folder |
| `y` / `Y` in Normal mode | Copy the session ID or the resume command |
| `?` in Normal mode | Show the hotkey guide |
| `q` or `Esc` in Normal mode | Quit |

- **Scope:** Current folder matches the exact directory. Global groups sessions by Git project, including its worktrees, or by folder outside Git. Results show the 100 newest matches.
- **Search:** Case-insensitive substring search across session names, prompts, and replies. Tool output and internal reasoning are not indexed.
- **Subagent runs:** Search includes linked Pi and Codex subagent transcripts. A child match shows its transcript in the parent's preview. The parent uses one result row, and Enter resumes the parent.
- **Archives:** Add `--archived` to search and preview archived Codex sessions. Unarchive them in Codex before resuming them in pesh.
- **Preview:** A full conversation with lightweight Markdown and highlighted matches. Search finds text in the original messages, including link destinations. The details panel shows the selected session's project, folder, last modified time, and ID.

## Session data and cache

`pesh` reads `~/.pi/agent/sessions` by default. It respects `PI_CODING_AGENT_DIR` and `PI_CODING_AGENT_SESSION_DIR` and never edits Pi's session files.

For Codex, pesh reads local history and metadata from SQLite. It uses `CODEX_HOME` (default `~/.codex`) and `CODEX_SQLITE_HOME` when set. It can read visible conversation events from local rollout logs when the SQLite schema is unavailable, or when a linked subagent has no projected text. Both agents share one pesh search index.

Results can be incomplete while **Indexing…** is visible. After the first pass, only changed session files are reprocessed. The local SQLite cache contains conversation text. To clear it, close `pesh` and remove the `pesh` folder under `~/Library/Caches` on macOS (or under `$XDG_CACHE_HOME` if set). The next run rebuilds it.

The current cache compresses message text when this saves space. The first launch can take longer while pesh copies and upgrades an existing Pi cache and indexes Codex. Older builds can continue to use their own cache files.

## Development

Requires Go 1.26 or newer.

```sh
go test ./...
go build .
bash scripts/package-macos.sh 0.1.0
```

A version tag such as `v0.1.0` starts the release workflow. It tests the code and publishes both macOS archives and `SHA256SUMS` to GitHub Releases. The [Homebrew tap](https://github.com/alienxp03/homebrew-tap) is updated separately using `scripts/homebrew-formula.sh` with the release archives and their download URL.
