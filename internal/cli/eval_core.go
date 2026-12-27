//go:build core

package cli

import "fmt"

const evalHelp = ""

func runEval() error {
	return fmt.Errorf("eval is not included in the core build; use the full chronos-code binary")
}
