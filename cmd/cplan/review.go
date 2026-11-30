package main

import (
	"fmt"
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
	opts := []huh.Option[int]{huh.NewOption("Write files to "+out, actionWrite)}
	for i, s := range wizardSteps[:len(wizardSteps)-1] {
		opts = append(opts, huh.NewOption("Edit "+s, i))
	}
	opts = append(opts, huh.NewOption("Cancel", actionCancel))

	next := huh.NewSelect[int]().
		Title("Looks right?").
		Options(opts...).
		Value(action).
		Validate(reviewAction(buildErr))

	ps := append(reviewPanels(w, a, res, buildErr), newPanel("Next", next).full())
	return stepForm(w.header(len(wizardSteps)-1), ps...)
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

func reviewPanels(w *wizard, a plan.Answers, res result, buildErr error) []panel {
	https := "off"
	if a.Ingress {
		https = a.Domain
	}
	db := map[plan.Database]string{plan.DatabaseManaged: w.prov.managedDB, plan.DatabaseCNPG: "CloudNativePG", plan.DatabaseNone: "none"}[a.Database]
	project := strings.Join([]string{
		dimSty.Render("cloud    ") + w.prov.label + " · " + a.Region,
		dimSty.Render("prefix   ") + a.Prefix,
		dimSty.Render("postgres ") + db,
		dimSty.Render("https    ") + https,
		dimSty.Render("nodes    ") + a.Machines + " · " + string(a.PodSize) + " pods",
	}, "\n")

	if buildErr != nil {
		return []panel{
			newInfoPanel("Project", func() string { return project }),
			newInfoPanel("Environments", func() string {
				return errSty.Render(buildErr.Error()) + "\n" + dimSty.Render("Edit a step below to fix it.")
			}),
		}
	}

	// Columns of the provider's table: ENV, HA, BLOCK, NODES, MACHINE, MAX PODS.
	const env, ha, block, nodes, machine, maxPods = 0, 2, 4, 5, 6, 8
	rowFmt := "%-5s %-4s %-6s %-22s %s"
	envs := []string{dimSty.Render(fmt.Sprintf(rowFmt, "env", "HA", "nodes", "machine", "max pods"))}
	var blocks []string
	for _, r := range res.rows {
		envs = append(envs, fmt.Sprintf(rowFmt, r[env], r[ha], r[nodes], r[machine], r[maxPods]))
		blocks = append(blocks, boldSty.Render(r[env])+" "+r[block])
	}
	blocks = append(blocks, boldSty.Render("hub")+" "+plan.Hub.String())

	clear := "none"
	if len(a.Reserved) > 0 {
		var rs []string
		for _, r := range a.Reserved {
			rs = append(rs, r.String())
		}
		clear = strings.Join(rs, ", ")
	}
	network := strings.Join(blocks, "   ") + "\n" +
		dimSty.Render("kept clear: "+clear) + "\n" +
		dimSty.Render(res.note)

	return []panel{
		newInfoPanel("Project", func() string { return project }),
		newInfoPanel("Environments", func() string { return strings.Join(envs, "\n") }),
		newInfoPanel("Network", func() string { return network }).full(),
	}
}
