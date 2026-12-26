//go:build !linux && !darwin && !windows

package orchestrator

import "runtime"

func platformVersion() string { return runtime.GOOS }
