package main

import (
	"fmt"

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
	managedDB     string       // the provider's managed Postgres, e.g. "Cloud SQL"
	splitHelp     string       // how an env block is cut up
	sizingHelp    string       // how peak pods turn into nodes
	avoid         []avoidRange // provider-specific ranges worth keeping clear
	sizeNodes     func(peakPods int, size plan.PodSize, ha bool) (plan.NodePool, error)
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
		regionHelp: "Closest to your users, with the services you need. All envs use the same one,\n" +
			"so stg behaves like prod. e.g. europe-west1, us-central1, asia-southeast1.",
		checkRegion: gcp.CheckRegion,
		managedDB:   "Cloud SQL",
		splitHelp:   "nodes /22, services /22, pods /17",
		sizingHelp: "How many of your app's pods run at peak in each environment? From that, cplan picks the\n" +
			"node machine (the smallest e2-standard that fits peak on 12 nodes or fewer, with 25% spare)\n" +
			"and the node count the autoscaler moves between. HA nodes come in threes, one per zone.",
		avoid: []avoidRange{
			{gcp.AutoModeRange.String(), "GCP auto-mode / default VPCs (any old project you might peer with)", true},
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
