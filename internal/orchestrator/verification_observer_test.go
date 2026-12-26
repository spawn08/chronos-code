package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spawn08/chronos/engine/tool"
	"github.com/spawn08/chronos/sdk/agent"

	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos-code/internal/verification"
)

func TestVerificationObserverRecordsActualFileWrite(t *testing.T) {
	root := t.TempDir()
	runtime, err := newTaskRuntime("task", root)
	if err != nil {
		t.Fatal(err)
	}
	registry := tool.NewRegistry()
	registry.Register(&tool.Definition{Name: "file_write", Handler: func(_ context.Context, args map[string]any) (any, error) {
		path := filepath.Join(root, args["path"].(string))
		content := []byte(args["content"].(string))
		return nil, os.WriteFile(path, content, 0o600)
	}})
	a := &agent.Agent{ID: "coder", Tools: registry}
	wrapVerificationEvidence(a)
	ctx := withTaskRuntime(context.Background(), runtime)
	if _, err := registry.Execute(ctx, "file_write", map[string]any{"path": "main.go", "content": "package main\n"}); err != nil {
		t.Fatal(err)
	}
	state, err := runtime.snapshot()
	if err != nil || len(state.Writes) != 1 || state.Writes[0].Paths[0] != "main.go" || state.Writes[0].ContentHash == "" {
		t.Fatalf("write evidence = %#v, %v", state.Writes, err)
	}
}

func TestVerificationObserverClassifiesShellResults(t *testing.T) {
	runtime, err := newTaskRuntime("task", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := tool.NewRegistry()
	registry.Register(&tool.Definition{Name: "shell", Handler: func(context.Context, map[string]any) (any, error) {
		return map[string]any{"exit_code": 1}, nil
	}})
	a := &agent.Agent{ID: "coder", Tools: registry}
	wrapVerificationEvidence(a)
	ctx := withTaskRuntime(context.Background(), runtime)
	if _, err := registry.Execute(ctx, "shell", map[string]any{"command": "go test ./..."}); err != nil {
		t.Fatal(err)
	}
	state, err := runtime.snapshot()
	if err != nil || len(state.Verification) != 1 {
		t.Fatalf("verification evidence = %#v, %v", state.Verification, err)
	}
	for _, evidence := range state.Verification {
		if evidence.Event.CommandClass != execution.CommandTest || evidence.Event.Passed {
			t.Fatalf("shell evidence = %#v", evidence)
		}
	}
}

func TestClassifyShellCommandIsConservative(t *testing.T) {
	for command, want := range map[string]execution.CommandClass{
		"python3 -m unittest -v":    execution.CommandTest,
		"go test ./...":             execution.CommandTest,
		"go build ./...":            execution.CommandBuild,
		"go vet ./...":              execution.CommandDiagnostics,
		"git diff --check":          execution.CommandDiff,
		"git status --short":        execution.CommandRead,
		"go test ./... && rm -rf x": execution.CommandMutation,
		"custom-script":             execution.CommandUnknown,
	} {
		if got := classifyShellCommand(command); got != want {
			t.Errorf("classifyShellCommand(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestPlanShellEvidenceCountsCommonAgentCommands(t *testing.T) {
	type want struct {
		checks    []string
		mutations int
	}
	for command, expected := range map[string]want{
		"go test ./... 2>&1":                   {checks: []string{"test:go test ./..."}},
		"cd pkg && go test ./...":              {checks: []string{"test:go test ./..."}},
		"go build ./... && go test ./...":      {checks: []string{"build:go build ./...", "test:go test ./..."}},
		"GOFLAGS=-count=1 go test ./...":       {checks: []string{"test:go test ./..."}},
		"git diff --stat":                      {checks: []string{"diff:git diff --stat"}},
		"go test ./... 2>&1 | tail -30":        {},
		"cat main.go | head -20":               {},
		"grep -rn foo . > /dev/null":           {},
		"sed -n '1,20p' main.go":               {},
		"find . -name '*.go'":                  {},
		"go vet ./...; go test ./...":          {checks: []string{"test:go test ./..."}},
		"go test ./... > out.txt":              {mutations: 1, checks: []string{"test:go test ./..."}},
		"sed -i 's/a/b/' main.go":              {mutations: 1},
		"find . -name '*.tmp' -delete":         {mutations: 1},
		"go test ./... && rm -rf x":            {mutations: 1, checks: []string{"test:go test ./..."}},
		"echo $(rm -rf x)":                     {mutations: 1},
		"go test ./... | tee log && rm x":      {mutations: 2},
		"./build.sh":                           {mutations: 1},
		"go test -run 'TestA|TestB' ./pkg/...": {checks: []string{"test:go test -run 'TestA|TestB' ./pkg/..."}},
	} {
		var checks []string
		mutations := 0
		for _, step := range planShellEvidence(command) {
			if step.mutation {
				mutations++
				continue
			}
			checks = append(checks, string(step.class)+":"+step.command)
		}
		if mutations != expected.mutations || strings.Join(checks, ",") != strings.Join(expected.checks, ",") {
			t.Errorf("planShellEvidence(%q) = checks %v, mutations %d; want %v, %d", command, checks, mutations, expected.checks, expected.mutations)
		}
	}
}

// A check that outlives its shell call is recorded when await_shell reports
// its exit, under the command that started it.
func TestVerificationObserverRecordsBackgroundShellAtExit(t *testing.T) {
	runtime, err := newTaskRuntime("task", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := tool.NewRegistry()
	registry.Register(&tool.Definition{Name: "shell", Handler: func(context.Context, map[string]any) (any, error) {
		return map[string]any{"status": "running", "shell_id": "sh-1"}, nil
	}})
	registry.Register(&tool.Definition{Name: "await_shell", Handler: func(context.Context, map[string]any) (any, error) {
		return map[string]any{"status": "exited", "shell_id": "sh-1", "exit_code": 0}, nil
	}})
	a := &agent.Agent{ID: "coder", Tools: registry}
	wrapVerificationEvidence(a)
	ctx := withTaskRuntime(context.Background(), runtime)
	if _, err := registry.Execute(ctx, "shell", map[string]any{"command": "go test ./..."}); err != nil {
		t.Fatal(err)
	}
	if state, _ := runtime.snapshot(); len(state.Verification) != 0 {
		t.Fatalf("a still-running command was recorded as evidence: %#v", state.Verification)
	}
	if _, err := registry.Execute(ctx, "await_shell", map[string]any{"shell_id": "sh-1"}); err != nil {
		t.Fatal(err)
	}
	state, err := runtime.snapshot()
	if err != nil || len(state.Verification) != 1 {
		t.Fatalf("verification evidence = %#v, %v", state.Verification, err)
	}
	for _, evidence := range state.Verification {
		if evidence.Event.Command != "go test ./..." || !evidence.Event.Passed {
			t.Fatalf("background evidence = %#v", evidence.Event)
		}
	}
}

// A background server killed after a passing test must not stale the test.
func TestVerificationObserverKilledBackgroundKeepsChecks(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"scripts":{"test":"jest"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime, err := newTaskRuntime("task", root)
	if err != nil {
		t.Fatal(err)
	}
	registry := tool.NewRegistry()
	registry.Register(&tool.Definition{Name: "shell", Handler: func(_ context.Context, args map[string]any) (any, error) {
		if args["command"] == "npm run dev" {
			return map[string]any{"status": "running", "shell_id": "sh-1"}, nil
		}
		return map[string]any{"exit_code": 0}, nil
	}})
	registry.Register(&tool.Definition{Name: "kill_shell", Handler: func(context.Context, map[string]any) (any, error) {
		return map[string]any{"status": "exited", "shell_id": "sh-1", "exit_code": -1, "killed": true}, nil
	}})
	a := &agent.Agent{ID: "coder", Tools: registry}
	wrapVerificationEvidence(a)
	ctx := withTaskRuntime(context.Background(), runtime)
	for _, step := range []struct{ tool, command string }{{"shell", "npm run dev"}, {"shell", "npm test"}, {"kill_shell", ""}} {
		args := map[string]any{"command": step.command}
		if step.tool == "kill_shell" {
			args = map[string]any{"shell_id": "sh-1"}
		}
		if _, err := registry.Execute(ctx, step.tool, args); err != nil {
			t.Fatal(err)
		}
	}
	state, _ := runtime.snapshot()
	last := state.Events[len(state.Events)-1]
	if last.Type != execution.EventVerification || last.Command != "npm test" || !last.Passed {
		t.Fatalf("last ledger event = %#v; the kill must not append a mutation or failed check after the passing test", last)
	}
}

func TestUnittestRequiresDirectNonemptyRun(t *testing.T) {
	const command = "python3 -m unittest -v"
	const passed = "test_add (test_calc.Tests) ... ok\n\n----------------------------------------------------------------------\nRan 1 test in 0.001s\n\nOK\n"
	for _, tc := range []struct {
		name, cmd, cwd, stream, output string
		code                           int
		want                           bool
	}{
		{"direct", command, "", "output", passed, 0, true},
		{"stderr", "python -B -m unittest discover -v", ".", "stderr", "Ran 4 tests in 0.000s\n\nOK\n", 0, true},
		{"failed", command, "", "output", passed, 1, false},
		{"no summary", command, "", "output", "", 0, false},
		{"empty", command, "", "output", "Ran 0 tests in 0.000s\n\nOK\n", 0, false},
		{"skipped", command, "", "output", "Ran 1 test in 0.000s\n\nOK (skipped=1)\n", 0, false},
		{"later failure", command, "", "output", passed + "FAILED\n", 0, false},
		{"wrong cwd", command, "tests", "output", passed, 0, false},
		{"narrow discovery", "python3 -m unittest discover -s tests", "", "output", passed, 0, false},
		{"compound", "true; " + command, "", "output", passed, 0, false},
		{"redirect", command + " 2>&1", "", "output", passed, 0, false},
		{"pipeline", command + " | cat", "", "output", passed, 0, false},
		{"masked", command + " || true", "", "output", passed, 0, false},
		{"inline", "python3 -c 'assert True'", "", "output", passed, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := scopedRuntime(t, map[string]string{"calc.py": "", "tests/test_calc.py": ""})
			now := time.Now()
			if _, err := r.recordWrite("calc.py", "hash", 1, execution.ProvenanceRuntime, now); err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"command": tc.cmd, "working_dir": tc.cwd}
			result := map[string]any{"exit_code": tc.code, tc.stream: tc.output}
			if err := recordShellEvidence(r, context.Background(), args, result, nil, now, now, r.ledger.Revision()); err != nil {
				t.Fatal(err)
			}
			decision := assessRuntimeVerification(ExecutionRequest{VerificationMode: verification.ModeEnforce}, router.Classification{}, r)
			if decision.Allowed != tc.want {
				t.Fatalf("verification = %#v, want allowed=%v", decision, tc.want)
			}
		})
	}
}
