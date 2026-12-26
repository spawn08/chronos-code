---
sidebar_position: 10
title: Best Practices
description: Give Chronos Code a focused task, check the evidence for a fix, and keep long sessions useful.
---

# Best Practices

Before asking for a fix, decide what would convince you it works. For the [shipping example](./getting-started), a passing test for 5001 cents tells you very little. The old code already passed it. The useful test is the one at **exactly 5000**.

## Set up your project once

Give the agent the same shortcuts you'd give a new teammate. Put a few lines in a root `AGENTS.md` or `CLAUDE.md`. Here's an example for a Node project:

```md
- Run one suite with `node --test shipping.test.cjs`.
- Run all tests with `node --test`.
- Prices are integer cents. Convert to display currency only in the UI.
- Edit the API schema, not the generated client in src/generated/.
```

Use commands you've run successfully. Check `/context` to see which [project instructions](./agents-and-skills#project-instructions) Chronos Code discovered. Commit shared instructions and selected configuration files, not personal notes or credentials.

## Ask well

Start with what you observed. Include one example, the expected result and a boundary the fix must respect. If the cause is unclear, send the first request in [plan mode](./using-chronos-code#plan-mode):

```text
A customer with a 5000-cent subtotal and a 500-cent discount still gets free
shipping. Trace where the threshold is checked. Is it applied before or after
discounts? Cite the code and any tests. Don't edit anything.
```

Once you've checked the intended rule with your team, give the agent one outcome to implement:

```text
Use the subtotal after discounts for free shipping. Add a test where a
discount takes the total below 5000 and one where it lands exactly on 5000.
Keep the public API unchanged. Run the checkout tests and list any checks you
couldn't run.
```

If you know the relevant file, mention it with `@path/to/file`. For a failure, paste the command and first relevant error rather than a whole CI log. Remove secrets first.

## Use plan mode for anything risky

Start from a clean working tree or a separate branch with your existing changes committed. Run `/plan on` **before** requesting a migration, refactor or cross-package change. Read the plan for three things:

1. **Scope:** Which callers, files and data will change?
2. **Compatibility:** What must keep working during the rollout?
3. **Proof:** Which check fails today and should pass afterward?

Press `n` if a step is too broad, then give a specific correction. For example: `Split the schema change from the backfill. Plan only the schema change and its rollback.` Press `y` when you're ready for implementation to start.

## Stay in control without micromanaging

- **During work:** Type a correction and press `Enter` so the agent can pick it up after the current step. If you need the agent to stop now, use `Ctrl+C`. It doesn't undo changes or cancel queued follow-ups.
- **At a prompt:** Check the command and directory. Prefer `y` for one call. `a` approves a whole tool for the session, not just one command. Deny an unexpected install and ask whether an existing dependency will do.
- **Before another turn:** Open `/inspect` and find the test command and result. Did the intended tests run? A missing dependency, skipped suite or zero matching tests doesn't prove the fix.
- **Before committing:** Open `/diff`. Compare it with `/inspect changes` if a file looks unexpected. The diff includes earlier work and changes made by shell commands. `/rewind` only undoes the last supported checkpointed write.

If the agent reports success without a test result, ask for the missing evidence:

```text
Don't edit more files. Run the focused test and report the exact command,
test count and failures. If it's blocked, show the error and stop.
```

## Pick the right helper

Stay with the main agent for a fix from investigation through testing. Use a specialist when you want a narrower answer:

| Goal | Example |
|---|---|
| Understand a flow | `@explainer Walk me from checkout to the shipping quote.` |
| Find callers | `@researcher List every caller of calculateShipping and its input units.` |
| Diagnose a failure | `@debugger Why does TestCheckout fail only in the full suite?` |
| Compare designs | `@architect Compare passing the subtotal with passing the whole cart.` |
| Break up a migration | `@planner Split this into independently testable changes.` |
| Review a patch | `@reviewer Check this diff for rounding errors and missing boundary cases.` |

An `@agent` request switches the active agent. Return with `/agent chronos-code`. For a one-off review without switching, try `/subagent reviewer Review the working tree for regressions`.

## Keep long sessions healthy

| Situation | What to do |
|---|---|
| The agent missed a detail | Check `/inspect context` and the attachment receipt. Name the function or lines to read instead of pasting the file again. |
| Same goal, long history | Run `/compact` between turns. Restate any exact constraint that must survive summarization. |
| New goal | Use `/clear` for a fresh conversation. Check `/diff` first: a new session keeps the same files. |
| Returning to unfinished work | Use `/session list` or `/resume`. Ask the agent to check the current tree before continuing. |
| A fact will matter next month | Save a one-line `remember project:` note. Use `/memory` to review it. Put team-wide rules in project instructions. |
| Cost is growing | Compare last-turn and session totals in `/usage`. Check `/budget` for tokens. Set a dollar cap at launch, for example `chronos-code --budget 5`. |

A useful handoff before stopping is short enough to paste into a new session:

```text
Summarize the agreed behavior, changed files, last test command and result,
and the next unresolved question. Don't make further changes.
```

Use `/copy last` to copy the completed reply. See [Memory and sessions](./memory-and-sessions) for the difference between saved history and what the model sees.

## Grow your setup gradually

- Repeating the same instructions? Turn the procedure into a [skill](./agents-and-skills#skills).
- Need a command to run consistently? Use a [hook](./configuration#hooks) for formatting or checks.
- Need a hard restriction? Narrow the [project safety policy](./security#project-safety-policy-securityyaml) instead of relying on a prompt.
- Opted into learning? Use `/learn` to review pending suggestions before accepting them.

## Automation checklist

`chronos-code run --plan-mode` **approves plans automatically**. If a human must sign off, use the interactive app or a separate review step in CI.

- [ ] Use a fresh checkout, a job timeout and a `--budget` cap.
- [ ] Start with default permissions. Use `--yolo` only for trusted work and `--dangerously-skip-permissions` only in an isolated, disposable environment.
- [ ] Supply API keys from the CI secret store. Keep production credentials out of the job.
- [ ] Set `mcp.discovery_enabled: false` if the job doesn't need external tools.
- [ ] Request `--json`, check the exit code and run required tests independently before merging.

See [Headless and Automation](./headless) for examples and [The agent loop](./agent-loop) for how Chronos Code checks its work.
