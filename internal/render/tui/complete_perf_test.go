package tui

import (
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// BenchmarkCompleteKey is the key tab in the editor where an attribute key
// can stand, and the redraw it causes. To list the keys, it reads every span
// and log of the run. The one key of largeModel is complete already, so the
// text stays as it is.
func BenchmarkCompleteKey(b *testing.B) {
	for _, traces := range unlessShort(25, 100, 400) {
		m := largeModel(b, traces, 50, 40, true)
		m.openEditor()
		m.editor.area.SetValue(`tree(where = span(attrs = {"k`)
		m.sizeEditor()
		var tm tea.Model = m
		b.Run(fmt.Sprintf("traces=%d", traces), func(b *testing.B) {
			for b.Loop() {
				tm, _ = tm.Update(tea.KeyMsg{Type: tea.KeyTab})
				_ = tm.View()
			}
			if got := tm.(Model).editor.area.Value(); got != `tree(where = span(attrs = {"k` {
				b.Fatal(got)
			}
		})
	}
}
