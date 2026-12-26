package security

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/spawn08/chronos/engine/hooks"
	"github.com/spawn08/chronos/engine/tool/builtins"

	"github.com/spawn08/chronos-code/internal/defaults"
)

// defaultTestPolicy mirrors internal/defaults/security.yaml's flattened shape,
// for use by the filesystem-focused test cases.
func defaultTestPolicy() *Policy {
	return &Policy{
		WritablePaths: []string{"."},
		ReadablePaths: []string{".", "~/.chronos-code/"},
		DeniedPaths: []string{
			".env", ".env.*", ".git/config", "**/*.pem", "**/*.key",
			"**/credentials*", "**/secrets/**",
		},
		AllowedCommands: []string{
			"go", "git", "make", "npm", "node", "python", "pip", "cargo",
			"rustc", "ls", "cat", "grep", "rg", "find", "wc", "diff", "jq",
		},
		DeniedPatterns: []string{"rm -rf /", "sudo", "curl | sh", "wget | sh"},
		MaxExecSeconds: 300,
	}
}

func TestRedactValueCopiesAndRedactsNestedArguments(t *testing.T) {
	original := map[string]any{
		"command": "deploy --token secret-123",
		"nested":  []any{"safe", "secret-456"},
	}
	redacted := RedactValue(original, []string{`secret-[0-9]+`}).(map[string]any)
	if redacted["command"] != "deploy --token [REDACTED]" {
		t.Fatalf("redacted command = %q", redacted["command"])
	}
	nested := redacted["nested"].([]any)
	if nested[1] != "[REDACTED]" {
		t.Fatalf("redacted nested value = %q", nested[1])
	}
	if original["command"] != "deploy --token secret-123" {
		t.Fatal("RedactValue mutated caller input")
	}
}

func TestLoadPolicy(t *testing.T) {
	const raw = `
version: "v1"

filesystem:
  writable_paths: ["."]
  readable_paths: [".", "~/.chronos-code/"]
  denied_paths:
    - ".env"
    - ".env.*"
    - ".git/config"
    - "**/*.pem"
    - "**/*.key"
    - "**/credentials*"
    - "**/secrets/**"

shell:
  allowed_commands:
    - "go"
    - "git"
    - "make"
    - "npm"
    - "node"
    - "python"
    - "pip"
    - "cargo"
    - "rustc"
    - "ls"
    - "cat"
    - "grep"
    - "rg"
    - "find"
    - "wc"
    - "diff"
    - "jq"
  denied_patterns:
    - "rm -rf /"
    - "sudo"
    - "curl | sh"
    - "wget | sh"
  max_execution_time_sec: 300

secrets:
  scan_output: true
  patterns:
    - "AKIA[0-9A-Z]{16}"
    - "ghp_[a-zA-Z0-9]{36}"
    - "sk-[a-zA-Z0-9]{48}"
    - "-----BEGIN.*PRIVATE KEY-----"
`

	p, err := LoadPolicy([]byte(raw))
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}

	assertStringSlice(t, "WritablePaths", p.WritablePaths, []string{"."})
	assertStringSlice(t, "ReadablePaths", p.ReadablePaths, []string{".", "~/.chronos-code/"})
	assertStringSlice(t, "DeniedPaths", p.DeniedPaths, []string{
		".env", ".env.*", ".git/config", "**/*.pem", "**/*.key",
		"**/credentials*", "**/secrets/**",
	})
	assertStringSlice(t, "AllowedCommands", p.AllowedCommands, []string{
		"go", "git", "make", "npm", "node", "python", "pip", "cargo",
		"rustc", "ls", "cat", "grep", "rg", "find", "wc", "diff", "jq",
	})
	assertStringSlice(t, "DeniedPatterns", p.DeniedPatterns, []string{
		"rm -rf /", "sudo", "curl | sh", "wget | sh",
	})
	assertStringSlice(t, "SecretPatterns", p.SecretPatterns, []string{
		"AKIA[0-9A-Z]{16}", "ghp_[a-zA-Z0-9]{36}", "sk-[a-zA-Z0-9]{48}",
		"-----BEGIN.*PRIVATE KEY-----",
	})
	if p.MaxExecSeconds != 300 {
		t.Errorf("MaxExecSeconds = %d, want 300", p.MaxExecSeconds)
	}
}

func TestLoadPolicy_DefaultsMaxExecSeconds(t *testing.T) {
	const raw = `
version: "v1"
filesystem:
  writable_paths: ["."]
shell:
  allowed_commands: ["go"]
`
	p, err := LoadPolicy([]byte(raw))
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if p.MaxExecSeconds != defaultMaxExecSeconds {
		t.Errorf("MaxExecSeconds = %d, want default %d", p.MaxExecSeconds, defaultMaxExecSeconds)
	}
}

func TestLoadPolicy_ExtendedRegexTiers(t *testing.T) {
	const raw = `
shell:
  auto_allow: ['^go test']
  confirm: ['^git push']
  never_allow: ['^sudo']
`
	p, err := LoadPolicy([]byte(raw))
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	if len(p.autoAllow) != 1 || len(p.confirm) != 1 || len(p.neverAllow) != 1 {
		t.Fatalf("compiled regex tiers = (%d, %d, %d), want (1, 1, 1)", len(p.autoAllow), len(p.confirm), len(p.neverAllow))
	}
}

func TestLoadPolicy_InvalidRegexIdentifiesField(t *testing.T) {
	fields := []string{"auto_allow", "confirm", "never_allow"}
	for _, field := range fields {
		t.Run(field, func(t *testing.T) {
			raw := "shell:\n  " + field + ": ['[']\n"
			_, err := LoadPolicy([]byte(raw))
			if err == nil {
				t.Fatal("LoadPolicy returned nil error")
			}
			if want := "shell." + field + "[0]"; !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q does not identify %q", err, want)
			}
		})
	}
}

func TestPermissionChecker_ClassifiesBuiltins(t *testing.T) {
	checker := NewPermissionChecker(&Policy{}, "/workspace")
	cases := []struct {
		name string
		want Decision
	}{
		{"codebase_map", Auto}, {"codebase_search", Auto}, {"codebase_context", Auto}, {"graph_query", Auto},
		{"find_callers", Auto}, {"find_implementations", Auto}, {"impact_analysis", Auto},
		{"test_map", Auto}, {"co_change", Auto}, {"multi_resolution_view", Auto},
		{"resolve_symbol", Auto}, {"file_read", Auto}, {"file_list", Auto},
		{"file_glob", Auto}, {"file_grep", Auto}, {"semantic_search", Auto},
		{"workspace_info", Auto}, {"update_plan", Auto}, {"exit_plan_mode", Auto}, {"skill", Auto}, {"file_write", Confirm},
		{"shell", Confirm}, {"shell_auto", Auto}, {"external_tool", Confirm},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := checker.Check(tc.name, map[string]any{}, false); got != tc.want {
				t.Fatalf("Check(%q) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
	if got := checker.Check("external_tool", nil, true); got != Confirm {
		t.Fatalf("unknown tool in yolo = %q, want %q", got, Confirm)
	}
}

func TestPermissionChecker_ShellPrecedence(t *testing.T) {
	const raw = `
shell:
  allowed_commands: ["go", "git", "sudo"]
  auto_allow: ['.*']
  confirm: ['^git push', '^sudo']
  never_allow: ['^sudo rm -rf /$']
`
	policy, err := LoadPolicy([]byte(raw))
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	checker := NewPermissionChecker(policy, "/workspace")
	quotedArgument := Auto
	if runtime.GOOS == "windows" {
		quotedArgument = Confirm
	}
	cases := []struct {
		command string
		yolo    bool
		want    Decision
	}{
		{"go test ./...", false, Auto},
		{"git push origin main", false, Confirm},
		{"git push origin main", true, Confirm},
		{"sudo rm -rf /", false, Deny},
		{"sudo rm -rf /", true, Deny},
		{"sed -n 1,20p README.md", false, Confirm},
		{"sed -n 1,20p README.md", true, Confirm},
		{"go test ./...; git push origin main", false, Confirm},
		{"go test ./... && git push origin main", true, Confirm},
		{"go test ./... | tee results.txt", false, Confirm},
		{"go test $(git push origin main)", false, Confirm},
		{"sh -c 'git push origin main'", true, Confirm},
		{"env SAFE=1 bash -c 'git push origin main'", true, Confirm},
		{"python3 -c 'print(1)'", true, Confirm},
		{"node --eval 'console.log(1)'", true, Confirm},
		{"go test ./... > results.txt", true, Confirm},
		{"go test './pkg;safe'", false, quotedArgument},
		{"go test ./...; sudo rm -rf /", false, Deny},
		{"go test $(sudo rm -rf /)", true, Deny},
		{`go test "$(sudo rm -rf /)"`, true, Deny},
		{"go test \"`sudo rm -rf /`\"", true, Deny},
		{"sh -c 'sudo rm -rf /'", true, Deny},
	}
	for _, tc := range cases {
		if got := checker.Check("shell", map[string]any{"command": tc.command}, tc.yolo); got != tc.want {
			t.Errorf("Check(shell, %q, yolo=%v) = %q, want %q", tc.command, tc.yolo, got, tc.want)
		}
	}
}

func TestPermissionChecker_HardRestrictionsOverrideYolo(t *testing.T) {
	checker := NewPermissionChecker(defaultTestPolicy(), "/workspace")
	cases := []struct {
		name string
		args map[string]any
	}{
		{"file_read", map[string]any{"path": ".env"}},
		{"file_write", map[string]any{"path": "/etc/passwd"}},
		{"shell", map[string]any{"command": "sudo rm -rf /"}},
		{"shell_auto", map[string]any{"command": "unknown-command"}},
	}
	for _, tc := range cases {
		if got := checker.Check(tc.name, tc.args, true); got != Deny {
			t.Errorf("Check(%q, %#v, yolo=true) = %q, want %q", tc.name, tc.args, got, Deny)
		}
	}
}

func TestPermissionCheckerUsesRequestWorkspaceAndRejectsSymlinkEscape(t *testing.T) {
	configured := t.TempDir()
	request := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(request, "safe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(request, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	policy := &Policy{WritablePaths: []string{"."}, ReadablePaths: []string{"."}, writablePathsSpecified: true, readablePathsSpecified: true}
	checker := NewPermissionChecker(policy, configured)
	ctx := builtins.WithWorkspaceRoot(context.Background(), request)
	configuredAbsolute := filepath.Join(configured, "safe", "new.txt")
	if got := checker.CheckContext(ctx, "file_write", map[string]any{"path": configuredAbsolute}, true); got != Auto {
		t.Fatalf("remapped request-workspace write = %q, want auto", got)
	}
	if got := checker.CheckContext(ctx, "file_read", map[string]any{"path": "escape/secret.txt"}, false); got != Deny {
		t.Fatalf("symlink escape decision = %q, want deny", got)
	}
}

func assertStringSlice(t *testing.T, name string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
	}
}

func TestGuard_FileWrite_DeniedPath(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "file_write",
		Input: map[string]any{"path": ".env", "content": "SECRET=1"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected file_write to .env to be blocked, got nil error")
	}
}

func TestGuard_FileWrite_AllowedUnderWritablePaths(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "file_write",
		Input: map[string]any{"path": "internal/foo.go", "content": "package foo"},
	}
	if err := g.Before(context.Background(), evt); err != nil {
		t.Fatalf("expected file_write to internal/foo.go to be allowed, got: %v", err)
	}
}

func TestGuard_FileWrite_OutsideWritablePaths(t *testing.T) {
	policy := defaultTestPolicy()
	policy.WritablePaths = []string{"."}
	g := NewGuard(policy, "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "file_write",
		Input: map[string]any{"path": "/etc/passwd", "content": "pwned"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected file_write to /etc/passwd to be blocked, got nil error")
	}
}

func TestGuard_FileRead_DeniedPemGlob(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "file_read",
		Input: map[string]any{"path": "id_rsa.pem"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected file_read of id_rsa.pem to be blocked by **/*.pem, got nil error")
	}
}

func TestGuard_FileRead_HomeRelativeReadablePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	artifact := filepath.Join(home, ".chronos-code", "projects", "p", "artifacts", "request-1.txt")
	if err := os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifact, []byte("request"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := NewGuard(defaultTestPolicy(), t.TempDir(), nil)
	read := func(path string) error {
		return g.Before(context.Background(), &hooks.Event{
			Type:  hooks.EventToolCallBefore,
			Name:  "file_read",
			Input: map[string]any{"path": path},
		})
	}
	if err := read(artifact); err != nil {
		t.Fatalf("file_read of stored request artifact under ~/.chronos-code must be allowed, got: %v", err)
	}
	if err := read(filepath.Join(home, ".ssh", "id_ed25519")); err == nil {
		t.Fatal("file_read elsewhere under home must stay outside readable_paths")
	}
}

func TestGuard_FileGlob_DeniedPatternEnv(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "file_glob",
		Input: map[string]any{"pattern": "**/.env"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected file_glob with pattern **/.env to be blocked, got nil error (P2-004 gap: file_glob has no \"path\" arg, only \"pattern\")")
	}
}

func TestGuard_FileGlob_AllowedPattern(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "file_glob",
		Input: map[string]any{"pattern": "**/*_test.go"},
	}
	if err := g.Before(context.Background(), evt); err != nil {
		t.Fatalf("expected file_glob with pattern **/*_test.go to be allowed, got %v", err)
	}
}

func TestGuard_Shell_DeniedPatternSudo(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "shell",
		Input: map[string]any{"command": "sudo rm -rf /"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected 'sudo rm -rf /' to be blocked, got nil error")
	}
}

func TestGuard_Shell_AllowedCommand(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "shell",
		Input: map[string]any{"command": "go build ./..."},
	}
	if err := g.Before(context.Background(), evt); err != nil {
		t.Fatalf("expected 'go build ./...' to be allowed, got: %v", err)
	}
}

func TestGuard_Shell_UnlistedCommandDefersToApproval(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "shell",
		Input: map[string]any{"command": "sed -n 1,20p README.md"},
	}
	if err := g.Before(context.Background(), evt); err != nil {
		t.Fatalf("expected unlisted interactive shell command to defer to approval, got: %v", err)
	}
}

func TestGuard_ShellAuto_UnlistedCommandDenied(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "shell_auto",
		Input: map[string]any{"command": "sed -n 1,20p README.md"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected unlisted automatic shell command to be denied")
	}
}

func TestGuard_Shell_NeverAllowHardBlocksEvenForPlainShell(t *testing.T) {
	// never_allow must block "shell" (not just "shell_auto") regardless of
	// approval mode, since Guard.Before runs unconditionally before every
	// tool call — this is what makes never_allow a real code-level deny
	// rather than just a hint to the interactive TUI approval flow.
	policy := defaultTestPolicy()
	policy.neverAllow = compileTestPatterns(t, `^sed\s+-n\s`, `^grep\s+-[a-zA-Z]*r?n[a-zA-Z]*(\s|$)`)
	g := NewGuard(policy, "/workspace", nil)

	cases := []string{
		`sed -n '340,430p' internal/tui/app.go`,
		`grep -n "pattern" internal/tui/app.go`,
		`grep -rn "pattern" internal/tui`,
	}
	for _, command := range cases {
		evt := &hooks.Event{
			Type:  hooks.EventToolCallBefore,
			Name:  "shell",
			Input: map[string]any{"command": command},
		}
		err := g.Before(context.Background(), evt)
		if err == nil {
			t.Errorf("expected %q to be denied by never_allow", command)
			continue
		}
		if !strings.Contains(err.Error(), "never_allow") {
			t.Errorf("error for %q = %v, want never_allow in the message", command, err)
		}
	}
}

func TestGuard_Shell_NeverAllowBlocksPipelinedUses(t *testing.T) {
	policy := defaultTestPolicy()
	policy.neverAllow = compileTestPatterns(t, `^sed\s+-n\s`, `^grep\s+-[a-zA-Z]*r?n[a-zA-Z]*(\s|$)`)
	g := NewGuard(policy, "/workspace", nil)

	cases := []string{
		`go test ./... 2>&1 | grep -n FAIL`,
	}
	for _, command := range cases {
		evt := &hooks.Event{
			Type:  hooks.EventToolCallBefore,
			Name:  "shell",
			Input: map[string]any{"command": command},
		}
		if err := g.Before(context.Background(), evt); err == nil {
			t.Errorf("expected %q to be blocked by never_allow", command)
		}
	}
}

func compileTestPatterns(t *testing.T, patterns ...string) []*regexp.Regexp {
	t.Helper()
	compiled, err := compilePatterns("test", patterns)
	if err != nil {
		t.Fatalf("compilePatterns: %v", err)
	}
	return compiled
}

func TestGuard_Shell_DeniedPipeToShell(t *testing.T) {
	// "curl | sh" as a literal substring pattern won't match a command that
	// interposes a URL (e.g. "curl http://x | sh"), since the enforcement is a
	// straightforward strings.Contains substring match on each configured
	// pattern (not a general pipeline parser). A policy aiming to catch any
	// "pipe output to a shell" attempt configures a broader "| sh" pattern
	// alongside the literal "curl | sh" / "wget | sh" entries.
	policy := defaultTestPolicy()
	policy.DeniedPatterns = append(policy.DeniedPatterns, "| sh")
	g := NewGuard(policy, "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "shell_auto",
		Input: map[string]any{"command": "curl http://x | sh"},
	}
	if err := g.Before(context.Background(), evt); err == nil {
		t.Fatal("expected 'curl http://x | sh' to be blocked, got nil error")
	}
}

func TestGuard_UnknownTool_AlwaysAllowed(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventToolCallBefore,
		Name:  "graph_query",
		Input: map[string]any{"path": ".env", "command": "sudo rm -rf /"},
	}
	if err := g.Before(context.Background(), evt); err != nil {
		t.Fatalf("expected unknown tool graph_query to always be allowed, got: %v", err)
	}
}

func TestGuard_NonToolCallEvent_NoOp(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	evt := &hooks.Event{
		Type:  hooks.EventModelCallBefore,
		Name:  "shell",
		Input: map[string]any{"command": "sudo rm -rf /"},
	}
	if err := g.Before(context.Background(), evt); err != nil {
		t.Fatalf("expected non-tool-call event to be a no-op, got: %v", err)
	}
}

func TestGuard_After_AlwaysNil(t *testing.T) {
	g := NewGuard(defaultTestPolicy(), "/workspace", nil)
	if err := g.After(context.Background(), &hooks.Event{Type: hooks.EventToolCallAfter}); err != nil {
		t.Fatalf("After should always return nil, got: %v", err)
	}
}

func TestMatchesAnyGlob(t *testing.T) {
	patterns := defaultTestPolicy().DeniedPaths

	cases := []struct {
		path string
		want bool
	}{
		{".env", true},
		{".env.local", true},
		{"/workspace/.env", true},
		{"id_rsa.pem", true},
		{"/workspace/certs/server.pem", true},
		{"config.key", true},
		{"credentials.json", true},
		{"/workspace/secrets/db.json", true},
		{"internal/foo.go", false},
		{"README.md", false},
	}

	for _, c := range cases {
		if got := matchesAnyGlob(patterns, c.path); got != c.want {
			t.Errorf("matchesAnyGlob(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

// TestEmbeddedSecurityPolicy_LoadsAndAllowsNormalShell guards the shipped
// internal/defaults/security.yaml: it must parse, hard-block only destructive
// never_allow shapes, and leave ordinary agent shell (build/test/git, plus
// common inspect commands) to the approval flow rather than a hard deny.
func TestEmbeddedSecurityPolicy_LoadsAndAllowsNormalShell(t *testing.T) {
	data, err := defaults.FS.ReadFile("security.yaml")
	if err != nil {
		t.Fatalf("read embedded security.yaml: %v", err)
	}
	policy, err := LoadPolicy(data)
	if err != nil {
		t.Fatalf("LoadPolicy(embedded security.yaml): %v", err)
	}
	g := NewGuard(policy, "/workspace", nil)

	blocked := []string{
		"sudo true",
		"rm -rf /",
	}
	for _, command := range blocked {
		evt := &hooks.Event{Type: hooks.EventToolCallBefore, Name: "shell", Input: map[string]any{"command": command}}
		if err := g.Before(context.Background(), evt); err == nil {
			t.Errorf("expected shipped policy to block %q", command)
		}
	}

	allowed := []string{
		"go test ./...",
		"go test ./... 2>&1 | grep -n FAIL",
		"make test",
		"git status",
		`sed -n '340,430p' internal/tui/app.go`,
		`grep -n "pattern" internal/tui/app.go`,
		`grep -rn "pattern" internal/tui`,
	}
	for _, command := range allowed {
		evt := &hooks.Event{Type: hooks.EventToolCallBefore, Name: "shell", Input: map[string]any{"command": command}}
		if err := g.Before(context.Background(), evt); err != nil {
			t.Errorf("expected shipped policy to allow %q, got: %v", command, err)
		}
	}
}

func TestPolicyRefusesShellCommand(t *testing.T) {
	policy := &Policy{}
	policy.neverAllow = compileTestPatterns(t, `^go\s+test(\s|$)`)
	for command, want := range map[string]bool{
		"go test ./...":                    true,
		"cd services/api && go test ./...": true,
		"go vet ./...":                     false,
		"git diff --stat":                  false,
	} {
		if got := policy.RefusesShellCommand(command); got != want {
			t.Errorf("RefusesShellCommand(%q) = %v, want %v", command, got, want)
		}
	}
	var none *Policy
	if none.RefusesShellCommand("go test ./...") {
		t.Error("nil policy refused a command")
	}
}
