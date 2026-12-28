<div align="center">
  <img src="docs/assets/logo.svg" width="112" height="112" alt="Chronos Code logo">
</div>

<h1 align="center">Chronos Code</h1>

<p align="center"><strong>A terminal coding agent you can configure in YAML.</strong></p>
<p align="center">Navigate a codebase, delegate focused work, and review the patch without leaving the terminal.</p>

<p align="center">
  <a href="https://github.com/spawn08/chronos-code/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/spawn08/chronos-code/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/spawn08/chronos-code/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/spawn08/chronos-code"></a>
  <a href="go.mod"><img alt="Go version" src="https://img.shields.io/github/go-mod/go-version/spawn08/chronos-code"></a>
</p>

<p align="center">
  <a href="#install">Install</a> · <a href="#quick-start">Quick start</a> · <a href="#review-changes-in-the-terminal">Review changes</a> · <a href="https://spawn08.github.io/chronos-code/">Documentation</a>
</p>

---

Chronos Code is built on the [Chronos](https://github.com/spawn08/chronos) framework. Use it as an interactive terminal app, a one-shot CLI, or an HTTP service. All three share the same runtime and policy controls.

| Feature | What you can do |
| --- | --- |
| **Code navigation** | Use a multi-language code graph to find symbols, callers, and relationships across repositories. |
| **Workspace review** | Open a file or inspect Git changes in a resizable panel beside the conversation. |
| **Agents and skills** | Start with embedded defaults, then configure agents, skills, routing, and guardrails in YAML. |
| **Sessions and jobs** | Resume or search earlier conversations, inspect background jobs, and steer a running task. |
| **Durable notes** | Keep editable `MEMORY.md` notes per user and project, with backups. See [memory and sessions](docs/docs/memory-and-sessions.md). |
| **Permissions and costs** | Review tool approvals, set a spending cap, and inspect usage. Project config cannot override the embedded security floor. |

## Install

Download a [release](https://github.com/spawn08/chronos-code/releases/latest) for Linux, macOS, or Windows (amd64 and arm64), or use the installer for your platform.

**macOS / Linux**

```bash
curl -fsSL https://raw.githubusercontent.com/spawn08/chronos-code/main/scripts/install.sh | bash
```

**Windows PowerShell**

```powershell
irm https://raw.githubusercontent.com/spawn08/chronos-code/main/scripts/install.ps1 | iex
```

The installers select the matching archive, verify it against the release's `SHA256SUMS`, and install into `~/.local/bin` by default. Add that directory to `PATH` if needed, then run `chronos-code version`.

## Quick start

From your project directory:

```bash
chronos-code login
chronos-code
```

Try **“Find an edge case in the config loader and add a regression test.”** When the task finishes, type `show diff` to review the changes. Use `/help` for commands or `/session` for the full session ID and resume command.

For automation, use `chronos-code run --json "summarize this repository"` or `chronos-code serve`. See the [headless integration guide](docs/docs/headless-integration.md).

## Review changes in the terminal

| To… | Do this |
| --- | --- |
| Review the working tree | Type `show diff` or `/diff`, then select a changed file. The panel compares against `HEAD` and includes non-ignored untracked files. |
| Open a file or terminal log | Click a workspace path or a Chronos log link from the current session. Use `/preview path/to/file:42` to open a file at a specific line. |
| Give the panel more room | Click **Expand** or press `Alt+Z`. **Shrink** restores the split when space permits; the composer stays accessible. |
| Go back or close | Click **← Files** or press `Alt+←` inside a patch. Click **×** or press `Esc` to close. |

## Configure your workspace

Run `chronos-code init` to export editable YAML to `.chronos-code/`. Use `chronos-code config show` to see the effective configuration and where its values came from. See [configuration](docs/docs/configuration.md), [agents and skills](docs/docs/agents-and-skills.md), and [permissions and security](docs/docs/security.md).

## Build and contribute

From the same parent directory, clone both repositories. Local builds use the sibling Chronos checkout; use the revision pinned in `release/chronos.version` to match release CI.

```bash
git clone https://github.com/spawn08/chronos.git
git clone https://github.com/spawn08/chronos-code.git
cd chronos-code
git -C ../chronos checkout "$(cat release/chronos.version)"
make build
make test
```

The standard build includes packaged syntax parsers and LSP tools. `make build-core` omits LSP; `make build-slim` also omits the packaged syntax parsers. For the optional PostgreSQL storage backend, use `make build POSTGRES=1`. See [release inputs](release/README.md) for build provenance and [CI](.github/workflows/ci.yml) for the project checks.

## Documentation

- [Terminal workflow](docs/docs/using-chronos-code.md) · [Sessions and memory](docs/docs/memory-and-sessions.md)
- [How an agent turn works](docs/docs/agent-loop.md) · [MCP integration](docs/docs/mcp.md)
- [Deployment](docs/docs/deployment.md) · [Releases](https://github.com/spawn08/chronos-code/releases)

Released under the same license as [Chronos](https://github.com/spawn08/chronos).
