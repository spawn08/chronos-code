package security

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

func TestWindowsSyntaxRequiresApproval(t *testing.T) {
	for _, command := range []string{
		`go test (Get-Date)`, `go test ${env:HOME}`, `go test @args`, `go test %TEMP%`,
		`go test ^& echo`, `go test !PATH!`, "go test `; Write-Output x", `go test '\& echo foo'`,
		`go test .\; echo x`, `go test { Write-Output x }`, `cmd.exe /c dir`, `PWSH -c dir`,
	} {
		var a shellAnalysis
		a.includeWindowsSyntax(command)
		if !a.ambiguous {
			t.Errorf("accepted %q as a simple command", command)
		}
	}
	for _, command := range []string{`go test ./...`, `go test .\pkg`, `git status`} {
		var a shellAnalysis
		a.includeWindowsSyntax(command)
		if a.ambiguous {
			t.Errorf("misclassified %q", command)
		}
	}
}

func TestWindowsSyntaxExposesDeniedSegments(t *testing.T) {
	deny := []*regexp.Regexp{regexp.MustCompile(`(?i)^blocked\s+arg$`)}
	for _, command := range []string{
		`go test (blocked arg)`, `go test .\; BLOCKED arg`, `go test @('blocked' arg)`,
		`go test | ForEach-Object { blocked arg }`, `cmd.exe /D /S /C "bl^ocked arg"`, `cmd /c"blocked arg"`,
		`pwsh.exe -NoProfile -Command "blocked arg"`, `& 'C:\tools\Blocked.exe' arg`,
		"go test; bl`ocked arg", `Invoke-Expression 'blocked arg'`, `echo 'abc & blocked arg'`,
	} {
		var a shellAnalysis
		a.includeWindowsSyntax(command)
		found := false
		for _, segment := range a.segments {
			found = found || matchesAnyRegex(deny, segment)
		}
		if !found {
			t.Errorf("denied segment missed in %q: %q", command, a.segments)
		}
	}
}

func TestWindowsHookPlaceholders(t *testing.T) {
	const value = "héllo \"'` ’ $(bad)\r\n & echo bad >file %TEMP%"
	for _, shell := range []string{"cmd", "pwsh", "powershell"} {
		command := "echo {{user_message}}"
		got, err := expandWindowsTemplate(shell, command, map[string]any{"user_message": value}, hookPlaceholder.FindAllStringSubmatchIndex(command, -1))
		if shell == "cmd" {
			if !errors.Is(err, ErrHookTemplate) {
				t.Errorf("unsafe cmd template: %q, %v", got, err)
			}
		} else if err != nil || strings.Contains(got, "bad") || !strings.Contains(got, "FromBase64String") {
			t.Errorf("%s: %q, %v", shell, got, err)
		}
	}
}
