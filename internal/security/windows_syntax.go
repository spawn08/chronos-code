package security

import (
	"regexp"
	"strings"
)

// Only literal, simple arguments can participate in automatic approval. In
// particular, cmd treats single quotes as data, PowerShell treats backslash
// as data, and either can expand variables or evaluate nested commands.
var simpleWindowsCommand = regexp.MustCompile(`^[a-zA-Z0-9._:/\\ -]*$`)

// cmd permits /c immediately followed by a quoted payload. Retain the
// command boundary before removing quoting and literal escapes.
var cmdPayload = regexp.MustCompile(`(?i)(/[ck])"`)

var windowsEscapes = strings.NewReplacer(
	"`\r\n", "", "`\n", "", "^\r\n", "", "^\n", "",
	"^", "", "`", "", `"`, "", "'", "", "‘", "", "’", "", "“", "", "”", "",
)

// includeWindowsSyntax is an additional conservative denial scan, not a
// substitute for the original segments. Treat possible separators even in
// quotes as boundaries; the two Windows dialects disagree on quoting.
func (a *shellAnalysis) includeWindowsSyntax(command string) {
	if !simpleWindowsCommand.MatchString(command) {
		a.ambiguous = true
	}
	literal := windowsEscapes.Replace(cmdPayload.ReplaceAllString(command, "$1 "))
	for _, part := range strings.FieldsFunc(literal, func(r rune) bool {
		return strings.ContainsRune("\r\n;|&<>(){}", r)
	}) {
		segment := strings.TrimSpace(part)
		// Inspect shell wrappers as well as their literal command payloads.
		for depth := 0; segment != "" && depth < 8; depth++ {
			segment = strings.TrimSpace(strings.TrimLeft(segment, "@"))
			fields := strings.Fields(segment)
			if len(fields) == 0 {
				break
			}
			name := filepathBase(fields[0])
			if strings.HasSuffix(strings.ToLower(name), ".exe") {
				name = name[:len(name)-4]
			}
			rest := strings.TrimSpace(segment[len(fields[0]):])
			a.segments = append(a.segments, segment, strings.TrimSpace(name+" "+rest))
			switch strings.ToLower(name) {
			case ".", "call", "iex", "invoke-expression":
				a.ambiguous = true
				segment = rest
			case "cmd", "powershell", "pwsh":
				a.ambiguous = true
				segment = ""
				for _, flag := range fields[1:] {
					rest = strings.TrimSpace(rest[len(flag):])
					switch strings.ToLower(flag) {
					case "/c", "/k", "-c", "-command", "-commandwithargs":
						segment = rest
					}
					if segment != "" {
						break
					}
				}
			default:
				segment = ""
			}
		}
	}
}
