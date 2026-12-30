# cplan

You answer a few questions about the Kubernetes platform you want, and cplan gives you a zip with the Terraform, some Kubernetes manifests and a `STEPS.md` that walks you through setting it all up, using your names. Think Spring Initializr, but for the platform under your apps.

It works with AWS (EKS), GCP (GKE) and Azure (AKS). Azure is still WIP. The AWS and Azure output passes `terraform validate`, but nobody has applied it to a real account yet, so try a dev env first.

![Planning an AWS platform in cplan: the topology map follows each answer, up to the downloaded zip](docs/demo.gif)

## Running it

```bash
make run      # open http://localhost:8080, answer the questions, download the zip
make dev      # same, with live reload on http://localhost:8090
make deploy   # deploy to Cloud Run (REGION=europe-west1, uses your active gcloud project)
make          # list all targets
```

## The questions

- **Cloud.** GCP, AWS or Azure. You can switch later and keep most answers. Only the cloud-specific ones (region, machines, ranges) reset.
- **Prefix, envs, region.** Each env gets its own project (an account on AWS, a subscription on Azure) called `<prefix>-<env>`. There's also an operations project for shared things like container images and Terraform state: a new `<prefix>-ops` by default, or one of your envs (say prod) if you'd rather not create another. The state bucket is `<prefix>-tfstate` (no hyphens on Azure).
- **Database.** Postgres, MySQL or none. Managed (Cloud SQL, RDS, Flexible Server) or in the cluster (CloudNativePG for Postgres, MOCO for MySQL).
- **Public HTTPS, per env.** A load balancer, a managed cert and a Gateway (plus a static IP on GCP). If you turn it on anywhere, it'll ask for your domain too.
- **GitHub Actions.** Off by default. Tick it and give your app repo (`owner/repo`), and you get a `ci/` root that lets that repo's `main` branch push images to the registry in ops, with no stored keys, plus a workflow to copy into the repo. Your test commands and the deploy step are left as placeholders.
- **Shared VPC (GCP and AWS only).** All networks live in one `<prefix>-net` project (or account on AWS), and each env gets its own network from there. Your network team manages them in one place, and the envs can't mess with them. It needs an organization, so it's off by default. Azure skips this question because networks there work differently: each subscription has its own network, connected to a hub by peering.
- **Prod, per env.** Turns on the safer settings: STABLE upgrades, 2+ NAT IPs on GCP, 30-day DB backups, a bigger in-cluster DB, and `app.<domain>`. It's ticked for an env called `prod`, but you can tick it for any env.
- **HA, per env.** Nodes spread over 3 zones, plus a bigger DB with a standby (managed) or 3 DB instances, one per zone (in-cluster). On Azure it also turns on the cluster uptime SLA. Without HA everything lands in the region's first zone (`europe-west1-b`, `eu-west-1a`, Azure zone `1`). On GCP you can pick another zone by changing `location` in `envs/<env>/main.tf`, but do it before the first apply, since changing it later replaces the cluster.
- **Pod size, machine family, peak pods.** This sets how many nodes you get and how big they are, and you see the result as you type. Default families are `e2` for dev and `n2d` for every other env on GCP, `t3a`/`m6a` on AWS, and `Dasv5`/`Dasv6` on Azure, so stg runs on the same machines as prod.
- **Ranges to avoid.** Common clashes (GCP auto-mode, kubeadm/k3s defaults) are already in there. Add your on-prem or VPN ranges.
- **Block per env.** Leave it empty and you get the suggested one, or type your own, like one your network team gave you. Sizes are `/12` to `/19` on GCP, `/16` to `/19` on AWS and `/16` to `/22` on Azure. A block has to start on a multiple of its size, so `10.10.32.0/19` is fine but `10.10.16.0/19` isn't. Click the `?` next to the field to see what starts are valid. cplan checks it for overlaps and makes sure your nodes fit.

Answers are checked as you type, and every question tells you why it matters and what cplan would pick.

The topology tab shows all your envs on one map: what each one has, what they share, and that they're not connected to each other. Click an env to see its own map with the real ranges, nodes per zone and how traffic gets in and out. Click any box to see what it does.

## How addresses get picked

Envs get blocks out of `10.0.0.0/8`, starting at `10.10`, then `10.20`, `10.30` and so on. Each block is the smallest one that fits 8x the nodes the env needs at peak, DB nodes included.

How many nodes a block holds depends on the cloud:

| Cloud | Suggested blocks | Smallest holds | Largest holds |
|---|---|---|---|
| GCP | `/19` to `/12` | 32 nodes | 4,096 nodes |
| AWS | `/19` to `/16` | 14 nodes, 42 with HA | 113 nodes, 339 with HA |
| Azure | `/22` or `/21` | 503 nodes | 1,000 nodes |

On AWS a `/16` is the most a VPC takes, so big envs get less than 8x there.

The same-size block right after each env stays free in case you add a second region, and `10.0.0.0/16` is saved for a hub or VPN. Nothing overlaps, so you can peer or VPN things together later without renumbering anything.

How a block gets split depends on the cloud:

- **GCP.** Half goes to pods (128 pod IPs per node), small slices go to nodes, Services, proxy-only and private services, and about a third stays free.
- **AWS.** Pods and nodes share subnets. Each of the 3 zones gets a quarter, and the last quarter holds the public, DB and control plane subnets. A VPC tops out at `/16`, which is 339 nodes with HA or 113 without.
- **Azure.** Pods get IPs from a range inside the cluster (`100.64.0.0/14`), so the block only needs room for nodes and can be much smaller. Even a `/22` fits 503 nodes. Half is for nodes, the rest is load balancer and DB subnets plus free space.

You can see the slices and their IP counts in the plan tab and in `STEPS.md`.

## What you get

```
STEPS.md                 the address plan and sizing, then every command: bootstrap → apply → DNS → cluster → database → check
.gitignore               keeps `.terraform/`, plan files and local state out of git
modules/platform/        one module for all envs, one file per thing: network, cluster, database, HTTPS, backups
modules/platform/lbc-policy.json   AWS only: IAM policy for the AWS Load Balancer Controller
subscriptions.json       Azure only: your subscription IDs, you fill them in during bootstrap
envs/<env>/main.tf       backend, provider, sizes and CIDR for that env
kms/<env>/main.tf        GCP only: the key that encrypts the env's Secrets. Apply once and never destroy it
billing/main.tf          GCP only, if you set a budget: the monthly budget alerts (AWS and Azure create them with each env)
k8s/<env>/               Gateway and app wiring (HTTPS), postgres.yaml (CloudNativePG) or mysql.yaml (MOCO)
network/main.tf          Shared VPC only: the network project or account, applied before the envs
ci/main.tf               GitHub Actions only: lets your app repo push images to the registry, no stored keys
.github/workflows/app.yaml   GitHub Actions only: test, build, scan, push and sign; tests, e2e and deploy are placeholders
modules/shared-vpc/      Shared VPC only: one env's network, shared with that env
```

Treat the `k8s/` files as examples. Adapt them to whatever you use: Helm, ArgoCD, Flux or plain kubectl.

## tfdep

A missing `depends_on` on an IAM grant or API usually passes `plan`, sometimes even `apply`, and then breaks on a fresh env. `tfdep` catches those. Point it at a folder of `.tf` files:

```bash
go run ./cmd/tfdep path/to/terraform
```

It exits with 1 if it finds something, and 2 if it can't read the files. Each release ships a prebuilt binary, and `STEPS.md` tells you to run it after you change the generated Terraform. It doesn't check grants and resources that live in different modules yet.

## Code layout

```
plan/          shared by all clouds: answers, checks, address allocation, node sizing
gcp/           GCP: address split, machine types, templates, STEPS.md
aws/           same for AWS
azure/         same for Azure
flow/          what the web page talks to; providers.go lists the clouds
web/           the frontend: one embedded page and a small JSON API
tfdep/         the depends_on checker
cmd/cplan/     starts the web server (-addr flag)
cmd/tfdep/     the tfdep CLI
```

To add a cloud, write a package like `gcp/` (a `New(plan.Answers)` and a `Render`) and add it to `flow/providers.go`.

## Tests

```bash
make test         # everything, including terraform fmt + validate and tfdep on the generated output (a few minutes)
make test-short   # skip the terraform part, so no provider downloads
```

## Not there yet

- ArgoCD for GitOps
- An observability stack (Grafana, OpenTelemetry Collector, Prometheus with Thanos, Loki with external volumes, Jaeger with Elasticsearch)
- Keycloak for SSO (for ArgoCD and Grafana)
- Multi-region
- Cloud Armor and WAF rules

See [BACKLOG.md](BACKLOG.md) for what's next.
