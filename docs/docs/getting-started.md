---
sidebar_position: 2
title: Getting Started
description: Install Chronos Code, investigate a bug without editing files, then review a fix and run its regression test.
---

# Getting Started

An order worth exactly $50 should ship free, but it doesn't. In this walkthrough you'll ask Chronos Code to find out why, review its plan, and check the fix yourself. You'll work in a new Git repository, so nothing in your own project needs to change.

## 1. Install

**macOS or Linux**

```bash
curl -fsSL https://raw.githubusercontent.com/spawn08/chronos-code/main/scripts/install.sh | bash
```

**Windows (PowerShell)**

```powershell
irm https://raw.githubusercontent.com/spawn08/chronos-code/main/scripts/install.ps1 | iex
```

The installer puts `chronos-code` in `~/.local/bin`. Add that directory to your `PATH` if prompted. To change the destination or pin a release, set `INSTALL_DIR` or `VERSION` before running the installer.

Check the installation in your terminal:

```bash
chronos-code version
```

## 2. Connect a model provider

Chronos Code defaults to Anthropic. It can read `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` from your terminal environment. Check which credentials it found:

```bash
chronos-code whoami
```

**No credentials yet?** Start the session in step 3, then type `/login` and press `Enter`. Choose **Use an API key** to enter a key in a masked field. The menu also offers ChatGPT / Codex sign-in and can reuse a detected Claude Code or Codex CLI login. Don't paste a key into a chat message.

To choose OpenAI explicitly, add `--provider openai` to the launch command below. If only one provider has credentials, Chronos Code can select it automatically. See [Choosing models](./configuration#choosing-models) for other providers.

## 3. Start a session

The example needs Git with a commit identity and Node.js 20 or newer. No package install is needed. In your **terminal**, start somewhere the `chronos-shipping` folder doesn't already exist:

```bash
git init chronos-shipping
cd chronos-shipping
node -e "require('node:fs').writeFileSync('shipping.cjs', 'module.exports = cents => cents > 5000;\n')"
git add shipping.cjs
git commit -m "Add shipping rule"
chronos-code --plan-mode
```

The commit gives you a baseline for review. `--plan-mode` lets the agent read and search the project but blocks project edits and shell commands until you approve a plan or turn the mode off.

Paste each prompt **inside Chronos Code** and press `Enter` once. Sign in with `/login` if needed. Send this question first:

```text
Read @shipping.cjs. Which of 4999, 5000 and 5001 cents qualify for
free shipping today? Explain the comparison. Don't propose a fix yet.
```

Only **5001** qualifies. The `>` comparison excludes exactly 5000. Press `Ctrl+O` to expand tool details, or type `/inspect` to see what the agent received and read. Press `Esc` to close the inspector.

## 4. Fix the bug and test it {#4-try-a-few-things}

Stay in the same session. Now ask for a change:

```text
Orders of 5000 cents or more should ship free.
Add shipping.test.cjs using node:test and node:assert/strict.
Check 4999, 5000 and 5001. Run node --test shipping.test.cjs before
and after the smallest fix to shipping.cjs. Don't install packages or commit.
```

1. At **Plan ready for review**, look for a test that fails **before** the fix. Press `n` to request a revision, or `y` to approve and start implementation.
2. At **Permission Required**, check the path or command. Press `y` to allow just that call or `n` to deny it. Approving the plan doesn't approve every tool call.
3. When the turn finishes, open `/inspect`. Look for the first failure at 5000 and a passing run after the fix. Press `Esc`, then open [`/diff`](./using-chronos-code#review-workspace-changes). The panel lists `shipping.cjs` and the added `shipping.test.cjs`. Click `shipping.cjs` to check the `>=` change, or select it with `Alt+↑` / `Alt+↓` and open it with `Alt+→`. Press `Alt+←` to return to the file list or `Esc` to close the panel.

Run the check yourself inside Chronos Code. The `!` runs a command in the workspace without asking the model:

```text
!node --test shipping.test.cjs
```

Check that the tests ran with **zero failures**. If the shell tool is blocked, run `node --test shipping.test.cjs` in your terminal.

Open [`/preview shipping.cjs:1`](./using-chronos-code#open-links-and-files) to review the source at line 1. Scroll over the preview or use `Alt+↑` / `Alt+↓`, then press `Esc` to return to the transcript. For a longer run, try `/bg node --test shipping.test.cjs` and then `/jobs`. Compare `/context` (request space) with `/usage` (session totals). See [Using the terminal](./using-chronos-code#background-jobs) for retrieving output or stopping a job.

Press `Ctrl+C` to interrupt an agent turn. When idle, type `/quit` to exit. Your edits stay on disk.

## 5. (Optional) Add project settings

In your own repository, start with `chronos-code` or `chronos-code --plan-mode`. You don't need to initialize anything. Try this first question:

```text
Where is one business rule defined and tested in this project?
Show me both paths and the narrowest test command. Don't change anything.
```

Put your build and test commands in [AGENTS.md or CLAUDE.md](./agents-and-skills#project-instructions). If you want editable defaults, run this in your terminal:

```bash
chronos-code init
```

It writes settings, agents, skills and a project-specific shell allowlist under `.chronos-code/`. Review the [configuration](./configuration) before sharing selected files with your team.

## Run a single task and exit

For a one-off question, skip the interactive app:

```bash
chronos-code run "Explain how to run this project's tests. Cite the files you used."
```

Headless runs can't ask you for permission. See [Headless and Automation](./headless) before scripting edits.

## Troubleshooting

| Problem | What to check |
|---|---|
| No credential or wrong model | In the app, check `/whoami` and `/model`. Use `/login` or [choose a model](./configuration#choosing-models) your account can access. |
| The agent sees the wrong files | Check `/workspace`. Quit and restart in the project root. |
| You got an explanation but no edits | Check `/plan`. Ask for an implementation plan and approve it when ready. |
| A command is blocked or `security.yaml` fails to load | Check [Permissions and Safety](./security). Approval can't override a policy denial. |
| The conversation is getting expensive | Check `/usage` and `/context`. See [Keep long sessions healthy](./best-practices#keep-long-sessions-healthy). |

## Next steps

- [Using Chronos Code](./using-chronos-code): steer a running task, inspect results and resume work.
- [The agent loop](./agent-loop): follow a request from the first tool call to verification.
- [Memory and sessions](./memory-and-sessions): decide what to keep between tasks.
