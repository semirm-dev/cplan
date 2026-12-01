package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/huh/v2"

	"cplan/flow"
	"cplan/plan"
)

// Review actions besides editing a step, which is the step's index.
const (
	actionWrite  = -1
	actionCancel = -2
)

// review builds the plan from the wizard's answers and asks what to do with it. The
// result is what gets written, so the files match what was shown.
func review(w *wizard, out string) (int, flow.Result, error) {
	action := actionWrite
	a, buildErr := w.Answers()
	var res flow.Result
	if buildErr == nil {
		res, buildErr = w.Prov.Build(a)
	}
	if err := reviewForm(w, out, a, res, buildErr, &action).Run(); err != nil {
		return 0, flow.Result{}, err
	}
	return action, res, nil
}

func reviewForm(w *wizard, out string, a plan.Answers, res flow.Result, buildErr error, action *int) *huh.Form {
	opts := []huh.Option[int]{huh.NewOption("Write files", actionWrite)}
	for i, s := range wizardSteps[:len(wizardSteps)-1] {
		opts = append(opts, huh.NewOption("Edit "+s, i))
	}
	opts = append(opts, huh.NewOption("Cancel", actionCancel))

	title := "Fix the plan first: edit a step"
	if buildErr == nil {
		title = fmt.Sprintf("Writes %d files to %s: %s", len(res.Files), out, strings.Join(topLevel(res.Files), " "))
	}
	next := huh.NewSelect[int]().
		Title(title).
		Options(opts...).
		Value(action).
		Validate(reviewAction(buildErr))

	ps := append(reviewPanels(w, a, res, buildErr), newPanel("Next", next).full())
	return stepForm(w.header(len(wizardSteps)-1), nil, ps...)
}

// topLevel lists the files and folders a plan writes at the top of the output dir.
func topLevel(files map[string][]byte) []string {
	var out []string
	for path := range files {
		top, _, isDir := strings.Cut(path, "/")
		if isDir {
			top += "/"
		}
		if !slices.Contains(out, top) {
			out = append(out, top)
		}
	}
	slices.Sort(out)
	return out
}

// reviewAction refuses to write a plan that failed to build; editing stays possible.
func reviewAction(buildErr error) func(int) error {
	return func(action int) error {
		if action == actionWrite && buildErr != nil {
			return buildErr
		}
		return nil
	}
}

func reviewPanels(w *wizard, a plan.Answers, res flow.Result, buildErr error) []panel {
	if buildErr != nil {
		return []panel{newInfoPanel("Plan", func() string {
			return errSty.Render(buildErr.Error()) + "\n" + dimSty.Render("Pick Edit below to fix it.")
		}).full()}
	}

	var httpsEnvs []string
	for _, e := range a.Envs {
		if e.HTTPS {
			httpsEnvs = append(httpsEnvs, e.Name)
		}
	}
	https := "HTTPS off"
	if len(httpsEnvs) > 0 {
		https = "HTTPS " + strings.Join(httpsEnvs, ",") + " · " + a.Domain
	}
	if a.SharedVPC {
		https += " · Shared VPC"
	}
	db := map[plan.Database]string{
		plan.DatabaseManaged: w.Prov.ManagedDB + " Postgres", plan.DatabaseManagedMySQL: w.Prov.ManagedDB + " MySQL",
		plan.DatabaseCNPG: "CloudNativePG", plan.DatabaseMOCO: "MOCO", plan.DatabaseNone: "no database",
	}[a.Database]
	clear := "nothing"
	if len(a.Reserved) > 0 {
		var rs []string
		for _, r := range a.Reserved {
			rs = append(rs, r.String())
		}
		clear = strings.Join(rs, ", ")
	}
	summary := strings.Join([]string{
		fmt.Sprintf("%s · %s · %s, %s pods", db, https, a.Machines, a.PodSize),
		fmt.Sprintf("hub %s · not used %s · %s", plan.Hub, clear, res.Note),
	}, "\n")
	checksText := summary + "\n" + strings.Join(checks(res.Rows), "\n")
	// Checks come first: on a short terminal they must stay visible next to Write.
	ps := []panel{newInfoPanel("Plan & checks", func() string { return checksText }).full()}

	for i, r := range res.Rows {
		machine, spot := strings.CutSuffix(r[flow.ColMachine], " (spot)")
		where := "zonal · " + r[flow.ColLocation]
		if r[flow.ColHA] == "yes" {
			where = okSty.Render("HA") + " · 3 zones"
		}
		pods := "up to " + r[flow.ColMaxPods] + " pods"
		if spot {
			pods = warnSty.Render("spot") + " · " + pods
		}
		block := r[flow.ColBlock]
		if a.Envs[i].Block.IsValid() {
			block += " " + pinSty.Render("pinned")
		}
		lines := []string{where, r[flow.ColNodes] + " × " + machine, pods, block}
		if r[flow.ColHostname] != "" {
			lines = append(lines, dimSty.Render(r[flow.ColHostname]))
		}
		text := strings.Join(lines, "\n")
		p := newInfoPanel(r[flow.ColEnv], func() string { return text })
		if i%3 == 0 {
			p = p.row()
		}
		ps = append(ps, p)
	}
	return ps
}

// checks are flow.Checks styled for the review, plus what always holds.
func checks(rows [][]string) []string {
	var out []string
	for _, c := range flow.Checks(rows) {
		out = append(out, warnSty.Render("!")+" "+c)
	}
	if len(out) == 0 {
		out = append(out, okSty.Render("✓")+" nothing to flag")
	}
	return append(out, okSty.Render("✓")+" every env fits its peak with 25% spare · no block overlaps a \"don't use\" range")
}
