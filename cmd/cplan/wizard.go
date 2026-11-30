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
	return w.answersWith(w.other)
}

// answersWith is answers with other as the Other ranges.
func (w *wizard) answersWith(other string) (plan.Answers, error) {
	a := w.a
	var err error
	if a.Reserved, err = reservedRanges(w.avoid, other); err != nil {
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
	names := func() string {
		var ps []string
		for _, e := range splitList(w.envs) {
			ps = append(ps, w.a.Prefix+"-"+e)
		}
		return "→ " + strings.Join(ps, " · ") + "\n→ state bucket " + w.a.Prefix + "-tfstate"
	}
	order := func() string { return "→ applied in order: " + strings.Join(splitList(w.envs), " → ") }
	region := func() string {
		if info := w.prov.regionInfo(w.a.Region); info != "" {
			return "→ " + info
		}
		return "→ unknown region"
	}
	hosts := func() string {
		if !w.a.Ingress {
			return "→ not used: HTTPS is off"
		}
		return "→ app." + w.a.Domain + " for prod, app.<env>." + w.a.Domain
	}

	prefix := huh.NewInput().Title("Name prefix").
		Description(names()).DescriptionFunc(names, []any{&w.a.Prefix, &w.envs}).
		Value(&w.a.Prefix).Validate(plan.CheckPrefix)
	envs := huh.NewInput().Title("Environments").
		Description(order()).DescriptionFunc(order, &w.envs).
		Value(&w.envs).Validate(func(s string) error { return plan.CheckEnvs(splitList(s)) })
	reg := huh.NewInput().Title("Region").
		Description(region()).DescriptionFunc(region, &w.a.Region).
		Value(&w.a.Region).Validate(w.prov.checkRegion)
	db := huh.NewSelect[plan.Database]().Title("Postgres").
		Options(
			huh.NewOption(fmt.Sprintf("%-15s managed failover", w.prov.managedDB), plan.DatabaseManaged),
			huh.NewOption("CloudNativePG   in-cluster, cheaper", plan.DatabaseCNPG),
			huh.NewOption("None", plan.DatabaseNone),
		).Value(&w.a.Database)
	https := huh.NewConfirm().Title("Public HTTPS").Inline(true).Affirmative("on").Negative("off").Value(&w.a.Ingress)
	domain := huh.NewInput().Title("Domain").
		Description(hosts()).DescriptionFunc(hosts, []any{&w.a.Domain, &w.a.Ingress}).
		Value(&w.a.Domain).Validate(w.checkDomain)

	whys := map[huh.Field]why{
		prefix: whyText("Name prefix", "Every environment gets its own cloud project, <prefix>-<env>: a hard boundary for "+
			"access, quotas and mistakes. Terraform keeps its state in a bucket called <prefix>-tfstate.\n\n"+
			"Project and bucket names are global across every customer of the cloud, so pick something unique "+
			"to your org: 3-20 lowercase letters, digits or hyphens."),
		envs: whyText("Environments", "Comma-separated, least important first. Terraform is applied in this order, "+
			"so a change reaches dev before prod. Each env gets its own project, network and cluster.\n\n"+
			"Most teams run dev,stg,prod and keep stg shaped like prod, so upgrades get tested there first."),
		reg: func() (string, string) {
			return "Region", "Every environment uses the same region, so stg behaves like prod. Pick the one " +
				"closest to your users that has the services you need.\n\nHA environments spread over the " +
				"region's 3 zones; the others run in its first zone.\n\n" + region()
		},
		db: whyText("Postgres", w.prov.managedDB+": the cloud runs failover, patching, backups and point-in-time "+
			"recovery. Private IP only. Costs more and gives less control (extensions, superuser). The safe default.\n\n"+
			"CloudNativePG: a Postgres operator inside the cluster, on its own nodes, backing up to object storage. "+
			"Cheaper and fully yours, but failover drills, restores and major upgrades become your job.\n\n"+
			"None: no database, or it lives somewhere else."),
		https: whyText("Public HTTPS", "Creates a static IP, a managed TLS certificate and a Gateway that redirects "+
			"HTTP to HTTPS.\n\nOn for anything people reach from the internet. Off for internal-only clusters, or "+
			"when another edge (a CDN, an existing load balancer) already takes the traffic."),
		domain: whyText("Domain", "prod serves app.<domain>, every other env app.<env>.<domain>.\n\n"+
			"After applying, you add an A record per env pointing at its IP, and a CNAME that proves you own the "+
			"domain so the certificate can be issued. STEPS.md lists both. Ignored when HTTPS is off."),
	}
	return stepForm(w.header(0), whys, newPanel("Project", prefix, envs, reg, db, https, domain))
}

func (w *wizard) environments() *huh.Form {
	w.syncEnvs()
	g := newGrid(splitList(w.envs), gridColumn{"HA", &w.ha}, gridColumn{"Spot", &w.spot})
	pod := huh.NewSelect[plan.PodSize]().Title("Typical pod").
		Options(
			huh.NewOption("Small   250m CPU, 512Mi", plan.PodSmall),
			huh.NewOption("Medium  500m CPU, 1Gi", plan.PodMedium),
			huh.NewOption("Large   1 CPU, 2Gi", plan.PodLarge),
		).Value(&w.a.PodSize)
	machines := huh.NewSelect[string]().Title("Machines").Options(w.prov.families...).Value(&w.a.Machines)

	whys := map[huh.Field]why{
		g: func() (string, string) {
			env, col := g.cell()
			state := "off"
			if slices.Contains(map[string][]string{"HA": w.ha, "Spot": w.spot}[col], env) {
				state = "on"
			}
			if col == "HA" {
				return "HA for " + env, "A regional cluster: control plane and nodes spread over 3 zones. It survives " +
					"a zone outage and the Kubernetes API stays up during upgrades. Managed Postgres gets a standby " +
					"in another zone; CloudNativePG runs 3 instances, one per zone.\n\nCosts roughly 2-3x the nodes " +
					"and database.\n\nMost teams: on for prod and stg (so stg tests what prod runs), off for dev.\n\n" +
					"→ " + env + ": " + state
			}
			return "Spot for " + env, "Spare cloud capacity at 60-91% off. The cloud can take a node back at any " +
				"time with 30 seconds' warning; its pods restart on another node, so the app blips briefly. Same " +
				"machines, one setting on the node pool.\n\nMost teams: on for dev, off for prod. Run at least 2 " +
				"replicas of anything that must stay up.\n\n→ " + env + ": " + state
		},
		pod: whyText("Typical pod", "What an average app pod asks for in resources.requests. It decides how many "+
			"pods fit on a node, so the machine size and node count on the next step.\n\n"+
			"Small: lean Go or Node APIs, workers. Medium: typical Python or JVM services. Large: heavy JVM, data "+
			"processing. Not sure? Medium."),
		machines: whyText("Machines", "The machine family for app nodes; cplan picks the size per env. Every env "+
			"uses the same family, so stg behaves like prod.\n\ne2: cheapest list price, older CPUs; fine for dev "+
			"and most apps. n2d: AMD, faster than e2 for a bit more; balanced prod. t2d: a full physical core per "+
			"vCPU; strong for scale-out web and APIs. n4: newest Intel, boots from Hyperdisk (cplan sets that)."),
	}
	return stepForm(w.header(1), whys, newPanel("Environments", g, pod, machines))
}

// capacityRow is what peak pods s turn into for an env, as a row of the capacity table.
func (w *wizard) capacityRow(name, s string) string {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return errSty.Render(fmt.Sprintf("%-58s", "✗ not a number"))
	}
	pool, err := peakPods(w.prov, s, w.a, slices.Contains(w.ha, name))
	if err != nil { // the full reason is in the Why panel
		return errSty.Render(fmt.Sprintf("%-58s", "✗ too many pods for one cluster"))
	}
	machine := fmt.Sprintf("%-19s", pool.MachineType) // padded before colouring, which adds invisible bytes
	if slices.Contains(w.spot, name) {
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

func (w *wizard) capacity() *huh.Form {
	w.syncEnvs()
	var fields []huh.Field
	whys := map[huh.Field]why{}
	for _, name := range splitList(w.envs) {
		p := w.pods[name]
		row := func() string { return w.capacityRow(name, *p) }
		in := huh.NewInput().Title(fmt.Sprintf("%-9s", name)).Inline(true).CharLimit(6).
			Description(row()).DescriptionFunc(row, p).
			Value(p).
			Validate(func(s string) error {
				_, err := peakPods(w.prov, s, w.a, slices.Contains(w.ha, name))
				return err
			})
		fields = append(fields, in)

		def, _ := strconv.Atoi(cmp.Or(defaultPeakPods[name], "50"))
		whys[in] = func() (string, string) {
			text := "Every replica of every service at the busiest moment; with an HPA, use its max. Leave out " +
				"Kubernetes' own system pods. A rough guess is fine: the autoscaler moves between min and max.\n" +
				dimSty.Render(fmt.Sprintf("e.g. 10 services × %d replicas = %d", def/10, def)) + "\n\n" +
				w.prov.sizingHelp
			if pool, err := peakPods(w.prov, *p, w.a, slices.Contains(w.ha, name)); err != nil {
				text += "\n\n" + errSty.Render("✗ "+err.Error())
			} else {
				text += fmt.Sprintf("\n\n→ %d pods of %s size fit a %s, so %d to %d nodes, up to %d pods.",
					pool.PodsPerNode, w.a.PodSize, pool.MachineType, pool.Min, pool.Max, pool.Max*pool.PodsPerNode)
			}
			return "peak pods for " + name, text
		}
	}
	cap := newPanel("Capacity · type peak pods on the right, cplan sizes the nodes", fields...).full()
	cap.head = dimSty.Render(fmt.Sprintf("  %-8s %-5s %-19s %9s  %-19s %s",
		"env", "nodes", "machine", "pods/node", "room at peak", "enter ↓"))
	return stepForm(w.header(2), whys, cap)
}

// suggested is each env's block with the current answers: pinned or next free.
func (w *wizard) suggested() map[string]string {
	out := map[string]string{}
	a, blocks, err := w.layout()
	if err != nil {
		return out
	}
	for i, e := range a.Envs {
		out[e.Name] = blocks[i].String()
	}
	return out
}

// layout is the answers and each env's block as they stand. A half-typed Other range
// is left out, so the plan doesn't go blank while it's being typed; its own check
// still rejects it.
func (w *wizard) layout() (plan.Answers, []netip.Prefix, error) {
	other := w.other
	if _, err := parseRanges(other); err != nil {
		other = ""
	}
	a, err := w.answersWith(other)
	if err != nil {
		return a, nil, err
	}
	blocks, err := plan.Assign(a.Envs, a.Reserved)
	return a, blocks, err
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

	keep := huh.NewMultiSelect[string]().Title("Keep clear").Options(opts...).
		// huh sizes an unsized option list as options minus title lines, hiding some: size it exactly.
		Height(len(opts) + 1).Value(&w.avoid)
	other := huh.NewInput().Title(fmt.Sprintf("%-9s", "Other")).Inline(true).
		Placeholder("e.g. 10.20.0.0/16").Value(&w.other).
		Validate(func(s string) error {
			w.other = s
			return w.checkBlocks()
		})
	fields := []huh.Field{keep, other}
	whys := map[huh.Field]why{
		keep: whyText("Keep clear", "10.x ranges other tools use by default. Once networks get connected (VPN, "+
			"peering, interconnect), overlapping ranges can't reach each other, and fixing that means renumbering. "+
			"Ticked ranges are never handed out.\n\nGCP default VPCs: every project's auto-mode network, ticked by "+
			"default. kind/kubeadm, flannel, k3s: only if you'll route to self-managed clusters.\n\nRanges outside "+
			"10.0.0.0/8 (home Wi-Fi, Docker, AWS default VPCs, Tailscale) never clash with this plan."),
		other: whyText("Other ranges", "Ranges already in use anywhere your clusters might connect to: on-prem, "+
			"other clouds, VPNs, partners. Your network team knows. Comma-separated, empty if none. They're kept "+
			"clear like the ticked ones."),
	}

	// Suggestions move as ranges are reserved or other blocks pinned.
	bindings := []any{&w.avoid, &w.other}
	for _, n := range names {
		bindings = append(bindings, w.blocks[n])
	}
	for _, name := range names {
		p := w.blocks[name]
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
			Placeholder(w.suggested()[name]).
			PlaceholderFunc(func() string { return w.suggested()[name] }, bindings).
			Validate(func(s string) error {
				*p = s // huh stores the value after validating; check the plan with it
				return w.checkBlocks()
			})
		fields = append(fields, in)
		whys[in] = func() (string, string) {
			text := "Empty takes the suggestion, which moves as you keep ranges clear or pin other blocks. Type a /16 " +
				"from 10.0.0.0/8 to pin it, e.g. one your network team assigned.\n\n" + w.prov.splitHelp
			if b, err := netip.ParsePrefix(w.suggested()[name]); err == nil {
				text += "\n\n→ " + b.String() + ", with " + plan.NextRegion(b).String() + " kept free for a 2nd region."
			}
			return "block for " + name, text
		}
	}

	return stepForm(w.header(3), whys,
		newInfoPanel("Address plan · 10.0.0.0/8", w.addressPlan).full(),
		newPanel("Blocks", fields...),
	)
}

// addressPlan lists what each part of 10.0.0.0/8 is used for, as the answers stand.
func (w *wizard) addressPlan() string {
	a, blocks, err := w.layout()
	if err != nil {
		return errSty.Render(err.Error())
	}

	row := func(cidr, what string) string { return fmt.Sprintf("%-16s %s", cidr, what) }
	lines := []string{row(plan.Hub.String(), "hub: VPN and shared services")}
	taken := []netip.Prefix{plan.Hub}
	for i, b := range blocks {
		pinned := ""
		if a.Envs[i].Block.IsValid() {
			pinned = pinSty.Render("pinned") + ", "
		}
		lines = append(lines, row(b.String(), fmt.Sprintf("%-5s %s", a.Envs[i].Name,
			dimSty.Render("(")+pinned+dimSty.Render(plan.NextRegion(b).String()+" kept for a 2nd region)"))))
		taken = append(taken, b, plan.NextRegion(b))
	}

	why := map[string]string{}
	for _, r := range append(w.prov.avoid, k8sRanges...) {
		why[r.cidr] = r.why
	}
	for _, r := range a.Reserved {
		what := cmp.Or(why[r.String()], "already in use")
		lines = append(lines, row(r.String(), errSty.Render("kept clear: ")+what))
		taken = append(taken, r)
	}

	free, first := 0, ""
	for i := range 256 {
		b := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i), 0, 0}), 16)
		if !slices.ContainsFunc(taken, b.Overlaps) {
			if free++; first == "" {
				first = b.String()
			}
		}
	}
	return strings.Join(append(lines, row("free", fmt.Sprintf("%d of 256 /16 blocks, first %s", free, first))), "\n")
}
