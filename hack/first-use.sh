#!/usr/bin/env bash
# Follow the README as a new user would, on a cluster that already runs the
# provider: apply the DeploymentRuntimeConfig of the install example, the example
# provider config and every example resource, wait until all are ready, and
# delete them again.
#
# The examples are applied as they are. Only the placeholder IDs are replaced,
# and the provider talks to the tests' fake Anthropic. The fake runs beside the
# provider in its pod, because the provider accepts plain HTTP only there. No
# organization is needed and nothing leaves the cluster.
#
# Usage: make first-use, after make local-deploy. It works once per cluster: run
# make controlplane.down and make local-deploy before the next time.

set -euo pipefail

: "${KIND:=kind}" "${KUBECTL:=kubectl}" "${KIND_CLUSTER_NAME:=local-dev}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
IMAGE=fake-api:first-use
ORGANIZATION_ID=6f1c3c8e-1f6a-4d2b-9c55-2f1d8f0a7b10
NAMESPACE=anthropic-admin
RUNTIME_CONFIG=runtimeconfig-provider-anthropic

# Never touch another cluster than the disposable one.
kubectl() { command "${KUBECTL}" --context "kind-${KIND_CLUSTER_NAME}" "$@"; }

work="$(mktemp -d)"
show_state() {
	status=$?
	rm -rf "${work}"
	if ((status != 0)); then
		kubectl get managed -A -o yaml || true
		kubectl -n crossplane-system get pods || true
		kubectl -n crossplane-system logs -l pkg.crossplane.io/provider=provider-anthropic --all-containers --tail=50 || true
	fi
}
trap show_state EXIT

echo "==> Starting the fake Anthropic beside the provider"
(cd "${ROOT}" && CGO_ENABLED=0 GOOS=linux go build -o "${work}/fake-api" ./hack/fake-api)
printf 'FROM scratch\nCOPY fake-api /fake-api\nUSER 65532\nENTRYPOINT ["/fake-api"]\n' >"${work}/Dockerfile"
docker build --quiet --tag "${IMAGE}" "${work}"
"${KIND}" load docker-image "${IMAGE}" --name "${KIND_CLUSTER_NAME}"

# The runtime config of the install example, under the name that the locally
# built provider uses and with that provider's image.
containers=/spec/deploymentTemplate/spec/template/spec/containers
provider_image="$(kubectl get deploymentruntimeconfig "${RUNTIME_CONFIG}" \
	-o jsonpath='{.spec.deploymentTemplate.spec.template.spec.containers[0].image}')"
[[ -n "${provider_image}" ]]
awk '/^---$/ { document++ } document == 2' "${ROOT}/examples/install.yaml" |
	sed "s|^  name: provider-anthropic$|  name: ${RUNTIME_CONFIG}|" >"${work}/runtimeconfig.yaml"
grep -q '^kind: DeploymentRuntimeConfig$' "${work}/runtimeconfig.yaml"
kubectl apply -f "${work}/runtimeconfig.yaml"
kubectl patch deploymentruntimeconfig "${RUNTIME_CONFIG}" --type=json --patch "[
	{\"op\": \"add\", \"path\": \"${containers}/0/image\", \"value\": \"${provider_image}\"},
	{\"op\": \"add\", \"path\": \"${containers}/0/args\", \"value\": [\"--debug\", \"--api-base-url=http://127.0.0.1:8000\"]},
	{\"op\": \"add\", \"path\": \"${containers}/-\", \"value\": {\"name\": \"fake-api\", \"image\": \"${IMAGE}\"}}
]"

# Go on only when the one pod left is the one with the fake: the old pod would
# talk to the real Anthropic.
replaced=false
for _ in $(seq 60); do
	pods="$(kubectl -n crossplane-system get pods -l pkg.crossplane.io/provider=provider-anthropic \
		-o jsonpath='{range .items[*]}{.metadata.name}: {.spec.containers[*].name}{"\n"}{end}')"
	if [[ "$(wc -l <<<"${pods}")" -eq 1 && "${pods}" == *fake-api* ]]; then
		replaced=true
		break
	fi
	sleep 5
done
if [[ "${replaced}" != true ]]; then
	echo "ERROR: the provider did not restart with the fake Anthropic: ${pods}" >&2
	exit 1
fi

echo "==> Configuring the provider with the examples"
kubectl create namespace "${NAMESPACE}" --dry-run=client -o yaml | kubectl apply -f -
sed -e "s|REPLACE_WITH_ORGANIZATION_ID|${ORGANIZATION_ID}|" -e "s|fdrl_REPLACE_WITH_BOOTSTRAP_RULE_ID|fdrl_provider|" \
	"${ROOT}/examples/providerconfig/secret.yaml" >"${work}/secret.yaml"
grep -q "\"${ORGANIZATION_ID}\"" "${work}/secret.yaml"
grep -q '"fdrl_provider"' "${work}/secret.yaml"
kubectl apply -f "${work}/secret.yaml"
kubectl apply -f "${ROOT}/examples/providerconfig/clusterproviderconfig.yaml"

echo "==> Creating the example resources"
examples=()
for name in workspace serviceaccount federationissuer federationrule; do
	examples+=("${ROOT}/examples/${name}.yaml")
	kubectl apply -f "${ROOT}/examples/${name}.yaml"
done
for file in "${examples[@]}"; do
	kubectl wait -f "${file}" --for=condition=Ready --timeout=3m
	kubectl wait -f "${file}" --for=condition=Synced --timeout=1m
done

rule="$(kubectl -n "${NAMESPACE}" get secret apps-anthropic-federation -o jsonpath='{.data.FEDERATION_RULE_ID}' | base64 --decode)"
if [[ "${rule}" != fdrl_* ]]; then
	echo "ERROR: the Secret apps-anthropic-federation holds no federation rule ID" >&2
	exit 1
fi

echo "==> Deleting them"
for name in federationrule federationissuer serviceaccount workspace; do
	kubectl delete -f "${ROOT}/examples/${name}.yaml" --timeout=2m
done

echo "The examples work: all ${#examples[@]} resources became ready and were deleted again."
