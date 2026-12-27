package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spawn08/chronos/engine/model"

	"github.com/spawn08/chronos-code/internal/budget"
	"github.com/spawn08/chronos-code/internal/config"
)

func TestCostNoticeCrossings(t *testing.T) {
	m := newTestAppModelWith(t, func(c *config.Config) { c.Session.CostNoticeUSD = 25 })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	for _, tc := range []struct {
		cost budget.SessionCost
		want string
	}{
		{budget.SessionCost{SpentMicrodollars: 24_999_999, ReservedMicrodollars: 100}, ""},
		{budget.SessionCost{SpentMicrodollars: 25_000_000}, "$25.0000"},
		{budget.SessionCost{SpentMicrodollars: 26_000_000}, ""},
		{budget.SessionCost{SpentMicrodollars: 78_000_000, UnpricedCalls: 1}, "≥$78.0000"},
		{budget.SessionCost{SpentMicrodollars: 78_000_000}, ""},
		{budget.SessionCost{SpentMicrodollars: 100_000_000, HistoryIncomplete: true}, "≥$100.0000"},
	} {
		before := len(m.blocks)
		m.showCostNotice(tc.cost)
		if tc.want == "" {
			if len(m.blocks) != before {
				t.Fatalf("unexpected notice for %+v", tc.cost)
			}
		} else if len(m.blocks) != before+1 || !strings.Contains(m.blocks[before], tc.want) {
			t.Fatalf("wanted one notice for %s, got %v", tc.want, m.blocks[before:])
		}
	}
}

func TestCostNoticeDisabled(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	if m.showCostNotice(budget.SessionCost{SpentMicrodollars: 50_000_000}) {
		t.Fatal("zero interval emitted a notice")
	}
}

func TestCostNoticesStayInDisplayedSession(t *testing.T) {
	m := newTestAppModelWith(t, func(c *config.Config) { c.Session.CostNoticeUSD = 0.005 })
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	id := m.orch.CurrentSessionID()
	p := &attachmentProvider{requests: make(chan *model.ChatRequest, 4), usage: model.Usage{CompletionTokens: 10_000}}
	m.orch.ActiveAgent().Model = p
	const notice = "Session cost:"
	count := func() int { return strings.Count(ansi.Strip(m.renderTranscript()), notice) }
	for i, prefix := range []string{"", "almost "} {
		m.sending = true
		m.appendTurnActivity("working")
		done := m.sendCmd(m.ctx, m.turnID, "hello")().(chatDoneMsg)
		if done.err != nil {
			t.Fatal(done.err)
		}
		// The first crossing is visible mid-turn. The second must wait
		// for completion rather than split the response in progress.
		m.appendTurnText(prefix)
		m.Update(operationalSnapshotMsg{})
		if count() != 1 || !m.sending {
			t.Fatalf("unexpected live turn %d: %s", i, m.renderTranscript())
		}
		m.Update(done)
		if count() != i+1 || m.lastAssistantText != prefix+"done" || len(m.history.entries) != 0 {
			t.Fatalf("unexpected turn %d: %s", i, m.renderTranscript())
		}
		if len(p.requests) != 1 {
			t.Fatalf("model calls this turn = %d, want 1", len(p.requests))
		}
		for _, msg := range (<-p.requests).Messages {
			if strings.Contains(msg.Content, notice) {
				t.Fatal("notice sent to model")
			}
		}
	}
	m.handleSubmit("/clear")
	if !m.showCostNotice(budget.SessionCost{SpentMicrodollars: 5000}) {
		t.Fatal("new session inherited old threshold")
	}
	m.handleSubmit("/resume " + id)
	m.Update(operationalSnapshotMsg{})
	if count() != 0 || m.orch.CurrentSessionID() != id {
		t.Fatal("resume restored or replayed notices")
	}
	if !m.showCostNotice(budget.SessionCost{SpentMicrodollars: 15_000}) {
		t.Fatal("missing next crossing after resume")
	}
}
