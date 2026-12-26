// Package hostshell runs noninteractive commands in the native host shell.
// Container commands have their own shell and must not use this package.
package hostshell

import (
	"context"
	"errors"
	"os/exec"
	"sync"
)

// Cmd owns a process tree. Use Run, or pair a successful Start with Wait.
type Cmd struct {
	*exec.Cmd
	tree     processTree
	finished sync.Once
}

// Start starts the shell under process-tree management.
func (c *Cmd) Start() error { return c.tree.start(c.Cmd) }

// Kill stops the entire tree. It may race with Wait or another Kill.
func (c *Cmd) Kill() {
	c.finished.Do(func() { c.tree.kill(c.Cmd) })
}

// Wait collects the shell's exit status and releases process-tree resources.
func (c *Cmd) Wait() error {
	err := c.Cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		// A descendant kept a pipe open past the post-exit grace period.
		c.Kill()
	}
	c.finished.Do(c.tree.close)
	return err
}

// Run stops the tree on cancellation, including when a child still holds an
// output pipe after its parent exits. A nonzero exit returns *exec.ExitError.
func (c *Cmd) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, c.Kill)
	defer stop()
	err := c.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
