package flow

import (
	"maps"
	"strings"
)

// Why explains one field: what it does, what it costs, what most teams pick and what
// cplan does with the answer.
type Why struct {
	Title string
	Text  string
}

// Whys are the explanations per field, keyed like the web page's fields. Frontends add
// live details (region info, sizing, the env a cell is for) themselves.
func (s *State) Whys() map[string]Why {
	one := strings.TrimSuffix(s.Prov.Boundary, "s")
	whys := map[string]Why{
		"ops": {"Operations " + one, "The " + one + " for what every env shares: the Terraform state of all envs and " +
			"the container registry they pull images from.\n\n" +
			"New: a separate <prefix>-ops, the default. No env's access or teardown can touch it.\n\n" +
			"An env, usually prod: one " + one + " less to create and pay for. But whoever applies any env then needs " +
			"access to it, and deleting it loses every env's state."},
		"prefix": {"Name prefix", "Every environment gets its own cloud project, <prefix>-<env>: a hard boundary for " +
			"access, quotas and mistakes. Terraform keeps its state in a bucket called <prefix>-tfstate.\n\n" +
			"Project and bucket names are global across every customer of the cloud, so pick something unique " +
			"to your org: 3-20 lowercase letters, digits or hyphens."},
		"envs": {"Environments", "Comma-separated, least important first. Terraform is applied in this order, " +
			"so a change reaches dev before prod. Each env gets its own project, network and cluster.\n\n" +
			"Most teams run dev,stg,prod and keep stg shaped like prod, so upgrades get tested there first."},
		"region": {"Region", "Every environment uses the same region, so stg behaves like prod. Pick the one " +
			"closest to your users that has the services you need."},
		"database": {"Database", s.Prov.ManagedDB + " (Postgres or MySQL): the cloud runs failover, patching, backups " +
			"and point-in-time recovery. Private IP only. Costs more and gives less control (extensions, superuser). " +
			"The safe default.\n\n" +
			"CloudNativePG (Postgres) or MOCO (MySQL): an operator inside the cluster, on its own nodes, backing up to " +
			"object storage. Cheaper and fully yours, but failover drills, restores and major upgrades become your job.\n\n" +
			"Postgres or MySQL? Postgres, unless your app or team already depends on MySQL.\n\n" +
			"None: no database, or it lives somewhere else."},
		"https": {"Public HTTPS", "Creates a static IP, a managed TLS certificate and a Gateway that redirects " +
			"HTTP to HTTPS. The Gateway is a cloud load balancer, billed per env.\n\n" +
			"On for anything people reach from the internet. Off for internal-only envs, or when another edge " +
			"(a CDN, an existing load balancer) already takes the traffic. Many teams keep dev internal."},
		"domain": {"Domain", "A prod env serves app.<domain>, every other env app.<env>.<domain>.\n\n" +
			"After applying, you add an A record per env pointing at its IP, and a CNAME that proves you own the " +
			"domain so the certificate can be issued. STEPS.md lists both. Only envs with HTTPS on get a hostname."},
		"ci": {"GitHub Actions", "Lets GitHub Actions push your app's images to the registry in the operations " + one +
			" without stored keys. cplan adds a ci/ Terraform root for that access, and a workflow that scans for secrets, " +
			"tests, builds, scans the image, pushes and signs it. Your test commands and the deploy step are placeholders " +
			"to fill in.\n\nOff: no CI access is set up for now. Tick it later and download again: it only adds files."},
		"githubRepo": {"GitHub repo", "The repo, as owner/repo, whose workflow may push. GitHub signs a short-lived " +
			"token for each run, and only the main branch of this repo, running .github/workflows/app.yaml, can trade " +
			"it for push access. Pull requests, forks and other workflows can't."},
		"sharedVpc": {"Shared VPC", "One host project, <prefix>-net, owns every env's network; the env projects " +
			"attach to it and only run the clusters and databases. A central team can then own routing, firewall " +
			"and NAT for all envs.\n\nNeeds a GCP organization. Common in bigger orgs. Off: each env project owns " +
			"its own network, the simpler default."},
		"prod": {"Prod", "Marks a production env. It gets the STABLE GKE release channel (dev and test envs on " +
			"REGULAR get each upgrade first), at least 2 NAT IPs, 30-day database backups instead of 7, bigger " +
			"database machines and denser flow log sampling. With HTTPS it serves app.<domain>.\n\n" +
			"Tick it for every env that serves real users, whatever its name."},
		"ha": {"HA", "A regional cluster: control plane and nodes spread over 3 zones. It survives " +
			"a zone outage and the Kubernetes API stays up during upgrades. A managed database gets a standby " +
			"in another zone; CloudNativePG or MOCO run 3 instances, one per zone.\n\nCosts roughly 2-3x the nodes " +
			"and database. Off: the env runs in the region's first zone.\n\nMost teams: on for prod and stg (so stg tests what prod runs), off for dev."},
		"spot": {"Spot", "Spare cloud capacity at 60-91% off. The cloud can take a node back at any " +
			"time with 30 seconds' warning; its pods restart on another node, so the app blips briefly. cplan " +
			"adds a small on-demand node per zone for DNS and add-ons. Pods only land on Spot if they say they tolerate it: " +
			"STEPS.md has the lines to add.\n\nMost teams: on for dev, off for prod. Run at least 2 " +
			"replicas of anything that must stay up."},
		"podSize": {"Typical pod", "What an average app pod asks for in resources.requests. It decides how many " +
			"pods fit on a node, so the machine size and node count per env.\n\n" +
			"Small: lean Go or Node APIs, workers. Medium: typical Python or JVM services. Large: heavy JVM, data " +
			"processing. Not sure? Medium."},
		"machines": {"Machines", "The machine family for the env's app nodes; cplan picks the size. Keep stg on " +
			"prod's family, so it catches what prod would hit.\n\nMost teams: e2 for dev, n2d for stg and prod.\n\n" +
			"e2: cheapest list price, older CPUs, no sustained-use discount; fine for dev. n2d: AMD, a bit more than e2 at list " +
			"price but steadier, and an automatic sustained-use discount closes most of the gap; balanced prod. t2d: a full physical core per " +
			"vCPU; strong for scale-out web and APIs. n4: newest Intel, boots from Hyperdisk (cplan sets that)."},
		"pods": {"Peak pods", "Every replica of every service at the busiest moment; with an HPA, use its max. Leave out " +
			"Kubernetes' own system pods. A rough guess is fine: the autoscaler moves between min and max.\n\n" +
			s.Prov.SizingHelp},
		// nodeMin shares this one.
		"nodeMax": {"Nodes", "The autoscaler's range for the env's app nodes. Grey is what cplan calculated from " +
			"peak pods; type a number to override it, clear it to go back. Min is what you always pay for: 1 keeps dev " +
			"cheap overnight, more means prod's baseline traffic never waits for a new node. Max is the ceiling: it must " +
			"fit your peak pods and stay within the env block's node limit. HA counts come in threes, one per zone."},
		"budget": {"Budget", "A monthly amount for the env, in your billing currency (USD on AWS). Terraform creates " +
			"a budget for it that emails the alert email at 50%, 90% and 100% of spend. It only alerts: nothing " +
			"stops when you go over. Empty: no budget."},
		"email": {"Alert email", "Who gets the env's budget alerts; required with a budget. One address or up to 5, comma-separated. Prefer a shared list like ops@ over a personal address, so alerts still land when someone is away or leaves."},
		"maxPods": {"Max pods per node", "The most pods one node may run, whatever their size. Most teams keep " +
			"the default. GKE gives each node twice this in pod IPs, rounded up to a power of 2, so a higher cap means " +
			"fewer nodes fit the env's block: 64 gives each node a /25, 110 a /24 and half the nodes. Raise it only for " +
			"big machines running many small pods; about 10 go to system pods. It can't change once the cluster exists " +
			"without a new node pool."},
		"avoid": {"Don't use", "10.x ranges other tools use by default. Once networks get connected (VPN, " +
			"peering, interconnect), overlapping ranges can't reach each other, and fixing that means renumbering. " +
			"Ticked ranges are never handed out.\n\nGCP default VPCs: every project's auto-mode network, ticked by " +
			"default. kind/kubeadm, flannel, k3s: only if you'll route to self-managed clusters.\n\nRanges outside " +
			"10.0.0.0/8 (home Wi-Fi, Docker, AWS default VPCs, Tailscale) never clash with this plan."},
		"other": {"Other ranges", "Ranges already in use anywhere your clusters might connect to: on-prem, " +
			"other clouds, VPNs, partners. Your network team knows. Comma-separated, empty if none. They're left unused " +
			"like the ticked ones."},
		"kubectlCidrs": {"kubectl access", "The public IP ranges your office or VPN connects from, comma-separated. The " +
			"clusters' API only answers those; you still have to log in. One IP is 203.0.113.7/32.\n\nDon't know yet? " +
			"Leave it empty and fill in kubectl_cidrs in each envs/<env>/main.tf later: Terraform won't run without it."},
		"blocks": {"Block", "Empty takes the suggestion, which moves as you change pods, machines or HA, exclude ranges or pin other " +
			"blocks. Type a size like /18 to let cplan place it, or a CIDR from 10.0.0.0/8 to pin it, e.g. one your network team assigned.\n\n" + s.Prov.SplitHelp},
	}
	maps.Copy(whys, s.Prov.Whys)
	if s.Prov.SharedHelp == "" {
		delete(whys, "sharedVpc")
	}
	if !s.Prov.PublicAPI {
		delete(whys, "kubectlCidrs")
	}
	return whys
}

// awsWhys are the fields that work differently on AWS; the common texts describe GCP.
var awsWhys = map[string]Why{
	"prefix": {"Name prefix", "Every environment gets its own AWS account, <prefix>-<env>: a hard boundary for " +
		"access, quotas and mistakes. Terraform keeps its state in a bucket called <prefix>-tfstate, in the account <prefix>-ops.\n\n" +
		"Bucket names are global across every customer of AWS, so pick something unique " +
		"to your org: 3-20 lowercase letters, digits or hyphens."},
	"envs": {"Environments", "Comma-separated, least important first. Terraform is applied in this order, " +
		"so a change reaches dev before prod. Each env gets its own account, network and cluster.\n\n" +
		"Most teams run dev,stg,prod and keep stg shaped like prod, so upgrades get tested there first."},
	"https": {"Public HTTPS", "Creates a load balancer, a managed TLS certificate and a Gateway that redirects " +
		"HTTP to HTTPS. The load balancer is billed per env.\n\n" +
		"On for anything people reach from the internet. Off for internal-only envs, or when another edge " +
		"(a CDN, an existing load balancer) already takes the traffic. Many teams keep dev internal."},
	"domain": {"Domain", "A prod env serves app.<domain>, every other env app.<env>.<domain>.\n\n" +
		"After applying, you add two CNAME records per env: one proves you own the name so the certificate can be " +
		"issued, the other points at the load balancer, which has no fixed IP on AWS. STEPS.md lists both. Only envs " +
		"with HTTPS on get a hostname."},
	"sharedVpc": {"Shared VPC", "One network account, <prefix>-net, owns every env's network and shares each env's " +
		"subnets with that env's account only. The env accounts run the clusters, databases and load balancers in them but can't " +
		"change routes or NAT, so a central team can own those for all envs.\n\nCommon in bigger orgs. " +
		"Off: each env account owns its own network, the simpler default."},
	"prod": {"Prod", "Marks a production env. It keeps database backups for 30 days instead of 7 and logs for 90 instead " +
		"of 30, and gets bigger in-cluster database machines. With HTTPS it serves app.<domain>.\n\n" +
		"Tick it for every env that serves real users, whatever its name."},
	"ha": {"HA", "Nodes spread over 3 zones, with a NAT gateway in each, so a zone outage doesn't take the env down. " +
		"The EKS control plane is spread over zones either way. A managed database gets a standby " +
		"in another zone; CloudNativePG or MOCO run 3 instances, one per zone.\n\nCosts roughly 2-3x the nodes " +
		"and database. Off: the nodes run in one zone.\n\nMost teams: on for prod and stg (so stg tests what prod runs), off for dev."},
	"spot": {"Spot", "Spare cloud capacity at up to 90% off. AWS can take a node back at any " +
		"time with 2 minutes' warning; its pods restart on another node, so the app blips briefly. cplan lets Spot nodes use " +
		"several machine types of the same size, so one running out doesn't stop you, " +
		"and adds a small on-demand node per zone for DNS and add-ons. Pods only land on Spot if they say they tolerate it: " +
		"STEPS.md has the lines to add.\n\nMost teams: on for dev, off for prod. " +
		"Run at least 2 replicas of anything that must stay up."},
	"machines": {"Machines", "The machine family for the env's app nodes; cplan picks the size. Keep stg on " +
		"prod's family, so it catches what prod would hit.\n\nMost teams: t3a for dev, m6a for stg and prod.\n\n" +
		"t3a: cheapest, but burstable: steady CPU use above its baseline costs extra. m6a: AMD, full speed all the time; balanced prod. " +
		"m7a: a full physical core per vCPU; strong for scale-out web and APIs. m7i: newer Intel. The newest families aren't in " +
		"every region: STEPS.md has the command to check."},
	"maxPods": {"Max pods per node", "EKS sets this itself: 110 on every machine cplan picks, about 10 of them for system pods."},
	"avoid": {"Don't use", "10.x ranges other tools use by default. Once networks get connected (VPN, " +
		"peering, Direct Connect), overlapping ranges can't reach each other, and fixing that means renumbering. " +
		"Ticked ranges are never handed out.\n\nkind/kubeadm, flannel, k3s: only if you'll route to self-managed clusters.\n\n" +
		"AWS default VPCs use 172.31.0.0/16, outside 10.0.0.0/8, so they never clash with this plan."},
}

// azureWhys are the fields that work differently on Azure; the common texts describe GCP.
var azureWhys = map[string]Why{
	"prefix": {"Name prefix", "Every environment gets its own Azure subscription, <prefix>-<env>: a hard boundary for " +
		"access, quotas and mistakes. Terraform keeps its state in a storage account in the subscription <prefix>-ops.\n\n" +
		"Storage account names are global across every customer of Azure and take no hyphens, so cplan builds them from the " +
		"first 11 letters and digits. Pick something unique to your org: 3-20 lowercase letters, digits or hyphens."},
	"envs": {"Environments", "Comma-separated, least important first. Terraform is applied in this order, " +
		"so a change reaches dev before prod. Each env gets its own subscription, network and cluster.\n\n" +
		"Most teams run dev,stg,prod and keep stg shaped like prod, so upgrades get tested there first."},
	"https": {"Public HTTPS", "Creates a load balancer (Application Gateway for Containers), a free Let's Encrypt certificate that renews " +
		"itself and a Gateway that redirects HTTP to HTTPS. The load balancer is billed per env and isn't in every region.\n\n" +
		"On for anything people reach from the internet. Off for internal-only envs, or when another edge " +
		"(a CDN, an existing load balancer) already takes the traffic. Many teams keep dev internal."},
	"domain": {"Domain", "A prod env serves app.<domain>, every other env app.<env>.<domain>.\n\n" +
		"After applying, you add one CNAME record per env that points at its load balancer, which has no fixed IP on Azure. The " +
		"certificate is issued once that works. STEPS.md lists the records. Only envs with HTTPS on get a hostname."},
	"prod": {"Prod", "Marks a production env. It keeps database backups for 30 days instead of 7 and logs for 90 instead " +
		"of 30, gets the uptime SLA on its cluster and bigger in-cluster database machines. With HTTPS it serves app.<domain>.\n\n" +
		"Tick it for every env that serves real users, whatever its name."},
	"ha": {"HA", "Nodes spread over 3 zones, so a zone outage doesn't take the env down, and the cluster gets the uptime SLA. " +
		"A managed database gets a standby in another zone; CloudNativePG or MOCO run 3 instances, one per zone.\n\n" +
		"Costs roughly 2-3x the nodes and database, and 3 system nodes instead of 1. Off: the nodes run in one zone.\n\n" +
		"Most teams: on for prod and stg (so stg tests what prod runs), off for dev."},
	"spot": {"Spot", "Spare cloud capacity at up to 90% off. Azure can take a node back at any " +
		"time with 30 seconds' warning; its pods restart on another node, so the app blips briefly. AKS only puts pods there " +
		"that say they tolerate Spot: STEPS.md has the lines to add.\n\nMost teams: on for dev, off for prod. " +
		"Run at least 2 replicas of anything that must stay up."},
	"machines": {"Machines", "The machine family for the env's app nodes; cplan picks the size. Keep stg on " +
		"prod's family, so it catches what prod would hit.\n\nMost teams: Dasv5 for dev, Dasv6 for stg and prod.\n\n" +
		"Dasv5: AMD, the cheapest here, and still full speed all the time. Dasv6: the next AMD generation, faster per core for about 5% more. " +
		"Fasv6: a full physical core per vCPU; strong for scale-out web and APIs. Dsv6: newer Intel. The newest families aren't in " +
		"every region: STEPS.md has the command to check."},
	"maxPods": {"Max pods per node", "The most pods one node may run, whatever their size. Most teams keep the default. It " +
		"doesn't change how many nodes fit, but AKS sets aside 20 MB of memory per possible pod: 250 costs up to 5 GB a node. Raise it only for " +
		"big machines running many small pods; about 10 go to system pods. Changing it later replaces the nodes."},
	"avoid": {"Don't use", "10.x ranges other tools use by default. Once networks get connected (VPN, " +
		"peering, ExpressRoute), overlapping ranges can't reach each other, and fixing that means renumbering. " +
		"Ticked ranges are never handed out.\n\nkind/kubeadm, flannel, k3s: only if you'll route to self-managed clusters.\n\n" +
		"Outside 10.0.0.0/8 the clusters use 100.64.0.0/14 for pods and 172.20.0.0/16 for Services. Both stay inside each " +
		"cluster, but a network you connect can't use them."},
}
