package flow_test

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"cplan/flow"
	"cplan/plan"
)

func TestStateDefaults(t *testing.T) {
	a, err := flow.New(flow.ByKey("gcp")).Answers()
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range a.Envs {
		got += fmt.Sprintf("%s ha=%v prod=%v spot=%v pods=%d; ", e.Name, e.HA, e.Prod, e.Spot, e.PeakPods)
	}
	want := "dev ha=false prod=false spot=true pods=20; stg ha=true prod=false spot=false pods=50; prod ha=true prod=true spot=false pods=100; "
	if got != want {
		t.Errorf("envs = %s\nwant   %s", got, want)
	}
	if fam := a.Envs[0].Machines + " " + a.Envs[1].Machines + " " + a.Envs[2].Machines; fam != "e2-standard n2d-standard n2d-standard" || a.Prefix != "acme" {
		t.Errorf("machines %q, prefix %q", fam, a.Prefix)
	}
}

func TestStateEnvEdit(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	*s.Pods["dev"] = "30"
	s.HA = append(s.HA, "dev") // a choice the user made
	s.Envs = "dev,prod,qa"

	a, err := s.Answers()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Envs) != 3 || a.Envs[2].Name != "qa" || a.Envs[2].PeakPods != 50 || !a.Envs[2].HA {
		t.Errorf("qa should get defaults: %+v", a.Envs)
	}
	if !a.Envs[0].HA || a.Envs[0].PeakPods != 30 {
		t.Errorf("dev lost the user's choices: %+v", a.Envs[0])
	}
	if slices.Contains(s.HA, "stg") || s.Pods["stg"] != nil {
		t.Errorf("stg should be gone: ha %v", s.HA)
	}
}

func TestDomainOnlyWithHTTPS(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	s.HTTPS = nil
	if err := s.CheckDomain(""); err != nil {
		t.Errorf("no HTTPS, empty domain: %v", err)
	}
	s.HTTPS = []string{"prod"}
	if err := s.CheckDomain(""); err == nil {
		t.Error("HTTPS needs a domain")
	}
}

func TestCIRepo(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	s.Base.GitHubRepo = "acme/app"
	if a, err := s.Answers(); err != nil || a.GitHubRepo != "" {
		t.Errorf("CI off should drop the repo: %q, %v", a.GitHubRepo, err)
	}
	s.CI, s.Base.GitHubRepo = true, ""
	if _, err := s.Answers(); err == nil || s.Errors()["githubRepo"] == "" {
		t.Error("CI on needs a repo")
	}
	s.Base.GitHubRepo = "acme/app"
	if a, err := s.Answers(); err != nil || a.GitHubRepo != "acme/app" {
		t.Errorf("CI on: %q, %v", a.GitHubRepo, err)
	}
}

func TestNodeLimits(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	s.NodeMax["dev"] = "10"
	if pool, err := s.Size("dev"); err != nil || pool.Max != 10 {
		t.Errorf("dev pool = %+v, %v; want max 10", pool, err)
	}
	if got := s.BlockReasons()["dev"]; !strings.HasPrefix(got, "needs 10 nodes at peak") {
		t.Errorf("block should size from the override: %q", got)
	}

	s.NodeMin["dev"] = "x"
	if s.Errors()["pods.dev"] == "" {
		t.Error("a node min that isn't a number should be an error")
	}

	s.NodeMax["prod"] = "9"
	s.Envs = "dev,stg"
	s.Sync()
	if _, ok := s.NodeMax["prod"]; ok {
		t.Error("removed env should drop its node limits")
	}
}

func TestMaxPods(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	s.MaxPods["dev"] = "110"
	// dev needs 32 nodes of room; at 110 pods a node takes a /24, so a /19 fits 16 and it grows to a /18.
	if got := s.Suggested()["dev"]; !strings.HasSuffix(got, "/18") {
		t.Errorf("dev at 110 pods per node = %s, want a /18", got)
	}
	if got := s.BlockReasons()["dev"]; !strings.HasSuffix(got, "/18 fits 32") {
		t.Errorf("reason = %q", got)
	}

	s.MaxPods["dev"] = "500"
	if s.Errors()["pods.dev"] == "" {
		t.Error("500 pods per node is over GKE's limit and should be an error")
	}
}

// Azure suggests one size whatever the load, so the reason can't be 8 times the peak.
func TestAzureBlockReason(t *testing.T) {
	s := flow.New(flow.ByKey("azure"))
	if got := s.BlockReasons()["dev"]; !strings.HasSuffix(got, " · default size, leaves room for more subnets · /21 fits 1000") {
		t.Errorf("reason = %q", got)
	}
	*s.Blocks["dev"] = "10.60.0.0/22"
	if got := s.BlockReasons()["dev"]; !strings.Contains(got, " · your /22 fits 503") {
		t.Errorf("pinned reason = %q", got)
	}
}

func TestStateBlocks(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	if got := s.Suggested(); got["dev"] != "10.10.0.0/19" || got["prod"] != "10.30.0.0/18" {
		t.Errorf("suggested = %v", got)
	}
	if got := s.BlockReasons()["dev"]; !strings.HasSuffix(got, " · smaller than stg's /18, so its slices sit at other offsets") {
		t.Errorf("shape hint = %q", got)
	}

	*s.Pods["dev"] = "100"
	if got := s.BlockReasons()["dev"]; got != "needs 5 nodes at peak, +1 system, +2 during upgrades · sized for 40 nodes (8× peak) · /18 fits 64" {
		t.Errorf("reason = %q", got)
	}
	*s.Blocks["dev"] = "10.60.0.0/16"
	if got := s.BlockReasons()["dev"]; got != "needs 5 nodes at peak, +1 system, +2 during upgrades · your /16 fits 256" {
		t.Errorf("pinned reason = %q", got)
	}
	*s.Pods["dev"], *s.Blocks["dev"] = "20", ""

	s.Base.Database = plan.DatabaseCNPG // database nodes take pod IPs too
	if got := s.BlockReasons()["dev"]; got != "needs 4 app + 1 database nodes at peak, +1 system, +3 during upgrades · sized for 40 nodes (8× peak) · /18 fits 64 · smaller than stg's /17, so its slices sit at other offsets" {
		t.Errorf("reason with CNPG = %q", got)
	}
	s.Base.Database = plan.DatabaseNone

	*s.Pods["prod"] = "3000" // the suggestion grows with the load
	if got := s.Suggested(); got["prod"] != "10.40.0.0/14" {
		t.Errorf("suggested for 3000 pods = %v", got)
	}

	*s.Blocks["prod"] = "10.50.0.0/16"
	s.Other = "10.10.0.0/16"
	if got := s.Suggested(); got["dev"] != "10.20.0.0/19" || got["prod"] != "10.50.0.0/16" {
		t.Errorf("suggested after pinning prod and reserving 10.10 = %v", got)
	}
	a, err := s.Answers()
	if err != nil {
		t.Fatal(err)
	}
	if a.Envs[2].Block.String() != "10.50.0.0/16" || a.Envs[0].Block.IsValid() {
		t.Errorf("blocks = %v, %v", a.Envs[0].Block, a.Envs[2].Block)
	}

	*s.Blocks["dev"] = "/17"
	if got := s.Suggested(); !strings.HasSuffix(got["dev"], "/17") {
		t.Errorf("dev sized /17 got %v", got["dev"])
	}
	*s.Blocks["dev"] = "/x"
	if _, err := s.Answers(); err == nil {
		t.Error("/x should be rejected")
	}

	*s.Blocks["dev"] = "10.50.0.0/16"
	if err := s.CheckBlocks(); err == nil {
		t.Error("two envs on one block should be rejected")
	}
	*s.Blocks["dev"] = "10.60.0.0/20"
	if err := s.CheckBlocks(); err == nil || err.Error() != "dev: block 10.60.0.0/20 must be a /12 to /19" {
		t.Errorf("a /20 should be rejected, got %v", err)
	}
	*s.Blocks["dev"] = "10.60.16.0/19"
	if err := s.CheckBlocks(); err == nil || err.Error() != "dev: 10.60.16.0/19 must start on a multiple of its size: use 10.60.0.0/19 or 10.60.32.0/19" {
		t.Errorf("a misaligned block should be rejected, got %v", err)
	}
	*s.Blocks["dev"] = ""
	*s.Blocks["prod"] = "10.50.0.0/19"
	if err := s.CheckBlocks(); err == nil || !strings.Contains(err.Error(), "holds 32 nodes") {
		t.Errorf("a block too small for prod's 3000 pods should be rejected, got %v", err)
	}
}

func TestOtherRanges(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	s.Avoid = nil
	s.Other = " 192.168.1.7/16, none ,10.20.0.0/16 "
	a, err := s.Answers()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Reserved) != 2 || a.Reserved[0].String() != "192.168.0.0/16" || a.Reserved[1].String() != "10.20.0.0/16" {
		t.Errorf("got %v", a.Reserved)
	}

	s.Other = "10.300.0.0/16"
	if _, err := s.Answers(); err == nil {
		t.Error("expected an error for an invalid CIDR")
	}
}

func TestAvoidOnlyOffered(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	// Sent by a page: two offered ranges, one that isn't offered, and garbage.
	s.Avoid = []string{"10.42.0.0/15", "not-a-cidr", "10.1.0.0/16", "10.128.0.0/9"}
	a, err := s.Answers()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(a.Reserved) != "[10.128.0.0/9 10.42.0.0/15]" {
		t.Errorf("reserved = %v, want only the ticked offered ones", a.Reserved)
	}
}

func TestErrors(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	if errs := s.Errors(); len(errs) != 0 {
		t.Errorf("defaults should be valid: %v", errs)
	}

	s.Base.Prefix = "A"
	*s.Pods["prod"] = "lots"
	s.Other = "nope"
	errs := s.Errors()
	for _, field := range []string{"prefix", "pods.prod", "network"} {
		if errs[field] == "" {
			t.Errorf("no error for %s: %v", field, errs)
		}
	}
	if errs["pods.dev"] != "" {
		t.Errorf("dev is fine: %v", errs)
	}
}

func TestProvidersComplete(t *testing.T) {
	for _, p := range flow.Providers {
		if p.Build == nil {
			continue // coming soon
		}
		if p.DefaultRegion == "" || p.CheckRegion == nil || p.SizeNodes == nil || p.ManagedDB == "" || p.SplitHelp == "" || p.SizingHelp == "" || len(p.Families) == 0 || p.SmallestBlock == 0 || p.MaxPods == 0 || len(p.MaxPodsChoice) == 0 {
			t.Errorf("provider %s is enabled but missing fields", p.Key)
		}
		if err := p.CheckRegion(p.DefaultRegion); err != nil {
			t.Errorf("provider %s rejects its own default region: %v", p.Key, err)
		}
		if p.FitsHelp == "" || p.SpotNotice == "" || p.Boundary == "" {
			t.Errorf("provider %s is missing texts the page shows", p.Key)
		}
		for _, r := range p.Avoid {
			if _, err := netip.ParsePrefix(r.CIDR); err != nil {
				t.Errorf("provider %s: bad avoid range %s", p.Key, r.CIDR)
			}
		}
	}
}

func TestWhys(t *testing.T) {
	whys := flow.New(flow.ByKey("gcp")).Whys()
	for _, k := range []string{"prefix", "envs", "region", "database", "https", "domain", "sharedVpc", "prod", "ha", "spot", "podSize", "machines", "pods", "nodeMax", "budget", "email", "maxPods", "avoid", "other", "blocks", "ci", "githubRepo"} {
		if w := whys[k]; w.Title == "" || w.Text == "" || unicode.IsLower(rune(w.Text[0])) {
			t.Errorf("why for %s is missing or doesn't start a sentence: %+v", k, w)
		}
	}
	if !strings.Contains(whys["database"].Text, "Cloud SQL") {
		t.Errorf("database why should name the provider's managed DB: %q", whys["database"].Text)
	}
}

func TestSlices(t *testing.T) {
	res, err := flow.New(flow.ByKey("gcp")).Build()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range res.Slices["dev"] {
		got = append(got, s.Name+" "+s.CIDR+" "+s.IPs)
	}
	want := "nodes 10.10.0.0/25 128|proxy-only 10.10.1.0/26 64|private services 10.10.2.0/23 512|Services 10.10.4.0/23 512|" +
		"pods 10.10.16.0/20 4,096|free the rest 2,880|2nd region 10.10.32.0/19 8,192"
	if strings.Join(got, "|") != want {
		t.Errorf("dev slices =\n%s\nwant\n%s", strings.Join(got, "|"), want)
	}
}

func TestChecks(t *testing.T) {
	s := flow.New(flow.ByKey("gcp"))
	res, err := s.Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, "30s"); len(got) != 0 {
		t.Errorf("checks with defaults = %q", got)
	}

	s.Machines["stg"] = "e2-standard"
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, "30s"); len(got) != 1 || !strings.HasPrefix(got[0], "stg has HA but runs e2-standard machines while prod runs n2d-standard") {
		t.Errorf("checks with stg on e2 = %q", got)
	}
	s.Machines["stg"] = "n2d-standard"

	s.HA = []string{"stg"}
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, "30s"); !slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "prod isn't HA") }) {
		t.Errorf("checks without HA prod = %q", got)
	}

	s.HTTPS, s.Base.Domain = []string{"prod"}, "example.com"
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, "30s"); !slices.Contains(got, "only prod has HTTPS: certificate and Gateway changes get their first try there") {
		t.Errorf("checks with HTTPS on prod only = %q", got)
	}
	s.HTTPS = []string{"stg", "prod"}
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, "30s"); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "only prod has HTTPS") }) {
		t.Errorf("checks with HTTPS on stg too = %q", got)
	}
}

// The common explanations describe GCP; another cloud must replace every one that names it.
func TestWhysOtherClouds(t *testing.T) {
	for _, p := range flow.Providers {
		if p.Key == "gcp" || p.Build == nil {
			continue // the common ones, or coming soon
		}
		for k, w := range flow.New(p).Whys() {
			for _, s := range []string{"GKE", "GCP", "Cloud SQL", "n2d", "cloud project", "host project"} {
				if strings.Contains(w.Text, s) {
					t.Errorf("%s: the why for %s mentions %s", p.Key, k, s)
				}
			}
		}
	}
}

func TestAWS(t *testing.T) {
	s := flow.New(flow.ByKey("aws"))
	if errs := s.Errors(); len(errs) != 0 {
		t.Fatalf("defaults should be valid: %v", errs)
	}
	res, err := s.Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, s.Prov.SpotNotice); len(got) != 0 {
		t.Errorf("defaults should pass the checks: %v", got)
	}

	// The slices of a block add up to the block.
	for n, slices := range res.Slices {
		total := 0
		for _, sl := range slices[:len(slices)-1] { // the last one is the 2nd region
			ips, err := strconv.Atoi(strings.ReplaceAll(sl.IPs, ",", ""))
			if err != nil {
				t.Fatal(err)
			}
			total += ips
		}
		if b := netip.MustParsePrefix(s.Suggested()[n]); total != 1<<(32-b.Bits()) {
			t.Errorf("%s: slices hold %d IPs, the block is a /%d", n, total, b.Bits())
		}
	}

	s.Machines["prod"] = "m7i"
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, s.Prov.SpotNotice); len(got) != 1 || !strings.HasPrefix(got[0], "stg has HA but runs m6a machines while prod runs m7i") {
		t.Errorf("different families = %v", got)
	}

	s.Other = "172.20.5.0/24"
	if s.Errors()["network"] == "" {
		t.Error("a range the clusters use for Services should be an error")
	}
}

func TestAzure(t *testing.T) {
	s := flow.New(flow.ByKey("azure"))
	if errs := s.Errors(); len(errs) != 0 {
		t.Fatalf("defaults should be valid: %v", errs)
	}
	res, err := s.Build()
	if err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, s.Prov.SpotNotice); len(got) != 0 {
		t.Errorf("defaults should pass the checks: %v", got)
	}

	// The slices of a block add up to the block.
	for n, slices := range res.Slices {
		total := 0
		for _, sl := range slices[:len(slices)-1] { // the last one is the 2nd region
			ips, err := strconv.Atoi(strings.ReplaceAll(sl.IPs, ",", ""))
			if err != nil {
				t.Fatal(err)
			}
			total += ips
		}
		if b := netip.MustParsePrefix(s.Suggested()[n]); total != 1<<(32-b.Bits()) {
			t.Errorf("%s: slices hold %d IPs, the block is a /%d", n, total, b.Bits())
		}
	}

	// Another size of the same family is fine, another family isn't.
	*s.Pods["prod"] = "1000"
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, s.Prov.SpotNotice); len(got) != 0 {
		t.Errorf("a bigger machine of the same family = %v", got)
	}
	s.Machines["prod"] = "Dsv6"
	if res, err = s.Build(); err != nil {
		t.Fatal(err)
	}
	if got := flow.Checks(res.Rows, s.Prov.SpotNotice); len(got) != 1 || !strings.HasPrefix(got[0], "stg has HA but runs Standard_Das_v6 machines while prod runs Standard_Ds_v6") {
		t.Errorf("different families = %v", got)
	}

	s.Other = "100.64.0.0/10"
	if s.Errors()["network"] == "" {
		t.Error("a range the clusters use for pods should be an error")
	}
}

// Only clouds whose API server is limited by IP ask for the ranges; what was typed there
// can't block another cloud, whose page doesn't show the field.
func TestKubectl(t *testing.T) {
	for key, asks := range map[string]bool{"gcp": false, "aws": true, "azure": true} {
		s := flow.New(flow.ByKey(key))
		s.Kubectl = "nope"
		if got := s.Errors()["kubectlCidrs"] != ""; got != asks {
			t.Errorf("%s: bad range rejected = %v, want %v", key, got, asks)
		}
		if _, err := s.Build(); (err != nil) != asks {
			t.Errorf("%s: build with a bad range: %v", key, err)
		}
	}
}
