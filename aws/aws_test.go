package aws_test

import (
	"bytes"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"cplan/aws"
	"cplan/plan"
	"cplan/tfdep"
)

func answers() plan.Answers {
	return plan.Answers{
		Prefix: "acme",
		Region: "eu-west-1",
		Envs: []plan.EnvAnswer{
			{Machines: "t3a", Name: "dev", PeakPods: 20, Spot: true, HTTPS: true},
			{Machines: "m6a", Name: "stg", HA: true, PeakPods: 50, HTTPS: true},
			{Machines: "m6a", Name: "prod", HA: true, Prod: true, PeakPods: 100, HTTPS: true},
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
	p, err := aws.New(answers())
	if err != nil {
		t.Fatal(err)
	}

	dev, prod := p.Envs[0], p.Envs[2]
	if dev.Zones() != 1 || prod.Zones() != 3 || prod.NodeMin%3 != 0 || prod.NodeMax%3 != 0 {
		t.Errorf("zones %d, %d; prod nodes %d-%d", dev.Zones(), prod.Zones(), prod.NodeMin, prod.NodeMax)
	}
	if dev.Account != "acme-dev" || dev.Hostname != "app.dev.example.com" || prod.Hostname != "app.example.com" {
		t.Errorf("account %s, hostnames %s, %s", dev.Account, dev.Hostname, prod.Hostname)
	}
	if !strings.HasPrefix(prod.MachineType, "m6a.") || prod.DB.Instances != 3 || dev.DB.Instances != 1 {
		t.Errorf("prod machine %s, db instances %d, %d", prod.MachineType, dev.DB.Instances, prod.DB.Instances)
	}
	// Spot can fall back to other types of the same size; regular nodes run exactly one type.
	size := dev.MachineType[strings.Index(dev.MachineType, "."):]
	if types := dev.InstanceTypes(); len(types) < 3 || types[0] != dev.MachineType || !strings.HasSuffix(types[2], size) {
		t.Errorf("spot types = %v", types)
	}
	if types := prod.InstanceTypes(); len(types) != 1 || types[0] != prod.MachineType {
		t.Errorf("prod types = %v", types)
	}
}

func TestNewRejects(t *testing.T) {
	tests := map[string]struct {
		mutate func(*plan.Answers)
		want   string
	}{
		"unknown region":         {func(a *plan.Answers) { a.Region = "europe-west1" }, "not an AWS region"},
		"region with two zones":  {func(a *plan.Answers) { a.Region = "us-west-1" }, "two zones"},
		"GCP machine family":     {func(a *plan.Answers) { a.Envs[0].Machines = "e2-standard" }, "machine family"},
		"max pods":               {func(a *plan.Answers) { a.Envs[0].MaxPods = 64 }, "EKS"},
		"ops env":                {func(a *plan.Answers) { a.Envs[0].Name = "ops" }, "ops"},
		"net env with sharing":   {func(a *plan.Answers) { a.Envs[0].Name, a.SharedVPC = "net", true }, "net"},
		"two prods on one host":  {func(a *plan.Answers) { a.Envs[1].Prod = true }, "app.example.com"},
		"services range in use":  {func(a *plan.Answers) { a.Reserved = []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")} }, "172.20.0.0/16"},
		"block over a /16":       {func(a *plan.Answers) { a.Envs[0].Bits = 15 }, "/16 to /19"},
		"env too big for a /16":  {func(a *plan.Answers) { a.Envs[2].PeakPods, a.PodSize = 20000, plan.PodLarge }, "one cluster holds"},
		"block too small":        {func(a *plan.Answers) { a.Envs[2].Bits, a.Envs[2].NodeMax = 19, 60 }, "holds 42 nodes"},
		"one zone, small block":  {func(a *plan.Answers) { a.Envs[0].Bits, a.Envs[0].NodeMax = 19, 14 }, "holds 14 nodes"},
		"HA nodes not in threes": {func(a *plan.Answers) { a.Envs[2].NodeMax = 10 }, "threes"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			a := answers()
			tt.mutate(&a)
			if _, err := aws.New(a); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
		})
	}
}

// Every subnet stays in its env's block, overlaps nothing and meets AWS's minimum sizes,
// and each zone's private subnet holds the nodes it runs at peak.
func TestSubnets(t *testing.T) {
	for _, bits := range []int{16, 17, 18, 19} {
		a := answers()
		a.Database = plan.DatabaseCNPG
		for i := range a.Envs {
			a.Envs[i].Bits = bits
		}
		p, err := aws.New(a)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range p.Envs {
			c := e.CIDR
			var all []netip.Prefix
			for i := range 3 {
				all = append(all, c.Private[i], c.Public[i], c.Database[i], c.ControlPlane[i])
				if !c.PublicAll.Contains(c.Public[i].Addr()) || !c.DatabaseAll.Contains(c.Database[i].Addr()) || !c.ControlPlaneAll.Contains(c.ControlPlane[i].Addr()) {
					t.Errorf("/%d: zone %d subnets outside their group: %+v", bits, i, c)
				}
				// An ALB needs a /27 or bigger, the EKS control plane 16 IPs.
				if c.Public[i].Bits() > 27 || c.ControlPlane[i].Bits() > 28 {
					t.Errorf("/%d: public %s or control plane %s too small", bits, c.Public[i], c.ControlPlane[i])
				}
			}
			for i, s := range all {
				if !c.Env.Contains(s.Addr()) || s.Bits() <= c.Env.Bits() {
					t.Errorf("%s outside %s", s, c.Env)
				}
				for _, o := range all[i+1:] {
					if s.Overlaps(o) {
						t.Errorf("%s overlaps %s", s, o)
					}
				}
			}
		}
	}
	if one, three := aws.MaxNodes(19, false), aws.MaxNodes(19, true); one != 14 || three != 42 {
		t.Errorf("a /19 holds %d nodes in one zone, %d in three", one, three)
	}
}

// Pod prefixes come only from the reserved 15/16 of a private subnet, so that part has to hold
// 8 of them for every node MaxNodes promises, and the rest the nodes' own addresses.
func TestPodReservations(t *testing.T) {
	for bits := aws.LargestBlock; bits <= aws.SmallestBlock; bits++ {
		nodes, subnet := aws.MaxNodes(bits, false), 1<<(30-bits)
		if prefixes := subnet*15/16/16 - 1; nodes*8 > prefixes { // AWS keeps the subnet's last IP, which spoils a prefix
			t.Errorf("/%d: %d nodes need %d prefixes, %d are reserved", bits, nodes, nodes*8, prefixes)
		}
		if own := subnet/16 - 4; nodes*4 > own {
			t.Errorf("/%d: %d nodes share %d addresses of their own", bits, nodes, own)
		}
	}

	for shared, path := range map[bool]string{false: "modules/platform/network.tf", true: "modules/shared-vpc/main.tf"} {
		a := answers()
		a.SharedVPC = shared
		files := render(t, a)
		if !strings.Contains(string(files[path]), `resource "aws_ec2_subnet_cidr_reservation" "pods"`) {
			t.Errorf("%s doesn't reserve pod prefixes", path)
		}
		if nodes := string(files["modules/platform/nodes.tf"]); strings.Contains(nodes, "aws_ec2_subnet_cidr_reservation.pods") == shared {
			t.Errorf("shared=%v: nodes must wait for the reservation only when it's in the same module", shared)
		}
	}
}

// Spot nodes are tainted, so what must stay up lands on the on-demand system nodes. They take
// IPs too, but don't change the suggested block: that would move an existing plan's network.
func TestSpotSystemNodes(t *testing.T) {
	a := answers()
	a.Envs[0].Spot = true
	files := render(t, a)
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "app pods in dev need this") || !strings.Contains(steps, "key: spot") {
		t.Error("STEPS.md doesn't give the Spot toleration")
	}
	for _, want := range []string{`resource "aws_eks_node_group" "system"`, `key    = "spot"`, "depends_on = [aws_eks_node_group.app, aws_eks_node_group.system]"} {
		if !strings.Contains(string(moduleTF(files)), want) {
			t.Errorf("module missing %s", want)
		}
	}

	_, _, system, spotUpgrade, err := aws.PeakNodes(a, a.Envs[0])
	if err != nil {
		t.Fatal(err)
	}
	spot, err := aws.Blocks(a)
	if err != nil {
		t.Fatal(err)
	}

	a.Envs[0].Spot = false
	if strings.Contains(string(render(t, a)["STEPS.md"]), "tolerations:") {
		t.Error("no Spot, no toleration")
	}
	_, _, none, upgrade, err := aws.PeakNodes(a, a.Envs[0])
	if err != nil {
		t.Fatal(err)
	}
	if system != 1 || none != 0 || spotUpgrade <= upgrade {
		t.Errorf("system nodes %d with Spot, %d without; upgrades +%d, +%d", system, none, spotUpgrade, upgrade)
	}
	regular, err := aws.Blocks(a)
	if err != nil {
		t.Fatal(err)
	}
	if spot[0] != regular[0] {
		t.Errorf("Spot moved dev from %s to %s", regular[0], spot[0])
	}
}

func TestAllocatable(t *testing.T) {
	// m6a.xlarge: 4 vCPU, 16 GiB. EKS reserves 80m and 255+11*110 MiB, plus 100 MiB for eviction.
	cpu, mem := aws.Allocatable(4, 16)
	if cpu < 3.6 || cpu > 3.63 || mem < 13.9 || mem > 14.0 {
		t.Errorf("allocatable = %.3f vCPU, %.3f GiB", cpu, mem)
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
		{"rds + https", plan.DatabaseManaged, true,
			[]string{`aws_db_instance" "pg"`, "manage_master_user_password", "aws_acm_certificate", "deletion_protection", "lbc"},
			[]string{"pg_backups", "mysql"}, []string{"gateway.yaml", "app.yaml"}},
		{"cnpg, no https", plan.DatabaseCNPG, false,
			[]string{`aws_eks_node_group" "postgres"`, "pg_backups", "noncurrent_version_expiration", "s3:DeleteObject"},
			[]string{"aws_db_instance", "aws_acm_certificate", "lbc"}, []string{"postgres.yaml"}},
		{"rds mysql", plan.DatabaseManagedMySQL, false,
			[]string{`aws_db_instance" "mysql"`, "require_secure_transport"},
			[]string{"mysql_backups", `aws_db_instance" "pg"`}, nil},
		{"moco", plan.DatabaseMOCO, false,
			[]string{`aws_eks_node_group" "mysql"`, "mysql_backups"},
			[]string{"aws_db_instance", "s3:DeleteObject", "pg_backups"}, []string{"mysql.yaml"}},
		{"nothing extra", plan.DatabaseNone, false,
			[]string{"aws_kms_key", `http_tokens                 = "required"`, "enableNetworkPolicy"},
			[]string{"aws_db_instance", "aws_acm_certificate", "_backups"}, nil},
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

// With Shared VPC the network account owns the network and each env's subnets go to that
// env's account only; env accounts can't read subnet tags, so nothing may depend on them.
func TestSharedVPC(t *testing.T) {
	a := answers()
	a.SharedVPC = true
	files := render(t, a)

	network, shared, module := string(files["network/main.tf"]), string(files["modules/shared-vpc/main.tf"]), string(moduleTF(files))
	for _, s := range []string{`profile = "acme-net"`, "account_id = data.aws_caller_identity.dev.account_id", "account_id = data.aws_caller_identity.prod.account_id"} {
		if !strings.Contains(network, s) {
			t.Errorf("network/main.tf missing %s", s)
		}
	}
	if !strings.Contains(shared, "aws_ram_principal_association") || !regexp.MustCompile(`allow_external_principals\s+= false`).MatchString(shared) {
		t.Error("subnets aren't shared inside the organization only")
	}
	if strings.Contains(module, `resource "aws_vpc"`) || !strings.Contains(module, `data "aws_subnet" "private"`) {
		t.Error("the env module should look subnets up, not create them")
	}
	if !strings.Contains(string(files["k8s/prod/gateway.yaml"]), "loadBalancerSubnets: ALB_SUBNETS") {
		t.Error("the Gateway needs explicit subnets with Shared VPC")
	}
	steps := string(files["STEPS.md"])
	for _, s := range []string{"enable-sharing-with-aws-organization", "ALB_SUBNETS", "terraform -chdir=network output"} {
		if !strings.Contains(steps, s) {
			t.Errorf("STEPS.md missing %s", s)
		}
	}
	if strings.Index(steps, "terraform -chdir=network apply") > strings.Index(steps, "terraform -chdir=envs/dev apply") {
		t.Error("the network account must be applied first")
	}

	a.SharedVPC = false
	if gw := string(render(t, a)["k8s/prod/gateway.yaml"]); strings.Contains(gw, "ALB_SUBNETS") {
		t.Error("without Shared VPC the controller finds subnets itself")
	}
}

func TestSteps(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseCNPG
	steps := string(render(t, a)["STEPS.md"])
	for _, title := range []string{"1. One-time bootstrap", "2. Apply each environment", "3. Certificates", "4. Cluster access and add-ons", "5. Public entrypoint", "6. Postgres with CloudNativePG", "7. Verify"} {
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

func TestStepsBackupBuckets(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseCNPG
	if steps := string(render(t, a)["STEPS.md"]); !strings.Contains(steps, "`acme-<env>-pg-backups`") {
		t.Error("STEPS.md should say the backup buckets need free names")
	}
}

// STEPS.md must name the file that really sets the flow logs bucket.
func TestStepsFlowLogsFile(t *testing.T) {
	for shared, path := range map[bool]string{false: "modules/platform/network.tf", true: "modules/shared-vpc/main.tf"} {
		a := answers()
		a.SharedVPC = shared
		files := render(t, a)
		if !strings.Contains(string(files["STEPS.md"]), "-flow-logs`: set in `"+path+"`") || !strings.Contains(string(files[path]), `-flow-logs"`) {
			t.Errorf("shared=%v: STEPS.md should point to %s for the flow logs bucket", shared, path)
		}
	}
}

// Nothing Google-specific may leak from the gcp templates these started from.
func TestNoGCPLeftovers(t *testing.T) {
	gcp := regexp.MustCompile(`(?i)gcloud|google|gke|gcs\b|cloud sql|pd-ssd|googleapis|workload identity`)
	for _, db := range []plan.Database{plan.DatabaseNone, plan.DatabaseManaged, plan.DatabaseManagedMySQL, plan.DatabaseCNPG, plan.DatabaseMOCO} {
		for _, shared := range []bool{false, true} {
			a := answers()
			a.Database, a.SharedVPC = db, shared
			for path, b := range render(t, a) {
				if m := gcp.Find(b); m != nil {
					t.Errorf("%s (%s, shared %v) mentions %q", path, db, shared, m)
				}
				if bytes.Contains(b, []byte("<no value>")) {
					t.Errorf("%s (%s) has an unset value", path, db)
				}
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
	"rds+https":       func(a *plan.Answers) {},
	"rds-mysql":       func(a *plan.Answers) { a.Database = plan.DatabaseManagedMySQL; setHTTPS(a, false) },
	"cnpg":            func(a *plan.Answers) { a.Database = plan.DatabaseCNPG; setHTTPS(a, false) },
	"moco+https":      func(a *plan.Answers) { a.Database = plan.DatabaseMOCO },
	"minimal":         func(a *plan.Answers) { a.Database = plan.DatabaseNone; setHTTPS(a, false) },
	"https-prod-only": func(a *plan.Answers) { a.Envs[0].HTTPS, a.Envs[1].HTTPS = false, false },
	"shared":          func(a *plan.Answers) { a.SharedVPC = true },
	"shared-minimal":  func(a *plan.Answers) { a.Database, a.SharedVPC = plan.DatabaseNone, true; setHTTPS(a, false) },
	"shared-moco":     func(a *plan.Answers) { a.Database, a.SharedVPC = plan.DatabaseMOCO, true },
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
// the aws provider once, so it's skipped with -short or without terraform.
func TestTerraformValidate(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the aws provider")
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
			if a.SharedVPC {
				roots = append(roots, "network")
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

	p, err := aws.New(a)
	if err != nil {
		t.Fatal(err)
	}

	files, err := aws.Render(p)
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

// The machine type check has to look at the zones network.tf.tmpl picks.
func TestStepsMachineTypeZones(t *testing.T) {
	a := answers()
	a.Database = plan.DatabaseNone
	files := render(t, a)
	steps, module := string(files["STEPS.md"]), string(moduleTF(files))
	for _, zone := range []string{"use1-az3", "cac1-az3"} {
		if !strings.Contains(steps, zone) || !strings.Contains(module, zone) {
			t.Errorf("%s isn't left out in both STEPS.md and the module", zone)
		}
	}
	if !strings.Contains(steps, "for P in acme-dev acme-stg acme-prod; do") {
		t.Error("machine types aren't checked in each env account")
	}
	if !strings.Contains(steps, "keeps its network and cluster in one Terraform state") {
		t.Error("state sentence is off without a database")
	}

	a.SharedVPC = true
	if steps := string(render(t, a)["STEPS.md"]); !strings.Contains(steps, "for P in acme-net; do") {
		t.Error("with Shared VPC the network account picks the zones")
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

func TestRegistryCreatedAtBootstrap(t *testing.T) {
	steps := string(render(t, answers())["STEPS.md"])
	if i := strings.Index(steps, "aws ecr create-repository"); i < 0 || i > strings.Index(steps, "## 2. Apply each environment") {
		t.Error("STEPS.md doesn't create the registry during bootstrap, before the envs")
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
		`profile = "acme-ops"`,
		`values   = ["${var.github_subject}:ref:refs/heads/main"]`,
		`replace(var.github_subject, "/@[0-9]+/", "") == "repo:acme/app"`,
		`values   = ["acme/app/.github/workflows/app.yaml@refs/heads/main"]`,
		`values   = ["sts.amazonaws.com"]`,
		`test     = "StringEquals"`,
		`:repository/apps/*"`,
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci/main.tf is missing %s", want)
		}
	}
	if strings.Contains(ci, "StringLike") || strings.Contains(ci, `"ecr:*"`) {
		t.Error("the trust must match exactly, and the role may only push to ECR")
	}
	wf := string(files[".github/workflows/app.yaml"])
	for _, want := range []string{"${{ vars.AWS_ROLE_ARN }}", "aws-region: eu-west-1", "apps/web", "id-token: write"} {
		if !strings.Contains(wf, want) {
			t.Errorf("workflow is missing %s", want)
		}
	}
	if steps := string(files["STEPS.md"]); !strings.Contains(steps, "terraform -chdir=ci apply") || !strings.Contains(steps, "AWS_ROLE_ARN") ||
		!strings.Contains(steps, "gh api repos/acme/app/actions/oidc/customization/sub") {
		t.Error("STEPS.md should look up the subject, apply ci/ and say which variable to set")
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
	if !strings.Contains(string(moduleTF(files)), `resource "aws_budgets_budget" "env"`) {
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
	if _, err := aws.New(a); err != nil {
		t.Error(err)
	}
	a.Ops = "qa"
	if _, err := aws.New(a); err == nil {
		t.Error("ops env that isn't one of the envs: no error")
	}
}

func TestAppNamespaceBlocksNodeAccess(t *testing.T) {
	app := string(render(t, answers())["k8s/prod/app.yaml"])
	if !strings.Contains(app, "\n    pod-security.kubernetes.io/enforce: baseline ") {
		t.Error("app namespace doesn't enforce the baseline Pod Security level")
	}
}

func TestKubectlCIDRsHaveNoDefault(t *testing.T) {
	if vars := string(render(t, answers())["modules/platform/variables.tf"]); strings.Contains(vars, "0.0.0.0/0") {
		t.Error("kubectl_cidrs lets every IP in by default")
	}
}

// Everything on a node can use the node's role, so only the CNI's own pods may change network interfaces.
func TestCNIHasItsOwnRole(t *testing.T) {
	files := render(t, answers())
	if strings.Contains(string(files["modules/platform/nodes.tf"]), "AmazonEKS_CNI_Policy") {
		t.Error("the node role has the CNI policy")
	}
	if !strings.Contains(string(files["modules/platform/addons.tf"]), `service_account = "aws-node"`) {
		t.Error("the CNI add-on has no role of its own")
	}
}

// An env can be destroyed and rebuilt more than once.
func TestRebuild(t *testing.T) {
	files := render(t, answers())
	if strings.Contains(string(files["modules/platform/eks.tf"]), "prevent_destroy") {
		t.Error("the KMS key blocks terraform destroy")
	}
	rds := string(files["modules/platform/rds.tf"])
	if !strings.Contains(rds, "-final-${random_id.") {
		t.Error("the final snapshot's name is taken after the first teardown")
	}
	if !strings.Contains(rds, `name_prefix = "${var.env}-pg-"`+"\n  description") {
		t.Error("the security group's name clashes when it's replaced")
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
