package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
)

func TestHeader(t *testing.T) {
	h := header("acme", wizardSteps, 1)
	for _, want := range []string{"acme", "✓ Project", "● Environments", "○ Review", "2/5"} {
		if !strings.Contains(h, want) {
			t.Errorf("header missing %q:\n%s", want, h)
		}
	}
}

// renderAt renders a form the way a terminal of the given width would show it.
func renderAt(f *huh.Form, width int) string {
	f.WithWidth(width)
	f.Init()
	return f.View()
}

func checkFits(t *testing.T, view string, width int) {
	t.Helper()
	for i, l := range strings.Split(view, "\n") {
		if w := lipgloss.Width(l); w > width {
			t.Errorf("line %d is %d wide, terminal is %d: %q", i, w, width, l)
		}
	}
}

func TestPanelsFit(t *testing.T) {
	var a, b string
	form := func() *huh.Form {
		return stepForm("hdr", nil,
			newPanel("Left", huh.NewInput().Title("First").Description("A description long enough to need wrapping in a narrow panel.").Value(&a)),
			newPanel("Right", huh.NewInput().Title("Second").Value(&b)),
		)
	}

	wide := renderAt(form(), 120)
	checkFits(t, wide, 120)
	if !strings.Contains(wide, "Left") || !strings.Contains(wide, "Right") {
		t.Fatalf("panel titles missing:\n%s", wide)
	}
	if line(wide, "Left") != line(wide, "Right") {
		t.Errorf("at 120 cols panels should sit side by side:\n%s", wide)
	}

	narrow := renderAt(form(), 70)
	checkFits(t, narrow, 70)
	if line(narrow, "Right") <= line(narrow, "Left") {
		t.Errorf("at 70 cols panels should stack:\n%s", narrow)
	}
}

var ansiSeq = regexp.MustCompile("\x1b\\[[0-9;]*m")

// line is the first line of view containing s, ignoring colours.
func line(view, s string) int {
	for i, l := range strings.Split(ansiSeq.ReplaceAllString(view, ""), "\n") {
		if strings.Contains(l, s) {
			return i
		}
	}
	return -1
}

func TestWizardDefaults(t *testing.T) {
	a, err := newWizard(providers[0]).answers()
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range a.Envs {
		got += fmt.Sprintf("%s ha=%v spot=%v pods=%d; ", e.Name, e.HA, e.Spot, e.PeakPods)
	}
	want := "dev ha=false spot=true pods=20; stg ha=true spot=false pods=50; prod ha=true spot=false pods=100; "
	if got != want {
		t.Errorf("envs = %s\nwant   %s", got, want)
	}
	if a.Machines != "e2-standard" || a.Prefix != "acme" {
		t.Errorf("machines %q, prefix %q", a.Machines, a.Prefix)
	}
}

func TestWizardEnvEdit(t *testing.T) {
	w := newWizard(providers[0])
	*w.pods["dev"] = "30"
	w.ha = append(w.ha, "dev") // a choice the user made
	w.envs = "dev,prod,qa"

	a, err := w.answers()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Envs) != 3 || a.Envs[2].Name != "qa" || a.Envs[2].PeakPods != 50 || !a.Envs[2].HA {
		t.Errorf("qa should get defaults: %+v", a.Envs)
	}
	if !a.Envs[0].HA || a.Envs[0].PeakPods != 30 {
		t.Errorf("dev lost the user's choices: %+v", a.Envs[0])
	}
	if slices.Contains(w.ha, "stg") || w.pods["stg"] != nil {
		t.Errorf("stg should be gone: ha %v", w.ha)
	}
}

func TestDomainOnlyWithHTTPS(t *testing.T) {
	w := newWizard(providers[0])
	w.a.Ingress = false
	if err := w.checkDomain(""); err != nil {
		t.Errorf("no HTTPS, empty domain: %v", err)
	}
	w.a.Ingress = true
	if err := w.checkDomain(""); err == nil {
		t.Error("HTTPS needs a domain")
	}
}

func TestStepsRender(t *testing.T) {
	w := newWizard(providers[0])
	for i, step := range w.steps() {
		for _, width := range []int{120, 80} {
			view := renderAt(step(), width)
			checkFits(t, view, width)
			if !strings.Contains(view, wizardSteps[i]) {
				t.Errorf("step %d at %d cols has no header", i, width)
			}
		}
	}
}

func TestReviewPanels(t *testing.T) {
	w := newWizard(providers[0])
	a, err := w.answers()
	if err != nil {
		t.Fatal(err)
	}
	res, err := w.prov.build(a)
	if err != nil {
		t.Fatal(err)
	}

	var all string
	for _, p := range reviewPanels(w, a, res, nil) {
		all += p.content() + "\n"
	}
	for _, want := range []string{"10.10.0.0/16", "2-4", "spot", "e2-standard-16", "app.dev.example.com", "HA",
		"Cloud SQL", "10.128.0.0/9", "hub 10.0.0.0/16"} {
		if !strings.Contains(all, want) {
			t.Errorf("review missing %q:\n%s", want, all)
		}
	}

	view := renderAt(reviewForm(w, "infra", a, res, nil, new(int)), 120)
	checkFits(t, view, 120)
	if line(view, "╭─ dev") != line(view, "╭─ prod") || line(view, "╭─ Plan & checks") >= line(view, "╭─ dev") {
		t.Errorf("review should show checks first, then env cards side by side:\n%s", view)
	}
	if !strings.Contains(view, "files to infra") {
		t.Errorf("review should say what gets written:\n%s", view)
	}
}

func TestReviewBlocksWriteOnError(t *testing.T) {
	boom := errors.New("15000 pods needs too many nodes")
	if err := reviewAction(boom)(actionWrite); err != boom {
		t.Errorf("write with a broken plan: got %v", err)
	}
	if err := reviewAction(boom)(0); err != nil {
		t.Errorf("editing a step must stay possible: %v", err)
	}
	if err := reviewAction(nil)(actionWrite); err != nil {
		t.Errorf("write with a good plan: %v", err)
	}
}

// On a terminal shorter than a step, the focused field must stay on screen: the
// renderer drops the top lines of a frame that is too tall.
func TestStepsFitHeight(t *testing.T) {
	defer func(h func() int) { termHeight = h }(termHeight)
	termHeight = func() int { return 24 }

	w := newWizard(providers[0])
	a, _ := w.answers()
	res, _ := w.prov.build(a)
	forms := []struct {
		form    func() *huh.Form
		focused string
	}{
		{w.project, "Name prefix"},
		{w.environments, "HA"},
		{w.capacity, "dev"},
		{w.network, "GCP default VPCs"},
		{func() *huh.Form { return reviewForm(w, "infra", a, res, nil, new(int)) }, "files to infra"},
	}
	for i, f := range forms {
		for _, width := range []int{80, 120} {
			view := renderAt(f.form(), width)
			if n := strings.Count(view, "\n") + 1; n > 24 {
				t.Errorf("step %d at %dx24 is %d lines tall", i, width, n)
			}
			if line(view, f.focused) < 0 {
				t.Errorf("step %d at %dx24 hides the focused field %q:\n%s", i, width, f.focused, ansiSeq.ReplaceAllString(view, ""))
			}
		}
	}
}

func TestWizardBlocks(t *testing.T) {
	w := newWizard(providers[0])
	if got := w.suggested(); got["prod"] != "10.30.0.0/16" {
		t.Errorf("suggested = %v", got)
	}

	*w.blocks["prod"] = "10.50.0.0/16"
	w.other = "10.10.0.0/16"
	if got := w.suggested(); got["dev"] != "10.20.0.0/16" || got["prod"] != "10.50.0.0/16" {
		t.Errorf("suggested after pinning prod and reserving 10.10 = %v", got)
	}
	a, err := w.answers()
	if err != nil {
		t.Fatal(err)
	}
	if a.Envs[2].Block.String() != "10.50.0.0/16" || a.Envs[0].Block.IsValid() {
		t.Errorf("blocks = %v, %v", a.Envs[0].Block, a.Envs[2].Block)
	}

	*w.blocks["dev"] = "10.50.0.0/16"
	if err := w.checkBlocks(); err == nil {
		t.Error("two envs on one block should be rejected")
	}
}

func TestWhyPanel(t *testing.T) {
	termHeight = func() int { return 0 }
	defer func() { termHeight = func() int { return 0 } }()
	w := newWizard(providers[0])

	view := ansiSeq.ReplaceAllString(renderAt(w.project(), 120), "")
	if line(view, "╭─ Project") != line(view, "╭─ Why · Name prefix") || !strings.Contains(view, "hard boundary") {
		t.Errorf("project step should explain the focused field beside it:\n%s", view)
	}

	view = ansiSeq.ReplaceAllString(renderAt(w.environments(), 120), "")
	if !strings.Contains(view, "Why · HA for dev") || !strings.Contains(view, "→ dev: off") {
		t.Errorf("grid should explain HA for the cell under the cursor:\n%s", view)
	}

	view = ansiSeq.ReplaceAllString(renderAt(w.capacity(), 120), "")
	if !strings.Contains(view, "Why · peak pods for dev") || !strings.Contains(view, "7 pods of medium size fit a e2-standard-4, so 2 to 4 nodes") {
		t.Errorf("capacity should explain with live numbers:\n%s", view)
	}
}

func TestAddressPlan(t *testing.T) {
	w := newWizard(providers[0])
	*w.blocks["prod"] = "10.50.0.0/16"
	got := ansiSeq.ReplaceAllString(w.addressPlan(), "")
	for _, want := range []string{
		"10.0.0.0/16      hub",
		"10.10.0.0/16     dev",
		"10.50.0.0/16     prod  (pinned, 10.51.0.0/16 kept for a 2nd region)",
		"10.128.0.0/9     kept clear: GCP default VPCs",
		"free             121 of 256 /16 blocks, first 10.1.0.0/16",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}

	w.other = "10.5" // half-typed: the plan keeps showing instead of blanking
	if got := ansiSeq.ReplaceAllString(w.addressPlan(), ""); !strings.Contains(got, "10.10.0.0/16     dev") {
		t.Errorf("half-typed Other blanked the plan:\n%s", got)
	}
	if w.suggested()["dev"] != "10.10.0.0/16" {
		t.Errorf("half-typed Other blanked the suggestions: %v", w.suggested())
	}
}

func TestChecks(t *testing.T) {
	w := newWizard(providers[0])
	a, _ := w.answers()
	res, err := w.prov.build(a)
	if err != nil {
		t.Fatal(err)
	}
	got := ansiSeq.ReplaceAllString(strings.Join(checks(res.rows), "\n"), "")
	if !strings.Contains(got, "stg runs e2-standard-8, prod e2-standard-16") || strings.Contains(got, "isn't HA") {
		t.Errorf("default plan checks:\n%s", got)
	}

	w.ha, w.spot = nil, []string{"prod"}
	a, _ = w.answers()
	res, _ = w.prov.build(a)
	got = ansiSeq.ReplaceAllString(strings.Join(checks(res.rows), "\n"), "")
	if !strings.Contains(got, "prod isn't HA") || !strings.Contains(got, "prod runs on Spot") {
		t.Errorf("risky prod should be flagged:\n%s", got)
	}
}

// At 80x24 a step's explanation and the review's warnings must still be on screen.
func TestSmallTerminalKeepsWhyAndChecks(t *testing.T) {
	defer func(h func() int) { termHeight = h }(termHeight)
	termHeight = func() int { return 24 }
	w := newWizard(providers[0])
	a, _ := w.answers()
	res, _ := w.prov.build(a)

	for i, step := range w.steps() {
		if view := renderAt(step(), 80); line(view, "Why ·") < 0 {
			t.Errorf("step %d at 80x24 shows no Why panel:\n%s", i, ansiSeq.ReplaceAllString(view, ""))
		}
	}
	x := actionWrite
	if view := renderAt(reviewForm(w, "infra", a, res, nil, &x), 80); line(view, "stg runs e2-standard-8") < 0 {
		t.Errorf("review at 80x24 hides the checks:\n%s", ansiSeq.ReplaceAllString(view, ""))
	}
}

func TestTinyTerminal(t *testing.T) {
	defer func(h func() int) { termHeight = h }(termHeight)
	w := newWizard(providers[0])
	for h := 1; h <= 12; h++ {
		termHeight = func() int { return h }
		for _, step := range w.steps() {
			renderAt(step(), 80) // must not panic
		}
	}
}

func TestCapacityRowError(t *testing.T) {
	w := newWizard(providers[0])
	// It must fit the row like a normal result, so the table doesn't break.
	ok := ansiSeq.ReplaceAllString(w.capacityRow("prod", "100"), "")
	if row := ansiSeq.ReplaceAllString(w.capacityRow("prod", "99999"), ""); lipgloss.Width(row) > lipgloss.Width(ok) || !strings.Contains(row, "too many") {
		t.Errorf("row = %q", row)
	}
}
