# The read-only key mirrors sync with: a Cloudflare account API token with Object Read only on the
# bucket in data.tf, shared by every mirror that syncs from it through the S3 API. The token is
# made by hand in Cloudflare, where its secret is shown once, and kept here so it can be given to
# the next mirror. This file declares only the container; its version, a JSON object with the
# token's access key id and secret, the S3 endpoint, the bucket and the prefix, is added by hand
# and never enters state. Nothing in this project reads it, so no identity is granted access.
resource "google_secret_manager_secret" "mirrors_read" {
  secret_id = "rudymap-mirrors-read"
  replication {
    auto {}
  }
  depends_on = [google_project_service.balancer]
}

# Made by hand on 2026-12-10, before this declaration.
import {
  to = google_secret_manager_secret.mirrors_read
  id = "projects/${var.project}/secrets/rudymap-mirrors-read"
}
