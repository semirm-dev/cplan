# Issued and renewed once the DNS record in the cert_dns_record output exists. The load
# balancer controller finds it by hostname.
resource "aws_acm_certificate" "app" {
  count             = var.domain == null ? 0 : 1
  domain_name       = var.domain
  validation_method = "DNS"

  lifecycle {
    create_before_destroy = true
  }
}
