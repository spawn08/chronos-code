package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spawn08/chronos/engine/model"
	"github.com/spawn08/chronos/sdk/agent"

	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/router"
	"github.com/spawn08/chronos-code/internal/verification"
)

// A missing machine-readable receipt isn't a failed check. In advisory mode
// disclose inferred gaps rather than replaying an already completed task.
// Explicit obligations, stale evidence and failed checks still drive repair.
func (o *Orchestrator) reportOnlyPending(req ExecutionRequest, decision verification.Decision) bool {
	if !o.leanContext() || !decision.Allowed || !decision.Disagreement || req.VerificationMode != verification.ModeReport || len(req.VerificationObligations) > 0 || len(decision.Obligations) == 0 {
		return false
	}
	pending := false
	for _, check := range decision.Obligations {
		if check.Status == verification.StatusSatisfied {
			continue
		}
		if check.Status != verification.StatusPending || check.Kind != verification.KindTest {
			return false
		}
		pending = true
	}
	return pending
}

func (o *Orchestrator) repairBlocking(ctx context.Context, a *agent.Agent, sessionID string, request ExecutionRequest, classification router.Classification, runtime *taskRuntime, response *model.ChatResponse) (*model.ChatResponse, verification.Decision, execution.StopReason, error) {
	if response != nil && response.StopReason == model.StopReasonPaused {
		// A no-progress pause awaits the user; repairing would resume it.
		return response, assessRuntimeVerification(request, classification, runtime), pausedStopReason(ctx), nil
	}
	// A refusal is not a completed task, and repairing would re-ask it.
	if filtered(response) {
		return response, assessRuntimeVerification(request, classification, runtime), execution.StopContentFiltered, nil
	}
	_, hasContract := taskContractFromContext(ctx)
	finalText := ""
	if response != nil {
		finalText = response.Content
	}
	if request.DisableRepair || hasContract && !continuationAllowed(ctx, finalText) {
		decision := assessRuntimeVerification(request, classification, runtime)
		if decision.Allowed {
			response = noteUnverifiedResponse(response, decision)
			return response, decision, execution.StopSuccess, nil
		}
		return response, decision, execution.StopVerificationFailed, nil
	}
	gate := &completionGate{}
	response, err := o.nudgeBlocking(ctx, a, sessionID, gate, runtime, response)
	if err != nil {
		return response, verification.Decision{}, execution.StopReasonForError(err), err
	}
	if response != nil && response.StopReason == model.StopReasonPaused {
		return response, assessRuntimeVerification(request, classification, runtime), pausedStopReason(ctx), nil
	}
	if filtered(response) {
		return response, assessRuntimeVerification(request, classification, runtime), execution.StopContentFiltered, nil
	}
	decision := assessRuntimeVerification(request, classification, runtime)
	seen := make(map[string]struct{})
	for decision.Disagreement {
		if o.reportOnlyPending(request, decision) {
			return noteUnverifiedResponse(response, decision), decision, execution.StopSuccess, nil
		}
		if response != nil && hasContract && !continuationAllowed(ctx, response.Content) {
			if decision.Allowed {
				return noteUnverifiedResponse(response, decision), decision, execution.StopSuccess, nil
			}
			return response, decision, execution.StopVerificationFailed, nil
		}
		fingerprint := verificationFailureFingerprint(decision)
		if _, repeated := seen[fingerprint]; repeated {
			if decision.Allowed {
				response = noteUnverifiedResponse(response, decision)
				return response, decision, execution.StopSuccess, nil
			}
			return response, decision, execution.StopRepeatedFailure, nil
		}
		seen[fingerprint] = struct{}{}
		if err := runtime.budget.ConsumeRepairAttempt(); err != nil {
			if request.VerificationMode != verification.ModeEnforce {
				// Report mode is advisory: finish with the gaps listed.
				if response != nil {
					noted := *response
					noted.Content += unverifiedCompletionNote(decision)
					response = &noted
				}
				return response, decision, execution.StopSuccess, nil
			}
			return response, decision, execution.StopBudgetExhausted, err
		}
		repairPrompt := buildRepairPrompt(decision, runtime)
		response, err = o.executeBlockingWithRecovery(ctx, a, sessionID, repairPrompt)
		if err != nil {
			return response, decision, execution.StopReasonForError(err), err
		}
		response, err = o.nudgeBlocking(ctx, a, sessionID, gate, runtime, response)
		if err != nil {
			return response, decision, execution.StopReasonForError(err), err
		}
		decision = assessRuntimeVerification(request, classification, runtime)
		if filtered(response) {
			return response, decision, execution.StopContentFiltered, nil
		}
	}
	return response, decision, execution.StopSuccess, nil
}

// filtered reports whether the provider's safety classifier or content
// filter stopped response.
func filtered(response *model.ChatResponse) bool {
	return response != nil && response.StopReason == model.StopReasonFilter
}

// nudgeBlocking sends the model back to work while the completion gate finds
// the turn unfinished, joining each reply to the visible response.
func (o *Orchestrator) nudgeBlocking(ctx context.Context, a *agent.Agent, sessionID string, gate *completionGate, runtime *taskRuntime, response *model.ChatResponse) (*model.ChatResponse, error) {
	for response != nil {
		nudge := o.completionNudge(ctx, a, sessionID, gate, response.StopReason, response.Content, runtime.toolCallCount())
		if nudge == "" {
			return response, nil
		}
		next, err := o.executeBlockingWithRecovery(ctx, a, sessionID, nudge)
		if err != nil {
			return response, err
		}
		if next == nil {
			return response, nil
		}
		joined := *next
		if !o.leanContext() {
			joined.Content = strings.TrimSpace(response.Content + "\n\n" + next.Content)
		}
		response = &joined
	}
	return response, nil
}

func buildRepairPrompt(decision verification.Decision, runtime *taskRuntime) string {
	lines := []string{taskContractDigest(runtime.observationContext()), "Verification did not support completion. Repair only the unmet obligations below; do not replay the original task or repeat completed side effects.",
		"If a requested deliverable is still missing or incomplete, finish it first, then run the checks."}
	paths := make(map[string]struct{})
	for _, obligation := range decision.Obligations {
		for _, path := range obligation.Paths {
			paths[path] = struct{}{}
		}
	}
	changed := make([]string, 0, len(paths))
	for path := range paths {
		changed = append(changed, path)
	}
	sort.Strings(changed)
	for _, obligation := range decision.Obligations {
		if obligation.Status == verification.StatusSatisfied {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s status=%s: %s", obligation.ID, obligation.Status, obligationAction(obligation, changed)))
	}
	lines = append(lines, "Prefer a separate command for each check, without pipes. An all-&& success chain is supported; a check piped into another command does not prove its exit status. Run checks after the final source change; a later change of the affected inputs makes them stale.")
	if len(changed) > 0 {
		lines = append(lines, "Changed paths: "+strings.Join(changed, ", "))
	}
	lines = append(lines, runtime.claimsDigest()...)
	snapshot := runtime.budget.Snapshot()
	lines = append(lines, fmt.Sprintf("Remaining limits: repairs=%s model_calls=%s tool_calls=%s tokens=%s cost_microdollars=%s",
		remainingLabel(int64(snapshot.Limits.RepairAttempts), int64(snapshot.RepairAttempts)),
		remainingLabel(int64(snapshot.Limits.ModelCalls), int64(snapshot.ModelCalls)),
		remainingLabel(int64(snapshot.Limits.ToolCalls), int64(snapshot.ToolCalls)),
		remainingLabel(snapshot.Limits.Tokens, snapshot.Tokens),
		remainingLabel(snapshot.Limits.CostMicrodollars, snapshot.CostMicrodollars)))
	return strings.Join(lines, "\n")
}

// remainingLabel renders a limit for the model. A non-positive limit is
// unlimited; printing it as 0 made the model stop, believing no calls remained.
func remainingLabel(limit, used int64) string {
	if limit <= 0 {
		return "unlimited"
	}
	return fmt.Sprintf("%d", remainingInt64(limit, used))
}

// unverifiedCompletionNote lists the checks without current passing evidence
// when report mode completes after its repair allowance.
func unverifiedCompletionNote(decision verification.Decision) string {
	var gaps []string
	for _, obligation := range decision.Obligations {
		if obligation.Status != verification.StatusSatisfied {
			gaps = append(gaps, fmt.Sprintf("%s (%s)", obligation.ID, obligation.Status))
		}
	}
	return "\n\nNote: completed without current verification evidence for: " + strings.Join(gaps, ", ") + "."
}

// obligationAction tells the model which command satisfies an obligation.
func obligationAction(obligation verification.Obligation, changed []string) string {
	if obligation.Kind == verification.KindQuiescence {
		return fmt.Sprintf("await the existing shell %s with `await_shell`, then rerun checks affected by its final writes", strings.TrimPrefix(obligation.ID, "background:"))
	}
	if obligation.Command != "" {
		return fmt.Sprintf("run `%s`", obligation.Command)
	}
	switch obligation.Kind {
	case verification.KindTest:
		return "run the project's tests, for example " + testCommandHint(changed)
	case verification.KindDiff:
		return "run `git diff --stat` to review the final change"
	case verification.KindBuild:
		return "run the project's build command"
	case verification.KindDiagnostics:
		return "run the project's linter or vet command"
	}
	return "run the matching check"
}

func testCommandHint(changed []string) string {
	commands := testCommandCandidates(changed)
	for i, command := range commands {
		commands[i] = "`" + command + "`"
	}
	if len(commands) == 1 {
		return commands[0]
	}
	return strings.Join(commands[:len(commands)-1], ", ") + ", or " + commands[len(commands)-1]
}

// testCommandCandidates lists the test commands suggested for changed paths:
// the first recognized language's command, or common commands otherwise.
func testCommandCandidates(changed []string) []string {
	for _, path := range changed {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".go":
			return []string{"go test ./..."}
		case ".py":
			return []string{"pytest"}
		case ".rs":
			return []string{"cargo test"}
		case ".js", ".jsx", ".ts", ".tsx":
			return []string{"npm test"}
		case ".java", ".kt":
			return []string{"mvn test"}
		}
	}
	return []string{"go test ./...", "npm test", "pytest", "cargo test"}
}

// obligationRefused reports whether every command that could satisfy the
// obligation is refused. A test obligation without a command counts as
// refused only when all of its suggested test commands are.
func obligationRefused(obligation verification.Obligation, refused func(string) bool) bool {
	if obligation.Command != "" {
		return refused(obligation.Command)
	}
	if obligation.Kind != verification.KindTest {
		return false
	}
	for _, command := range testCommandCandidates(obligation.Paths) {
		if !refused(command) {
			return false
		}
	}
	return true
}

func verificationFailureFingerprint(decision verification.Decision) string {
	parts := make([]string, 0, len(decision.Obligations))
	for _, obligation := range decision.Obligations {
		if obligation.Status != verification.StatusSatisfied {
			parts = append(parts, obligation.ID+":"+string(obligation.Status))
		}
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

func remainingInt64(limit, used int64) int64 {
	if limit <= 0 {
		return 0
	}
	if used >= limit {
		return 0
	}
	return limit - used
}

func noteUnverifiedResponse(response *model.ChatResponse, decision verification.Decision) *model.ChatResponse {
	if response == nil || !decision.Disagreement {
		return response
	}
	noted := *response
	noted.Content += unverifiedCompletionNote(decision)
	return &noted
}
