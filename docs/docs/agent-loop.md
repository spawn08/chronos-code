---
title: How the agent works
description: Follow one turn from your prompt through context selection, tool calls, approvals, edits and verification.
---

# How the agent works

You ask for a change. The model proposes the next action. Chronos Code checks whether that action is allowed, runs it, and sends the result back to the model. This can happen many times in one **turn**. Open `/inspect` to see the calls and their results.

The first model request includes the working directory, OS and architecture, shell syntax, date and enclosing Git checkout when present. The agent can choose commands without first running a platform probe. Mandatory Linux sandboxes report their own shell and `/workspace` instead of the host interpreter.

By default the active agent chooses how to investigate, plan and delegate. Mentioning several files alone doesn't ask it to call a planner. Explicit planning requests, tool permissions, unfinished plan checks and verification still apply.

## Follow a fix

Here's a worked example from [Getting Started](./getting-started). The exact calls depend on your model, files and settings. Try the commands in the last column in the **interactive app**.

> Free shipping should start at $50. Find the bug, fix it and test the boundary.

| Stage | What to look for | Where to check |
|---|---|---|
| Gather context | Did it see `shipping.cjs`? Was an attachment cut short? | `/inspect context` |
| Read the rule | The current comparison is `cents > 5000`. An order for exactly $50 fails. | `/inspect` |
| Plan | Three cases: 4999, 5000, 5001. In interactive plan mode, ask for revisions before approving. | `/plan` |
| Reproduce | The new test fails **at 5000**, not because a dependency is missing. | `Ctrl+O` |
| Change | The rule changes from `>` to `>=`. Check the test and any unrelated changes too. | `/diff` |
| Verify | The same command now runs all three cases and exits successfully. | `/inspect operational` and `/inspect` |

If the tests **already passed** before the fix, pause and ask what the test actually exercised. A green result doesn't establish that the agent reproduced your bug.

## What the model sees

Chronos Code combines the current request with instructions, available tools and selected context. A conversation is not a copy of your repository. A relevant file can still be missing.

- **Standing instructions** describe the agent's role and how to work. [Project instructions](./agents-and-skills#project-instructions) add your build commands and conventions. Put the exception for today's task in the message, not in a permanent rule.
- **Project evidence** can come from `@` attachments, code graph lookups, file searches and reads. A symbol match helps locate a definition; it doesn't prove how a caller behaves. Ask for the source path or a test.
- **History** may be shortened or summarized. [Saved notes](./memory-and-sessions) are selected for relevance. A specialist working on a delegated task gets a scoped handoff, not a copy of the parent conversation.
- **Skills** are short descriptions until selected. If a procedure must run, [invoke the skill directly](./agents-and-skills#skills) rather than assuming the model loaded it.

Use `/context` to check the budget and `/inspect context` to look for omissions. If the agent misunderstood a requirement, give it the missing fact or a specific file instead of pasting a whole directory.

## Why some tools appear later

In a normal interactive session, the primary agent starts with eight tools: `file_read`, `file_edit`, `file_write`, `shell`, `skill`, `codebase_search`, `discover_tools` and `call_tool`. Planning, history, background jobs and more specialized capabilities are available through a short catalog. The model can use `discover_tools` to find a specialized tool, then `call_tool` to run it. For example, you might see `web_search` or `list_artifacts` inside a dispatch call.

When you explicitly skip permission prompts in an isolated environment, the primary agent normally starts with just `shell`, `discover_tools` and `call_tool`. This avoids sending file and graph schemas on every round. In plan mode it returns to the regular tool list; write restrictions still apply. You can [disable shell-first selection](./configuration#tool-selection).

Discovery doesn't grant permission. A [policy denial](./security) still applies. If a slow call returns an ID, the agent can collect its result later. A shortened preview is not the complete output: ask for the relevant lines of the saved artifact before rerunning an expensive command.

## What you control

| Situation | Next action |
|---|---|
| You want to investigate before editing | Start `chronos-code --plan-mode`. This is an interactive review step; [headless plan mode](./headless) works differently. |
| An approval appears | Check the path, command or outbound query. Deny it if the scope is wrong. Approving a plan and approving a tool are separate. |
| The approach is wrong | Type a correction while it works. For example: “Use the existing test runner, don't install another one.” |
| A turn is stuck | Inspect current activity, then press `Ctrl+C` to interrupt. Check `/diff` and `/status` before retrying. Cancellation doesn't undo writes. |
| A test wasn't run | Ask for the exact command, exit status and remaining gap. Run it yourself with `!node --test shipping.test.cjs` once shell commands are allowed. |
| A small task is expensive | Check `/usage`. Every model round has a cost. Narrow the task, supply a test target or [set a budget](./configuration#cost-limits). |

By default, verification **reports** gaps. A missing inferred test receipt can be disclosed without another model round. A failed check, stale evidence or an explicit check is different: the agent can still attempt a repair. It does not guarantee that an implementation is complete. Compare the result with your acceptance criteria and [review the working tree](./using-chronos-code#seeing-what-it-did) before committing.
