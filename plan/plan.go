// Package plan holds what every cloud provider shares: the answers, their checks,
// the 10.x address allocation and pod-based node sizing. Provider packages (gcp, ...)
// turn a plan into Terraform, manifests and steps.
package plan

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
)

// Database is where Postgres runs, if anywhere.
type Database string

const (
	DatabaseNone    Database = "none"
	DatabaseManaged Database = "managed" // the provider's managed Postgres: Cloud SQL, RDS, ...
	DatabaseCNPG    Database = "cnpg"    // CloudNativePG operator inside the cluster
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
	ErrNoSpace = errors.New("no free /16 left in 10.0.0.0/8")

	// Hub is never handed to an env: keep it for shared services and VPN transit.
	Hub = netip.MustParsePrefix("10.0.0.0/16")

	prefixPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,18}[a-z0-9]$`)
	envPattern    = regexp.MustCompile(`^[a-z][a-z0-9]{1,7}$`)
	domainPattern = regexp.MustCompile(`^([a-z0-9-]+\.)+[a-z]{2,}$`)
)

// Answers is what the user tells us about the setup they want.
type Answers struct {
	Prefix   string // project/account and bucket name prefix, e.g. "acme"
	Region   string
	Envs     []EnvAnswer
	Database Database
	PodSize  PodSize
	Machines string // node machine family, e.g. "e2-standard"; the provider checks it
	Ingress  bool
	Domain   string         // base domain for public hostnames, required with Ingress
	Reserved []netip.Prefix // ranges already used elsewhere: on-prem, other clouds, VPN
}

type EnvAnswer struct {
	Name     string
	HA       bool
	PeakPods int  // app pods at peak, all replicas, HPA max included
	Spot     bool // app nodes on Spot VMs: much cheaper, can be reclaimed any time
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

	switch a.PodSize {
	case PodSmall, PodMedium, PodLarge:
	default:
		return fmt.Errorf("pod size %q: use small, medium or large", a.PodSize)
	}

	switch a.Database {
	case DatabaseNone, DatabaseManaged, DatabaseCNPG:
	default:
		return fmt.Errorf("database %q: use none, managed or cnpg", a.Database)
	}

	if a.Ingress {
		if err := CheckDomain(a.Domain); err != nil {
			return fmt.Errorf("domain %q: %w", a.Domain, err)
		}
	}

	return nil
}

// Machine is a node type a provider offers, used for sizing.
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

// Allocate hands out 10.10/16, 10.20/16, 10.30/16, ... Each candidate is checked
// as a /15 so the /16 right after it stays free for that env's second region.
func Allocate(n int, reserved []netip.Prefix) ([]netip.Prefix, error) {
	taken := append([]netip.Prefix{Hub}, reserved...)

	var blocks []netip.Prefix
	for octet := 10; octet < 256 && len(blocks) < n; octet += 10 {
		addr := netip.AddrFrom4([4]byte{10, byte(octet), 0, 0})
		pair := netip.PrefixFrom(addr, 15)
		if !slices.ContainsFunc(taken, pair.Overlaps) {
			blocks = append(blocks, netip.PrefixFrom(addr, 16))
		}
	}

	if len(blocks) < n {
		return nil, ErrNoSpace
	}

	return blocks, nil
}

// NextRegion is the /16 kept free after an env block for that env's second region.
func NextRegion(block netip.Prefix) netip.Prefix {
	a := block.Addr().As4()
	a[1]++
	return netip.PrefixFrom(netip.AddrFrom4(a), 16)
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
		// Allocatable after the provider's reservations and system daemonsets, roughly.
		usableCPU, usableMem := m.CPU*0.9-0.3, m.Mem*0.8-0.5
		perNode := min(int(usableCPU/cpu), int(usableMem/mem), maxPodsPerNode-10)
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
		return NodePool{}, fmt.Errorf("%d pods needs %d nodes, more than the pod range holds (%d): split the workload over more clusters", peakPods, pool.Max, maxNodes)
	}

	pool.Min = roundUp(max(step, (pool.Max+2)/3), step)
	return pool, nil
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
