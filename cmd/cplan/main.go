// cplan asks a few questions about a Kubernetes platform (cloud, envs, HA, load,
// database, public entrypoint) and writes the address plan, Terraform, manifests
// and step-by-step instructions to a directory.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"

	"cplan/plan"
)

var (
	accent   = lipgloss.Color("#7D56F4")
	titleSty = lipgloss.NewStyle().Bold(true).Foreground(accent)
	dimSty   = lipgloss.NewStyle().Faint(true)
	errSty   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FF5F87"))
	okSty    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#04B575"))
	theme    = huh.ThemeFunc(huh.ThemeCharm)

	// k8sRanges clash when you route to self-managed clusters; never ticked by default.
	k8sRanges = []avoidRange{
		{"10.96.0.0/12", "kubeadm / kind Service range (self-managed k8s you route to)", false},
		{"10.244.0.0/16", "kubeadm / flannel pod range", false},
		{"10.42.0.0/15", "k3s / RKE2 pod and Service ranges", false},
	}

	defaultPeakPods = map[string]string{"dev": "20", "stg": "50", "prod": "100"}
)

func main() {
	out := flag.String("out", "infra", "directory to write into; must be missing or empty")
	flag.Parse()

	err := run(*out)
	if errors.Is(err, huh.ErrUserAborted) {
		lipgloss.Println(dimSty.Render("Cancelled, nothing written."))
		return
	}
	if err != nil {
		lipgloss.Fprintln(os.Stderr, errSty.Render("cplan: "+err.Error()))
		os.Exit(1)
	}
}

func run(out string) error {
	if err := checkEmpty(out); err != nil {
		return err
	}

	lipgloss.Println(titleSty.Render("cplan") + dimSty.Render(" · plan a Kubernetes platform, get Terraform and steps"))

	prov, err := askProvider()
	if err != nil {
		return err
	}

	a, err := ask(prov)
	if err != nil {
		return err
	}

	res, err := prov.build(a)
	if err != nil {
		return err
	}

	lipgloss.Println(summary(res))

	write := true
	confirm := huh.NewConfirm().
		Title(fmt.Sprintf("Write %d files to %s?", len(res.files), out)).
		Affirmative("Write").
		Negative("Cancel").
		Value(&write)
	if err := huh.NewForm(huh.NewGroup(confirm)).WithTheme(theme).Run(); err != nil {
		return err
	}
	if !write {
		return huh.ErrUserAborted
	}

	if err := writeFiles(out, res.files); err != nil {
		return err
	}

	lipgloss.Println(okSty.Render(fmt.Sprintf("✓ Wrote %d files to %s", len(res.files), out)) +
		dimSty.Render(" · next: "+filepath.Join(out, "STEPS.md")))
	return nil
}

func askProvider() (provider, error) {
	var opts []huh.Option[string]
	for _, p := range providers {
		opts = append(opts, huh.NewOption(p.label, p.key))
	}

	key := providers[0].key
	sel := huh.NewSelect[string]().
		Title("Cloud provider").
		Description("Where the clusters will run. Everything after this (regions, machine types, managed services,\n" +
			"Terraform) is generated for that cloud.").
		Options(opts...).
		Value(&key).
		Validate(func(k string) error {
			if p := byKey(k); p.build == nil {
				return fmt.Errorf("%s isn't supported yet", p.label)
			}
			return nil
		})
	if err := huh.NewForm(huh.NewGroup(sel)).WithTheme(theme).Run(); err != nil {
		return provider{}, err
	}

	return byKey(key), nil
}

func byKey(key string) provider {
	for _, p := range providers {
		if p.key == key {
			return p
		}
	}
	return provider{}
}

func ask(prov provider) (plan.Answers, error) {
	a := plan.Answers{
		Prefix:   "acme",
		Region:   prov.defaultRegion,
		Database: plan.DatabaseManaged,
		PodSize:  plan.PodMedium,
		Ingress:  true,
		Domain:   "example.com",
	}
	a.Machines = prov.families[0].Value
	envs := "dev,stg,prod"
	var ha, spot []string

	basics := huh.NewForm(
		huh.NewGroup(
			huh.NewInput().
				Title("Name prefix").
				Description("Projects/accounts become <prefix>-<env>, Terraform state goes to <prefix>-tfstate.\n"+
					"Those names are global, so use something unique to your org.").
				Value(&a.Prefix).
				Validate(plan.CheckPrefix),
			huh.NewInput().
				Title("Environments").
				Description("Comma-separated, least important first (that's the apply order).\n"+
					"Each env gets its own project and network: a hard boundary for IAM, quotas and mistakes.\n"+
					"Recommended: dev,stg,prod. Keep stg shaped like prod so upgrades get tested there first.").
				Value(&envs).
				Validate(func(s string) error { return plan.CheckEnvs(splitList(s)) }),
			huh.NewInput().
				Title("Region").
				Description(prov.regionHelp).
				Value(&a.Region).
				Validate(prov.checkRegion),
		),
		huh.NewGroup(
			huh.NewSelect[plan.Database]().
				Title("Postgres").
				Description(prov.managedDB+": the cloud runs failover, patching, backups and point-in-time recovery.\n"+
					"  Private IP only. Pricier, less control (extensions, superuser). Recommended default.\n"+
					"CloudNativePG: operator inside the cluster, on dedicated nodes, backups to object storage.\n"+
					"  Cheaper and fully yours, but failover drills, restores and major upgrades become your job.\n"+
					"None: no database, or it lives somewhere else.").
				Options(
					huh.NewOption(prov.managedDB+" (managed)", plan.DatabaseManaged),
					huh.NewOption("CloudNativePG (in-cluster operator)", plan.DatabaseCNPG),
					huh.NewOption("None", plan.DatabaseNone),
				).
				Value(&a.Database),
			huh.NewConfirm().
				Title("Public HTTPS entrypoint?").
				Description("Static IP, managed TLS cert and a Gateway with HTTP→HTTPS redirect.\n"+
					"Recommended for anything users reach from the internet.\n"+
					"Skip it for internal-only clusters or when another edge already handles traffic.").
				Value(&a.Ingress),
		),
		huh.NewGroup(
			huh.NewInput().
				Title("Base domain").
				Description("prod serves app.<domain>, other envs app.<env>.<domain>.\n"+
					"Afterwards you add an A record and a CNAME (for the cert) per env.").
				Value(&a.Domain).
				Validate(plan.CheckDomain),
		).WithHideFunc(func() bool { return !a.Ingress }),
		huh.NewGroup(
			huh.NewMultiSelect[string]().
				Title("High availability").
				Description("Selected envs get a regional cluster: control plane and nodes in 3 zones, no API downtime\n"+
					"during upgrades, survives a zone outage. Managed Postgres gets a standby with automatic failover,\n"+
					"CloudNativePG gets 3 instances, one per zone.\n"+
					"Costs roughly 2-3x. Recommended: prod and stg (so stg tests what prod runs), dev stays zonal.").
				OptionsFunc(func() []huh.Option[string] {
					var opts []huh.Option[string]
					for _, e := range splitList(envs) {
						opts = append(opts, huh.NewOption(e, e).Selected(e != "dev"))
					}
					return opts
				}, &envs).
				Value(&ha),
			huh.NewMultiSelect[string]().
				Title("Cheaper nodes that can be interrupted (Spot)").
				Description("Ticked envs run on Spot VMs: Google's spare machines at 60-91% off. Google can take one back\n"+
					"at any time with 30s warning; its pods restart on another node, so the app blips briefly.\n"+
					"Recommended for dev. Unticked envs get regular machines that are never taken away.").
				OptionsFunc(func() []huh.Option[string] {
					var opts []huh.Option[string]
					for _, e := range splitList(envs) {
						opts = append(opts, huh.NewOption(e, e).Selected(e == "dev"))
					}
					return opts
				}, &envs).
				Value(&spot),
			huh.NewSelect[plan.PodSize]().
				Title("Typical app pod").
				Description("What an average app pod requests (resources.requests in your Deployments).\n"+
					"Not sure? Medium is a sane middle. Sets how many pods fit on a node, so node count and type.").
				Options(
					huh.NewOption("Small  · 250m CPU, 512Mi   (lean Go/Node APIs, workers)", plan.PodSmall),
					huh.NewOption("Medium · 500m CPU, 1Gi     (typical Python/JVM services)", plan.PodMedium),
					huh.NewOption("Large  · 1 CPU, 2Gi        (heavy JVM, data processing)", plan.PodLarge),
				).
				Value(&a.PodSize),
			huh.NewSelect[string]().
				Title("Node machines").
				Description("The machine family for app nodes; cplan picks the size. Same family in every env,\n"+
					"so stg behaves like prod. Not sure? e2-standard is the cheapest and fine to start with.").
				Options(prov.families...).
				Value(&a.Machines),
		),
	).WithTheme(theme)

	if err := basics.Run(); err != nil {
		return a, err
	}

	names := splitList(envs)
	pods := make([]string, len(names))
	avoid := defaultAvoid(prov)
	other := ""

	load := []huh.Field{
		huh.NewNote().Title("Expected load").Description(prov.sizingHelp),
	}
	for i, name := range names {
		pods[i] = defaultPeakPods[name]
		if pods[i] == "" {
			pods[i] = "50"
		}
		envHA := slices.Contains(ha, name)
		def, _ := strconv.Atoi(pods[i])
		example := fmt.Sprintf("e.g. 10 services × %d replicas = %d", def/10, def)

		load = append(load, huh.NewInput().
			Title(name+": peak app pods").
			// Seed the text: huh sizes the group before DescriptionFunc first runs.
			Description(sizing(prov, pods[i], example, a, envHA)).
			DescriptionFunc(func() string { return sizing(prov, pods[i], example, a, envHA) }, &pods[i]).
			Value(&pods[i]).
			Validate(func(s string) error {
				_, err := peakPods(prov, s, a, envHA)
				return err
			}))
	}

	opts := avoidOptions(prov)
	avoidHelp := "Common 10.x ranges that clash when networks get connected later. Space ticks one.\n" +
		"Ranges outside 10.0.0.0/8 never clash with this plan: home/office Wi-Fi (192.168.0.0/16),\n" +
		"Docker (172.17.0.0/16), AWS default VPCs (172.31.0.0/16), Tailscale/CGNAT (100.64.0.0/10)."

	details := huh.NewForm(
		huh.NewGroup(load...),
		huh.NewGroup(
			huh.NewNote().
				Title("Address plan").
				// Seed the text, or the group is sized too short and hides the ranges below.
				Description(preview(prov, names, avoid, other)).
				DescriptionFunc(func() string { return preview(prov, names, avoid, other) }, []any{&avoid, &other}),
			huh.NewMultiSelect[string]().
				Title("Ranges to keep clear").
				Description(avoidHelp).
				Options(opts...).
				// huh sizes the option list as options minus title/description lines when unset, hiding them.
				Height(strings.Count(avoidHelp, "\n")+2+len(opts)).
				Value(&avoid),
			huh.NewInput().
				Title("Other ranges already in use").
				Description("On-prem, other clouds, VPNs, partners. Ask your network team. Comma-separated,\n"+
					"leave empty if there's nothing. e.g. 10.20.0.0/16, 10.50.0.0/15").
				Value(&other).
				Validate(func(s string) error {
					reserved, err := reservedRanges(avoid, s)
					if err != nil {
						return err
					}
					_, err = plan.Allocate(len(names), reserved)
					return err
				}),
		),
	).WithTheme(theme)

	if err := details.Run(); err != nil {
		return a, err
	}

	a.Reserved, _ = reservedRanges(avoid, other) // already validated by the form
	for i, name := range names {
		n, _ := strconv.Atoi(strings.TrimSpace(pods[i])) // already validated by the form
		a.Envs = append(a.Envs, plan.EnvAnswer{Name: name, HA: slices.Contains(ha, name), Spot: slices.Contains(spot, name), PeakPods: n})
	}

	return a, nil
}

// sizing describes what a peak pod count turns into, live while typing.
func sizing(prov provider, s, example string, a plan.Answers, ha bool) string {
	desc := "Total across all your services, " + example + ".\n" +
		"Count every replica at the busiest moment; if you autoscale (HPA), use its max.\n" +
		"Leave out Kubernetes' own system pods. A rough guess is fine.\n"

	pool, err := peakPods(prov, s, a, ha)
	if err != nil {
		return desc + "→ " + err.Error()
	}
	return desc + fmt.Sprintf("→ %d to %d nodes of %s, %d pods fit on each", pool.Min, pool.Max, pool.MachineType, pool.PodsPerNode)
}

func peakPods(prov provider, s string, a plan.Answers, ha bool) (plan.NodePool, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return plan.NodePool{}, errors.New("enter a number of pods")
	}
	return prov.sizeNodes(n, a.PodSize, ha, a.Machines)
}

func defaultAvoid(prov provider) []string {
	var out []string
	for _, r := range append(prov.avoid, k8sRanges...) {
		if r.on {
			out = append(out, r.cidr)
		}
	}
	return out
}

func avoidOptions(prov provider) []huh.Option[string] {
	var opts []huh.Option[string]
	for _, r := range append(prov.avoid, k8sRanges...) {
		opts = append(opts, huh.NewOption(fmt.Sprintf("%-15s %s", r.cidr, r.why), r.cidr))
	}
	return opts
}

// preview shows which /16 each env will get with the current answers.
func preview(prov provider, envs, avoid []string, other string) string {
	reserved, err := reservedRanges(avoid, other)
	if err != nil {
		return "Fix the ranges below to see the plan."
	}

	blocks, err := plan.Allocate(len(envs), reserved)
	if err != nil {
		return err.Error()
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\nSuggested blocks:\n", prov.splitHelp)
	for i, e := range envs {
		fmt.Fprintf(&b, "  %-6s %-14s (next %s kept free for a 2nd region)\n", e, blocks[i], plan.NextRegion(blocks[i]))
	}
	fmt.Fprintf(&b, "  %-6s %-14s (hub / VPN transit)", "hub", plan.Hub)

	return b.String()
}

func summary(res result) string {
	t := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(lipgloss.NewStyle().Foreground(accent)).
		StyleFunc(func(row, _ int) lipgloss.Style {
			s := lipgloss.NewStyle().Padding(0, 1)
			if row == table.HeaderRow {
				return s.Bold(true).Foreground(accent)
			}
			return s
		}).
		Headers(res.headers...).
		Rows(res.rows...)

	return "\n" + titleSty.Render("Plan") + dimSty.Render(" · "+res.note) + "\n" + t.String() + "\n"
}

func reservedRanges(avoid []string, other string) ([]netip.Prefix, error) {
	extra, err := parseRanges(other)
	if err != nil {
		return nil, err
	}

	var out []netip.Prefix
	for _, s := range avoid {
		out = append(out, netip.MustParsePrefix(s))
	}
	return append(out, extra...), nil
}

func parseRanges(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range splitList(s) {
		if f == "none" {
			continue
		}
		r, err := netip.ParsePrefix(f)
		if err != nil {
			return nil, fmt.Errorf("%q is not a CIDR, e.g. 192.168.0.0/16", f)
		}
		out = append(out, r.Masked())
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func checkEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check output dir: %w", err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty, pass a new -out directory", dir)
	}
	return nil
}

// writeFiles writes into a temp dir next to dir and renames it into place, so a
// failure leaves nothing behind. dir must be missing or empty (see checkEmpty).
func writeFiles(dir string, files map[string][]byte) (err error) {
	parent := filepath.Dir(filepath.Clean(dir))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, ".cplan-")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()

	for path, b := range files {
		full := filepath.Join(tmp, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}

	if err := os.Chmod(tmp, 0o755); err != nil { // MkdirTemp makes it 0700
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	// macOS won't rename onto an existing dir; Remove only deletes it if empty.
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("replace %s: %w", dir, err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return fmt.Errorf("move output into %s: %w", dir, err)
	}
	return nil
}
