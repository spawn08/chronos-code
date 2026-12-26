package orchestrator

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/memory"
	"github.com/spawn08/chronos/sdk/agent"
)

func TestEmbeddedInteractiveRequest(t *testing.T) {
	root, _ := runtimeTestEnvironment(t)
	t.Chdir(root)
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	for i := range cfg.Agents {
		cfg.Agents[i].Model = runtimeTestConfig(root).Agents[0].Model
	}
	cfg.MCP.Strict = true
	ctx := t.Context()
	o, err := New(ctx, cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if o.runtimeMemory != nil || o.learningStore != nil {
		t.Fatal("unexpected background persistence")
	}
	if _, err := o.MemoryStore().Add(memory.CategoryProject, "unrelated nebula note"); err != nil {
		t.Fatal(err)
	}
	if sessions, err := o.sessionMgr.List(ctx, "coder", 10, 0); err != nil || len(sessions) != 0 {
		t.Fatalf("unused coder sessions: %v, %v", sessions, err)
	}
	provider := &skillContextTestProvider{}
	ctx = agent.WithModelProvider(ctx, provider)
	if _, err = o.Execute(ctx, ExecutionRequest{Message: "Explain the project layout without edits."}); err != nil {
		t.Fatal(err)
	}
	req := provider.request(0)
	if strings.Contains(strings.Join(systemContents(req), "\n"), "nebula") {
		t.Fatal("injected unrelated recent note")
	}
	schemas, err := json.Marshal(req.Tools)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, def := range req.Tools {
		names = append(names, def.Function.Name)
	}
	t.Logf("%d schemas, %d JSON bytes: %v", len(names), len(schemas), names)
	for _, name := range []string{"file_list", "list_artifacts", "kill_shell", "message_tool"} {
		if slices.Contains(names, name) {
			t.Fatalf("%s not deferred", name)
		}
		if _, err := o.ActiveAgent().Tools.Execute(ctx, "discover_tools", map[string]any{"name": name}); err != nil {
			t.Fatalf("discover %s: %v", name, err)
		}
	}
	if len(names) > 17 || len(schemas) > 13000 || len(names) == 0 {
		t.Fatalf("unexpected default schema footprint")
	}
	if err := o.SwitchAgent("coder"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Execute(ctx, ExecutionRequest{Message: "Explain this repository."}); err != nil {
		t.Fatal(err)
	}
	if sessions, err := o.sessionMgr.List(ctx, "coder", 10, 0); err != nil || len(sessions) != 1 || sessions[0].ID != o.CurrentSessionID() {
		t.Fatalf("first coder session: %v, %v", sessions, err)
	}
}
