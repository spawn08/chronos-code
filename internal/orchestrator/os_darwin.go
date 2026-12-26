package orchestrator

import "golang.org/x/sys/unix"

func platformVersion() string {
	version, _ := unix.Sysctl("kern.osproductversion")
	return "macOS " + version
}
