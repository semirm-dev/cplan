// Package tfdep finds Terraform resources that start before the IAM grants they
// run with exist. Terraform orders resources by references and depends_on only,
// so a node pool that references its service account but not the account's grants
// can come up before it may pull images. It reads the code, nothing else.
package tfdep

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Finding is one resource that doesn't wait for something it needs.
type Finding struct {
	File string
	Line int
	Msg  string
}

func (f Finding) String() string { return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Msg) }

// identities are what a resource runs as.
var identities = map[string]bool{
	"google_service_account":         true,
	"aws_iam_role":                   true,
	"azurerm_user_assigned_identity": true,
}

// consumers run as an identity from the moment they're created, through these fields
// (nested block names, then the attribute).
var consumers = map[string][]string{
	"google_container_node_pool":              {"node_config.service_account"},
	"google_container_cluster":                {"node_config.service_account", "cluster_autoscaling.auto_provisioning_defaults.service_account"},
	"google_cloud_run_v2_service":             {"template.service_account"},
	"google_cloud_run_v2_job":                 {"template.template.service_account"},
	"google_cloudfunctions2_function":         {"service_config.service_account_email"},
	"google_compute_instance":                 {"service_account.email"},
	"google_compute_instance_template":        {"service_account.email"},
	"google_compute_region_instance_template": {"service_account.email"},
	"aws_eks_node_group":                      {"node_role_arn"},
	"aws_eks_cluster":                         {"role_arn"},
	"aws_eks_addon":                           {"pod_identity_association.role_arn", "service_account_role_arn"},
	"aws_eks_fargate_profile":                 {"pod_execution_role_arn"},
	"aws_lambda_function":                     {"role"},
	"aws_db_instance":                         {"monitoring_role_arn"},
	"azurerm_kubernetes_cluster":              {"identity.identity_ids", "kubelet_identity.user_assigned_identity_id"},
	"azurerm_container_app":                   {"identity.identity_ids", "registry.identity"},
	"azurerm_postgresql_flexible_server":      {"identity.identity_ids"},
}

// keyUsers encrypt with a KMS key from the moment they're created, through these
// fields, as a service agent that only a grant on the key lets in.
var keyUsers = map[string][]string{
	"google_container_cluster":            {"database_encryption.key_name", "node_config.boot_disk_kms_key"},
	"google_container_node_pool":          {"node_config.boot_disk_kms_key"},
	"google_sql_database_instance":        {"encryption_key_name"},
	"google_storage_bucket":               {"encryption.default_kms_key_name"},
	"google_pubsub_topic":                 {"kms_key_name"},
	"google_artifact_registry_repository": {"kms_key_name"},
	"google_bigquery_dataset":             {"default_encryption_configuration.kms_key_name"},
	"google_compute_disk":                 {"disk_encryption_key.kms_key_self_link"},
}

// grantField is the field of a grant that names the identity it grants to, or "".
func grantField(typ string) string {
	switch {
	case strings.HasPrefix(typ, "google_") && strings.HasSuffix(typ, "_iam_member"):
		return "member"
	case strings.HasPrefix(typ, "google_") && strings.HasSuffix(typ, "_iam_binding"):
		return "members"
	case typ == "aws_iam_role_policy_attachment", typ == "aws_iam_role_policy":
		return "role"
	case typ == "aws_iam_policy_attachment":
		return "roles"
	case typ == "azurerm_role_assignment":
		return "principal_id"
	case typ == "azurerm_key_vault_access_policy":
		return "object_id"
	}
	return ""
}

// ref points at a resource; key is a literal for_each/count key, "" when there is
// none or it's computed, which matches any key.
type ref struct{ typ, name, key string }

func (r ref) id() string { return r.typ + "." + r.name }

type resource struct {
	typ, name string
	file      string
	line      int
	project   string // source text of its project field, "" for the provider's project
	body      *hclsyntax.Body
	edges     []string // ids of resources it references or depends on
}

func (r *resource) id() string { return r.typ + "." + r.name }

type module struct {
	resources map[string]*resource
	locals    map[string]hclsyntax.Expression
	reach     map[string]map[string]bool
}

// Check reads the .tf files among files (path to contents) and returns what's
// missing a depends_on. Each folder is one module; references across modules
// aren't followed.
func Check(files map[string][]byte) ([]Finding, error) {
	dirs := map[string][]string{}
	for path := range files {
		if strings.HasSuffix(path, ".tf") {
			dirs[filepath.Dir(path)] = append(dirs[filepath.Dir(path)], path)
		}
	}

	var out []Finding
	for _, paths := range dirs {
		sort.Strings(paths)
		m := &module{resources: map[string]*resource{}, locals: map[string]hclsyntax.Expression{}, reach: map[string]map[string]bool{}}
		for _, path := range paths {
			f, diags := hclsyntax.ParseConfig(files[path], path, hcl.InitialPos)
			if diags.HasErrors() {
				return nil, diags
			}
			for _, b := range f.Body.(*hclsyntax.Body).Blocks {
				switch {
				case b.Type == "resource" && len(b.Labels) == 2:
					r := &resource{typ: b.Labels[0], name: b.Labels[1], file: path, line: b.DefRange().Start.Line, body: b.Body}
					if a, ok := b.Body.Attributes["project"]; ok {
						r.project = string(a.Expr.Range().SliceBytes(files[path]))
					}
					m.resources[r.id()] = r
				case b.Type == "locals":
					for name, a := range b.Body.Attributes {
						m.locals[name] = a.Expr
					}
				}
			}
		}
		for _, r := range m.resources {
			for _, x := range m.bodyRefs(r.body) {
				r.edges = append(r.edges, x.id())
			}
		}
		out = append(out, m.runsAs()...)
		out = append(out, m.apis()...)
	}

	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Msg < b.Msg
	})
	return out, nil
}

func (m *module) runsAs() []Finding {
	var grants []*resource
	for _, r := range m.resources {
		if grantField(r.typ) != "" {
			grants = append(grants, r)
		}
	}
	sort.Slice(grants, func(i, j int) bool { return grants[i].id() < grants[j].id() })

	var out []Finding
	for _, c := range m.resources {
		for _, path := range consumers[c.typ] {
			for _, ident := range m.fieldRefs(c.body, path) {
				if !identities[ident.typ] {
					continue
				}
				out = append(out, m.unwaited(c, "runs as", ident, grants, grantField)...)
			}
		}
		for _, path := range keyUsers[c.typ] {
			for _, key := range m.fieldRefs(c.body, path) {
				out = append(out, m.unwaited(c, "uses key", key, grants, func(string) string { return "crypto_key_id" })...)
			}
		}
	}
	return dedupe(out)
}

// unwaited flags the grants on target, found through each grant's field, that c doesn't wait for.
func (m *module) unwaited(c *resource, verb string, target ref, grants []*resource, field func(typ string) string) []Finding {
	var out []Finding
	for _, g := range grants {
		if !m.grants(g, field(g.typ), target) || m.reaches(c.id(), g.id()) || m.reaches(g.id(), c.id()) {
			continue
		}
		out = append(out, Finding{c.file, c.line, fmt.Sprintf("%s %s %s but doesn't wait for %s; add it to depends_on", c.id(), verb, target.id(), g.id())})
	}
	return out
}

// apis flags google resources that don't wait for any google_project_service of
// their own project: on a fresh project their API may not be on yet. Projects are
// told apart by the text of their project field.
func (m *module) apis() []Finding {
	services := map[string][]string{}
	for id, r := range m.resources {
		if r.typ == "google_project_service" {
			services[r.project] = append(services[r.project], id)
		}
	}

	var out []Finding
	for id, r := range m.resources {
		services := services[r.project]
		if !strings.HasPrefix(r.typ, "google_") || r.typ == "google_project_service" || len(services) == 0 {
			continue
		}
		sort.Strings(services)
		waits := false
		for _, s := range services {
			waits = waits || m.reaches(id, s)
		}
		if !waits {
			out = append(out, Finding{r.file, r.line, fmt.Sprintf("%s doesn't wait for google_project_service; add depends_on = [%s]", id, services[0])})
		}
	}
	return out
}

// grants reports whether g's field references ident.
func (m *module) grants(g *resource, field string, ident ref) bool {
	for _, x := range m.fieldRefs(g.body, field) {
		if x.id() == ident.id() && (x.key == "" || ident.key == "" || x.key == ident.key) {
			return true
		}
	}
	return false
}

// reaches reports whether from depends on to, directly or through other resources.
func (m *module) reaches(from, to string) bool {
	if seen, ok := m.reach[from]; ok {
		return seen[to]
	}
	seen := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		r, ok := m.resources[id]
		if !ok {
			return
		}
		for _, e := range r.edges {
			if !seen[e] {
				seen[e] = true
				walk(e)
			}
		}
	}
	walk(from)
	m.reach[from] = seen
	return seen[to]
}

// fieldRefs returns the resources referenced by the attribute at path, e.g.
// "node_config.service_account".
func (m *module) fieldRefs(body *hclsyntax.Body, path string) []ref {
	parts := strings.Split(path, ".")
	bodies := []*hclsyntax.Body{body}
	for _, p := range parts[:len(parts)-1] {
		var next []*hclsyntax.Body
		for _, b := range bodies {
			for _, blk := range b.Blocks {
				if blk.Type == p {
					next = append(next, blk.Body)
				}
			}
		}
		bodies = next
	}
	var out []ref
	for _, b := range bodies {
		if a, ok := b.Attributes[parts[len(parts)-1]]; ok {
			out = append(out, m.exprRefs(a.Expr, map[string]bool{})...)
		}
	}
	return out
}

// bodyRefs returns every resource a body references, depends_on included.
func (m *module) bodyRefs(body *hclsyntax.Body) []ref {
	var out []ref
	for _, a := range body.Attributes {
		out = append(out, m.exprRefs(a.Expr, map[string]bool{})...)
	}
	for _, b := range body.Blocks {
		out = append(out, m.bodyRefs(b.Body)...)
	}
	return out
}

// exprRefs returns the resources an expression references, following locals.
func (m *module) exprRefs(expr hclsyntax.Expression, seenLocals map[string]bool) []ref {
	var out []ref
	for _, t := range expr.Variables() {
		root := t.RootName()
		attr := func(i int) string {
			if len(t) > i {
				if a, ok := t[i].(hcl.TraverseAttr); ok {
					return a.Name
				}
			}
			return ""
		}
		switch root {
		case "local":
			name := attr(1)
			if e, ok := m.locals[name]; ok && !seenLocals[name] {
				seenLocals[name] = true
				out = append(out, m.exprRefs(e, seenLocals)...)
			}
		case "data":
			if name := attr(2); name != "" {
				out = append(out, ref{typ: "data." + attr(1), name: name, key: indexKey(t, 3)})
			}
		case "var", "module", "each", "count", "path", "self", "terraform":
		default:
			name := attr(1)
			if name == "" {
				continue
			}
			out = append(out, ref{typ: root, name: name, key: indexKey(t, 2)})
		}
	}
	return out
}

// indexKey is the literal key at step i of t, "" when there is none.
func indexKey(t hcl.Traversal, i int) string {
	if len(t) > i {
		if ix, ok := t[i].(hcl.TraverseIndex); ok {
			return literalKey(ix.Key)
		}
	}
	return ""
}

func literalKey(v cty.Value) string {
	switch {
	case !v.IsKnown() || v.IsNull():
		return ""
	case v.Type() == cty.String:
		return v.AsString()
	case v.Type() == cty.Number:
		return v.AsBigFloat().String()
	}
	return ""
}

func dedupe(fs []Finding) []Finding {
	seen := map[Finding]bool{}
	var out []Finding
	for _, f := range fs {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}
