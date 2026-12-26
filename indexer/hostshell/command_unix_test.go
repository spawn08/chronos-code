//go:build unix

package hostshell

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestUnixHostShell(t *testing.T) {
	if Name() != "sh" || !strings.Contains(Guidance(), "POSIX") || HookCommand(":").Path != "/bin/sh" {
		t.Fatal("unexpected Unix shell selection")
	}
	cmd := Command(`printf '%s' 'test $HOME "世界"'; printf err >&2; exit 7`)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run(t.Context())
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 || out.String() != `test $HOME "世界"` || stderr.String() != "err" {
		t.Fatalf("stdout=%q stderr=%q err=%v", out.String(), stderr.String(), err)
	}
}

func TestUnixCancelKillsChildHoldingPipe(t *testing.T) {
	// The parent shell exits first. Killing just the shell would leave the
	// output pipe open until sleep exits or WaitDelay expires.
	cmd := Command("sleep 5 & echo started")
	cmd.WaitDelay = 3 * time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := cmd.Run(ctx); !errors.Is(err, context.DeadlineExceeded) || out.String() != "started\n" || time.Since(start) > 2*time.Second {
		t.Fatalf("output=%q err=%v elapsed=%v", out.String(), err, time.Since(start))
	}
}
