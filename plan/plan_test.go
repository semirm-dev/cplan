package plan_test

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"cplan/plan"
)

// machines hold what app pods can request, like GKE's 2-16 vCPU standard types.
var machines = []plan.Machine{
	{Name: "s2", CPU: 1.6, Mem: 5.6},
	{Name: "s4", CPU: 3.6, Mem: 12.8},
	{Name: "s8", CPU: 7.6, Mem: 27.8},
	{Name: "s16", CPU: 15.6, Mem: 57.9},
}

func TestAllocate(t *testing.T) {
	tests := []struct {
		name     string
		reserved []string
		want     string
	}{
		{"defaults", nil, "10.10.0.0/16 10.20.0.0/16 10.30.0.0/16"},
		{"skips reserved", []string{"10.20.0.0/14"}, "10.10.0.0/16 10.30.0.0/16 10.40.0.0/16"},
		{"keeps 2nd-region slot clear", []string{"10.11.5.0/24"}, "10.20.0.0/16 10.30.0.0/16 10.40.0.0/16"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reserved []netip.Prefix
			for _, r := range tt.reserved {
				reserved = append(reserved, netip.MustParsePrefix(r))
			}

			blocks, err := plan.Allocate([]int{16, 16, 16}, reserved)
			if err != nil {
				t.Fatal(err)
			}

			var got []string
			for _, b := range blocks {
				got = append(got, b.String())
			}
			if strings.Join(got, " ") != tt.want {
				t.Errorf("got %v, want %s", got, tt.want)
			}
		})
	}
}

func TestAllocateOffTens(t *testing.T) {
	// A /12 pair starts on a multiple of 32: 10.160 is the only round ten, and it's reserved.
	blocks, err := plan.Allocate([]int{12}, []netip.Prefix{netip.MustParsePrefix("10.128.0.0/9")})
	if err != nil || blocks[0].String() != "10.32.0.0/12" {
		t.Errorf("blocks = %v, %v; want 10.32.0.0/12", blocks, err)
	}
}

func TestAllocateNoSpace(t *testing.T) {
	// 10.0.0.0/9 leaves 10.128-10.255: 64 slots of a /16 and its 2nd-region twin.
	_, err := plan.Allocate(slices.Repeat([]int{16}, 65), []netip.Prefix{netip.MustParsePrefix("10.0.0.0/9")})
	if !errors.Is(err, plan.ErrNoSpace) {
		t.Errorf("err = %v, want ErrNoSpace", err)
	}
}

func TestSubnetMatchesTerraform(t *testing.T) {
	b := netip.MustParsePrefix("10.30.0.0/16")
	// Values from terraform console: cidrsubnet("10.30.0.0/16", ...).
	got := []netip.Prefix{plan.Subnet(b, 6, 0), plan.Subnet(b, 4, 2), plan.Subnet(b, 7, 4), plan.Subnet(b, 4, 1), plan.Subnet(b, 1, 1)}
	want := []string{"10.30.0.0/22", "10.30.32.0/20", "10.30.8.0/23", "10.30.16.0/20", "10.30.128.0/17"}

	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("subnet %d = %s, want %s", i, got[i], want[i])
		}
		for _, o := range got[i+1:] {
			if got[i].Overlaps(o) {
				t.Errorf("subnet %s overlaps %s", got[i], o)
			}
		}
	}
	for in, want := range map[string]string{"10.30.0.0/16": "10.31.0.0/16", "10.30.32.0/19": "10.30.64.0/19", "10.16.0.0/12": "10.32.0.0/12"} {
		if n := plan.NextRegion(netip.MustParsePrefix(in)); n.String() != want {
			t.Errorf("next region of %s = %s, want %s", in, n, want)
		}
	}
}

func TestNodePoolLimit(t *testing.T) {
	calc := plan.NodePool{MachineType: "s4", Min: 2, Max: 4, PodsPerNode: 7}
	tests := []struct {
		name     string
		min, max int
		ha       bool
		want     string // "min-max", or empty for an error
	}{
		{"empty keeps calculated", 0, 0, false, "2-4"},
		{"both set", 1, 8, false, "1-8"},
		{"max below calculated min pulls min down", 0, 3, false, "2-3"},
		{"max too low for peak", 0, 2, false, ""},
		{"min above max", 6, 5, false, ""},
		{"HA needs threes", 3, 4, true, ""},
		{"HA in threes", 3, 6, true, "3-6"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := calc.Limit(tt.min, tt.max, tt.ha, 20)
			if tt.want == "" {
				if err == nil {
					t.Errorf("expected an error, got %+v", got)
				}
				return
			}
			if err != nil || fmt.Sprintf("%d-%d", got.Min, got.Max) != tt.want {
				t.Errorf("got %d-%d, %v; want %s", got.Min, got.Max, err, tt.want)
			}
		})
	}
}

func TestSizeNodes(t *testing.T) {
	tests := []struct {
		name     string
		pods     int
		size     plan.PodSize
		ha       bool
		want     plan.NodePool
		wantFail bool
	}{
		// s2 fits 3 medium pods (CPU-bound), needing 9 nodes; s4 fits 7: ceil(20/7*1.25) = 4 nodes.
		{"small env", 20, plan.PodMedium, false, plan.NodePool{MachineType: "s4", Min: 2, Max: 4, PodsPerNode: 7}, false},
		// s2-s8 need >6 nodes; s16 fits 31: ceil(100/31*1.25) = 5, rounded to 6 for 3 zones.
		{"steps up machine, multiples of 3", 100, plan.PodMedium, true, plan.NodePool{MachineType: "s16", Min: 3, Max: 6, PodsPerNode: 31}, false},
		{"HA floor is 3 nodes", 1, plan.PodSmall, true, plan.NodePool{MachineType: "s2", Min: 3, Max: 3, PodsPerNode: 6}, false},
		{"too big for the pod range", 10000, plan.PodLarge, true, plan.NodePool{}, true},
		{"zero pods", 0, plan.PodMedium, false, plan.NodePool{}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := plan.SizeNodes(tt.pods, tt.size, tt.ha, machines, 64, 256)
			if tt.wantFail {
				if err == nil {
					t.Errorf("expected an error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func answers() plan.Answers {
	return plan.Answers{
		Prefix:   "acme",
		Region:   "anywhere",
		Envs:     []plan.EnvAnswer{{Name: "dev", PeakPods: 20}, {Name: "prod", HA: true, HTTPS: true, PeakPods: 100}},
		Database: plan.DatabaseManaged,
		PodSize:  plan.PodMedium,
		Domain:   "example.com",
	}
}

func TestValidate(t *testing.T) {
	if err := answers().Validate(); err != nil {
		t.Fatalf("valid answers rejected: %v", err)
	}

	for _, d := range []string{"a.io", "my-team.example.co.uk", strings.Repeat("a", 63) + ".com"} {
		if err := plan.CheckDomain(d); err != nil {
			t.Errorf("%s rejected: %v", d, err)
		}
	}

	for _, r := range []string{"semirm-dev/cplan", "acme/my.app", "a/b_c-1"} {
		if err := plan.CheckRepo(r); err != nil {
			t.Errorf("%s rejected: %v", r, err)
		}
	}

	tests := map[string]func(*plan.Answers){
		"repo wildcard":    func(a *plan.Answers) { a.GitHubRepo = "acme/*" },
		"repo no owner":    func(a *plan.Answers) { a.GitHubRepo = "app" },
		"repo with quote":  func(a *plan.Answers) { a.GitHubRepo = `acme/a"pp` },
		"repo dot":         func(a *plan.Answers) { a.GitHubRepo = "acme/.." },
		"repo with branch": func(a *plan.Answers) { a.GitHubRepo = "acme/app:ref:refs/heads/main" },
		"short prefix":     func(a *plan.Answers) { a.Prefix = "ab" },
		"trailing hyphen":  func(a *plan.Answers) { a.Prefix = "acme-" },
		"no envs":          func(a *plan.Answers) { a.Envs = nil },
		"uppercase env":    func(a *plan.Answers) { a.Envs[0].Name = "Dev" },
		"duplicate env":    func(a *plan.Answers) { a.Envs[1].Name = "dev" },
		"https no domain":  func(a *plan.Answers) { a.Domain = "" },
		"hyphen first":     func(a *plan.Answers) { a.Domain = "-a.example.com" },
		"hyphen last":      func(a *plan.Answers) { a.Domain = "a-.example.com" },
		"long label":       func(a *plan.Answers) { a.Domain = strings.Repeat("a", 64) + ".com" },
		"unknown database": func(a *plan.Answers) { a.Database = "mysql" },
		"unknown pod size": func(a *plan.Answers) { a.PodSize = "huge" },
		"kubectl anywhere": func(a *plan.Answers) { a.KubectlCIDRs = []string{"0.0.0.0/0"} },
		"kubectl private":  func(a *plan.Answers) { a.KubectlCIDRs = []string{"10.0.0.0/8"} },
		"kubectl bare IP":  func(a *plan.Answers) { a.KubectlCIDRs = []string{"203.0.113.7"} },
		"kubectl IPv6":     func(a *plan.Answers) { a.KubectlCIDRs = []string{"2001:db8::/32"} },
		"kubectl unmasked": func(a *plan.Answers) { a.KubectlCIDRs = []string{"203.0.113.7/24"} },
		"budget no email":  func(a *plan.Answers) { a.Envs[0].Budget = 100 },
		"six emails": func(a *plan.Answers) {
			a.Envs[0].Budget, a.Envs[0].AlertEmails = 100, strings.Split("a@x.io,b@x.io,c@x.io,d@x.io,e@x.io,f@x.io", ",")
		},
		"email with quote": func(a *plan.Answers) { a.Envs[0].Budget, a.Envs[0].AlertEmails = 100, []string{`a"b@example.com`} },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			a := answers()
			mutate(&a)
			if err := a.Validate(); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestAssign(t *testing.T) {
	envs := func(blocks ...string) []plan.EnvAnswer {
		var out []plan.EnvAnswer
		for i, name := range []string{"dev", "stg", "prod"} {
			e := plan.EnvAnswer{Name: name}
			if blocks[i] != "" {
				e.Block = netip.MustParsePrefix(blocks[i])
			}
			out = append(out, e)
		}
		return out
	}
	reserved := []netip.Prefix{netip.MustParsePrefix("10.40.0.0/16")}

	tests := []struct {
		name    string
		envs    []plan.EnvAnswer
		want    string
		wantErr string
	}{
		{"all suggested", envs("", "", ""), "10.10.0.0/16 10.20.0.0/16 10.30.0.0/16", ""},
		{"prod pinned", envs("", "", "10.50.0.0/16"), "10.10.0.0/16 10.20.0.0/16 10.50.0.0/16", ""},
		{"suggestions avoid a pinned block", envs("10.20.0.0/16", "", ""), "10.20.0.0/16 10.10.0.0/16 10.30.0.0/16", ""},
		{"any size", envs("10.50.0.0/19", "10.50.64.0/18", ""), "10.50.0.0/19 10.50.64.0/18 10.10.0.0/16", ""},
		{"outside 10/8", envs("192.168.0.0/16", "", ""), "", "dev: block 192.168.0.0/16 must be inside 10.0.0.0/8"},
		{"no room for a 2nd region", envs("10.255.0.0/16", "", ""), "", "dev: block 10.255.0.0/16 leaves no room for a 2nd region"},
		{"hub", envs("10.0.0.0/16", "", ""), "", "dev: block 10.0.0.0/16 overlaps 10.0.0.0/16"},
		{"reserved", envs("", "10.40.0.0/16", ""), "", "stg: block 10.40.0.0/16 overlaps 10.40.0.0/16"},
		{"another env's 2nd region", envs("10.50.0.0/16", "10.51.0.0/16", ""), "", "stg: block 10.51.0.0/16 overlaps 10.51.0.0/16"},
		{"bigger block's 2nd region", envs("10.48.0.0/14", "10.53.0.0/16", ""), "", "stg: block 10.53.0.0/16 overlaps 10.52.0.0/14"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := plan.Assign(tt.envs, reserved)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var s []string
			for _, b := range got {
				s = append(s, b.String())
			}
			if strings.Join(s, " ") != tt.want {
				t.Errorf("got %v, want %s", s, tt.want)
			}
		})
	}
}

func TestIPs(t *testing.T) {
	for in, want := range map[string]string{"10.0.0.0/26": "64", "10.0.0.0/22": "1,024", "10.0.0.0/16": "65,536", "10.0.0.0/12": "1,048,576"} {
		if got := plan.IPs(netip.MustParsePrefix(in)); got != want {
			t.Errorf("IPs(%s) = %s, want %s", in, got, want)
		}
	}
}
