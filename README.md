# cplan

Plans a Kubernetes platform for you. It asks which cloud, how many environments, which need HA, how many pods you expect, whether you want a database (Postgres or MySQL) and a public entrypoint. Then it suggests the address plan and node sizes and writes the Terraform, Kubernetes manifests and a `STEPS.md` with the exact commands for your names.

Right now it does Google Cloud (GKE). AWS and Azure show up in the picker as "coming soon".

![Answering the questions in cplan, from project name to the downloaded zip](docs/demo.gif)

```bash
make                       # list targets
make run                   # questions in the browser on http://localhost:8080, plan downloads as a zip
make dev                   # same with live reload on http://localhost:8090 (air rebuilds on .go/.html changes)
make deploy                # build with Cloud Build and deploy to Cloud Run (REGION=europe-west1, active gcloud project)
```

## What it asks

- **Cloud provider.** Only GCP works for now.
- **Name prefix, environments, region.** Projects become `<prefix>-<env>`, Terraform state lives in `<prefix>-tfstate`.
- **Database:** Postgres or MySQL, managed (Cloud SQL) or in the cluster (CloudNativePG for Postgres, MOCO for MySQL), or none.
- **Public HTTPS entrypoint, per env:** static IP, managed cert, Gateway. If any env has it, it also asks for a base domain.
- **Shared VPC:** one host project, `<prefix>-net`, owns every env's network and the env projects attach to it. Needs a GCP organization. Off by default.
- **Prod per env:** STABLE upgrades, at least 2 NAT IPs, 30-day DB backups, bigger in-cluster DB, `app.<domain>`. Ticked for an env named `prod`, but any name works.
- **HA per env:** regional cluster across 3 zones, plus a regional Cloud SQL instance or 3 CloudNativePG/MOCO instances, one per zone.
- **Typical pod size, then machine family and peak pods per env.** These decide node count and machine type, and the form shows the result as you type. Defaults: `e2` for dev, `n2d` for HA envs, so stg runs what prod runs.
- **Ranges not to use:** common clashes (GCP auto-mode, kubeadm/k3s defaults) plus your own on-prem/VPN ranges.
- **Block per env:** empty takes the suggested block, or type your own (`/12` to `/19`), e.g. one your network team gave you. It has to start on a multiple of its size (`10.10.32.0/19` works, `10.10.16.0/19` doesn't), and the `?` next to the field lists the valid starts per size. It's checked for overlaps and for room for the env's nodes.

Every answer is checked as you type, and each question says why you'd want it and what we'd pick.

## Address plan

Each env gets a block from `10.0.0.0/8` at `10.10`, `10.20`, `10.30`, and so on. Its size comes from your answers: the smallest block with room for 8 times the nodes the env needs at peak, counting database nodes too. A small dev env gets a `/19` (fits 32 nodes), a busy prod a `/16` (256) or bigger, up to `/12`. You can type your own instead.

The same-size block right after each one stays free for a second region, and `10.0.0.0/16` is kept for a hub or VPN. Nothing overlaps, so you can peer or VPN everything later without renumbering.

Every block is cut up the same way: half for pods (each node takes 128 pod IPs), small slices for nodes, Services, proxy-only and private services, and about a third left free. The plan tab shows each env's slices with their IP counts, and so does `STEPS.md`.

## Output (GCP)

```
STEPS.md                 address plan, sizing, then bootstrap (login, budgets, state) → apply → images → DNS → cluster → database → verify
modules/gke-network/     one module shared by all envs
envs/<env>/main.tf       backend, provider, sizes, CIDR for that env
k8s/<env>/               Gateway + app wiring (HTTPS), postgres.yaml (CloudNativePG) or mysql.yaml (MOCO)
network/main.tf          Shared VPC only: the host project, applied before the envs
modules/shared-vpc/      Shared VPC only: one env's network in the host, attached to its project
```

The `k8s/` manifests are examples. Change them to fit your tools: Helm charts, Argo CD, Flux or plain kubectl.

## Layout

```
plan/          shared by every cloud: answers, checks, address allocation, pod-based node sizing
gcp/           GCP: address split, machine types, Terraform/manifest templates, STEPS.md
flow/          what the web page drives: answers as typed, checks, address plan, sizing; providers.go lists the clouds
web/           the browser frontend: one embedded page plus a small JSON API
cmd/cplan/     wiring only: the -addr flag, then web.Serve
```

Adding a cloud means writing a package like `gcp/` (a `New(plan.Answers)` and a `Render`) and adding one entry to `flow/providers.go`.

## Tests

```bash
make test         # includes terraform fmt + validate on generated output (8 variants)
make test-short   # skip the terraform part (it downloads the google provider)
```

Not covered yet: Autopilot, multi-region, Memorystore, Cloud Armor rules.
