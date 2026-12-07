package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const missing = `resource "google_service_account" "n" {
  account_id = "n"
}

resource "google_project_iam_member" "n" {
  member = "serviceAccount:${google_service_account.n.email}"
}

resource "google_container_node_pool" "p" {
  node_config {
    service_account = google_service_account.n.email
  }
}
`

func write(t *testing.T, dir, path, src string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRun(t *testing.T) {
	cases := []struct {
		name, path, src string
		code            int
		stdout, stderr  string
	}{
		{"clean", "mod/main.tf", `resource "null_resource" "x" {}`, 0, "", ""},
		{"finding", "mod/main.tf", missing, 1,
			"mod/main.tf:9: google_container_node_pool.p runs as google_service_account.n but doesn't wait for google_project_iam_member.n; add it to depends_on\n", ""},
		{"skips .terraform", ".terraform/modules/x/main.tf", missing, 0, "", ""},
		{"parse error", "mod/bad.tf", `resource "x" "{{.W}}" {`, 2, "", "bad.tf"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, c.path, c.src)
			var out, errOut bytes.Buffer
			if code := run(dir, &out, &errOut); code != c.code {
				t.Errorf("exit %d, want %d (stderr %q)", code, c.code, errOut.String())
			}
			if out.String() != c.stdout {
				t.Errorf("stdout %q, want %q", out.String(), c.stdout)
			}
			if !strings.Contains(errOut.String(), c.stderr) {
				t.Errorf("stderr %q, want it to contain %q", errOut.String(), c.stderr)
			}
		})
	}
}
