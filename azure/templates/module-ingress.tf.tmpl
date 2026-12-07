# Application Gateway for Containers. It lives here rather than in the cluster, so its name
# (your DNS record) survives deleting the Gateway.
resource "azurerm_application_load_balancer" "gateway" {
  count               = var.https ? 1 : 0
  name                = "${var.env}-gateway"
  location            = var.region
  resource_group_name = azurerm_resource_group.env.name
  tags                = var.tags
}

resource "azurerm_application_load_balancer_frontend" "gateway" {
  count                        = var.https ? 1 : 0
  name                         = "public"
  application_load_balancer_id = azurerm_application_load_balancer.gateway[0].id
  tags                         = var.tags

  lifecycle {
    prevent_destroy = true # a new one gets a new name, and the DNS record points at this one
  }
}

resource "azurerm_application_load_balancer_subnet_association" "gateway" {
  count                        = var.https ? 1 : 0
  name                         = "${var.env}-gateway"
  application_load_balancer_id = azurerm_application_load_balancer.gateway[0].id
  subnet_id                    = azurerm_subnet.gateway.id
  tags                         = var.tags
}

# The controller in the cluster configures the load balancer as this identity.
resource "azurerm_user_assigned_identity" "alb" {
  count               = var.https ? 1 : 0
  name                = "${local.cluster}-alb"
  location            = var.region
  resource_group_name = azurerm_resource_group.env.name
  tags                = var.tags
}

resource "azurerm_federated_identity_credential" "alb" {
  count                     = var.https ? 1 : 0
  name                      = "alb-controller"
  user_assigned_identity_id = azurerm_user_assigned_identity.alb[0].id
  audience                  = ["api://AzureADTokenExchange"]
  issuer                    = azurerm_kubernetes_cluster.aks.oidc_issuer_url
  subject                   = "system:serviceaccount:azure-alb-system:alb-controller-sa"
}

resource "azurerm_role_assignment" "alb" {
  for_each = var.https ? {
    "AppGw for Containers Configuration Manager" = azurerm_resource_group.env.id
    "Network Contributor"                        = azurerm_subnet.gateway.id
    "Reader"                                     = azurerm_kubernetes_cluster.aks.node_resource_group_id
  } : {}
  scope                = each.value
  role_definition_name = each.key
  principal_id         = azurerm_user_assigned_identity.alb[0].principal_id
  principal_type       = "ServicePrincipal"
}
