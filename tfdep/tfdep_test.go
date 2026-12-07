package tfdep_test

import (
	"strings"
	"testing"

	"cplan/tfdep"
)

func check(t *testing.T, src string) []string {
	t.Helper()
	fs, err := tfdep.Check(map[string][]byte{"m/main.tf": []byte(src), "m/README.md": []byte("not hcl {")})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range fs {
		out = append(out, f.String())
	}
	return out
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

const gkeNodes = `resource "google_service_account" "n" {
  account_id = "n"
}

resource "google_artifact_registry_repository_iam_member" "n" {
  repository = "apps"
  role       = "roles/artifactregistry.reader"
  member     = "serviceAccount:${google_service_account.n.email}"
}

resource "google_container_node_pool" "p" {
  node_config {
    service_account = SA
  }
  DEPS
}
`

func pool(sa, deps string) string {
	return strings.NewReplacer("SA", sa, "DEPS", deps).Replace(gkeNodes)
}

func TestRunsAsMissing(t *testing.T) {
	expect(t, check(t, pool("google_service_account.n.email", "")),
		"m/main.tf:11: google_container_node_pool.p runs as google_service_account.n but doesn't wait for google_artifact_registry_repository_iam_member.n; add it to depends_on")
}

func TestRunsAsSatisfied(t *testing.T) {
	expect(t, check(t, pool("google_service_account.n.email", "depends_on = [google_artifact_registry_repository_iam_member.n]")))

	transitive := pool("google_service_account.n.email", "depends_on = [null_resource.x]") + `
resource "null_resource" "x" {
  depends_on = [google_artifact_registry_repository_iam_member.n]
}
`
	expect(t, check(t, transitive))
}

const podRoles = `resource "aws_iam_role" "pod" {
  for_each = toset(["ebs-csi", "cluster-autoscaler"])
  name     = each.key
}

resource "aws_iam_role_policy_attachment" "ebs" {
  role = aws_iam_role.pod[KEY].name
}

resource "aws_iam_role_policy" "ca" {
  role = aws_iam_role.pod["cluster-autoscaler"].name
}

resource "aws_eks_addon" "e" {
  pod_identity_association {
    role_arn = aws_iam_role.pod["ebs-csi"].arn
  }
}
`

func TestRunsAsKeys(t *testing.T) {
	want := "m/main.tf:14: aws_eks_addon.e runs as aws_iam_role.pod but doesn't wait for aws_iam_role_policy_attachment.ebs; add it to depends_on"
	expect(t, check(t, strings.Replace(podRoles, "KEY", `"ebs-csi"`, 1)), want)
	expect(t, check(t, strings.Replace(podRoles, "KEY", `each.key`, 1)), want)
}

func TestRunsAsLocals(t *testing.T) {
	want := "m/main.tf:11: google_container_node_pool.p runs as google_service_account.n but doesn't wait for google_artifact_registry_repository_iam_member.n; add it to depends_on"
	expect(t, check(t, pool("local.sa", "")+`
locals {
  sa = google_service_account.n.email
}
`), want)
	expect(t, check(t, pool("local.a", "")+`
locals {
  a = [local.b, local.c]
  b = google_service_account.n.email
  c = local.c
}
`), want)
}

func TestRunsAsGrantDependsOnConsumer(t *testing.T) {
	expect(t, check(t, `resource "azurerm_user_assigned_identity" "i" {
  name = "i"
}

resource "azurerm_role_assignment" "g" {
  principal_id = azurerm_user_assigned_identity.i.principal_id
  depends_on   = [azurerm_kubernetes_cluster.k]
}

resource "azurerm_kubernetes_cluster" "k" {
  identity {
    identity_ids = [azurerm_user_assigned_identity.i.id]
  }
}
`))
}

func TestNotAConsumer(t *testing.T) {
	expect(t, check(t, `resource "aws_iam_role" "r" {
  name = "r"
}

resource "aws_iam_role_policy_attachment" "g" {
  role = aws_iam_role.r.name
}

resource "aws_eks_pod_identity_association" "a" {
  role_arn = aws_iam_role.r.arn
}
`))
}

func TestParseError(t *testing.T) {
	_, err := tfdep.Check(map[string][]byte{"m/main.tf": []byte(`resource "x" "{{.W}}" {`)})
	if err == nil || !strings.Contains(err.Error(), "m/main.tf") {
		t.Fatalf("want parse error naming m/main.tf, got %v", err)
	}
}

const apis = `resource "google_project_service" "apis" {
  service = "compute.googleapis.com"
}

`

func TestAPIMissing(t *testing.T) {
	expect(t, check(t, apis+`resource "google_compute_network" "v" {
  name = "v"
}
`), "m/main.tf:5: google_compute_network.v doesn't wait for google_project_service; add depends_on = [google_project_service.apis]")
}

func TestAPISatisfied(t *testing.T) {
	expect(t, check(t, apis+`resource "google_compute_network" "v" {
  depends_on = [google_project_service.apis]
}

resource "google_compute_subnetwork" "s" {
  network = google_compute_network.v.id
}
`))
}

func TestAPINoServiceInModule(t *testing.T) {
	expect(t, check(t, `resource "google_compute_network" "v" {
  name = "v"
}
`))
}

func TestAPIOtherProject(t *testing.T) {
	src := `resource "google_project_service" "service" {
  project = var.service_project
  service = "container.googleapis.com"
}

resource "google_compute_network" "host" {
  name = "v"
}

resource "google_compute_network" "env" {
  project = var.service_project
}
`
	expect(t, check(t, src), "m/main.tf:10: google_compute_network.env doesn't wait for google_project_service; add depends_on = [google_project_service.service]")
}
