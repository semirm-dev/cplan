package web_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
		Pods      map[string]string `json:"pods"`
		SharedVPC bool              `json:"sharedVpc"`
	} `json:"state"`
	EnvNames   []string                                `json:"envNames"`
	Providers  []struct{ Value, Label string }         `json:"providers"`
	Errors     map[string]string                       `json:"errors"`
	Address    any                                     `json:"address"`
	Pools      map[string]struct{ MachineType string } `json:"pools"`
	Steps      string                                  `json:"steps"`
	BuildError string                                  `json:"buildError"`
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
	if strings.Join(v.EnvNames, ",") != "dev,stg,prod" || v.Providers[0].Value != "gcp" || v.Providers[0].Label == "" {
		t.Errorf("env names %v, providers %+v", v.EnvNames, v.Providers)
	}

	rec = postJSON(h, "/api/plan", `{"prefix":"A","envs":"dev,qa"}`, "application/json")
	v = view{}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if v.Errors["prefix"] == "" || v.BuildError == "" || v.State.Pods["qa"] != "50" || v.State.Pods["stg"] != "" {
		t.Errorf("bad prefix and a new env: errors %v, pods %v", v.Errors, v.State.Pods)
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
	if rec := postJSON(h, "/api/plan", `{"provider":"aws"}`, "application/json"); rec.Code != http.StatusBadRequest {
		t.Errorf("coming-soon provider: %d, want 400", rec.Code)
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
