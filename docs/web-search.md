# Web search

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
