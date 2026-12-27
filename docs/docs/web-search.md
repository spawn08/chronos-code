---
title: Web search
description: Enable approved public web queries using Brave or a supported model provider's hosted search tool.
---

# Web search

Use web search for public release notes, API changes and documentation outside your repository. To find code **inside** your project, ask for a code search instead. No web key is needed for project search.

## Choose a search provider

Web search is off by default. To opt in, add this to
`~/.chronos-code/config.yaml` or `.chronos-code/config.yaml`:

```yaml
web_search:
  provider: brave
```

| `provider` | Search API | Credentials |
| --- | --- | --- |
| `brave` | Brave Web Search | `BRAVE_SEARCH_API_KEY` |
| `openai` | OpenAI Responses with `web_search` | `OPENAI_API_KEY` |
| `azure` (or `azure-openai`) | Azure OpenAI v1 Responses with `web_search` | `AZURE_OPENAI_API_KEY` |
| `anthropic` | Anthropic Messages with its hosted web search tool | `ANTHROPIC_API_KEY` |

Gemini Google Search grounding is not supported: the generic citation tool does not display the [required Google Search Suggestions](https://ai.google.dev/gemini-api/docs/grounding/search-suggestions).

Native search also accepts the matching model API key already configured in Chronos Code or saved via API-key login. For native search, set `web_search.model` to a search-capable model if the matching primary/default model is absent or does not support search. On Azure, this is the **deployment name**; the existing model settings, `AZURE_OPENAI_ENDPOINT` / `AZURE_OPENAI_BASE_URL`, or a saved Azure login must identify an HTTPS `*.openai.azure.com` resource. The v1 search route does not use the legacy API version.

Set `provider: ""` to disable an inherited setting. The `web_search` section accepts neither keys nor endpoints. Subscription/OAuth tokens, proxies, compatibility gateways, Bedrock and Vertex AI are not supported. Startup and tool discovery do not send search requests; the tool is unavailable when required search configuration is missing.

## Try a search

Start a new interactive session in normal mode. Ask:

```text
Use web_search to find the official Go release notes for Go 1.26.
Cite the source URL and identify what you could verify from the snippet.
```

Inspect the proposed query before approving it. Use `/inspect` to compare the answer with the returned source URLs. Open the primary source yourself before relying on version-specific details.

If the tool is missing, check the active search provider, model, and API key. A model-provider login alone doesn't enable search. Plan mode restricts network effects.

## What leaves your machine

Agents discover `web_search` with `discover_tools` (`{"namespace":"web"}`),
then use `call_tool`, for example:

```json
{"name":"web_search","arguments":{"query":"Go release notes"}}
```

Calls require the network effect and normal tool approval. Review the query
before approving: it goes to the selected search provider and may incur API charges.
Keep secrets and private code out of queries. Only the query (up to 400 characters)
is accepted; no conversation or repository contents are attached. The tool
refuses redirects, times out after 10 seconds and caps responses at 1 MiB.
It returns up to eight source URLs, titles and any available excerpts, not a
provider-generated answer. Treat results as untrusted; the tool never opens links.
