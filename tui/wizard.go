package tui

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"charm.land/huh/v2"

	"cplan/flow"
	"cplan/plan"
)

// wizard is the TUI over a flow.State: every step binds its fields to the state, so
// any step can be rebuilt and rerun from the review screen with what was answered.
type wizard struct {
	*flow.State
}

func newWizard(prov flow.Provider) *wizard {
	return &wizard{flow.New(prov)}
}

// steps are the wizard's question steps in order; Review comes after them.
func (w *wizard) steps() []func() *huh.Form {
	return []func() *huh.Form{w.project, w.environments, w.network}
}

func (w *wizard) header(step int) string {
	ctx := w.Prov.Label
	if step > 0 {
		ctx = w.Base.Prefix + " · " + ctx + " · " + w.Base.Region
	}
	return header(ctx, wizardSteps, step)
}

// whyOf is the shared why for a field, see flow.Whys.
func (w *wizard) whyOf(key string) why {
	x := w.Whys()[key]
	return whyText(x.Title, x.Text)
}

func (w *wizard) project() *huh.Form {
	names := func() string {
		var ps []string
		for _, e := range w.EnvNames() {
			ps = append(ps, w.Base.Prefix+"-"+e)
		}
		return "→ " + strings.Join(ps, " · ") + "\n→ state bucket " + w.Base.Prefix + "-tfstate"
	}
	order := func() string { return "→ applied in order: " + strings.Join(w.EnvNames(), " → ") }
	region := func() string {
		if info := w.Prov.RegionInfo(w.Base.Region); info != "" {
			return "→ " + info
		}
		return "→ unknown region"
	}

	prefix := huh.NewInput().Title("Name prefix").
		Description(names()).DescriptionFunc(names, []any{&w.Base.Prefix, &w.Envs}).
		Value(&w.Base.Prefix).Validate(plan.CheckPrefix)
	envs := huh.NewInput().Title("Environments").
		Description(order()).DescriptionFunc(order, &w.Envs).
		Value(&w.Envs).Validate(func(s string) error { return plan.CheckEnvs(flow.SplitList(s)) })
	reg := huh.NewInput().Title("Region").
		Description(region()).DescriptionFunc(region, &w.Base.Region).
		Value(&w.Base.Region).Validate(w.Prov.CheckRegion)
	db := huh.NewSelect[plan.Database]().Title("Database").
		Options(
			huh.NewOption(fmt.Sprintf("%-19s managed failover", w.Prov.ManagedDB+" Postgres"), plan.DatabaseManaged),
			huh.NewOption(fmt.Sprintf("%-19s managed failover", w.Prov.ManagedDB+" MySQL"), plan.DatabaseManagedMySQL),
			huh.NewOption("CloudNativePG       in-cluster Postgres, cheaper", plan.DatabaseCNPG),
			huh.NewOption("MOCO                in-cluster MySQL, cheaper", plan.DatabaseMOCO),
			huh.NewOption("None", plan.DatabaseNone),
		).Value(&w.Base.Database)
	whys := map[huh.Field]why{
		prefix: w.whyOf("prefix"),
		envs:   w.whyOf("envs"),
		reg: func() (string, string) {
			x := w.Whys()["region"]
			return x.Title, x.Text + "\n\n" + region()
		},
		db: w.whyOf("database"),
	}
	return stepForm(w.header(0), whys, newPanel("Project", prefix, envs, reg, db))
}

func (w *wizard) environments() *huh.Form {
	w.Sync()
	g := newGrid(w.EnvNames(), gridColumn{"HA", &w.HA}, gridColumn{"Spot", &w.Spot}, gridColumn{"HTTPS", &w.HTTPS})
	hosts := func() string {
		if len(w.HTTPS) == 0 {
			return "→ not used: no env has HTTPS"
		}
		return "→ app." + w.Base.Domain + " for prod, app.<env>." + w.Base.Domain
	}
	domain := huh.NewInput().Title("Domain").
		Description(hosts()).DescriptionFunc(hosts, []any{&w.Base.Domain, &w.HTTPS}).
		Value(&w.Base.Domain).Validate(w.CheckDomain)
	pod := huh.NewSelect[plan.PodSize]().Title("Typical pod").
		Options(
			huh.NewOption("Small   250m CPU, 512Mi", plan.PodSmall),
			huh.NewOption("Medium  500m CPU, 1Gi", plan.PodMedium),
			huh.NewOption("Large   1 CPU, 2Gi", plan.PodLarge),
		).Value(&w.Base.PodSize)
	machines := huh.NewSelect[string]().Title("Machines").Options(familyOptions(w.Prov.Families)...).Value(&w.Base.Machines)

	whys := map[huh.Field]why{
		g: func() (string, string) {
			env, col := g.cell()
			state := "off"
			if slices.Contains(map[string][]string{"HA": w.HA, "Spot": w.Spot, "HTTPS": w.HTTPS}[col], env) {
				state = "on"
			}
			x := w.Whys()[strings.ToLower(col)]
			return x.Title + " for " + env, x.Text + "\n\n→ " + env + ": " + state
		},
		domain:   w.whyOf("domain"),
		pod:      w.whyOf("podSize"),
		machines: w.whyOf("machines"),
	}
	capacity, capWhys := w.capacity()
	maps.Copy(whys, capWhys)
	return stepForm(w.header(1), whys, newPanel("Environments", pod, machines, g, domain), capacity)
}

// capacityRow is what peak pods s turn into for an env, as a row of the capacity table.
func (w *wizard) capacityRow(name, s string) string {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return errSty.Render(fmt.Sprintf("%-58s", "✗ not a number"))
	}
	pool, err := w.Size(name, s)
	if err != nil { // the full reason is in the Why panel
		return errSty.Render(fmt.Sprintf("%-58s", "✗ too many pods for one cluster"))
	}
	machine := fmt.Sprintf("%-19s", pool.MachineType) // padded before colouring, which adds invisible bytes
	if slices.Contains(w.Spot, name) {
		machine = fmt.Sprintf("%s %s%s", pool.MachineType, warnSty.Render("spot"), strings.Repeat(" ", 19-len(pool.MachineType)-5))
	}
	most := pool.Max * pool.PodsPerNode
	return fmt.Sprintf("%-5s %s %9d  %s %-10s  ", fmt.Sprintf("%d–%d", pool.Min, pool.Max), machine, pool.PodsPerNode,
		loadBar(n, most), fmt.Sprintf("%d of %d", n, most))
}

// loadBar shows used of total in 8 cells.
func loadBar(used, total int) string {
	n := min(8, 8*used/max(total, 1))
	return okSty.Render(strings.Repeat("█", n)) + dimSty.Render(strings.Repeat("░", 8-n))
}

// capacity is the peak pods per env, under the answers that size their nodes.
func (w *wizard) capacity() (panel, map[huh.Field]why) {
	var fields []huh.Field
	whys := map[huh.Field]why{}
	for _, name := range w.EnvNames() {
		p := w.Pods[name]
		row := func() string { return w.capacityRow(name, *p) }
		in := huh.NewInput().Title(fmt.Sprintf("%-9s", name)).Inline(true).CharLimit(6).
			Description(row()).DescriptionFunc(row, p).
			Value(p).
			Validate(func(s string) error {
				_, err := w.Size(name, s)
				return err
			})
		fields = append(fields, in)

		def, _ := strconv.Atoi(cmp.Or(flow.DefaultPeakPods[name], "50"))
		whys[in] = func() (string, string) {
			text := w.Whys()["pods"].Text + "\n" + dimSty.Render(fmt.Sprintf("e.g. 10 services × %d replicas = %d", def/10, def))
			if pool, err := w.Size(name, *p); err != nil {
				text += "\n\n" + errSty.Render("✗ "+err.Error())
			} else {
				text += fmt.Sprintf("\n\n→ %d pods of %s size fit a %s, so %d to %d nodes, up to %d pods.",
					pool.PodsPerNode, w.Base.PodSize, pool.MachineType, pool.Min, pool.Max, pool.Max*pool.PodsPerNode)
			}
			return "peak pods for " + name, text
		}
	}
	cap := newPanel("Capacity · type peak pods on the right, cplan sizes the nodes", fields...).full()
	cap.head = dimSty.Render(fmt.Sprintf("  %-8s %-5s %-19s %9s  %-19s %s",
		"env", "nodes", "machine", "pods/node", "room at peak", "enter ↓"))
	return cap, whys
}

func (w *wizard) network() *huh.Form {
	w.Sync()
	names := w.EnvNames()
	opts := avoidOptions(w.AvoidRanges())

	keep := huh.NewMultiSelect[string]().Title("Don't use").Options(opts...).
		// huh sizes an unsized option list as options minus title lines, hiding some: size it exactly.
		Height(len(opts) + 1).Value(&w.Avoid)
	other := huh.NewInput().Title(fmt.Sprintf("%-9s", "Other")).Inline(true).
		Placeholder("e.g. 10.20.0.0/16").Value(&w.Other).
		Validate(func(s string) error {
			w.Other = s
			return w.CheckBlocks()
		})
	shared := huh.NewConfirm().Title("Shared VPC").Inline(true).Affirmative("on").Negative("off").Value(&w.Base.SharedVPC)
	fields := []huh.Field{shared, keep, other}
	whys := map[huh.Field]why{
		shared: w.whyOf("sharedVpc"),
		keep:   w.whyOf("avoid"),
		other:  w.whyOf("other"),
	}

	// Suggestions move as ranges are reserved or other blocks pinned.
	bindings := []any{&w.Avoid, &w.Other}
	for _, n := range names {
		bindings = append(bindings, w.Blocks[n])
	}
	for _, name := range names {
		p := w.Blocks[name]
		tag := func() string {
			if strings.TrimSpace(*p) == "" {
				return "auto  "
			}
			return "pinned"
		}
		in := huh.NewInput().Title(fmt.Sprintf("%-9s", name)).Inline(true).
			Description(tag()).DescriptionFunc(tag, p).
			Value(p).
			// Seed it: huh only runs PlaceholderFunc once a binding changes.
			Placeholder(w.Suggested()[name]).
			PlaceholderFunc(func() string { return w.Suggested()[name] }, bindings).
			Validate(func(s string) error {
				*p = s // huh stores the value after validating; check the plan with it
				return w.CheckBlocks()
			})
		fields = append(fields, in)
		whys[in] = func() (string, string) {
			text := w.Whys()["blocks"].Text
			if b, err := netip.ParsePrefix(w.Suggested()[name]); err == nil {
				text += "\n\n" + w.BlockReason(name) + "\n→ " + b.String() + ", with " + plan.NextRegion(b).String() + " kept free for a 2nd region."
			}
			return "block for " + name, text
		}
	}

	return stepForm(w.header(2), whys,
		newInfoPanel("Address plan · 10.0.0.0/8", w.addressPlan).full(),
		newPanel("Network", fields...),
	)
}

// addressPlan lists what each part of 10.0.0.0/8 is used for, as the answers stand.
func (w *wizard) addressPlan() string {
	ap, err := w.AddressPlan()
	if err != nil {
		return errSty.Render(err.Error())
	}

	row := func(cidr, what string) string { return fmt.Sprintf("%-16s %s", cidr, what) }
	var lines []string
	for _, r := range ap.Rows {
		switch r.Kind {
		case "hub":
			lines = append(lines, row(r.CIDR, "hub: "+r.Why))
		case "env":
			pinned := ""
			if r.Pinned {
				pinned = pinSty.Render("pinned") + ", "
			}
			lines = append(lines, row(r.CIDR, fmt.Sprintf("%-5s %-21s %s", r.Env, r.Size,
				dimSty.Render("(")+pinned+dimSty.Render(r.Spare+" kept for a 2nd region)"))))
		default:
			lines = append(lines, row(r.CIDR, errSty.Render("not used: ")+r.Why))
		}
	}
	return strings.Join(append(lines, row("free", fmt.Sprintf("%d of 256 /16 blocks, first %s", ap.Free, ap.FirstFree))), "\n")
}
