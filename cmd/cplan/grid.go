package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

// gridColumn is one on/off column of a grid; value holds the row names ticked in it.
type gridColumn struct {
	title string
	value *[]string
}

// grid is a huh field of checkboxes, one row per name and one column per setting,
// e.g. envs × {HA, Spot}. Arrows move, space toggles, enter moves on.
type grid struct {
	rows    []string
	cols    []gridColumn
	r, c    int
	focused bool
	width   int
	theme   huh.Theme
}

func newGrid(rows []string, cols ...gridColumn) *grid {
	return &grid{rows: rows, cols: cols, theme: theme}
}

// cell is the row and column under the cursor.
func (g *grid) cell() (row, col string) {
	return g.rows[g.r], g.cols[g.c].title
}

func (g *grid) Init() tea.Cmd { return nil }

func (g *grid) Update(msg tea.Msg) (huh.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok || !g.focused {
		return g, nil
	}
	switch k.String() {
	case "up", "k":
		g.r = max(g.r-1, 0)
	case "down", "j":
		g.r = min(g.r+1, len(g.rows)-1)
	case "left", "h":
		g.c = max(g.c-1, 0)
	case "right", "l":
		g.c = min(g.c+1, len(g.cols)-1)
	case "space", "x":
		v, name := g.cols[g.c].value, g.rows[g.r]
		if i := slices.Index(*v, name); i >= 0 {
			*v = slices.Delete(*v, i, i+1)
		} else {
			*v = append(*v, name)
		}
	case "enter", "tab":
		return g, huh.NextField
	case "shift+tab":
		return g, huh.PrevField
	}
	return g, nil
}

func (g *grid) View() string {
	styles := g.theme.Theme(true)
	base, title := styles.Blurred.Base, styles.Blurred.Title
	if g.focused {
		base, title = styles.Focused.Base, styles.Focused.Title
	}

	nameW := 0
	for _, r := range g.rows {
		nameW = max(nameW, len(r))
	}
	nameW += 3
	const colW = 10

	var b strings.Builder
	b.WriteString(strings.Repeat(" ", nameW+1)) // over the cursor column
	for _, c := range g.cols {
		b.WriteString(title.Render(fmt.Sprintf("%-*s", colW, c.title)))
	}
	for i, r := range g.rows {
		b.WriteString("\n" + fmt.Sprintf("%-*s", nameW, r))
		for j, c := range g.cols {
			mark := "[ ]"
			if slices.Contains(*c.value, r) {
				mark = "[" + okSty.Render("✓") + "]"
			}
			if g.focused && i == g.r && j == g.c {
				mark = pinSty.Render(">") + mark
			} else {
				mark = " " + mark
			}
			b.WriteString(mark + strings.Repeat(" ", colW-4))
		}
	}
	return base.Width(g.width).Render(b.String())
}

func (g *grid) Focus() tea.Cmd { g.focused = true; return nil }
func (g *grid) Blur() tea.Cmd  { g.focused = false; return nil }
func (g *grid) Error() error   { return nil }
func (g *grid) Skip() bool     { return false }
func (g *grid) Zoom() bool     { return false }
func (g *grid) GetKey() string { return "" }
func (g *grid) GetValue() any  { return nil }

func (g *grid) Run() error { return huh.NewForm(huh.NewGroup(g)).Run() }

// RunAccessible only prints the grid: cplan doesn't offer accessible mode.
func (g *grid) RunAccessible(w io.Writer, _ io.Reader) error {
	_, err := fmt.Fprintln(w, lipgloss.NewStyle().Render(g.View()))
	return err
}

func (g *grid) KeyBinds() []key.Binding {
	return []key.Binding{
		key.NewBinding(key.WithKeys("left", "right", "up", "down"), key.WithHelp("←↑↓→", "move")),
		key.NewBinding(key.WithKeys("space", "x"), key.WithHelp("space", "toggle")),
		key.NewBinding(key.WithKeys("enter", "tab"), key.WithHelp("enter", "next")),
	}
}

func (g *grid) WithTheme(t huh.Theme) huh.Field          { g.theme = t; return g }
func (g *grid) WithKeyMap(*huh.KeyMap) huh.Field         { return g }
func (g *grid) WithWidth(w int) huh.Field                { g.width = w; return g }
func (g *grid) WithHeight(int) huh.Field                 { return g }
func (g *grid) WithPosition(huh.FieldPosition) huh.Field { return g }
