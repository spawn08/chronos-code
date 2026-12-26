package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/spawn08/chronos-code/indexer/hostshell"
	"github.com/spawn08/chronos-code/internal/security"
)

// Platform metadata is fixed for this process. The workspace, date and
// sandbox belong to the request, including delegated and resumed requests.
var hostVersion = sync.OnceValue(platformVersion)

// Quote filesystem values as data. In particular, a checkout name must not
// be able to introduce another line or close the environment block.
func contextPath(path string) string {
	b, _ := json.Marshal(path)
	return string(b)
}

func environmentLine(ctx context.Context, root string, languages []string, now time.Time) string {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	repo := gitRoot(root)
	osName := fmt.Sprintf("%s (%s/%s)", strings.TrimSpace(hostVersion()), runtime.GOOS, runtime.GOARCH)
	shell, syntax := hostshell.Name(), hostshell.Guidance()
	if security.UsesContainerShell(ctx) {
		osName, shell, syntax = "Linux container", "/bin/sh", "Use POSIX sh syntax."
		root = "/workspace"
		if repo != "" {
			repo = root
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<environment>\ncwd: %s\nos: %s\nshell: %s (noninteractive; each command starts in cwd). %s\ndate: %s\n", contextPath(root), osName, shell, syntax, now.Format("2006-01-02"))
	if repo != "" {
		fmt.Fprintf(&b, "git repository: %s\n", contextPath(repo))
	} else {
		b.WriteString("git repository: none\n")
	}
	if len(languages) > 0 {
		fmt.Fprintf(&b, "project: %s\n", strings.Join(languages, ", "))
	}
	b.WriteString("</environment>")
	return b.String()
}
