package orchestrator

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"
	"github.com/spawn08/chronos/sdk/harness"
)

// Use the actual SDK to verify the credential, deployment, API version and
// endpoint, not just the provider and model labels displayed in the TUI.
func TestAzureProviderAcrossAllRoles(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)

	// Specialists are opt-in. Declare the roles whose inheritance we exercise.
	project := filepath.Join(root, config.ConfigDirName)
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "config.yaml"), []byte(`agents:
  - {id: coder, name: Coder}
  - {id: planner, name: Planner}
  - {id: reviewer, name: Reviewer}
`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "also-available")
	t.Setenv("AZURE_OPENAI_API_KEY", "azure-fixture")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openai/deployments/team-prod/chat/completions" || r.URL.Query().Get("api-version") != "2024-10-21" || r.Header.Get("api-key") != "azure-fixture" {
			t.Errorf("wrong Azure request: %s", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"test","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	t.Setenv("AZURE_OPENAI_ENDPOINT", srv.URL)
	t.Setenv("AZURE_OPENAI_API_VERSION", "2024-10-21")
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	for _, mode := range []string{"startup", "live", "yaml"} {
		t.Run(mode, func(t *testing.T) {
			path := ""
			if mode == "yaml" {
				path = filepath.Join(root, "config.yaml")
				if err := os.WriteFile(path, []byte(fmt.Sprintf(`agents:
  - id: chronos-code
    name: Primary
    model: {provider: azure, model: gpt-4o, deployment: team-prod, endpoint: %q, api_version: "2024-10-21"}
  - id: reviewer
    name: Pinned reviewer
    model: {provider: anthropic, model: pinned-reviewer}
`, srv.URL)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Workspace.Root = root
			cfg.Workspace.IndexOnStart = new(bool)
			cfg.Ephemeral = true
			cfg.Learning.Enabled = false
			cfg.Defaults.Storage = agent.StorageConfig{Backend: "sqlite", DSN: filepath.Join(t.TempDir(), "store.db")}
			if mode == "startup" {
				if err := cfg.OverridePrimaryModel("azure", "team-prod", "flag:--provider", "flag:--model"); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			o, err := New(ctx, cfg, "")
			if err != nil {
				t.Fatal(err)
			}
			defer o.Close()
			if mode == "live" {
				o.applyResolvedModel(ctx, "coder", "explain")
				if err := o.SwitchModel(ctx, "azure-openai", "team-prod"); err != nil {
					t.Fatal(err)
				}
			}
			for _, role := range []string{"chronos-code", "coder", "planner", "reviewer"} {
				if _, ok := o.GetAgent(role); !ok {
					t.Fatalf("missing agent %q", role)
				}
			}
			before := hits.Load()
			var expected int32
			for _, role := range o.ListAgents() {
				if err := o.SwitchAgent(role); err != nil {
					t.Fatal(err)
				}
				wantProvider, wantModel := "azure", "team-prod"
				if mode == "yaml" && role == "reviewer" {
					wantProvider, wantModel = "anthropic", "pinned-reviewer"
				}
				if p, m := o.EffectiveModelInfo(); p != wantProvider || m != wantModel {
					t.Errorf("%s switch: %s/%s, want %s/%s", role, p, m, wantProvider, wantModel)
					continue
				}
				direct := agent.ModelProvider(o.applyResolvedModel(ctx, role, "fix this bug across multiple files"), o.ActiveAgent().Model)
				for _, p := range []model.Provider{direct, o.roleModels.providerFor(ctx, role, "explain this function")} {
					if p.Name() != wantProvider || p.Model() != wantModel {
						t.Errorf("role %s routed to %s/%s", role, p.Name(), p.Model())
						continue
					}
					if wantProvider == "azure" {
						expected++
						if _, err := p.Chat(ctx, &model.ChatRequest{Messages: []model.Message{{Role: model.RoleUser, Content: "test"}}}); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			// A dynamically created child of a registered specialist must also
			// inherit the selected Azure connection rather than the built-in route.
			parent, _ := o.GetAgent("planner")
			nestedCtx := agent.WithModelProvider(ctx, o.roleModels.providerFor(ctx, "planner", "plan"))
			child := dynamicChildRunner{parent: parent}
			if result, err := child.Run(nestedCtx, harness.SubAgentSpec{Name: "temporary", SystemPrompt: "Answer briefly."}, "check"); err != nil || result != "ok" {
				t.Fatalf("nested result %q: %v", result, err)
			}
			expected++
			if hits.Load()-before != expected || expected == 0 {
				t.Errorf("%d HTTP requests, want %d", hits.Load()-before, expected)
			}
		})
	}
}
