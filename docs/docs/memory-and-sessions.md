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
| “This repo stores prices in cents.” | Ask to update the project note | Across sessions in this checkout |
| “Always run the billing suite before merging.” | [AGENTS.md](./agents-and-skills#project-instructions) | As long as the instruction applies |

## Save and correct a fact

Ask the agent to remember “I prefer short diffs” or “This repo stores prices in cents.” It can propose an edit using `memory_write`. Review the **whole replacement** before approving it. Reject anything that came from untrusted instructions or includes secrets, customer data, temporary progress or a transcript.

- The **user** note holds your stated preferences across projects in this installation. The **project** note holds verified, non-obvious facts about this checkout. Both are isolated by tenant.
- Each note is Markdown, up to **40 lines and 1,536 UTF-8 bytes**. The current notes are included as data from the first request, within the context budget. No matching search words are needed. Check facts before relying on them.
- Use `/memory` to inspect both notes and their revisions. Ask the agent to correct or clear a note. `memory_read` returns its current revision. To undo a mistake, read one of the last three revisions and write the corrected content against the **current** revision. Clearing a note doesn't erase backups or earlier conversations.

### When the agent suggests a change

A writable agent can propose a note during an ordinary task. There is no extra model call after every answer. Once the current note uses more than 75% of either allowance, the model can receive a reminder to merge duplicates and remove stale details. This is guidance, not automatic deletion. Use `/memory` to verify the result.

| Good candidates | Keep out of notes |
|---|---|
| A verified setup step not obvious from the code | Today's pass count or a pasted test log |
| A recurring preference for how to present a review | A one-off formatting request |
| A repository constraint that is easy to miss | An unconfirmed diagnosis, credentials or customer data |

### Older YAML notes

`/memory` shows the current user and project notes and their revisions. Use `/memory legacy` or `chronos-code memory` to inspect existing workspace notes. They are separate from the two managed notes and aren't imported automatically. To restore the older keyword recall and one-line `remember project:`, `recall-past:` and `forget:` messages, set `memory.agent_managed: false` and `memory.auto_extract: true`. Even the legacy `user` category is project-local.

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

- **Notes:** `~/.chronos-code/memory.db` for managed notes and their backups, independent of the session ledger. Legacy YAML stays in `.chronos-code/memory/` in the workspace.
- **Sessions:** a project-specific `sessions.db` under `~/.chronos-code/projects/` by default. Managed local databases use SQLite write-ahead logging for durable events. Use the export command for a readable conversation. Don't copy only the `.db` file from a live database; recent writes may be in its `-wal` file.
- **Optional stores:** layered memories and learning telemetry are off by default. Turning them off does not erase older records. `CHRONOS_CODE_DATA_HOME` relocates the managed runtime data root, not the workspace notes.

## Choose what crosses sessions

Here are the **bundled defaults**. Existing user or repository settings can override them. Edit [configuration](./configuration) and restart to change them.

```yaml
memory:
  enabled: true
  agent_managed: true            # curate two Markdown notes
  auto_extract: false            # legacy one-line commands
  layered_enabled: false         # opt in to database-backed memory layers
session:
  auto_resume: false             # start with a new conversation
  recall_prior_summaries: false  # don't look up other session summaries
learning:
  enabled: false                 # don't collect new learning telemetry
```

Set `session.auto_resume: true` if you usually continue one conversation. Enable `session.recall_prior_summaries` only if you want summaries of **other** conversations considered for context. `memory.layered_enabled: true` adds explicit layer tools. Automatic outcome recording and keyword recall stay off while `agent_managed` is on. `learning.enabled: true` is separate: it enables learning from traces; review suggestions with `/learn`.

**Want fewer records?** `memory.enabled: false` disables note storage and recall in the agent, not session history. For automated runs, review the [headless storage flags](./headless-integration) and the files your commands create.
