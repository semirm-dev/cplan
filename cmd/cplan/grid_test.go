package main

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestGrid(t *testing.T) {
	ha, spot := []string{"stg"}, []string{}
	g := newGrid([]string{"dev", "stg"}, gridColumn{"HA", &ha}, gridColumn{"Spot", &spot})
	g.WithTheme(theme)
	g.Focus()

	keys := map[string]rune{"space": tea.KeySpace, "right": tea.KeyRight, "left": tea.KeyLeft, "down": tea.KeyDown}
	for _, k := range []string{"space", "right", "space", "down", "space", "left", "space"} {
		g.Update(tea.KeyPressMsg{Code: keys[k]})
	}

	slices.Sort(spot)
	if !slices.Equal(ha, []string{"dev"}) || !slices.Equal(spot, []string{"dev", "stg"}) {
		t.Errorf("ha %v, spot %v; want [dev], [dev stg]", ha, spot)
	}
	if row, col := g.cell(); row != "stg" || col != "HA" {
		t.Errorf("cursor on %s/%s, want stg/HA", row, col)
	}
	if v := g.View(); !strings.Contains(v, "HA") || !strings.Contains(v, "Spot") || !strings.Contains(v, "stg") {
		t.Errorf("view:\n%s", v)
	}
}
