package gcp_test

import (
	"bytes"
	"fmt"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"cplan/gcp"
	"cplan/plan"
	"cplan/tfdep"
)

func answers() plan.Answers {
	return plan.Answers{
		Prefix: "acme",
		Region: "europe-west1",
		Envs: []plan.EnvAnswer{
			{Machines: "e2-standard", Name: "dev", PeakPods: 20, HTTPS: true},
			{Machines: "e2-standard", Name: "stg", HA: true, PeakPods: 50, HTTPS: true},
			{Machines: "e2-standard", Name: "prod", HA: true, Prod: true, PeakPods: 100, HTTPS: true},
		},
		Database: plan.DatabaseManaged,
		PodSize:  plan.PodMedium,
		Domain:   "example.com",
	}
}

// setHTTPS turns public HTTPS on or off for every env.
func setHTTPS(a *plan.Answers, on bool) {
	for i := range a.Envs {
		a.Envs[i].HTTPS = on
	}
}

func TestNew(t *testing.T) {
	p, err := gcp.New(answers())
	if err != nil {
		t.Fatal(err)
	}

	dev, prod := p.Envs[0], p.Envs[2]
	if prod.CIDR.Env.String() != "10.30.0.0/18" || prod.CIDR.Pods.String() != "10.30.32.0/19" || prod.CIDR.PSA.String() != "10.30.4.0/22" {
		t.Errorf("prod ranges = %+v", prod.CIDR)
	}
	if dev.Location != "europe-west1-b" || prod.Location != "europe-west1" {
		t.Errorf("locations = %s, %s", dev.Location, prod.Location)
	}
	if dev.Hostname != "app.dev.example.com" || prod.Hostname != "app.example.com" {
		t.Errorf("hostnames = %s, %s", dev.Hostname, prod.Hostname)
	}
	if prod.MachineType != "e2-standard-16" || prod.NodeMin != 3 || prod.NodeMax != 6 || prod.NATIPs != 2 {
		t.Errorf("prod sizing = %s %d-%d, %d NAT IPs", prod.MachineType, prod.NodeMin, prod.NodeMax, prod.NATIPs)
	}
	if prod.DB.Instances != 3 || dev.DB.Instances != 1 {
		t.Errorf("db instances = %d, %d", dev.DB.Instances, prod.DB.Instances)
	}
}

func TestNewRejectsBadRegion(t *testing.T) {
	a := answers()
	a.Region = "europe"
	if _, err := gcp.New(a); err == nil {
		t.Error("expected an error")
	}
}

func TestRenderComponents(t *testing.T) {
	tests := []struct {
		name     string
		db       plan.Database
		ingress  bool
		want     []string // substrings expected in the module
		absent   []string
		k8sFiles []string // expected under k8s/prod/
	}{
		{"cloud sql + https", plan.DatabaseManaged, true,
			[]string{"google_sql_database_instance", "certificate_manager", "servicenetworking", "deletion_protection_enabled", "query_insights_enabled", "database_encryption"},
			[]string{"pg_backups", `"postgres"`, "allow_iap_ssh"},
			[]string{"gateway.yaml", "app.yaml"}},
		{"cnpg, no https", plan.DatabaseCNPG, false,
			[]string{`google_container_node_pool" "postgres"`, "google_storage_bucket", "workloadIdentityUser", "soft_delete_policy", "database_encryption"},
			[]string{"google_sql_database_instance", "certificate_manager", "servicenetworking"},
			[]string{"postgres.yaml"}},
		{"cloud sql mysql", plan.DatabaseManagedMySQL, false,
			[]string{`google_sql_database_instance" "mysql"`, `"MYSQL_8_4"`, "binary_log_enabled", "servicenetworking"},
			[]string{"POSTGRES_16", "point_in_time_recovery_enabled", "mysql_backups", `google_container_node_pool" "mysql"`},
			nil},
		{"moco", plan.DatabaseMOCO, false,
			[]string{`google_container_node_pool" "mysql"`, "mysql_backups", "roles/storage.objectCreator", "lifecycle_rule", "[db/mysql-backup]"},
			[]string{"google_sql_database_instance", "pg_backups", `"postgres"`, "objectAdmin", "servicenetworking"},
			[]string{"mysql.yaml"}},
		{"nothing extra", plan.DatabaseNone, false,
			[]string{"database_encryption", `data "google_kms_crypto_key"`},
			[]string{"google_sql_database_instance", "certificate_manager", "pg_backups", "allow_iap_ssh", `resource "google_kms_key_ring"`},
			nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := answers()
			a.Database = tt.db
			setHTTPS(&a, tt.ingress)
			files := render(t, a)

			module := moduleTF(files)
			for _, s := range tt.want {
				if !bytes.Contains(module, []byte(s)) {
					t.Errorf("module missing %s", s)
				}
			}
			for _, s := range tt.absent {
				if bytes.Contains(module, []byte(s)) {
					t.Errorf("module contains %s", s)
				}
			}

			var k8s []string
			for path := range files {
				if f, ok := strings.CutPrefix(path, "k8s/prod/"); ok {
					k8s = append(k8s, f)
				}
			}
			if len(k8s) != len(tt.k8sFiles) {
				t.Errorf("k8s/prod files = %v, want %v", k8s, tt.k8sFiles)
			}
		})
	}
}

func TestStepsAreNumberedInOrder(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseCNPG
	steps := string(render(t, a)["STEPS.md"])

	for i, title := range []string{"1. One-time bootstrap", "2. Apply each environment", "3. DNS", "4. Cluster access", "5. Postgres with CloudNativePG", "6. Verify"} {
		if !strings.Contains(steps, "## "+title) {
			t.Errorf("step %d missing: %q", i+1, title)
		}
	}
	for _, want := range []string{"\n## Before you apply a change", "https://github.com/semirm-dev/cplan/releases/latest)", "```sh\ntfdep .\n```"} {
		if !strings.Contains(steps, want) {
			t.Errorf("tfdep section missing: %q", want)
		}
	}
}

// variants are the answer combinations the Terraform tests render.
var variants = map[string]func(*plan.Answers){
	"ops in prod": func(a *plan.Answers) { a.Ops = "prod" },
	"budget": func(a *plan.Answers) {
		a.Envs[0].Budget, a.Envs[0].AlertEmails = 100, []string{"ops@example.com"}
		a.Envs[2].Budget, a.Envs[2].AlertEmails = 500, []string{"ops@example.com", "cto@example.com"}
	},
	"cloudsql+https":  func(a *plan.Answers) {},
	"cnpg":            func(a *plan.Answers) { a.Database = plan.DatabaseCNPG; setHTTPS(a, false) },
	"minimal":         func(a *plan.Answers) { a.Database = plan.DatabaseNone; setHTTPS(a, false) },
	"https-prod-only": func(a *plan.Answers) { a.Envs[0].HTTPS, a.Envs[1].HTTPS = false, false },
	"shared":          func(a *plan.Answers) { a.SharedVPC = true },
	"cloudsql-mysql":  func(a *plan.Answers) { a.Database = plan.DatabaseManagedMySQL },
	"moco":            func(a *plan.Answers) { a.Database = plan.DatabaseMOCO; setHTTPS(a, false) },
	"shared-minimal":  func(a *plan.Answers) { a.Database, a.SharedVPC = plan.DatabaseNone, true; setHTTPS(a, false) },
	"node-overrides": func(a *plan.Answers) {
		a.Database = plan.DatabaseCNPG
		a.Envs[0].NodeMin, a.Envs[0].NodeMax, a.Envs[0].MaxPods = 1, 10, 32
		a.Envs[2].NodeMax, a.Envs[2].MaxPods = 9, 110
	},
	"shared-max-pods": func(a *plan.Answers) { a.SharedVPC = true; a.Envs[2].MaxPods = 110 },
	"ci":              func(a *plan.Answers) { a.GitHubRepo = "acme/app" },
}

// TestDependsOn checks that no rendered resource starts before the IAM grants or
// APIs it needs. It reads the files only, so it runs with -short too.
func TestDependsOn(t *testing.T) {
	for name, mutate := range variants {
		t.Run(name, func(t *testing.T) {
			a := answers()
			mutate(&a)
			findings, err := tfdep.Check(render(t, a))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range findings {
				t.Error(f)
			}
		})
	}
}

// TestTerraformValidate runs the real terraform binary on the output. It downloads
// the google provider once, so it's skipped with -short or without terraform.
func TestTerraformValidate(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the google provider")
	}
	if _, err := exec.LookPath("terraform"); err != nil {
		t.Skip("terraform not installed")
	}

	cache := t.TempDir()
	for name, mutate := range variants {
		t.Run(name, func(t *testing.T) {
			a := answers()
			mutate(&a)

			dir := t.TempDir()
			for path, b := range render(t, a) {
				full := filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, b, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			terraform(t, cache, dir, "fmt", "-check", "-recursive", "-diff")
			roots := []string{"envs/dev", "envs/prod", "kms/dev", "kms/prod"}
			if a.SharedVPC {
				roots = append(roots, "network")
			}
			if a.Envs[2].Budget > 0 {
				roots = append(roots, "billing")
			}
			if a.GitHubRepo != "" {
				roots = append(roots, "ci")
			}
			for _, r := range roots {
				root := filepath.Join(dir, r)
				terraform(t, cache, root, "init", "-backend=false", "-input=false")
				terraform(t, cache, root, "validate")
			}
		})
	}
}

func render(t *testing.T, a plan.Answers) map[string][]byte {
	t.Helper()

	p, err := gcp.New(a)
	if err != nil {
		t.Fatal(err)
	}

	files, err := gcp.Render(p)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func terraform(t *testing.T, cache, dir string, args ...string) {
	t.Helper()

	cmd := exec.Command("terraform", append([]string{"-chdir=" + dir}, args...)...)
	cmd.Env = append(os.Environ(), "TF_PLUGIN_CACHE_DIR="+cache, "TF_IN_AUTOMATION=1")
	out, err := cmd.CombinedOutput()
	if err != nil || bytes.Contains(out, []byte("Warning:")) {
		t.Fatalf("terraform %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// TestProductionPatterns covers setups teams commonly run. Each one is checked for the
// expected blocks and node pools, plus invariants that must hold for any plan.
func TestProductionPatterns(t *testing.T) {
	onPrem := netip.MustParsePrefix("10.0.0.0/12")

	tests := []struct {
		name       string
		mutate     func(*plan.Answers)
		wantBlocks []string
		wantPools  map[string]string // env -> "machine min-max perNode"
		wantErr    bool
	}{
		{
			name: "startup: one prod env, zonal, in-cluster Postgres",
			mutate: func(a *plan.Answers) {
				a.Envs = []plan.EnvAnswer{{Machines: "e2-standard", Name: "prod", Prod: true, PeakPods: 30}}
				a.Database = plan.DatabaseCNPG
			},
			wantBlocks: []string{"10.10.0.0/18"},
			wantPools:  map[string]string{"prod": "e2-standard-4 2-6 7"},
		},
		{
			name:       "classic dev/stg/prod, Cloud SQL, HTTPS",
			mutate:     func(a *plan.Answers) {},
			wantBlocks: []string{"10.10.0.0/19", "10.20.0.0/18", "10.30.0.0/18"},
			wantPools:  map[string]string{"prod": "e2-standard-16 3-6 31", "dev": "e2-standard-4 2-4 7"},
		},
		{
			name: "high-traffic API: 1000 small pods in HA prod",
			mutate: func(a *plan.Answers) {
				a.PodSize = plan.PodSmall
				a.Envs[2].PeakPods = 1000
			},
			wantBlocks: []string{"10.10.0.0/18", "10.20.0.0/18", "10.30.0.0/16"},
			wantPools:  map[string]string{"prod": "e2-standard-16 9-24 54"},
		},
		{
			name: "data processing: 200 large pods, no public entrypoint",
			mutate: func(a *plan.Answers) {
				a.PodSize = plan.PodLarge
				setHTTPS(a, false)
				a.Envs[2].PeakPods = 200
			},
			wantPools: map[string]string{"prod": "e2-standard-16 6-18 15"},
		},
		{
			name: "internal-only platform: no database, no ingress",
			mutate: func(a *plan.Answers) {
				a.Database, a.Domain = plan.DatabaseNone, ""
				setHTTPS(a, false)
			},
			wantBlocks: []string{"10.10.0.0/19", "10.20.0.0/18", "10.30.0.0/18"},
		},
		{
			name: "hybrid: on-prem 10.0/12 and GCP auto-mode kept clear",
			mutate: func(a *plan.Answers) {
				a.Reserved = []netip.Prefix{onPrem, gcp.AutoModeRange}
			},
			wantBlocks: []string{"10.20.0.0/19", "10.30.0.0/18", "10.40.0.0/18"},
		},
		{
			name: "many envs: dev,qa,stg,uat,prod,dr with CNPG",
			mutate: func(a *plan.Answers) {
				a.Database = plan.DatabaseCNPG
				a.Reserved = []netip.Prefix{gcp.AutoModeRange}
				a.Envs = []plan.EnvAnswer{
					{Machines: "e2-standard", Name: "dev", PeakPods: 10}, {Machines: "e2-standard", Name: "qa", PeakPods: 10}, {Machines: "e2-standard", Name: "stg", HA: true, PeakPods: 50},
					{Machines: "e2-standard", Name: "uat", HA: true, PeakPods: 50}, {Machines: "e2-standard", Name: "prod", HA: true, Prod: true, PeakPods: 300}, {Machines: "e2-standard", Name: "dr", HA: true, PeakPods: 300},
				}
			},
			wantBlocks: []string{"10.10.0.0/18", "10.20.0.0/18", "10.30.0.0/17", "10.40.0.0/17", "10.50.0.0/16", "10.60.0.0/16"},
		},
		{
			name:    "too much load for one cluster",
			mutate:  func(a *plan.Answers) { a.PodSize = plan.PodSmall; a.Envs[2].PeakPods = 300000 },
			wantErr: true,
		},
		{
			name: "no address space left",
			mutate: func(a *plan.Answers) {
				a.Reserved = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/9"), gcp.AutoModeRange}
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := answers()
			tt.mutate(&a)

			p, err := gcp.New(a)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			for i, want := range tt.wantBlocks {
				if got := p.Envs[i].CIDR.Env.String(); got != want {
					t.Errorf("%s block = %s, want %s", p.Envs[i].Name, got, want)
				}
			}
			for _, e := range p.Envs {
				if want, ok := tt.wantPools[e.Name]; ok {
					if got := fmt.Sprintf("%s %d-%d %d", e.MachineType, e.NodeMin, e.NodeMax, e.PodsPerNode); got != want {
						t.Errorf("%s pool = %s, want %s", e.Name, got, want)
					}
				}
			}

			checkInvariants(t, a, p)
		})
	}
}

func checkInvariants(t *testing.T, a plan.Answers, p gcp.Plan) {
	t.Helper()

	taken := append([]netip.Prefix{plan.Hub}, a.Reserved...)
	for _, e := range p.Envs {
		for _, r := range []netip.Prefix{e.CIDR.Env, e.CIDR.NextRegion} {
			for _, other := range taken {
				if r.Overlaps(other) {
					t.Errorf("%s: %s overlaps %s", e.Name, r, other)
				}
			}
			taken = append(taken, r)
		}

		if e.NodeMax*e.PodsPerNode < e.PeakPods {
			t.Errorf("%s: %d nodes x %d pods can't hold %d peak pods", e.Name, e.NodeMax, e.PodsPerNode, e.PeakPods)
		}
		if e.NodeMin < 1 || e.NodeMin > e.NodeMax {
			t.Errorf("%s: node range %d-%d", e.Name, e.NodeMin, e.NodeMax)
		}
		if e.HA && (e.NodeMin%3 != 0 || e.NodeMax%3 != 0 || e.Location != a.Region) {
			t.Errorf("%s: HA needs a regional cluster with nodes in multiples of 3, got %s %d-%d", e.Name, e.Location, e.NodeMin, e.NodeMax)
		}
		if !e.HA && !strings.HasPrefix(e.Location, a.Region+"-") {
			t.Errorf("%s: zonal location %s not in %s", e.Name, e.Location, a.Region)
		}
		if e.NATIPs < 1 {
			t.Errorf("%s: no NAT IPs", e.Name)
		}
		// GCP limits: project IDs 6-30 chars, service account IDs 6-30 chars.
		if n := len(e.Project); n < 6 || n > 30 {
			t.Errorf("%s: project ID %q is %d chars", e.Name, e.Project, n)
		}
		if n := len(e.Name + "-pg-backup"); n > 30 {
			t.Errorf("%s: service account ID is %d chars", e.Name, n)
		}
	}

	files, err := gcp.Render(p)
	if err != nil {
		t.Fatal(err)
	}
	for path, b := range files {
		if bytes.Contains(b, []byte("<no value>")) {
			t.Errorf("%s renders a missing value", path)
		}
	}
	for _, e := range p.Envs {
		env := string(files["envs/"+e.Name+"/main.tf"])
		if !strings.Contains(env, `location          = "`+e.Location+`"`) {
			t.Errorf("%s: main.tf doesn't set location %s", e.Name, e.Location)
		}
		_, gw := files["k8s/"+e.Name+"/gateway.yaml"]
		_, pg := files["k8s/"+e.Name+"/postgres.yaml"]
		_, my := files["k8s/"+e.Name+"/mysql.yaml"]
		if gw != (e.Hostname != "") || pg != p.CNPG() || my != p.MOCO() {
			t.Errorf("%s: gateway.yaml %v (hostname %q), postgres.yaml %v (cnpg %v), mysql.yaml %v (moco %v)",
				e.Name, gw, e.Hostname, pg, p.CNPG(), my, p.MOCO())
		}
	}
}

// GKE rejects maintenance policies with less than 48h of availability in any 32-day window.
// The window recurs on 2 days a week (prod weekends, others Tue/Wed); any 32 days hold at least 8 of them.
func TestMaintenanceWindowAllows48Hours(t *testing.T) {
	module := string(moduleTF(render(t, answers())))

	times := regexp.MustCompile(`(?:start|end)_time\s*=\s*"(\d{4}-[^"]+)"`).FindAllStringSubmatch(module, -1)
	if len(times) != 2 || !strings.Contains(module, `var.prod ? "FREQ=WEEKLY;BYDAY=SA,SU" : "FREQ=WEEKLY;BYDAY=TU,WE"`) {
		t.Fatalf("unexpected maintenance policy: %v", times)
	}
	start, err1 := time.Parse(time.RFC3339, times[0][1])
	end, err2 := time.Parse(time.RFC3339, times[1][1])
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if got := 8 * end.Sub(start); got < 48*time.Hour {
		t.Errorf("worst-case availability per 32 days = %v, GKE needs 48h", got)
	}
}

func TestRenderLabelsGatewayAndLimits(t *testing.T) {
	files := render(t, answers())

	env := string(files["envs/prod/main.tf"])
	for _, s := range []string{`env        = "prod"`, `platform   = "acme"`, `managed-by = "terraform"`} {
		if !strings.Contains(env, s) {
			t.Errorf("envs/prod/main.tf missing label %s", s)
		}
	}

	if gw := string(files["k8s/prod/gateway.yaml"]); strings.Contains(gw, "from: All") || !strings.Contains(gw, "public-gateway: allowed") {
		t.Errorf("public listener must only accept labelled namespaces:\n%s", gw)
	}
	if !strings.Contains(string(files["k8s/prod/app.yaml"]), "public-gateway: allowed") {
		t.Error("app namespace isn't labelled for the public Gateway")
	}

	// prod: 3-6 e2-standard-16 at 31 medium pods per node.
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "| 3 / 6 | `e2-standard-16` | 31 | 186 |") || !strings.Contains(steps, "### How far it scales") {
		t.Error("STEPS.md is missing pods per node, max pods or the limits table")
	}
}

func TestRegionsAndZones(t *testing.T) {
	for _, r := range []string{"europe-west5", "us-east2", "europe", "EUROPE-WEST1", ""} {
		if gcp.CheckRegion(r) == nil {
			t.Errorf("%q accepted, it's not a GCP region", r)
		}
	}

	// Zonal clusters go to the region's first zone, which isn't always "a".
	for region, want := range map[string]string{"us-central1": "us-central1-a", "us-east1": "us-east1-b", "europe-west1": "europe-west1-b", "asia-southeast3": "asia-southeast3-a"} {
		a := answers()
		a.Region = region
		p, err := gcp.New(a)
		if err != nil {
			t.Fatal(err)
		}
		if dev := p.Envs[0]; dev.Location != want {
			t.Errorf("%s: zonal location = %s, want %s", region, dev.Location, want)
		}
	}
}

func TestMachineFamilyAndSpot(t *testing.T) {
	a := answers()
	for i := range a.Envs {
		a.Envs[i].Machines = "n4-standard"
	}
	a.Envs[0].Spot = true
	files := render(t, a)

	dev, prod := string(files["envs/dev/main.tf"]), string(files["envs/prod/main.tf"])
	for _, s := range []string{`node_machine_type = "n4-standard-4"`, `node_disk_type    = "hyperdisk-balanced"`, `node_spot         = true`} {
		if !strings.Contains(dev, s) {
			t.Errorf("envs/dev/main.tf missing %s", s)
		}
	}
	if !strings.Contains(prod, `node_spot         = false`) {
		t.Error("prod must not run on Spot")
	}
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "`n4-standard-4` (spot)") || !strings.Contains(steps, "dev runs on Spot VMs") {
		t.Error("STEPS.md doesn't mark dev as Spot")
	}

	a.Envs[0].Machines = "m3-ultramem"
	if _, err := gcp.New(a); err == nil {
		t.Error("expected an error for an unknown machine family")
	}
}

// Spot nodes are tainted, so what must stay up lands on the on-demand system nodes. They take
// IPs too, but don't change the suggested block: that would move an existing plan's network.
func TestSpotSystemNodes(t *testing.T) {
	a := answers()
	a.Envs[0].Spot = true
	files := render(t, a)
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "app pods in dev need this") || !strings.Contains(steps, "key: cloud.google.com/gke-spot") {
		t.Error("STEPS.md doesn't give the Spot toleration")
	}
	for _, want := range []string{`resource "google_container_node_pool" "system"`, `key    = "cloud.google.com/gke-spot"`} {
		if !strings.Contains(string(moduleTF(files)), want) {
			t.Errorf("module missing %s", want)
		}
	}

	_, _, system, spotUpgrade, err := gcp.PeakNodes(a, a.Envs[0])
	if err != nil {
		t.Fatal(err)
	}
	spot, err := gcp.Blocks(a)
	if err != nil {
		t.Fatal(err)
	}

	a.Envs[0].Spot = false
	if strings.Contains(string(render(t, a)["STEPS.md"]), "tolerations:") {
		t.Error("no Spot, no toleration")
	}
	_, _, none, upgrade, err := gcp.PeakNodes(a, a.Envs[0])
	if err != nil {
		t.Fatal(err)
	}
	if system != 1 || none != 0 || spotUpgrade <= upgrade {
		t.Errorf("system nodes %d with Spot, %d without; upgrades +%d, +%d", system, none, spotUpgrade, upgrade)
	}
	regular, err := gcp.Blocks(a)
	if err != nil {
		t.Fatal(err)
	}
	if spot[0] != regular[0] {
		t.Errorf("Spot moved dev from %s to %s", regular[0], spot[0])
	}
}

// Worked through GKE's reservation tiers by hand, then minus 0.3 vCPU / 0.5 GiB for DaemonSets.
func TestAllocatable(t *testing.T) {
	tests := []struct{ cpu, mem, wantCPU, wantMem float64 }{
		// CPU: 6% of 1 + 1% of 1 = 0.07. Memory: 25% of 4 + 20% of 4 = 1.8, + 100 MiB.
		{2, 8, 1.63, 5.60},
		// CPU: 0.07 + 0.5% of 2 = 0.08. Memory: 1.8 + 10% of 8 = 2.6, + 100 MiB.
		{4, 16, 3.62, 12.80},
		// CPU: 0.08 + 0.25% of 12 = 0.11. Memory: 2.6 + 6% of 48 = 5.48, + 100 MiB.
		{16, 64, 15.59, 57.92},
	}
	for _, tt := range tests {
		cpu, mem := gcp.Allocatable(tt.cpu, tt.mem)
		if math.Abs(cpu-tt.wantCPU) > 0.005 || math.Abs(mem-tt.wantMem) > 0.005 {
			t.Errorf("Allocatable(%v, %v) = %.3f, %.3f, want %.2f, %.2f", tt.cpu, tt.mem, cpu, mem, tt.wantCPU, tt.wantMem)
		}
	}
}

func TestNewPinnedBlock(t *testing.T) {
	a := answers()
	a.Envs[2].Block = netip.MustParsePrefix("10.50.0.0/16")
	p, err := gcp.New(a)
	if err != nil {
		t.Fatal(err)
	}
	prod := p.Envs[2]
	if prod.CIDR.Env.String() != "10.50.0.0/16" || prod.CIDR.Pods.String() != "10.50.128.0/17" || prod.CIDR.NextRegion.String() != "10.51.0.0/16" {
		t.Errorf("prod ranges = %+v", prod.CIDR)
	}
}

func TestNewNodeLimits(t *testing.T) {
	a := answers()
	a.Envs[0].NodeMin, a.Envs[0].NodeMax = 1, 10
	p, err := gcp.New(a)
	if err != nil {
		t.Fatal(err)
	}
	if dev := p.Envs[0]; dev.NodeMin != 1 || dev.NodeMax != 10 {
		t.Errorf("dev nodes = %d-%d, want 1-10", dev.NodeMin, dev.NodeMax)
	}
	if app, _, _, _, _ := gcp.PeakNodes(a, a.Envs[0]); app != 10 {
		t.Errorf("peak nodes = %d, want the override 10", app)
	}
}

func TestMaxNodes(t *testing.T) {
	// GKE gives each node twice its max pods in pod IPs, rounded up to a power of 2.
	for _, tt := range []struct{ block, maxPods, want int }{{19, 64, 32}, {19, 32, 64}, {19, 110, 16}, {16, 64, 256}} {
		if got := gcp.MaxNodes(tt.block, tt.maxPods); got != tt.want {
			t.Errorf("MaxNodes(/%d, %d pods) = %d, want %d", tt.block, tt.maxPods, got, tt.want)
		}
	}
}

func TestNewMaxPods(t *testing.T) {
	a := answers()
	a.Envs[2].MaxPods = 110
	files := render(t, a)
	if env := string(files["envs/prod/main.tf"]); !strings.Contains(env, "max_pods_per_node = 110") {
		t.Errorf("prod main.tf doesn't set max pods:\n%s", env)
	}
	if env := string(files["envs/dev/main.tf"]); !strings.Contains(env, "max_pods_per_node = 64") {
		t.Errorf("dev main.tf should keep the default 64")
	}

	for _, m := range []int{16, 300} {
		a.Envs[2].MaxPods = m
		if _, err := gcp.New(a); err == nil {
			t.Errorf("%d pods per node should be rejected", m)
		}
	}
}

func TestBlocksNodeMaxOverLargest(t *testing.T) {
	a := answers()
	a.Envs[0].NodeMax = 5000 // a /12 holds 4096 nodes at 64 pods each
	if _, err := gcp.Blocks(a); err == nil {
		t.Error("a node max no block can hold should be rejected")
	}
}

func TestBlocksPinnedSize(t *testing.T) {
	a := answers()
	a.Envs[0].Bits = 14
	blocks, err := gcp.Blocks(a)
	if err != nil {
		t.Fatal(err)
	}
	if blocks[0].Bits() != 14 {
		t.Errorf("dev block = %v, want a /14", blocks[0])
	}

	a.Envs[0].Bits = 20
	if _, err := gcp.Blocks(a); err == nil {
		t.Error("a /20 is below the smallest block and should be rejected")
	}
}

func TestRegionInfo(t *testing.T) {
	for r := range gcp.Regions {
		if gcp.RegionCities[r] == "" {
			t.Errorf("region %s has no city", r)
		}
	}
	if got := gcp.RegionInfo("europe-west1"); got != "Belgium · zones b, c, d" {
		t.Errorf("RegionInfo = %q", got)
	}
	if got := gcp.RegionInfo("mars-north1"); got != "" {
		t.Errorf("unknown region should be empty, got %q", got)
	}
}

func TestTableHostnames(t *testing.T) {
	p, err := gcp.New(answers())
	if err != nil {
		t.Fatal(err)
	}
	headers, rows := p.Table()
	if headers[len(headers)-1] != "HOSTNAME" || rows[0][len(headers)-1] != "app.dev.example.com" || rows[2][len(headers)-1] != "app.example.com" {
		t.Errorf("hostnames: %v %v", headers, rows)
	}
}

func TestNewSharedVPC(t *testing.T) {
	a := answers()
	p, err := gcp.New(a)
	if err != nil {
		t.Fatal(err)
	}
	if p.SharedVPC || p.HostProject != "" {
		t.Errorf("off: SharedVPC=%v HostProject=%q", p.SharedVPC, p.HostProject)
	}

	a.SharedVPC = true
	if p, err = gcp.New(a); err != nil {
		t.Fatal(err)
	}
	if !p.SharedVPC || p.HostProject != "acme-net" {
		t.Errorf("on: SharedVPC=%v HostProject=%q", p.SharedVPC, p.HostProject)
	}

	a.Envs[0].Name = "net"
	if _, err := gcp.New(a); err == nil || !strings.Contains(err.Error(), `"net"`) {
		t.Errorf("env named net with Shared VPC: err = %v", err)
	}

	// <prefix>-ops holds the Terraform state and images, with or without Shared VPC.
	for _, shared := range []bool{false, true} {
		a.SharedVPC, a.Envs[0].Name = shared, "ops"
		if _, err := gcp.New(a); err == nil || !strings.Contains(err.Error(), `"ops"`) {
			t.Errorf("env named ops, Shared VPC %v: err = %v", shared, err)
		}
	}
}

func TestRenderSharedVPC(t *testing.T) {
	for _, db := range []plan.Database{plan.DatabaseManaged, plan.DatabaseManagedMySQL, plan.DatabaseCNPG, plan.DatabaseMOCO, plan.DatabaseNone} {
		t.Run(string(db), func(t *testing.T) {
			a := answers()
			a.Database, a.SharedVPC = db, true
			files := render(t, a)

			host := string(files["modules/shared-vpc/main.tf"])
			for _, s := range []string{"google_compute_shared_vpc_service_project", "roles/compute.networkUser", "roles/container.hostServiceAgentUser", "roles/compute.securityAdmin", "google_compute_router_nat", `google_compute_network" "vpc"`} {
				if !strings.Contains(host, s) {
					t.Errorf("shared-vpc module missing %s", s)
				}
			}
			// Keys can't come from the service project's number: module depends_on defers that data
			// source to apply, and for_each needs its keys at plan.
			if regexp.MustCompile(`toset\(\[\s*local\.gke_agent`).MatchString(host) {
				t.Error("network_user for_each keys depend on the project number")
			}
			if !regexp.MustCompile(`(?s)"google_compute_shared_vpc_service_project" "env" \{[^}]*depends_on = \[google_project_service\.service\]`).MatchString(host) {
				t.Error("service project attach must wait for its Compute API")
			}
			if got := strings.Contains(host, "google_service_networking_connection"); got != (db == plan.DatabaseManaged || db == plan.DatabaseManagedMySQL) {
				t.Errorf("shared-vpc module has PSA = %v with %s", got, db)
			}

			root := string(files["network/main.tf"])
			for _, s := range []string{"google_compute_shared_vpc_host_project", `module "prod"`, `project = "acme-net"`, `prefix = "network"`} {
				if !strings.Contains(root, s) {
					t.Errorf("network/main.tf missing %s", s)
				}
			}

			module := string(moduleTF(files))
			for _, s := range []string{"google_compute_network\"", "google_compute_subnetwork\"", "google_compute_router", "google_compute_firewall", "google_service_networking_connection"} {
				if strings.Contains(module, s) {
					t.Errorf("platform module still contains %s", s)
				}
			}
			if env := string(files["envs/prod/main.tf"]); !strings.Contains(env, `host_project      = "acme-net"`) {
				t.Errorf("envs/prod/main.tf doesn't pass the host project")
			}
		})
	}

	files := render(t, answers())
	if _, ok := files["network/main.tf"]; ok {
		t.Error("network/main.tf rendered without Shared VPC")
	}
	if !bytes.Contains(moduleTF(files), []byte(`google_compute_network" "vpc"`)) {
		t.Error("platform module lost its VPC without Shared VPC")
	}
}

func TestStepsSharedVPC(t *testing.T) {
	want := []string{"\nnetwork/main.tf", "gcloud projects create acme-net", "billing projects link acme-net", "roles/compute.xpnAdmin", "terraform -chdir=network apply", "terraform -chdir=network output nat_ips_dev"}

	a := answers()
	a.SharedVPC = true
	steps := string(render(t, a)["STEPS.md"])
	for _, s := range want {
		if !strings.Contains(steps, s) {
			t.Errorf("STEPS.md missing %q", s)
		}
	}
	if strings.Index(steps, "terraform -chdir=network apply") > strings.Index(steps, "terraform -chdir=envs/dev apply") {
		t.Error("network/ must be applied before the envs")
	}
	if strings.Contains(steps, "terraform -chdir=envs/dev output nat_ips") {
		t.Error("envs don't output nat_ips with Shared VPC")
	}

	steps = string(render(t, answers())["STEPS.md"])
	for _, s := range want {
		if strings.Contains(steps, s) {
			t.Errorf("STEPS.md without Shared VPC contains %q", s)
		}
	}
}

func TestHTTPSPerEnv(t *testing.T) {
	a := answers()
	a.Envs[0].HTTPS = false
	files := render(t, a)

	if _, ok := files["k8s/dev/gateway.yaml"]; ok {
		t.Error("dev has HTTPS off but gets a Gateway")
	}
	if _, ok := files["k8s/prod/gateway.yaml"]; !ok {
		t.Error("prod has HTTPS on but gets no Gateway")
	}
	if strings.Contains(string(files["envs/dev/main.tf"]), "domain") {
		t.Error("envs/dev/main.tf sets a domain with HTTPS off")
	}
	if !strings.Contains(string(files["envs/prod/main.tf"]), `domain            = "app.example.com"`) {
		t.Error("envs/prod/main.tf doesn't set its domain")
	}
	steps := string(files["STEPS.md"])
	if strings.Contains(steps, "_acme-challenge.app.dev") || !strings.Contains(steps, "_acme-challenge.app.example.com") {
		t.Error("STEPS.md DNS records don't follow per-env HTTPS")
	}
	// dev comes first and has HTTPS off; the HTTPS checks must still show for the others.
	if strings.Contains(steps, "HTTPS on dev:") || !strings.Contains(steps, "HTTPS on prod:") || !strings.Contains(steps, "curl -s https://app.example.com/healthz") {
		t.Error("STEPS.md Verify doesn't list HTTPS checks for each env with HTTPS")
	}
}

func TestRenderMOCO(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseMOCO
	files := render(t, a)

	prod, dev := string(files["k8s/prod/mysql.yaml"]), string(files["k8s/dev/mysql.yaml"])
	for _, s := range []string{"replicas: 3", "topology.kubernetes.io/zone", "bucketName: acme-prod-mysql-backups", "backendType: gcs",
		"prod-mysql-backup@acme-prod.iam.gserviceaccount.com", "name: mysqld", "name: mysql-data", "deletes backups after 30 days"} {
		if !strings.Contains(prod, s) {
			t.Errorf("prod mysql.yaml missing %q", s)
		}
	}
	if !strings.Contains(dev, "replicas: 1") || strings.Contains(dev, "podAntiAffinity") || !strings.Contains(dev, "after 7 days") {
		t.Errorf("dev mysql.yaml should be one instance without anti-affinity, 7-day backups:\n%s", dev)
	}

	steps := string(files["STEPS.md"])
	for _, s := range []string{"MySQL with MOCO", "helm upgrade --install moco moco/moco", "kubectl --context prod apply -f k8s/prod/mysql.yaml",
		"Let the control plane reach the MOCO webhook", "kubectl get mysqlcluster -n db mysql", "gs://acme-dev-mysql-backups/", "| MySQL |"} {
		if !strings.Contains(steps, s) {
			t.Errorf("STEPS.md missing %q", s)
		}
	}
	for _, s := range []string{"CloudNativePG", "cnpg", "postgres", "pg_isready"} {
		if strings.Contains(steps, s) {
			t.Errorf("STEPS.md mentions %q in a MOCO plan", s)
		}
	}
}

func TestStepsCloudSQLMySQL(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseManagedMySQL
	steps := string(render(t, a)["STEPS.md"])
	if !strings.Contains(steps, "Cloud SQL (MySQL 8.4)") || !strings.Contains(steps, "mysqladmin ping") || strings.Contains(steps, "pg_isready") {
		t.Errorf("Cloud SQL MySQL steps:\n%s", steps)
	}
}

// With Shared VPC the network and GKE's control-plane firewall rule live in the host
// project, so the webhook rule must be looked up and created there.
func TestWebhookFirewallSharedVPC(t *testing.T) {
	for _, db := range []plan.Database{plan.DatabaseCNPG, plan.DatabaseMOCO} {
		a := answers()
		a.Database, a.SharedVPC = db, true
		steps := string(render(t, a)["STEPS.md"])
		for _, s := range []string{"NET=acme-net", "firewall-rules list --project=$NET", "firewall-rules create $ENV-allow-cp-webhooks --project=$NET", "clusters describe $ENV-gke --location=<location> --project=$P"} {
			if !strings.Contains(steps, s) {
				t.Errorf("%s: STEPS.md missing %q", db, s)
			}
		}

		a.SharedVPC = false
		steps = string(render(t, a)["STEPS.md"])
		if strings.Contains(steps, "$NET") || !strings.Contains(steps, "firewall-rules create $ENV-allow-cp-webhooks --project=$P") {
			t.Errorf("%s: without Shared VPC the rule belongs in the env project", db)
		}
	}

	a := answers()
	a.SharedVPC = true
	if steps := string(render(t, a)["STEPS.md"]); !strings.Contains(steps, `gcloud compute firewall-rules list --project=acme-net --filter="name~gke-<env>-gke.*master"`) {
		t.Error("the go-live note must point at the host project with Shared VPC")
	}
}

func TestProdFlagNotName(t *testing.T) {
	a := answers()
	a.Envs[2].Name = "prd"
	a.Envs[1].Name, a.Envs[1].Prod = "prod", false // named prod, but not marked
	files := render(t, a)

	main := string(moduleTF(files))
	if !strings.Contains(main, `channel = var.prod ? "STABLE" : "REGULAR"`) || strings.Contains(main, `"prod"`) {
		t.Error("module should key prod behavior on var.prod, not the env name")
	}
	if !strings.Contains(string(files["envs/prd/main.tf"]), "prod              = true") ||
		!strings.Contains(string(files["envs/prod/main.tf"]), "prod              = false") {
		t.Error("envs/<env>/main.tf should pass the prod flag")
	}
	p, err := gcp.New(a)
	if err != nil {
		t.Fatal(err)
	}
	if p.Envs[2].Hostname != "app.example.com" || p.Envs[2].NATIPs != 2 || p.Envs[1].Hostname != "app.prod.example.com" {
		t.Errorf("hostnames %s, %s; prd NAT IPs %d", p.Envs[2].Hostname, p.Envs[1].Hostname, p.Envs[2].NATIPs)
	}

	a.Envs[1].Prod = true
	if _, err := gcp.New(a); err == nil || !strings.Contains(err.Error(), "only one prod env can have HTTPS") {
		t.Errorf("two prod envs with HTTPS: err = %v", err)
	}
}

func TestHardening(t *testing.T) {
	files := render(t, answers())
	main, gw, steps := string(moduleTF(files)), string(files["k8s/prod/gateway.yaml"]), string(files["STEPS.md"])
	if strings.Count(main, "prevent_destroy = true") != 2 { // NAT IPs, ingress IP; the KMS key is in kms/<env>
		t.Error("NAT IPs and ingress IP should both have prevent_destroy")
	}
	if !strings.Contains(main, `min_tls_version = "TLS_1_2"`) || !strings.Contains(gw, "sslPolicy: prod-tls12") {
		t.Error("Gateway should use a TLS 1.2+ SSL policy")
	}
	if !strings.Contains(string(files["k8s/prod/app.yaml"]), "allow-same-namespace") {
		t.Error("app.yaml should let pods in the namespace reach each other")
	}
	for _, s := range []string{"gcloud auth application-default login", "--public-access-prevention", ".terraform.lock.hcl", "?ref=v1.2.0",
		"Workload Identity Federation", "flow_sampling", "prod runs `e2` machines"} {
		if !strings.Contains(steps, s) {
			t.Errorf("STEPS.md missing %q", s)
		}
	}
}

// GKE's HealthCheckPolicy rejects a port without portSpecification.
func TestHealthCheckPort(t *testing.T) {
	app := string(render(t, answers())["k8s/prod/app.yaml"])
	if !strings.Contains(app, "portSpecification: USE_FIXED_PORT\n        port: 8080\n") {
		t.Errorf("health check doesn't fix its port:\n%s", app)
	}
}

func TestPoolNodesPerZone(t *testing.T) {
	for _, tt := range []struct {
		name     string
		ha       bool
		peakPods int
		nodeMax  int
		ok       bool
	}{
		{"zonal at the limit", false, 100, 1000, true},
		{"zonal over", false, 100, 1001, false},
		{"HA at the limit", true, 100, 3000, true},
		{"HA over", true, 100, 3003, false},
		{"sized from pods, over", false, 100000, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := answers()
			a.Envs = []plan.EnvAnswer{{Name: "big", Machines: "e2-standard", HA: tt.ha, PeakPods: tt.peakPods, NodeMax: tt.nodeMax}}
			if _, err := gcp.New(a); (err == nil) != tt.ok {
				t.Errorf("err = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

func TestStepsStateSentence(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseNone
	if steps := string(render(t, a)["STEPS.md"]); !strings.Contains(steps, "keeps its network and cluster in one Terraform state") {
		t.Error("state sentence is off without a database")
	}
}

// Every env's manifests go to that env's own cluster, whatever kubectl points at.
func TestStepsNameTheCluster(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseCNPG
	steps := string(render(t, a)["STEPS.md"])
	if strings.Contains(steps, "kubectl apply -f k8s/") {
		t.Error("STEPS.md applies manifests without naming the cluster")
	}
	for _, want := range []string{
		"kubectl config set-context prod --cluster=gke_acme-prod_europe-west1_prod-gke --user=gke_acme-prod_europe-west1_prod-gke\n",
		"kubectl --context dev apply -f k8s/dev/postgres.yaml",
		"kubectl --context <env> delete gateway -n infra external",
	} {
		if !strings.Contains(steps, want) {
			t.Errorf("STEPS.md misses %q", want)
		}
	}
}

func TestRenderKMSRoot(t *testing.T) {
	files := render(t, answers())

	kms := string(files["kms/prod/main.tf"])
	for _, s := range []string{`prefix = "kms/prod"`, `name     = "prod-gke"`, "prevent_destroy = true", "cloudkms.googleapis.com"} {
		if !strings.Contains(kms, s) {
			t.Errorf("kms/prod/main.tf missing %s", s)
		}
	}
	if module := string(moduleTF(files)); !strings.Contains(module, "keyRings/${var.env}-gke") {
		t.Error("module doesn't look up the key ring kms/<env> creates")
	}

	steps := string(files["STEPS.md"])
	if strings.Index(steps, "terraform -chdir=kms/dev apply") > strings.Index(steps, "terraform -chdir=envs/dev apply") {
		t.Error("STEPS.md applies envs/dev before kms/dev")
	}
	if strings.Contains(steps, "use a new key ring name") {
		t.Error("STEPS.md still has the old key ring teardown workaround")
	}
}

// moduleTF joins the platform module's resource files, which are split by concern.
func moduleTF(files map[string][]byte) []byte {
	var b []byte
	for path, f := range files {
		dir, name := filepath.Split(path)
		if dir == "modules/platform/" && filepath.Ext(name) == ".tf" && name != "variables.tf" && name != "outputs.tf" {
			b = append(b, f...)
		}
	}
	return b
}

func TestRegistryPullGrantedByTerraform(t *testing.T) {
	files := render(t, answers())
	if m := moduleTF(files); !bytes.Contains(m, []byte(`google_artifact_registry_repository_iam_member" "gke_nodes"`)) || !bytes.Contains(m, []byte(`project    = "acme-ops"`)) {
		t.Error("module doesn't let the nodes read the shared registry")
	}
	steps := string(files["STEPS.md"])
	if strings.Contains(steps, "add-iam-policy-binding apps") {
		t.Error("STEPS.md still grants registry access by hand")
	}
	if strings.Index(steps, "repositories create apps") > strings.Index(steps, "terraform -chdir=envs/dev apply") {
		t.Error("STEPS.md creates the registry after the first env apply needs it")
	}
}

func TestBudget(t *testing.T) {
	if _, ok := render(t, answers())["billing/main.tf"]; ok {
		t.Error("no budgets should mean no billing/ root")
	}

	a := answers()
	variants["budget"](&a)
	files := render(t, a)
	billing := string(files["billing/main.tf"])
	want := `    dev = {
      project = "acme-dev"
      amount  = 100
      emails  = ["ops@example.com"]
    }
    prod = {
      project = "acme-prod"
      amount  = 500
      emails  = ["ops@example.com", "cto@example.com"]
    }
`
	if !strings.Contains(billing, want) || strings.Contains(billing, "acme-stg") {
		t.Errorf("billing/ should hold dev's and prod's budgets only:\n%s", billing)
	}
	if strings.Contains(string(moduleTF(files)), "budget") || strings.Contains(string(files["envs/prod/main.tf"]), "budget") {
		t.Error("env roots should never touch the billing account")
	}
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "terraform -chdir=billing apply") || !strings.Contains(steps, "roles/billing.costsManager") {
		t.Error("STEPS.md should apply billing/ and grant its rights")
	}
}

func TestCI(t *testing.T) {
	for path := range render(t, answers()) {
		if strings.HasPrefix(path, "ci/") || strings.HasPrefix(path, ".github/") {
			t.Errorf("no repo should mean no %s", path)
		}
	}

	a := answers()
	a.GitHubRepo = "acme/app"
	files := render(t, a)
	ci := string(files["ci/main.tf"])
	for _, want := range []string{
		`project = "acme-ops"`,
		`assertion.repository == 'acme/app'`,
		`assertion.ref == 'refs/heads/main'`,
		`assertion.job_workflow_ref == 'acme/app/.github/workflows/app.yaml@refs/heads/main'`,
		`role       = "roles/artifactregistry.writer"`,
		`repository = "apps"`,
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci/main.tf is missing %s", want)
		}
	}
	if strings.Contains(ci, `"roles/owner"`) || strings.Contains(ci, "google_project_iam") {
		t.Error("the CI identity should get the registry only, nothing project-wide")
	}
	wf := string(files[".github/workflows/app.yaml"])
	for _, want := range []string{"europe-west1-docker.pkg.dev/acme-ops/apps/web", "service_account: github-ci@acme-ops.iam.gserviceaccount.com", "${{ vars.WIF_PROVIDER }}", "id-token: write"} {
		if !strings.Contains(wf, want) {
			t.Errorf("workflow is missing %s", want)
		}
	}
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "terraform -chdir=ci apply") || !strings.Contains(steps, "WIF_PROVIDER") {
		t.Error("STEPS.md should apply ci/ and say which variable to set")
	}
}

func TestOpsInEnv(t *testing.T) {
	a := answers()
	a.Ops = "prod"
	files := render(t, a)
	for path, f := range files {
		if bytes.Contains(f, []byte("acme-ops")) {
			t.Errorf("%s still names acme-ops", path)
		}
	}
	if !strings.Contains(string(files["STEPS.md"]), "loses them all") {
		t.Error("STEPS.md doesn't warn that prod holds every env's state")
	}

	a.Envs[0].Name, a.Ops = "ops", "ops" // an env called ops may hold them itself
	if _, err := gcp.New(a); err != nil {
		t.Error(err)
	}
	a.Ops = "qa"
	if _, err := gcp.New(a); err == nil {
		t.Error("ops env that isn't one of the envs: no error")
	}
}

func TestAppNamespaceBlocksNodeAccess(t *testing.T) {
	app := string(render(t, answers())["k8s/prod/app.yaml"])
	if !strings.Contains(app, "\n    pod-security.kubernetes.io/enforce: baseline ") {
		t.Error("app namespace doesn't enforce the baseline Pod Security level")
	}
}
