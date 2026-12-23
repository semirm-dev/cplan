package flow_test

import (
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"cplan/flow"
	"cplan/plan"
)

// The map must show what the plan has: the same nodes, only pieces that exist, and only
// ranges inside the env's block (or the clusters' own pod range).
func TestTopology(t *testing.T) {
	cidr := regexp.MustCompile(`\d+\.\d+\.\d+\.\d+/\d+`)
	overlay := netip.MustParsePrefix("100.64.0.0/10")
	for _, p := range flow.Providers {
		for _, db := range []plan.Database{plan.DatabaseNone, plan.DatabaseManaged, plan.DatabaseCNPG, plan.DatabaseMOCO} {
			s := flow.New(p)
			s.Base.Database, s.Base.Domain, s.HTTPS = db, "example.com", []string{"prod"}
			res, err := s.Build()
			if err != nil {
				t.Fatal(err)
			}

			for _, n := range s.EnvNames() {
				m, ha := res.Maps[n], n != "dev"
				pool, err := s.Size(n)
				if err != nil {
					t.Fatal(err)
				}

				zones := len(m.Zones)
				if (zones == 3) != ha || m.Pools[0].Min*zones != pool.Min || m.Pools[0].Max*zones != pool.Max {
					t.Errorf("%s %s: %d zones with %+v, the plan has %+v", p.Key, n, zones, m.Pools[0], pool)
				}
				if (m.LB != nil) != (n == "prod") || (m.DB != nil) != (db == plan.DatabaseManaged) {
					t.Errorf("%s %s %s: load balancer %v, database %v", p.Key, n, db, m.LB, m.DB)
				}
				// Only AWS splits the network into public and private subnets.
				if aws := p.Key == "aws"; (m.Gateway != nil) != aws || (m.Public != nil) != aws {
					t.Errorf("%s %s: internet gateway %v, public subnets %v", p.Key, n, m.Gateway, m.Public)
				}
				last := m.Pools[len(m.Pools)-1].Name
				if inCluster := db == plan.DatabaseCNPG || db == plan.DatabaseMOCO; inCluster != (last == "postgres" || last == "mysql") {
					t.Errorf("%s %s %s: last pool is %s", p.Key, n, db, last)
				}

				pieces := []flow.Piece{m.Network, m.NAT, m.Nodes, m.ControlPlane}
				for _, o := range []*flow.Piece{m.LB, m.DB, m.Gateway, m.Public} {
					if o != nil {
						pieces = append(pieces, *o)
					}
				}
				all := strings.Join(m.Zones, " ")
				for _, o := range pieces {
					if o.Title == "" || o.About == "" {
						t.Errorf("%s %s: piece without a text: %+v", p.Key, n, o)
					}
					all += " " + o.Title + " " + o.Sub + " " + o.About
				}
				block := netip.MustParsePrefix(s.Suggested()[n])
				for _, r := range cidr.FindAllString(all, -1) {
					if a := netip.MustParsePrefix(r).Addr(); !block.Contains(a) && !overlay.Contains(a) {
						t.Errorf("%s %s: the map shows %s, outside %s", p.Key, n, r, block)
					}
				}
			}
		}
	}
}

func TestTopologySharedVPC(t *testing.T) {
	for _, key := range []string{"gcp", "aws"} {
		s := flow.New(flow.ByKey(key))
		s.Base.SharedVPC = true
		res, err := s.Build()
		if err != nil {
			t.Fatal(err)
		}
		if m := res.Maps["prod"]; m.Network.Sub != "owned by acme-net" || !strings.HasSuffix(m.Owner, " acme-prod") {
			t.Errorf("%s: network %+v in %s", key, m.Network, m.Owner)
		}
	}
}
