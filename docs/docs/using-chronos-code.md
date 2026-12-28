---
sidebar_position: 3
title: Using Chronos Code
description: Learn what to type in the terminal app, when to approve a tool, how to inspect a turn and how to manage context.
---

# Using Chronos Code

Run `chronos-code` in your project folder. **A turn** starts when you send a request. The agent can read files, call tools and use their results to decide what to do next before it replies. You can watch, steer or interrupt that work. For a guided example, [fix a bug and test it](./getting-started).

| Type this in the app | What happens |
|---|---|
| `Where is the shipping threshold defined?` | Ask the active agent. |
| `Explain @shipping.cjs` | Include a file excerpt with your question. |
| `@reviewer Check the shipping tests for missing cases` | Switch to a configured reviewer and send the request. |
| `/help` | Show commands and shortcuts. |
| `!git status --short` | Run a workspace command yourself, subject to policy. |

The transcript sits above the composer. Below your draft, check the Git branch, workspace, active model and context usage. Type `/` for commands with descriptions, or press `Ctrl+P` to search the command palette. `Ctrl+F` searches a snapshot of the visible transcript history without changing your draft. Press `Enter` for the next match, `↑` for the previous one and `Esc` to return to live output.

## Asking for work

Give the agent an observed result, the result you want and a way to check it. If you aren't sure what's wrong yet, start with a question in [plan mode](#plan-mode).

```text
The orders endpoint returns 500 for an empty cart. It should return 400.
Add a regression test, fix only the empty-cart path, and run the order tests.
Report the command and result.
```

### Point at files with `@`

Type `@` and a project-relative path. Use `↑` / `↓` to select a completion and `Tab` to accept it.

```text
Compare @shipping.cjs with @shipping.test.cjs. Which input would catch a change from >= to >?
```

A mention includes **an excerpt**, not necessarily the whole file. Up to eight files share an input budget, with at most 1 KiB per file. The attachment receipt shows what's included, truncated or omitted. For a long file, name the function or line range you want the agent to read. Chronos Code can also extract text from PDF and DOCX files.

Large pastes appear as placeholders while you compose. You can delete a placeholder before sending. If the request exceeds the inline budget, Chronos Code saves the full request as an artifact and gives the agent a reference to read.

### Delegate an independent review

**No slash command is required.** The default model decides whether to work directly or delegate an independent task to a temporary specialist with a limited tool set. For a small fix it can stay in the main conversation. To request a second opinion explicitly, ask for a focused review:

```text
Delegate a read-only review of shipping.cjs. Have the specialist check the
threshold at 4999, 5000 and 5001 cents. Return file:line evidence and
unanswered questions. Don't edit files or start a second implementation.
```

If `/agents` lists a role you want to use, call it directly. The examples below assume you [configured a reviewer](./agents-and-skills#custom-agents).

| Intent | Command |
|---|---|
| Switch the active agent | `/agent reviewer` |
| Request a separate report without switching | `/subagent reviewer Check shipping.cjs against its tests` |
| Include recent chat text for a follow-up | `/subagent --fork reviewer Recheck the boundary we discussed` |

`--fork` adds up to 8 KiB of recent whole messages from the displayed conversation. It excludes raw tool events, system blocks and interrupted responses. **The conversation may contain sensitive text** and the specialist can use a different model. Omit `--fork` to send a self-contained assignment. This is not a separate Git worktree: avoid concurrent edits to the same files.

## Plan mode

Use `/plan on` **before** sending a task, or launch `chronos-code --plan-mode`. The agent can investigate but can't edit project files or run shell commands. A plain question needs no plan. For an implementation request, look for **Plan ready for review**.

| Key at plan review | Result |
|---|---|
| `y` or `Enter` | Turn off plan mode and start implementation automatically in the next turn. Normal tool permissions apply. |
| `n` or `Esc` | Stay in plan mode. Send your feedback as the next message. |
| `a` | Approve and also allow `file_write` calls for the session. Other tools can still ask. |

For example, after `n`, try: `Keep the public API unchanged. Show how the old client will be tested.`

`/plan` shows the current mode. `/plan off` leaves planning without approving a plan or starting implementation. In [headless runs](./headless#plan-first-then-implement), plans are approved automatically.

## Approvals

**Permission Required** is about a specific tool call. Check the tool name, path, arguments or command before responding. The default policy allows ordinary reads and some commands such as `go test` without a prompt. It normally asks for writes, other shell commands and external tool calls.

| Key at a tool prompt | Result |
|---|---|
| `y` or `Enter` | Allow this call once. |
| `n` or `Esc` | Deny this call. Tell the agent what to do instead if needed. |
| `a` | Allow this tool for the rest of the session, **not just these arguments**. |
| `A` | Allow all policy-permitted tools for the rest of the session. |

Prefer `y` for a new workflow. For example, `a` on a shell prompt can approve later commands unrelated to the test you just read. No approval overrides a hard [policy denial](./security).

A **Question** dialog asks for information, not permission. Move with `↑` / `↓` or `Tab`, choose **Other** to type an answer, and press `Enter` to continue. For multiple selections, toggle choices with `Space`. `Esc` cancels the questions.

### Working with directories outside the workspace

**Access outside the workspace** asks for a directory grant, not a single file. Check **Directory** as well as **Requested**: the grant can cover the enclosing Git repository or nearest existing directory. Press `y` or `Enter` to grant access until the app exits, or `n` or `Esc` to deny it.

- `/add-dir ../shared read` grants read access. Writes and shell working directories require read/write access. Omitting `read` grants **read/write**.
- `/add-dir` lists grants. They're not saved to configuration. Denied paths still apply, and neither the filesystem root nor your home directory can be granted.
- `--yolo` doesn't skip this prompt. Headless runs can't request a grant.

## While a task is running

| What you need | What to do in the message box |
|---|---|
| Correct the current approach | Type a plain message such as `Use the existing fixture instead` and press `Enter`. The agent picks it up after a tool round. Check the status line: if the turn can't take input, the message queues instead. |
| Give it another task afterward | Type the follow-up and press `Alt+Enter`. |
| Check progress without interrupting | Open `/inspect`, `/inspect operational` or `/diff`. These work mid-turn. |
| Stop the current agent turn | Press `Ctrl+C` or `Esc` while following live output. **Queued messages still run** and existing edits remain. When idle, `Ctrl+C` exits. |

Most other commands, `!` commands and agent switches queue while busy. Wait until the turn finishes to use `/clear`, `/resume` or `/compact`.

## Seeing what it did

The transcript shows short tool previews. Press `Ctrl+O` to expand or collapse captured details for the running or latest turn. To verify a result, look for the actual command, output and exit status, not just the final answer.

| Question | Open |
|---|---|
| What did the agent try? | `/inspect` for the current or latest turn's text, tool arguments, results and errors. |
| Which edits did it attempt this turn? | `/inspect changes` for captured edit calls and results, including attempts that failed. |
| What's on disk now? | [`/diff`](#review-workspace-changes) for a read-only Git snapshot, including changes that predate the turn. |
| What context was available? | `/inspect context` for the latest context report, including source sizes, omissions and truncation. |
| Is the task still running? | `/inspect operational` for task state, verification, remaining limits, specialists and changed paths. |

**In the inspector**, scroll with `↑` / `↓` or `Page Up` / `Page Down`. In turn details, use `→` / `←` to step through individual entries. `Ctrl+Y` copies the current view. `Esc` closes it. These are snapshots: reopen to refresh. Large results can be truncated.

`/rewind` (or `/undo`) restores the last checkpointed file write in this session. It refuses if the file's contents or permissions have since changed. It doesn't roll back a whole turn or undo shell commands.

## Running your own commands

Prefix a command with `!` to run it through the workspace shell tool without a model turn. Output appears in the transcript. Policy, plan mode and approvals still apply.

```text
!git status --short
```

On Windows, Chronos Code uses PowerShell 7 (`pwsh`) if installed, otherwise Windows PowerShell, then `cmd.exe`. You do **not** need Git Bash, WSL or `sh`. The composer shows the selected shell as you type `!`. Try `!Get-Location` in PowerShell or `!cd` in `cmd`. Unix hosts use `sh`, and Linux container sandboxes use `/bin/sh`.

Each command starts fresh in the workspace. A `cd` or environment assignment won't persist to the next command. `Ctrl+C` stops a foreground command without leaving the terminal. Sending another prompt while the command runs queues it until the command finishes.

### Background jobs

The model can start a shell in the background immediately and continue other work. With the default configuration, a long-running foreground command also yields a job ID after 30 seconds rather than blocking the turn indefinitely. Normal approvals still apply. Starting a job does not mean its tests passed: the agent must collect the result.

Use `!` for a command you want to wait for. For a long test or watcher, use `/bg` and keep working:

```text
/bg go test ./...
/jobs
```

Copy the **full ID** returned by the command. Replace the examples below with that ID. Shells use `sh-…`; supervised tool runs, including specialists that yield early, use `run-…`.

| Command | What happens |
|---|---|
| `/jobs` | Show a snapshot of session shells and active runs, even during a turn. Reopen to refresh. |
| `/jobs output sh-…` | Preview recent output without advancing the agent's read position. |
| `/jobs output run-…` | Check the status or retrieve the final report without waiting. |
| `/jobs send run-… Check only the boundary case` | Queue a correction for a running specialist at its next tool boundary. |
| `/jobs stop sh-…` or `/jobs stop run-…` | Request cancellation. Check status again; stopping does not undo writes. |

`/bg` uses the same workspace, permissions and shell policy as `!`. It is unavailable in the mandatory container sandbox. These jobs belong to the app, not to a persistent terminal service. Stop watchers before leaving. Finished shells are retained only briefly.

## Open links and files

Click a visible HTTP or HTTPS address to launch your browser, or click a file reference to inspect it without leaving the conversation. The destination is shown alongside a Markdown label. Check it before opening. Drag to select instead of following a link.

```text
/preview shipping.cjs:12
/preview docs/guide.md
```

The viewer docks beside the chat at **90 columns or wider** by default. On narrower screens, it uses the full transcript width without covering the composer. For both `/preview` and `/diff`, click **[Expand]** (or **[+]** in a compact panel) to use the full transcript width, and **[Shrink]** to dock beside chat again. `Alt+Z` switches between the two sizes. Below **56 columns**, the panel stays full width until there's room to dock it.

Use the mouse wheel over the preview or `Alt+↑` / `Alt+↓` to scroll. Click **[×]** or press `Esc` to close the preview.

Markdown is formatted, HTML is shown as readable text without running scripts or loading resources, and other files are shown as wrapped plain text. Use a `:line`, `:line:column` or `#Lline` suffix to view the original source at that line, including for Markdown and HTML. Local links in Markdown and HTML resolve relative to the displayed file. The viewer accepts UTF-8 text up to 128 KiB. It can also open Chronos terminal logs from the current session, even though they're stored outside the workspace. Other files outside the workspace, binary files, and symlink escapes are blocked.

If clicks don't work, check `/mouse` or type `/preview` followed by the destination. Mouse capture is on by default.

## Review workspace changes

Press **F5**, run `/diff`, or type `show diff` to open the read-only review. It works while the agent runs, keeps your draft, and does not start a model turn. Standalone requests like `show me the diff` open the panel; prompts that also ask for analysis still go to the agent. When changes are detected, **Review changes F5** appears by the branch name, and the first turn that edits files mentions the shortcut once.

The panel compares the working tree (staged, unstaged, and non-ignored untracked files) with `HEAD`. Run `/diff internal/tui` to narrow it to a file or folder. Outside a Git working tree, the panel says **Nothing to compare** and does not scan nested repositories. Use `/inspect changes` instead for edit calls from the current or latest turn.

One changed file opens immediately. With several files, the panel starts with a list of statuses and line counts. Click a row to expand or collapse its patch, press **Alt+↑/↓** to move between files, or press **F4** to switch between the list and all patches. The old and new numbers stay aligned as long lines wrap inside the code column. **Ctrl+F** searches the visible review; use **F4** to search across all patches. **F5** refreshes and keeps the selected file if it is still changed.

At 110 columns or more the panel opens beside the conversation. Drag the divider or use **F6/F7** to resize; **F8** toggles between full width and split view. **Esc** or **← back** closes the panel. If the snapshot is truncated, use `git diff HEAD` for the full tracked patch and `git status --short` to list untracked files.

## Sessions

A session holds a conversation. By default, starting the app opens a fresh one. To pick up a thread, use `/session list`, type to filter, press `Tab` to inspect details, then `Esc` to return and `Enter` to resume.

| Command | Use it to… |
|---|---|
| `/session` | Find the current session ID and resume command. |
| `/resume` or `/resume <id>` | Reopen the latest prior conversation for the active agent or choose one by ID. From the terminal, use `chronos-code --resume <id>`. |
| `/compact` | Continue the same task with a summary of older history. This takes a model call. |
| `/clear` | Start a new session and clear the screen, without reverting files or deleting the old session. |

**Stopped task?** Check `/status` first. For eligible tasks, `/task resume` continues after a cancellation, failed verification or stalled work; `/task retry` retries unfinished work after a timeout or retryable provider error. Neither is the same as reopening a conversation.

## Memory

Ask in ordinary language: “Remember for this project that shipping thresholds are stored in cents, not dollars.” Then run `/memory` to check what was actually saved. Use a **project note** for repository facts and a **user note** for personal preferences. See [Memory and sessions](./memory-and-sessions) for limits, revisions and older records.

## Models, thinking and cost

| Command | What to look for |
|---|---|
| `/model` | Active provider and model, plus available choices. Use `/model <provider> <model>` to switch. |
| `/think` | Current thinking level. Where supported, set `auto`, `off`, `low`, `medium`, `high`, `xhigh` or `max`. |
| `/context` | Model window, latest usage, context sources and discovered project instructions. This is a report, not the raw prompt. |
| `/usage` | Last-turn and session input, cached and uncached tokens, reuse, output, cost and calls. The prefix counters show local changes, not confirmed cache evictions. |
| `/budget` | Session token budget status. For a USD cap, launch with `chronos-code --budget 5`. |

### Why context and cost can move in different directions

`/context` answers **will the next request fit?** The estimate includes the messages, tool schemas, attachments and room for the answer. It is not a lifetime token counter. `/usage` answers **what has this session used?** It includes repeated model calls and delegated work. A cached prompt still takes context space even if the provider charges less for it. Compacting a conversation can free space, but cannot undo a charge.

The terminal shows a spend notice every **$25** by default. The notice is not a limit, a billing statement or a new model message. `≥` marks a lower bound when pricing or history is incomplete. A failed request can still cost money when the provider reports usage. [Change the interval](./configuration#session-spend-notices) or set a separate spending cap before a long task.

## Copying

| What to copy | How |
|---|---|
| Current response, including live text | `/copy`, `Ctrl+Y` or `Ctrl+Shift+C` |
| Last completed reply | `/copy last` |
| Last fenced code block | `/copy code` or `Ctrl+Shift+X`; `/copy code 1` selects the first block |
| Visible transcript or entire transcript | `/copy visible` or `/copy all` |
| A selection | Hold `Shift` while dragging, then use your terminal's copy shortcut. Mouse wheel capture is on by default; `/mouse` toggles it. |

## Command reference

Use `/help` for the full list. These commands complement the [inspection](#seeing-what-it-did), [session](#sessions) and [model](#models-thinking-and-cost) controls above.

| Command | Purpose |
|---|---|
| `/workspace` · `/status` · `/sandbox` | Check project detection, task and safety state, or OS sandbox support. |
| `/login` · `/logout <provider>` · `/whoami` | Manage credentials. |
| `/agents` · `/agent [name]` | List, check or switch agents. |
| `/plan [on\|off]` · `/ppd <task>` | Control plan mode or request a rolling plan with step-by-step checks. |
| `/skills` · `/<skill-name> <task>` | List or use [skills](./agents-and-skills#skills). |
| `/mcp` · `/mcp connect <name>` | Inspect or connect [external tool servers](./mcp). |
| `/learn` | Review pending suggestions if learning is enabled. |
| `/stream` | Toggle reply streaming. |
| `/quit` | Exit the app. |

## Keyboard shortcuts

| Key | In the message box |
|---|---|
| `Enter` | Send, or steer a running task. |
| `Ctrl+J` | Insert a newline. `Shift+Enter` also works if your terminal distinguishes it from `Enter`. |
| `Alt+Enter` | Insert a newline while idle; queue a follow-up while busy. |
| `↑` / `↓` · `Tab` | Select and accept a completion. With single-line input and no suggestions, arrows recall history. |
| `Ctrl+F` | Find text in the transcript. |
| `Ctrl+R` · `Ctrl+V` | Search message history or paste from the clipboard. |
| `Ctrl+P` | Search commands by name or description. Try **cache**. Press `Enter` to run or `Tab` to stage a command in an empty composer. |
| `Esc` | Close a dialog, return to live output if scrolled back, or interrupt the running turn. Your draft stays in place. |
| `Ctrl+/` · `Ctrl+A` · `Ctrl+M` · `Ctrl+L` | Open the command palette, agent picker, model picker or login wizard. |
| `Ctrl+O` | Toggle tool details. |
| `Page Up` / `Page Down` · `Ctrl+↑` / `Ctrl+↓` | Scroll a page or half a page. |
| `Ctrl+Home` / `Ctrl+End` | Jump to the top or return to live output. |
| `Ctrl+C` | Interrupt an agent turn or quit when idle. |

For the reasoning behind these controls, see [The agent loop](./agent-loop). For everyday review habits, see [Best Practices](./best-practices).
