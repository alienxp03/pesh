---
name: pesh
description: Search saved Codex and Pi sessions with pesh. Use when asked to find a past coding session, recover a prior decision, or read a local transcript.
---

Use the installed `pesh` CLI. Read `pesh search --help` and `pesh show --help` for the options supported by that build.

1. Search the relevant Git repository or time range. Use a small result limit.
2. Take `source` and `id` from a search result. Use the result's `path` for Pi sessions with an empty `id`.
3. Pass that reference to `pesh show` and request a small number of messages. Use the returned JSON as context for the current task.
