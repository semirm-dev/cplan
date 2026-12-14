package aws

import (
	"bytes"
	"embed"
	"fmt"
	"text/template"

	"cplan/plan"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// "step" is replaced per Render call with a fresh counter.
var templates = template.Must(template.New("").
	Funcs(template.FuncMap{"step": func() int { return 0 }, "maxPoolNodes": func() int { return plan.MaxPoolNodes },
		"ips": plan.IPs, "servicesRange": ServicesRange.String}).
	ParseFS(templateFS, "templates/*.tmpl"))

// Render returns the generated files keyed by their path relative to the output dir.
func Render(p Plan) (map[string][]byte, error) {
	type job struct {
		path, tmpl string
		data       any
	}

	jobs := []job{
		{"STEPS.md", "steps.md.tmpl", p},
		{".gitignore", "gitignore.tmpl", p},
		{"modules/platform/variables.tf", "module-variables.tf.tmpl", p},
		{"modules/platform/outputs.tf", "module-outputs.tf.tmpl", p},
	}
	if p.Ingress() {
		jobs = append(jobs, job{"modules/platform/lbc-policy.json", "lbc-policy.json.tmpl", p})
	}
	if p.GitHubRepo != "" {
		jobs = append(jobs, job{"ci/main.tf", "ci-main.tf.tmpl", p}, job{".github/workflows/app.yaml", "workflow.yaml.tmpl", p})
	}
	if p.SharedVPC {
		jobs = append(jobs,
			job{"network/main.tf", "network-account-main.tf.tmpl", p},
			job{"modules/shared-vpc/main.tf", "shared-vpc-main.tf.tmpl", p},
		)
	}
	// One file per concern; a feature that's off gets no file.
	for name, on := range map[string]bool{
		"main": true, "network": !p.SharedVPC, "eks": true, "addons": true, "nodes": true, "pod-identity": true,
		"ingress": p.Ingress(), "rds": p.RDS(), "backups": p.InCluster(),
	} {
		if on {
			jobs = append(jobs, job{"modules/platform/" + name + ".tf", "module-" + name + ".tf.tmpl", p})
		}
	}
	for _, e := range p.Envs {
		d := envData{Plan: p, Env: e}
		jobs = append(jobs, job{"envs/" + e.Name + "/main.tf", "env-main.tf.tmpl", d})
		if e.Hostname != "" {
			jobs = append(jobs,
				job{"k8s/" + e.Name + "/gateway.yaml", "gateway.yaml.tmpl", d},
				job{"k8s/" + e.Name + "/app.yaml", "app.yaml.tmpl", d},
			)
		}
		if p.CNPG() {
			jobs = append(jobs, job{"k8s/" + e.Name + "/postgres.yaml", "postgres.yaml.tmpl", d})
		}
		if p.MOCO() {
			jobs = append(jobs, job{"k8s/" + e.Name + "/mysql.yaml", "mysql.yaml.tmpl", d})
		}
	}

	t, err := templates.Clone()
	if err != nil {
		return nil, fmt.Errorf("clone templates: %w", err)
	}
	n := 0
	t.Funcs(template.FuncMap{"step": func() int { n++; return n }})

	files := make(map[string][]byte, len(jobs))
	for _, j := range jobs {
		var b bytes.Buffer
		if err := t.ExecuteTemplate(&b, j.tmpl, j.data); err != nil {
			return nil, fmt.Errorf("render %s: %w", j.path, err)
		}
		files[j.path] = b.Bytes()
	}

	return files, nil
}

type envData struct {
	Plan Plan
	Env  Env
}
