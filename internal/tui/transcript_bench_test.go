package tui

import (
	"fmt"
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
