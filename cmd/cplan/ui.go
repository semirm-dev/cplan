package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"
)

// stackBelow is the terminal width under which panels stack instead of sitting side by side.
const stackBelow = 90

// termHeight is the terminal's height, 0 when unknown. huh never tells a layout the
// height, and a frame taller than the terminal loses its top lines.
var termHeight = func() int {
	_, h, err := term.GetSize(os.Stdout.Fd())
	if err != nil {
		return 0
	}
	return h
}

var (
	wizardSteps = []string{"Project", "Environments", "Capacity", "Network", "Review"}

	logoSty   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(accent)
	borderSty = lipgloss.NewStyle().Foreground(lipgloss.Color("#4A4B63"))
	activeSty = lipgloss.NewStyle().Foreground(accent)
	boldSty   = lipgloss.NewStyle().Bold(true)
)

// header is the logo line plus, inside the wizard, where you are: done, current and
// remaining steps over a progress bar.
func header(ctx string, steps []string, cur int) string {
	top := logoSty.Render(" cplan ") + "  " + dimSty.Render(ctx)
	if len(steps) == 0 {
		return top + "\n"
	}

	parts := make([]string, len(steps))
	for i, s := range steps {
		switch {
		case i < cur:
			parts[i] = okSty.Render("✓ " + s)
		case i == cur:
			parts[i] = titleSty.Render("● " + s)
		default:
			parts[i] = dimSty.Render("○ " + s)
		}
	}
	row := strings.Join(parts, dimSty.Render(" · "))

	count := fmt.Sprintf("%d/%d", cur+1, len(steps))
	bar := lipgloss.Width(row) - len(count) - 1
	done := bar * (cur + 1) / len(steps)
	return top + "\n\n" + row + "\n" +
		titleSty.Render(strings.Repeat("━", done)) + dimSty.Render(strings.Repeat("━", bar-done)) + " " + dimSty.Render(count) + "\n"
}

// panel is one titled box: related questions (a huh group), or live read-only text.
type panel struct {
	title   string
	group   *huh.Group
	fields  []huh.Field
	content func() string // info panels only, re-rendered on every keypress
	wide    bool          // takes a row of its own instead of sharing one
}

func newPanel(title string, fields ...huh.Field) panel {
	return panel{title: title, group: huh.NewGroup(fields...), fields: fields}
}

func newInfoPanel(title string, content func() string) panel {
	return panel{title: title, content: content}
}

func (p panel) full() panel {
	p.wide = true
	return p
}

// stepForm is one wizard step: a header over its panels.
func stepForm(header string, ps ...panel) *huh.Form {
	var groups []*huh.Group
	for _, p := range ps {
		if p.group != nil {
			groups = append(groups, p.group)
		}
	}
	return huh.NewForm(groups...).WithLayout(newPanels(header, ps...)).WithTheme(theme)
}

// panelLayout is a huh.Layout that shows every panel at once, each in a titled box.
// Panels share a row until a wide one; on narrow terminals every panel gets its own row.
type panelLayout struct {
	header string
	panels []panel
	width  int // terminal width, learned from GroupWidth
}

func newPanels(header string, ps ...panel) *panelLayout {
	return &panelLayout{header: header, panels: ps}
}

func (l *panelLayout) rows() [][]panel {
	var rows [][]panel
	var cur []panel
	for _, p := range l.panels {
		if p.wide || l.width < stackBelow {
			if len(cur) > 0 {
				rows, cur = append(rows, cur), nil
			}
			rows = append(rows, []panel{p})
			continue
		}
		cur = append(cur, p)
	}
	if len(cur) > 0 {
		rows = append(rows, cur)
	}
	return rows
}

// inner is the content width of a panel in a row of n: each box adds a border and a
// space of padding on both sides, and boxes are 1 apart.
func (l *panelLayout) inner(n int) int {
	return max(0, (l.width-(n-1))/n-4)
}

func (l *panelLayout) GroupWidth(_ *huh.Form, g *huh.Group, w int) int {
	l.width = w
	for _, row := range l.rows() {
		for _, p := range row {
			if p.group == g {
				return l.inner(len(row))
			}
		}
	}
	return l.inner(1)
}

func (p panel) has(f huh.Field) bool {
	return p.group != nil && slices.Contains(p.fields, f)
}

// View shows every row that fits the terminal. When they don't all fit, the row with
// the focused field comes first, scrolled to that field if it is too tall on its own,
// and the other rows follow only while there is room.
func (l *panelLayout) View(f *huh.Form) string {
	focused := f.GetFocusedField()
	rows := l.rows()

	fi, footer := -1, ""
	for i, row := range rows {
		for _, p := range row {
			if p.has(focused) {
				fi, footer = i, p.group.Footer()
			}
		}
	}

	rendered := make([]string, len(rows))
	used := 0
	for i, row := range rows {
		rendered[i] = l.renderRow(row, focused, 0)
		used += lipgloss.Height(rendered[i])
	}

	budget := termHeight() - lipgloss.Height(l.header) - lipgloss.Height(footer)
	if termHeight() > 0 && used > budget && fi >= 0 {
		if lipgloss.Height(rendered[fi]) > budget {
			rendered[fi] = l.renderRow(rows[fi], focused, budget)
		}
		used = lipgloss.Height(rendered[fi])
		for i := range rendered {
			if i == fi {
				continue
			}
			if h := lipgloss.Height(rendered[i]); used+h <= budget {
				used += h
			} else {
				rendered[i] = ""
			}
		}
		rendered = slices.DeleteFunc(rendered, func(r string) bool { return r == "" })
	}

	return l.header + "\n" + lipgloss.JoinVertical(lipgloss.Left, rendered...) + "\n" + footer
}

// renderRow draws a row of panels; with maxHeight > 0 each panel is cut to fit,
// the focused one around its focused field.
func (l *panelLayout) renderRow(row []panel, focused huh.Field, maxHeight int) string {
	inner := l.inner(len(row))
	var boxes []string
	for i, p := range row {
		if i > 0 {
			boxes = append(boxes, " ")
		}
		content := ""
		if p.group != nil {
			content = p.group.Content()
		} else {
			content = lipgloss.NewStyle().Width(inner).Render(p.content())
		}
		if avail := maxHeight - 2; maxHeight > 0 && lipgloss.Height(content) > avail {
			lines := strings.Split(content, "\n")
			start := 0
			if p.has(focused) {
				offset, height := fieldLines(p, focused, content)
				start = min(max(0, offset+height-avail), len(lines)-avail)
			}
			content = strings.Join(lines[start:start+avail], "\n")
		}
		boxes = append(boxes, box(p.title, content, inner, p.has(focused)))
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, boxes...)
}

// fieldLines is where field f starts in a group's content and how many lines it takes.
// huh joins fields with a fixed separator, so its height follows from the totals.
func fieldLines(p panel, f huh.Field, content string) (offset, height int) {
	sum := 0
	for _, fl := range p.fields {
		sum += lipgloss.Height(fl.View())
	}
	gap := 0
	if len(p.fields) > 1 {
		gap = (lipgloss.Height(content) - sum) / (len(p.fields) - 1)
	}
	for _, fl := range p.fields {
		h := lipgloss.Height(fl.View())
		if fl == f {
			return offset, h
		}
		offset += h + gap
	}
	return 0, 0
}

// box draws content in a rounded border with the title set into the top edge.
func box(title, content string, width int, active bool) string {
	edge, label := borderSty, dimSty
	if active {
		edge, label = activeSty, boldSty
	}

	lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
	for _, l := range lines {
		width = max(width, lipgloss.Width(l))
	}
	width = max(width, lipgloss.Width(title)+2)

	var b strings.Builder
	b.WriteString(edge.Render("╭─ ") + label.Render(title) + edge.Render(" "+strings.Repeat("─", width-lipgloss.Width(title)-1)+"╮") + "\n")
	for _, l := range lines {
		b.WriteString(edge.Render("│") + " " + l + strings.Repeat(" ", width-lipgloss.Width(l)) + " " + edge.Render("│") + "\n")
	}
	b.WriteString(edge.Render("╰" + strings.Repeat("─", width+2) + "╯"))
	return b.String()
}
