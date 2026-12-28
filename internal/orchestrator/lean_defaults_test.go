package orchestrator

import (
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/spawn08/chronos-code/indexer/hostshell"
	"github.com/spawn08/chronos-code/internal/config"
	"github.com/spawn08/chronos-code/internal/memory"
	"github.com/spawn08/chronos-code/internal/verification"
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
	if !o.ManagedNotesEnabled() || cfg.Memory.AutoExtract || o.learningStore != nil {
		t.Fatal("expected curated notes without background learning")
	}
	if _, err := o.MemoryStore().Add(memory.CategoryProject, "unrelated nebula note"); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) != 1 || cfg.Agents[0].ID != "chronos-code" {
		t.Fatalf("expected only the primary agent: %v", cfg.Agents)
	}
	provider := &skillContextTestProvider{}
	ctx = agent.WithModelProvider(ctx, provider)
	if _, err = o.Execute(ctx, ExecutionRequest{Message: "Explain the project layout without edits."}); err != nil {
		t.Fatal(err)
	}
	req := provider.request(0)
	system := strings.Join(systemContents(req), "\n")
	if strings.Count(system, "Own the task until it is done or genuinely blocked") != 1 || strings.Count(system, "Follow the pinned intent/evidence and code-navigation policy") != 1 {
		t.Fatal("expected the primary agent's delivery and context policy exactly once")
	}
	for _, part := range []string{
		"final reply stand on its own", "what changed or what you found", "key files or deliverables",
		"checks actually run and their results", "gaps, failures or blockers", "observed evidence",
		"answer simple questions directly", "honor the requested output format",
	} {
		if strings.Count(system, part) != 1 {
			t.Errorf("missing or repeated final reply guidance %q", part)
		}
	}
	for _, part := range []string{"<environment>", "cwd: " + contextPath(root), runtime.GOOS + "/" + runtime.GOARCH, "shell: " + hostshell.Name(), hostshell.Guidance(), "date: ", "git repository: ", "</environment>"} {
		if strings.Count(system, part) != 1 {
			t.Errorf("missing or repeated first-request context %q", part)
		}
	}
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
	if want := []string{"file_read", "file_edit", "file_write", "shell", "discover_tools", "call_tool"}; !slices.Equal(names, want) {
		t.Fatalf("default model tools = %v, want %v", names, want)
	}
	if len(schemas) > 4400 {
		t.Fatalf("unexpected default schema footprint: %d JSON bytes", len(schemas))
	}
	for _, name := range []string{
		"skill", "codebase_search", "file_list",
		"ask_user_question", "exit_plan_mode", "manage_context",
		"list_artifacts", "list_shells", "spawn_subagent", "kill_shell", "message_tool", "read_history", "read_artifact", "await_tool", "cancel_tool",
	} {
		if _, err := o.ActiveAgent().Tools.Execute(ctx, "discover_tools", map[string]any{"name": name}); err != nil {
			t.Fatalf("discover %s: %v", name, err)
		}
	}
	// Projection changes only the model-facing copy. Plan mode and a return
	// to normal confirmation must immediately restore the regular tools.
	index := 0
	project := func() []string {
		t.Helper()
		if _, err := o.Execute(ctx, ExecutionRequest{Message: "Explain the repository structure without changes."}); err != nil {
			t.Fatal(err)
		}
		index++
		projected := provider.request(index)
		var tools []string
		for _, tool := range projected.Tools {
			tools = append(tools, tool.Function.Name)
		}
		return tools
	}
	o.SetSkipPermissions(true)
	if got := project(); !slices.Equal(got, []string{"shell", "discover_tools", "call_tool"}) {
		t.Fatalf("shell-first: %v", got)
	}
	projectedShell := provider.request(index).Tools[0].Function
	if !strings.Contains(projectedShell.Description, hostshell.Guidance()) {
		t.Fatalf("wrong unattended dialect: %s", projectedShell.Description)
	}
	params, _ := json.Marshal(projectedShell.Parameters)
	for _, key := range []string{"working_dir", "description", "run_in_background", "block_until_ms"} {
		if !strings.Contains(string(params), key) {
			t.Errorf("unattended shell lost %s", key)
		}
	}
	if _, err := o.ActiveAgent().Tools.Execute(ctx, "discover_tools", map[string]any{"name": "file_read"}); err != nil {
		t.Fatalf("hidden file tool unreachable: %v", err)
	}
	o.SetPlanMode(true)
	if got := project(); !slices.Equal(got, names) {
		t.Fatalf("plan tools: %v", got)
	}
	o.SetPlanMode(false)
	o.SetSkipPermissions(false)
	if got := project(); !slices.Equal(got, names) {
		t.Fatalf("restored tools: %v", got)
	}
	if err := o.SwitchAgent("coder"); err == nil {
		t.Fatal("bundled coder should not be registered")
	}
}

func TestProjectedShellReceipts(t *testing.T) {
	const receipt = `{"status":"exited","output":"one\ntwo","exit_code":0,"shell_id":"sh-1","log_path":"logs/test.log","artifact_id":"shell:sh-1","artifact_refs":{"artifact_id":"shell:sh-1"},"elapsed_ms":80}`
	if got := compactShellResult(receipt); got != "Exit 0 (artifact: shell:sh-1)\none\ntwo" {
		t.Fatal(got)
	}
	for _, change := range [][2]string{{"exited", "running"}, {`"exit_code":0`, `"exit_code":7`}, {`"output":`, `"truncated":true,"output":`}, {`"status":`, `"warning":"stale","status":`}, {"shell:sh-1", "shell:sh-2"}, {`"elapsed_ms":80`, `"elapsed_ms":80}garbage`}} {
		raw := strings.Replace(receipt, change[0], change[1], 1)
		if got := compactShellResult(raw); got != raw {
			t.Errorf("lost receipt details %v: %q", change, got)
		}
	}
}

func TestReportOnlyForInferredPendingTests(t *testing.T) {
	o := &Orchestrator{cfg: &config.Config{Tools: config.ToolsConfig{LeanContext: true}}}
	req := ExecutionRequest{VerificationMode: verification.ModeReport}
	decision := verification.Decision{Allowed: true, Disagreement: true, Obligations: []verification.Obligation{{Kind: verification.KindTest, Status: verification.StatusPending}}}
	if !o.reportOnlyPending(req, decision) {
		t.Fatal("inferred pending check should be reported without replay")
	}
	for _, status := range []verification.Status{verification.StatusFailed, verification.StatusStale, verification.StatusCancelled} {
		decision.Obligations[0].Status = status
		if o.reportOnlyPending(req, decision) {
			t.Errorf("skipped %s check", status)
		}
	}
	decision.Obligations[0].Status = verification.StatusPending
	req.VerificationMode = verification.ModeEnforce
	if o.reportOnlyPending(req, decision) {
		t.Fatal("enforced check skipped")
	}
	req.VerificationMode = verification.ModeReport
	req.VerificationObligations = decision.Obligations
	if o.reportOnlyPending(req, decision) {
		t.Fatal("explicit check skipped")
	}
}
