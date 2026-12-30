// Package web asks cplan's questions in the browser: one page that sends the answers
// as typed and shows the plan flow derives from them.
package web

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"cplan/flow"
	"cplan/plan"
)

//go:embed web.html
var page []byte

const maxEnvs = 12

// state is flow.State as the page sends and receives it.
type state struct {
	Provider string            `json:"provider"`
	Prefix   string            `json:"prefix"`
	Envs     string            `json:"envs"`
	Region   string            `json:"region"`
	Database plan.Database     `json:"database"`
	Domain   string            `json:"domain"`
	Shared   bool              `json:"sharedVpc"`
	Ops      string            `json:"ops"`
	CI       bool              `json:"ci"`
	Repo     string            `json:"githubRepo"`
	PodSize  plan.PodSize      `json:"podSize"`
	HA       []string          `json:"ha"`
	Prod     []string          `json:"prod"`
	Spot     []string          `json:"spot"`
	HTTPS    []string          `json:"https"`
	Pods     map[string]string `json:"pods"`
	Blocks   map[string]string `json:"blocks"`
	NodeMin  map[string]string `json:"nodeMin"`
	NodeMax  map[string]string `json:"nodeMax"`
	MaxPods  map[string]string `json:"maxPods"`
	Budget   map[string]string `json:"budget"`
	Email    map[string]string `json:"email"`
	Machines map[string]string `json:"machines"`
	Avoid    []string          `json:"avoid"`
	Other    string            `json:"other"`
	Kubectl  string            `json:"kubectlCidrs"`
}

func toState(s *flow.State) state {
	ws := state{
		Provider: s.Prov.Key, Prefix: s.Base.Prefix, Envs: s.Envs, Region: s.Base.Region,
		Database: s.Base.Database, Domain: s.Base.Domain, Shared: s.Base.SharedVPC, Ops: s.Base.Ops, CI: s.CI, Repo: s.Base.GitHubRepo,
		PodSize: s.Base.PodSize, Machines: s.Machines, NodeMin: s.NodeMin, NodeMax: s.NodeMax, MaxPods: s.MaxPods, Budget: s.Budget, Email: s.Email,
		HA: s.HA, Prod: s.Prod, Spot: s.Spot, HTTPS: s.HTTPS, Avoid: s.Avoid, Other: s.Other, Kubectl: s.Kubectl,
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
	Reasons    map[string]string        `json:"reasons"`  // per env, why it gets its block
	Sizes      map[string][]size        `json:"sizes"`    // per env, block sizes the slider offers, largest first
	MaxPods    []int                    `json:"maxPods"`  // max pods per node choices, the default first
	Peaks      map[string]int           `json:"peaks"`    // per env, nodes it needs at peak (app + database)
	Systems    map[string]int           `json:"systems"`  // per env, on-demand system nodes next to Spot ones, on top of the peak
	Upgrades   map[string]int           `json:"upgrades"` // per env, extra nodes surge upgrades add on top of the peak
	Best       map[string]int           `json:"best"`     // per env, the suggested block size even if one is pinned
	Headroom   int                      `json:"headroom"`
	Fits       []size                   `json:"fits"` // block sizes and what they hold with HA at the default max pods
	FitsHelp   string                   `json:"fitsHelp"`
	Boundary   string                   `json:"boundary"`
	SharedHelp string                   `json:"sharedHelp"`
	Address    *flow.AddressPlan        `json:"address"`
	Pools      map[string]plan.NodePool `json:"pools"`
	Headers    []string                 `json:"headers"`
	Rows       [][]string               `json:"rows"`
	Slices     map[string][]flow.Slice  `json:"slices"`
	Maps       map[string]flow.Topology `json:"maps"`
	Checks     []string                 `json:"checks"`
	Note       string                   `json:"note"`
	Steps      string                   `json:"steps"`
	Files      []string                 `json:"files"`
	BuildError string                   `json:"buildError"`
	Whys       map[string]flow.Why      `json:"whys"` // per field, shown for the focused one
}

// size is one block size and the nodes and pods it holds.
type size struct {
	Bits  int `json:"bits"`
	Nodes int `json:"nodes"`
	Pods  int `json:"pods"`
}

func newView(s *flow.State) view {
	v := view{
		Errors:    s.Errors(),
		ManagedDB: s.Prov.ManagedDB,
		Whys:      s.Whys(),
		Families:  s.Prov.Families,
		AvoidOpts: s.AvoidRanges(),
		Suggested: s.Suggested(),
		Reasons:   s.BlockReasons(),
		Peaks:     map[string]int{},
		Systems:   map[string]int{},
		Upgrades:  map[string]int{},
		Best:      map[string]int{},
		Headroom:  s.Prov.Headroom,
		Pools:     map[string]plan.NodePool{},

		FitsHelp: s.Prov.FitsHelp, Boundary: s.Prov.Boundary, SharedHelp: s.Prov.SharedHelp,
	}
	maxPods, ha := map[string]int{}, map[string]bool{}
	if a, err := s.Answers(); err == nil {
		for _, e := range a.Envs {
			maxPods[e.Name], ha[e.Name] = e.MaxPods, e.HA
			if app, db, system, upgrade, err := s.Prov.PeakNodes(a, e); err == nil {
				v.Peaks[e.Name], v.Systems[e.Name], v.Upgrades[e.Name] = app+db, system, upgrade
			}
			one := a
			e.Block, e.Bits = netip.Prefix{}, 0
			one.Envs = []plan.EnvAnswer{e}
			if blocks, err := s.Prov.Blocks(one); err == nil {
				v.Best[e.Name] = blocks[0].Bits()
			}
		}
	}
	for b := s.Prov.LargestBlock; b <= s.Prov.SmallestBlock; b++ {
		nodes := s.Prov.MaxNodes(b, s.Prov.MaxPods, true)
		v.Fits = append(v.Fits, size{b, nodes, nodes * s.Prov.MaxPods})
	}
	v.Sizes = map[string][]size{}
	for _, n := range s.EnvNames() {
		mp := cmp.Or(maxPods[n], s.Prov.MaxPods)
		for b := s.Prov.LargestBlock; b <= s.Prov.SmallestBlock; b++ {
			nodes := s.Prov.MaxNodes(b, mp, ha[n])
			v.Sizes[n] = append(v.Sizes[n], size{b, nodes, nodes * mp})
		}
	}
	v.MaxPods = append([]int{s.Prov.MaxPods}, slices.DeleteFunc(slices.Clone(s.Prov.MaxPodsChoice), func(m int) bool { return m == s.Prov.MaxPods })...)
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
		if pool, err := s.Size(n); err == nil {
			v.Pools[n] = pool
		}
	}

	res, err := s.Build()
	if err != nil {
		v.BuildError = err.Error()
		return v
	}
	v.Headers, v.Rows, v.Note, v.Slices, v.Maps = res.Headers, res.Rows, res.Note, res.Slices, res.Maps
	v.Checks = flow.Checks(res.Rows, s.Prov.SpotNotice)
	if s.Prov.PublicAPI && len(flow.SplitList(s.Kubectl)) == 0 {
		v.Checks = append(v.Checks, "kubectl access is empty: fill in kubectl_cidrs in each envs/<env>/main.tf, Terraform won't run without it")
	}
	v.Steps = string(res.Files["STEPS.md"])
	for path := range res.Files {
		v.Files = append(v.Files, path)
	}
	slices.Sort(v.Files)
	return v
}

// Serve runs the planner as a web page on addr until ctx is done. The plan is
// downloaded as a zip, never written here.
func Serve(ctx context.Context, addr string) error {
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

	fmt.Printf("cplan web on http://%s · Ctrl+C to stop\n", addr)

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

	// The page is one file with inline script and style; it loads nothing from elsewhere.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
}

// readState decodes the page's state over the defaults, so the page can send {} at
// first. Only JSON is accepted: a cross-site form can't send it without a preflight
// this server never answers.
func readState(w http.ResponseWriter, r *http.Request) (*flow.State, error) {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		return nil, errors.New("send application/json")
	}

	// A full state is about 2 KB; the cap keeps a huge list of ranges from slowing every plan.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}

	// The provider comes first: what the page leaves out gets that cloud's defaults.
	pick := struct{ Provider string }{flow.Providers[0].Key}
	if err := json.Unmarshal(body, &pick); err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	prov := flow.ByKey(pick.Provider)
	if prov.Build == nil {
		return nil, fmt.Errorf("provider %q isn't supported yet", pick.Provider)
	}
	ws := toState(flow.New(prov))
	if err := json.Unmarshal(body, &ws); err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	// The work per request grows quickly with the env count, so refuse it before doing any.
	if n := len(flow.SplitList(ws.Envs)); n > maxEnvs {
		return nil, fmt.Errorf("%d environments: plan at most %d at once", n, maxEnvs)
	}

	s := flow.New(prov)
	s.Base.Prefix, s.Base.Region, s.Base.Database, s.Base.Domain = ws.Prefix, ws.Region, ws.Database, ws.Domain
	s.Base.PodSize, s.Base.SharedVPC, s.Base.Ops = ws.PodSize, ws.Shared, ws.Ops
	s.CI, s.Base.GitHubRepo, s.Kubectl = ws.CI, ws.Repo, ws.Kubectl
	maps.Copy(s.Machines, ws.Machines)
	maps.Copy(s.NodeMin, ws.NodeMin)
	maps.Copy(s.NodeMax, ws.NodeMax)
	maps.Copy(s.MaxPods, ws.MaxPods)
	maps.Copy(s.Budget, ws.Budget)
	maps.Copy(s.Email, ws.Email)
	s.Envs, s.HA, s.Prod, s.Spot, s.HTTPS, s.Avoid, s.Other = ws.Envs, ws.HA, ws.Prod, ws.Spot, ws.HTTPS, ws.Avoid, ws.Other
	for name, pods := range ws.Pods {
		block := ws.Blocks[name]
		s.Pods[name], s.Blocks[name] = &pods, &block
	}
	s.Sync()
	return s, nil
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
