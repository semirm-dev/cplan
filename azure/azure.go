// Package azure turns a plan into an Azure setup: a subscription and VNet per env, AKS with
// CNI Overlay, a NAT gateway, an optional Flexible Server or in-cluster database, optional
// HTTPS entrypoint. Render writes the Terraform, Kubernetes manifests and STEPS.md.
package azure

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"cplan/plan"
)

const (
	DefaultRegion = "northeurope"

	// MaxPodsPerNode is the default; AKS takes up to 250 with CNI Overlay.
	MaxPodsPerNode = 110

	// Env blocks only hold nodes and a few small subnets. A /22 is the smallest with room for
	// the /24 the load balancer needs.
	LargestBlock  = 16
	SmallestBlock = 22

	// Headroom is how many times the peak node count a suggested block holds.
	Headroom = 8

	// SystemNodes is the most nodes the system pool runs: 3 with HA, and 1 more in an upgrade.
	SystemNodes = 4

	// maxAppNodes is the most nodes an AKS node pool takes.
	maxAppNodes = 1000
)

var (
	// PodsRange holds pod IPs: a /24 per node, so 1,024 nodes. It's an overlay outside every
	// VNet, so all clusters share it.
	PodsRange = netip.MustParsePrefix("100.64.0.0/14")

	// ServicesRange holds ClusterIPs, also outside every VNet and the same in all clusters.
	ServicesRange = netip.MustParsePrefix("172.20.0.0/16")

	// Families maps each offered app node family (x86, 4 GiB per vCPU) to its machine types,
	// with the vCPUs left out.
	Families = map[string]string{
		"Dasv5": "Standard_D%das_v5",
		"Dasv6": "Standard_D%das_v6",
		"Fasv6": "Standard_F%das_v6",
		"Dsv6":  "Standard_D%ds_v6",
	}

	// Regions maps every public Azure region with 3 zones and StandardV2 NAT gateways to where
	// it is, from https://learn.microsoft.com/azure/reliability/regions-list (checked 2026-12-04).
	// shortcut: a static list, so a region launched later is rejected until it's added here.
	Regions = map[string]string{
		"australiaeast": "New South Wales", "austriaeast": "Vienna", "belgiumcentral": "Brussels",
		"brazilsouth": "São Paulo", "canadacentral": "Toronto", "centralindia": "Pune",
		"centralus": "Iowa", "chilecentral": "Santiago", "denmarkeast": "Copenhagen",
		"eastasia": "Hong Kong", "eastus": "Virginia", "eastus2": "Virginia", "francecentral": "Paris",
		"germanywestcentral": "Frankfurt", "indonesiacentral": "Jakarta", "israelcentral": "Israel",
		"italynorth": "Milan", "japaneast": "Tokyo", "japanwest": "Osaka", "koreacentral": "Seoul",
		"malaysiawest": "Kuala Lumpur", "mexicocentral": "Querétaro", "newzealandnorth": "Auckland",
		"northcentralus": "Illinois", "northeurope": "Ireland", "norwayeast": "Norway",
		"polandcentral": "Warsaw", "qatarcentral": "Doha", "saudiarabiaeast": "Dammam",
		"southafricanorth": "Johannesburg", "southcentralus": "Texas", "southeastasia": "Singapore",
		"southeastasia3": "Senai", "spaincentral": "Madrid", "swedencentral": "Gävle",
		"switzerlandnorth": "Zurich", "taiwannorth": "Taipei", "uaenorth": "Dubai", "uksouth": "London",
		"westeurope": "Netherlands", "westus2": "Washington", "westus3": "Phoenix",
	}

	// gatewayRegions are the Regions with Application Gateway for Containers, from
	// https://learn.microsoft.com/azure/application-gateway/for-containers/overview (checked 2026-12-04).
	gatewayRegions = []string{
		"australiaeast", "brazilsouth", "canadacentral", "centralindia", "centralus", "eastasia",
		"eastus", "eastus2", "francecentral", "germanywestcentral", "italynorth", "japanwest",
		"koreacentral", "northcentralus", "northeurope", "norwayeast", "southcentralus",
		"southeastasia", "swedencentral", "switzerlandnorth", "uaenorth", "uksouth", "westeurope",
		"westus2", "westus3",
	}
)

type Plan struct {
	Prefix       string
	Region       string
	StateAccount string // storage account with the Terraform state
	Registry     string // container registry every env pulls from
	Ops          string // the subscription with the state and registry: <prefix>-ops or an env's
	OpsEnv       string // the env whose subscription that is, empty for its own
	Database     plan.Database
	PodSize      plan.PodSize
	Reserved     []netip.Prefix
	GitHubRepo   string   // owner/repo that may push images from GitHub Actions, empty for none
	KubectlCIDRs []string // where kubectl may connect from, empty for the user to fill in
	Envs         []Env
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
		StateAccount: accountName(a.Prefix, "tfstate"),
		Registry:     accountName(a.Prefix, "images"),
		Ops:          a.Prefix + "-" + cmp.Or(a.Ops, "ops"),
		OpsEnv:       a.Ops,
		Database:     a.Database,
		PodSize:      a.PodSize,
		Reserved:     a.Reserved,
		GitHubRepo:   a.GitHubRepo,
		KubectlCIDRs: a.KubectlCIDRs,
	}

	for i, e := range a.Envs {
		if e.Name == "ops" && a.Ops == "" {
			return Plan{}, errors.New(`env "ops" clashes with the subscription that holds Terraform state and images, rename it`)
		}

		pool, err := appPool(a, e)
		if err != nil {
			return Plan{}, fmt.Errorf("%s: %w", e.Name, err)
		}
		env := Env{
			Name:            e.Name,
			Subscription:    a.Prefix + "-" + e.Name,
			BackupAccount:   accountName(a.Prefix, e.Name+"bak"),
			FlowLogsAccount: accountName(a.Prefix, e.Name+"flow"),
			HA:              e.HA,
			Prod:            e.Prod,
			PeakPods:        e.PeakPods,
			Budget:          e.Budget,
			AlertEmails:     e.AlertEmails,
			Spot:            e.Spot,
			MachineType:     pool.MachineType,
			NodeMin:         pool.Min,
			NodeMax:         pool.Max,
			PodsPerNode:     pool.PodsPerNode,
			MaxPodsPerNode:  cmp.Or(e.MaxPods, MaxPodsPerNode),
			CIDR:            split(blocks[i]),
			DB:              dbSize(e.Name, e.Prod, e.HA),
		}

		if e.HTTPS {
			if !slices.Contains(gatewayRegions, a.Region) {
				return Plan{}, fmt.Errorf("%s: HTTPS needs Application Gateway for Containers, which isn't in %s: turn HTTPS off or pick another region, e.g. %s", e.Name, a.Region, DefaultRegion)
			}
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

// FlexibleServer is whether the database is Azure's managed one.
func (p Plan) FlexibleServer() bool {
	return p.Database == plan.DatabaseManaged || p.Database == plan.DatabaseManagedMySQL
}

func (p Plan) CNPG() bool { return p.Database == plan.DatabaseCNPG }

func (p Plan) MOCO() bool { return p.Database == plan.DatabaseMOCO }

// InCluster is whether the database runs in the cluster, on its own node pools.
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

// DB is the database's short name in resource and file names: pg or mysql.
func (p Plan) DB() string {
	if p.MySQL() {
		return "mysql"
	}
	return "pg"
}

// Workload is the in-cluster database's node label: postgres or mysql.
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
	headers = []string{"ENV", "SUBSCRIPTION", "HA", "ZONES", "NODES", "MACHINE", "PODS/NODE", "MAX PODS", "HOSTNAME"}
	for _, e := range p.Envs {
		ha := "no"
		if e.HA {
			ha = "yes"
		}
		rows = append(rows, []string{
			e.Name, e.Subscription, ha, fmt.Sprint(e.Zones()),
			fmt.Sprintf("%d-%d", e.NodeMin, e.NodeMax), e.Machine(), fmt.Sprint(e.PodsPerNode), fmt.Sprint(e.MaxPods()), e.Hostname,
		})
	}
	return headers, rows
}

type Env struct {
	Name            string
	Subscription    string
	BackupAccount   string // storage account for in-cluster database backups
	FlowLogsAccount string // storage account for VNet flow logs
	HA              bool
	Prod            bool
	Hostname        string // empty without HTTPS
	PeakPods        int
	Budget          int      // monthly budget; zero means none
	AlertEmails     []string // get the budget alerts
	MachineType     string
	Spot            bool
	NodeMin         int
	NodeMax         int
	PodsPerNode     int // how many pods of the chosen size fit on one node
	MaxPodsPerNode  int // the most pods AKS lets a node run, whatever their size
	CIDR            Ranges
	DB              DBSize // only used with an in-cluster database
}

// Zones is how many availability zones the nodes run in, each with its own node pool.
func (e Env) Zones() int { return zones(e.HA) }

// Machine is the node machine type, marked when it runs on Spot.
func (e Env) Machine() string {
	if e.Spot {
		return e.MachineType + " (spot)"
	}
	return e.MachineType
}

// BlockNodes is how many app and database nodes the env's block holds.
func (e Env) BlockNodes() int { return MaxNodes(e.CIDR.Env.Bits()) }

// MaxPods is how many app pods fit when the autoscaler reaches NodeMax.
func (e Env) MaxPods() int { return e.NodeMax * e.PodsPerNode }

// Ranges mirrors the cidrsubnet() split in the generated Terraform module: half of the block
// for nodes, the rest for the small subnets. Subnets span all zones on Azure.
type Ranges struct {
	Env        netip.Prefix
	Nodes      netip.Prefix
	Other      netip.Prefix // the second half: Gateway, Database and free space
	Gateway    netip.Prefix // the load balancer, always a /24
	Database   netip.Prefix // Flexible Server
	NextRegion netip.Prefix // kept free for this env's second region
}

// DBSize sizes the in-cluster database and its dedicated node pools.
type DBSize struct {
	MachineType string
	Instances   int // 3 with HA (one per zone), 1 without
	CPU         string
	Memory      string
	Storage     string
	WALStorage  string
}

func CheckRegion(s string) error {
	if _, ok := Regions[s]; !ok {
		return errors.New("not an Azure region with 3 zones, e.g. northeurope")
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

// SizeNodes sizes the app nodes with an Azure machine family.
func SizeNodes(peakPods int, size plan.PodSize, ha bool, family string, maxPods int) (plan.NodePool, error) {
	machineType, ok := Families[family]
	if !ok {
		return plan.NodePool{}, fmt.Errorf("machine family %q: use Dasv5, Dasv6, Fasv6 or Dsv6", family)
	}
	if maxPods < 30 || maxPods > 250 {
		return plan.NodePool{}, fmt.Errorf("max pods per node %d: use 30 to 250", maxPods)
	}

	var machines []plan.Machine
	for _, cpu := range []int{2, 4, 8, 16} {
		m := plan.Machine{Name: fmt.Sprintf(machineType, cpu)}
		m.CPU, m.Mem = Allocatable(float64(cpu), float64(4*cpu), maxPods)
		machines = append(machines, m)
	}
	return plan.SizeNodes(peakPods, size, ha, machines, maxPods, MaxNodes(LargestBlock))
}

// MaxNodes is how many app and database nodes an env block of that size holds: one IP each
// from half the block, minus the 5 Azure keeps and the system nodes. 503 for a /22; from a
// /21 up AKS itself is the limit.
func MaxNodes(block int) int {
	if block < LargestBlock || block > SmallestBlock {
		return 0
	}
	return min(1<<(31-block)-5-SystemNodes, maxAppNodes)
}

// PeakNodes is the most nodes an env runs next to the system pool: its app nodes at peak, the
// in-cluster database nodes and the extra nodes upgrades add. system is 0: MaxNodes leaves room for it.
func PeakNodes(a plan.Answers, e plan.EnvAnswer) (app, db, system, upgrade int, err error) {
	pool, err := appPool(a, e)
	if err != nil {
		return 0, 0, 0, 0, err
	}

	// An upgrade adds 1 node to each node pool, and there's one pool per zone.
	pools := zones(e.HA)
	if a.Database == plan.DatabaseCNPG || a.Database == plan.DatabaseMOCO {
		db = dbSize(e.Name, e.Prod, e.HA).Instances
		pools *= 2
	}
	return pool.Max, db, 0, pools, nil
}

// Blocks gives each env its pinned block, or the smallest one that holds Headroom times the
// nodes it needs at peak.
func Blocks(a plan.Answers) ([]netip.Prefix, error) {
	for _, r := range a.Reserved {
		if r.Overlaps(PodsRange) {
			return nil, fmt.Errorf("%s overlaps %s, which every cluster uses for its pods", r, PodsRange)
		}
		if r.Overlaps(ServicesRange) {
			return nil, fmt.Errorf("%s overlaps %s, which every cluster uses for its Kubernetes Services", r, ServicesRange)
		}
	}

	envs := slices.Clone(a.Envs)
	for i, e := range envs {
		nodes, need := 1, 1 // the pods answer shows its own error
		if app, db, _, upgrade, err := PeakNodes(a, e); err == nil {
			nodes, need = app+db, app+db+upgrade
		}

		bits, what := e.Bits, fmt.Sprintf("/%d", e.Bits) // the user picked a size, or a whole block
		if b := e.Block; b.IsValid() {
			bits, what = b.Bits(), b.String()
		}
		if bits != 0 {
			if bits < LargestBlock || bits > SmallestBlock {
				return nil, fmt.Errorf("%s: block %s must be a /%d to /%d", e.Name, what, LargestBlock, SmallestBlock)
			}
			if fits := MaxNodes(bits); need > fits {
				return nil, fmt.Errorf("%s: block %s holds %d nodes, %s needs up to %d during upgrades", e.Name, what, fits, e.Name, need)
			}
			continue
		}

		if need > maxAppNodes {
			return nil, fmt.Errorf("%s: needs up to %d nodes during upgrades, more than one cluster holds: %d", e.Name, need, maxAppNodes)
		}
		// A bigger block than the one that reaches AKS's own limit adds nothing.
		envs[i].Bits = SmallestBlock
		for MaxNodes(envs[i].Bits) < min(Headroom*nodes, maxAppNodes) {
			envs[i].Bits--
		}
	}
	return plan.Assign(envs, a.Reserved)
}

// Allocatable is the vCPU and GiB app pods can request on an AKS node: capacity minus what
// AKS reserves (CPU by machine size, memory 50 MB plus 20 MB per max pod but at most a
// quarter) and the 100 MiB eviction threshold, from
// https://learn.microsoft.com/azure/aks/node-resource-reservations, minus about 0.3 vCPU and
// 0.5 GiB requested by the DaemonSets (Cilium, CNS, the disk and file CSI drivers).
func Allocatable(cpu, mem float64, maxPods int) (float64, float64) {
	cpuReserved := 0.06 + 0.02*min(cpu, 4) + 0.01*max(cpu-4, 0)
	memReserved := min(float64(50+20*maxPods)/1024, mem/4) + 100/1024.0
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
	return Ranges{
		Env:        b,
		Nodes:      plan.Subnet(b, 1, 0),
		Other:      plan.Subnet(b, 1, 1),
		Gateway:    plan.Subnet(b, 24-b.Bits(), 1<<(23-b.Bits())),
		Database:   plan.Subnet(b, 4, 12),
		NextRegion: plan.NextRegion(b),
	}
}

func hostname(env string, prod bool, domain string) string {
	if prod {
		return "app." + domain
	}
	return "app." + env + "." + domain
}

// accountName is a storage account or registry name. They're global and take at most 24
// letters and digits, so the prefix loses its hyphens and everything after 11 characters.
func accountName(prefix, suffix string) string {
	p := strings.ReplaceAll(prefix, "-", "")
	return p[:min(len(p), 11)] + suffix
}

// dbSize picks starting in-cluster database sizes; they end up in k8s/<env>/<workload>.yaml.
// WALStorage is CloudNativePG only.
func dbSize(env string, prod, ha bool) DBSize {
	var db DBSize
	switch {
	case prod:
		db = DBSize{MachineType: "Standard_E4as_v5", CPU: "2", Memory: "16Gi", Storage: "128Gi", WALStorage: "32Gi"}
	case env == "dev":
		db = DBSize{MachineType: "Standard_D2as_v5", CPU: "500m", Memory: "2Gi", Storage: "32Gi", WALStorage: "8Gi"}
	default:
		db = DBSize{MachineType: "Standard_E2as_v5", CPU: "1", Memory: "8Gi", Storage: "64Gi", WALStorage: "16Gi"}
	}

	db.Instances = zones(ha)
	return db
}
