package main

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/huh/v2"

	"cplan/plan"
)

// Review actions besides editing a step, which is the step's index.
const (
	actionWrite  = -1
	actionCancel = -2
)

// review builds the plan from the wizard's answers and asks what to do with it. The
// result is what gets written, so the files match what was shown.
func review(w *wizard, out string) (int, result, error) {
	action := actionWrite
	a, buildErr := w.answers()
	var res result
	if buildErr == nil {
		res, buildErr = w.prov.build(a)
	}
	if err := reviewForm(w, out, a, res, buildErr, &action).Run(); err != nil {
		return 0, result{}, err
	}
	return action, res, nil
}

func reviewForm(w *wizard, out string, a plan.Answers, res result, buildErr error, action *int) *huh.Form {
	opts := []huh.Option[int]{huh.NewOption("Write files", actionWrite)}
	for i, s := range wizardSteps[:len(wizardSteps)-1] {
		opts = append(opts, huh.NewOption("Edit "+s, i))
	}
	opts = append(opts, huh.NewOption("Cancel", actionCancel))

	title := "Fix the plan first: edit a step"
	if buildErr == nil {
		title = fmt.Sprintf("Writes %d files to %s: %s", len(res.files), out, strings.Join(topLevel(res.files), " "))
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

// Columns of the provider's plan table.
const (
	colEnv = iota
	_
	colHA
	colLocation
	colBlock
	colNodes
	colMachine
	_
	colMaxPods
	_
	colHostname
)

func reviewPanels(w *wizard, a plan.Answers, res result, buildErr error) []panel {
	if buildErr != nil {
		return []panel{newInfoPanel("Plan", func() string {
			return errSty.Render(buildErr.Error()) + "\n" + dimSty.Render("Pick Edit below to fix it.")
		}).full()}
	}

	https := "HTTPS off"
	if a.Ingress {
		https = "HTTPS on " + a.Domain
	}
	db := map[plan.Database]string{plan.DatabaseManaged: w.prov.managedDB, plan.DatabaseCNPG: "CloudNativePG", plan.DatabaseNone: "no database"}[a.Database]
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
		fmt.Sprintf("hub %s · kept clear %s · %s", plan.Hub, clear, res.note),
	}, "\n")
	checksText := summary + "\n" + strings.Join(checks(res.rows), "\n")
	// Checks come first: on a short terminal they must stay visible next to Write.
	ps := []panel{newInfoPanel("Plan & checks", func() string { return checksText }).full()}

	for i, r := range res.rows {
		machine, spot := strings.CutSuffix(r[colMachine], " (spot)")
		where := "zonal · " + r[colLocation]
		if r[colHA] == "yes" {
			where = okSty.Render("HA") + " · 3 zones"
		}
		pods := "up to " + r[colMaxPods] + " pods"
		if spot {
			pods = warnSty.Render("spot") + " · " + pods
		}
		block := r[colBlock]
		if a.Envs[i].Block.IsValid() {
			block += " " + pinSty.Render("pinned")
		}
		lines := []string{where, r[colNodes] + " × " + machine, pods, block}
		if r[colHostname] != "" {
			lines = append(lines, dimSty.Render(r[colHostname]))
		}
		text := strings.Join(lines, "\n")
		p := newInfoPanel(r[colEnv], func() string { return text })
		if i%3 == 0 {
			p = p.row()
		}
		ps = append(ps, p)
	}
	return ps
}

// checks flags what is worth a second look before writing. Envs are least important
// first, so the last one is treated as prod.
func checks(rows [][]string) []string {
	last := rows[len(rows)-1]
	lastMachine, lastSpot := strings.CutSuffix(last[colMachine], " (spot)")

	var out []string
	if last[colHA] != "yes" {
		out = append(out, warnSty.Render("!")+fmt.Sprintf(" %s isn't HA: one zone outage takes it down", last[colEnv]))
	}
	if lastSpot {
		out = append(out, warnSty.Render("!")+fmt.Sprintf(" %s runs on Spot: its nodes can vanish with 30s warning", last[colEnv]))
	}
	for _, r := range rows[:len(rows)-1] {
		if m, _ := strings.CutSuffix(r[colMachine], " (spot)"); r[colHA] == "yes" && m != lastMachine {
			out = append(out, warnSty.Render("!")+fmt.Sprintf(" %s runs %s, %s %s: it doesn't mirror %s's nodes",
				r[colEnv], m, last[colEnv], lastMachine, last[colEnv]))
		}
	}
	if len(out) == 0 {
		out = append(out, okSty.Render("✓")+" nothing to flag")
	}
	return append(out, okSty.Render("✓")+" every env fits its peak with 25% spare · no block overlaps a kept-clear range")
}
