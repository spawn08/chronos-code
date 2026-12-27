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
			v.GotoBottom()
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
