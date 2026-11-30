package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func TestParseRanges(t *testing.T) {
	got, err := parseRanges(" 192.168.1.7/16, none ,10.20.0.0/16 ")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].String() != "192.168.0.0/16" || got[1].String() != "10.20.0.0/16" {
		t.Errorf("got %v", got)
	}

	if _, err := parseRanges("10.300.0.0/16"); err == nil {
		t.Error("expected an error for an invalid CIDR")
	}
}

func TestCheckEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := checkEmpty(filepath.Join(dir, "missing")); err != nil {
		t.Errorf("missing dir: %v", err)
	}
	if err := checkEmpty(dir); err != nil {
		t.Errorf("empty dir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkEmpty(dir); err == nil {
		t.Error("non-empty dir should be rejected")
	}
}

func TestProvidersComplete(t *testing.T) {
	for _, p := range providers {
		if p.build == nil {
			continue // coming soon
		}
		if p.defaultRegion == "" || p.checkRegion == nil || p.sizeNodes == nil || p.managedDB == "" || p.splitHelp == "" || p.sizingHelp == "" || len(p.families) == 0 {
			t.Errorf("provider %s is enabled but missing fields", p.key)
		}
		if err := p.checkRegion(p.defaultRegion); err != nil {
			t.Errorf("provider %s rejects its own default region: %v", p.key, err)
		}
		for _, r := range p.avoid {
			if _, err := netip.ParsePrefix(r.cidr); err != nil {
				t.Errorf("provider %s: bad avoid range %s", p.key, r.cidr)
			}
		}
	}
}

func TestWriteFiles(t *testing.T) {
	files := map[string][]byte{"STEPS.md": []byte("x"), "envs/dev/main.tf": []byte("y")}

	for name, dir := range map[string]string{
		"missing nested dir": filepath.Join(t.TempDir(), "a", "infra"),
		"existing empty dir": t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			if err := writeFiles(dir, files); err != nil {
				t.Fatal(err)
			}
			for path, want := range files {
				got, err := os.ReadFile(filepath.Join(dir, path))
				if err != nil || string(got) != string(want) {
					t.Errorf("%s = %q, %v", path, got, err)
				}
			}
			if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o755 {
				t.Errorf("dir mode = %v", fi.Mode().Perm())
			}
		})
	}
}

func TestWriteFilesLeavesNothingOnFailure(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "infra")

	// "a" can't be both a file and a directory, so one of the writes fails.
	if err := writeFiles(dir, map[string][]byte{"a": nil, "a/b": nil}); err == nil {
		t.Fatal("expected an error")
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}
