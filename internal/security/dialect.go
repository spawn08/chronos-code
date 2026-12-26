package security

import "context"

// UsesContainerShell lets prompt and schema builders describe the same
// interpreter as the execution handler without exposing sandbox settings.
func UsesContainerShell(ctx context.Context) bool {
	_, mandatory := mandatorySandbox(ctx)
	return mandatory
}
