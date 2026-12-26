---
title: Web search
description: Give the agent access to Brave Search with an API key. Review outbound queries and check source URLs.
---

# Web search

Use web search for public release notes, API changes and documentation outside your repository. To find code **inside** your project, ask for a code search instead. No web key is needed for project search.

## Connect Brave Search

Web search is off by default. To enable it, set `BRAVE_SEARCH_API_KEY` in the
environment before starting Chronos Code and add this to
`~/.chronos-code/config.yaml` or `.chronos-code/config.yaml`:

```yaml
web_search:
  provider: brave
```

Both settings are required. Set `provider: ""` to disable an inherited setting.
YAML accepts neither keys nor custom endpoints. Startup and tool discovery make
no search requests.

## Try a search

Start a new interactive session in normal mode. Ask:

```text
Use web_search to find the official Go release notes for Go 1.26.
Cite the source URL and identify what you could verify from the snippet.
```

Inspect the proposed query before approving it. Use `/inspect` to compare the answer with the returned source URLs. Open the primary source yourself before relying on version-specific details.

If the tool is missing, check that you launched Chronos Code from the environment containing the key and selected `brave` in the active configuration. A model-provider login alone doesn't enable search. Plan mode restricts network effects.

## What leaves your machine

Agents discover `web_search` with `discover_tools` (`{"namespace":"web"}`),
then use `call_tool`, for example:

```json
{"name":"web_search","arguments":{"query":"Go release notes"}}
```

Calls require the network effect and normal tool approval. Review the query
before approving: it goes to Brave Search and may incur API charges. Keep
secrets and private code out of queries. Only the query (up to 400 characters)
is accepted. The tool uses `https://api.search.brave.com/res/v1/web/search`,
refuses redirects, times out after 10 seconds and caps responses at 1 MiB.
It returns up to eight titles, snippets and source URLs for citation. Treat
results as untrusted; the tool never opens the links.
