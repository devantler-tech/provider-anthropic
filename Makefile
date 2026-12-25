# ====================================================================================
# Setup Project
PROJECT_NAME := provider-anthropic
PROJECT_REPO := github.com/devantler-tech/$(PROJECT_NAME)

PLATFORMS ?= linux_amd64 linux_arm64
-include build/makelib/common.mk

# ====================================================================================
# Setup Output

-include build/makelib/output.mk

# ====================================================================================
# Setup Go

# Every go command run by make uses go.mod's own Go version, the same one CI
# sets up, downloading it on first use if the local Go differs. golangci-lint
# in particular is a prebuilt binary that cannot typecheck a standard library
# newer than the Go that built it, and GOTOOLCHAIN=auto only ever upgrades.
# Override with GOTOOLCHAIN=local to use the Go on your PATH instead.

GOTOOLCHAIN ?= go$(shell awk '$$1 == "go" { v = $$2; if (v ~ /^[0-9]+\.[0-9]+$$/) v = v ".0"; print v; exit }' go.mod)
export GOTOOLCHAIN

NPROCS ?= 1
# At least 1: go test refuses -p 0, which half of one CPU would give.
GO_TEST_PARALLEL := $(shell n=$$(( $(NPROCS) / 2 )); [ $$n -ge 1 ] || n=1; echo $$n)
GO_STATIC_PACKAGES = $(GO_PROJECT)/cmd/provider
GO_LDFLAGS += -X $(GO_PROJECT)/internal/version.Version=$(VERSION)
GO_SUBDIRS += cmd internal apis
GO111MODULE = on
GOLANGCILINT_VERSION = 2.16.0
-include build/makelib/golang.mk

# ====================================================================================
# Setup Kubernetes tools

KIND_VERSION = v0.33.0
# For local-deploy, which installs the built package into Crossplane on kind.
CROSSPLANE_VERSION = 2.5.0

# The CLI that builds the package. Never use a 1.x one: it drops
# spec.capabilities when it rebuilds package/crossplane.yaml, and the package
# then installs and reports Healthy but reconciles nothing.
CROSSPLANE_CLI_VERSION ?= v2.5.1
-include build/makelib/k8s_tools.mk

# ====================================================================================
# Setup Images

IMAGES = $(PROJECT_NAME)
-include build/makelib/imagelight.mk

# ====================================================================================
# Setup XPKG

XPKG_REG_ORGS ?= ghcr.io/devantler-tech
# Channel tags are inferred, so nothing is promoted.
XPKG_REG_ORGS_NO_PROMOTE ?= ghcr.io/devantler-tech
XPKGS = $(PROJECT_NAME)
-include build/makelib/xpkg.mk

# Without the build submodule none of the includes above define a target, so
# the first rule below would become the default goal. Set it up instead.
ifeq ($(wildcard build/makelib/common.mk),)
.DEFAULT_GOAL := fallthrough
endif

# NOTE(hasheddan): we force image building to happen prior to xpkg build so that
# we ensure image is present in daemon.
xpkg.build.provider-anthropic: do.build.images

fallthrough: submodules
	@echo Initial setup complete. Running make again . . .
	@make

# Update the submodules, such as the common build scripts.
submodules:
	@git submodule sync
	@git submodule update --init --recursive

# NOTE(hasheddan): the build submodule currently overrides XDG_CACHE_HOME in
# order to force the Helm 3 to use the .work/helm directory. This causes Go on
# Linux machines to use that directory as the build cache as well. We should
# adjust this behavior in the build submodule because it is also causing Linux
# users to duplicate their build cache, but for now we just make it easier to
# identify its location in CI so that we cache between builds.
go.cachedir:
	@go env GOCACHE

go.mod.cachedir:
	@go env GOMODCACHE

# NOTE(hasheddan): we must ensure up is installed in tool cache prior to build
# as including the k8s_tools machinery prior to the xpkg machinery sets UP to
# point to tool cache.
build.init: $(CROSSPLANE_CLI)

# This is for running out-of-cluster locally, and is for convenience. Running
# this make target will print out the command which was used. For more control,
# try running the binary directly with different arguments.
run: go.build
	@$(INFO) Running Crossplane locally out-of-cluster . . .
	@# To see other arguments that can be provided, run the command with --help instead
	$(GO_OUT_DIR)/provider --debug --no-leader-election

dev: $(KIND) $(KUBECTL)
	@$(INFO) Creating kind cluster
	@$(KIND) create cluster --name=$(PROJECT_NAME)-dev
	@$(KUBECTL) cluster-info --context kind-$(PROJECT_NAME)-dev
	@$(INFO) Installing Anthropic provider CRDs
	@$(KUBECTL) apply -R -f package/crds
	@$(INFO) Starting Anthropic provider controllers
	@$(GO) run cmd/provider/main.go --debug --no-leader-election

dev-clean: $(KIND) $(KUBECTL)
	@$(INFO) Deleting kind cluster
	@$(KIND) delete cluster --name=$(PROJECT_NAME)-dev

# Build the package, install Crossplane on a kind cluster, install the package
# and wait until the provider is healthy and running. The package is installed
# by a sub-make so that make -j cannot start it before the package is built and
# Crossplane runs.
#
# A Deployment is Available as soon as its pod starts, even when the provider
# exits at once. So local-deploy then waits until the pod is Ready and compares
# two snapshots of it, 30 seconds apart. They must be equal and show one pod,
# Ready, with no restart in any container. The time of the last Ready change is
# part of the snapshot, so a pod that stopped being Ready and recovered fails.
# In between, the pod must take the leader lease: without it, it is Ready but
# idle. A new pod can wait 60 seconds for the lease of an old one to run out.
# The first snapshot names the pod that must take it, so all is about one pod.
PROVIDER_POD := -n crossplane-system pod -l pkg.crossplane.io/provider=$(PROJECT_NAME)
PROVIDER_POD_STATE := {range .items[*]}{.metadata.name} {.metadata.uid} {range .status.conditions[?(@.type=="Ready")]}{.status} {.lastTransitionTime}{end} restarts: {.status.containerStatuses[*].restartCount}{"\n"}{end}

local-deploy: build controlplane.up
	@$(MAKE) local.xpkg.deploy.provider.$(PROJECT_NAME)
	@$(INFO) running locally built provider
	@$(KUBECTL) wait provider.pkg $(PROJECT_NAME) --for condition=Healthy --timeout 5m
	@$(KUBECTL) -n crossplane-system wait --for=condition=Available deployment --all --timeout=5m
	@$(KUBECTL) wait $(PROVIDER_POD) --for=condition=Ready --timeout=5m
	@before="$$($(KUBECTL) get $(PROVIDER_POD) -o jsonpath='$(PROVIDER_POD_STATE)')" || { $(ERR) cannot read the provider pod; exit 1; }; \
		pod="$${before%% *}"; \
		for i in $$(seq 21); do \
			[ "$$i" -eq 1 ] || sleep 5; \
			holder="$$($(KUBECTL) -n crossplane-system get lease crossplane-leader-election-$(PROJECT_NAME) -o jsonpath='{.spec.holderIdentity}')"; \
			[ "$${holder%_*}" = "$$pod" ] && break; \
		done; \
		if [ -z "$$pod" ] || [ "$${holder%_*}" != "$$pod" ]; then $(ERR) the provider pod did not take the leader lease. Holder: "$$holder"; exit 1; fi; \
		sleep 30; \
		after="$$($(KUBECTL) get $(PROVIDER_POD) -o jsonpath='$(PROVIDER_POD_STATE)')" || { $(ERR) cannot read the provider pod; exit 1; }; \
		if [ "$$before" != "$$after" ] || [ "$$(echo "$$after" | wc -l)" -ne 1 ] || \
			! echo "$$after" | grep -Eqx '[^ ]+ [^ ]+ True [^ ]+ restarts: 0( 0)*'; then \
			$(ERR) the provider pod did not stay up. Before: "$$before" After: "$$after"; exit 1; \
		fi; \
		echo "the provider pod held the leader lease and stayed Ready for 30 seconds with no restart"
	@$(OK) running locally built provider

# Try the examples on the cluster of local-deploy, as a new user would, against the
# fake Anthropic of the tests.
first-use: $(KIND) $(KUBECTL)
	@$(INFO) trying the examples
	@KIND=$(KIND) KUBECTL=$(KUBECTL) KIND_CLUSTER_NAME=$(KIND_CLUSTER_NAME) ./hack/first-use.sh || $(FAIL)
	@$(OK) trying the examples

# Validate every example manifest against the generated CRDs. Needs kubectl and
# a KUBECONFIG pointing at a disposable cluster.
validate-examples:
	@$(INFO) validating example manifests
	@./hack/validate-examples.sh || $(FAIL)
	@$(OK) validating example manifests

.PHONY: submodules fallthrough run dev dev-clean local-deploy first-use validate-examples

# ====================================================================================
# Special Targets

define CROSSPLANE_MAKE_HELP
Crossplane Targets:
    submodules            Update the submodules, such as the common build scripts.
    run                   Run crossplane locally, out-of-cluster. Useful for development.
    dev                   Run the controllers locally against a new kind cluster.
    local-deploy          Build the package and run it in Crossplane on a kind cluster.
    first-use             Try the examples on that cluster, against a fake Anthropic.
    validate-examples     Validate examples/ against the generated CRDs.

endef
# The reason CROSSPLANE_MAKE_HELP is used instead of CROSSPLANE_HELP is because the crossplane
# binary will try to use CROSSPLANE_HELP if it is set, and this is for something different.
export CROSSPLANE_MAKE_HELP

crossplane.help:
	@echo "$$CROSSPLANE_MAKE_HELP"

help-special: crossplane.help

.PHONY: crossplane.help help-special

-include build/makelib/local.xpkg.mk
-include build/makelib/controlplane.mk

# CI runs these before every build, as provider-upjet-unifi does.
vendor: modules.download
vendor.check: modules.check
