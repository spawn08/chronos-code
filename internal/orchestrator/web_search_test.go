package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/security"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
)

type searchTransport func(*http.Request) (*http.Response, error)

func (f searchTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func searchResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
}

func TestWebSearchUnavailableWithoutProviderAndKey(t *testing.T) {
	for _, tc := range []struct{ provider, key string }{{"", "test-key"}, {"brave", "  "}} {
		t.Setenv("BRAVE_SEARCH_API_KEY", tc.key)
		a := deferredFixture(t)
		setupWebSearch(&config.Config{WebSearch: config.WebSearchConfig{Provider: tc.provider}}, map[string]*agent.Agent{a.ID: a}, searchTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("unexpected outbound request")
			return nil, nil
		}))
		if _, ok := a.Tools.Get("web_search"); ok {
			t.Fatal("registered disabled web search")
		}
		if _, err := a.Tools.Execute(t.Context(), "discover_tools", map[string]any{"name": "web_search"}); err == nil {
			t.Fatal("discovered disabled web search")
		}
	}
}

func TestWebSearchDeferredAuthorizationAndCitations(t *testing.T) {
	t.Setenv("BRAVE_SEARCH_API_KEY", "test-key")
	const query = "C++ & Go #docs"
	a := pipelineAgent(t)
	o := &Orchestrator{
		cfg:               &config.Config{Tools: config.ToolsConfig{DeferredSchemas: true}},
		agents:            map[string]*agent.Agent{a.ID: a},
		permissionChecker: security.NewPermissionChecker(nil, t.TempDir()),
	}
	calls := 0
	setupWebSearch(&config.Config{WebSearch: config.WebSearchConfig{Provider: "brave"}}, o.agents, searchTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "GET" || req.URL.Scheme != "https" || req.URL.Host != "api.search.brave.com" ||
			req.URL.Path != "/res/v1/web/search" || req.URL.Query().Get("q") != query || req.URL.Query().Get("count") != "8" {
			t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
		}
		if req.Header.Get("X-Subscription-Token") != "test-key" || strings.Contains(req.URL.String(), "test-key") {
			t.Fatal("key must be carried only in the Brave header")
		}
		if deadline, ok := req.Context().Deadline(); !ok || time.Until(deadline) > 10*time.Second {
			t.Fatal("missing request timeout")
		}
		body := `{"web":{"results":[{"url":"javascript:bad"},{"url":"https://user@bad.example"},{"title":"test-key","url":"https://bad.example"}`
		for i := range 10 {
			body += fmt.Sprintf(`,{"title":"Doc %d","url":"https://docs.example/%d","description":"%s"}`, i, i, strings.Repeat("界", 200))
		}
		return searchResponse(200, body+`]}}`), nil
	}))
	o.installDeferredTools(a)
	wrapToolPipeline(a, nil, config.HooksConfig{}, nil, nil)
	normalizeToolPermissions(o.agents)
	approvals, allow := 0, false
	o.SetApprovalHandler(func(_ context.Context, name string, args map[string]any) (bool, error) {
		approvals++
		if name != "web_search" || args["query"] != query || len(args) != 1 {
			t.Fatalf("unexpected approval for %s: %v", name, args)
		}
		return allow, nil
	})
	read := tool.WithEffectGrant(t.Context(), tool.EffectRead)
	discovery, err := a.Tools.Execute(read, "discover_tools", map[string]any{"namespace": "web"})
	if err != nil {
		t.Fatal(err)
	}
	defs := discovery.(map[string]any)["tools"].([]map[string]any)
	if len(defs) != 1 || defs[0]["name"] != "web_search" || defs[0]["permission"] != tool.PermRequireApproval {
		t.Fatalf("unexpected discovery: %v", defs)
	}
	args := map[string]any{"name": "web_search", "arguments": map[string]any{"query": query}}
	if _, err := a.Tools.Execute(read, "call_tool", args); err == nil || approvals != 0 || calls != 0 {
		t.Fatalf("missing network grant: err=%v approvals=%d calls=%d", err, approvals, calls)
	}
	network := tool.WithEffectGrant(t.Context(), tool.EffectNetwork)
	if _, err := a.Tools.Execute(network, "call_tool", args); err == nil || approvals != 1 || calls != 0 {
		t.Fatalf("denied request: err=%v approvals=%d calls=%d", err, approvals, calls)
	}
	allow = true
	out, err := a.Tools.Execute(network, "call_tool", args)
	if err != nil || approvals != 2 || calls != 1 {
		t.Fatalf("approved request: err=%v approvals=%d calls=%d", err, approvals, calls)
	}
	results := out.(map[string]any)["results"].([]map[string]string)
	if len(results) != 8 || results[0]["url"] != "https://docs.example/0" || results[0]["title"] != "Doc 0" {
		t.Fatalf("unexpected citations: %v", results)
	}
	if snippet := results[0]["snippet"]; snippet == "" || len(snippet) > 500 || !utf8.ValidString(snippet) {
		t.Fatalf("invalid bounded snippet: %q", snippet)
	}
}

func TestWebSearchRejectsBadArgumentsAndSanitizesFailures(t *testing.T) {
	t.Setenv("BRAVE_SEARCH_API_KEY", "test-key")
	a := deferredFixture(t)
	const sensitive = "test-key private-query"
	var resp *http.Response
	calls := 0
	setupWebSearch(&config.Config{WebSearch: config.WebSearchConfig{Provider: "brave"}}, map[string]*agent.Agent{a.ID: a}, searchTransport(func(*http.Request) (*http.Response, error) {
		calls++
		if resp == nil {
			return nil, errors.New(sensitive)
		}
		return resp, nil
	}))
	a.Tools.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) { return true, nil })
	for _, args := range []map[string]any{nil, {"query": 1}, {"query": " "}, {"query": strings.Repeat("a", 401)}, {"query": "go", "url": "https://other.example"}} {
		if _, err := a.Tools.Execute(t.Context(), "web_search", args); err == nil || calls != 0 {
			t.Fatalf("invalid query dispatched: %v", args)
		}
	}
	redirect := searchResponse(302, sensitive)
	redirect.Header = http.Header{"Location": {"https://other.example/"}}
	for _, response := range []*http.Response{
		nil, redirect, searchResponse(401, sensitive), searchResponse(200, sensitive),
		searchResponse(200, `{}`+strings.Repeat(" ", maxSearchResponse)),
	} {
		resp = response
		calls = 0
		out, err := a.Tools.Execute(t.Context(), "web_search", map[string]any{"query": "private-query"})
		if calls != 1 || out != nil || err == nil || strings.Contains(err.Error(), "test-key") || strings.Contains(err.Error(), "private-query") {
			t.Fatalf("unexpected request or unsafe failure: calls=%d result=%v err=%v", calls, out, err)
		}
	}
}
