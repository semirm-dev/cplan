package azure_test

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"cplan/azure"
	"cplan/plan"
	"cplan/tfdep"
)

func answers() plan.Answers {
	return plan.Answers{
		Prefix: "acme",
		Region: "northeurope",
		Envs: []plan.EnvAnswer{
			{Machines: "Dasv5", Name: "dev", PeakPods: 20, Spot: true, HTTPS: true},
			{Machines: "Dasv6", Name: "stg", HA: true, PeakPods: 50, HTTPS: true},
			{Machines: "Dasv6", Name: "prod", HA: true, Prod: true, PeakPods: 100, HTTPS: true},
		},
		Database:     plan.DatabaseManaged,
		PodSize:      plan.PodMedium,
		Domain:       "example.com",
		KubectlCIDRs: []string{"203.0.113.0/24", "198.51.100.7/32"},
	}
}

// setHTTPS turns public HTTPS on or off for every env.
func setHTTPS(a *plan.Answers, on bool) {
	for i := range a.Envs {
		a.Envs[i].HTTPS = on
	}
}

func TestNew(t *testing.T) {
	a := answers()
	a.Prefix = "acme-platform-team"
	p, err := azure.New(a)
	if err != nil {
		t.Fatal(err)
	}

	dev, prod := p.Envs[0], p.Envs[2]
	if dev.Zones() != 1 || prod.Zones() != 3 || prod.NodeMin%3 != 0 || prod.NodeMax%3 != 0 {
		t.Errorf("zones %d, %d; prod nodes %d-%d", dev.Zones(), prod.Zones(), prod.NodeMin, prod.NodeMax)
	}
	if dev.Subscription != "acme-platform-team-dev" || dev.Hostname != "app.dev.example.com" || prod.Hostname != "app.example.com" {
		t.Errorf("subscription %s, hostnames %s, %s", dev.Subscription, dev.Hostname, prod.Hostname)
	}
	if !regexp.MustCompile(`^Standard_D\d+as_v6$`).MatchString(prod.MachineType) || prod.DB.Instances != 3 || dev.DB.Instances != 1 {
		t.Errorf("prod machine %s, db instances %d, %d", prod.MachineType, dev.DB.Instances, prod.DB.Instances)
	}

	// Storage account names take 3-24 lowercase letters and digits, and are global.
	seen := map[string]bool{}
	for _, n := range []string{p.StateAccount, p.Registry, dev.BackupAccount, dev.FlowLogsAccount, prod.BackupAccount, prod.FlowLogsAccount} {
		if !regexp.MustCompile(`^[a-z0-9]{3,24}$`).MatchString(n) || seen[n] {
			t.Errorf("account name %q is invalid or used twice", n)
		}
		seen[n] = true
	}
}

func TestNewRejects(t *testing.T) {
	tests := map[string]struct {
		mutate func(*plan.Answers)
		want   string
	}{
		"unknown region":         {func(a *plan.Answers) { a.Region = "eu-west-1" }, "not an Azure region"},
		"region without zones":   {func(a *plan.Answers) { a.Region = "westus" }, "3 zones"},
		"HTTPS without gateway":  {func(a *plan.Answers) { a.Region = "japaneast" }, "isn't in japaneast"},
		"AWS machine family":     {func(a *plan.Answers) { a.Envs[0].Machines = "m6a" }, "machine family"},
		"max pods":               {func(a *plan.Answers) { a.Envs[0].MaxPods = 251 }, "30 to 250"},
		"ops env":                {func(a *plan.Answers) { a.Envs[0].Name = "ops" }, "ops"},
		"two prods on one host":  {func(a *plan.Answers) { a.Envs[1].Prod = true }, "app.example.com"},
		"pod range in use":       {func(a *plan.Answers) { a.Reserved = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")} }, "for its pods"},
		"services range in use":  {func(a *plan.Answers) { a.Reserved = []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")} }, "Services"},
		"block too big":          {func(a *plan.Answers) { a.Envs[0].Bits = 15 }, "/16 to /22"},
		"block too small":        {func(a *plan.Answers) { a.Envs[0].Bits = 23 }, "/16 to /22"},
		"too many pods":          {func(a *plan.Answers) { a.Envs[2].PeakPods, a.PodSize = 20000, plan.PodLarge }, "one cluster holds"},
		"more nodes than fit":    {func(a *plan.Answers) { a.Envs[2].Bits, a.Envs[2].NodeMax = 22, 501 }, "holds 503 nodes"},
		"more nodes than AKS":    {func(a *plan.Answers) { a.Envs[2].NodeMax = 999 }, "one cluster holds: 1000"},
		"HA nodes not in threes": {func(a *plan.Answers) { a.Envs[2].NodeMax = 10 }, "threes"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a := answers()
			tt.mutate(&a)
			if _, err := azure.New(a); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
		})
	}
}

// A region without the load balancer still works for envs without HTTPS.
func TestRegionWithoutGateway(t *testing.T) {
	a := answers()
	a.Region = "japaneast"
	setHTTPS(&a, false)
	if _, err := azure.New(a); err != nil {
		t.Error(err)
	}
}

// Every subnet stays in its env's block, overlaps nothing and meets Azure's sizes.
func TestSubnets(t *testing.T) {
	for bits := azure.LargestBlock; bits <= azure.SmallestBlock; bits++ {
		a := answers()
		for i := range a.Envs {
			a.Envs[i].Bits = bits
		}
		p, err := azure.New(a)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range p.Envs {
			c := e.CIDR
			all := []netip.Prefix{c.Nodes, c.Gateway, c.Database}
			for i, s := range all {
				if !c.Env.Contains(s.Addr()) || s.Bits() <= c.Env.Bits() || s.Masked() != s {
					t.Errorf("%s outside %s", s, c.Env)
				}
				for _, o := range all[i+1:] {
					if s.Overlaps(o) {
						t.Errorf("%s overlaps %s", s, o)
					}
				}
			}
			if c.Gateway.Bits() != 24 || c.Database.Bits() > 28 {
				t.Errorf("/%d: gateway %s must be a /24, database %s at least a /28", bits, c.Gateway, c.Database)
			}
		}
	}
	if small, big := azure.MaxNodes(22), azure.MaxNodes(16); small != 503 || big != 1000 {
		t.Errorf("a /22 holds %d nodes, a /16 %d", small, big)
	}
}

// The suggestion grows with the load, but not past the size where AKS is the limit.
func TestSuggestedBlock(t *testing.T) {
	for nodeMax, want := range map[int]int{6: 22, 60: 22, 66: 21, 900: 21} {
		a := answers()
		a.Envs[2].NodeMax = nodeMax
		p, err := azure.New(a)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Envs[2].CIDR.Env.Bits(); got != want {
			t.Errorf("%d nodes got a /%d, want a /%d", nodeMax, got, want)
		}
	}
}

func TestAllocatable(t *testing.T) {
	// D4as_v5: 4 vCPU, 16 GiB. AKS reserves 140m and 50+20*110 MB, plus 100 MiB for eviction.
	cpu, mem := azure.Allocatable(4, 16, 110)
	if cpu < 3.55 || cpu > 3.57 || mem < 13.1 || mem > 13.3 {
		t.Errorf("allocatable = %.3f vCPU, %.3f GiB", cpu, mem)
	}
	// On a small machine the memory reservation stops at a quarter.
	if _, mem := azure.Allocatable(2, 8, 250); mem < 5.3 || mem > 5.5 {
		t.Errorf("allocatable on 8 GiB with 250 pods = %.3f GiB", mem)
	}
}

func TestRenderComponents(t *testing.T) {
	tests := []struct {
		name     string
		db       plan.Database
		https    bool
		want     []string // substrings expected in the module
		absent   []string
		k8sFiles []string // expected under k8s/prod/
	}{
		{"postgres + https", plan.DatabaseManaged, true,
			[]string{`azurerm_postgresql_flexible_server" "pg"`, "administrator_password_wo ", "azurerm_management_lock", "azurerm_application_load_balancer"},
			[]string{"azurerm_storage_container", "mysql", "administrator_password "}, []string{"gateway.yaml", "app.yaml"}},
		{"cnpg, no https", plan.DatabaseCNPG, false,
			[]string{`node_pool" "postgres"`, "pg-backups", "versioning_enabled = true", "system:serviceaccount:db:pg"},
			[]string{"flexible_server", "application_load_balancer", "random"}, []string{"postgres.yaml"}},
		{"mysql", plan.DatabaseManagedMySQL, false,
			[]string{`azurerm_mysql_flexible_server" "mysql"`, "Microsoft.DBforMySQL/flexibleServers"},
			[]string{"azurerm_storage_container", "postgres"}, nil},
		{"moco", plan.DatabaseMOCO, false,
			[]string{`node_pool" "mysql"`, "mysql-backups", "system:serviceaccount:db:mysql-backup", "base_blob"},
			[]string{"flexible_server", "pg-backups"}, []string{"mysql.yaml"}},
		{"nothing extra", plan.DatabaseNone, false,
			[]string{"local_account_disabled = true", "azurerm_network_watcher_flow_log", `network_policy      = "cilium"`},
			[]string{"flexible_server", "application_load_balancer", "azurerm_storage_container"}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := answers()
			a.Database = tt.db
			setHTTPS(&a, tt.https)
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

// Every placeholder in the manifests is filled in by a command in STEPS.md, from an output that exists.
func TestPlaceholders(t *testing.T) {
	for _, db := range []plan.Database{plan.DatabaseCNPG, plan.DatabaseMOCO} {
		a := answers()
		a.Database = db
		files := render(t, a)
		steps, outputs := string(files["STEPS.md"]), string(files["envs/prod/main.tf"])
		for path, b := range files {
			if !strings.HasPrefix(path, "k8s/") {
				continue
			}
			// What the sed commands leave behind, without the comments.
			out := regexp.MustCompile(`(?m)#.*$`).ReplaceAllString(string(b), "")
			for _, m := range regexp.MustCompile(`s\|(\w+)\|`).FindAllStringSubmatch(steps, -1) {
				out = strings.ReplaceAll(out, m[1], "filled-in")
			}
			if m := regexp.MustCompile(`\w*filled-in|: \w+_ID\b`).FindAllString(out, -1); slices.ContainsFunc(m, func(s string) bool {
				return s != "filled-in" && !strings.HasPrefix(s, ": AZURE_")
			}) {
				t.Errorf("%s: placeholders after STEPS.md: %q", path, m)
			}
		}
		for _, m := range regexp.MustCompile(`envs/prod output (?:-raw )?(\w+)`).FindAllStringSubmatch(steps, -1) {
			if !strings.Contains(outputs, `output "`+m[1]+`"`) {
				t.Errorf("STEPS.md reads output %s, which envs/prod doesn't have", m[1])
			}
		}
	}
}

// Spot nodes are tainted by AKS: the steps must say so, and the system pool must take the add-ons.
func TestSpot(t *testing.T) {
	a := answers()
	files := render(t, a)
	if !strings.Contains(string(files["STEPS.md"]), "app pods in dev need this") || !strings.Contains(string(moduleTF(files)), "only_critical_addons_enabled = !var.node_spot") {
		t.Error("Spot envs need a toleration and an open system pool")
	}
	a.Envs[0].Spot = false
	if strings.Contains(string(render(t, a)["STEPS.md"]), "tolerations:") {
		t.Error("no Spot, no toleration")
	}
}

func TestSteps(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseCNPG
	steps := string(render(t, a)["STEPS.md"])
	for _, title := range []string{"1. One-time bootstrap", "2. Apply each environment", "3. DNS", "4. Cluster access", "5. Public entrypoint", "6. Postgres with CloudNativePG", "7. Verify"} {
		if !strings.Contains(steps, "\n## "+title) {
			t.Errorf("step missing: %q", title)
		}
	}
	for _, want := range []string{"\n## Before you apply a change", "https://github.com/semirm-dev/cplan/releases/latest)", "```sh\ntfdep .\n```"} {
		if !strings.Contains(steps, want) {
			t.Errorf("tfdep section missing: %q", want)
		}
	}
}

// Nothing from the AWS templates these started from, or from GCP, may leak.
func TestNoOtherClouds(t *testing.T) {
	other := regexp.MustCompile(`(?i)\baws|amazon|\beks|\bs3\b|\brds\b|\bebs\b|gp3|pod identity|gcloud|google|gke|cloud sql`)
	for _, db := range []plan.Database{plan.DatabaseNone, plan.DatabaseManaged, plan.DatabaseManagedMySQL, plan.DatabaseCNPG, plan.DatabaseMOCO} {
		a := answers()
		a.Database = db
		for path, b := range render(t, a) {
			if m := other.Find(b); m != nil {
				t.Errorf("%s (%s) mentions %q", path, db, m)
			}
			if bytes.Contains(b, []byte("<no value>")) {
				t.Errorf("%s (%s) has an unset value", path, db)
			}
		}
	}
}

// variants are the answer combinations the Terraform tests render.
var variants = map[string]func(*plan.Answers){
	"ops in prod": func(a *plan.Answers) { a.Ops = "prod" },
	"budget": func(a *plan.Answers) {
		a.Envs[2].Budget, a.Envs[2].AlertEmails = 500, []string{"ops@example.com", "cto@example.com"}
	},
	"managed+https":   func(a *plan.Answers) {},
	"managed-mysql":   func(a *plan.Answers) { a.Database = plan.DatabaseManagedMySQL; setHTTPS(a, false) },
	"cnpg":            func(a *plan.Answers) { a.Database = plan.DatabaseCNPG; setHTTPS(a, false) },
	"moco+https":      func(a *plan.Answers) { a.Database = plan.DatabaseMOCO },
	"minimal":         func(a *plan.Answers) { a.Database = plan.DatabaseNone; setHTTPS(a, false) },
	"https-prod-only": func(a *plan.Answers) { a.Envs[0].HTTPS, a.Envs[1].HTTPS = false, false },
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
// the azurerm provider once, so it's skipped with -short or without terraform.
func TestTerraformValidate(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the azurerm provider")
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
			roots := []string{"envs/dev", "envs/prod"}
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

	p, err := azure.New(a)
	if err != nil {
		t.Fatal(err)
	}

	files, err := azure.Render(p)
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

func TestStepsLists(t *testing.T) {
	for _, tt := range []struct {
		db    plan.Database
		https bool
		want  string
	}{
		{plan.DatabaseNone, false, "the cluster and the NAT IP have"},
		{plan.DatabaseNone, true, "the cluster, the NAT IP and the load balancer's frontend have"},
		{plan.DatabaseManaged, false, "the cluster, the NAT IP and the database have"},
		{plan.DatabaseCNPG, true, "the cluster, the NAT IP, the load balancer's frontend and the backup account have"},
	} {
		a := answers()
		a.Database = tt.db
		setHTTPS(&a, tt.https)
		steps := string(render(t, a)["STEPS.md"])
		if !strings.Contains(steps, tt.want) {
			t.Errorf("%s, https %v: STEPS.md lacks %q", tt.db, tt.https, tt.want)
		}
		if tt.db != plan.DatabaseManaged && !strings.Contains(steps, "keeps its network and cluster in one Terraform state") {
			t.Errorf("%s: state sentence is off", tt.db)
		}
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
	if !bytes.Contains(moduleTF(files), []byte(`role_definition_name = "AcrPull"`)) {
		t.Error("module doesn't let the nodes pull from the shared registry")
	}
	if !bytes.Contains(files["subscriptions.json"], []byte(`"acme-ops"`)) || !bytes.Contains(files["envs/prod/main.tf"], []byte(`local.subscriptions["acme-ops"]`)) {
		t.Error("the ops subscription ID isn't recorded or used for the registry")
	}
	steps := string(files["STEPS.md"])
	if strings.Contains(steps, "kubelet_object_id") {
		t.Error("STEPS.md still grants AcrPull by hand")
	}
	if strings.Index(steps, "az acr create") > strings.Index(steps, "terraform -chdir=envs/dev apply") {
		t.Error("STEPS.md creates the registry after the first env apply needs it")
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
		`local.subscriptions["acme-ops"]`,
		`subject                   = "${var.github_subject}:ref:refs/heads/main"`,
		`replace(var.github_subject, "/@[0-9]+/", "") == "repo:acme/app"`,
		`issuer                    = "https://token.actions.githubusercontent.com"`,
		`role_definition_name = "AcrPush"`,
		`Microsoft.ContainerRegistry/registries/`,
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci/main.tf is missing %s", want)
		}
	}
	if strings.Contains(ci, `"Contributor"`) || strings.Contains(ci, `"Owner"`) {
		t.Error("the CI identity should get the registry only")
	}
	wf := string(files[".github/workflows/app.yaml"])
	for _, want := range []string{"${{ vars.AZURE_CLIENT_ID }}", "az acr login --name ", "id-token: write"} {
		if !strings.Contains(wf, want) {
			t.Errorf("workflow is missing %s", want)
		}
	}
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "terraform -chdir=ci apply") || !strings.Contains(steps, "AZURE_CLIENT_ID") ||
		!strings.Contains(steps, "gh api repos/acme/app/actions/oidc/customization/sub") {
		t.Error("STEPS.md should look up the subject, apply ci/ and say which variables to set")
	}
}

func TestBudget(t *testing.T) {
	a := answers()
	variants["budget"](&a)
	files := render(t, a)
	prod, dev := string(files["envs/prod/main.tf"]), string(files["envs/dev/main.tf"])
	if !strings.Contains(prod, "budget_amount") || !strings.Contains(prod, `"ops@example.com"`) || strings.Contains(dev, "budget_amount") {
		t.Error("only prod should get a budget")
	}
	if !strings.Contains(string(moduleTF(files)), `resource "azurerm_consumption_budget_subscription" "env"`) {
		t.Error("module should have the budget resource")
	}
	if !strings.Contains(string(files["STEPS.md"]), "500") {
		t.Error("STEPS.md should list prod's budget")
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
	if _, err := azure.New(a); err != nil {
		t.Error(err)
	}
	a.Ops = "qa"
	if _, err := azure.New(a); err == nil {
		t.Error("ops env that isn't one of the envs: no error")
	}
}

func TestSubscriptionsJSON(t *testing.T) {
	for _, ops := range []string{"", "prod"} {
		a := answers()
		a.Ops = ops
		if f := render(t, a)["subscriptions.json"]; !json.Valid(f) {
			t.Errorf("ops %q: subscriptions.json isn't JSON:\n%s", ops, f)
		}
	}
}

func TestAppNamespaceBlocksNodeAccess(t *testing.T) {
	app := string(render(t, answers())["k8s/prod/app.yaml"])
	if !strings.Contains(app, "\n    pod-security.kubernetes.io/enforce: baseline ") {
		t.Error("app namespace doesn't enforce the baseline Pod Security level")
	}
}

func TestDatabaseOnlyFromNodes(t *testing.T) {
	files := render(t, answers())
	network := string(files["modules/platform/network.tf"])
	for _, want := range []string{
		`resource "azurerm_subnet_network_security_group_association" "database"`,
		`source_address_prefix      = local.cidr.nodes`,
		`access                     = "Deny"`,
	} {
		if !strings.Contains(network, want) {
			t.Errorf("database subnet: missing %s", want)
		}
	}
	if !strings.Contains(string(files["modules/platform/flexible-server.tf"]), "azurerm_subnet_network_security_group_association.database") {
		t.Error("the server doesn't wait for its subnet's rules")
	}
}

func TestKubectlCIDRs(t *testing.T) {
	a := answers()
	files := render(t, a)
	if main := string(files["envs/prod/main.tf"]); !strings.Contains(main, `kubectl_cidrs      = ["203.0.113.0/24", "198.51.100.7/32"]`) {
		t.Error("prod doesn't limit kubectl to the given ranges")
	}
	if strings.Contains(string(files["STEPS.md"]), "First set `kubectl_cidrs`") {
		t.Error("STEPS.md asks for ranges that are already set")
	}

	// Left empty, the user has to fill it in: the module refuses an empty list.
	a.KubectlCIDRs = nil
	files = render(t, a)
	if main := string(files["envs/prod/main.tf"]); !strings.Contains(main, "kubectl_cidrs      = [] # Required") {
		t.Error("prod should leave kubectl_cidrs to the user")
	}
	if vars := string(files["modules/platform/variables.tf"]); !strings.Contains(vars, "length(var.kubectl_cidrs) > 0") {
		t.Error("the module accepts an empty kubectl_cidrs")
	}
	if !strings.Contains(string(files["STEPS.md"]), "First set `kubectl_cidrs`") {
		t.Error("STEPS.md doesn't say to set kubectl_cidrs")
	}
}
