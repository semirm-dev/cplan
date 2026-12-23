// Package plan holds what every cloud provider shares: the answers, their checks,
// the 10.x address allocation and pod-based node sizing. Provider packages (gcp, ...)
// turn a plan into Terraform, manifests and steps.
package plan

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Database is which database runs where, if any.
type Database string

const (
	DatabaseNone         Database = "none"
	DatabaseManaged      Database = "managed"       // the provider's managed Postgres: Cloud SQL, RDS, ...
	DatabaseManagedMySQL Database = "managed-mysql" // the provider's managed MySQL
	DatabaseCNPG         Database = "cnpg"          // CloudNativePG: Postgres operator inside the cluster
	DatabaseMOCO         Database = "moco"          // MOCO: MySQL operator inside the cluster
)

// PodSize is the typical resource request of an app pod.
type PodSize string

const (
	PodSmall  PodSize = "small"  // 250m CPU, 512Mi
	PodMedium PodSize = "medium" // 500m CPU, 1Gi
	PodLarge  PodSize = "large"  // 1 CPU, 2Gi
)

func (s PodSize) requests() (cpu, memGi float64) {
	switch s {
	case PodSmall:
		return 0.25, 0.5
	case PodMedium:
		return 0.5, 1
	case PodLarge:
		return 1, 2
	}
	return 0, 0
}

// MaxPoolNodes is the node count SizeNodes aims to stay within before picking a bigger machine.
const MaxPoolNodes = 6

var (
	ErrNoSpace = errors.New("no free block left in 10.0.0.0/8")

	// Hub is never handed to an env: keep it for shared services and VPN transit.
	Hub = netip.MustParsePrefix("10.0.0.0/16")

	prefixPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,18}[a-z0-9]$`)
	envPattern    = regexp.MustCompile(`^[a-z][a-z0-9]{1,7}$`)
	domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	// Strict on purpose: the address goes into Terraform strings.
	emailPattern = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+\.)+[A-Za-z]{2,63}$`)
	// Strict on purpose: the repo goes into CI trust conditions, where * or : would widen them.
	repoPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
)

// Answers is what the user tells us about the setup they want.
type Answers struct {
	Prefix   string // project/account and bucket name prefix, e.g. "acme"
	Region   string
	Envs     []EnvAnswer
	Database Database
	PodSize  PodSize
	Domain   string // base domain for public hostnames, required when an env has HTTPS
	// SharedVPC puts every env's network in one host project the env projects attach to.
	SharedVPC bool
	Reserved  []netip.Prefix // ranges already used elsewhere: on-prem, other clouds, VPN
	// Ops is the env whose project also holds Terraform state and images; empty gives them their own <prefix>-ops.
	Ops string
	// GitHubRepo, as owner/repo, may push images from GitHub Actions; empty means no CI access.
	GitHubRepo string
	// KubectlCIDRs are the public ranges kubectl may connect from, on clouds with a public API
	// server. Empty leaves them for the user to fill in before Terraform runs.
	KubectlCIDRs []string
}

type EnvAnswer struct {
	Name     string
	HA       bool
	Prod     bool         // production: stable upgrades, longer backup retention, bigger databases
	PeakPods int          // app pods at peak, all replicas, HPA max included
	Machines string       // node machine family, e.g. "e2-standard"; the provider checks it
	Spot     bool         // app nodes on Spot VMs: much cheaper, can be reclaimed any time
	HTTPS    bool         // public HTTPS entrypoint: static IP, managed cert, Gateway
	Block    netip.Prefix // a block the user pinned; zero means use the next free one
	Bits     int          // size of the suggested block when Block is zero, e.g. 18 for a /18; zero means /16
	NodeMin  int          // app node pool floor the user set; zero means calculated
	NodeMax  int          // app node pool ceiling the user set; zero means calculated
	MaxPods  int          // max pods per node the user set; zero means the provider's default
	Budget   int          // monthly budget; zero means none
	// AlertEmails get the budget alerts: 1 to 5, the most a GCP budget takes. Required with a budget.
	AlertEmails []string
}

// Validate checks everything except the region, which only the provider knows.
func (a Answers) Validate() error {
	if err := CheckPrefix(a.Prefix); err != nil {
		return fmt.Errorf("name prefix %q: %w", a.Prefix, err)
	}

	names := make([]string, len(a.Envs))
	for i, e := range a.Envs {
		names[i] = e.Name
	}
	if err := CheckEnvs(names); err != nil {
		return fmt.Errorf("environments: %w", err)
	}
	if a.Ops != "" && !slices.Contains(names, a.Ops) {
		return fmt.Errorf("state and images: %q is not one of the environments", a.Ops)
	}

	switch a.PodSize {
	case PodSmall, PodMedium, PodLarge:
	default:
		return fmt.Errorf("pod size %q: use small, medium or large", a.PodSize)
	}

	switch a.Database {
	case DatabaseNone, DatabaseManaged, DatabaseManagedMySQL, DatabaseCNPG, DatabaseMOCO:
	default:
		return fmt.Errorf("database %q: use none, managed, managed-mysql, cnpg or moco", a.Database)
	}

	if slices.ContainsFunc(a.Envs, func(e EnvAnswer) bool { return e.HTTPS }) {
		if err := CheckDomain(a.Domain); err != nil {
			return fmt.Errorf("domain %q: %w", a.Domain, err)
		}
	}

	if a.GitHubRepo != "" {
		if err := CheckRepo(a.GitHubRepo); err != nil {
			return fmt.Errorf("GitHub repo %q: %w", a.GitHubRepo, err)
		}
	}

	if err := CheckKubectlCIDRs(a.KubectlCIDRs); err != nil {
		return fmt.Errorf("kubectl ranges: %w", err)
	}

	for _, e := range a.Envs {
		if e.Budget > 0 {
			if err := CheckEmails(e.AlertEmails); err != nil {
				return fmt.Errorf("%s: alert email: %w", e.Name, err)
			}
		}
	}

	return nil
}

// CheckEmails checks there are 1 to 5 addresses, each one valid.
func CheckEmails(emails []string) error {
	if len(emails) == 0 || len(emails) > 5 {
		return errors.New("give 1 to 5 addresses, comma-separated")
	}
	for _, s := range emails {
		if !emailPattern.MatchString(s) {
			return fmt.Errorf("%q is not an email address, e.g. ops@example.com", s)
		}
	}
	return nil
}

// Machine is a node type a provider offers, used for sizing. CPU and Mem are what app
// pods can request: capacity minus the provider's reservations and system DaemonSets.
type Machine struct {
	Name string
	CPU  float64 // vCPU
	Mem  float64 // GiB
}

// NodePool is an app node pool sized for an env's peak load.
type NodePool struct {
	MachineType string
	Min         int
	Max         int
	PodsPerNode int
}

// Limit applies the user's node min lo and max hi, zero keeping the calculated one, and checks
// the pool still runs peakPods. A max below the calculated min pulls the min down with it.
func (p NodePool) Limit(lo, hi int, ha bool, peakPods int) (NodePool, error) {
	p.Max = cmp.Or(hi, p.Max)
	p.Min = cmp.Or(lo, p.Min)
	if lo == 0 {
		p.Min = min(p.Min, p.Max)
	}

	switch {
	case p.Min < 1:
		return p, errors.New("node min must be at least 1")
	case p.Min > p.Max:
		return p, fmt.Errorf("node min %d is above max %d", p.Min, p.Max)
	case ha && (p.Min%3 != 0 || p.Max%3 != 0):
		return p, errors.New("HA nodes come in threes, one per zone: use 3, 6, 9")
	case p.Max*p.PodsPerNode < peakPods:
		return p, fmt.Errorf("%d nodes fit %d pods, peak is %d", p.Max, p.Max*p.PodsPerNode, peakPods)
	}
	return p, nil
}

// The Check functions validate single answers, so a UI can reject them as they're typed.

func CheckPrefix(s string) error {
	if !prefixPattern.MatchString(s) {
		return errors.New("use 3-20 lowercase letters, digits or hyphens, starting with a letter")
	}
	return nil
}

func CheckDomain(s string) error {
	if !domainPattern.MatchString(s) {
		return errors.New("not a domain, e.g. example.com")
	}
	return nil
}

// CheckRepo checks s is a GitHub owner/repo.
func CheckRepo(s string) error {
	if !repoPattern.MatchString(s) || strings.HasSuffix(s, "/.") || strings.HasSuffix(s, "/..") {
		return errors.New("not a GitHub repo, e.g. acme/app")
	}
	return nil
}

// CheckKubectlCIDRs checks each range is one the cloud sees kubectl come from: public IPv4, not everything.
func CheckKubectlCIDRs(cidrs []string) error {
	for _, s := range cidrs {
		p, err := netip.ParsePrefix(s)
		switch {
		case err != nil || !p.Addr().Is4():
			return fmt.Errorf("%q is not a range, e.g. 203.0.113.0/24, or 203.0.113.7/32 for one IP", s)
		case p.Bits() == 0:
			return fmt.Errorf("%s is every IP: list your office or VPN ranges", s)
		case p.Addr().IsPrivate():
			return fmt.Errorf("%s is private: use the public IPs your office or VPN connects from", s)
		case p != p.Masked():
			return fmt.Errorf("%s must start on a multiple of its size: use %s", s, p.Masked())
		}
	}
	return nil
}

func CheckEnvs(names []string) error {
	if len(names) == 0 {
		return errors.New("at least one environment is required")
	}

	seen := map[string]bool{}
	for _, n := range names {
		if !envPattern.MatchString(n) {
			return fmt.Errorf("%q: use 2-8 lowercase letters or digits, starting with a letter", n)
		}
		if seen[n] {
			return fmt.Errorf("%q is listed twice", n)
		}
		seen[n] = true
	}

	return nil
}

// Allocate gives each size a block at the first free 10.10, 10.20, 10.30, ... It's
// checked together with the same-size block right after it, kept free for that env's
// second region, so a start that can't hold that pair aligned is skipped.
func Allocate(sizes []int, reserved []netip.Prefix) ([]netip.Prefix, error) {
	taken := append([]netip.Prefix{Hub}, reserved...)

	var blocks []netip.Prefix
	for i, bits := range sizes {
		// Round tens read best (10.10, 10.20); then any start the pair aligns to, which large blocks need.
		for _, step := range []int{10, 1 << max(0, 17-bits)} {
			for octet := step; octet < 256 && len(blocks) == i; octet += step {
				pair := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(octet), 0, 0}), bits-1)
				if pair.Masked() == pair && !slices.ContainsFunc(taken, pair.Overlaps) {
					blocks = append(blocks, netip.PrefixFrom(pair.Addr(), bits))
					taken = append(taken, pair)
				}
			}
		}
		if len(blocks) == i {
			return nil, ErrNoSpace
		}
	}

	return blocks, nil
}

var private10 = netip.MustParsePrefix("10.0.0.0/8")

// Assign gives each env its pinned Block, or the next free block of its Bits from
// Allocate. A pinned block and the one after it (kept for a 2nd region) must not
// overlap the hub, a reserved range or another env's pair.
func Assign(envs []EnvAnswer, reserved []netip.Prefix) ([]netip.Prefix, error) {
	taken := append([]netip.Prefix{Hub}, reserved...)
	var sizes []int
	for _, e := range envs {
		b := e.Block
		if !b.IsValid() {
			sizes = append(sizes, cmp.Or(e.Bits, 16))
			continue
		}
		if !private10.Contains(b.Addr()) {
			return nil, fmt.Errorf("%s: block %s must be inside %s", e.Name, b, private10)
		}
		next := NextRegion(b)
		if !private10.Contains(next.Addr()) {
			return nil, fmt.Errorf("%s: block %s leaves no room for a 2nd region", e.Name, b)
		}
		for _, r := range []netip.Prefix{b, next} {
			for _, t := range taken {
				if r.Overlaps(t) {
					return nil, fmt.Errorf("%s: block %s overlaps %s", e.Name, b, t)
				}
			}
		}
		taken = append(taken, b, next)
	}

	free, err := Allocate(sizes, taken)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Prefix, len(envs))
	for i, e := range envs {
		if e.Block.IsValid() {
			out[i] = e.Block
		} else {
			out[i], free = free[0], free[1:]
		}
	}
	return out, nil
}

// NextRegion is the same-size block right after an env block, kept free for that env's
// second region.
func NextRegion(block netip.Prefix) netip.Prefix {
	a := block.Addr().As4()
	binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(a[:])+1<<(32-block.Bits()))
	return netip.PrefixFrom(netip.AddrFrom4(a), block.Bits())
}

// SizeNodes picks the smallest machine (machines sorted small to large) that runs
// peakPods on at most MaxPoolNodes nodes (fewer, bigger nodes waste less on per-node overhead),
// with 25% headroom for rolling updates and spikes. With HA, counts are multiples of 3
// so every zone gets the same. maxNodes is what the provider's pod range can hold.
func SizeNodes(peakPods int, size PodSize, ha bool, machines []Machine, maxPodsPerNode, maxNodes int) (NodePool, error) {
	if peakPods < 1 {
		return NodePool{}, errors.New("expect at least 1 pod")
	}

	cpu, mem := size.requests()
	if cpu == 0 {
		return NodePool{}, fmt.Errorf("pod size %q: use small, medium or large", size)
	}

	step := 1
	if ha {
		step = 3
	}

	var pool NodePool
	for _, m := range machines {
		perNode := min(int(m.CPU/cpu), int(m.Mem/mem), maxPodsPerNode-10)
		if perNode < 1 {
			continue
		}
		nodes := int(math.Ceil(float64(peakPods) / float64(perNode) * 1.25))

		pool = NodePool{MachineType: m.Name, Max: roundUp(max(nodes, step), step), PodsPerNode: perNode}
		if pool.Max <= MaxPoolNodes {
			break
		}
	}

	if pool.Max > maxNodes {
		return NodePool{}, fmt.Errorf("%d pods needs %d nodes, more than one cluster holds (%d): split the workload over more clusters", peakPods, pool.Max, maxNodes)
	}

	pool.Min = roundUp(max(step, (pool.Max+2)/3), step)
	return pool, nil
}

// IPs is how many addresses a range holds, e.g. "1,024" for a /22.
func IPs(p netip.Prefix) string { return Count(1 << (32 - p.Bits())) }

// Count writes n with thousands separators, e.g. "2,880".
func Count(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Subnet is Terraform's cidrsubnet() for IPv4.
func Subnet(p netip.Prefix, newBits, num int) netip.Prefix {
	bits := p.Bits() + newBits
	a := p.Addr().As4()
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	v |= uint32(num) << (32 - bits)

	return netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), bits)
}

func roundUp(n, step int) int {
	return (n + step - 1) / step * step
}
