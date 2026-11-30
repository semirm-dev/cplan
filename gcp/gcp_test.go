package gcp_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"cplan/gcp"
	"cplan/plan"
)

func answers() plan.Answers {
	return plan.Answers{
		Prefix: "acme",
		Region: "europe-west1",
		Envs: []plan.EnvAnswer{
			{Name: "dev", PeakPods: 20},
			{Name: "stg", HA: true, PeakPods: 50},
			{Name: "prod", HA: true, PeakPods: 100},
		},
		Database: plan.DatabaseManaged,
		PodSize:  plan.PodMedium,
		Ingress:  true,
		Domain:   "example.com",
	}
}

func TestNew(t *testing.T) {
	p, err := gcp.New(answers())
	if err != nil {
		t.Fatal(err)
	}

	dev, prod := p.Envs[0], p.Envs[2]
	if prod.CIDR.Env.String() != "10.30.0.0/16" || prod.CIDR.Pods.String() != "10.30.128.0/17" || prod.CIDR.PSA.String() != "10.30.16.0/20" {
		t.Errorf("prod ranges = %+v", prod.CIDR)
	}
	if dev.Location != "europe-west1-b" || prod.Location != "europe-west1" {
		t.Errorf("locations = %s, %s", dev.Location, prod.Location)
	}
	if dev.Hostname != "app.dev.example.com" || prod.Hostname != "app.example.com" {
		t.Errorf("hostnames = %s, %s", dev.Hostname, prod.Hostname)
	}
	if prod.MachineType != "e2-standard-8" || prod.NodeMin != 6 || prod.NodeMax != 12 || prod.NATIPs != 2 {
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
			[]string{"google_sql_database_instance", "certificate_manager", "servicenetworking"},
			[]string{"pg_backups", `"postgres"`},
			[]string{"gateway.yaml", "app.yaml"}},
		{"cnpg, no https", plan.DatabaseCNPG, false,
			[]string{`google_container_node_pool" "postgres"`, "google_storage_bucket", "workloadIdentityUser"},
			[]string{"google_sql_database_instance", "certificate_manager", "servicenetworking"},
			[]string{"postgres.yaml"}},
		{"nothing extra", plan.DatabaseNone, false,
			nil,
			[]string{"google_sql_database_instance", "certificate_manager", "pg_backups"},
			nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := answers()
			a.Database, a.Ingress = tt.db, tt.ingress
			files := render(t, a)

			module := files["modules/gke-network/main.tf"]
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
	variants := map[string]func(*plan.Answers){
		"cloudsql+https": func(a *plan.Answers) {},
		"cnpg":           func(a *plan.Answers) { a.Database, a.Ingress = plan.DatabaseCNPG, false },
		"minimal":        func(a *plan.Answers) { a.Database, a.Ingress = plan.DatabaseNone, false },
	}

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
			for _, env := range []string{"dev", "prod"} {
				root := filepath.Join(dir, "envs", env)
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
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("terraform %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
