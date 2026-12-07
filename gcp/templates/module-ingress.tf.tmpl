resource "google_compute_global_address" "ingress" {
  count = var.domain == null ? 0 : 1

  name = "${var.env}-ingress-ip"

  lifecycle {
    prevent_destroy = true # DNS points here; a new IP means downtime until DNS catches up
  }

  depends_on = [google_project_service.apis]
}

resource "google_certificate_manager_dns_authorization" "app" {
  count = var.domain == null ? 0 : 1

  name   = "${var.env}-app-dnsauth"
  domain = var.domain

  depends_on = [google_project_service.apis]
}

resource "google_certificate_manager_certificate" "app" {
  count = var.domain == null ? 0 : 1

  name = "${var.env}-app-cert"

  managed {
    domains            = [var.domain]
    dns_authorizations = [google_certificate_manager_dns_authorization.app[0].id]
  }
}

resource "google_certificate_manager_certificate_map" "app" {
  count = var.domain == null ? 0 : 1

  name = "${var.env}-certmap"

  depends_on = [google_project_service.apis]
}

resource "google_certificate_manager_certificate_map_entry" "app" {
  count = var.domain == null ? 0 : 1

  name         = "${var.env}-app"
  map          = google_certificate_manager_certificate_map.app[0].name
  hostname     = var.domain
  certificates = [google_certificate_manager_certificate.app[0].id]
}

# GCP's default SSL policy still accepts TLS 1.0. The Gateway uses this one (GCPGatewayPolicy in k8s/<env>/gateway.yaml).
resource "google_compute_ssl_policy" "app" {
  count = var.domain == null ? 0 : 1

  name            = "${var.env}-tls12"
  profile         = "MODERN"
  min_tls_version = "TLS_1_2"

  depends_on = [google_project_service.apis]
}
