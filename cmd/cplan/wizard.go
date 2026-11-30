package main

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"charm.land/huh/v2"

	"cplan/plan"
)

// wizard holds every answer across steps, so any step can be rebuilt and rerun from
// the review screen with what was answered before.
type wizard struct {
	prov   provider
	a      plan.Answers
	envs   string
	ha     []string
	spot   []string
	pods   map[string]*string // per env name; pointers so inputs can bind to them
	blocks map[string]*string // per env name, a pinned /16 or empty for the suggestion
	avoid  []string
	other  string
}

func newWizard(prov provider) *wizard {
	w := &wizard{
		prov: prov,
		a: plan.Answers{
			Prefix:   "acme",
			Region:   prov.defaultRegion,
			Database: plan.DatabaseManaged,
			PodSize:  plan.PodMedium,
			Machines: prov.families[0].Value,
			Ingress:  true,
			Domain:   "example.com",
		},
		envs:   "dev,stg,prod",
		pods:   map[string]*string{},
		blocks: map[string]*string{},
		avoid:  defaultAvoid(prov),
	}
	w.syncEnvs()
	return w
}

// syncEnvs gives new env names their defaults (dev on Spot, the rest HA) and forgets
// removed ones, keeping what was chosen for the envs that stayed.
func (w *wizard) syncEnvs() {
	names := splitList(w.envs)
	for _, n := range names {
		if w.pods[n] != nil {
			continue
		}
		p := cmp.Or(defaultPeakPods[n], "50")
		w.pods[n] = &p
		w.blocks[n] = new(string)
		if n == "dev" {
			w.spot = append(w.spot, n)
		} else {
			w.ha = append(w.ha, n)
		}
	}
	for n := range w.pods {
		if !slices.Contains(names, n) {
			delete(w.pods, n)
			delete(w.blocks, n)
		}
	}
	gone := func(e string) bool { return !slices.Contains(names, e) }
	w.ha, w.spot = slices.DeleteFunc(w.ha, gone), slices.DeleteFunc(w.spot, gone)
}

func (w *wizard) answers() (plan.Answers, error) {
	w.syncEnvs()

	a := w.a
	var err error
	if a.Reserved, err = reservedRanges(w.avoid, w.other); err != nil {
		return a, err
	}
	a.Envs = nil
	for _, name := range splitList(w.envs) {
		n, err := strconv.Atoi(strings.TrimSpace(*w.pods[name]))
		if err != nil {
			return a, fmt.Errorf("%s: peak pods %q is not a number", name, *w.pods[name])
		}
		e := plan.EnvAnswer{Name: name, HA: slices.Contains(w.ha, name), Spot: slices.Contains(w.spot, name), PeakPods: n}
		if b := strings.TrimSpace(*w.blocks[name]); b != "" {
			if e.Block, err = netip.ParsePrefix(b); err != nil {
				return a, fmt.Errorf("%s: %q is not a CIDR, e.g. 10.50.0.0/16", name, b)
			}
			e.Block = e.Block.Masked()
		}
		a.Envs = append(a.Envs, e)
	}
	return a, nil
}

func (w *wizard) checkDomain(s string) error {
	if !w.a.Ingress {
		return nil
	}
	return plan.CheckDomain(s)
}

// steps are the wizard's question steps in order; Review comes after them.
func (w *wizard) steps() []func() *huh.Form {
	return []func() *huh.Form{w.project, w.environments, w.capacity, w.network}
}

func (w *wizard) header(step int) string {
	ctx := w.prov.label
	if step > 0 {
		ctx = w.a.Prefix + " · " + ctx + " · " + w.a.Region
	}
	return header(ctx, wizardSteps, step)
}

func (w *wizard) project() *huh.Form {
	return stepForm(w.header(0),
		newPanel("Project",
			huh.NewInput().
				Title("Name prefix").
				Description("Projects become <prefix>-<env>, Terraform state goes to <prefix>-tfstate. Names are global, so use something unique to your org.").
				Value(&w.a.Prefix).
				Validate(plan.CheckPrefix),
			huh.NewInput().
				Title("Environments").
				Description("Comma-separated, least important first: that's the apply order. Each gets its own project and network. Recommended: dev,stg,prod.").
				Value(&w.envs).
				Validate(func(s string) error { return plan.CheckEnvs(splitList(s)) }),
			huh.NewInput().
				Title("Region").
				Description(w.prov.regionHelp).
				Value(&w.a.Region).
				Validate(w.prov.checkRegion),
		),
		newPanel("Services",
			huh.NewSelect[plan.Database]().
				Title("Postgres").
				Description(w.prov.managedDB+": the cloud runs failover, backups and patching. CloudNativePG: cheaper, runs in the cluster, but operating it is your job.").
				Options(
					huh.NewOption(w.prov.managedDB+" (managed)", plan.DatabaseManaged),
					huh.NewOption("CloudNativePG (in-cluster)", plan.DatabaseCNPG),
					huh.NewOption("None", plan.DatabaseNone),
				).
				Value(&w.a.Database),
			huh.NewConfirm().
				Title("Public HTTPS entrypoint?").
				Description("Static IP, managed TLS cert and a Gateway that redirects HTTP to HTTPS. Skip it for internal-only clusters.").
				Value(&w.a.Ingress),
			huh.NewInput().
				Title("Base domain").
				Description("Only used with HTTPS. prod serves app.<domain>, other envs app.<env>.<domain>.").
				Value(&w.a.Domain).
				Validate(w.checkDomain),
		),
	)
}

func (w *wizard) environments() *huh.Form {
	w.syncEnvs()
	envs := splitList(w.envs)

	return stepForm(w.header(1),
		newPanel("Resilience",
			huh.NewNote().
				Title("High availability").
				Description("A regional cluster across 3 zones: survives a zone outage, no API downtime during upgrades, standby Postgres. Costs roughly 2-3x."),
			checklist(envs, &w.ha),
			huh.NewNote().
				Title("Spot nodes").
				Description("Google's spare machines at 60-91% off. One can be taken back with 30s warning and its pods restart elsewhere. Fine for dev."),
			checklist(envs, &w.spot),
		),
		newPanel("Nodes",
			huh.NewSelect[plan.PodSize]().
				Title("Typical app pod").
				Description("What an average pod requests (resources.requests). Not sure? Medium.").
				Options(
					huh.NewOption("Small   250m CPU, 512Mi", plan.PodSmall),
					huh.NewOption("Medium  500m CPU, 1Gi", plan.PodMedium),
					huh.NewOption("Large   1 CPU, 2Gi", plan.PodLarge),
				).
				Value(&w.a.PodSize),
			huh.NewSelect[string]().
				Title("Machine family").
				Description("Same in every env; cplan picks the size. Not sure? e2-standard.").
				Options(w.prov.families...).
				Value(&w.a.Machines),
		),
	)
}

// checklist is a multi-select of names whose title and help live in the note above it.
// Each gets fresh options: huh keeps the ticks inside them, so shared options share ticks.
func checklist(names []string, value *[]string) *huh.MultiSelect[string] {
	opts := make([]huh.Option[string], len(names))
	for i, n := range names {
		opts[i] = huh.NewOption(n, n)
	}
	// huh sizes an unsized option list as options minus title lines, hiding some: size it exactly.
	return huh.NewMultiSelect[string]().Options(opts...).Height(len(opts)).Value(value)
}

func (w *wizard) capacity() *huh.Form {
	w.syncEnvs()
	fields := []huh.Field{huh.NewNote().Title("Peak app pods").
		Description("Total across all your services: every replica at the busiest moment, HPA max included, " +
			"Kubernetes' own system pods left out. A rough guess is fine. " + w.prov.sizingHelp)}
	for _, name := range splitList(w.envs) {
		envHA := slices.Contains(w.ha, name)
		def, _ := strconv.Atoi(cmp.Or(defaultPeakPods[name], "50"))
		example := fmt.Sprintf("e.g. 10 services × %d replicas = %d", def/10, def)
		p := w.pods[name]

		fields = append(fields, huh.NewInput().
			Title(name).
			// Seed the text: huh sizes the group before DescriptionFunc first runs.
			Description(sizing(w.prov, *p, example, w.a, envHA)).
			DescriptionFunc(func() string { return sizing(w.prov, *p, example, w.a, envHA) }, p).
			Value(p).
			Validate(func(s string) error {
				_, err := peakPods(w.prov, s, w.a, envHA)
				return err
			}))
	}
	return stepForm(w.header(2), newPanel("Capacity", fields...))
}

// suggested is each env's block with the current answers: pinned or next free.
func (w *wizard) suggested() map[string]string {
	out := map[string]string{}
	a, err := w.answers()
	if err != nil {
		return out
	}
	blocks, err := plan.Assign(a.Envs, a.Reserved)
	if err != nil {
		return out
	}
	for i, e := range a.Envs {
		out[e.Name] = blocks[i].String()
	}
	return out
}

func (w *wizard) checkBlocks() error {
	a, err := w.answers()
	if err != nil {
		return err
	}
	_, err = plan.Assign(a.Envs, a.Reserved)
	return err
}

func (w *wizard) network() *huh.Form {
	w.syncEnvs()
	names := splitList(w.envs)
	opts := avoidOptions(w.prov)

	// Suggestions move as ranges are reserved or other blocks pinned.
	bindings := []any{&w.avoid, &w.other}
	for _, n := range names {
		bindings = append(bindings, w.blocks[n])
	}
	blocks := []huh.Field{huh.NewNote().
		Description("Each env gets a /16 so its pod range never runs out (256 nodes, 16,384 pods), and the next /16 " +
			"stays free for a 2nd region. Hub " + plan.Hub.String() + " is for VPN and shared services. " +
			"Leave a block empty for the suggestion, or type your own /16 from 10.0.0.0/8.")}
	for _, name := range names {
		p := w.blocks[name]
		blocks = append(blocks, huh.NewInput().
			Title(fmt.Sprintf("%-8s", name)). // env names are at most 8 chars
			Inline(true).
			Value(p).
			// Seed it: huh only runs PlaceholderFunc once a binding changes.
			Placeholder(w.suggested()[name]).
			PlaceholderFunc(func() string { return w.suggested()[name] }, bindings).
			Validate(func(s string) error {
				*p = s // huh stores the value after validating; check the plan with it
				return w.checkBlocks()
			}))
	}
	blocks = append(blocks, huh.NewNote().Description(w.prov.splitHelp))

	return stepForm(w.header(3),
		newPanel("Ranges",
			huh.NewNote().
				Title("Keep clear").
				Description("10.x ranges that would clash once networks get connected. Space ticks one. Ranges outside 10.0.0.0/8 (home Wi-Fi, Docker, AWS default VPCs, Tailscale) never clash."),
			huh.NewMultiSelect[string]().Options(opts...).Height(len(opts)).Value(&w.avoid),
			huh.NewInput().
				Title("Other ranges already in use").
				Description("On-prem, other clouds, VPNs. Comma-separated, empty if none. e.g. 10.20.0.0/16").
				Value(&w.other).
				Validate(func(s string) error {
					w.other = s
					return w.checkBlocks()
				}),
		),
		newPanel("Address plan", blocks...),
	)
}
