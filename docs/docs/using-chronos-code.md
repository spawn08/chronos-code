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
| `@reviewer Check the shipping tests for missing cases` | Switch agents and send the request. |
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

### Call a specialist

Start a message with a known agent name to switch to it:

```text
@debugger TestCheckout fails intermittently. Find what state leaks between cases.
```

The specialist **stays active**. Check with `/agent`, list choices with `/agents`, or switch back with `/agent chronos-code`. To get a separate opinion without switching, use a [subagent](./agents-and-skills):

```text
/subagent reviewer Check the working tree for missing boundary tests. Report findings only.
```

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
| What's on disk now? | `/diff` for the Git diff against `HEAD`, including staged, unstaged and untracked changes, even ones you made before the task. |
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

To keep a fact beyond this session, send a single line:

```text
remember project: Shipping thresholds are stored in cents, not dollars.
```

Use `remember user:` for a preference or `remember:` for feedback. `/memory` lists notes and IDs. Use `recall-past: shipping thresholds` to ask about a topic or `forget: <id>` to remove a note.

By default, Chronos Code saves explicit notes as YAML in `.chronos-code/memory/`. Layered memory and summaries from previous sessions are opt-in. See [Memory and sessions](./memory-and-sessions) for what persists and what's opt-in.

## Models, thinking and cost

| Command | What to look for |
|---|---|
| `/model` | Active provider and model, plus available choices. Use `/model <provider> <model>` to switch. |
| `/think` | Current thinking level. Where supported, set `auto`, `off`, `low`, `medium`, `high`, `xhigh` or `max`. |
| `/context` | Model window, latest usage, context sources and discovered project instructions. This is a report, not the raw prompt. |
| `/usage` | Last-turn and session input, cached and uncached tokens, reuse, output, cost and calls. The prefix counters show local changes, not confirmed cache evictions. |
| `/budget` | Session token budget status. For a USD cap, launch with `chronos-code --budget 5`. |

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
