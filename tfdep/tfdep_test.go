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

const gkeKey = `data "google_kms_crypto_key" "k" {
  name     = "k"
  key_ring = "r"
}

resource "google_kms_crypto_key_iam_member" "k" {
  crypto_key_id = data.google_kms_crypto_key.k.id
  member        = "serviceAccount:service-1@container-engine-robot.iam.gserviceaccount.com"
}

resource "google_container_cluster" "c" {
  database_encryption {
    key_name = data.google_kms_crypto_key.k.id
  }
  DEPS
}
`

func TestUsesKey(t *testing.T) {
	expect(t, check(t, strings.Replace(gkeKey, "DEPS", "", 1)),
		"m/main.tf:11: google_container_cluster.c uses key data.google_kms_crypto_key.k but doesn't wait for google_kms_crypto_key_iam_member.k; add it to depends_on")
	expect(t, check(t, strings.Replace(gkeKey, "DEPS", "depends_on = [google_kms_crypto_key_iam_member.k]", 1)))
}

// nested writes the attribute at path, e.g. "a.b.c", inside a resource body.
func nested(path, value string) string {
	parts := strings.Split(path, ".")
	var open, end string
	for _, p := range parts[:len(parts)-1] {
		open += p + " {\n"
		end += "}\n"
	}
	return open + parts[len(parts)-1] + " = " + value + "\n" + end
}

// waitCase is a consumer field that must wait for a grant on what it references.
type waitCase struct{ typ, path, verb, target, value, grant, grantID string }

const (
	gcpSA    = "google_service_account"
	awsRole  = "aws_iam_role"
	azureUAI = "azurerm_user_assigned_identity"
	key      = "data.google_kms_crypto_key"

	gcpGrant   = `resource "google_project_iam_member" "g" { member = "serviceAccount:${google_service_account.i.email}" }`
	awsGrant   = `resource "aws_iam_role_policy_attachment" "g" { role = aws_iam_role.i.name }`
	azureGrant = `resource "azurerm_role_assignment" "g" { principal_id = azurerm_user_assigned_identity.i.principal_id }`
	keyGrant   = `resource "google_kms_crypto_key_iam_member" "g" { crypto_key_id = data.google_kms_crypto_key.i.id }`
)

func runsAs(typ, path string) waitCase {
	switch {
	case strings.HasPrefix(typ, "google_"):
		return waitCase{typ, path, "runs as", gcpSA, gcpSA + ".i.email", gcpGrant, "google_project_iam_member.g"}
	case strings.HasPrefix(typ, "aws_"):
		return waitCase{typ, path, "runs as", awsRole, awsRole + ".i.arn", awsGrant, "aws_iam_role_policy_attachment.g"}
	}
	return waitCase{typ, path, "runs as", azureUAI, "[" + azureUAI + ".i.id]", azureGrant, "azurerm_role_assignment.g"}
}

func usesKey(typ, path string) waitCase {
	return waitCase{typ, path, "uses key", key, key + ".i.id", keyGrant, "google_kms_crypto_key_iam_member.g"}
}

func TestWaits(t *testing.T) {
	cases := []waitCase{
		runsAs("google_container_node_pool", "node_config.service_account"),
		runsAs("google_container_cluster", "node_config.service_account"),
		runsAs("google_container_cluster", "cluster_autoscaling.auto_provisioning_defaults.service_account"),
		runsAs("google_cloud_run_v2_service", "template.service_account"),
		runsAs("google_cloud_run_v2_job", "template.template.service_account"),
		runsAs("google_cloudfunctions2_function", "service_config.service_account_email"),
		runsAs("google_compute_instance", "service_account.email"),
		runsAs("google_compute_instance_template", "service_account.email"),
		runsAs("google_compute_region_instance_template", "service_account.email"),
		runsAs("aws_eks_node_group", "node_role_arn"),
		runsAs("aws_eks_cluster", "role_arn"),
		runsAs("aws_eks_addon", "pod_identity_association.role_arn"),
		runsAs("aws_eks_addon", "service_account_role_arn"),
		runsAs("aws_eks_fargate_profile", "pod_execution_role_arn"),
		runsAs("aws_lambda_function", "role"),
		runsAs("aws_db_instance", "monitoring_role_arn"),
		runsAs("azurerm_kubernetes_cluster", "identity.identity_ids"),
		runsAs("azurerm_kubernetes_cluster", "kubelet_identity.user_assigned_identity_id"),
		runsAs("azurerm_container_app", "identity.identity_ids"),
		runsAs("azurerm_container_app", "registry.identity"),
		runsAs("azurerm_postgresql_flexible_server", "identity.identity_ids"),

		// other grant shapes
		{"google_container_node_pool", "node_config.service_account", "runs as", gcpSA, gcpSA + ".i.email",
			`resource "google_project_iam_binding" "g" { members = ["serviceAccount:${google_service_account.i.email}"] }`, "google_project_iam_binding.g"},
		{"aws_eks_node_group", "node_role_arn", "runs as", awsRole, awsRole + ".i.arn",
			`resource "aws_iam_role_policy" "g" { role = aws_iam_role.i.id }`, "aws_iam_role_policy.g"},
		{"aws_eks_node_group", "node_role_arn", "runs as", awsRole, awsRole + ".i.arn",
			`resource "aws_iam_policy_attachment" "g" { roles = [aws_iam_role.i.name] }`, "aws_iam_policy_attachment.g"},
		{"azurerm_postgresql_flexible_server", "identity.identity_ids", "runs as", azureUAI, "[" + azureUAI + ".i.id]",
			`resource "azurerm_key_vault_access_policy" "g" { object_id = azurerm_user_assigned_identity.i.principal_id }`, "azurerm_key_vault_access_policy.g"},
		{"google_sql_database_instance", "encryption_key_name", "uses key", key, key + ".i.id",
			`resource "google_kms_crypto_key_iam_binding" "g" { crypto_key_id = data.google_kms_crypto_key.i.id }`, "google_kms_crypto_key_iam_binding.g"},
		{"google_storage_bucket", "encryption.default_kms_key_name", "uses key", "google_kms_crypto_key", "google_kms_crypto_key.i.id",
			`resource "google_kms_crypto_key_iam_member" "g" { crypto_key_id = google_kms_crypto_key.i.id }`, "google_kms_crypto_key_iam_member.g"},

		usesKey("google_container_cluster", "database_encryption.key_name"),
		usesKey("google_container_cluster", "node_config.boot_disk_kms_key"),
		usesKey("google_container_node_pool", "node_config.boot_disk_kms_key"),
		usesKey("google_sql_database_instance", "encryption_key_name"),
		usesKey("google_storage_bucket", "encryption.default_kms_key_name"),
		usesKey("google_pubsub_topic", "kms_key_name"),
		usesKey("google_artifact_registry_repository", "kms_key_name"),
		usesKey("google_bigquery_dataset", "default_encryption_configuration.kms_key_name"),
		usesKey("google_compute_disk", "disk_encryption_key.kms_key_self_link"),
	}
	for _, c := range cases {
		t.Run(c.typ+"/"+c.path+"/"+c.grantID, func(t *testing.T) {
			src := func(deps string) string {
				kind := "resource"
				target := c.target
				if strings.HasPrefix(target, "data.") {
					kind, target = "data", strings.TrimPrefix(target, "data.")
				}
				return `resource "` + c.typ + `" "c" {` + "\n" + nested(c.path, c.value) + deps + "}\n" +
					kind + ` "` + target + `" "i" {}` + "\n" + c.grant + "\n"
			}
			expect(t, check(t, src("")),
				"m/main.tf:1: "+c.typ+".c "+c.verb+" "+c.target+".i but doesn't wait for "+c.grantID+"; add it to depends_on")
			expect(t, check(t, src("depends_on = ["+c.grantID+"]\n")))
		})
	}
}

func TestKeyGrantOnOtherKey(t *testing.T) {
	expect(t, check(t, `resource "google_storage_bucket" "c" {
  encryption {
    default_kms_key_name = google_kms_crypto_key.a.id
  }
}

resource "google_kms_crypto_key_iam_member" "g" {
  crypto_key_id = google_kms_crypto_key.b.id
}
`))
}

func TestDataKeyed(t *testing.T) {
	src := `resource "google_pubsub_topic" "c" {
  kms_key_name = data.google_kms_crypto_key.k["KEY"].id
}

resource "google_kms_crypto_key_iam_member" "g" {
  crypto_key_id = data.google_kms_crypto_key.k["a"].id
}
`
	expect(t, check(t, strings.Replace(src, "KEY", "b", 1)))
	expect(t, check(t, strings.Replace(src, "KEY", "a", 1)),
		"m/main.tf:1: google_pubsub_topic.c uses key data.google_kms_crypto_key.k but doesn't wait for google_kms_crypto_key_iam_member.g; add it to depends_on")
}
