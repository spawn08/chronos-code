package hostshell

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

type shell struct {
	name, path string
}

// Resolve once: descriptions, hook expansion, approval and execution must
// agree on the dialect. Never accept an implicit current-directory hit or
// a PATHEXT script in place of an executable.
var native = sync.OnceValue(func() shell {
	for _, name := range []string{"pwsh", "powershell"} {
		path, err := exec.LookPath(name + ".exe")
		if err == nil && filepath.IsAbs(path) && strings.EqualFold(filepath.Base(path), name+".exe") && directExecutable(path) {
			return shell{name, path}
		}
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return shell{name: "cmd"} // fail closed at Start
	}
	return shell{"cmd", filepath.Join(dir, "cmd.exe")}
})

// App execution aliases can launch the real interpreter outside the job.
// Reject those aliases but keep ordinary executable links eligible.
func directExecutable(path string) bool {
	const appExecLink = 0x8000001b // IO_REPARSE_TAG_APPEXECLINK
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	var info windows.Win32finddata
	find, err := windows.FindFirstFile(name, &info)
	if err != nil {
		return false
	}
	_ = windows.FindClose(find)
	return info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || info.Reserved0 != appExecLink
}

// Name returns the command language used by the workspace shell.
func Name() string { return native().name }

// Guidance describes the host shell's syntax for tool callers.
func Guidance() string {
	switch Name() {
	case "cmd":
		return "Use cmd.exe syntax, double quotes and %VAR%, not PowerShell or POSIX sh."
	case "powershell":
		return "Use Windows PowerShell syntax, $env:VAR and ; (not && or POSIX sh)."
	default:
		return "Use PowerShell (pwsh) syntax, $env:VAR and single-quoted literal paths, not POSIX sh."
	}
}

// Command prepares a noninteractive host command.
func Command(script string) *Cmd { return native().command(script) }

// HookCommand uses the same dialect as the workspace shell on Windows.
func HookCommand(script string) *Cmd { return Command(script) }

// Use $? immediately after the script: a successful cmdlet must not inherit
// the stale LASTEXITCODE of an earlier native program. Explicit exit works
// normally, and a PowerShell error must not look like a successful run.
const psSetup = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$OutputEncoding = [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
`
const psStatus = `
if (!$?) { if ($LASTEXITCODE) { exit $LASTEXITCODE }; exit 1 }
`

func (s shell) command(script string) *Cmd {
	// Isolate code-page changes from the terminal and other concurrent jobs.
	attr := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE | windows.CREATE_SUSPENDED, HideWindow: true}
	var cmd *exec.Cmd
	if s.name == "cmd" {
		// cmd caches the code page for redirected built-ins like echo. Start
		// the script interpreter only after chcp sets UTF-8 on its console.
		// Delayed expansion inserts the script after the outer cmd has parsed
		// metacharacters, so only the inner cmd interprets the script.
		cmd = exec.Command(s.path)
		cmd.Env = append(cmd.Environ(), "CHRONOS_CMD_SCRIPT="+script)
		chcp := filepath.Join(filepath.Dir(s.path), "chcp.com")
		prefix := `"` + s.path + `" /d /v:off /s /c "set "CHRONOS_CMD_SCRIPT=" & `
		attr.CmdLine = `cmd.exe /d /v:on /s /c ""` + chcp + `" 65001 >nul && ` + prefix + `!CHRONOS_CMD_SCRIPT!""`
		if len(utf16.Encode([]rune(prefix+script+`"`))) > 8191 {
			cmd.Err = fmt.Errorf("cmd command exceeds 8191 characters")
		}
	} else {
		// EncodedCommand is UTF-16LE on both Windows PowerShell and pwsh.
		units := utf16.Encode([]rune(psSetup + script + psStatus))
		data := make([]byte, 2*len(units))
		for i, u := range units {
			binary.LittleEndian.PutUint16(data[2*i:], u)
		}
		cmd = exec.Command(s.path, "-NoLogo", "-NoProfile", "-NonInteractive", "-OutputFormat", "Text", "-EncodedCommand", base64.StdEncoding.EncodeToString(data))
	}
	if strings.ContainsRune(script, 0) {
		cmd.Err = fmt.Errorf("host command contains NUL")
	}
	cmd.SysProcAttr = attr
	cmd.Env = append(cmd.Environ(), "NoDefaultCurrentDirectoryInExePath=1")
	cmd.WaitDelay = 2 * time.Second
	return &Cmd{Cmd: cmd}
}
