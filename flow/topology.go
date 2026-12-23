package flow

import (
	"fmt"
	"strings"

	"cplan/aws"
	"cplan/azure"
	"cplan/gcp"
)

// Topology is what the page draws for one env: what sits where, and how traffic gets in and out.
type Topology struct {
	Owner        string // the env's project, account or subscription
	Network      Piece
	LB           *Piece    // nil without public HTTPS
	LBOutside    bool      // the load balancer isn't in the env's network
	Gateway      *Piece    // the internet gateway, AWS only
	Public       *Piece    // the subnets LB sits in, on AWS the NAT gateways too; nil on GCP
	Proxy        *Piece    // the proxy-only subnet, GCP only
	Subnets      []Subnets // of every zone, with or without nodes, AWS only
	NAT          Piece
	Nodes        Piece
	Zones        []string // range of each zone the nodes run in, empty when zones share one
	Ranges       []Piece  // of nodes, pods and Services, where zones share a subnet
	Pools        []Pool
	DB           *Piece // nil without a managed database
	DBOutside    bool   // the managed database isn't in the env's network
	ControlPlane Piece
}

// addDBNodes adds the nodes of a database that runs in the cluster.
func (t *Topology) addDBNodes(engine, name, machine string, ha bool) {
	t.Pools = append(t.Pools, Pool{name, strings.TrimPrefix(machine, "Standard_"), 1, 1})
	if ha {
		t.Nodes.About += " " + engine + " runs on its own nodes, one copy per zone, and another copy takes over if one fails."
	} else {
		t.Nodes.About += " " + engine + " runs on its own node, with one copy."
	}
}

// addSystemNodes adds the on-demand nodes that run next to Spot app nodes.
func (t *Topology) addSystemNodes(machine string) {
	t.Pools = append(t.Pools, Pool{"system", machine, 1, 1})
	t.Nodes.About += " The system nodes are on-demand: they run Kubernetes' own pods, so losing Spot nodes doesn't take those down."
}

// Piece is one box: Title and Sub are on it, About shows when it's picked.
type Piece struct {
	Title, Sub, About string
}

// Subnets are one zone's public and private range.
type Subnets struct {
	Public, Private string
}

// Pool is a group of nodes; Min and Max are per zone.
type Pool struct {
	Name, Machine string
	Min, Max      int
}

func gcpTopology(p gcp.Plan, e gcp.Env) Topology {
	c, zones := e.CIDR, 1
	if e.HA {
		zones = 3
	}
	t := Topology{
		Owner:     "project " + e.Project,
		Network:   network("VPC", c.Env.String(), "project", p.HostProject),
		LBOutside: true,
		DBOutside: true,
		Proxy: &Piece{"proxy-only subnet", c.ProxyOnly.String(),
			"Empty for now. Google's proxies take addresses here if you add an internal or regional load balancer. The public one doesn't need it."},
		NAT: nat("Cloud NAT", e.NATIPs),
		Nodes: Piece{"node subnet", "one subnet for every zone",
			nodesAbout(e.NodeMin, e.NodeMax) + " On GCP a subnet covers the whole region. Pods and Services have their own ranges in it. Nodes reach Google's own APIs without going through NAT."},
		Ranges: []Piece{
			{Title: "nodes " + c.Nodes.String(), Sub: "one IP per node"},
			{Title: "pods " + c.Pods.String(), Sub: "secondary range"},
			{Title: "Services " + c.Services.String(), Sub: "secondary range"},
		},
		Zones: make([]string, zones),
		Pools: []Pool{appPool(e.Machine(), e.NodeMin, e.NodeMax, zones)},
		ControlPlane: Piece{"control plane", "run by Google",
			"The Kubernetes API, outside your VPC. kubectl reaches it by its DNS name and signs in with your Google account, so no VPN. Nodes reach it through a private address inside the VPC."},
	}
	t.NAT.About += " Cloud NAT is part of the network, not a machine in a subnet: it serves every zone and only lets connections start from inside."
	if e.Hostname != "" {
		t.LB = lb(e.Hostname, "Runs at Google's edge, outside your VPC.")
	}
	if p.CloudSQL() {
		t.DB = managedDB("Cloud SQL", p.Engine(), c.PSA.String(), e.HA)
		t.DB.About += " It runs in Google's own network, peered with your VPC, and answers on an address from this range."
	}
	if e.Spot {
		t.addSystemNodes("e2-standard-2")
	}
	if p.InCluster() {
		t.addDBNodes(p.Engine(), p.Workload(), e.DB.MachineType, e.HA)
	}
	return t
}

func awsTopology(p aws.Plan, e aws.Env) Topology {
	c, nats := e.CIDR, e.Zones()
	t := Topology{
		Owner:   "account " + e.Account,
		Network: network("VPC", c.Env.String(), "account", p.NetworkAccount),
		NAT:     nat("NAT gateway", nats),
		Gateway: &Piece{"internet gateway", "the VPC's door to the internet",
			"Everything between the VPC and the internet passes here. Only the public subnets have a route to it, so nothing outside can reach the nodes directly."},
		Public: &Piece{"public subnets " + c.PublicAll.String(), "one per zone",
			"Only hold NAT gateways and the load balancer, never nodes or pods. Their route table sends internet traffic to the internet gateway."},
		Nodes: Piece{"private subnets", "nodes and pods, one subnet per zone", nodesAbout(e.NodeMin, e.NodeMax) + " Pods take addresses from the same subnets. Each subnet's route table sends internet traffic to a NAT gateway."},
		Pools: []Pool{appPool(e.Machine(), e.NodeMin, e.NodeMax, e.Zones())},
		ControlPlane: Piece{"control plane", "run by AWS",
			fmt.Sprintf("The Kubernetes API, outside your VPC. It and the nodes reach each other through small subnets in %s, not over the internet. kubectl signs in with IAM, so no VPN.", c.ControlPlaneAll)},
	}
	t.NAT.About += " It only lets connections start from inside."
	if e.HA {
		t.NAT.About += " Each zone uses its own, so losing a zone doesn't cut the others off."
	}
	for i := range c.Public {
		t.Subnets = append(t.Subnets, Subnets{c.Public[i].String(), c.Private[i].String()})
	}
	for _, r := range c.Private[:e.Zones()] {
		t.Zones = append(t.Zones, r.String())
	}
	if e.Hostname != "" {
		t.LB = lb(e.Hostname, "An Application Load Balancer that spans the public subnets of all three zones.")
	}
	if p.RDS() {
		t.DB = managedDB("RDS", p.Engine(), c.DatabaseAll.String(), e.HA)
	}
	if e.Spot {
		t.addSystemNodes("t3a.large")
	}
	if p.InCluster() {
		t.addDBNodes(p.Engine(), p.Workload(), e.DB.MachineType, e.HA)
	}
	return t
}

func azureTopology(p azure.Plan, e azure.Env) Topology {
	c := e.CIDR
	t := Topology{
		Owner:   "subscription " + e.Subscription,
		Network: network("VNet", c.Env.String(), "", ""),
		NAT:     nat("NAT gateway", 1),
		Nodes: Piece{"node subnet", "one subnet for every zone",
			nodesAbout(e.NodeMin, e.NodeMax) + " On Azure a subnet covers every zone. Only nodes take addresses from it: pods and Services have ranges that exist only inside the cluster. The system nodes run Kubernetes' own pods; AKS requires them."},
		Ranges: []Piece{
			{Title: "nodes " + c.Nodes.String(), Sub: "one IP per node"},
			{Title: "pods " + azure.PodsRange.String(), Sub: "only in the cluster"},
			{Title: "Services " + azure.ServicesRange.String(), Sub: "only in the cluster"},
		},
		Zones: make([]string, e.Zones()),
		Pools: []Pool{appPool(e.Machine(), e.NodeMin, e.NodeMax, e.Zones()), {"system", "D4as_v5", 1, 1}},
		ControlPlane: Piece{"control plane", "run by Azure",
			"The Kubernetes API, outside your VNet. kubectl signs in with your Entra ID account, so no VPN. Nodes reach it through the NAT gateway, so that address is on its list of allowed ones."},
	}
	t.NAT.About += " It's attached to the node subnet, runs in every zone and only lets connections start from inside."
	if p.Ingress() {
		t.Public = &Piece{"gateway subnet " + c.Gateway.String(), "",
			"Only for the load balancer, Application Gateway for Containers: Azure wants a /24 of its own for it."}
	}
	if e.Hostname != "" {
		t.LB = lb(e.Hostname, fmt.Sprintf("Application Gateway for Containers, in its own subnet, %s.", c.Gateway))
	}
	if p.FlexibleServer() {
		t.DB = managedDB("Flexible Server", p.Engine(), c.Database.String(), e.HA)
		t.DB.About += " It has this subnet to itself, and its name only resolves inside the VNet."
	}
	if p.InCluster() {
		t.addDBNodes(p.Engine(), p.Workload(), e.DB.MachineType, e.HA)
	}
	return t
}

// network is an env's network; owner is who has it with Shared VPC, empty otherwise.
func network(kind, cidr, boundary, owner string) Piece {
	p := Piece{kind + " " + cidr, "", "This env's own network. It overlaps no other env, so you can connect them later."}
	if owner != "" {
		p.Sub = "owned by " + owner
		p.About = fmt.Sprintf("This env's network. The %s %s owns it and lets this env use it (Shared VPC). It overlaps no other env.", boundary, owner)
	}
	return p
}

func lb(host, where string) *Piece {
	return &Piece{"load balancer", host, "The only way in from the internet. Serves https://" + host + " and passes requests to your app pods. " + where}
}

func nat(name string, ips int) Piece {
	sub, about := "1 fixed IP", "this address"
	if ips > 1 {
		sub, about = fmt.Sprintf("%d fixed IPs", ips), "these addresses"
	}
	return Piece{name, sub, "The way out to the internet: nodes have no public IPs. Give " + about + " to partners who keep an allowlist."}
}

func managedDB(service, engine, cidr string, ha bool) *Piece {
	sub, about := engine+", one server", "No standby without HA."
	if ha {
		sub, about = engine+", primary + standby", "The standby is in another zone and takes over if the primary fails."
	}
	return &Piece{service + " " + cidr, sub, "Only has a private address, so nothing on the internet can reach it. " + about}
}

func appPool(machine string, nodeMin, nodeMax, zones int) Pool {
	return Pool{"app", strings.TrimPrefix(machine, "Standard_"), nodeMin / zones, nodeMax / zones}
}

func nodesAbout(nodeMin, nodeMax int) string {
	return fmt.Sprintf("%d to %d app nodes in total: filled squares always run, outlined ones are added under load.", nodeMin, nodeMax)
}
