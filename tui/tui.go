// Package tui asks cplan's questions in the terminal: one form per step, a review,
// then writes the plan. The answers, checks and plan come from flow.
package tui

import (
	"errors"
	"fmt"
	"path/filepath"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"

	"cplan/flow"
)

var (
	accent   = lipgloss.Color("#7D56F4")
	titleSty = lipgloss.NewStyle().Bold(true).Foreground(accent)
	dimSty   = lipgloss.NewStyle().Faint(true)
	errSty   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FF5F87"))
	okSty    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#04B575"))
	theme    = huh.ThemeFunc(cplanTheme)
)

// cplanTheme is huh's Charm theme with a focused field you can spot: a pink bar and
// title (the cursor's colour), while other fields' titles fade to grey.
func cplanTheme(isDark bool) *huh.Styles {
	t := huh.ThemeCharm(isDark)
	pink, grey := lipgloss.Color("#F780E2"), lipgloss.Color("#7C7F99")
	t.Focused.Base = t.Focused.Base.BorderForeground(pink)
	t.Focused.Title = t.Focused.Title.Foreground(pink)
	t.Blurred.Title = t.Blurred.Title.Foreground(grey).Bold(false)
	return t
}

// Run asks every step, shows the review and writes the plan to out. Ctrl+C or Cancel
// writes nothing and is not an error.
func Run(out string) error {
	err := run(out)
	if errors.Is(err, huh.ErrUserAborted) {
		lipgloss.Println(dimSty.Render("Cancelled, nothing written."))
		return nil
	}
	return err
}

func run(out string) error {
	prov, err := askProvider()
	if err != nil {
		return err
	}

	w := newWizard(prov)
	steps := w.steps()
	for _, step := range steps {
		if err := step().Run(); err != nil {
			return err
		}
	}

	for {
		action, res, err := review(w, out)
		if err != nil {
			return err
		}
		switch action {
		case actionWrite:
			if err := flow.Write(out, res.Files); err != nil {
				return err
			}
			lipgloss.Println(okSty.Render(fmt.Sprintf("✓ Wrote %d files to %s", len(res.Files), out)) +
				dimSty.Render(" · next: "+filepath.Join(out, "STEPS.md")))
			return nil
		case actionCancel:
			return huh.ErrUserAborted
		default:
			if err := steps[action]().Run(); err != nil {
				return err
			}
		}
	}
}

func askProvider() (flow.Provider, error) {
	var opts []huh.Option[string]
	for _, p := range flow.Providers {
		opts = append(opts, huh.NewOption(p.Label, p.Key))
	}

	key := flow.Providers[0].Key
	sel := huh.NewSelect[string]().
		Title("Cloud provider").
		Description("Where the clusters will run. Everything after this (regions, machine types, managed services, Terraform) is generated for that cloud.").
		Options(opts...).
		Value(&key).
		Validate(func(k string) error {
			if p := flow.ByKey(k); p.Build == nil {
				return fmt.Errorf("%s isn't supported yet", p.Label)
			}
			return nil
		})
	if err := stepForm(header("plan a Kubernetes platform, get Terraform and steps", nil, 0), nil, newPanel("Cloud", sel)).Run(); err != nil {
		return flow.Provider{}, err
	}

	return flow.ByKey(key), nil
}

// avoidOptions are the ranges to keep clear as multi-select options.
func avoidOptions(ranges []flow.Range) []huh.Option[string] {
	var opts []huh.Option[string]
	for _, r := range ranges {
		opts = append(opts, huh.NewOption(fmt.Sprintf("%-15s %s", r.CIDR, r.Why), r.CIDR))
	}
	return opts
}

func familyOptions(fams []flow.Option) []huh.Option[string] {
	var opts []huh.Option[string]
	for _, f := range fams {
		opts = append(opts, huh.NewOption(f.Label, f.Value))
	}
	return opts
}
