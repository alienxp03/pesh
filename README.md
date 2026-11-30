# pesh

A terminal picker to search, preview, and resume saved [Pi](https://pi.dev) sessions.

![pesh searching a synthetic session store, with the hotkey guide open](docs/screenshot.png)

## Install

Requires Go 1.26 or newer. SQLite is built into the binary. Put `pi` on your `PATH` to resume a session.

```sh
go install github.com/alienxp03/pesh@latest
pesh     # Start in the current folder
pesh -g  # Start in Global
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
| `Enter` in Normal mode | Open the selected session in Pi, in its original folder |
| `y` / `Y` in Normal mode | Copy the session ID / copy `pi --session <id>` |
| `?` in Normal mode | Show the hotkey guide |
| `q` or `Esc` in Normal mode | Quit |

- **Scope:** Current folder matches the exact directory. Global groups sessions by Git project, including its worktrees, or by folder outside Git. Results show the 100 newest matches.
- **Search:** Case-insensitive substring search across session names, prompts, and replies. Tool output and internal reasoning are not indexed.
- **Preview:** A full conversation with lightweight Markdown and highlighted matches. Search finds text in the original messages, including link destinations. The details panel shows the selected session's project, folder, last modified time, and ID.

## Session data and cache

`pesh` reads `~/.pi/agent/sessions` by default. It respects `PI_CODING_AGENT_DIR` and `PI_CODING_AGENT_SESSION_DIR` and never edits Pi's session files.

Results can be incomplete while **Indexing…** is visible. After the first pass, only changed session files are reprocessed. The local SQLite cache contains conversation text. To clear it, close `pesh` and remove the `pesh` folder under `~/Library/Caches` on macOS (or under `$XDG_CACHE_HOME` if set). The next run rebuilds it.

## Build and package

```sh
go test ./...
go build .
bash scripts/package-macos.sh 0.1.0
```

To distribute via Homebrew, upload both archives under `dist/` to the same HTTPS URL, then generate `Formula/pesh.rb` for your tap:

```sh
bash scripts/homebrew-formula.sh 0.1.0 https://example.com/releases/v0.1.0 > /path/to/tap/Formula/pesh.rb
brew install owner/tap/pesh
```

For a local-only tap, use `file://$PWD/dist` as the base URL and keep the archives in place.
