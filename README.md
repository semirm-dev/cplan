# cplan

Plans a Kubernetes platform for you. It asks which cloud, how many environments, which need HA, how many pods you expect, whether you want a database (Postgres or MySQL) and a public entrypoint. Then it suggests the address plan and node sizes and writes the Terraform, Kubernetes manifests and a `STEPS.md` with the exact commands for your names.

It does Google Cloud (GKE), AWS (EKS) and Azure (AKS).

![Planning an AWS platform in cplan: the topology map follows each answer, up to the downloaded zip](docs/demo.gif)

```bash
make                       # list targets
make run                   # questions in the browser on http://localhost:8080, plan downloads as a zip
make dev                   # same with live reload on http://localhost:8090 (air rebuilds on .go/.html changes)
make deploy                # build with Cloud Build and deploy to Cloud Run (REGION=europe-west1, active gcloud project)
```

## What it asks

- **Cloud provider.** GCP, AWS or Azure. Switching keeps your answers, except the ones that differ per cloud (region, machines, ranges).
- **Name prefix, environments, region.** Projects (accounts on AWS, subscriptions on Azure) become `<prefix>-<env>`, Terraform state lives in `<prefix>-tfstate` (on Azure without the hyphens). One more, `<prefix>-ops`, holds what every env shares: the container images and that state.
- **Database:** Postgres or MySQL, managed (Cloud SQL, RDS or Flexible Server) or in the cluster (CloudNativePG for Postgres, MOCO for MySQL), or none.
- **Public HTTPS entrypoint, per env:** load balancer, managed cert, Gateway (with a static IP on GCP). If any env has it, it also asks for a base domain.
- **Shared VPC (GCP and AWS):** a separate project (an account on AWS), `<prefix>-net`, owns the networks and lends each env its own. Envs use their network but can't change it, and they stay apart. Needs an organization. Off by default. Azure doesn't ask: there each subscription owns its network, and you connect them by peering to a hub.
- **Prod per env:** STABLE upgrades and at least 2 NAT IPs (GCP), 30-day DB backups, bigger in-cluster DB, `app.<domain>`. Ticked for an env named `prod`, but any name works.
- **HA per env:** nodes across 3 zones, plus a managed database with a standby or 3 CloudNativePG/MOCO instances, one per zone. Off: everything in the region's first zone (`europe-west1-b`, `eu-west-1a`, Azure zone `1`). On GCP any zone in the region works: change `location` in `envs/<env>/main.tf` before the first apply, since changing it later replaces the cluster.
- **Typical pod size, then machine family and peak pods per env.** These decide node count and machine type, and the form shows the result as you type. Defaults: `e2` for dev and `n2d` for HA envs on GCP, `t3a` and `m6a` on AWS, `Dasv5` and `Dasv6` on Azure, so stg runs what prod runs.
- **Ranges not to use:** common clashes (GCP auto-mode, kubeadm/k3s defaults) plus your own on-prem/VPN ranges.
- **Block per env:** empty takes the suggested block, or type your own (`/12` to `/19`, on AWS `/16` to `/19`, on Azure `/16` to `/22`), e.g. one your network team gave you. It has to start on a multiple of its size (`10.10.32.0/19` works, `10.10.16.0/19` doesn't), and the `?` next to the field lists the valid starts per size. It's checked for overlaps and for room for the env's nodes.

Every answer is checked as you type, and each question says why you'd want it and what we'd pick.

The topology tab opens with all envs: what each one has, what they share and that nothing connects them. Every env also has its own map, redrawn as you answer: what sits inside what, the real ranges, nodes per zone, and how traffic gets in and out. Pick a box to see what it does.

## Address plan

Each env gets a block from `10.0.0.0/8` at `10.10`, `10.20`, `10.30`, and so on. Its size comes from your answers: the smallest block with room for 8 times the nodes the env needs at peak, counting database nodes too. A small dev env gets a `/19` (fits 32 nodes), a busy prod a `/16` (256) or bigger, up to `/12`. You can type your own instead.

The same-size block right after each one stays free for a second region, and `10.0.0.0/16` is kept for a hub or VPN. Nothing overlaps, so you can peer or VPN everything later without renumbering.

On GCP every block is cut up the same way: half for pods (each node takes 128 pod IPs), small slices for nodes, Services, proxy-only and private services, and about a third left free. The plan tab shows each env's slices with their IP counts, and so does `STEPS.md`.

On AWS pods and nodes share subnets, so each of the 3 zones gets a quarter of the block and the last quarter holds the public, database and control plane subnets. A `/16` is the most a VPC takes: that's 339 nodes with HA, 113 without.

On Azure pods get their IPs from a range inside each cluster (`100.64.0.0/14`), so only nodes need room in the block and blocks are much smaller: from a `/22`, which fits 503 nodes. Half the block is for nodes, the other half holds the load balancer and database subnets and free space.

## Output

```
STEPS.md                 address plan, sizing, then bootstrap (login, budgets, state, image registry) → apply → DNS → cluster → database → verify
modules/platform/        one module shared by all envs, a file per concern: cluster, network, database, HTTPS
subscriptions.json       Azure only: your subscription IDs, filled in during bootstrap
envs/<env>/main.tf       backend, provider, sizes, CIDR for that env
kms/<env>/main.tf        GCP only: the key that encrypts the env's Secrets, applied once and never destroyed
k8s/<env>/               Gateway + app wiring (HTTPS), postgres.yaml (CloudNativePG) or mysql.yaml (MOCO)
network/main.tf          Shared VPC only: the host project or network account, applied before the envs
modules/shared-vpc/      Shared VPC only: one env's network, shared with that env
```

The `k8s/` manifests are examples. Change them to fit your tools: Helm charts, Argo CD, Flux or plain kubectl.

## Layout

```
plan/          shared by every cloud: answers, checks, address allocation, pod-based node sizing
gcp/           GCP: address split, machine types, Terraform/manifest templates, STEPS.md
aws/           the same for AWS
azure/         the same for Azure
flow/          what the web page drives: answers as typed, checks, address plan, sizing; providers.go lists the clouds
web/           the browser frontend: one embedded page plus a small JSON API
cmd/cplan/     wiring only: the -addr flag, then web.Serve
```

Adding a cloud means writing a package like `gcp/` (a `New(plan.Answers)` and a `Render`) and adding one entry to `flow/providers.go`.

## Tests

```bash
make test         # includes terraform fmt + validate on generated output, for all three clouds (takes a few minutes)
make test-short   # skip the terraform part (it downloads the google, aws and azurerm providers)
```

Not covered yet: Autopilot, EKS Auto Mode and AKS Automatic, multi-region, managed Redis, Cloud Armor and WAF rules.

The AWS and Azure output passes `terraform validate`, but hasn't been applied to a real account yet. Try it on a dev env first.
