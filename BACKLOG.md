# Backlog

What a new project usually needs next, beyond what cplan generates today (network, GKE,
EKS or AKS, Postgres or MySQL, HTTPS entrypoint). Most important first.

## 1. CI/CD access

Let GitHub Actions (or another CI) deploy without long-lived keys.

- Done in v0.33.0: a GitHub repo can push images to the ops registry through OIDC (`ci/`), with an
  example app workflow. Deploys are left to Argo CD or Flux, which cplan doesn't install yet.
- Still open: CI that runs Terraform. A plan identity for pull requests (read-only) and an apply
  identity for `main` per env, plus a `.github/workflows/terraform.yml`. Without it, platform changes
  run from someone's laptop with personal credentials.
- Bootstrap (projects, state bucket, image registry) is gcloud, aws or az commands in STEPS.md. A
  `bootstrap/` Terraform root, applied once with local state and then moved into the bucket it creates,
  would also create the Terraform CI identities above, which can't live in the env roots they apply.
- GitLab: same roots, different trust conditions.

## 2. Basic alerts

- Uptime checks on the public hostnames, and alerts on error rate and node pool saturation.
- Budgets per env are in Terraform when set under advanced; uptime and error-rate alerts are not.
- Cheap to add, expensive to forget.

## 3. DNS in Terraform

Today STEPS.md tells you to add two records per env by hand: one for the app and a CNAME that
proves you own the name.

- Cloud DNS on GCP, Route 53 on AWS, Azure DNS on Azure (one CNAME, known after the apply).
- Manage the zone, or a delegated subdomain, in Terraform.
- Create the certificate record, and on GCP the A record. On AWS the load balancer's name only exists
  once the Gateway does, so that one needs ExternalDNS or stays manual.
- Removes the manual DNS step from the setup.

## 4. Who can do what

IAM for people, not just workloads.

- Groups such as platform-admins, developers and read-only, bound per project or account.
- Production narrower than dev, e.g. developers read-only in prod.
- Today access is whatever the person who creates the projects grants by hand.

## 5. The hub network

`10.0.0.0/16` is reserved for the hub, but nothing is built there yet.

- A hub VPC, with VPN, Interconnect or Direct Connect to on-prem or the office.
- Peering, Network Connectivity Center or a Transit Gateway between the hub and each env.
- Shared services that live there: CI runners, registry mirror, monitoring, bastion.
- Only worth building once something actually needs to connect.

## Nice to have

Gaps compared to similar tools (Google's Cloud Foundation Fabric, the official GKE Terraform
module, Cluster.dev). No order.

- **Answer file.** Write the answers to `cplan.yaml` next to `STEPS.md`, and let cplan read it
  back (prefilled web page, or no questions at all) to add an env like `staging` later. Today every
  download starts from scratch. Allocation is already deterministic and each env can pin its
  block, so existing envs keep their ranges.
- **Official GKE module.** Generate code that uses `terraform-google-modules/kubernetes-engine`
  instead of our own cluster code in `modules/platform`, so Google keeps the GKE details up to date.
- **Multi-region.** The same-size block after each env is already kept free for a second region.
- **Pick the zones.** Every non-HA env lands in the region's first zone, so one zone outage takes them all down.
  Ask for the zone per env, and optionally a second one for nodes (`node_locations` on the GKE pool, already
  there as a comment).
- **Cloud Armor, AWS WAF and Azure WAF rules** on the public entrypoint (rate limiting, basic WAF).
- **Google provider 8.x.** GCP pins `~> 7.0`. 8.x deprecates `remove_default_node_pool`; its replacement,
  `initial_node_count = 0`, needs GKE 1.36.4-gke.1469000 or newer.

## Done

- **v0.5.0: web frontend.** `make run web` asks the same questions in the browser, shows the
  address plan, sizing, STEPS.md and the file list as you type. It opens the system's default
  browser.
- **v0.5.0: shared `flow` package.** Answers, checks, the address plan, sizing, review checks,
  writing files and the provider list moved out of the TUI into `flow/`. `tui/` and `web/` only
  bind fields and render, so another frontend is one package plus a branch in `cmd/cplan`.
- **v0.6.0: web downloads a zip.** The web page downloads the plan as
  `<prefix>-infra.zip` instead of writing to `OUT`, so nothing is written on the machine
  running the server.
- **v0.6.0: opt-in Postgres and HTTPS.** Both start off and the domain starts empty, so a plan
  only gets a database or a public entrypoint when someone asks for it.
- **v0.6.1: only offered keep-clear ranges count.** A range the page doesn't offer, or a
  malformed one, is ignored instead of crashing the request.
- **v0.7.0: Shared VPC.** Opt-in. The host project `<prefix>-net` owns one VPC per env
  (`network/`, `modules/shared-vpc`), attaches the env projects and grants GKE what it needs
  there. The address plan is unchanged.
- **v0.7.0: "why" on the web page.** The TUI's "why" texts per field moved to `flow.Whys`;
  the page shows the focused field's in a box under each step.
- **v0.8.0: HTTPS per env.** HTTPS is a column next to HA and Spot instead of one switch, so
  dev can stay internal and skip the load balancer's cost. The domain is asked on the
  Environments step and only required when an env has HTTPS. The module's HTTPS resources now
  use `count`, so their addresses gained `[0]`.
- **v0.8.1: "Keep clear" is now "Don't use".** Clearer label for the ranges cplan never
  hands out.
- **v0.9.0: Services range is a `/20`.** 4,096 Services per cluster instead of 1,024, at
  `x.x.32.0/20`. It can't be resized after the cluster exists, so it starts at GKE's default
  size. Changes the generated network, so existing clusters would be replaced.
- **v0.9.1: `make dev`.** The web page with live reload (air) on `:8090`.
- **v0.9.3: fewer steps and tabs.** Peak pods moved into the Environments step, next to the
  pod size and machines that decide the nodes, in the web page and the TUI. The web Overview
  shows the address plan inside the plan tab.
- **v0.9.4: tidier env table.** Even columns, short headers and a CSS bar for the nodes.
- **v0.9.6: clearer review checks.** The machine warning says what it means ("stg has HA but
  runs e2-standard-8 while prod runs e2-standard-16: it won't catch problems specific to
  prod's machines"), and the ranges check says "don't use" like the page.
- **v0.9.7: pod size and machines first.** They sit above the env table (web) and the grid
  (TUI), so the nodes column shows the result of what was just picked.
- **v0.10.0: MySQL.** The database choice adds Cloud SQL MySQL (8.4) and MOCO, a MySQL
  operator in the cluster, next to Cloud SQL Postgres and CloudNativePG. MOCO backs up to GCS
  with Workload Identity; the bucket expires old backups and the backup identity can't delete.
- **v0.10.1: webhook firewall with Shared VPC.** STEPS.md looks up and creates the webhook
  firewall rule in the host project, where the network and GKE's rules live.
- **v0.11.0: block size from the load.** Env blocks aren't fixed `/16`s any more: the
  suggestion is the smallest `/19` to `/12` with room for 8 times the env's peak nodes, and a
  pinned block can be any size in that range. Shared VPC moved to the Network step.
- **v0.11.1 - v0.11.2: block sizes explained.** IP counts next to every range in STEPS.md, a
  size legend, and why each env got its block. Database nodes count toward the size, since
  they take pod IPs too.
- **v0.12.0: web only.** The terminal UI is gone; `cplan` serves the web page (`-addr`) and
  the `-web` and `-out` flags were removed. The plan tab shows how each env block is cut up.
- **v0.12.1: clearer plan tab.** Each number shows up once: the top table lost BLOCK and POD
  RANGE, the address plan is the 10.0.0.0/8 map, and the IP legend sits on the Network step.
- **v0.13.0: misaligned blocks rejected.** A typed block that doesn't start on a multiple of
  its size used to be rounded down quietly; now it's an error that names the two nearest valid
  blocks. An env smaller than another gets a note that its slices sit at other offsets. Also a
  Dockerfile and `make deploy` for Cloud Run.
- **v0.14.0: valid starts popup.** A `?` next to the block field shows, per size, which part
  of the address must be a multiple of what, its IPs and the nodes it fits. It replaces the
  separate IP legend tables.
- **v0.15.0: file descriptions.** The files tab says what each generated file is for; the IP
  legend went away.
- **v0.15.1: k8s manifests are examples.** STEPS.md and the README say to adapt them to your
  tools (Helm, ArgoCD, Flux or kubectl).
- **v0.16.0: animations.** Hover and press feedback on buttons, nav, tabs and inputs, and step
  changes fade in. Off with reduced motion.
- **v0.17.0: prod checkbox and hardening.** Prod behavior (release channel, backups, NAT IPs,
  DB size, `app.<domain>`) follows a per-env checkbox instead of the name `prod`. TLS 1.2+ SSL
  policy on the Gateway, `prevent_destroy` on static IPs, ADC login and bucket public access
  prevention in STEPS.md, notes on lock files and module pinning.
- **v0.18.0: machine family per env.** A dropdown per env replaces the global one: `e2` for
  dev, `n2d` for HA envs so stg matches prod; the review check compares families. STEPS.md
  adds budgets, a shared Artifact Registry repo in `<prefix>-ops`, CI and logging-cost notes,
  and HTTPS checks for every env with HTTPS. Same-namespace traffic allowed in `app`, a warning
  when only prod has HTTPS, and non-prod GKE upgrades on weekdays.
- **v0.22.0: AWS.** EKS with managed node groups, one account and VPC per env, RDS or CloudNativePG/MOCO,
  HTTPS through the AWS Load Balancer Controller's Gateway API, and Shared VPC with a network
  account that shares subnets. Same questions as GCP. New demo GIF.
- **v0.23.0: Azure.** AKS with Cilium and overlay pod IPs, one subscription and network per env, Flexible
  Server or CloudNativePG/MOCO, HTTPS through Application Gateway for Containers with a Let's Encrypt
  certificate. Same questions as GCP and AWS, minus Shared VPC, which isn't how Azure networks are built.
- **v0.24.0: topology tab.** A map per env on every cloud: project, network, load balancer, NAT, nodes per
  zone, database and control plane, with their ranges and the traffic between them. It follows the answers.
- **v0.25.0: all envs on one map.** The topology tab comes first and opens with every env, the shared ops
  project and the free hub range. Picking an env opens its map. With Shared VPC, the project that owns the
  networks gets its own box.
- **v0.25.1: what ops holds.** The ops box on the map shows the container images and the Terraform state.
- **v0.25.2: bold text in the STEPS.md tab.** It used to show the raw asterisks. New demo GIF with the topology map.
- **v0.27.0: the module is called `platform`.** `modules/gke-network`, `eks-network` and `aks-network` became
  `modules/platform` on every cloud, since it also holds the cluster, the database and HTTPS. The state path and
  the STEPS.md title follow. STEPS.md explains why each env has one state and how to split the database out later.
- **v0.27.1: fixes from reviewing generated plans.** The GCP health check names its port the way GKE requires,
  GCP node pools stop at 1,000 nodes per zone, malformed domains are rejected, and the AWS machine type check
  looks at the zones Terraform uses.
- **v0.28.0: Terraform split by concern, and the GKE key in its own root.** `modules/platform/main.tf` became
  one file per concern on every cloud (`network.tf`, `cluster.tf`, `rds.tf`, `backups.tf`, ...), and a feature
  that's off gets no file. GCP's Secrets key lives in `kms/<env>`, applied once, so an env can be destroyed and
  rebuilt. GCP and Azure envs grant their nodes registry pull access in Terraform, so the registry is created at
  bootstrap; Azure's `subscriptions.json` now holds the ops subscription too. New demo GIF.
- **v0.28.1: AWS creates its image registry at bootstrap**, like GCP and Azure, before the first env apply.
- **v0.28.2: logging pinned for production.** EKS also sends API server logs to CloudWatch. GKE pins workload
  logs and managed Prometheus on, and leaves its default metric packages alone.
- **v0.29.0: `tfdep` checks `depends_on`.** A new binary in each release finds resources that start before the
  IAM grants or GCP APIs they need. cplan's tests run it on every generated plan, and STEPS.md tells you to run
  it after editing the Terraform. It found GKE node pools not waiting for registry pull access, now fixed.
- **v0.30.0: `tfdep` covers more resources.** It also checks Cloud Run, Cloud Functions, VMs, Lambda, Fargate,
  IRSA add-ons, RDS monitoring, Container Apps and Postgres Flexible Server, and GCP resources encrypted with a KMS
  key (GKE secrets and boot disks, Cloud SQL, buckets, Pub/Sub, Artifact Registry, BigQuery, disks) that don't wait
  for the key's grant. Grants and resources in different modules are still not checked.
- **v0.30.1: GKE's authorized networks no longer list the node range** (`vpc-nodes`).
- **v0.30.2: every generated Terraform variable has a `description`**, and the GKE node pool shows how to spread nodes over chosen zones (`node_locations`).
- **v0.30.3: the GKE `node_locations` note gives the right default** (the cluster's zones: all for HA, one otherwise).
- **v0.30.4: the README says where non-HA envs run** (the region's first zone) and how to pick another on GCP.
- **v0.30.5: the GKE cluster drops a redundant `depends_on`** on the APIs; it already waits for them through the KMS grant.
- **v0.30.6: the GCP `ha` variable says what it does** (Cloud SQL availability and tier; the cluster's zones come from `location`).
- **v0.30.7: a plainer README** that also covers `tfdep`, and every cloud's `ha` variable lists all it changes (bigger database, Azure's uptime SLA).
- **v0.30.8: the page opens in the light theme**; dark is only on when you pick it, no longer following the system.
- **v0.30.9: the page has a favicon**: a 2×2 grid of address blocks, one highlighted, in the page's colours.
- **v0.30.10: AWS and Azure are marked WIP** in the cloud picker, since they are not tested and polished yet.
- **v0.31.0: monthly budget alerts per env**, set under advanced with up to 5 alert emails. Terraform creates them: in `billing/` on GCP (only its applier needs billing rights), in the env roots on AWS and Azure. The advanced box is outlined and aligned, and the domain field sits right under the env table.
- **v0.32.0: the operations project is optional**: under network, keep a new `<prefix>-ops` or put the Terraform state and images in one of your envs (say prod). STEPS.md then skips creating it and warns that deleting that env's project loses every env's state.
- **v0.32.1: cplan is pitched as an initializr for Kubernetes platforms**, and the README lists what is coming next: ArgoCD, an observability stack and Keycloak SSO. Autopilot and managed Redis are off the backlog.
- **v0.32.2: the README is up to date**: AWS and Azure are marked WIP at the top, `billing/` is listed under what you get, and the default machine families are described correctly.
- **v0.33.0: GitHub Actions can push images without stored keys**: tick it and give `owner/repo`, and you get a `ci/` root in ops (Workload Identity Federation on GCP, an OIDC role on AWS, a managed identity on Azure) that only that repo's `main` may use, to push to the registry and nothing else, plus a workflow that scans, tests, builds, pushes and signs. Tests, e2e and deploy are placeholders.
- **v0.33.1: STEPS.md covers Terraform state locks**: what to do when an apply can't get the state lock, and how to recover when one ends with "Failed to save state". The AWS backends say why `use_lockfile` is there.
- **v0.33.2: GitHub Actions can log in to AWS and Azure from newer repos**: GitHub puts IDs in the token subject of repos created, renamed or transferred after 15 July 2026, so the `ci/` trust built from the repo name rejected them. STEPS.md now looks the subject up into `ci/terraform.tfvars`, and Terraform checks it names your repo. Downloaded an AWS or Azure zip with GitHub Actions before this? Download it again.
- **v0.34.0: Spot envs on GCP and AWS get on-demand system nodes**, one small node per zone, so DNS, add-ons and database operators survive losing Spot nodes. Spot nodes are now tainted: app pods need the toleration STEPS.md shows. Already running an env on Spot? Add it to your apps before you apply.
- **v0.34.1: the AWS map shows public and private subnets**: the NAT gateway and load balancer sit in the public subnets, behind an internet gateway on the VPC's edge, as the Terraform already built them.
- **v0.34.2: the maps show each cloud's real network**: public and private subnets per zone on AWS, one subnet across the zones with its node, pod and Service ranges on GCP and Azure. Cloud SQL is drawn outside the VPC, behind its peering, and Azure's load balancer in its own subnet.
- **v0.34.3: on the GCP and Azure maps the control plane arrow stops at the node subnet**, instead of pointing at one zone's nodes.
- **v0.34.4: STEPS.md says how to rename a taken project, bucket or account everywhere it appears**, not only in `envs/`, and names the right file for the AWS flow logs buckets. The go-live list for AWS and Azure now reminds you to limit who can reach the cluster's API.
- **v0.34.5: the GCP steps name the cluster in every command that applies a file from `k8s/`**, so the dev database can't land in prod. They also say to delete the Gateway before tearing an env down, and the AWS steps say the backup buckets need free names too.
- **v0.34.6: clearer notes in STEPS.md**: switch to the right cluster before the Helm installs, and which AWS bucket names must be free.
- **v0.34.7: AWS is the default cloud**: first in the picker and no longer marked WIP. Azure still is.
- **v0.34.8: the `app` namespace rejects pods that reach into the node**: `hostNetwork`, `hostPID`, `hostPath` and `privileged`, through the `baseline` Pod Security level. Already running an env? Check your apps before you apply the new `app.yaml`: running pods stay, but ones that use these can't start again.
- **v0.35.0: safer AWS and Azure defaults**: cplan asks which public ranges `kubectl` connects from, and Terraform stops until they're set, instead of letting every IP in. On AWS, envs with RDS can be torn down and rebuilt more than once, the KMS key no longer blocks a destroy, and only the network add-on can change network interfaces. On Azure, only the cluster can reach the managed database. Already running an env? Set `kubectl_cidrs` first, and expect the RDS security group to be replaced.
- **v0.35.1: GCP budgets for several envs pass `terraform fmt -check`**: `billing/main.tf` was misaligned when env names differ in length, like dev and prod. Only the formatting changes.
- **v0.35.2: the maps show how nodes reach the control plane**: the arrow between them points both ways, and the control plane's text names the path: small subnets on AWS, a private address in the VPC on GCP, the NAT gateway on Azure.
- **v0.35.3: every generated Terraform block says what it is and why it's there**, in a short comment above it. Left `kubectl` access empty on AWS or Azure? `kubectl_cidrs` is now an empty list to fill in, so editors no longer report a missing argument. Terraform still stops until it's set.
- **v0.36.0: more room in the networks**: on AWS, 15/16 of each private subnet is reserved for pod IPs, so node IPs can't break up the blocks of 16 pods need. On Azure, the suggested block is always a `/21`, with space left for more subnets. Azure is no longer marked WIP and comes second in the picker. Already running an Azure env? Type in its current block before you generate again, or its subnets move.
