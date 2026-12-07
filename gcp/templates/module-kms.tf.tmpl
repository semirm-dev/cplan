data "google_project" "this" {
  project_id = var.project_id
}

# Lives in its own root, kms/<env>, so this one can be destroyed and rebuilt (GCP never deletes key rings).
data "google_kms_crypto_key" "gke_secrets" {
  name     = "gke-secrets"
  key_ring = "projects/${var.project_id}/locations/${var.region}/keyRings/${var.env}-gke"
}

resource "google_kms_crypto_key_iam_member" "gke_secrets" {
  crypto_key_id = data.google_kms_crypto_key.gke_secrets.id
  role          = "roles/cloudkms.cryptoKeyEncrypterDecrypter"
  member        = "serviceAccount:service-${data.google_project.this.number}@container-engine-robot.iam.gserviceaccount.com"

  depends_on = [google_project_service.apis] # enabling container.googleapis.com creates this agent
}
