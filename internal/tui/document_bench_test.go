package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func BenchmarkDocumentPanelFrame(b *testing.B) {
	m := newTestAppModel(b)
	m.Update(tea.WindowSizeMsg{Width: 144, Height: 36})
	m.Update(documentLoadedMsg{path: "docs/guide.md", text: strings.Repeat("# Heading\n\nA **bold** paragraph and [guide](README.md).\n", 64)})
	body := strings.TrimSuffix(strings.Repeat("  ❯ A transcript line with some text and wide characters: 世界\n", m.viewport.Height()), "\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.documentView(body)
	}
}
