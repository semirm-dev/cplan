# The default version for the cluster's Kubernetes version, so add-ons follow cluster upgrades.
data "aws_eks_addon_version" "this" {
  for_each           = toset(["vpc-cni", "kube-proxy", "eks-pod-identity-agent", "coredns", "aws-ebs-csi-driver"])
  addon_name         = each.value
  kubernetes_version = aws_eks_cluster.eks.version
}

# Before the nodes: they need a network to become Ready, and EKS reads the prefix setting
# when it works out how many pods a node may run.
resource "aws_eks_addon" "vpc_cni" {
  addon_name                  = "vpc-cni"
  cluster_name                = aws_eks_cluster.eks.name
  addon_version               = data.aws_eks_addon_version.this["vpc-cni"].version
  resolve_conflicts_on_update = "OVERWRITE"

  configuration_values = jsonencode({
    enableNetworkPolicy = "true"
    env                 = { ENABLE_PREFIX_DELEGATION = "true" } # pod IPs in blocks of 16: more pods per node, faster starts
  })

  # Its own role, not the node's: every hostNetwork pod can use that one.
  pod_identity_association {
    role_arn        = aws_iam_role.pod["vpc-cni"].arn
    service_account = "aws-node"
  }

  depends_on = [aws_eks_addon.before_nodes, aws_iam_role_policy_attachment.vpc_cni] # the Pod Identity agent hands it the role
}

resource "aws_eks_addon" "before_nodes" {
  for_each                    = toset(["kube-proxy", "eks-pod-identity-agent"])
  addon_name                  = each.value
  cluster_name                = aws_eks_cluster.eks.name
  addon_version               = data.aws_eks_addon_version.this[each.value].version
  resolve_conflicts_on_update = "OVERWRITE"
}

resource "aws_eks_addon" "coredns" {
  addon_name                  = "coredns"
  cluster_name                = aws_eks_cluster.eks.name
  addon_version               = data.aws_eks_addon_version.this["coredns"].version
  resolve_conflicts_on_update = "OVERWRITE"

  depends_on = [aws_eks_node_group.app, aws_eks_node_group.system]
}

resource "aws_eks_addon" "ebs_csi" {
  addon_name                  = "aws-ebs-csi-driver"
  cluster_name                = aws_eks_cluster.eks.name
  addon_version               = data.aws_eks_addon_version.this["aws-ebs-csi-driver"].version
  resolve_conflicts_on_update = "OVERWRITE"

  pod_identity_association {
    role_arn        = aws_iam_role.pod["ebs-csi"].arn
    service_account = "ebs-csi-controller-sa"
  }

  depends_on = [aws_eks_node_group.app, aws_eks_node_group.system, aws_iam_role_policy_attachment.ebs_csi]
}
