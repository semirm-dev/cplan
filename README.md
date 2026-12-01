# cplan

Plans a Kubernetes platform for you. It asks which cloud, how many environments, which need HA, how many pods you expect, whether you want a database (Postgres or MySQL) and a public entrypoint. Then it suggests the address plan and node sizes and writes the Terraform, Kubernetes manifests and a `STEPS.md` with the exact commands for your names.

Right now it does Google Cloud (GKE). AWS and Azure show up in the picker as "coming soon".

```bash
make                       # list targets
make run                   # writes to ./infra
make run OUT=../my-infra   # or anywhere else (must be empty or missing)
make run web               # same questions in the browser (http://localhost:8080), plan downloads as a zip
make dev                   # web with live reload on http://localhost:8090 (air rebuilds on .go/.html changes)
```

## What it asks

- **Cloud provider.** Only GCP works for now.
- **Name prefix, environments, region.** Projects become `<prefix>-<env>`, Terraform state lives in `<prefix>-tfstate`.
- **Database:** Postgres or MySQL, managed (Cloud SQL) or in the cluster (CloudNativePG for Postgres, MOCO for MySQL), or none.
- **Public HTTPS entrypoint, per env:** static IP, managed cert, Gateway. If any env has it, it also asks for a base domain.
- **Shared VPC:** one host project, `<prefix>-net`, owns every env's network and the env projects attach to it. Needs a GCP organization. Off by default.
- **HA per env:** regional cluster across 3 zones, plus a regional Cloud SQL instance or 3 CloudNativePG/MOCO instances, one per zone.
- **Typical pod size, machine family and peak pods per env.** These decide node count and machine type, and the form shows the result as you type.
- **Ranges not to use:** common clashes (GCP auto-mode, kubeadm/k3s defaults) plus your own on-prem/VPN ranges. There's a live preview of which block each env gets.

Every answer is checked as you type, and each question says why you'd want it and what we'd pick. Ctrl+C quits without writing anything.

## Address plan

Each env gets a block from `10.0.0.0/8` at `10.10`, `10.20`, `10.30`, and so on, sized from its peak load: `/19` for a small dev env, bigger as it needs (up to `/12`). You can type your own instead. The same-size block right after each one stays free for a second region, and `10.0.0.0/16` is kept for a hub or VPN. Nothing overlaps, so you can peer or VPN everything later without renumbering.

## Output (GCP)

```
STEPS.md                 address plan, sizing, then bootstrap → apply → DNS → cluster → database → verify
modules/gke-network/     one module shared by all envs
envs/<env>/main.tf       backend, provider, sizes, CIDR for that env
k8s/<env>/               Gateway + app wiring (HTTPS), postgres.yaml (CloudNativePG) or mysql.yaml (MOCO)
network/main.tf          Shared VPC only: the host project, applied before the envs
modules/shared-vpc/      Shared VPC only: one env's network in the host, attached to its project
```

## Layout

```
plan/          shared by every cloud: answers, checks, address allocation, pod-based node sizing
gcp/           GCP: address split, machine types, Terraform/manifest templates, STEPS.md
flow/          what every frontend drives: answers as typed, checks, address plan, sizing, writing files; providers.go lists the clouds
tui/           the terminal frontend
web/           the browser frontend (-web): one embedded page plus a small JSON API
cmd/cplan/     wiring only: flags, then tui.Run or web.Serve
```

Adding a cloud means writing a package like `gcp/` (a `New(plan.Answers)` and a `Render`) and adding one entry to `flow/providers.go`. Adding a frontend means driving a `flow.State`, the way `tui/` and `web/` do, and one branch in `cmd/cplan/main.go`.

## Tests

```bash
make test         # includes terraform fmt + validate on generated output (8 variants)
make test-short   # skip the terraform part (it downloads the google provider)
```

Not covered yet: Autopilot, multi-region, Memorystore, Cloud Armor rules.
