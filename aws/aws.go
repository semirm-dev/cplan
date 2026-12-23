// Package aws turns a plan into an AWS setup: an account and VPC per env, EKS with managed
// node groups, NAT gateways, optional RDS or an in-cluster database, optional HTTPS
// entrypoint. Render writes the Terraform, Kubernetes manifests and STEPS.md.
package aws

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"cplan/plan"
)

const (
	DefaultRegion = "eu-west-1"

	// MaxPodsPerNode is what EKS sets on managed nodes with fewer than 30 vCPUs.
	MaxPodsPerNode = 110

	// NodeIPs is the most IPs one node takes: 7 /28 prefixes for 110 pods, the spare one the
	// VPC CNI keeps ready, and the nodes' own addresses (one per network interface).
	NodeIPs = 9 * 16

	// Env blocks go from /16, the biggest range a VPC takes, to /19. Below that a zone's
	// control plane subnet would be smaller than the 16 IPs AWS recommends plus spare.
	LargestBlock  = 16
	SmallestBlock = 19

	// Headroom is how many times the peak node count a suggested block holds.
	Headroom = 8
)

var (
	// ServicesRange holds ClusterIPs. It's outside every VPC and never routed, so all
	// clusters share it.
	ServicesRange = netip.MustParsePrefix("172.20.0.0/16")

	// Families maps each offered app node family (x86, 4 GiB per vCPU) to the ones a Spot
	// node group may use instead: more types to pick from means fewer interruptions.
	Families = map[string][]string{
		"t3a": {"t3", "m5a", "m5"},
		"m6a": {"m6i", "m5a", "m5"},
		"m7a": {"m7i", "m6a", "m6i"},
		"m7i": {"m7a", "m6i", "m6a"},
	}

	// Regions maps every public AWS region with 3 zones EKS can use to where it is, from
	// https://docs.aws.amazon.com/global-infrastructure/latest/regions/aws-regions.html
	// (checked 2026-12-04).
	// shortcut: a static list, so a region launched later is rejected until it's added here.
	Regions = map[string]string{
		"af-south-1": "Cape Town", "ap-east-1": "Hong Kong", "ap-east-2": "Taipei",
		"ap-northeast-1": "Tokyo", "ap-northeast-2": "Seoul", "ap-northeast-3": "Osaka",
		"ap-south-1": "Mumbai", "ap-south-2": "Hyderabad", "ap-southeast-1": "Singapore",
		"ap-southeast-2": "Sydney", "ap-southeast-3": "Jakarta", "ap-southeast-4": "Melbourne",
		"ap-southeast-5": "Malaysia", "ap-southeast-6": "New Zealand", "ap-southeast-7": "Thailand",
		"ca-central-1": "Montréal", "ca-west-1": "Calgary", "eu-central-1": "Frankfurt",
		"eu-central-2": "Zurich", "eu-north-1": "Stockholm", "eu-south-1": "Milan",
		"eu-south-2": "Spain", "eu-west-1": "Ireland", "eu-west-2": "London", "eu-west-3": "Paris",
		"il-central-1": "Tel Aviv", "me-central-1": "UAE", "me-south-1": "Bahrain",
		"mx-central-1": "Mexico", "sa-east-1": "São Paulo", "us-east-1": "Northern Virginia",
		"us-east-2": "Ohio", "us-west-2": "Oregon",
	}
)

type Plan struct {
	Prefix         string
	Region         string
	StateBucket    string
	Ops            string // the account with the state bucket and images: <prefix>-ops or an env's
	OpsEnv         string // the env whose account that is, empty for its own
	Database       plan.Database
	PodSize        plan.PodSize
	SharedVPC      bool
	NetworkAccount string // owns every env's network with SharedVPC, empty otherwise
	Reserved       []netip.Prefix
	GitHubRepo     string   // owner/repo that may push images from GitHub Actions, empty for none
	KubectlCIDRs   []string // where kubectl may connect from, empty for the user to fill in
	Envs           []Env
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
		Prefix:       a.Prefix,
		Region:       a.Region,
		StateBucket:  a.Prefix + "-tfstate",
		Ops:          a.Prefix + "-" + cmp.Or(a.Ops, "ops"),
		OpsEnv:       a.Ops,
		Database:     a.Database,
		PodSize:      a.PodSize,
		SharedVPC:    a.SharedVPC,
		Reserved:     a.Reserved,
		GitHubRepo:   a.GitHubRepo,
		KubectlCIDRs: a.KubectlCIDRs,
	}
	if a.SharedVPC {
		p.NetworkAccount = a.Prefix + "-net"
	}

	for i, e := range a.Envs {
		if a.SharedVPC && e.Name == "net" {
			return Plan{}, errors.New(`env "net" clashes with the Shared VPC network account, rename it`)
		}
		if e.Name == "ops" && a.Ops == "" {
			return Plan{}, errors.New(`env "ops" clashes with the account that holds Terraform state and images, rename it`)
		}

		pool, err := appPool(a, e)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", e.Name, err)
		}
		env := Env{
			Name:        e.Name,
			Account:     a.Prefix + "-" + e.Name,
			HA:          e.HA,
			Prod:        e.Prod,
			PeakPods:    e.PeakPods,
			Budget:      e.Budget,
			AlertEmails: e.AlertEmails,
			Family:      e.Machines,
			Spot:        e.Spot,
			MachineType: pool.MachineType,
			NodeMin:     pool.Min,
			NodeMax:     pool.Max,
			PodsPerNode: pool.PodsPerNode,
			CIDR:        split(blocks[i]),
			DB:          dbSize(e.Name, e.Prod, e.HA),
		}

		if e.HTTPS {
			env.Hostname = hostname(e.Name, e.Prod, a.Domain)
			for _, o := range p.Envs {
				if o.Hostname == env.Hostname {
					return Plan{}, fmt.Errorf("%s and %s would both serve %s: only one prod env can have HTTPS", o.Name, e.Name, env.Hostname)
				}
			}
		}

		p.Envs = append(p.Envs, env)
	}

	return p, nil
}

func (p Plan) RDS() bool {
	return p.Database == plan.DatabaseManaged || p.Database == plan.DatabaseManagedMySQL
}

func (p Plan) CNPG() bool { return p.Database == plan.DatabaseCNPG }

func (p Plan) MOCO() bool { return p.Database == plan.DatabaseMOCO }

// InCluster is whether the database runs in the cluster, on its own node groups.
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

// Workload is the in-cluster database's node group name and label: postgres or mysql.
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

// NATIPs is how many Elastic IPs all envs' NAT gateways take together.
func (p Plan) NATIPs() int {
	n := 0
	for _, e := range p.Envs {
		n += e.Zones() // one NAT gateway per zone with nodes
	}
	return n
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
	headers = []string{"ENV", "ACCOUNT", "HA", "ZONES", "NODES", "MACHINE", "PODS/NODE", "MAX PODS", "HOSTNAME"}
	for _, e := range p.Envs {
		ha := "no"
		if e.HA {
			ha = "yes"
		}
		rows = append(rows, []string{
			e.Name, e.Account, ha, fmt.Sprint(e.Zones()),
			fmt.Sprintf("%d-%d", e.NodeMin, e.NodeMax), e.Machine(), fmt.Sprint(e.PodsPerNode), fmt.Sprint(e.MaxPods()), e.Hostname,
		})
	}
	return headers, rows
}

type Env struct {
	Name        string
	Account     string // account name and AWS CLI profile
	HA          bool
	Prod        bool
	Hostname    string // empty without HTTPS
	PeakPods    int
	Budget      int      // monthly budget; zero means none
	AlertEmails []string // get the budget alerts
	Family      string   // node machine family, e.g. m6a
	MachineType string
	Spot        bool
	NodeMin     int
	NodeMax     int
	PodsPerNode int // how many pods of the chosen size fit on one node
	CIDR        Ranges
	DB          DBSize // only used with an in-cluster database
}

// Zones is how many availability zones the nodes run in, each with its own node group.
func (e Env) Zones() int { return zones(e.HA) }

// Machine is the node machine type, marked when it runs on Spot.
func (e Env) Machine() string {
	if e.Spot {
		return e.MachineType + " (spot)"
	}
	return e.MachineType
}

// InstanceTypes is what the app node groups may launch: the machine type, and with Spot
// the same size of similar families.
func (e Env) InstanceTypes() []string {
	types := []string{e.MachineType}
	if e.Spot {
		for _, f := range Families[e.Family] {
			types = append(types, f+e.MachineType[len(e.Family):])
		}
	}
	return types
}

// BlockNodes is how many nodes the env's block holds.
func (e Env) BlockNodes() int { return MaxNodes(e.CIDR.Env.Bits(), e.HA) }

// MaxPods is how many app pods fit when the autoscaler reaches NodeMax.
func (e Env) MaxPods() int { return e.NodeMax * e.PodsPerNode }

// Ranges mirrors the cidrsubnet() split in the generated Terraform module: per zone, a
// quarter of the block for nodes and pods, and small subnets from the last quarter.
type Ranges struct {
	Env             netip.Prefix
	Private         [3]netip.Prefix // nodes and pods
	Public          [3]netip.Prefix // load balancers and NAT gateways
	Database        [3]netip.Prefix // RDS
	ControlPlane    [3]netip.Prefix // where the EKS control plane reaches into the VPC
	PublicAll       netip.Prefix    // covers Public
	DatabaseAll     netip.Prefix    // covers Database
	ControlPlaneAll netip.Prefix    // covers ControlPlane
	NextRegion      netip.Prefix    // kept free for this env's second region
}

// DBSize sizes the in-cluster database and its dedicated node groups.
type DBSize struct {
	MachineType string
	Instances   int // 3 with HA (one per zone), 1 without
	CPU         string
	Memory      string
	Storage     string
	WALStorage  string
}

func CheckRegion(s string) error {
	if s == "us-west-1" {
		return errors.New("newer accounts only get two zones there and cplan needs three: use us-west-2")
	}
	if _, ok := Regions[s]; !ok {
		return errors.New("not an AWS region, e.g. eu-west-1")
	}
	return nil
}

// RegionInfo is where a region is, e.g. "Ireland · 3 zones"; empty for an unknown region.
func RegionInfo(region string) string {
	if Regions[region] == "" {
		return ""
	}
	return Regions[region] + " · 3 zones"
}

// SizeNodes sizes the app nodes with an AWS machine family. maxPods is only accepted as
// EKS's own value: changing it on managed nodes takes a custom machine image.
func SizeNodes(peakPods int, size plan.PodSize, ha bool, family string, maxPods int) (plan.NodePool, error) {
	if _, ok := Families[family]; !ok {
		return plan.NodePool{}, fmt.Errorf("machine family %q: use t3a, m6a, m7a or m7i", family)
	}
	if maxPods != MaxPodsPerNode {
		return plan.NodePool{}, fmt.Errorf("max pods per node %d: EKS sets this itself, to %d", maxPods, MaxPodsPerNode)
	}

	sizes := []string{"large", "xlarge", "2xlarge", "4xlarge"}
	if family == "t3a" {
		sizes = sizes[:3] // there is no t3a.4xlarge
	}
	var machines []plan.Machine
	for i, s := range sizes {
		m := plan.Machine{Name: family + "." + s}
		cpu := float64(int(2) << i) // large has 2 vCPUs, each size up doubles it
		m.CPU, m.Mem = Allocatable(cpu, 4*cpu)
		machines = append(machines, m)
	}
	return plan.SizeNodes(peakPods, size, ha, machines, maxPods, MaxNodes(LargestBlock, ha))
}

// MaxNodes is how many nodes an env block of that size holds: each zone's nodes and their
// pods share a quarter of it, minus the 5 IPs AWS keeps per subnet. Without HA only one
// zone has nodes. 14 or 42 for a /19.
func MaxNodes(block int, ha bool) int {
	if block < LargestBlock || block > SmallestBlock {
		return 0
	}
	return zones(ha) * ((1<<(30-block) - 5) / NodeIPs)
}

// PeakNodes is the most nodes an env runs: its app nodes at peak, the in-cluster database
// nodes, the system nodes next to Spot ones and the extra nodes upgrades add. All take IPs
// from the private subnets.
func PeakNodes(a plan.Answers, e plan.EnvAnswer) (app, db, system, upgrade int, err error) {
	pool, err := appPool(a, e)
	if err != nil {
		return 0, 0, 0, 0, err
	}

	// An upgrade can add 2 nodes to each node group, and there's one group per zone.
	groups := zones(e.HA)
	if a.Database == plan.DatabaseCNPG || a.Database == plan.DatabaseMOCO {
		db = dbSize(e.Name, e.Prod, e.HA).Instances
		groups += zones(e.HA)
	}
	if e.Spot {
		system = zones(e.HA)
		groups += zones(e.HA)
	}
	return pool.Max, db, system, 2 * groups, nil
}

// Blocks gives each env its pinned block, or the smallest one that holds Headroom times the
// nodes it needs at peak. A /16 is the most a VPC takes, so there the headroom shrinks.
func Blocks(a plan.Answers) ([]netip.Prefix, error) {
	for _, r := range a.Reserved {
		if r.Overlaps(ServicesRange) {
			return nil, fmt.Errorf("%s overlaps %s, which every cluster uses for its Kubernetes Services", r, ServicesRange)
		}
	}

	envs := slices.Clone(a.Envs)
	for i, e := range envs {
		nodes, need := 1, 1 // the pods answer shows its own error
		if app, db, system, upgrade, err := PeakNodes(a, e); err == nil {
			// The system nodes never grow, so they get no headroom.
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
			if fits := MaxNodes(bits, e.HA); need > fits {
				return nil, fmt.Errorf("%s: block %s holds %d nodes, %s needs up to %d during upgrades", e.Name, what, fits, e.Name, need)
			}
			continue
		}

		envs[i].Bits = SmallestBlock
		for envs[i].Bits > LargestBlock && MaxNodes(envs[i].Bits, e.HA) < Headroom*nodes {
			envs[i].Bits--
		}
		if fits := MaxNodes(LargestBlock, e.HA); need > fits {
			return nil, fmt.Errorf("%s: needs up to %d nodes during upgrades, more than the largest block (/%d) holds: %d", e.Name, need, LargestBlock, fits)
		}
	}
	return plan.Assign(envs, a.Reserved)
}

// Allocatable is the vCPU and GiB app pods can request on an EKS node: capacity minus what
// EKS reserves (255 MiB plus 11 MiB per max pod, 6% of the first vCPU and less of the next
// ones) and the 100 MiB eviction threshold, from
// https://github.com/awslabs/amazon-eks-ami, minus about 0.3 vCPU and 0.5 GiB requested by
// the DaemonSets (VPC CNI, kube-proxy, EBS CSI, Pod Identity).
func Allocatable(cpu, mem float64) (float64, float64) {
	cpuReserved := 0.06 + 0.01 + 0.005*min(max(cpu-2, 0), 2) + 0.0025*max(cpu-4, 0)
	memReserved := (255 + 11*MaxPodsPerNode + 100) / 1024.0
	return cpu - cpuReserved - 0.3, mem - memReserved - 0.5
}

// appPool is env e's app nodes: sized from its peak, then the user's node min and max.
func appPool(a plan.Answers, e plan.EnvAnswer) (plan.NodePool, error) {
	pool, err := SizeNodes(e.PeakPods, a.PodSize, e.HA, e.Machines, cmp.Or(e.MaxPods, MaxPodsPerNode))
	if err != nil {
		return pool, err
	}
	return pool.Limit(e.NodeMin, e.NodeMax, e.HA, e.PeakPods)
}

func zones(ha bool) int {
	if ha {
		return 3
	}
	return 1
}

func split(b netip.Prefix) Ranges {
	r := Ranges{
		Env:             b,
		PublicAll:       plan.Subnet(b, 4, 12),
		DatabaseAll:     plan.Subnet(b, 4, 13),
		ControlPlaneAll: plan.Subnet(b, 6, 56),
		NextRegion:      plan.NextRegion(b),
	}
	for i := range 3 {
		r.Private[i] = plan.Subnet(b, 2, i)
		r.Public[i] = plan.Subnet(b, 6, 48+i)
		r.Database[i] = plan.Subnet(b, 6, 52+i)
		r.ControlPlane[i] = plan.Subnet(b, 8, 224+i)
	}
	return r
}

func hostname(env string, prod bool, domain string) string {
	if prod {
		return "app." + domain
	}
	return "app." + env + "." + domain
}

// dbSize picks starting in-cluster database sizes; they end up in k8s/<env>/<workload>.yaml.
// WALStorage is CloudNativePG only.
func dbSize(env string, prod, ha bool) DBSize {
	var db DBSize
	switch {
	case prod:
		db = DBSize{MachineType: "r6a.xlarge", CPU: "2", Memory: "16Gi", Storage: "100Gi", WALStorage: "20Gi"}
	case env == "dev":
		db = DBSize{MachineType: "t3a.large", CPU: "500m", Memory: "2Gi", Storage: "20Gi", WALStorage: "5Gi"}
	default:
		db = DBSize{MachineType: "r6a.large", CPU: "1", Memory: "8Gi", Storage: "50Gi", WALStorage: "10Gi"}
	}

	db.Instances = zones(ha)
	return db
}
