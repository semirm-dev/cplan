package web_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"cplan/web"
)

func postJSON(h http.Handler, path, body, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// view is the part of the page's data these tests look at.
type view struct {
	State struct {
		Region    string            `json:"region"`
		Machines  map[string]string `json:"machines"`
		Avoid     []string          `json:"avoid"`
		Pods      map[string]string `json:"pods"`
		SharedVPC bool              `json:"sharedVpc"`
	} `json:"state"`
	Whys      map[string]struct{ Title, Text string } `json:"whys"`
	EnvNames  []string                                `json:"envNames"`
	Providers []struct{ Value, Label string }         `json:"providers"`
	Errors    map[string]string                       `json:"errors"`
	Address   any                                     `json:"address"`
	Pools     map[string]struct {
		MachineType string
		Max         int
	} `json:"pools"`
	Steps      string                                       `json:"steps"`
	Sizes      map[string][]struct{ Bits, Nodes, Pods int } `json:"sizes"`
	Peaks      map[string]int                               `json:"peaks"`
	BuildError string                                       `json:"buildError"`
}

// Every env multiplies the work per keystroke, so the API refuses more than a planner needs.
func TestWebTooManyEnvs(t *testing.T) {
	h := web.Handler()
	names := make([]string, 13)
	for i := range names {
		names[i] = "e" + strings.Repeat("x", i%3) + string(rune('a'+i))
	}
	for path, want := range map[string]int{"/api/plan": 400, "/api/download": 400} {
		if rec := postJSON(h, path, `{"envs":"`+strings.Join(names, ",")+`"}`, "application/json"); rec.Code != want || !strings.Contains(rec.Body.String(), "12") {
			t.Errorf("%s with 13 envs: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := postJSON(h, "/api/plan", `{"envs":"`+strings.Join(names[:12], ",")+`"}`, "application/json"); rec.Code != 200 {
		t.Errorf("12 envs: %d %s", rec.Code, rec.Body)
	}
	if rec := postJSON(h, "/api/plan", `{"other":"`+strings.Repeat("10.1.0.0/16,", 2000)+`"}`, "application/json"); rec.Code != 400 {
		t.Errorf("a 24 KB body should be refused: %d", rec.Code)
	}
}

// A max pods per node so big that doubling it overflows used to divide by zero.
func TestWebHugeMaxPods(t *testing.T) {
	h := web.Handler()
	for path, want := range map[string]int{"/api/plan": 200, "/api/download": 422} {
		if rec := postJSON(h, path, `{"maxPods":{"dev":"4611686018427387905"}}`, "application/json"); rec.Code != want {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// The page and its API can't be framed, sniffed or made to load scripts from elsewhere.
func TestWebSecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	web.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Content-Security-Policy": "default-src 'self'"} {
		if got := rec.Header().Get(k); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

func TestWebPlan(t *testing.T) {
	h := web.Handler()

	rec := postJSON(h, "/api/plan", "{}", "application/json")
	var v view
	if err := json.Unmarshal(rec.Body.Bytes(), &v); rec.Code != 200 || err != nil {
		t.Fatalf("defaults: %d %v %s", rec.Code, err, rec.Body)
	}
	if len(v.Errors) != 0 || v.BuildError != "" || !strings.Contains(v.Steps, "acme-prod") || v.Address == nil || v.Pools["prod"].MachineType == "" {
		t.Errorf("defaults should build a plan: %+v", v.Errors)
	}
	// The page reads these exact keys; env order is the apply order.
	if strings.Join(v.EnvNames, ",") != "dev,stg,prod" || v.Providers[0].Value != "aws" || v.Providers[0].Label == "" {
		t.Errorf("env names %v, providers %+v", v.EnvNames, v.Providers)
	}
	if d := v.Sizes["dev"]; len(d) == 0 || d[0].Nodes <= d[len(d)-1].Nodes || d[0].Pods == 0 || v.Peaks["prod"] == 0 {
		t.Errorf("slider data: sizes %v, peaks %v", v.Sizes, v.Peaks)
	}

	rec = postJSON(h, "/api/plan", `{"prefix":"A","envs":"dev,qa"}`, "application/json")
	v = view{}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Errors["prefix"] == "" || v.BuildError == "" || v.State.Pods["qa"] != "50" || v.State.Pods["stg"] != "" {
		t.Errorf("bad prefix and a new env: errors %v, pods %v", v.Errors, v.State.Pods)
	}

	rec = postJSON(h, "/api/plan", `{"nodeMax":{"dev":"10"}}`, "application/json")
	v = view{}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Pools["dev"].Max != 10 || v.BuildError != "" {
		t.Errorf("node max override: pool %+v, %s", v.Pools["dev"], v.BuildError)
	}

	rec = postJSON(h, "/api/plan", `{"provider":"gcp","maxPods":{"dev":"110"}}`, "application/json")
	v = view{}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if last := v.Sizes["dev"][len(v.Sizes["dev"])-1]; last.Nodes != 16 || last.Pods != 1760 {
		t.Errorf("dev /19 at 110 pods per node = %+v, want 16 nodes, 1760 pods", last)
	}

	rec = postJSON(h, "/api/plan", `{"sharedVpc":true}`, "application/json")
	v = view{}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if !v.State.SharedVPC || !strings.Contains(v.Steps, "terraform -chdir=network apply") {
		t.Errorf("shared VPC: state %v, steps without network apply", v.State.SharedVPC)
	}

	if rec := postJSON(h, "/api/plan", "{}", "text/plain"); rec.Code != http.StatusBadRequest {
		t.Errorf("non-JSON body: %d, want 400", rec.Code)
	}
	if rec := postJSON(h, "/api/plan", `{"provider":"oracle"}`, "application/json"); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown provider: %d, want 400", rec.Code)
	}
}

// Switching clouds keeps what the user typed, but not answers that only mean something to
// the old cloud. The page sends the state without those, like here.
func TestWebSwitchCloud(t *testing.T) {
	h := web.Handler()
	send := func(state map[string]any, provider string) (map[string]any, view) {
		t.Helper()
		state["provider"] = provider
		for _, k := range []string{"region", "machines", "avoid", "maxPods"} {
			delete(state, k)
		}
		body, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}

		rec := postJSON(h, "/api/plan", string(body), "application/json")
		var v view
		var raw struct {
			State map[string]any `json:"state"`
		}
		if err := errors.Join(json.Unmarshal(rec.Body.Bytes(), &v), json.Unmarshal(rec.Body.Bytes(), &raw)); rec.Code != 200 || err != nil {
			t.Fatalf("%s: %d %v %s", provider, rec.Code, err, rec.Body)
		}
		if len(v.Errors) != 0 || v.BuildError != "" {
			t.Errorf("%s: %v %s", provider, v.Errors, v.BuildError)
		}
		return raw.State, v
	}

	state, v := send(map[string]any{"prefix": "shop", "envs": "dev,qa", "pods": map[string]string{"dev": "30", "qa": "40"}, "maxPods": map[string]string{"dev": "32"}}, "gcp")
	if v.State.Region != "europe-west1" || v.State.Machines["qa"] != "n2d-standard" {
		t.Errorf("gcp: region %s, machines %v", v.State.Region, v.State.Machines)
	}
	state, v = send(state, "aws")
	if v.State.Region != "eu-west-1" || v.State.Machines["dev"] != "t3a" || v.State.Machines["qa"] != "m6a" || len(v.State.Avoid) != 0 {
		t.Errorf("aws: region %s, machines %v, avoid %v", v.State.Region, v.State.Machines, v.State.Avoid)
	}
	if v.State.Pods["dev"] != "30" || !strings.Contains(v.Steps, "shop-qa") || !strings.Contains(v.Steps, "EKS") {
		t.Errorf("aws lost what was typed: pods %v", v.State.Pods)
	}
	state, v = send(state, "azure")
	if v.State.Region != "northeurope" || v.State.Machines["dev"] != "Dasv5" || v.State.Machines["qa"] != "Dasv6" || v.State.Pods["dev"] != "30" || !strings.Contains(v.Steps, "AKS") {
		t.Errorf("azure: region %s, machines %v, pods %v", v.State.Region, v.State.Machines, v.State.Pods)
	}
	state["sharedVpc"] = true // ticked on another cloud; Azure doesn't offer it
	if _, v = send(state, "azure"); v.Whys["sharedVpc"].Text != "" || strings.Contains(v.Steps, "chdir=network") {
		t.Error("azure: Shared VPC should be gone")
	}
	_, v = send(state, "gcp")
	if v.State.Region != "europe-west1" || v.State.Machines["qa"] != "n2d-standard" || len(v.State.Avoid) != 1 || v.State.Pods["qa"] != "40" {
		t.Errorf("back to gcp: region %s, machines %v, avoid %v", v.State.Region, v.State.Machines, v.State.Avoid)
	}
}

// The size dialog marks the same size the server suggests, also for an env with a pinned block.
func TestWebBestBlock(t *testing.T) {
	rec := postJSON(web.Handler(), "/api/plan", `{"provider":"azure","envs":"dev","blocks":{"dev":"10.50.0.0/22"}}`, "application/json")
	var v struct {
		Suggested map[string]string `json:"suggested"`
		Best      map[string]int    `json:"best"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Suggested["dev"] != "10.50.0.0/22" || v.Best["dev"] != 21 {
		t.Errorf("block %q, best /%d, want the pinned /22 and /21", v.Suggested["dev"], v.Best["dev"])
	}
}

func TestWebDownload(t *testing.T) {
	h := web.Handler()

	if rec := postJSON(h, "/api/download", `{"prefix":"A"}`, "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("broken plan: %d, want 422", rec.Code)
	}

	rec := postJSON(h, "/api/download", `{"prefix":"shop"}`, "application/json")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" ||
		rec.Header().Get("Content-Disposition") != `attachment; filename="shop-infra.zip"` {
		t.Fatalf("download: %d %v", rec.Code, rec.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if !slices.Contains(names, "shop-infra/STEPS.md") || !slices.Contains(names, "shop-infra/envs/prod/main.tf") {
		t.Errorf("zip has %v", names)
	}
}

// TestWebWhys checks every field on the page shows its why.
func TestWebWhys(t *testing.T) {
	var v view
	json.Unmarshal(postJSON(web.Handler(), "/api/plan", "{}", "application/json").Body.Bytes(), &v)

	page, err := os.ReadFile("web.html")
	if err != nil {
		t.Fatal(err)
	}
	shown := map[string]bool{}
	for _, m := range regexp.MustCompile(`why\('(\w+)'`).FindAllStringSubmatch(string(page), -1) {
		shown[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`data-(?:k|list)="(\w+)"`).FindAllStringSubmatch(string(page), -1) {
		// nodeMin shares nodeMax's why
		if k := m[1]; k != "provider" && k != "nodeMin" && (v.Whys[k].Text == "" || !shown[k]) {
			t.Errorf("field %s: why %q, shown on the page %v", k, v.Whys[k].Title, shown[k])
		}
	}
	if strings.Contains(string(page), "why: ") || strings.Contains(string(page), `id="why"`) {
		t.Error("page still has a hardcoded why or the focus-following box")
	}
}

func TestWebKubectl(t *testing.T) {
	h := web.Handler()
	const warning = "kubectl access is empty"
	for body, warns := range map[string]bool{`{}`: true, `{"kubectlCidrs":"203.0.113.0/24"}`: false, `{"provider":"gcp"}`: false} {
		rec := postJSON(h, "/api/plan", body, "application/json")
		if got := strings.Contains(rec.Body.String(), warning); rec.Code != 200 || got != warns {
			t.Errorf("%s: %d, warned %v, want %v", body, rec.Code, got, warns)
		}
	}
}
