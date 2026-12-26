---
title: Memory and sessions
description: Decide what to save, resume a conversation, manage YAML notes and control which history reaches the model.
---

# Memory and sessions

Resume a **session** to continue a conversation. Save a **note** for a fact you'll need on a different task. Put team rules in **project instructions** so people can review them in Git.

| What you want | What to use | Lifetime |
|---|---|---|
| “Use this fixture for today's bug.” | Message or `@` file mention | This conversation, subject to context limits |
| “Continue yesterday's fix.” | `/session list` and select the conversation | Until deleted or cleaned up |
| “This repo stores prices in cents.” | `remember project:` | A YAML note, until forgotten |
| “Always run the billing suite before merging.” | [AGENTS.md](./agents-and-skills#project-instructions) | As long as the instruction applies |

## Save and correct a fact

Send each line as its **own message** in the app:

```text
remember project: Shipping thresholds are stored in cents, not dollars.
```

```text
recall-past: shipping thresholds
```

Use `/memory` to inspect notes and their IDs. To correct an obsolete fact, send `forget: mem_ID` with the actual ID, then save a replacement. Forgetting a note doesn't redact earlier chat messages or exports.

The bundled settings save explicit notes under `.chronos-code/memory/` in the workspace. `remember user:` records a preference, and `remember:` records feedback. In the default file store these **categories are project-local**, even the user category. Keep notes short and specific. In normal chat, unrelated recent notes aren't substituted when no note matches the query.

:::caution Review before sharing
YAML notes and session exports can contain private information. Don't record keys, credentials or customer data. Review `git status` before committing `.chronos-code/`. Relevant context may be sent to your model provider.
:::

## Resume without repeating work

1. Type `/session` to see the current ID. To switch, use `/session list` and select a conversation, or `/resume <id>`.
2. Look at `/diff` and `/status`. Resuming restores conversation history, **not an earlier checkout**. A command that was interrupted may already have changed files.
3. Ask: “Summarize the last verified result and check which files changed since then. Don't edit yet.” Then decide whether to continue.

In a terminal, replace `SESSION_ID` with an ID from the list:

```bash
chronos-code session list
chronos-code session export SESSION_ID ./conversation.json
chronos-code --resume SESSION_ID
```

`/compact` summarizes older messages in the current session using a model call. `/clear` starts a new conversation. Neither erases the old session. To remove a session, check the ID first, then run `chronos-code session delete SESSION_ID`. Preview age-based cleanup with `chronos-code cleanup run --dry-run`.

## What is stored where?

- **Notes:** workspace YAML files, independent of the session ledger.
- **Sessions:** a project-specific `sessions.db` under `~/.chronos-code/projects/` by default. Managed local databases use SQLite write-ahead logging for durable events. Use the export command for a readable conversation. Don't copy only the `.db` file from a live database; recent writes may be in its `-wal` file.
- **Optional stores:** layered memories and learning telemetry are off by default. Turning them off does not erase older records. `CHRONOS_CODE_DATA_HOME` relocates the managed runtime data root, not the workspace notes.

## Choose what crosses sessions

Here are the **bundled defaults**. Existing user or repository settings can override them. Edit [configuration](./configuration) and restart to change them.

```yaml
memory:
  enabled: true
  auto_extract: true             # handle explicit one-line memory messages
  layered_enabled: false         # opt in to database-backed memory layers
session:
  auto_resume: false             # start with a new conversation
  recall_prior_summaries: false  # don't look up other session summaries
learning:
  enabled: false                 # don't collect new learning telemetry
```

Set `session.auto_resume: true` if you usually continue one conversation. Enable `session.recall_prior_summaries` only if you want summaries of **other** conversations considered for context. `memory.layered_enabled: true` adds stored outcomes and layered recall. `learning.enabled: true` is separate: it enables learning from traces; review suggestions with `/learn`.

**Want fewer records?** `memory.enabled: false` disables note storage and recall in the agent, not session history. For automated runs, review the [headless storage flags](./headless-integration) and the files your commands create.
