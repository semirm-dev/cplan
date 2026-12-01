// Package flow is what every cplan frontend (TUI, web, ...) drives: the answers as
// typed, their checks, the views derived from them and writing the output. Frontends
// only bind fields and render.
package flow

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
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

	DefaultPeakPods = map[string]string{"dev": "20", "stg": "50", "prod": "100"}
)

// State holds every answer as typed, so a frontend can bind its fields to it and any
// step can be shown again with what was answered before.
type State struct {
	Prov Provider
	// Base holds the single-valued answers; Envs and Reserved come from the fields below.
	Base   plan.Answers
	Envs   string             // comma-separated env names
	HA     []string           // env names
	Spot   []string           // env names
	HTTPS  []string           // env names
	Pods   map[string]*string // peak pods per env name; pointers so fields can bind to them
	Blocks map[string]*string // per env name, a pinned block or empty for the suggestion
	Avoid  []string           // ticked CIDRs from AvoidRanges
	Other  string             // more ranges to keep clear, comma-separated
}

func New(prov Provider) *State {
	s := &State{
		Prov: prov,
		Base: plan.Answers{
			Prefix:   "acme",
			Region:   prov.DefaultRegion,
			Database: plan.DatabaseNone,
			PodSize:  plan.PodMedium,
			Machines: prov.Families[0].Value,
		},
		Envs:   "dev,stg,prod",
		Pods:   map[string]*string{},
		Blocks: map[string]*string{},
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

// Sync gives new env names their defaults (dev on Spot, the rest HA) and forgets
// removed ones, keeping what was chosen for the envs that stayed.
func (s *State) Sync() {
	names := s.EnvNames()
	for _, n := range names {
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
	}
	for n := range s.Pods {
		if !slices.Contains(names, n) {
			delete(s.Pods, n)
			delete(s.Blocks, n)
		}
	}
	gone := func(e string) bool { return !slices.Contains(names, e) }
	s.HA, s.Spot, s.HTTPS = slices.DeleteFunc(s.HA, gone), slices.DeleteFunc(s.Spot, gone), slices.DeleteFunc(s.HTTPS, gone)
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
// domain, pods.<env> and network.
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
	for _, n := range s.EnvNames() {
		_, err := s.Size(n, *s.Pods[n])
		add("pods."+n, err)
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

// Size is the node pool peak pods give env name.
func (s *State) Size(name, peak string) (plan.NodePool, error) {
	n, err := strconv.Atoi(strings.TrimSpace(peak))
	if err != nil {
		return plan.NodePool{}, errors.New("enter a number of pods")
	}
	return s.Prov.SizeNodes(n, s.Base.PodSize, slices.Contains(s.HA, name), s.Base.Machines)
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

// BlockReason says why env name gets its block, as the answers stand, e.g.
// "dev: up to 4 nodes at peak + 1 database, ×8 room = 40 → /18 (fits 64)". Empty while
// an answer is invalid.
func (s *State) BlockReason(name string) string {
	a, err := s.Answers()
	if err != nil {
		return ""
	}
	i := slices.IndexFunc(a.Envs, func(e plan.EnvAnswer) bool { return e.Name == name })
	app, db, err := s.Prov.PeakNodes(a, a.Envs[i])
	b, perr := netip.ParsePrefix(s.Suggested()[name])
	if err != nil || perr != nil {
		return ""
	}

	nodes := fmt.Sprintf("%s: up to %d nodes at peak", name, app)
	if db > 0 {
		nodes += fmt.Sprintf(" + %d database", db)
	}
	fits := s.Prov.MaxNodes(b.Bits())
	if a.Envs[i].Block.IsValid() {
		return fmt.Sprintf("%s, pinned /%d (fits %d)", nodes, b.Bits(), fits)
	}
	return fmt.Sprintf("%s, ×%d room = %d → /%d (fits %d)", nodes, s.Prov.Headroom, (app+db)*s.Prov.Headroom, b.Bits(), fits)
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
		out.Rows = append(out.Rows, AddressRow{Kind: "env", CIDR: b.String(), Env: a.Envs[i].Name, Spare: plan.NextRegion(b).String(), Pinned: a.Envs[i].Block.IsValid(),
			Size: fmt.Sprintf("%s IPs, %d nodes", plan.IPs(b), s.Prov.MaxNodes(b.Bits()))})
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
	if a.Reserved, err = s.reserved(other); err != nil {
		return a, err
	}
	a.Envs = nil
	for _, name := range s.EnvNames() {
		n, err := strconv.Atoi(strings.TrimSpace(*s.Pods[name]))
		if err != nil {
			return a, fmt.Errorf("%s: peak pods %q is not a number", name, *s.Pods[name])
		}
		e := plan.EnvAnswer{Name: name, HA: slices.Contains(s.HA, name), Spot: slices.Contains(s.Spot, name),
			HTTPS: slices.Contains(s.HTTPS, name), PeakPods: n}
		if b := strings.TrimSpace(*s.Blocks[name]); b != "" {
			if e.Block, err = netip.ParsePrefix(b); err != nil {
				return a, fmt.Errorf("%s: %q is not a CIDR, e.g. 10.50.0.0/16", name, b)
			}
			e.Block = e.Block.Masked()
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
	Size   string // env rows: e.g. "8,192 IPs, 32 nodes"
	Why    string // hub and kept-clear rows
}

// Checks flags what is worth a second look before writing, from a Result's rows. Envs
// are least important first, so the last one is treated as prod.
func Checks(rows [][]string) []string {
	last := rows[len(rows)-1]
	lastMachine, lastSpot := strings.CutSuffix(last[ColMachine], " (spot)")

	var out []string
	if last[ColHA] != "yes" {
		out = append(out, fmt.Sprintf("%s isn't HA: one zone outage takes it down", last[ColEnv]))
	}
	if lastSpot {
		out = append(out, fmt.Sprintf("%s runs on Spot: its nodes can vanish with 30s warning", last[ColEnv]))
	}
	for _, r := range rows[:len(rows)-1] {
		if m, _ := strings.CutSuffix(r[ColMachine], " (spot)"); r[ColHA] == "yes" && m != lastMachine {
			out = append(out, fmt.Sprintf("%s has HA but runs %s while %s runs %s: it won't catch problems specific to %s's machines",
				r[ColEnv], m, last[ColEnv], lastMachine, last[ColEnv]))
		}
	}
	return out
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

func CheckEmpty(dir string) error {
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

// Write writes into a temp dir next to dir and renames it into place, so a failure
// leaves nothing behind. dir must be missing or empty (see CheckEmpty).
func Write(dir string, files map[string][]byte) (err error) {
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
