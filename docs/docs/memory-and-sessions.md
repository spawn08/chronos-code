---
title: Memory and sessions
description: Decide what to save, resume a conversation, manage durable notes and control which history reaches the model.
---

# Memory and sessions

Resume a **session** to continue a conversation. Save a **note** for a fact you'll need on a different task. Put team rules in **project instructions** so people can review them in Git.

| What you want | What to use | Lifetime |
|---|---|---|
| “Use this fixture for today's bug.” | Message or `@` file mention | This conversation, subject to context limits |
| “Continue yesterday's fix.” | `/session list` and select the conversation | Until deleted or cleaned up |
| “What did you suggest last time?” | Just ask; the agent searches earlier sessions | Until the session is deleted or cleaned up |
| “This repo stores prices in cents.” | Ask to update the project note | Across sessions in this checkout |
| “Always run the billing suite before merging.” | [AGENTS.md](./agents-and-skills#project-instructions) | As long as the instruction applies |

## Save and correct a fact

The agent keeps its own notes across sessions: what you prefer, and per project the commands, places and pitfalls it learned. It decides what to record; ask it to remember “I prefer short diffs” or “This repo stores prices in cents” to be sure. The notes live in the data directory, never in your repository:

- `~/.chronos-code/memory/user/MEMORY.md` for you, across projects.
- `~/.chronos-code/memory/projects/<name>-<hash>/MEMORY.md` for this checkout, plus any detail files the agent keeps next to it.

Each session starts with both MEMORY.md files. The agent keeps MEMORY.md short (about 40 lines) and moves detail to other files there; files MEMORY.md doesn't name are listed so none is forgotten. Notes are hints: the agent checks them before relying on them.

- Use `/memory` to see both notes, where they are and the other files. You can edit the files yourself.
- Earlier versions of every file are kept in `.backups` next to it (the last 20). Ask the agent to restore one, or copy it back.
- The agent writes notes without asking. Set `memory.confirm_writes: true` to approve each write. Writes containing obvious credentials are refused.

### Ask about an earlier conversation

Every message and reply is saved as it happens, so a conversation survives closing or a crash of the terminal. A new session starts empty, but when you refer to an earlier conversation (“the songs you listed yesterday”), the agent finds it with `search_sessions` and reads it with `read_history`, even if that conversation happened in another folder. Set `session.history_scope: project` to keep the search to the current project; the team server always does. To continue a conversation instead, use `/session list` or `/resume`.

### What to keep

| Good candidates | Keep out of notes |
|---|---|
| A verified setup step not obvious from the code | Today's pass count or a pasted test log |
| A recurring preference for how to present a review | A one-off formatting request |
| A repository constraint that is easy to miss | An unconfirmed diagnosis, credentials or customer data |

### Older YAML notes

`/memory` shows the current user and project notes. Notes saved by earlier versions in `~/.chronos-code/memory.db` are copied into MEMORY.md once. Use `/memory legacy` or `chronos-code memory` to inspect existing workspace YAML notes; they are separate and aren't imported automatically. To restore the older keyword recall and one-line `remember project:`, `recall-past:` and `forget:` messages, set `memory.agent_managed: false` and `memory.auto_extract: true`. Even the legacy `user` category is project-local.

:::caution Review before sharing
Notes and session exports can contain private information. Don't record keys, credentials or customer data. Review `git status` before committing `.chronos-code/`. Relevant context may be sent to your model provider.
:::

## Keep a long task in context

The agent can call `manage_context` to preview older text results and trim selected outputs from future model requests. It keeps the latest three tool rounds, messages and call IDs. Each shortened result has its beginning, its end and a `read_artifact` reference to the full output in that session. This avoids having to rerun commands. Ask the agent to restore the untrimmed view if needed. This filter doesn't delete saved messages or reverse separate context compaction. A change can invalidate the provider's prefix cache, so it's most useful on long tasks.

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

- **Notes:** `~/.chronos-code/memory/` (MEMORY.md files, detail files and `.backups`), independent of the session ledger. Legacy YAML stays in `.chronos-code/memory/` in the workspace.
- **Sessions:** a project-specific `sessions.db` under `~/.chronos-code/projects/` by default. Managed local databases use SQLite write-ahead logging for durable events. Use the export command for a readable conversation. Don't copy only the `.db` file from a live database; recent writes may be in its `-wal` file.
- **Optional stores:** layered memories and learning telemetry are off by default. Turning them off does not erase older records. `CHRONOS_CODE_DATA_HOME` relocates the managed runtime data root, not the workspace notes.

## Choose what crosses sessions

Here are the **bundled defaults**. Existing user or repository settings can override them. Edit [configuration](./configuration) and restart to change them.

```yaml
memory:
  enabled: true
  agent_managed: true            # the agent keeps MEMORY.md notes
  confirm_writes: false          # write notes without asking
  auto_extract: false            # legacy one-line commands
  layered_enabled: false         # opt in to database-backed memory layers
session:
  auto_resume: false             # start with a new conversation
  recall_prior_summaries: false  # don't look up other session summaries
  history_scope: all             # earlier sessions the agent can search: all or project
learning:
  enabled: false                 # don't collect new learning telemetry
```

Set `session.auto_resume: true` if you usually continue one conversation. Enable `session.recall_prior_summaries` only if you want summaries of **other** conversations considered for context. `memory.layered_enabled: true` adds explicit layer tools. Automatic outcome recording and keyword recall stay off while `agent_managed` is on. `learning.enabled: true` is separate: it enables learning from traces; review suggestions with `/learn`.

**Want fewer records?** `memory.enabled: false` disables note storage and recall in the agent, not session history. For automated runs, review the [headless storage flags](./headless-integration) and the files your commands create.
