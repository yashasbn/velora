terraform {
  required_version = ">= 1.6"
  required_providers {
    kind = {
      source  = "tehcyx/kind"
      version = "0.5.1"
    }
  }
}


locals {
  # Build the list of worker nodes dynamically based on var.worker_count
  worker_nodes = [for i in range(var.worker_count) : { role = "worker" }]
}

resource "kind_cluster" "velora" {
  name            = var.cluster_name
  node_image      = "kindest/node:${var.kubernetes_version}"
  wait_for_ready  = true
  kubeconfig_path = pathexpand(var.kubeconfig_path)

  kind_config {
    kind        = "Cluster"
    api_version = "kind.x-k8s.io/v1alpha4"

    # Keep development services reachable locally without publishing their
    # default credentials and cleartext endpoints to the network.
    node {
      role = "control-plane"

      # ArgoCD UI
      extra_port_mappings {
        container_port = 30080
        host_port      = 30080
        listen_address = "127.0.0.1"
        protocol       = "TCP"
      }

      # Airflow webserver
      extra_port_mappings {
        container_port = 30081
        host_port      = 30081
        listen_address = "127.0.0.1"
        protocol       = "TCP"
      }

      # MinIO S3 API
      extra_port_mappings {
        container_port = 30090
        host_port      = 30090
        listen_address = "127.0.0.1"
        protocol       = "TCP"
      }

      # MinIO console
      extra_port_mappings {
        container_port = 30091
        host_port      = 30091
        listen_address = "127.0.0.1"
        protocol       = "TCP"
      }

      # Grafana UI
      extra_port_mappings {
        container_port = 30300
        host_port      = 30300
        listen_address = "127.0.0.1"
        protocol       = "TCP"
      }

      kubeadm_config_patches = [
        <<-YAML
          kind: InitConfiguration
          nodeRegistration:
            kubeletExtraArgs:
              node-labels: "ingress-ready=true"
        YAML
      ]
    }

    # Worker nodes (count driven by var.worker_count)
    dynamic "node" {
      for_each = range(var.worker_count)
      content {
        role = "worker"
      }
    }
  }
}
