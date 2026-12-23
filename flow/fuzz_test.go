package flow_test

import (
	"fmt"
	"net/netip"
	"strconv"
	"testing"

	"cplan/aws"
	"cplan/azure"
	"cplan/flow"
	"cplan/gcp"
	"cplan/plan"
)

// FuzzNetwork feeds the answers the page sends, as typed, and checks that nothing panics
// and that every plan that builds has a network the cluster can run in at peak, on each cloud.
func FuzzNetwork(f *testing.F) {
	type in struct {
		envs                     string
		flags                    uint16
		pods1, pods2             int64
		fam1, fam2               uint8
		min1, max1, min2, max2   int16
		mp1, mp2                 uint8
		blk1, blk2               string // typed as is; empty uses oct and bits
		oct1, bits1, oct2, bits2 uint8
		other                    string
	}
	for _, c := range []in{
		{envs: "dev,stg,prod", flags: 0x0ff6, pods1: 20, pods2: 100, fam2: 1},
		{envs: "dev", pods1: 100, max1: 32, blk1: "/19"},
		{envs: "dev", flags: 0x2000, pods1: 100, max1: 31, blk1: "/19"}, // cnpg
		{envs: "stg", flags: 0x2001, pods1: 100, max1: 15},              // HA cnpg
		{envs: "dev", pods1: 100, blk1: "fd00::/16"},
		{envs: "dev", pods1: 100, blk1: "fd00::1/16"},
		{envs: "dev", pods1: 100, blk1: "::ffff:10.10.0.0/112"},
		{envs: "dev,prod", flags: 0x0002, pods1: 1, pods2: 1 << 62, fam2: 3, mp1: 32, mp2: 255, blk1: "10.255.224.0/19", blk2: "/12", other: "10.0.0.0/9"},
		{envs: "a1,a2", flags: 0x8003, pods1: 5000, pods2: 5000, fam1: 2, fam2: 2, min1: 3, max1: 300, mp1: 110, mp2: 32, blk1: "/12", blk2: "/12", other: "0.0.0.0/0"},
		{envs: "dev,prod", flags: 0x1002, pods1: 50, pods2: 500, oct1: 240, bits1: 12, oct2: 20, bits2: 16},
	} {
		f.Add(c.envs, c.flags, c.pods1, c.pods2, c.fam1, c.fam2, c.min1, c.max1, c.min2, c.max2, c.mp1, c.mp2, c.blk1, c.blk2, c.oct1, c.bits1, c.oct2, c.bits2, c.other)
	}

	families := map[string][]string{
		"gcp":   {"e2-standard", "n2d-standard", "t2d-standard", "n4-standard", "", "m3-ultramem"},
		"aws":   {"t3a", "m6a", "m7a", "m7i", "", "e2-standard"},
		"azure": {"Dasv5", "Dasv6", "Fasv6", "Dsv6", "", "e2-standard"},
	}
	num := func(n int) string { // zero is an empty field
		if n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	f.Fuzz(func(t *testing.T, envs string, flags uint16, pods1, pods2 int64, fam1, fam2 uint8, min1, max1, min2, max2 int16, mp1, mp2 uint8,
		blk1, blk2 string, oct1, bits1, oct2, bits2 uint8, other string) {
		for cloud, families := range families {
			s := flow.New(flow.ByKey(cloud))
			s.Envs, s.Other = envs, other
			names := s.EnvNames()
			if len(names) > 4 {
				t.Skip()
			}
			s.Sync()
			s.HA, s.Prod, s.Spot, s.HTTPS = nil, nil, nil, nil
			for i, n := range names {
				if flags&(1<<i) != 0 {
					s.HA = append(s.HA, n)
				}
				if flags&(1<<(4+i)) != 0 {
					s.Prod = append(s.Prod, n)
				}
				if flags&(1<<(8+i)) != 0 {
					s.Spot = append(s.Spot, n)
				}
				pods, fam, lo, hi, mp := pods1, fam1, min1, max1, mp1
				blk, oct, bits := blk1, oct1, bits1
				if i%2 == 1 {
					pods, fam, lo, hi, mp = pods2, fam2, min2, max2, mp2
					blk, oct, bits = blk2, oct2, bits2
				}
				*s.Pods[n], s.Machines[n] = strconv.FormatInt(pods, 10), families[int(fam)%len(families)]
				s.NodeMin[n], s.NodeMax[n], s.MaxPods[n] = num(int(lo)), num(int(hi)), num(int(mp))
				if cloud == "aws" {
					s.MaxPods[n] = "" // not a choice there
				}
				switch {
				case blk != "":
				case bits >= 128:
					blk = fmt.Sprintf("/%d", bits%33)
				case bits > 0:
					blk = fmt.Sprintf("10.%d.0.0/%d", oct, bits%33)
				}
				*s.Blocks[n] = blk
			}
			s.Base.Database = []plan.Database{plan.DatabaseNone, plan.DatabaseManaged, plan.DatabaseCNPG, plan.DatabaseMOCO, plan.DatabaseManagedMySQL}[(flags>>12)%5]
			s.Base.SharedVPC = flags&0x8000 != 0

			// Everything the page calls on each keystroke must not panic.
			s.Errors()
			s.Suggested()
			s.AddressPlan()
			s.BlockReasons()
			if _, err := s.Build(); err != nil {
				continue
			}

			a, err := s.Answers()
			if err != nil {
				t.Fatalf("Build passed, Answers failed: %v", err)
			}
			if cloud == "aws" {
				p, err := aws.New(a)
				if err != nil {
					t.Fatalf("Build passed, aws.New failed: %v", err)
				}
				checkAWSNetwork(t, p)
				continue
			}
			if cloud == "azure" {
				p, err := azure.New(a)
				if err != nil {
					t.Fatalf("Build passed, azure.New failed: %v", err)
				}
				checkAzureNetwork(t, p)
				continue
			}
			p, err := gcp.New(a)
			if err != nil {
				t.Fatalf("Build passed, gcp.New failed: %v", err)
			}
			checkNetwork(t, p)
		}
	})
}

var private10 = netip.MustParsePrefix("10.0.0.0/8")

func checkNetwork(t *testing.T, p gcp.Plan) {
	t.Helper()
	used := []netip.Prefix{plan.Hub}
	for _, r := range p.Reserved {
		used = append(used, r)
	}

	for _, e := range p.Envs {
		c := e.CIDR
		for _, b := range []netip.Prefix{c.Env, c.NextRegion} {
			if !b.Addr().Is4() || !private10.Contains(b.Addr()) ||
				b.Masked() != b || b.Bits() < gcp.LargestBlock || b.Bits() > gcp.SmallestBlock {
				t.Fatalf("%s: block %s not an aligned /%d-/%d in 10.0.0.0/8", e.Name, b, gcp.LargestBlock, gcp.SmallestBlock)
			}
			last := plan.NextRegion(b).Addr().Prev()
			if !private10.Contains(last) {
				t.Fatalf("%s: block %s runs past 10.0.0.0/8", e.Name, b)
			}
			for _, u := range used {
				if b.Overlaps(u) {
					t.Fatalf("%s: block %s overlaps %s", e.Name, b, u)
				}
			}
			used = append(used, b)
		}

		parts := []netip.Prefix{c.Nodes, c.Services, c.ProxyOnly, c.PSA, c.Pods}
		for i, s := range parts {
			if !c.Env.Contains(s.Addr()) || s.Bits() < c.Env.Bits() {
				t.Fatalf("%s: slice %s outside %s", e.Name, s, c.Env)
			}
			for _, o := range parts[i+1:] {
				if s.Overlaps(o) {
					t.Fatalf("%s: slices %s and %s overlap", e.Name, s, o)
				}
			}
		}
		if c.ProxyOnly.Bits() > 26 || c.PSA.Bits() > 24 {
			t.Fatalf("%s: proxy-only %s or private services %s below GCP's minimum", e.Name, c.ProxyOnly, c.PSA)
		}

		switch {
		case e.NodeMin < 1 || e.NodeMin > e.NodeMax:
			t.Fatalf("%s: nodes %d-%d", e.Name, e.NodeMin, e.NodeMax)
		case e.HA && (e.NodeMin%3 != 0 || e.NodeMax%3 != 0):
			t.Fatalf("%s: HA nodes %d-%d not in threes", e.Name, e.NodeMin, e.NodeMax)
		case e.NodeMax*e.PodsPerNode < e.PeakPods:
			t.Fatalf("%s: %d nodes × %d pods < peak %d", e.Name, e.NodeMax, e.PodsPerNode, e.PeakPods)
		case e.HA && e.NodeMax > 3000 || !e.HA && e.NodeMax > 1000:
			t.Fatalf("%s: %d nodes, a GKE node pool takes 1000 per zone", e.Name, e.NodeMax)
		case e.MaxPodsPerNode < 32 || e.MaxPodsPerNode > 256:
			t.Fatalf("%s: max pods per node %d", e.Name, e.MaxPodsPerNode)
		}

		// Every VM at peak: app max, database nodes, and one upgrade surge node per pool per zone.
		zones, pools, db := 1, 1, 0
		if e.HA {
			zones = 3
		}
		if p.InCluster() {
			pools, db = 2, e.DB.Instances
		}
		vms := e.NodeMax + db + zones*pools
		if e.Spot {
			vms += 2 * zones // the system pool and its upgrade node
		}
		if podNodes := (1 << (32 - c.Pods.Bits())) / gcp.NodePodIPs(e.MaxPodsPerNode); vms > podNodes {
			t.Fatalf("%s: %d VMs at peak, pod range %s holds %d", e.Name, vms, c.Pods, podNodes)
		}
		if ips := 1<<(32-c.Nodes.Bits()) - 4; vms > ips {
			t.Fatalf("%s: %d VMs at peak, nodes subnet %s has %d IPs", e.Name, vms, c.Nodes, ips)
		}
		if e.NATIPs*15 < vms {
			t.Fatalf("%s: %d NAT IPs for %d VMs at peak (15 per IP)", e.Name, e.NATIPs, vms)
		}
	}
}

func checkAWSNetwork(t *testing.T, p aws.Plan) {
	t.Helper()
	used := append([]netip.Prefix{plan.Hub}, p.Reserved...)
	for _, e := range p.Envs {
		c := e.CIDR
		for _, b := range []netip.Prefix{c.Env, c.NextRegion} {
			if !private10.Contains(b.Addr()) || b.Masked() != b || b.Bits() < aws.LargestBlock || b.Bits() > aws.SmallestBlock {
				t.Fatalf("%s: block %s not an aligned /%d-/%d in 10.0.0.0/8", e.Name, b, aws.LargestBlock, aws.SmallestBlock)
			}
			for _, u := range used {
				if b.Overlaps(u) {
					t.Fatalf("%s: block %s overlaps %s", e.Name, b, u)
				}
			}
			used = append(used, b)
		}

		switch {
		case e.NodeMin < 1 || e.NodeMin > e.NodeMax:
			t.Fatalf("%s: nodes %d-%d", e.Name, e.NodeMin, e.NodeMax)
		case e.NodeMin%e.Zones() != 0 || e.NodeMax%e.Zones() != 0:
			t.Fatalf("%s: nodes %d-%d don't split over %d zones", e.Name, e.NodeMin, e.NodeMax, e.Zones())
		case e.NodeMax*e.PodsPerNode < e.PeakPods:
			t.Fatalf("%s: %d nodes × %d pods < peak %d", e.Name, e.NodeMax, e.PodsPerNode, e.PeakPods)
		}

		// Every VM in one zone at peak: its share of the app nodes, its database node, and the
		// 2 nodes an upgrade adds to each node group.
		vms := e.NodeMax/e.Zones() + 2
		if p.InCluster() {
			vms += 1 + 2
		}
		if e.Spot {
			vms += 1 + 2 // the system node
		}
		if ips := 1<<(32-c.Private[0].Bits()) - 5; vms*aws.NodeIPs > ips {
			t.Fatalf("%s: %d nodes in a zone at peak, subnet %s has %d IPs", e.Name, vms, c.Private[0], ips)
		}
	}
}

func checkAzureNetwork(t *testing.T, p azure.Plan) {
	t.Helper()
	used := append([]netip.Prefix{plan.Hub, azure.PodsRange, azure.ServicesRange}, p.Reserved...)
	for _, e := range p.Envs {
		c := e.CIDR
		for _, b := range []netip.Prefix{c.Env, c.NextRegion} {
			if !private10.Contains(b.Addr()) || b.Masked() != b || b.Bits() < azure.LargestBlock || b.Bits() > azure.SmallestBlock {
				t.Fatalf("%s: block %s not an aligned /%d-/%d in 10.0.0.0/8", e.Name, b, azure.LargestBlock, azure.SmallestBlock)
			}
			for _, u := range used {
				if b.Overlaps(u) {
					t.Fatalf("%s: block %s overlaps %s", e.Name, b, u)
				}
			}
			used = append(used, b)
		}

		switch {
		case e.NodeMin < 1 || e.NodeMin > e.NodeMax:
			t.Fatalf("%s: nodes %d-%d", e.Name, e.NodeMin, e.NodeMax)
		case e.NodeMin%e.Zones() != 0 || e.NodeMax%e.Zones() != 0:
			t.Fatalf("%s: nodes %d-%d don't split over %d zones", e.Name, e.NodeMin, e.NodeMax, e.Zones())
		case e.NodeMax*e.PodsPerNode < e.PeakPods:
			t.Fatalf("%s: %d nodes × %d pods < peak %d", e.Name, e.NodeMax, e.PodsPerNode, e.PeakPods)
		case e.MaxPodsPerNode < 30 || e.MaxPodsPerNode > 250:
			t.Fatalf("%s: max pods per node %d", e.Name, e.MaxPodsPerNode)
		}

		// Every VM at peak: the system pool, app max, database nodes, and one upgrade node per pool.
		// Each takes an IP from the subnet and a /24 of pod IPs.
		vms := e.Zones() + 1 + e.NodeMax + e.Zones()
		if p.InCluster() {
			vms += e.DB.Instances + e.Zones()
		}
		if ips := 1<<(32-c.Nodes.Bits()) - 5; vms > ips {
			t.Fatalf("%s: %d VMs at peak, nodes subnet %s has %d IPs", e.Name, vms, c.Nodes, ips)
		}
		if n := 1 << (24 - azure.PodsRange.Bits()); vms > n {
			t.Fatalf("%s: %d VMs at peak, pod range %s holds %d", e.Name, vms, azure.PodsRange, n)
		}
	}
}
