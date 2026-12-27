//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/orchestrator"
)

// syncBuffer lets the test read events while the run is still writing.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func TestRunStreamJSONCancelDuringToolCall(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child.pid")
	command := fmt.Sprintf("sleep 300 & echo $! > %s; wait", marker)
	args, _ := json.Marshal(map[string]string{"command": command})
	orch := newStreamTestOrchestrator(t, fakeToolModel(t, -1, 0, "shell", string(args)).URL)
	orch.SetSkipPermissions(true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- runStreamJSON(ctx, orch, orchestrator.ExecutionRequest{Message: "sleep"}, newStreamEmitter(out), "/work", nil)
	}()

	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(string(out.Bytes()), `"type":"tool"`) || !fileExists(marker) {
		if time.Now().After(deadline) {
			t.Fatalf("tool never started; output:\n%s", out.Bytes())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("run did not stop within 10s of cancellation; output:\n%s", out.Bytes())
	}
	var exit *ExitError
	if !asExitError(err, &exit) || exit.Code != ExitCancelled {
		t.Fatalf("err = %v, want exit code %d", err, ExitCancelled)
	}
	events := decodeStream(t, out.Bytes())
	if err := execution.ValidateEventOrder(events); err != nil {
		t.Fatalf("event order: %v", err)
	}
	var payload errorPayload
	if err := json.Unmarshal(events[len(events)-1].Payload, &payload); err != nil || payload.Status != execution.StatusCancelled {
		t.Fatalf("terminal = %s %+v (%v)", events[len(events)-1].Type, payload, err)
	}
	raw, _ := os.ReadFile(marker)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if pid == 0 {
		t.Fatalf("no child pid recorded: %q", raw)
	}
	for i := 0; i < 100 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("child process %d survived cancellation", pid)
	}
}

func fileExists(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(data)) != ""
}
