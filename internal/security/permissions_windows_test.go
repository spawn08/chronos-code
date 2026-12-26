package security

import "testing"

func TestWindowsHostShellPolicy(t *testing.T) {
	policy, err := LoadPolicy([]byte(`
shell:
  allowed_commands: [go, git]
  auto_allow: ['^go test']
  confirm: ['^git push']
  never_allow: ['^Remove-Item\s', '^blocked\s']
  denied_patterns: ['refused']
`))
	if err != nil {
		t.Fatal(err)
	}
	checker := NewPermissionChecker(policy, t.TempDir())
	for script, want := range map[string]Decision{
		`go test ./...`:                    Auto,
		`GO TEST ./...`:                    Confirm,
		`git PUSH origin`:                  Confirm,
		`go test .\; git push`:             Confirm,
		`go test (Write-Output x)`:         Confirm,
		`go test %VAR%`:                    Confirm,
		`go test (remove-ITEM file)`:       Deny,
		`go test .\; blocked arg`:          Deny,
		`go test; & "BLOCKED.EXE" arg`:     Deny,
		`cmd /c "blocked arg"`:             Deny,
		`pwsh -Command 'remove-item file'`: Deny,
		`go test re^fused`:                 Deny,
	} {
		args := map[string]any{"command": script}
		if got := checker.Check("shell", args, true); got != want {
			t.Errorf("%q: got %v, want %v", script, got, want)
		}
		if want == Deny && checker.guard.checkShellArgs(args, false) == nil {
			t.Errorf("guard allowed %q", script)
		}
		if want != Auto && checker.Check("shell_auto", args, true) == Auto {
			t.Errorf("automatic shell allowed %q", script)
		}
	}
	if !policy.RefusesShellCommand(`go test; & 'REMOVE-ITEM' file`) {
		t.Error("never_allow missed a case-insensitive invocation")
	}
}
