// Package gcp turns a plan into a GCP setup: VPC per env, GKE, Cloud NAT, optional
// Cloud SQL or CloudNativePG, optional HTTPS entrypoint. Render writes the Terraform,
// Kubernetes manifests and STEPS.md.
package gcp

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"net/netip"
	"slices"
	"strings"

	"cplan/plan"
)

const (
	DefaultRegion = "europe-west1"

	// MaxPodsPerNode is the default max_pods_per_node: a /25 of pod IPs per node.
	MaxPodsPerNode = 64

	// Env blocks go from /12 to /19. Below /19 the proxy-only subnet (1/128 of the
	// block) would be smaller than GCP's /26 minimum.
	LargestBlock  = 12
	SmallestBlock = 19

	// Headroom is how many times the peak node count a suggested block's pod range holds.
	Headroom = 8

	// maxZoneNodes is the most nodes a GKE node pool takes per zone, from
	// https://docs.cloud.google.com/kubernetes-engine/quotas.
	maxZoneNodes = 1000
)

var (
	// Families maps each offered app node family (all 4 GiB per vCPU) to the boot disk
	// it needs: N4 can't boot from Persistent Disk.
	Families = map[string]string{
		"e2-standard":  "pd-balanced",
		"n2d-standard": "pd-balanced",
		"t2d-standard": "pd-balanced",
		"n4-standard":  "hyperdisk-balanced",
	}

	// AutoModeRange is where GCP auto-mode and default VPCs put their subnets.
	AutoModeRange = netip.MustParsePrefix("10.128.0.0/9")

	// Regions maps every public GCP region to its zone suffixes, from
	// https://docs.cloud.google.com/compute/docs/regions-zones (checked 2026-11-30).
	// shortcut: a static list, so a region launched later is rejected until it's added here.
	Regions = map[string]string{
		"africa-south1":           "abc",
		"asia-east1":              "abc",
		"asia-east2":              "abc",
		"asia-northeast1":         "abc",
		"asia-northeast2":         "abc",
		"asia-northeast3":         "abc",
		"asia-south1":             "abc",
		"asia-south2":             "abc",
		"asia-southeast1":         "abc",
		"asia-southeast2":         "abc",
		"asia-southeast3":         "abc",
		"australia-southeast1":    "abc",
		"australia-southeast2":    "abc",
		"europe-central2":         "abc",
		"europe-north1":           "abc",
		"europe-north2":           "abc",
		"europe-southwest1":       "abc",
		"europe-west1":            "bcd",
		"europe-west10":           "abc",
		"europe-west12":           "abc",
		"europe-west2":            "abc",
		"europe-west3":            "abc",
		"europe-west4":            "abc",
		"europe-west6":            "abc",
		"europe-west8":            "abc",
		"europe-west9":            "abc",
		"me-central1":             "abc",
		"me-central2":             "abc",
		"me-west1":                "abc",
		"northamerica-northeast1": "abc",
		"northamerica-northeast2": "abc",
		"northamerica-south1":     "abc",
		"southamerica-east1":      "abc",
		"southamerica-west1":      "abc",
		"us-central1":             "abcf",
		"us-east1":                "bcd",
		"us-east4":                "abc",
		"us-east5":                "abc",
		"us-south1":               "abc",
		"us-west1":                "abc",
		"us-west2":                "abc",
		"us-west3":                "abc",
		"us-west4":                "abc",
	}
)

type Plan struct {
	Prefix      string
	Region      string
	StateBucket string
	Ops         string // the project with the state bucket and images: <prefix>-ops or an env's
	OpsEnv      string // the env whose project that is, empty for its own
	Database    plan.Database
	PodSize     plan.PodSize
	SharedVPC   bool
	HostProject string // owns every env's network with SharedVPC, empty otherwise
	Reserved    []netip.Prefix
	GitHubRepo  string // owner/repo that may push images from GitHub Actions, empty for none
	Envs        []Env
}

// RegionCities names where each region is, for showing next to the region answer.
var RegionCities = map[string]string{
	"africa-south1": "Johannesburg", "asia-east1": "Taiwan", "asia-east2": "Hong Kong",
	"asia-northeast1": "Tokyo", "asia-northeast2": "Osaka", "asia-northeast3": "Seoul",
	"asia-south1": "Mumbai", "asia-south2": "Delhi", "asia-southeast1": "Singapore",
	"asia-southeast2": "Jakarta", "asia-southeast3": "Bangkok", "australia-southeast1": "Sydney",
	"australia-southeast2": "Melbourne", "europe-central2": "Warsaw", "europe-north1": "Finland",
	"europe-north2": "Stockholm", "europe-southwest1": "Madrid", "europe-west1": "Belgium",
	"europe-west10": "Berlin", "europe-west12": "Turin", "europe-west2": "London",
	"europe-west3": "Frankfurt", "europe-west4": "Netherlands", "europe-west6": "Zurich",
	"europe-west8": "Milan", "europe-west9": "Paris", "me-central1": "Doha",
	"me-central2": "Dammam", "me-west1": "Tel Aviv", "northamerica-northeast1": "Montréal",
	"northamerica-northeast2": "Toronto", "northamerica-south1": "Querétaro", "southamerica-east1": "São Paulo",
	"southamerica-west1": "Santiago", "us-central1": "Iowa", "us-east1": "South Carolina",
	"us-east4": "Northern Virginia", "us-east5": "Columbus", "us-south1": "Dallas",
	"us-west1": "Oregon", "us-west2": "Los Angeles", "us-west3": "Salt Lake City", "us-west4": "Las Vegas",
}

// RegionInfo is where a region is and its zones, e.g. "Belgium · zones b, c, d";
// empty for an unknown region.
func RegionInfo(region string) string {
	zones, ok := Regions[region]
	if !ok {
		return ""
	}
	return RegionCities[region] + " · zones " + strings.Join(strings.Split(zones, ""), ", ")
}

func (p Plan) CloudSQL() bool {
	return p.Database == plan.DatabaseManaged || p.Database == plan.DatabaseManagedMySQL
}

func (p Plan) CNPG() bool { return p.Database == plan.DatabaseCNPG }

// Budgets are the envs with a budget, kept in billing/.
func (p Plan) Budgets() []Env {
	return slices.DeleteFunc(slices.Clone(p.Envs), func(e Env) bool { return e.Budget == 0 })
}

func (p Plan) MOCO() bool { return p.Database == plan.DatabaseMOCO }

// InCluster is whether the database runs in the cluster, on its own node pool.
func (p Plan) InCluster() bool { return p.CNPG() || p.MOCO() }

func (p Plan) MySQL() bool {
	return p.Database == plan.DatabaseManagedMySQL || p.Database == plan.DatabaseMOCO
}

// Engine is the database's display name.
func (p Plan) Engine() string {
	if p.MySQL() {
		return "MySQL"
	}
	return "Postgres"
}

// DB is the database's short name in resource, bucket and file names: pg or mysql.
func (p Plan) DB() string {
	if p.MySQL() {
		return "mysql"
	}
	return "pg"
}

// Workload is the in-cluster database's node pool name and label: postgres or mysql.
func (p Plan) Workload() string {
	if p.MySQL() {
		return "mysql"
	}
	return "postgres"
}

// Ingress is whether any env has public HTTPS.
func (p Plan) Ingress() bool {
	return slices.ContainsFunc(p.Envs, func(e Env) bool { return e.Hostname != "" })
}

// SpotEnvs are the envs that run their app nodes on Spot.
func (p Plan) SpotEnvs() []string {
	var out []string
	for _, e := range p.Envs {
		if e.Spot {
			out = append(out, e.Name)
		}
	}
	return out
}

// Table is the per-env overview for a summary screen.
func (p Plan) Table() (headers []string, rows [][]string) {
	headers = []string{"ENV", "PROJECT", "HA", "LOCATION", "NODES", "MACHINE", "PODS/NODE", "MAX PODS", "HOSTNAME"}
	for _, e := range p.Envs {
		ha := "no"
		if e.HA {
			ha = "yes"
		}
		rows = append(rows, []string{
			e.Name, e.Project, ha, e.Location,
			fmt.Sprintf("%d-%d", e.NodeMin, e.NodeMax), e.Machine(), fmt.Sprint(e.PodsPerNode), fmt.Sprint(e.MaxPods()), e.Hostname,
		})
	}
	return headers, rows
}

type Env struct {
	Name           string
	Project        string
	HA             bool
	Prod           bool
	Location       string // the region for HA, a single zone otherwise
	Hostname       string // empty without HTTPS
	PeakPods       int
	Budget         int      // monthly budget; zero means none
	AlertEmails    []string // get the budget alerts
	Family         string   // node machine family, e.g. e2-standard
	MachineType    string
	DiskType       string // node boot disk, set by the machine family
	Spot           bool
	NodeMin        int
	NodeMax        int
	PodsPerNode    int // how many pods of the chosen size fit on one node
	MaxPodsPerNode int // GKE's cap per node, whatever the size: sets each node's share of pod IPs
	NATIPs         int
	CIDR           Ranges
	DB             DBSize // only used with an in-cluster database
}

// Machine is the node machine type, marked when it runs on Spot VMs.
func (e Env) Machine() string {
	if e.Spot {
		return e.MachineType + " (spot)"
	}
	return e.MachineType
}

// BlockNodes is how many nodes the env's block holds at its max pods per node.
func (e Env) BlockNodes() int { return MaxNodes(e.CIDR.Env.Bits(), e.MaxPodsPerNode) }

// MaxPods is how many app pods fit when the autoscaler reaches NodeMax.
func (e Env) MaxPods() int { return e.NodeMax * e.PodsPerNode }

// Ranges mirrors the cidrsubnet() split in the generated Terraform module.
type Ranges struct {
	Env        netip.Prefix
	Nodes      netip.Prefix
	Services   netip.Prefix
	ProxyOnly  netip.Prefix
	PSA        netip.Prefix
	Pods       netip.Prefix
	NextRegion netip.Prefix // kept free for this env's second region
}

// DBSize sizes the in-cluster database and its dedicated node pool.
type DBSize struct {
	MachineType string
	Instances   int // 3 with HA (one per zone), 1 without
	CPU         string
	Memory      string
	Storage     string
	WALStorage  string
}

func New(a plan.Answers) (Plan, error) {
	if err := a.Validate(); err != nil {
		return Plan{}, err
	}
	if err := CheckRegion(a.Region); err != nil {
		return Plan{}, fmt.Errorf("region %q: %w", a.Region, err)
	}

	blocks, err := Blocks(a)
	if err != nil {
		return Plan{}, err
	}

	p := Plan{
		Prefix:      a.Prefix,
		Region:      a.Region,
		StateBucket: a.Prefix + "-tfstate",
		Ops:         a.Prefix + "-" + cmp.Or(a.Ops, "ops"),
		OpsEnv:      a.Ops,
		Database:    a.Database,
		PodSize:     a.PodSize,
		SharedVPC:   a.SharedVPC,
		Reserved:    a.Reserved,
		GitHubRepo:  a.GitHubRepo,
	}
	if a.SharedVPC {
		p.HostProject = a.Prefix + "-net"
	}

	for i, e := range a.Envs {
		if a.SharedVPC && e.Name == "net" {
			return Plan{}, errors.New(`env "net" clashes with the Shared VPC host project, rename it`)
		}
		if e.Name == "ops" && a.Ops == "" {
			return Plan{}, errors.New(`env "ops" clashes with the project that holds Terraform state and images, rename it`)
		}
		env := Env{
			Name:           e.Name,
			Project:        a.Prefix + "-" + e.Name,
			HA:             e.HA,
			Prod:           e.Prod,
			PeakPods:       e.PeakPods,
			Budget:         e.Budget,
			AlertEmails:    e.AlertEmails,
			Spot:           e.Spot,
			Family:         e.Machines,
			DiskType:       Families[e.Machines],
			Location:       a.Region,
			CIDR:           split(blocks[i]),
			DB:             dbSize(e.Name, e.Prod, e.HA),
			MaxPodsPerNode: maxPods(e),
		}
		if !e.HA {
			env.Location = a.Region + "-" + Regions[a.Region][:1] // the region's first zone
		}
		if e.HTTPS {
			env.Hostname = hostname(e.Name, e.Prod, a.Domain)
			for _, o := range p.Envs {
				if o.Hostname == env.Hostname {
					return Plan{}, fmt.Errorf("%s and %s would both serve %s: only one prod env can have HTTPS", o.Name, e.Name, env.Hostname)
				}
			}
		}

		pool, err := appPool(a, e)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", e.Name, err)
		}
		env.MachineType, env.NodeMin, env.NodeMax, env.PodsPerNode = pool.MachineType, pool.Min, pool.Max, pool.PodsPerNode
		db, system, upgrade := extraNodes(a.Database, e)
		env.NATIPs = natIPs(e.Prod, pool.Max+db+system+upgrade)

		p.Envs = append(p.Envs, env)
	}

	return p, nil
}

func CheckRegion(s string) error {
	if _, ok := Regions[s]; !ok {
		return errors.New("not a GCP region, e.g. europe-west1")
	}
	return nil
}

// SizeNodes sizes the app node pool with a GCP machine family and pod range limits, each
// node running up to maxPods pods.
func SizeNodes(peakPods int, size plan.PodSize, ha bool, family string, maxPods int) (plan.NodePool, error) {
	if _, ok := Families[family]; !ok {
		return plan.NodePool{}, fmt.Errorf("machine family %q: use e2-standard, n2d-standard, t2d-standard or n4-standard", family)
	}
	// GKE allows 8 to 256. Below 32 the nodes subnet (1/64 of the block, minus GCP's 4
	// reserved IPs) runs out before the pod range, so MaxNodes would overstate.
	if maxPods < 32 || maxPods > 256 {
		return plan.NodePool{}, fmt.Errorf("max pods per node %d: use 32 to 256", maxPods)
	}

	var machines []plan.Machine
	for _, cpu := range []int{2, 4, 8, 16} {
		m := plan.Machine{Name: fmt.Sprintf("%s-%d", family, cpu)}
		m.CPU, m.Mem = Allocatable(float64(cpu), float64(4*cpu))
		machines = append(machines, m)
	}
	return plan.SizeNodes(peakPods, size, ha, machines, maxPods, min(MaxNodes(LargestBlock, maxPods), maxZoneNodes*zones(ha)))
}

// appPool is env e's app node pool: sized from its peak, then the user's node min and max.
func appPool(a plan.Answers, e plan.EnvAnswer) (plan.NodePool, error) {
	pool, err := SizeNodes(e.PeakPods, a.PodSize, e.HA, e.Machines, maxPods(e))
	if err != nil {
		return pool, err
	}
	return pool.Limit(e.NodeMin, e.NodeMax, e.HA, e.PeakPods)
}

// maxPods is env e's max pods per node: the user's, or the default.
func maxPods(e plan.EnvAnswer) int { return cmp.Or(e.MaxPods, MaxPodsPerNode) }

// MaxNodes is how many nodes an env block of that size holds when each runs up to maxPods:
// the pod range is half the block, and each node takes NodePodIPs of it. 32 for a /19 at 64.
// 0 outside GKE's 8 to 256, where NodePodIPs could overflow; SizeNodes reports that error.
func MaxNodes(block, maxPods int) int {
	if maxPods < 8 || maxPods > 256 {
		return 0
	}
	return 1 << (31 - block) / NodePodIPs(maxPods)
}

// NodePodIPs is how many pod IPs GKE gives a node running up to maxPods: twice that,
// rounded up to a power of 2, so a new pod never gets an IP a deleted one just had.
func NodePodIPs(maxPods int) int { return 1 << bits.Len(uint(2*maxPods-1)) }

// PeakNodes is the most nodes an env runs: its app pool at peak, the in-cluster
// database pool, the system pool next to Spot nodes and the extra nodes upgrades add.
// All take pod IPs and NAT ports.
func PeakNodes(a plan.Answers, e plan.EnvAnswer) (app, db, system, upgrade int, err error) {
	pool, err := appPool(a, e)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	db, system, upgrade = extraNodes(a.Database, e)
	return pool.Max, db, system, upgrade, nil
}

// extraNodes is env e's in-cluster database nodes, system nodes and the nodes surge upgrades add:
// max_surge = 1 per pool, counted per zone in case GKE surges every zone at once.
func extraNodes(d plan.Database, e plan.EnvAnswer) (db, system, upgrade int) {
	upgrade = zones(e.HA)
	if d == plan.DatabaseCNPG || d == plan.DatabaseMOCO {
		db = dbSize(e.Name, e.Prod, e.HA).Instances
		upgrade += zones(e.HA)
	}
	if e.Spot {
		system = zones(e.HA)
		upgrade += zones(e.HA)
	}
	return db, system, upgrade
}

func zones(ha bool) int {
	if ha {
		return 3
	}
	return 1
}

// Blocks gives each env its pinned block, or the smallest one whose pod range holds
// Headroom times the nodes it needs at peak.
func Blocks(a plan.Answers) ([]netip.Prefix, error) {
	envs := slices.Clone(a.Envs)
	for i, e := range envs {
		nodes, need := 1, 1 // the pods answer shows its own error
		if app, db, system, upgrade, err := PeakNodes(a, e); err == nil {
			if most := maxZoneNodes * zones(e.HA); app > most {
				return nil, fmt.Errorf("%s: node max %d is more than a GKE node pool takes: %d per zone, so %d", e.Name, app, maxZoneNodes, most)
			}
			// The system pool never grows, so it gets no headroom.
			nodes, need = app+db, app+db+system+upgrade
		}
		bits, what := e.Bits, fmt.Sprintf("/%d", e.Bits) // the user picked a size, or a whole block
		if b := e.Block; b.IsValid() {
			bits, what = b.Bits(), b.String()
		}
		if bits != 0 {
			if bits < LargestBlock || bits > SmallestBlock {
				return nil, fmt.Errorf("%s: block %s must be a /%d to /%d", e.Name, what, LargestBlock, SmallestBlock)
			}
			if fits := MaxNodes(bits, maxPods(e)); need > fits {
				return nil, fmt.Errorf("%s: block %s holds %d nodes, %s needs up to %d during upgrades", e.Name, what, fits, e.Name, need)
			}
			continue
		}
		envs[i].Bits = SmallestBlock
		for envs[i].Bits > LargestBlock && MaxNodes(envs[i].Bits, maxPods(e)) < Headroom*nodes {
			envs[i].Bits--
		}
		if fits := MaxNodes(LargestBlock, maxPods(e)); need > fits {
			return nil, fmt.Errorf("%s: needs up to %d nodes during upgrades, more than the largest block (/%d) holds: %d", e.Name, need, LargestBlock, fits)
		}
	}
	return plan.Assign(envs, a.Reserved)
}

// Allocatable is the vCPU and GiB app pods can request on a GKE Standard node: capacity
// minus GKE's tiered reservations and 100 MiB eviction threshold, from
// https://cloud.google.com/kubernetes-engine/docs/concepts/plan-node-sizes, minus about
// 0.3 vCPU and 0.5 GiB requested by GKE's system DaemonSets (logging, metrics, CSI, ...).
func Allocatable(cpu, mem float64) (float64, float64) {
	inf := math.Inf(1)
	cpuReserved := tiered(cpu, [][2]float64{{1, 0.06}, {1, 0.01}, {2, 0.005}, {inf, 0.0025}})
	memReserved := tiered(mem, [][2]float64{{4, 0.25}, {4, 0.2}, {8, 0.1}, {112, 0.06}, {inf, 0.02}}) + 100.0/1024
	return cpu - cpuReserved - 0.3, mem - memReserved - 0.5
}

// tiered applies each {size, rate} tier in turn to x, like tax brackets.
func tiered(x float64, tiers [][2]float64) float64 {
	var total float64
	for _, t := range tiers {
		n := min(x, t[0])
		total += n * t[1]
		x -= n
	}
	return total
}

func split(b netip.Prefix) Ranges {
	return Ranges{
		Env:        b,
		Nodes:      plan.Subnet(b, 6, 0),
		Services:   plan.Subnet(b, 4, 2),
		ProxyOnly:  plan.Subnet(b, 7, 4),
		PSA:        plan.Subnet(b, 4, 1),
		Pods:       plan.Subnet(b, 1, 1),
		NextRegion: plan.NextRegion(b),
	}
}

func hostname(env string, prod bool, domain string) string {
	if prod {
		return "app." + domain
	}
	return "app." + env + "." + domain
}

// natIPs gives each IP ~15 nodes at full burst (64,512 ports / 4,096 max per VM).
func natIPs(prod bool, nodes int) int {
	n := (nodes + 14) / 15
	if prod {
		return max(n, 2)
	}
	return n
}

// dbSize picks starting in-cluster database sizes; they end up in k8s/<env>/<workload>.yaml.
// WALStorage is CloudNativePG only.
func dbSize(env string, prod, ha bool) DBSize {
	var db DBSize
	switch {
	case prod:
		db = DBSize{MachineType: "n2-highmem-4", CPU: "2", Memory: "16Gi", Storage: "100Gi", WALStorage: "20Gi"}
	case env == "dev":
		db = DBSize{MachineType: "e2-standard-2", CPU: "500m", Memory: "2Gi", Storage: "20Gi", WALStorage: "5Gi"}
	default:
		db = DBSize{MachineType: "e2-highmem-2", CPU: "1", Memory: "8Gi", Storage: "50Gi", WALStorage: "10Gi"}
	}

	db.Instances = 1
	if ha {
		db.Instances = 3
	}
	return db
}
