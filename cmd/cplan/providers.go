package main

import (
	"fmt"

	"charm.land/huh/v2"

	"cplan/gcp"
	"cplan/plan"
)

// providers lists every cloud cplan offers, in picker order. To add one, write a
// package like gcp/ and add an entry here; entries without build show as coming soon.
var providers = []provider{
	gcpProvider(),
	{key: "aws", label: "AWS (EKS) - coming soon"},
	{key: "azure", label: "Azure (AKS) - coming soon"},
}

// provider is everything the questions and the summary need to know about one cloud.
type provider struct {
	key, label    string
	defaultRegion string
	regionHelp    string
	checkRegion   func(string) error
	regionInfo    func(string) string  // where a region is and its zones; empty if unknown
	managedDB     string               // the provider's managed Postgres, e.g. "Cloud SQL"
	splitHelp     string               // how an env block is cut up
	sizingHelp    string               // how peak pods turn into nodes
	families      []huh.Option[string] // node machine families, the first is the default
	avoid         []avoidRange         // provider-specific ranges worth keeping clear
	sizeNodes     func(peakPods int, size plan.PodSize, ha bool, family string) (plan.NodePool, error)
	build         func(plan.Answers) (result, error)
}

type result struct {
	files   map[string][]byte
	headers []string
	rows    [][]string
	note    string
}

type avoidRange struct {
	cidr, why string
	on        bool // ticked by default
}

func gcpProvider() provider {
	return provider{
		key:           "gcp",
		label:         "Google Cloud (GKE)",
		defaultRegion: gcp.DefaultRegion,
		regionHelp:    "Closest to your users, with the services you need. All envs use the same one, so stg behaves like prod. e.g. europe-west1, us-central1.",
		checkRegion:   gcp.CheckRegion,
		regionInfo:    gcp.RegionInfo,
		managedDB:     "Cloud SQL",
		splitHelp: "Inside each /16 (65,536 IPs): pods /17 (32,768 IPs, up to 16,384 pods: GKE reserves 2 IPs per pod " +
			"so a new pod never gets an IP that was just freed), nodes /22 (1,024), Services /22 (1,024), " +
			"proxy-only /23 (512), private services /20 (4,096), ~26,000 left free.",
		sizingHelp: fmt.Sprintf("From that, cplan picks the smallest machine in your family that fits peak on %d nodes or fewer "+
			"with 25%% spare, and the node range the autoscaler moves between. HA nodes come in threes, one per zone.", plan.MaxPoolNodes),
		families: []huh.Option[string]{
			huh.NewOption("e2-standard   cheapest, older CPUs", "e2-standard"),
			huh.NewOption("n2d-standard  AMD, faster; balanced prod", "n2d-standard"),
			huh.NewOption("t2d-standard  full core per vCPU; web/APIs", "t2d-standard"),
			huh.NewOption("n4-standard   newest Intel, Hyperdisk", "n4-standard"),
		},
		avoid: []avoidRange{
			{gcp.AutoModeRange.String(), "GCP default VPCs", true},
		},
		sizeNodes: gcp.SizeNodes,
		build: func(a plan.Answers) (result, error) {
			p, err := gcp.New(a)
			if err != nil {
				return result{}, err
			}

			files, err := gcp.Render(p)
			if err != nil {
				return result{}, err
			}

			headers, rows := p.Table()
			return result{files: files, headers: headers, rows: rows, note: fmt.Sprintf("state in gs://%s · per cluster at most %d nodes, %d pods per node", p.StateBucket, gcp.MaxNodes, gcp.MaxPodsPerNode)}, nil
		},
	}
}
