---
sidebar_position: 5
title: Configuration
description: Where Chronos Code settings live, and the settings you are most likely to change.
---

# Configuration

Chronos Code works without any configuration. When you want to change something, you edit plain YAML files. This page explains where they live and covers the settings most people change.

## Where settings live

| Location | Use it for | Commit it? |
|---|---|---|
| `~/.chronos-code/config.yaml` | Your personal defaults for every project (preferred model, thinking level) | No, it's yours |
| `<project>/.chronos-code/config.yaml` | Settings for one repository that the whole team should share | Yes |
| `-c path/to/file.yaml` | A one-off overlay for a single run (for example a CI profile) | Up to you |
| Command-line flags and environment variables | Temporary overrides (`--model`, `--budget`, `CHRONOS_CODE_MODEL`) | — |

Later layers win: built-in defaults, then your user file, then the project file, then `-c`, then flags. You only need to write the settings you want to change. Everything else keeps its default.

Run `chronos-code init` in a project to get an editable copy of all default files in `.chronos-code/`. Besides `config.yaml`, that folder can contain:

| File or folder | Purpose | Details |
|---|---|---|
| `agents/*.yaml` | Custom agents and changes to built-in agents | [Agents, Skills and Instructions](./agents-and-skills) |
| `skills/<name>/SKILL.md` | Reusable how-to guides the agent can load | [Skills](./agents-and-skills#skills) |
| `security.yaml` | Which paths and commands are allowed | [Permissions and Safety](./security) |
| `routing.yaml` | Which model handles which kind of request | [Automatic model selection](#automatic-model-selection) |
| `guardrails/default.yaml` | Input/output size limits and the session token cap | [Cost limits](#cost-limits) |
| `pricing.yaml` | Prices for models that aren't in the public catalog | [Prices](#prices) |
| `memory/` | What Chronos Code has been asked to remember | [Using Chronos Code](./using-chronos-code#memory) |

External tool servers are configured separately in `.mcp.json`. See [MCP Servers](./mcp).

:::tip Check your settings
`chronos-code config show` prints the combined result of all layers. `chronos-code config validate` checks that the files load. Misspelled keys are silently ignored, so if a setting has no effect, check its spelling against this page.
:::

## Choosing models

Out of the box, every agent uses Anthropic models: `claude-sonnet-4-6`, with `claude-haiku-4-5` for the researcher and explainer.

**Change the main agent's model.** This is the agent you talk to, so it's usually all you need:

| How | Lasts for |
|---|---|
| `/model` in the app (or `Ctrl+M`) | This session |
| `--provider openai --model gpt-4o` | This run |
| `export CHRONOS_CODE_PROVIDER=openai` and `CHRONOS_CODE_MODEL=gpt-4o` | Your shell |

`chronos-code models` lists the models available to you. `chronos-code models openai` lists them for one provider.

**Make the primary model permanent.** Run `chronos-code init`, then edit the `model:` block in `.chronos-code/agents/chronos-code.yaml`. Custom named agents can also declare a `model:` block:

```yaml
# .chronos-code/agents/chronos-code.yaml
model:
  provider: openai     # anthropic, openai, azure, gemini, mistral, groq, deepseek,
  model: gpt-4o        # openrouter, together, fireworks, perplexity, ollama, ...
```

Put the file in `~/.chronos-code/agents/` instead to apply it to all your projects.

:::note Using a provider other than Anthropic
When you select a primary model, `@agent`, `/agent`, and delegated tasks use that same connection. You don't need to edit every specialist file. A specialist with an explicit model in your YAML keeps its own selection. Run `/agents` to check each role's provider and model.

For Azure OpenAI, use `/login` and select Azure. Enter the **deployment name**, not the base model name. If you skipped it, use `/model azure <deployment>` after login. The saved deployment is restored on restart even if another provider is signed in. Explicit CLI options, `CHRONOS_CODE_PROVIDER` / `CHRONOS_CODE_MODEL`, and a primary YAML model take precedence. `AZURE_OPENAI_DEPLOYMENT` overrides the saved deployment.
:::

`defaults.model` in `config.yaml` only applies to agents that don't set a model of their own, such as custom agents you write without a `model:` block.

### Automatic model selection

By default, Chronos Code picks a model for each request based on how complex it looks. Simple lookups go to a small, fast model and hard debugging or design work goes to a stronger one. It only switches to a provider you have credentials for. The choices are defined in `routing.yaml` under `model_routing`.

Older `routing.yaml` files may still contain a `ppd:` block. Chronos Code ignores that block; the rest of your routing configuration still applies.

If you'd rather always use exactly the model you configured:

- Pin it for the session with `--model`, `CHRONOS_CODE_MODEL`, or `/model`. A pinned model is never switched.
- Or turn automatic selection off completely:

  ```yaml
  router:
    enabled: false
  ```

### Gateways, proxies and self-hosted models

Send all calls for a provider through a gateway:

```yaml
providers:
  anthropic:
    base_url: https://llm-gateway.example.com/anthropic
```

Point an agent at a local or OpenAI-compatible server by editing its `model:` block:

```yaml
# .chronos-code/agents/explainer.yaml
model:
  provider: ollama
  model: qwen2.5-coder:14b
  base_url: http://localhost:11434
```

For **Azure OpenAI**, set `AZURE_OPENAI_API_KEY`, `AZURE_OPENAI_ENDPOINT`, and `AZURE_OPENAI_DEPLOYMENT` (plus `AZURE_OPENAI_API_VERSION` if needed), and use `provider: azure`.

## Credentials

Keep keys out of committed files. In order of preference:

1. **Environment variables**, such as `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `AZURE_OPENAI_API_KEY`, `MISTRAL_API_KEY`, `GROQ_API_KEY`, `DEEPSEEK_API_KEY`, or `OPENROUTER_API_KEY`.
2. **The system keychain**, with `chronos-code login <provider> --api-key <key>`, or `/login` in the app. `/login` can also reuse an existing Claude Code or Codex login.
3. **A reference in YAML**, when a config file must name the key: `api_key: "${MY_KEY_VARIABLE}"`.

`chronos-code whoami` shows which credential is being used. `chronos-code logout <provider>` removes a stored one.

## Workflow decisions

`router.agent_led` defaults to `true`. The active agent decides when to plan and when to spawn a dynamic worker. Named agents in user and project configuration are still available. Set it to `false` to restore advisory routing hints and follow-up prompts triggered by final-answer wording. This is independent of `/plan on`, approvals and automatic reasoning effort.

## Thinking

Let supported models (Claude, OpenAI reasoning models) think before answering. This helps on hard problems, but uses more tokens:

```yaml
defaults:
  reasoning:
    native: true
    effort: medium       # low | medium | high
    summary: true        # show a short summary of the model's thinking in the app
```

You can also change it any time with `/think low|medium|high|off`.

### Automatic reasoning effort

Use `/think auto` in the terminal or `chronos-code run --thinking auto "Explain this package"` to choose effort once per request. Short questions normally get low effort. Larger changes and design tasks can use more. This is a local estimate, not a separate model call. The mapping is configurable:

```yaml
router:
  adaptive_effort:
    low: low
    medium: medium
    high: high
```

The setting is optional. For predictable behavior use `/think medium` or another supported fixed level. A fixed setting takes precedence. Automatic selection does not guarantee shorter responses or lower cost.

## Prompt caching

Azure v1 requests carry a stable opaque conversation key when prompt caching is enabled. A provider can still miss the cache. If it explicitly rejects the key, the adapter retries without the hint and remembers that response for that API surface. The legacy deployment API is unchanged.

Keep related work in one session and check `/usage`. Compare **uncached input and output for a completed task**, not just the cache-hit percentage. Changing standing instructions, tools or model can change the reusable prefix. Compaction trades a model call and a new prefix for less history to process on future turns. It keeps complete exchanges together and retains the user request with them when the preservation budget permits.

## Long conversations

The default context ceiling is 400,000 tokens. Models with smaller known windows keep their lower limits. Chronos Code compacts history early and reserves room for output and tool schemas:

```yaml
defaults:
  context:
    max_tokens: 400000
    summarize_threshold: 0.45
    preserve_recent_turns: 6
```

Run `/compact` to summarize on demand.

## Long-running tasks

Large tasks keep going for as long as they make progress. Chronos Code checks in at regular intervals, and pauses to ask you how to continue only when a stretch of work produced nothing new:

```yaml
long_running:
  mode: renew                  # "bounded" makes the limits below hard stops instead
  window:
    tool_calls: 100
    seconds: 900
  no_progress_windows: 2       # pause after this many unproductive stretches in a row
```

## Tool selection

```yaml
tools:
  deferred_schemas: true   # send specialized argument schemas only on demand
  shell_first: true        # smaller initial list when permission prompts were explicitly skipped
```

`tools.shell_first` does **not** authorize commands or switch off approval prompts. It only changes the initial tools shown to the primary agent when permissions have already been skipped. Set it to `false` to keep the regular list in those runs, for example if you have customized `tools.core_tools`. Use [plan mode](./using-chronos-code#plan-mode) for read-only investigation. See [How the agent works](./agent-loop#why-some-tools-appear-later) to understand dispatch calls.

## Checking its own work

Chronos Code tracks what it should verify (for example, that changed code still builds and passes tests):

```yaml
verification:
  mode: report     # report: list anything unverified in the summary (default)
                   # enforce: don't report success until the checks have passed
```

## Cost limits

- **Per session, in dollars:** start with `--budget 5`. Calls stop before the budget would be exceeded, including when a model's price is unknown.
- **Per session, in tokens:** set `cost.max_tokens_per_session` in `guardrails/default.yaml` (default 500,000; you're warned at 80%).
- **Per task, in dollars:** `repair.max_cost_microdollars: 2000000` caps a single task at $2. This only works when every model involved has a known price.

Check spending any time with `/usage` and `/budget`.

### Session spend notices

```yaml
session:
  cost_notice_usd: 5  # Show a notice every $5 of recorded session spend.
```

The default interval is **25 USD**. Use `0` to disable notices. The terminal checks settled session spend, including child calls, rather than pending reservations. If one update crosses several intervals, you see the latest total once. Resuming doesn't replay old thresholds. Notices do not add model prompts or enforce a cap. Use `chronos-code --budget 5` to set a session limit.

### Prices

Model prices come from the public [models.dev](https://models.dev) catalog, which is refreshed automatically in the background. For private deployments or negotiated rates, add a `pricing.yaml` (USD per million tokens) to `~/.chronos-code/` or `.chronos-code/`:

```yaml
models:
  my-deployment: { input: 3, output: 15, cache_read: 0.3 }
```

Set `models_catalog.auto_refresh: false` (or `CHRONOS_CODE_DISABLE_MODELS_FETCH=1`) to stop automatic catalog downloads. `chronos-code models refresh` updates the catalog on demand.

## Sessions and memory

Per-call usage is file-backed by default for a plain local SQLite path. No configuration is needed. Cost and token records go into `<sessions-db>.usage-v1` beside the database; transcripts, checkpoints, and historical database usage stay in SQLite. Resume and session export read both ledgers.

The default `session.usage_backend: auto` uses the database for custom SQLite URI, in-memory, or PostgreSQL storage. Set it to `database` to write new usage to the database without hiding file history, or to `files` to require a file ledger and reject unsupported storage configurations.

Back up the sidecar together with the database while the harness is stopped. Close all processes using a session before deleting it; database and file deletion are not a single transaction. Other SQLite writes can still encounter contention.

```yaml
session:
  recall_prior_summaries: false
  auto_resume: false        # true: reopen your last conversation on start

memory:
  enabled: true             # false: don't save or recall memories
  agent_managed: true       # curate short user and project notes
  layered_enabled: false    # opt in to explicit layer tools
  auto_extract: false       # legacy chat commands when agent_managed is false
```

Sessions are stored per project under `~/.chronos-code/projects/`. Manage them with `chronos-code session list | delete <id> | export <id> <file>`.

See [Memory and sessions](./memory-and-sessions) for where notes and conversations live, what reaches the model and how to remove them.

## Web search

Off by default. [Choose a web search provider](./web-search) with `web_search.provider`: Brave, OpenAI, Azure OpenAI, or Anthropic. For native search, `web_search.model` can override the matching model or deployment.

## Hooks

Run your own commands automatically, for example a formatter after every edit or a check before any shell command:

```yaml
hooks:
  post_tool_call:
    - name: format
      command: "make fmt"
      timeout_ms: 30000
  pre_tool_call:
    - name: audit
      command: "echo {{tool_name}} >> .chronos-code/audit.log"
      timeout_ms: 2000
  user_prompt_submit:
    - name: branch-context
      command: "git branch --show-current"
      timeout_ms: 2000
```

| Hook | Runs | If it fails |
|---|---|---|
| `pre_tool_call` | Before each tool call | The tool call is blocked |
| `post_tool_call` | After each tool call | Recorded, the task continues |
| `user_prompt_submit` | When you send a message; its output is added to your message | The turn stops |

Available placeholders: `{{tool_name}}`, `{{tool_args}}`, `{{tool_output}}`, `{{session_id}}`, `{{agent_id}}`, and `{{user_message}}`. Values are quoted safely for you.

Hooks in a **project** file run only after you trust them, so a cloned repository can't run commands on your machine without your consent. On first start, Chronos Code stops and prints a digest. Add it to your personal `~/.chronos-code/security.yaml`:

```yaml
hooks:
  trusted_digests: ["<digest printed at startup>"]
```

## Learning from your sessions

Chronos Code can suggest improvements (a new skill, a refined agent, a project pattern) based on your past sessions. Suggestions are never applied automatically. Review them with `/learn` or `chronos-code learn list | show | accept | reject`.

```yaml
learning:
  enabled: false     # true: opt in to trace-based learning
```

## Housekeeping

Old sessions, logs and temporary files are cleaned up according to retention rules (by default, sessions older than 90 days). Run `chronos-code cleanup status` to see what's stored, and `chronos-code cleanup run --dry-run` to preview a cleanup.

## Environment variables

| Variable | Purpose |
|---|---|
| `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, … | Provider credentials |
| `CHRONOS_CODE_PROVIDER`, `CHRONOS_CODE_MODEL` | Override the main agent's model |
| `CHRONOS_CODE_DISABLE_MODELS_FETCH` | Stop automatic model catalog downloads |
| `BRAVE_SEARCH_API_KEY` | Optional Brave Search API key |
| `CHRONOS_CODE_DATA_HOME` | Store sessions and runtime data somewhere other than `~/.chronos-code` |

## Global flags

| Flag | Purpose |
|---|---|
| `-c`, `--config <file>` | Add a config file on top of the others |
| `--provider <name>`, `--model <id>` | Choose the main agent's model |
| `--plan-mode` | Start in plan mode |
| `--budget <usd>` | Spending cap for the session |
| `--resume <session-id>` | Continue a previous session |
| `--yolo` | Allow file edits and allowlisted commands without asking |
| `--dangerously-skip-permissions` | Allow everything that would ask (sandboxes and CI only) |
| `--no-stream` | Show replies when complete instead of streaming |
| `--json` | Headless: print one JSON result |
| `--debug` | Verbose logging |

## A complete example

```yaml
# .chronos-code/config.yaml, shared with the team
defaults:
  reasoning:
    native: true
    effort: medium

verification:
  mode: enforce

hooks:
  post_tool_call:
    - name: format
      command: "make fmt"
      timeout_ms: 30000
```

```yaml
# ~/.chronos-code/config.yaml, personal
session:
  auto_resume: true
```
