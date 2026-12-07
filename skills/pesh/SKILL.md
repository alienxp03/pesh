---
name: pesh
description: Search saved Codex and Pi sessions with pesh. Use when asked to find a past coding session, recover a prior decision, or read a local transcript.
---

Use the installed `pesh` CLI. Check command help if a flag is not available in that build.

1. Search the relevant Git repo or time range with a small limit. Use `--exclude-session ID` if you know the current session ID and it repeats the query. Check `excerpt.text`; the title and latest messages can be unrelated. If an exact phrase finds no results, try a shorter phrase or separate terms.
2. For a handoff, pass the result's `source` and `id` to `show --last N`. Use `path` if the Pi result has an empty `id`. If you already know the ID, skip `search`. Use `show --refresh` only if you need changes newer than the index.
3. For an older decision, pass the result's `match_ref` to `show --around` instead of increasing `--last`. Add `--archived` to `show` for an archived Codex result. Use `search --wait` for a fresh inventory if another process could be indexing.

```sh
pesh search --repo . --limit 5 'database migration' |
  jq '.[] | {source, id: (if .id == "" then .path else .id end), modified, archived, match_ref, excerpt: .excerpt.text}'
pesh show --source pi ID --last 8 | jq '.messages[] | {role, text}'
pesh show --around MATCH_REF --context 3 | jq '{match_index, messages}'
```

`--last` counts user and assistant messages, not lines. The JSON field is `messages[].text`, not `content`.
