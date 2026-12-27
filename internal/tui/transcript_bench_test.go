package tui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func BenchmarkTranscriptDragFrame(b *testing.B) {
	for _, rows := range []int{30, 3000} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			m := newTestAppModel(b)
			m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
			m.appendSystem(strings.Repeat("a typical transcript line containing text, Unicode 界 and a path to docs/guide.md\n", rows-1) + "last row")
			m.refreshViewportNow()
			v, top := m.selectionViewport()
			if v == nil {
				b.Fatal("missing transcript")
			}
			m.viewport.GotoBottom()
			m.pressTranscript(top+2, 2)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.dragTranscript(top+4, 15+i%12)
				_ = m.View()
			}
		})
	}
}

func BenchmarkTranscriptClick(b *testing.B) {
	for _, rows := range []int{30, 3000} {
		b.Run(fmt.Sprint(rows), func(b *testing.B) {
			m := newTestAppModel(b)
			m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
			m.appendSystem(strings.Repeat("a typical transcript line containing text, Unicode 界 and a path to docs/guide.md\n", rows))
			m.refreshViewportNow()
			_, top := m.selectionViewport()
			m.viewport.GotoBottom()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				x := 6 + i%2
				m.pressTranscript(top+2, x)
				_ = m.clickedDocument(top+2, x)
				m.releaseTranscriptAt(top+2, x)
			}
		})
	}
}

func BenchmarkTranscriptStreamFrame(b *testing.B) {
	m := newTestAppModel(b)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m.appendSystem(strings.Repeat("past transcript line containing text, Unicode 界 and a path to docs/guide.md\n", 1700))
	m.sending = true
	m.followOutput = true
	m.appendTurnText("first response")
	m.refreshViewportNow()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.activeTurnItems[0].content = "updated response " + string(rune('a'+i%26))
		m.activeTurnItems[0].rendered = ""
		m.refreshViewport()
		_ = m.View()
	}
}

func TestStreamingRowsMatchFullTranscript(t *testing.T) {
	m := newTestAppModel(t)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m.sending = true
	m.appendTurnText("active 界")
	for _, history := range []string{"", "first" + transcriptPrompt + "\nsecond" + transcriptWrapSpace + "\nthird", strings.Repeat("line\n", maxViewportLines), strings.Repeat("界", maxRenderBytes/3)} {
		m.blocks = []string{history}
		m.blockSources = nil
		m.finalizedDirty = true
		for _, text := range []string{"short", "multi\n\nline", strings.Repeat("wrap 界 ", 50)} {
			m.activeTurnItems[0].content = text
			m.activeTurnItems[0].rendered = ""
			m.refreshViewportNow()
			rows, wraps, prompts := m.viewport.rows, m.transcriptWraps, m.transcriptPrompts
			m.setViewportContent(m.renderTranscript())
			if !slices.Equal(rows, m.viewport.rows) || !maps.Equal(wraps, m.transcriptWraps) || !maps.Equal(prompts, m.transcriptPrompts) {
				t.Fatalf("stream differs from full render at %d history bytes and %d active bytes", len(history), len(text))
			}
		}
	}
}
