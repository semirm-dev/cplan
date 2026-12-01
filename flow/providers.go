package flow

import (
	"fmt"

	"cplan/gcp"
	"cplan/plan"
)

// Columns of a provider's plan table (Result.Rows).
const (
	ColEnv = iota
	_
	ColHA
	ColLocation
	ColBlock
	ColNodes
	ColMachine
	_
	ColMaxPods
	_
	ColHostname
)

// Providers lists every cloud cplan offers, in picker order. To add one, write a
// package like gcp/ and add an entry here; entries without Build show as coming soon.
var Providers = []Provider{
	gcpProvider(),
	{Key: "aws", Label: "AWS (EKS) - coming soon"},
	{Key: "azure", Label: "Azure (AKS) - coming soon"},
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
	Avoid         []Range             // provider-specific ranges worth keeping clear
	SizeNodes     func(peakPods int, size plan.PodSize, ha bool, family string) (plan.NodePool, error)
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
		SplitHelp: "Inside each /16 (65,536 IPs): pods /17 (32,768 IPs, up to 16,384 pods: GKE reserves 2 IPs per pod " +
			"so a new pod never gets an IP that was just freed), nodes /22 (1,024), Services /20 (4,096), " +
			"proxy-only /23 (512), private services /20 (4,096), ~23,000 left free.",
		SizingHelp: fmt.Sprintf("From that, cplan picks the smallest machine in your family that fits peak on %d nodes or fewer "+
			"with 25%% spare, and the node range the autoscaler moves between. HA nodes come in threes, one per zone.", plan.MaxPoolNodes),
		Families: []Option{
			{"e2-standard", "e2-standard   cheapest, older CPUs"},
			{"n2d-standard", "n2d-standard  AMD, faster; balanced prod"},
			{"t2d-standard", "t2d-standard  full core per vCPU; web/APIs"},
			{"n4-standard", "n4-standard   newest Intel, Hyperdisk"},
		},
		Avoid: []Range{
			{gcp.AutoModeRange.String(), "GCP default VPCs", true},
		},
		SizeNodes: gcp.SizeNodes,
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
			return Result{Files: files, Headers: headers, Rows: rows, Note: fmt.Sprintf("state in gs://%s · per cluster at most %d nodes, %d pods per node", p.StateBucket, gcp.MaxNodes, gcp.MaxPodsPerNode)}, nil
		},
	}
}
