package flow

import (
	"fmt"
	"net/netip"

	"cplan/aws"
	"cplan/azure"
	"cplan/gcp"
	"cplan/plan"
)

// Columns of a provider's plan table (Result.Rows).
const (
	ColEnv = iota
	_
	ColHA
	_
	_
	ColMachine
	_
	_
	ColHostname
)

// Providers lists every cloud cplan offers, in picker order. To add one, write a
// package like gcp/ and add an entry here; entries without Build show as coming soon.
var Providers = []Provider{
	awsProvider(),
	azureProvider(),
	gcpProvider(),
}

// Provider is everything the questions and the summary need to know about one cloud.
type Provider struct {
	Key, Label    string
	DefaultRegion string
	RegionHelp    string
	CheckRegion   func(string) error
	RegionInfo    func(string) string // where a region is and its zones; empty if unknown
	ManagedDB     string              // the provider's managed database service, e.g. "Cloud SQL"
	SplitHelp     string              // how an env block is cut up
	SizingHelp    string              // how peak pods turn into nodes
	Families      []Option            // node machine families, the first is the default
	HAFamily      string              // default family for HA envs, so stg and prod match
	Avoid         []Range             // provider-specific ranges worth keeping clear
	SizeNodes     func(peakPods int, size plan.PodSize, ha bool, family string, maxPods int) (plan.NodePool, error)
	Blocks        func(plan.Answers) ([]netip.Prefix, error) // each env's block, pinned or suggested
	MaxNodes      func(block, maxPods int, ha bool) int      // nodes an env block of that size holds at that max pods per node
	PeakNodes     func(plan.Answers, plan.EnvAnswer) (app, db, system, upgrade int, err error)
	Headroom      int    // a suggested block holds this many times an env's peak nodes
	BlockWhy      string // why a suggested block has its size, empty when Headroom decides it
	LargestBlock  int    // env blocks go from /LargestBlock to /SmallestBlock
	SmallestBlock int
	MaxPods       int            // default max pods per node
	MaxPodsChoice []int          // max pods per node a user can pick, smallest first; one means no choice
	FitsHelp      string         // how many nodes a block fits and why, at the default max pods per node
	SpotNotice    string         // how long before the cloud takes a Spot node back
	Boundary      string         // what each env gets one of: "projects", "accounts", "subscriptions"
	SharedHelp    string         // what Shared VPC does, next to its checkbox; empty hides it
	PublicAPI     bool           // the Kubernetes API has a public endpoint limited by IP, so ask where kubectl connects from
	Whys          map[string]Why // explanations that differ from the common ones, by field
	Build         func(plan.Answers) (Result, error)
}

// Option is one choice in a list: Value is stored, Label is shown.
type Option struct {
	Value, Label string
}

// Range is a CIDR worth keeping clear and why.
type Range struct {
	CIDR, Why string
	On        bool // ticked by default
}

// Result is a built plan: the files to write and a table of what each env gets.
type Result struct {
	Files   map[string][]byte
	Headers []string
	Rows    [][]string
	Note    string
	Slices  map[string][]Slice  // per env name: how its block is cut up, in address order
	Maps    map[string]Topology // per env name: what the page draws
}

// Slice is one part of an env block and what gets an IP from it.
type Slice struct {
	Name, CIDR, IPs, For string
}

// ByKey is the provider with that key, or a zero Provider.
func ByKey(key string) Provider {
	for _, p := range Providers {
		if p.Key == key {
			return p
		}
	}
	return Provider{}
}

func gcpProvider() Provider {
	return Provider{
		Key:           "gcp",
		Label:         "Google Cloud (GKE)",
		DefaultRegion: gcp.DefaultRegion,
		RegionHelp:    "Closest to your users, with the services you need. All envs use the same one, so stg behaves like prod. e.g. europe-west1, us-central1.",
		CheckRegion:   gcp.CheckRegion,
		RegionInfo:    gcp.RegionInfo,
		ManagedDB:     "Cloud SQL",
		SplitHelp:     fmt.Sprintf("Suggested: the smallest block with room for %d times the nodes this env needs at peak.", gcp.Headroom),
		SizingHelp: fmt.Sprintf("From that, cplan picks the smallest machine in your family that fits peak on %d nodes or fewer "+
			"with 25%% spare, and the node range the autoscaler moves between. HA nodes come in threes, one per zone.", plan.MaxPoolNodes),
		Families: []Option{
			{"e2-standard", "e2-standard   cheapest, older CPUs"},
			{"n2d-standard", "n2d-standard  AMD, faster; balanced prod"},
			{"t2d-standard", "t2d-standard  full core per vCPU; web/APIs"},
			{"n4-standard", "n4-standard   newest Intel, Hyperdisk"},
		},
		HAFamily: "n2d-standard",
		Avoid: []Range{
			{gcp.AutoModeRange.String(), "GCP default VPCs", true},
		},
		SizeNodes:     gcp.SizeNodes,
		Blocks:        gcp.Blocks,
		MaxNodes:      func(block, maxPods int, _ bool) int { return gcp.MaxNodes(block, maxPods) },
		PeakNodes:     gcp.PeakNodes,
		Headroom:      gcp.Headroom,
		LargestBlock:  gcp.LargestBlock,
		SmallestBlock: gcp.SmallestBlock,
		MaxPods:       gcp.MaxPodsPerNode,
		MaxPodsChoice: []int{32, 64, 110},
		FitsHelp: "fits nodes, at the default 64 max pods per node (110 halves it): half the block is for pods and each node takes 128 pod IPs. " +
			"A /19 has 4,096 pod IPs, so 32 nodes. The 128 is 64 max pods per node, doubled by GKE so a restarting pod always has a free IP. " +
			"64 balances nodes against pods: more pods per node means fewer nodes per block.",
		SpotNotice: "30s",
		Boundary:   "projects",
		SharedHelp: "a separate project owns the networks and lends each env its own; envs stay apart; needs a GCP organization",
		Build: func(a plan.Answers) (Result, error) {
			p, err := gcp.New(a)
			if err != nil {
				return Result{}, err
			}

			files, err := gcp.Render(p)
			if err != nil {
				return Result{}, err
			}

			headers, rows := p.Table()
			res := Result{Files: files, Headers: headers, Rows: rows, Slices: map[string][]Slice{}, Maps: map[string]Topology{},
				Note: "state in gs://" + p.StateBucket + " · max pods per node:"}
			for _, e := range p.Envs {
				res.Note += fmt.Sprintf(" %s %d", e.Name, e.MaxPodsPerNode)
			}
			psa := "Cloud SQL's private IP"
			if !p.CloudSQL() {
				psa = "reserved, unused without Cloud SQL"
			}
			for _, e := range p.Envs {
				c := e.CIDR
				res.Maps[e.Name] = gcpTopology(p, e)
				var out []Slice
				free := 1 << (32 - c.Env.Bits())
				for _, s := range []struct {
					name string
					r    netip.Prefix
					use  string
				}{
					{"nodes", c.Nodes, "one IP per VM"},
					{"proxy-only", c.ProxyOnly, "regional and internal load balancers"},
					{"private services", c.PSA, psa},
					{"Services", c.Services, "one per Kubernetes Service"},
					{"pods", c.Pods, fmt.Sprintf("%d per node, so %d nodes", gcp.NodePodIPs(e.MaxPodsPerNode), e.BlockNodes())},
				} {
					out = append(out, Slice{s.name, s.r.String(), plan.IPs(s.r), s.use})
					free -= 1 << (32 - s.r.Bits())
				}
				res.Slices[e.Name] = append(out, Slice{"free", "the rest", plan.Count(free), "a second pod range or new subnets later"},
					Slice{"2nd region", c.NextRegion.String(), plan.IPs(c.NextRegion), "kept free, outside this block"})
			}
			return res, nil
		},
	}
}

func awsProvider() Provider {
	return Provider{
		Key:           "aws",
		PublicAPI:     true,
		Label:         "AWS (EKS)",
		DefaultRegion: aws.DefaultRegion,
		RegionHelp:    "Closest to your users, with the services you need. All envs use the same one, so stg behaves like prod. e.g. eu-west-1, us-east-1.",
		CheckRegion:   aws.CheckRegion,
		RegionInfo:    aws.RegionInfo,
		ManagedDB:     "RDS",
		SplitHelp: fmt.Sprintf("Suggested: the smallest block with room for %d times the nodes this env needs at peak, or a /%d, the most an AWS network takes.",
			aws.Headroom, aws.LargestBlock),
		SizingHelp: fmt.Sprintf("From that, cplan picks the smallest machine in your family that fits peak on %d nodes or fewer "+
			"with 25%% spare, and the node range the autoscaler moves between. HA nodes come in threes, one per zone.", plan.MaxPoolNodes),
		Families: []Option{
			{"t3a", "t3a  cheapest, burstable; dev"},
			{"m6a", "m6a  AMD, steady; balanced prod"},
			{"m7a", "m7a  full core per vCPU; web/APIs"},
			{"m7i", "m7i  newer Intel"},
		},
		HAFamily:      "m6a",
		SizeNodes:     aws.SizeNodes,
		Blocks:        aws.Blocks,
		MaxNodes:      func(block, _ int, ha bool) int { return aws.MaxNodes(block, ha) },
		PeakNodes:     aws.PeakNodes,
		Headroom:      aws.Headroom,
		LargestBlock:  aws.LargestBlock,
		SmallestBlock: aws.SmallestBlock,
		MaxPods:       aws.MaxPodsPerNode,
		MaxPodsChoice: []int{aws.MaxPodsPerNode},
		FitsHelp: fmt.Sprintf("fits nodes, for an env with HA; without HA its nodes run in one zone, so a third of it. Each zone gets a quarter of the block, "+
			"and a node takes up to %d IPs of it: 110 pods, a spare block of 16 and its own addresses. A /19 has 2,048 IPs per zone, so 14 nodes, 42 over 3 zones.", aws.NodeIPs),
		SpotNotice: "2 minutes",
		Boundary:   "accounts",
		SharedHelp: "a separate account owns the networks and lends each env its own; envs stay apart",
		Whys:       awsWhys,
		Build: func(a plan.Answers) (Result, error) {
			p, err := aws.New(a)
			if err != nil {
				return Result{}, err
			}

			files, err := aws.Render(p)
			if err != nil {
				return Result{}, err
			}

			headers, rows := p.Table()
			res := Result{Files: files, Headers: headers, Rows: rows, Slices: map[string][]Slice{}, Maps: map[string]Topology{},
				Note: fmt.Sprintf("state in s3://%s · Kubernetes Services in %s, inside each cluster", p.StateBucket, aws.ServicesRange)}
			db := "RDS, one subnet per zone"
			if !p.RDS() {
				db = "reserved, unused without RDS"
			}
			for _, e := range p.Envs {
				c := e.CIDR
				res.Maps[e.Name] = awsTopology(p, e)
				zone := func(i int) string {
					if i < e.Zones() {
						return fmt.Sprintf("up to %d IPs per node with its pods, so %d nodes", aws.NodeIPs, e.BlockNodes()/e.Zones())
					}
					return "no nodes without HA, ready for it"
				}
				var out []Slice
				free := 1 << (32 - c.Env.Bits())
				for _, s := range []struct {
					name string
					r    netip.Prefix
					use  string
				}{
					{"zone 1", c.Private[0], zone(0)},
					{"zone 2", c.Private[1], zone(1)},
					{"zone 3", c.Private[2], zone(2)},
					{"public", c.PublicAll, "load balancers and NAT, one subnet per zone"},
					{"database", c.DatabaseAll, db},
					{"control plane", c.ControlPlaneAll, "how EKS reaches the nodes, one subnet per zone"},
				} {
					out = append(out, Slice{s.name, s.r.String(), plan.IPs(s.r), s.use})
					free -= 1 << (32 - s.r.Bits())
				}
				res.Slices[e.Name] = append(out, Slice{"free", "the rest", plan.Count(free), "new subnets later"},
					Slice{"2nd region", c.NextRegion.String(), plan.IPs(c.NextRegion), "kept free, outside this block"})
			}
			return res, nil
		},
	}
}

func azureProvider() Provider {
	return Provider{
		Key:           "azure",
		PublicAPI:     true,
		Label:         "Azure (AKS)",
		DefaultRegion: azure.DefaultRegion,
		RegionHelp:    "Closest to your users, with the services you need. All envs use the same one, so stg behaves like prod. e.g. northeurope, eastus2.",
		CheckRegion:   azure.CheckRegion,
		RegionInfo:    azure.RegionInfo,
		ManagedDB:     "Flexible Server",
		SplitHelp:     fmt.Sprintf("Suggested: a /%d. It holds 1,000 nodes, the most cplan plans for, and leaves room for more subnets. Pods don't count, they have their own range.", azure.SuggestedBlock),
		SizingHelp: fmt.Sprintf("From that, cplan picks the smallest machine in your family that fits peak on %d nodes or fewer "+
			"with 25%% spare, and the node range the autoscaler moves between. HA nodes come in threes, one per zone.", plan.MaxPoolNodes),
		Families: []Option{
			{"Dasv5", "Dasv5  AMD, cheapest; dev"},
			{"Dasv6", "Dasv6  newer AMD, faster; balanced prod"},
			{"Fasv6", "Fasv6  full core per vCPU; web/APIs"},
			{"Dsv6", "Dsv6  newer Intel"},
		},
		HAFamily:      "Dasv6",
		SizeNodes:     azure.SizeNodes,
		Blocks:        azure.Blocks,
		MaxNodes:      func(block, _ int, _ bool) int { return azure.MaxNodes(block) },
		PeakNodes:     azure.PeakNodes,
		Headroom:      azure.Headroom,
		BlockWhy:      "default size, leaves room for more subnets",
		LargestBlock:  azure.LargestBlock,
		SmallestBlock: azure.SmallestBlock,
		MaxPods:       azure.MaxPodsPerNode,
		MaxPodsChoice: []int{60, azure.MaxPodsPerNode, 250},
		FitsHelp: fmt.Sprintf("fits nodes: each takes one IP from half the block, minus 5 that Azure keeps and %d for system nodes. "+
			"Pods get theirs from %s, outside the block. A /22 fits 503; from a /21 up the limit is AKS's own, 1,000.", azure.SystemNodes, azure.PodsRange),
		SpotNotice: "30 seconds",
		Boundary:   "subscriptions",
		Whys:       azureWhys,
		Build: func(a plan.Answers) (Result, error) {
			p, err := azure.New(a)
			if err != nil {
				return Result{}, err
			}

			files, err := azure.Render(p)
			if err != nil {
				return Result{}, err
			}

			headers, rows := p.Table()
			res := Result{Files: files, Headers: headers, Rows: rows, Slices: map[string][]Slice{}, Maps: map[string]Topology{},
				Note: fmt.Sprintf("state in storage account %s · pods in %s and Kubernetes Services in %s, inside each cluster", p.StateAccount, azure.PodsRange, azure.ServicesRange)}
			for _, e := range p.Envs {
				c := e.CIDR
				res.Maps[e.Name] = azureTopology(p, e)
				// The load balancer's subnet is a /24 in any block, so it has no slice of its own:
				// the page scales slices to other block sizes.
				res.Slices[e.Name] = []Slice{
					{"nodes", c.Nodes.String(), plan.IPs(c.Nodes), fmt.Sprintf("one per node, so %d app and database nodes; pods are in %s", e.BlockNodes(), azure.PodsRange)},
					{"small subnets", c.Other.String(), plan.IPs(c.Other), fmt.Sprintf("load balancer %s, database %s, the rest free", c.Gateway, c.Database)},
					{"2nd region", c.NextRegion.String(), plan.IPs(c.NextRegion), "kept free, outside this block"},
				}
			}
			return res, nil
		},
	}
}
