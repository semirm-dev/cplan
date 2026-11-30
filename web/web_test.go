package web_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		Pods map[string]string `json:"pods"`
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
	h := web.Handler(t.TempDir())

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

	if rec := postJSON(h, "/api/plan", "{}", "text/plain"); rec.Code != http.StatusBadRequest {
		t.Errorf("non-JSON body: %d, want 400", rec.Code)
	}
	if rec := postJSON(h, "/api/plan", `{"provider":"aws"}`, "application/json"); rec.Code != http.StatusBadRequest {
		t.Errorf("coming-soon provider: %d, want 400", rec.Code)
	}
}

func TestWebWrite(t *testing.T) {
	out := filepath.Join(t.TempDir(), "infra")
	h := web.Handler(out)

	if rec := postJSON(h, "/api/write", `{"prefix":"A"}`, "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("broken plan: %d, want 422", rec.Code)
	}
	if rec := postJSON(h, "/api/write", "{}", "application/json"); rec.Code != 200 {
		t.Fatalf("write: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(out, "STEPS.md")); err != nil {
		t.Error(err)
	}
	if rec := postJSON(h, "/api/write", "{}", "application/json"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("second write into a full dir: %d, want 422", rec.Code)
	}
}
