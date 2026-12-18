# Velora — one-command local platform.
# On Windows, run these targets inside WSL2 (Ubuntu); see README → Windows.

SHELL := /usr/bin/env bash
.DEFAULT_GOAL := help

export KUBECONFIG ?= $(HOME)/.kube/velora-config
# Git branch, tag, or commit Argo CD deploys. It must be pushed to GITHUB_REPO.
VELORA_GIT_REVISION ?= main
export VELORA_GIT_REVISION

.PHONY: help preflight fix-inotify up samples e2e ui doctor down images test

help: ## Show available targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

preflight: ## Check tools, Docker resources, kernel limits, and ports
	@./scripts/preflight.sh

fix-inotify: ## Raise inotify limits in the Docker VM (needed for multi-node Kind)
	@./scripts/fix-inotify.sh

up: preflight ## Create the cluster and deploy everything, including samples
	./scripts/pull-images.sh
	./scripts/create-cluster.sh
	./scripts/load-images.sh
	./scripts/build-images.sh
	./scripts/install-argocd.sh
	./scripts/wait-for-platform.sh
	./scripts/setup-samples.sh
	./scripts/verify-phase.sh 5
	@echo ""
	@echo "Velora is up. Next: 'make e2e' to self-test, 'make ui' for dashboards."

images: ## Rebuild Velora images and load them into the running cluster
	./scripts/build-images.sh

samples: ## (Re)install the demo database and sample pipelines
	./scripts/setup-samples.sh

e2e: ## Run the end-to-end self-test against the running cluster
	./scripts/e2e.sh

ui: ## Port-forward all dashboards to localhost
	./scripts/port-forward.sh all

doctor: ## Write a diagnostics report for troubleshooting
	@./scripts/doctor.sh

down: ## Delete the Velora cluster (other clusters and images are untouched)
	./scripts/teardown.sh

test: ## Run operator unit tests
	$(MAKE) -C operator test
