terraform {
  required_version = ">= 1.5.0"
  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 6.0"
    }
  }
}

provider "google" {
  project = var.project_id
  region  = var.region
}

variable "project_id" {
  type = string
}

variable "region" {
  type    = string
  default = "us-central1"
}

variable "image_uri" {
  type        = string
  description = "Artifact Registry image URI for Chartes"
}

variable "chartes_token_secret_id" {
  type    = string
  default = "chartes-token"
}

resource "google_service_account" "chartes" {
  account_id   = "chartes-runner"
  display_name = "Chartes Cloud Run Service Account"
}

resource "google_storage_bucket" "data" {
  name                        = "${var.project_id}-chartes-data"
  location                    = var.region
  uniform_bucket_level_access = true
}

resource "google_storage_bucket_iam_member" "sa_object_admin" {
  bucket = google_storage_bucket.data.name
  role   = "roles/storage.objectAdmin"
  member = "serviceAccount:${google_service_account.chartes.email}"
}

resource "google_cloud_run_v2_service" "chartes" {
  name     = "chartes"
  location = var.region
  ingress  = "INGRESS_TRAFFIC_ALL"

  template {
    service_account = google_service_account.chartes.email
    scaling {
      min_instance_count = 0
      max_instance_count = 1
    }
    session_affinity = true

    volumes {
      name = "chartes-data"
      gcs {
        bucket    = google_storage_bucket.data.name
        read_only = false
      }
    }

    containers {
      image = var.image_uri
      ports {
        container_port = 4200
      }
      resources {
        limits = {
          cpu    = "2"
          memory = "2Gi"
        }
      }
      env {
        name  = "CHARTES_PRIVATE_MODE"
        value = "true"
      }
      env {
        name  = "CHARTES_GCS_BUCKET"
        value = google_storage_bucket.data.name
      }
      env {
        name  = "CHARTES_GCS_PREFIX"
        value = "exports"
      }
      env {
        name = "CHARTES_TOKEN"
        value_source {
          secret_key_ref {
            secret  = var.chartes_token_secret_id
            version = "latest"
          }
        }
      }
      volume_mounts {
        name       = "chartes-data"
        mount_path = "/data"
      }
      startup_probe {
        http_get { path = "/readyz" }
      }
      liveness_probe {
        http_get { path = "/livez" }
      }
    }
  }
}

output "service_url" {
  value = google_cloud_run_v2_service.chartes.uri
}

output "gcs_bucket" {
  value = google_storage_bucket.data.name
}
