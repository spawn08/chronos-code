# Harness reliability, memory, and hooks

## Runtime data and project identity

Runtime layout (`CHRONOS_CODE_DATA_HOME` overrides `~/.chronos-code`):

```text
~/.chronos-code/
  memory.db                         # managed notes and optional layered memories
  projects/<basename>-<128-bit-id>/
    project.json                    # canonical root and identifier
    sessions.db
    index/                          # code index segments (indexer)
    telemetry.db                    # opt-in learning
    artifacts/                      # oversized TUI input and receipts
    checkpoints/                    # file-write undo artifacts
```

Identity derives from the canonical checkout/worktree path, including `.git`
files used by worktrees. Subdirectory and symlink launches resolve consistently.
Different worktrees/clones have different IDs. Moving a checkout changes its ID;
automatic relinking is not implemented. An explicit storage path overrides the
default; a relative override resolves from the project root.

The first opening of each enabled store imports missing default databases from project
`.chronos-code/sessions.db` and telemetry `memory.db`. SQLite
`VACUUM INTO` snapshots include committed WAL changes, undergo integrity checks,
and publish without overwriting an existing destination. Originals are retained.
Existing old/new databases are not merged. CLI analytics can read legacy telemetry
before runtime migration. Avoid using old and new binaries as simultaneous writers
to the separate old and new databases: migration is a snapshot, not replication.

Project config, routing/security YAML, skills, agents, and legacy YAML
memories remain project files. Credentials retain the existing keychain storage.
Plans with an explicit `--db` keep that path.

## Memory architecture

### Managed notes

The bundled YAML enables `memory.enabled` and `memory.agent_managed`. The agent
curates short Markdown documents, not a task log. The first request gets guidance
and the latest user and project notes as JSON data in a turn-scoped pin, even on
an unrelated query. The host limits the pin by `context_budget_tokens` (conservative
byte cap) and `max_records`, omitting whole notes rather than clipping JSON.
User preference notes span projects for the configured user or local uid; project
facts follow checkout identity. Both are scoped to the storage tenant.

- `memory_read` takes `{"scope":"project"}` or `{"scope":"user"}`. An optional
  positive `revision` selects a retained version. A never-written note is empty at revision 0.
- `memory_write` takes e.g. `{"scope":"project","revision":0,"markdown":"- Prices are stored in cents."}`.
  Provide the full replacement (40 lines, 1,536 UTF-8 bytes maximum). The host
  binds the session and checks permissions and mutation effects. A stale write
  fails: reread and merge. An empty string clears the current note. SQLite retains
  three prior versions, excluded from automatic context and layer searches.

Never enter secrets; automated checks cannot identify all sensitive data. Managed
mode suppresses episode recording, text-command extraction and keyword pins even
if legacy options are set. Legacy YAML notes remain accessible without migration.
Set `agent_managed: false` and `auto_extract: true` for legacy chat commands.
See the [user guide](docs/memory-and-sessions.md) for independent opt-ins.

### Optional layered memory

Memory **kind** describes its meaning; **scope** describes who can retrieve it.

| Kind | Content and lifecycle |
|---|---|
| Episodic | Bounded task requests/outcomes, including failures and interruptions. Legacy execution records episodes; recalled entries are past-event data. |
| Procedural | Explicit reusable steps with source/revision. Steps are required; procedures are recorded via `memory_remember`. |
| Semantic | Optional durable facts. Disabled by default; deterministic FTS retrieval does not require embeddings or a vector service. |
| Organizational | Explicitly published shared standards, bound to a configured organization ID. Private episodes are never automatically promoted. |
| Working context | Request-local task, tool-call/result sequence, selected excerpts and active plan. It is bounded separately from durable memory. |

Scopes are exact: `project`, `user`, `organization`, or explicit `tenant`.
Every partition also includes the storage tenant. User and organization partitions
span projects in the same shared user-data installation; no remote synchronization
service is implied. The host supplies identities; tool arguments cannot replace them.

```yaml
memory:
  enabled: true
  agent_managed: false
  layered_enabled: true
  semantic_enabled: false
  organization_id: ""             # set explicitly to use organization scope
  context_budget_tokens: 4000      # conservative byte allowance <= token allowance
  max_records: 5                  # retrieval count, not a disk-retention limit
```

This example enables the optional layer alongside project-local YAML notes. `layered_enabled: false` disables
the new layer without deleting its database. Organization scope requires a
nonempty ID; each organization write also requires `publish: true`.

Agent tool example:

```json
{
  "scope": "project",
  "kind": "procedural",
  "content": "Verify a change to the Go harness",
  "steps": ["Run the focused package tests", "Run make test before delivery"],
  "source": "project testing instructions",
  "revision": "document revision or commit"
}
```

Send this to `memory_remember`. `memory_recall` accepts `scope`, optional `kind`,
`query`, `limit`, and `max_bytes`. `memory_forget` takes `scope` and `id` and
invalidates the entry. Corrections are new immutable records with their own
provenance. Expired/invalidated entries are excluded from recall. Entry content
plus procedural steps is capped at 8 KiB. Recall returns whole records within
the host's count and serialized-byte budget, including provenance.

Local administration makes no model calls:

```bash
chronos-code memory layers list --scope project
chronos-code memory layers search "testing" --scope user --kind procedural
chronos-code memory layers forget <id> --scope project
chronos-code memory layers --help
```

Original `memory list/search/forget` administer legacy YAML notes. There is no
automatic organization publication, embedding generation, or retention pruning.

## Input, context, and recovery

- TUI attachments have a visible selection receipt and a conservative aggregate
  prepared-input cap (at most 8 KiB, lower for smaller context windows).
- At most eight file excerpts are selected, each at most 1 KiB. Original files
  remain retrievable through ranged `file_read`.
- Oversized pasted requests are stored losslessly as artifacts. The model is
  instructed to retrieve the complete request before acting. Artifact retention
  is currently manual.
- Ranged reads run before result compression. An outline no longer marks an
  entire file as delivered. Range/binary/scan-limit errors are explicit.
- Model budgets use the current model, configured ceiling, actual schemas, and
  output allowance. Large tool payloads shrink before complete older turns are
  dropped; the latest task and call/result relationships are preserved.
- SQLite session summaries contain a replay boundary and preserved tail, so
  restart does not resurrect summarized turns. Full historical events remain.
- Transient recovery is bounded to the failed SDK model request. The TUI and
  orchestrator do not automatically resubmit the whole task after tool actions.
  A partially emitted stream is not replayed. `/compact` remains an explicit
  action; terminal failures never claim recovery is already underway.

Index/graph tools and their navigation guidance are installed together at runtime,
including for agents with custom or previously exported prompts. The guidance is
pinned system context; existing prompts and pins are preserved. Normal blocking
and streaming turns can also prefetch task-ranked repository context (the bundled
`workspace.indexer.prefetch_tokens: 0` disables it). Prefetch failures are
reported as `source_error` in the context composition report, rather than as an
empty relevance selection. This guidance does not force a model to call a tool;
when indexed coverage is unavailable or irrelevant, direct source reads remain
supported.

`codebase_context` performs a composite graph retrieval in one call:

```json
{
  "query": "context guard",
  "include": ["definitions", "callers", "tests", "excerpts"],
  "max_tokens": 4096
}
```

It also accepts explicit `symbols` and `ranges`. Results include revisions,
source locations, freshness and omission information. The complete JSON result
has a token budget. This is bounded read-only composition, not an embedded
general-purpose scripting language.

## TUI inspection and undo

- `/session list`: searchable, asynchronously loaded session picker; Enter
  resumes; Tab inspects metadata; Esc cancels. Sessions page 100 at a time,
  up to the latest 1,000 current-agent sessions.
- `/inspect`, `/inspect context`, `/inspect changes`: scrollable snapshots of
  current/latest-turn tool, context and captured edit information. Up/Down and
  PageUp/PageDown scroll; Left/Right select fields; Ctrl+Shift+C copies; Esc closes.
- `/inspect changes` shows captured edit details, not a complete working-tree diff.
- `/rewind` (`/undo`) restores the last confirmed `file_write` checkpoint only
  when the current file hash and permissions still match. Intervening user edits
  cause a conflict and preserve the checkpoint. Same-session restart can recover
  confirmed checkpoints; unconfirmed crash records are not auto-applied.
- Checkpoints stream to disk with a 64 MiB snapshot limit and bounded metadata.
  Shell/MCP mutations are not automatically checkpointed.
- Mouse-wheel capture remains enabled by default. Shift-drag or `/copy` copies.

Inspection is bounded (1 MiB/value, 4 MiB captured tool details per turn).
Rendering retains bounded raw blocks for resize reflow and only materializes
the visible transcript tail. Historical session transcript paging is not yet
available through the inspector.

## User hooks

Chronos Code supports three YAML hook points:

```yaml
hooks:
  user_prompt_submit:
    - name: prompt-check
      command: './scripts/prompt-check.sh {{user_message}}'
      timeout_ms: 2000
  pre_tool_call:
    - name: tool-check
      command: './scripts/tool-check.sh {{tool_name}} {{tool_args}}'
      timeout_ms: 5000
  post_tool_call:
    - name: tool-audit
      command: './scripts/tool-audit.sh {{tool_name}} {{tool_output}}'
      timeout_ms: 2000
```

Supply the referenced scripts yourself. Hooks run from the canonical workspace
root using `/bin/sh -c` on Unix. On Windows write native commands for `pwsh`,
Windows PowerShell or `cmd` (in preference order). PowerShell substitutions
are decoded as data. The `cmd` fallback rejects placeholders it cannot safely
represent, including JSON with embedded quotes. Supported placeholders are `tool_name`,
`tool_args`, `tool_output`, `session_id`, `agent_id`, and `user_message`.
Tool arguments/output are JSON; substitutions are passed as literal arguments. Use only placeholders relevant to the selected hook point. This is an
argument-template interface, not a JSON-stdin protocol.

Names must be unique within each hook point, and timeouts must be 1–300,000 ms.
Failed prompt/pre-tool hooks block the operation. Post-tool failures are recorded
as activity and do not replace the tool's own result. Hook stdout/stderr are bounded.
Internal SDK hooks additionally support model/tool lifecycle, budgets, telemetry,
guardrails and context management; these are not additional YAML hook points.

Startup, late MCP tools, and final logical file/graph implementations receive the
same result-processing pipeline. Shared MCP connections preserve per-registry
policy and approval. Delegates use fresh request-local history, inherited runtime
services, bounded inputs/results, and shared finite capacity; nested requests fail
fast if waiting would deadlock an ancestor.

## Build and measurement

The standard and core builds are pure Go and include the same parsers.
`make build-core` writes a separate `chronos-code-core` binary without the
eval commands or LSP tools. `make size-check`
and `make size-check-core` enforce 56 MiB. CI reads the Go toolchain version
from `go.mod`.

The offline eval now validates actual requested source or reconstructible
compressed evidence. It does not award correctness credit for a misleading
`unchanged` marker. Its reported token savings cover immediate fixture tool
responses, not complete live model trajectories.
