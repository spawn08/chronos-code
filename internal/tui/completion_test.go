package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spawn08/chronos/engine/model"
	chronosstream "github.com/spawn08/chronos/engine/stream"

	"github.com/spawn08/chronos-code/internal/execution"
	"github.com/spawn08/chronos-code/internal/orchestrator"
	"github.com/spawn08/chronos-code/internal/verification"
)

func TestStreamCompletionRetainsFinalTextAndReportsTruncation(t *testing.T) {
	for _, reason := range []model.StopReason{model.StopReasonEnd, model.StopReasonMaxTokens, model.StopReasonFilter} {
		t.Run(string(reason), func(t *testing.T) {
			m := newTestAppModel(t)
			m.sending = true
			ch := make(chan *model.ChatResponse)
			m.handleStreamDelta(streamDeltaMsg{ctx: m.ctx, ch: ch, resp: &model.ChatResponse{Content: "partial ", Delta: true}})
			m.handleStreamDelta(streamDeltaMsg{ctx: m.ctx, ch: ch, resp: &model.ChatResponse{
				Content: "partial ending", StopReason: reason, Usage: model.Usage{CompletionTokens: 12},
			}})
			if !m.sending {
				t.Fatal("final metadata must be drained before finalizing the turn")
			}
			m.Update(streamDoneMsg{})
			if m.sending || m.lastAssistantText != "partial ending" || m.lastKnownUsage.CompletionTokens != 12 {
				t.Fatalf("completion lost text/usage: sending=%v text=%q usage=%+v", m.sending, m.lastAssistantText, m.lastKnownUsage)
			}
			if reason == model.StopReasonEnd {
				if m.lastTurnErr != nil {
					t.Fatal(m.lastTurnErr)
				}
			} else if m.lastTurnErr == nil || !strings.Contains(strings.Join(m.blocks, "\n"), "response incomplete") {
				t.Fatalf("truncation was not visible: %v", m.lastTurnErr)
			}
		})
	}
}

func TestStreamEarlyCloseAndErrorPreservePartialResponse(t *testing.T) {
	for _, failure := range []error{nil, fmt.Errorf("connection lost")} {
		m := newTestAppModel(t)
		m.sending = true
		m.lastAssistantText = "old answer"
		m.handleStreamDelta(streamDeltaMsg{ctx: m.ctx, resp: nil})
		m.handleStreamDelta(streamDeltaMsg{ctx: m.ctx, resp: &model.ChatResponse{Content: "new partial answer", Delta: true, Err: failure}})
		if failure == nil {
			m.Update(streamDoneMsg{})
			if !errors.Is(m.lastTurnErr, io.ErrUnexpectedEOF) {
				t.Fatalf("early close error = %v", m.lastTurnErr)
			}
		} else if !errors.Is(m.lastTurnErr, failure) {
			t.Fatalf("stream error = %v", m.lastTurnErr)
		}
		if m.lastAssistantText != "new partial answer" {
			t.Fatalf("copy retained wrong answer: %q", m.lastAssistantText)
		}
	}
}

func TestBlockingResponseReportsOutputLimit(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	m.Update(chatDoneMsg{resp: &model.ChatResponse{Content: "partial answer", StopReason: model.StopReasonMaxTokens}})
	if m.lastTurnErr == nil || !strings.Contains(m.lastTurnErr.Error(), "output token limit") || m.lastAssistantText != "partial answer" {
		t.Fatalf("blocking completion = %q, %v", m.lastAssistantText, m.lastTurnErr)
	}
}

func TestClosedStreamRetainsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan *model.ChatResponse)
	close(ch)
	cancel()
	msg := listenStream(ctx, 7, ch, nil)().(streamDoneMsg)
	if msg.turnID != 7 || !errors.Is(msg.err, context.Canceled) {
		t.Fatalf("completion = %+v", msg)
	}
}

func TestFollowingOutputSurvivesResizeAndComposerGrowth(t *testing.T) {
	m := newTestAppModel(t)
	m.followOutput = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	m.appendSystem(strings.Repeat("long transcript line\n", 100))
	m.refreshViewport()
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	if !m.viewport.AtBottom() {
		t.Fatal("resize hid the end of the response while following")
	}
	m.input.SetValue("one\ntwo\nthree")
	m.resizeViewport()
	if !m.viewport.AtBottom() {
		t.Fatal("growing composer hid the end of the response while following")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.followOutput {
		t.Fatal("page up did not detach output")
	}
	m.handleSubmit("next question")
	if !m.followOutput || !m.viewport.AtBottom() {
		t.Fatal("new question did not resume following output")
	}
	m.finalizeTurn(context.Canceled)
}

func TestMultilineStatusCannotOverlapComposer(t *testing.T) {
	for _, width := range []int{40, 80, 180} {
		m := newTestAppModel(t)
		m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
		m.statusMsg = "provider failed:\nfirst line\r\nsecond line"
		if got := lipgloss.Height(m.renderStatusBar()); got != 1 {
			t.Fatalf("status height at width %d = %d", width, got)
		}
		if got := lipgloss.Height(m.View().Content); got > 12 {
			t.Fatalf("view height at width %d = %d", width, got)
		}
	}
}

func TestScrolledStatusKeepsResumeHintVisible(t *testing.T) {
	for _, width := range []int{40, 80, 180} {
		m := newTestAppModel(t)
		m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
		m.followOutput = false
		status := ansi.Strip(m.renderStatusBar())
		if !strings.Contains(status, "ctrl+end") {
			t.Fatalf("resume hint hidden at width %d: %s", width, status)
		}
	}
}

func TestTaskReceiptStaysSeparateFromReply(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%t", streaming), func(t *testing.T) {
			m := newTestAppModel(t)
			m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
			m.sending = true
			m.operational.ChangedPaths = []string{"unrelated.go"}
			paths := []string{".", "app.go", "app_test.go", "extra.go"}
			decision := verification.Decision{Allowed: true, Disagreement: true, Obligations: []verification.Obligation{
				{Status: verification.StatusSatisfied}, {Status: verification.StatusStale},
			}}
			const reply = `{"status":"done"}`
			resp := &model.ChatResponse{Content: reply, StopReason: model.StopReasonEnd}
			if streaming {
				m.handleStreamDelta(streamDeltaMsg{resp: &model.ChatResponse{Content: reply[:6], Delta: true}})
				m.handleStreamDelta(streamDeltaMsg{resp: resp})
				if strings.Contains(m.renderTranscript(), "Observed changes") {
					t.Fatal("receipt rendered before terminal completion")
				}
				m.Update(streamDoneMsg{completion: &orchestrator.ExecutionCompletion{
					ChangedPaths: paths, Verification: decision, StopReason: execution.StopSuccess,
				}})
			} else {
				m.Update(chatDoneMsg{resp: resp, result: orchestrator.ExecutionResult{
					ChangedPaths: paths, Verification: decision, StopReason: execution.StopSuccess,
				}})
			}
			m.toggleToolDetails()
			m.Update(tea.WindowSizeMsg{Width: 90, Height: 24})
			for _, got := range []string{ansi.Strip(m.renderTranscript()), m.copyTranscriptText()} {
				for _, want := range []string{reply, "Observed changes: app.go, app_test.go +1 more", "checks satisfied: 1/2", "Review changes: F5"} {
					if strings.Count(got, want) != 1 || strings.Contains(got, "unrelated.go") {
						t.Fatalf("expected %q once, only this task's evidence: %s", want, got)
					}
				}
			}
			if got, _, err := m.copyText("last"); err != nil || got != reply || resp.Content != reply {
				t.Fatalf("receipt contaminated reply: %q, %v", got, err)
			}
		})
	}
}

func TestNoTaskReceiptForReadOnlyOrIncompleteTurn(t *testing.T) {
	for _, reason := range []model.StopReason{model.StopReasonEnd, model.StopReasonMaxTokens} {
		m := newTestAppModel(t)
		m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
		m.sending = true
		m.operational.ChangedPaths = []string{"existing.go"}
		m.handleActivity(activityMsg{event: chronosstream.Event{Type: chronosstream.EventToolResult, Data: map[string]any{"tool": "file_read"}}})
		var result orchestrator.ExecutionResult
		if reason == model.StopReasonMaxTokens {
			result.ChangedPaths = []string{"app.go"}
		}
		m.Update(chatDoneMsg{resp: &model.ChatResponse{Content: "answer", StopReason: reason}, result: result})
		if got := m.renderTranscript(); strings.Contains(got, "Observed changes") || strings.Contains(got, "Review changes:") {
			t.Fatalf("unexpected receipt: %s", got)
		}
	}
}

func TestTaskReceiptRequiresConcreteEvidence(t *testing.T) {
	paths := []string{".", ""}
	if taskChangeReceipt(paths, verification.Decision{}) != "" || turnChangedFiles(nil, paths) {
		t.Fatal("workspace invalidation treated as an observed file change")
	}
	path := strings.Repeat("long/", 30) + "\x1b[31mfile.go\x1b[0m\n"
	got := taskChangeReceipt([]string{path}, verification.Decision{Allowed: true})
	if strings.ContainsAny(got, "\x1b\n") || !strings.HasSuffix(got, "file.go") || ansi.StringWidth(got) > 60 || strings.Contains(got, "checks") {
		t.Fatalf("unsafe or unsupported receipt: %q", got)
	}
}

func TestStreamProgressRemainsVisibleButCopyLastUsesFinalReply(t *testing.T) {
	m := newTestAppModel(t)
	m.sending = true
	send := func(resp *model.ChatResponse) { m.handleStreamDelta(streamDeltaMsg{ctx: m.ctx, resp: resp}) }
	for i, text := range []string{"Checking the parser.", "Found the failing case."} {
		send(&model.ChatResponse{Content: text, Delta: true})
		send(&model.ChatResponse{Delta: true, ToolCalls: []model.ToolCall{{ID: fmt.Sprintf("call-%d", i), Name: "file_read"}}})
	}
	send(&model.ChatResponse{Content: "Fixed the parser.", Delta: true})
	const answer = "Fixed the parser. All tests passed."
	send(&model.ChatResponse{Content: answer, StopReason: model.StopReasonEnd})
	m.Update(streamDoneMsg{})
	got, _, err := m.copyText("last")
	if err != nil || got != answer {
		t.Fatalf("copied %q, err=%v", got, err)
	}
	transcript := ansi.Strip(strings.Join(m.blocks, "\n"))
	for _, part := range []string{"Checking the parser.", "Found the failing case.", answer} {
		if strings.Count(transcript, part) != 1 {
			t.Fatalf("want %q once in %q", part, transcript)
		}
	}
}
