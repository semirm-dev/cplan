// Package flow is what the cplan web page drives: the answers as typed, their checks
// and the views derived from them. The page only binds fields and renders.
package flow

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cplan/plan"
)

var (
	// K8sRanges clash when you route to self-managed clusters; never ticked by default.
	K8sRanges = []Range{
		{"10.96.0.0/12", "kubeadm / kind Services", false},
		{"10.244.0.0/16", "flannel pods", false},
		{"10.42.0.0/15", "k3s / RKE2", false},
	}

	azureSize = regexp.MustCompile(`^(Standard_[A-Z]+)\d+`)

	DefaultPeakPods = map[string]string{"dev": "20", "stg": "50", "prod": "100"}
)

// State holds every answer as typed, so a frontend can bind its fields to it and any
// step can be shown again with what was answered before.
type State struct {
	Prov Provider
	// Base holds the single-valued answers; Envs and Reserved come from the fields below.
	Base     plan.Answers
	Envs     string             // comma-separated env names
	HA       []string           // env names
	Prod     []string           // env names
	Spot     []string           // env names
	HTTPS    []string           // env names
	CI       bool               // GitHub Actions may push images; Base.GitHubRepo says from where
	Machines map[string]string  // node machine family per env name
	Pods     map[string]*string // peak pods per env name; pointers so fields can bind to them
	Blocks   map[string]*string // per env name, a pinned block or empty for the suggestion
	NodeMin  map[string]string  // per env name, the app node pool floor or empty for the calculated one
	NodeMax  map[string]string  // per env name, the app node pool ceiling or empty for the calculated one
	MaxPods  map[string]string  // per env name, max pods per node or empty for the provider's default
	Budget   map[string]string  // per env name, monthly budget or empty
	Email    map[string]string  // per env name, who gets the budget alerts
	Avoid    []string           // ticked CIDRs from AvoidRanges
	Other    string             // more ranges to keep clear, comma-separated
	Kubectl  string             // ranges kubectl may connect from, comma-separated; only asked with Prov.PublicAPI
}

func New(prov Provider) *State {
	s := &State{
		Prov: prov,
		Base: plan.Answers{
			Prefix:   "acme",
			Region:   prov.DefaultRegion,
			Database: plan.DatabaseNone,
			PodSize:  plan.PodMedium,
		},
		Envs:     "dev,stg,prod",
		Pods:     map[string]*string{},
		Blocks:   map[string]*string{},
		Machines: map[string]string{},
		NodeMin:  map[string]string{},
		NodeMax:  map[string]string{},
		MaxPods:  map[string]string{},
		Budget:   map[string]string{},
		Email:    map[string]string{},
	}
	for _, r := range s.AvoidRanges() {
		if r.On {
			s.Avoid = append(s.Avoid, r.CIDR)
		}
	}
	s.Sync()
	return s
}

// EnvNames are the env names as typed, in order.
func (s *State) EnvNames() []string { return SplitList(s.Envs) }

// AvoidRanges are the ranges offered to keep clear.
func (s *State) AvoidRanges() []Range { return append(slices.Clone(s.Prov.Avoid), K8sRanges...) }

// Sync gives new env names their defaults (dev on Spot with the cheapest family, the rest HA on
// HAFamily, prod marked prod) and forgets
// removed ones, keeping what was chosen for the envs that stayed.
func (s *State) Sync() {
	names := s.EnvNames()
	for _, n := range names {
		// Also after switching clouds, when the page drops the old cloud's families.
		if s.Machines[n] == "" {
			s.Machines[n] = cmp.Or(s.Prov.HAFamily, s.Prov.Families[0].Value)
			if n == "dev" {
				s.Machines[n] = s.Prov.Families[0].Value
			}
		}
		if s.Pods[n] != nil {
			continue
		}
		p := cmp.Or(DefaultPeakPods[n], "50")
		s.Pods[n] = &p
		s.Blocks[n] = new(string)
		if n == "dev" {
			s.Spot = append(s.Spot, n)
		} else {
			s.HA = append(s.HA, n)
		}
		if n == "prod" {
			s.Prod = append(s.Prod, n)
		}
	}
	for n := range s.Pods {
		if !slices.Contains(names, n) {
			delete(s.Pods, n)
			delete(s.Blocks, n)
			delete(s.Machines, n)
			delete(s.NodeMin, n)
			delete(s.NodeMax, n)
			delete(s.MaxPods, n)
			delete(s.Budget, n)
			delete(s.Email, n)
		}
	}
	gone := func(e string) bool { return !slices.Contains(names, e) }
	if gone(s.Base.Ops) {
		s.Base.Ops = ""
	}
	s.HA, s.Prod, s.Spot, s.HTTPS = slices.DeleteFunc(s.HA, gone), slices.DeleteFunc(s.Prod, gone), slices.DeleteFunc(s.Spot, gone), slices.DeleteFunc(s.HTTPS, gone)
}

func (s *State) Answers() (plan.Answers, error) {
	s.Sync()
	return s.answersWith(s.Other)
}

// Build turns the answers into the provider's plan and files.
func (s *State) Build() (Result, error) {
	a, err := s.Answers()
	if err != nil {
		return Result{}, err
	}
	return s.Prov.Build(a)
}

// Errors are the problems with the answers as typed, by field: prefix, envs, region,
// domain, githubRepo, pods.<env>, budget.<env>, email.<env>, kubectlCidrs and network.
func (s *State) Errors() map[string]string {
	s.Sync()
	errs := map[string]string{}
	add := func(field string, err error) {
		if err != nil {
			errs[field] = err.Error()
		}
	}

	add("prefix", plan.CheckPrefix(s.Base.Prefix))
	add("envs", plan.CheckEnvs(s.EnvNames()))
	add("region", s.Prov.CheckRegion(s.Base.Region))
	add("domain", s.CheckDomain(s.Base.Domain))
	if s.CI {
		add("githubRepo", plan.CheckRepo(s.Base.GitHubRepo))
	}
	for _, n := range s.EnvNames() {
		_, err := s.Size(n)
		add("pods."+n, err)
		if b, err := count("budget", s.Budget[n]); err != nil {
			add("budget."+n, err)
		} else if b > 0 {
			add("email."+n, plan.CheckEmails(SplitList(s.Email[n])))
		}
	}
	if s.Prov.PublicAPI {
		add("kubectlCidrs", plan.CheckKubectlCIDRs(SplitList(s.Kubectl)))
	}
	add("network", s.CheckBlocks())
	return errs
}

// CheckDomain checks the domain, which only matters when an env has HTTPS.
func (s *State) CheckDomain(d string) error {
	if len(s.HTTPS) == 0 {
		return nil
	}
	return plan.CheckDomain(d)
}

// Size is env name's app node pool: sized from its peak pods, then its node min and max.
func (s *State) Size(name string) (plan.NodePool, error) {
	n, err := strconv.Atoi(strings.TrimSpace(*s.Pods[name]))
	if err != nil {
		return plan.NodePool{}, errors.New("enter a number of pods")
	}
	lo, err := count("node min", s.NodeMin[name])
	if err != nil {
		return plan.NodePool{}, err
	}
	hi, err := count("node max", s.NodeMax[name])
	if err != nil {
		return plan.NodePool{}, err
	}
	mp, err := count("max pods per node", s.MaxPods[name])
	if err != nil {
		return plan.NodePool{}, err
	}

	ha := slices.Contains(s.HA, name)
	pool, err := s.Prov.SizeNodes(n, s.Base.PodSize, ha, s.Machines[name], cmp.Or(mp, s.Prov.MaxPods))
	if err != nil {
		return pool, err
	}
	return pool.Limit(lo, hi, ha, n)
}

// Suggested is each env's block with the current answers: pinned or next free.
func (s *State) Suggested() map[string]string {
	out := map[string]string{}
	a, blocks, err := s.layout()
	if err != nil {
		return out
	}
	for i, e := range a.Envs {
		out[e.Name] = blocks[i].String()
	}
	return out
}

// BlockReasons says why each env gets its block, as the answers stand, e.g.
// "needs 4 app + 1 database nodes at peak · sized for 40 nodes (8× peak) · /18 fits 64". Empty while
// an answer is invalid. All envs at once, so the blocks are laid out once.
func (s *State) BlockReasons() map[string]string {
	out := map[string]string{}
	a, err := s.Answers()
	if err != nil {
		return out
	}
	sug := s.Suggested()
	for _, e := range a.Envs {
		app, db, system, upgrade, err := s.Prov.PeakNodes(a, e)
		b, perr := netip.ParsePrefix(sug[e.Name])
		if err != nil || perr != nil {
			continue
		}

		nodes := fmt.Sprintf("needs %d nodes at peak", app)
		if db > 0 {
			nodes = fmt.Sprintf("needs %d app + %d database nodes at peak", app, db)
		}
		if system > 0 {
			nodes += fmt.Sprintf(", +%d system", system)
		}
		nodes += fmt.Sprintf(", +%d during upgrades", upgrade)
		// Slices are fixed fractions of the block, so only a smaller block puts them at other offsets.
		shape := ""
		for _, other := range a.Envs {
			if o, err := netip.ParsePrefix(sug[other.Name]); err == nil && o.Bits() < b.Bits() {
				shape = fmt.Sprintf(" · smaller than %s's /%d, so its slices sit at other offsets", other.Name, o.Bits())
				break
			}
		}

		fits := s.Prov.MaxNodes(b.Bits(), cmp.Or(e.MaxPods, s.Prov.MaxPods), e.HA)
		if e.Block.IsValid() || e.Bits != 0 {
			out[e.Name] = fmt.Sprintf("%s · your /%d fits %d%s", nodes, b.Bits(), fits, shape)
		} else {
			why := cmp.Or(s.Prov.BlockWhy, fmt.Sprintf("sized for %d nodes (%d× peak)", (app+db)*s.Prov.Headroom, s.Prov.Headroom))
			out[e.Name] = fmt.Sprintf("%s · %s · /%d fits %d%s", nodes, why, b.Bits(), fits, shape)
		}
	}
	return out
}

// CheckBlocks checks that every env gets a block that overlaps nothing.
func (s *State) CheckBlocks() error {
	a, err := s.Answers()
	if err != nil {
		return err
	}
	_, err = s.Prov.Blocks(a)
	return err
}

// AddressPlan lists what each part of 10.0.0.0/8 is used for, as the answers stand.
func (s *State) AddressPlan() (AddressPlan, error) {
	a, blocks, err := s.layout()
	if err != nil {
		return AddressPlan{}, err
	}

	out := AddressPlan{Rows: []AddressRow{{Kind: "hub", CIDR: plan.Hub.String(), Why: "VPN and shared services"}}}
	taken := []netip.Prefix{plan.Hub}
	for i, b := range blocks {
		out.Rows = append(out.Rows, AddressRow{Kind: "env", CIDR: b.String(), Env: a.Envs[i].Name, Spare: plan.NextRegion(b).String(), Pinned: a.Envs[i].Block.IsValid()})
		taken = append(taken, b, plan.NextRegion(b))
	}

	why := map[string]string{}
	for _, r := range s.AvoidRanges() {
		why[r.CIDR] = r.Why
	}
	for _, r := range a.Reserved {
		out.Rows = append(out.Rows, AddressRow{Kind: "clear", CIDR: r.String(), Why: cmp.Or(why[r.String()], "already in use")})
		taken = append(taken, r)
	}

	for i := range 256 {
		b := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i), 0, 0}), 16)
		if !slices.ContainsFunc(taken, b.Overlaps) {
			if out.Free++; out.FirstFree == "" {
				out.FirstFree = b.String()
			}
		}
	}
	return out, nil
}

// answersWith is Answers with other as the Other ranges.
func (s *State) answersWith(other string) (plan.Answers, error) {
	a := s.Base
	var err error
	if !s.CI {
		a.GitHubRepo = ""
	} else if err := plan.CheckRepo(a.GitHubRepo); err != nil {
		return a, fmt.Errorf("GitHub repo %q: %w", a.GitHubRepo, err)
	}
	if a.Reserved, err = s.reserved(other); err != nil {
		return a, err
	}
	if s.Prov.PublicAPI {
		a.KubectlCIDRs = SplitList(s.Kubectl)
	}
	a.Envs = nil
	for _, name := range s.EnvNames() {
		n, err := strconv.Atoi(strings.TrimSpace(*s.Pods[name]))
		if err != nil {
			return a, fmt.Errorf("%s: peak pods %q is not a number", name, *s.Pods[name])
		}
		e := plan.EnvAnswer{Name: name, HA: slices.Contains(s.HA, name), Prod: slices.Contains(s.Prod, name), Machines: s.Machines[name], Spot: slices.Contains(s.Spot, name),
			HTTPS: slices.Contains(s.HTTPS, name), PeakPods: n}
		if e.NodeMin, err = count("node min", s.NodeMin[name]); err != nil {
			return a, fmt.Errorf("%s: %w", name, err)
		}
		if e.NodeMax, err = count("node max", s.NodeMax[name]); err != nil {
			return a, fmt.Errorf("%s: %w", name, err)
		}
		if e.MaxPods, err = count("max pods per node", s.MaxPods[name]); err != nil {
			return a, fmt.Errorf("%s: %w", name, err)
		}
		if e.Budget, err = count("budget", s.Budget[name]); err != nil {
			return a, fmt.Errorf("%s: %w", name, err)
		}
		e.AlertEmails = SplitList(s.Email[name])
		if b := strings.TrimSpace(*s.Blocks[name]); strings.HasPrefix(b, "/") {
			if e.Bits, err = strconv.Atoi(b[1:]); err != nil || e.Bits == 0 {
				return a, fmt.Errorf("%s: %q is not a size, e.g. /18", name, b)
			}
		} else if b != "" {
			if e.Block, err = netip.ParsePrefix(b); err != nil || !e.Block.Addr().Is4() {
				return a, fmt.Errorf("%s: %q is not a CIDR, e.g. 10.50.0.0/16", name, b)
			}
			if m := e.Block.Masked(); m != e.Block {
				return a, fmt.Errorf("%s: %s must start on a multiple of its size: use %s or %s", name, b, m, plan.NextRegion(m))
			}
		}
		a.Envs = append(a.Envs, e)
	}
	return a, nil
}

// reserved is every range kept clear: the ticked ones and other. Only offered ranges
// count as ticked, so Avoid can come from an untrusted page.
func (s *State) reserved(other string) ([]netip.Prefix, error) {
	extra, err := parseRanges(other)
	if err != nil {
		return nil, err
	}

	var out []netip.Prefix
	for _, r := range s.AvoidRanges() {
		if slices.Contains(s.Avoid, r.CIDR) {
			out = append(out, netip.MustParsePrefix(r.CIDR))
		}
	}
	return append(out, extra...), nil
}

// layout is the answers and each env's block as they stand. A half-typed Other range
// is left out, so the plan doesn't go blank while it's being typed; its own check
// still rejects it.
func (s *State) layout() (plan.Answers, []netip.Prefix, error) {
	s.Sync()
	other := s.Other
	if _, err := parseRanges(other); err != nil {
		other = ""
	}
	a, err := s.answersWith(other)
	if err != nil {
		return a, nil, err
	}
	blocks, err := s.Prov.Blocks(a)
	return a, blocks, err
}

// AddressPlan is what each part of 10.0.0.0/8 is used for.
type AddressPlan struct {
	Rows      []AddressRow
	Free      int    // free /16 blocks
	FirstFree string // the first free /16, empty if none
}

// AddressRow is one used range: the hub, an env's block or a range kept clear.
type AddressRow struct {
	Kind   string // "hub", "env" or "clear"
	CIDR   string
	Env    string // env rows: the env's name
	Spare  string // env rows: the /16 kept free for a 2nd region
	Pinned bool   // env rows: the user typed the block
	Why    string // hub and kept-clear rows
}

// Checks flags what is worth a second look before writing, from a Result's rows. Envs
// are least important first, so the last one is treated as prod. spotNotice is how long
// before the cloud takes a Spot node back.
func Checks(rows [][]string, spotNotice string) []string {
	last := rows[len(rows)-1]
	lastMachine, lastSpot := strings.CutSuffix(last[ColMachine], " (spot)")

	var out []string
	if last[ColHA] != "yes" {
		out = append(out, fmt.Sprintf("%s isn't HA: one zone outage takes it down", last[ColEnv]))
	}
	if lastSpot {
		out = append(out, fmt.Sprintf("%s runs on Spot: its nodes can vanish with %s warning", last[ColEnv], spotNotice))
	}
	for _, r := range rows[:len(rows)-1] {
		if m, _ := strings.CutSuffix(r[ColMachine], " (spot)"); r[ColHA] == "yes" && family(m) != family(lastMachine) {
			out = append(out, fmt.Sprintf("%s has HA but runs %s machines while %s runs %s: it won't catch problems specific to %s's machines",
				r[ColEnv], family(m), last[ColEnv], family(lastMachine), last[ColEnv]))
		}
	}
	if len(rows) > 1 && last[ColHostname] != "" && !slices.ContainsFunc(rows[:len(rows)-1], func(r []string) bool { return r[ColHostname] != "" }) {
		out = append(out, fmt.Sprintf("only %s has HTTPS: certificate and Gateway changes get their first try there", last[ColEnv]))
	}
	return out
}

// family is a machine type without its size: e2-standard for e2-standard-8, m6a for m6a.xlarge,
// Standard_Das_v5 for Standard_D4as_v5.
func family(machine string) string {
	if i := strings.LastIndexAny(machine, "-."); i >= 0 {
		return machine[:i]
	}
	return azureSize.ReplaceAllString(machine, "$1")
}

func SplitList(s string) []string {
	var out []string
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func parseRanges(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range SplitList(s) {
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

// count reads an optional whole number: empty is zero.
func count(what, v string) (int, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s %q is not a number", what, v)
	}
	return n, nil
}
