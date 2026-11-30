# Backlog

What a new project usually needs next, beyond what cplan generates today (network, GKE,
Postgres, HTTPS entrypoint). Most important first.

## 1. CI/CD access

Let GitHub Actions (or another CI) deploy without long-lived service account keys.

- Workload Identity Federation: a pool and provider that trusts the CI's OIDC tokens, bound
  to a deploy service account per env.
- Artifact Registry for container images, one per platform or per env.
- Without it, deploys run from someone's laptop with personal credentials.

## 2. Budgets and basic alerts

- A billing budget per project with email alerts at, e.g., 50%, 90% and 100%.
- Uptime checks on the public hostnames, and alerts on error rate and node pool saturation.
- Cheap to add, expensive to forget.

## 3. Cloud DNS in Terraform

Today STEPS.md tells you to add an A record and a CNAME (certificate authorization) per env by
hand.

- Manage the zone, or a delegated subdomain, in Terraform.
- Create the records from the ingress IP and the DNS authorization outputs.
- Removes the manual DNS step from the setup.

## 4. Who can do what

IAM for people, not just workloads.

- Groups such as platform-admins, developers and read-only, bound per project.
- Production narrower than dev, e.g. developers read-only in prod.
- Today access is whatever the person who creates the projects grants by hand.

## 5. The hub network

`10.0.0.0/16` is reserved for the hub, but nothing is built there yet.

- A hub VPC, with VPN or Interconnect to on-prem or the office.
- Peering or Network Connectivity Center between the hub and each env.
- Shared services that live there: CI runners, registry mirror, monitoring, bastion.
- Only worth building once something actually needs to connect.
