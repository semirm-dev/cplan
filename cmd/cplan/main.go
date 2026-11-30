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
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"

	"cplan/plan"
)

var (
	accent   = lipgloss.Color("#7D56F4")
	titleSty = lipgloss.NewStyle().Bold(true).Foreground(accent)
	dimSty   = lipgloss.NewStyle().Faint(true)
	errSty   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FF5F87"))
	okSty    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#04B575"))
	theme    = huh.ThemeFunc(cplanTheme)

	// k8sRanges clash when you route to self-managed clusters; never ticked by default.
	k8sRanges = []avoidRange{
		{"10.96.0.0/12", "kubeadm / kind Services", false},
		{"10.244.0.0/16", "flannel pods", false},
		{"10.42.0.0/15", "k3s / RKE2", false},
	}

	defaultPeakPods = map[string]string{"dev": "20", "stg": "50", "prod": "100"}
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
			if err := writeFiles(out, res.files); err != nil {
				return err
			}
			lipgloss.Println(okSty.Render(fmt.Sprintf("✓ Wrote %d files to %s", len(res.files), out)) +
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

func askProvider() (provider, error) {
	var opts []huh.Option[string]
	for _, p := range providers {
		opts = append(opts, huh.NewOption(p.label, p.key))
	}

	key := providers[0].key
	sel := huh.NewSelect[string]().
		Title("Cloud provider").
		Description("Where the clusters will run. Everything after this (regions, machine types, managed services, Terraform) is generated for that cloud.").
		Options(opts...).
		Value(&key).
		Validate(func(k string) error {
			if p := byKey(k); p.build == nil {
				return fmt.Errorf("%s isn't supported yet", p.label)
			}
			return nil
		})
	if err := stepForm(header("plan a Kubernetes platform, get Terraform and steps", nil, 0), newPanel("Cloud", sel)).Run(); err != nil {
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

// sizing describes what a peak pod count turns into, live while typing.
func sizing(prov provider, s, example string, a plan.Answers, ha bool) string {
	pool, err := peakPods(prov, s, a, ha)
	if err != nil {
		return example + "\n→ " + err.Error()
	}
	return example + fmt.Sprintf("\n→ %d to %d nodes of %s, %d pods fit on each", pool.Min, pool.Max, pool.MachineType, pool.PodsPerNode)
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
