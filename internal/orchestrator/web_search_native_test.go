package orchestrator

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/internal/auth"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"
)

func TestNativeWebSearchDispatch(t *testing.T) {
	const key = "fixture-search-key"
	const query = "Go & Unicode 界"
	const responses = `{"status":"completed","output":[{"type":"web_search_call","status":"completed"},{"type":"message","content":[{"type":"output_text","text":"discard generated prose","annotations":[{"type":"url_citation","url":"https://docs.example/","title":"Docs"},{"type":"url_citation","url":"https://docs.example/"},{"type":"url_citation","url":"https://bad.example/","title":"fixture-search-key"},{"type":"url_citation","url":"javascript:bad"}]}]}]}`
	for _, tc := range []struct {
		provider, env, endpoint, header, value, hostedTool, response, snippet string
	}{
		{"openai", "OPENAI_API_KEY", "https://api.openai.com/v1/responses", "Authorization", "Bearer " + key, "web_search", responses, ""},
		{"azure-openai", "AZURE_OPENAI_API_KEY", "https://fixture.openai.azure.com/openai/v1/responses", "api-key", key, "web_search", responses, ""},
		{"anthropic", "ANTHROPIC_API_KEY", "https://api.anthropic.com/v1/messages", "x-api-key", key, "web_search_20250305", `{"content":[{"type":"text","text":"discard generated prose","citations":[{"type":"web_search_result_location","url":"https://docs.example/","title":"Docs","cited_text":"Source excerpt"}]}]}`, "Source excerpt"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			t.Setenv("ANTHROPIC_BASE_URL", "")
			t.Setenv("AZURE_OPENAI_ENDPOINT", "https://fixture.openai.azure.com/openai/v1/")
			t.Setenv(tc.env, key)
			a := deferredFixture(t)
			calls := 0
			cfg := &config.Config{WebSearch: config.WebSearchConfig{Provider: tc.provider, Model: "fixture-model"}}
			setupWebSearch(cfg, map[string]*agent.Agent{a.ID: a}, searchTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "POST" || req.URL.String() != tc.endpoint || req.Header.Get(tc.header) != tc.value || req.Header.Get("Content-Type") != "application/json" {
					t.Fatal("unexpected search route or authentication")
				}
				if tc.provider == "anthropic" && req.Header.Get("anthropic-version") != "2023-06-01" {
					t.Fatal("missing Anthropic version")
				}
				raw, err := io.ReadAll(req.Body)
				if err != nil || strings.Contains(string(raw), key) {
					t.Fatal("unreadable or unsafe request")
				}
				var body struct {
					Model string
					Store *bool
					Tools []map[string]any
				}
				if err := json.Unmarshal(raw, &body); err != nil || len(body.Tools) != 1 || !strings.Contains(string(raw), `Go \u0026 Unicode 界`) {
					t.Fatalf("wrong request contract for %s", tc.provider)
				}
				if body.Model != "fixture-model" || body.Tools[0]["type"] != tc.hostedTool {
					t.Fatal("wrong hosted search tool or model")
				}
				if tc.hostedTool == "web_search" && (body.Store == nil || *body.Store) {
					t.Fatal("Responses storage must be disabled")
				}
				return searchResponse(200, tc.response), nil
			}))
			def, ok := a.Tools.Get("web_search")
			if !ok || def.Permission != tool.PermRequireApproval || len(def.Effects) != 1 || def.Effects[0] != tool.EffectNetwork || calls != 0 {
				t.Fatal("unsafe search setup")
			}
			allow := false
			a.Tools.SetApprovalHandler(func(context.Context, string, map[string]any) (bool, error) { return allow, nil })
			args := map[string]any{"query": query}
			ctx := tool.WithEffectGrant(t.Context(), tool.EffectNetwork)
			if _, err := a.Tools.Execute(ctx, "web_search", args); err == nil || calls != 0 {
				t.Fatal("denied search dispatched")
			}
			allow = true
			out, err := a.Tools.Execute(ctx, "web_search", args)
			if err != nil || calls != 1 {
				t.Fatalf("approved search: calls=%d err=%v", calls, err)
			}
			results := out.(map[string]any)["results"].([]map[string]string)
			if len(results) != 1 || results[0]["url"] != "https://docs.example/" || results[0]["title"] != "Docs" || results[0]["snippet"] != tc.snippet {
				t.Fatal("unexpected source metadata")
			}
		})
	}
}

func TestNativeWebSearchCredentialAndRouteRestrictions(t *testing.T) {
	store := auth.NewStore()
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_ACCESS_TOKEN", "not-an-api-key")
	for _, endpoint := range []string{"http://fixture.openai.azure.com", "https://fixture.openai.azure.com.evil.example", "https://user@fixture.openai.azure.com", "https://fixture.openai.azure.com/openai/deployments/foo", "https://fixture.openai.azure.com?secret=x"} {
		if azureSearchEndpoint(endpoint) != "" {
			t.Fatal("accepted unsupported Azure route")
		}
	}
	cfg := &config.Config{WebSearch: config.WebSearchConfig{Provider: "openai"}}
	cfg.Agents = []agent.AgentConfig{{ID: "coder", Model: agent.ModelConfig{Provider: "openai", Model: "fixture-model", APIKey: "fixture-configured-key"}}}
	if b, ok := nativeSearchForConfig(cfg, store); !ok || b.model != "fixture-model" || b.key != "fixture-configured-key" {
		t.Fatal("did not use matching configured model and API key")
	}
	cfg.Agents[0].Model.BaseURL = "https://proxy.example/v1"
	if _, ok := nativeSearchForConfig(cfg, store); ok {
		t.Fatal("registered search with proxy credentials")
	}
	cfg.Agents[0].Model = agent.ModelConfig{Provider: "anthropic", Model: "other-model", APIKey: "other-provider-key"}
	if _, ok := nativeSearchForConfig(cfg, store); ok {
		t.Fatal("registered search using an unrelated provider model or key")
	}
}

func TestNativeWebSearchRejectsUngroundedOutput(t *testing.T) {
	b := nativeSearch{provider: "openai", label: "OpenAI", key: "fixture-search-key"}
	out, err := b.citations([]byte(`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","annotations":[{"type":"url_citation","url":"https://docs.example/"}]}]}]}`))
	if out != nil || err == nil {
		t.Fatal("accepted a response without a completed native search call")
	}
}
