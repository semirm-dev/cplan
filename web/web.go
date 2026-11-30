// Package web asks cplan's questions in the browser: one page that sends the answers
// as typed and shows the plan flow derives from them.
package web

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"slices"
	"time"

	"cplan/flow"
	"cplan/plan"
)

//go:embed web.html
var page []byte

// state is flow.State as the page sends and receives it.
type state struct {
	Provider string            `json:"provider"`
	Prefix   string            `json:"prefix"`
	Envs     string            `json:"envs"`
	Region   string            `json:"region"`
	Database plan.Database     `json:"database"`
	Ingress  bool              `json:"ingress"`
	Domain   string            `json:"domain"`
	PodSize  plan.PodSize      `json:"podSize"`
	Machines string            `json:"machines"`
	HA       []string          `json:"ha"`
	Spot     []string          `json:"spot"`
	Pods     map[string]string `json:"pods"`
	Blocks   map[string]string `json:"blocks"`
	Avoid    []string          `json:"avoid"`
	Other    string            `json:"other"`
}

func toState(s *flow.State) state {
	ws := state{
		Provider: s.Prov.Key, Prefix: s.Base.Prefix, Envs: s.Envs, Region: s.Base.Region,
		Database: s.Base.Database, Ingress: s.Base.Ingress, Domain: s.Base.Domain,
		PodSize: s.Base.PodSize, Machines: s.Base.Machines,
		HA: s.HA, Spot: s.Spot, Avoid: s.Avoid, Other: s.Other,
		Pods: map[string]string{}, Blocks: map[string]string{},
	}
	for _, n := range s.EnvNames() {
		ws.Pods[n], ws.Blocks[n] = *s.Pods[n], *s.Blocks[n]
	}
	return ws
}

// view is everything the page shows for a state.
type view struct {
	State      state                    `json:"state"`    // with defaults for new envs
	EnvNames   []string                 `json:"envNames"` // in order; the pods map loses it
	Errors     map[string]string        `json:"errors"`
	Providers  []flow.Option            `json:"providers"` // Value empty: coming soon
	ManagedDB  string                   `json:"managedDB"`
	Families   []flow.Option            `json:"families"`
	AvoidOpts  []flow.Range             `json:"avoidOptions"`
	Suggested  map[string]string        `json:"suggested"`
	Address    *flow.AddressPlan        `json:"address"`
	Pools      map[string]plan.NodePool `json:"pools"`
	Headers    []string                 `json:"headers"`
	Rows       [][]string               `json:"rows"`
	Checks     []string                 `json:"checks"`
	Note       string                   `json:"note"`
	Steps      string                   `json:"steps"`
	Files      []string                 `json:"files"`
	BuildError string                   `json:"buildError"`
}

func newView(s *flow.State) view {
	v := view{
		Errors:    s.Errors(),
		ManagedDB: s.Prov.ManagedDB,
		Families:  s.Prov.Families,
		AvoidOpts: s.AvoidRanges(),
		Suggested: s.Suggested(),
		Pools:     map[string]plan.NodePool{},
	}
	v.State, v.EnvNames = toState(s), s.EnvNames()
	for _, p := range flow.Providers {
		key := p.Key
		if p.Build == nil {
			key = ""
		}
		v.Providers = append(v.Providers, flow.Option{Value: key, Label: p.Label})
	}
	if ap, err := s.AddressPlan(); err == nil {
		v.Address = &ap
	}
	for _, n := range s.EnvNames() {
		if pool, err := s.Size(n, *s.Pods[n]); err == nil {
			v.Pools[n] = pool
		}
	}

	res, err := s.Build()
	if err != nil {
		v.BuildError = err.Error()
		return v
	}
	v.Headers, v.Rows, v.Note = res.Headers, res.Rows, res.Note
	v.Checks = flow.Checks(res.Rows)
	v.Steps = string(res.Files["STEPS.md"])
	for path := range res.Files {
		v.Files = append(v.Files, path)
	}
	slices.Sort(v.Files)
	return v
}

// Serve runs the planner as a web page on addr and opens it in the system's default
// browser, until ctx is done. The plan is downloaded as a zip, never written here.
func Serve(ctx context.Context, addr string) error {
	// Listen first, so a busy port fails before a browser opens on someone else's server.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	srv := &http.Server{
		Handler:           Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	url := "http://" + addr
	fmt.Printf("cplan web on %s · Ctrl+C to stop\n", url)
	if err := openBrowser(url); err != nil {
		fmt.Printf("couldn't open a browser (%v), open %s yourself\n", err, url)
	}

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		return fmt.Errorf("stop web server: %w", err)
	}
	return nil
}

// Handler serves the page and its API.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
	})
	mux.HandleFunc("POST /api/plan", func(w http.ResponseWriter, r *http.Request) {
		s, err := readState(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, newView(s))
	})
	mux.HandleFunc("POST /api/download", func(w http.ResponseWriter, r *http.Request) {
		s, err := readState(w, r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		res, err := s.Build()
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}

		// The prefix passed plan.CheckPrefix in Build, so it's safe in a header and a path.
		dir := s.Base.Prefix + "-infra"
		b, err := zipFiles(dir, res.Files)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+dir+`.zip"`)
		w.Write(b)
	})

	return mux
}

// readState decodes the page's state over the defaults, so the page can send {} at
// first. Only JSON is accepted: a cross-site form can't send it without a preflight
// this server never answers.
func readState(w http.ResponseWriter, r *http.Request) (*flow.State, error) {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		return nil, errors.New("send application/json")
	}

	ws := toState(flow.New(flow.Providers[0]))
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&ws); err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}

	prov := flow.ByKey(ws.Provider)
	if prov.Build == nil {
		return nil, fmt.Errorf("provider %q isn't supported yet", ws.Provider)
	}
	s := flow.New(prov)
	s.Base.Prefix, s.Base.Region, s.Base.Database, s.Base.Ingress, s.Base.Domain = ws.Prefix, ws.Region, ws.Database, ws.Ingress, ws.Domain
	s.Base.PodSize, s.Base.Machines = ws.PodSize, ws.Machines
	s.Envs, s.HA, s.Spot, s.Avoid, s.Other = ws.Envs, ws.HA, ws.Spot, ws.Avoid, ws.Other
	for name, pods := range ws.Pods {
		block := ws.Blocks[name]
		s.Pods[name], s.Blocks[name] = &pods, &block
	}
	s.Sync()
	return s, nil
}

// openBrowser opens url in the system's default browser, not an editor's built-in one.
func openBrowser(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}

// zipFiles zips files under one top folder, dir, so unzipping gives a single folder.
func zipFiles(dir string, files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	now := time.Now()
	for _, path := range slices.Sorted(maps.Keys(files)) {
		f, err := zw.CreateHeader(&zip.FileHeader{Name: dir + "/" + path, Method: zip.Deflate, Modified: now})
		if err != nil {
			return nil, fmt.Errorf("zip %s: %w", path, err)
		}
		if _, err := f.Write(files[path]); err != nil {
			return nil, fmt.Errorf("zip %s: %w", path, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("zip: %w", err)
	}
	return buf.Bytes(), nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
