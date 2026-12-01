---
name: pesh
description: Search saved Codex and Pi sessions with pesh. Use when asked to find a past coding session, recover a prior decision, or read a local transcript.
---

Use the installed `pesh` CLI. Read `pesh search --help` and `pesh show --help` for the options supported by that build.

1. Search the relevant Git repository or time range. Use a small result limit.
2. Check `excerpt.text` to verify each match. The title and the latest messages may be unrelated. If a quoted phrase has no results, try a shorter phrase or separate terms.
3. If you need more context, pass `source` and `id` to `pesh show`. Use `path` for Pi sessions with an empty `id`. Increase `--last` if the relevant discussion is older.
