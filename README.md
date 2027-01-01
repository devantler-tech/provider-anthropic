# provider-anthropic

`provider-anthropic` lets you manage the administration of an [Anthropic](https://www.anthropic.com)
organization — its workspaces, service accounts and Workload Identity Federation — as Kubernetes
resources. It is for people who already run [Crossplane](https://crossplane.io/), a Kubernetes
add-on that keeps external systems in line with resources you declare, and who want their Claude
API workspaces and the identities of their workloads configured from Git instead of by hand in the
Claude Console.

It is a native Crossplane *provider*, the plug-in that teaches Crossplane one external system. It
talks to the Anthropic Admin API through the official Go SDK
([`anthropic-sdk-go`](https://github.com/anthropics/anthropic-sdk-go)), and authenticates with no
stored key at all: it exchanges its own pod's Kubernetes identity for short-lived Anthropic access
tokens.

| Kind               | Manages                                                                                   |
|--------------------|-------------------------------------------------------------------------------------------|
| `Workspace`        | a workspace: name, display colour and data residency                                      |
| `ServiceAccount`   | a service account: description, organization role, and its explicit workspace memberships |
| `FederationIssuer` | an OIDC issuer the organization trusts, and how Anthropic gets its signing keys           |
| `FederationRule`   | a rule that lets identity tokens of an issuer act as a service account in a workspace     |

All four are namespaced, in the API group `anthropic.m.crossplane.io/v1alpha1`.

This creates a workspace that keeps inference in the US, or adopts the one already named `apps`:

```yaml
apiVersion: anthropic.m.crossplane.io/v1alpha1
kind: Workspace
metadata:
  name: apps
  namespace: anthropic-admin
spec:
  forProvider:
    name: apps
    dataResidency:
      allowedInferenceGeos:
        - us
      defaultInferenceGeo: us
```

Deleting this resource archives the workspace; [Deleting](#deleting) says how to keep it.

## Install

You need a Kubernetes cluster with Crossplane v2 installed. To check the publisher and pin the
package before installing it, follow [Verify the package](#verify-the-package). To install by tag, apply
[`examples/install.yaml`](examples/install.yaml), which names a recent
[release](https://github.com/devantler-tech/provider-anthropic/releases):

```sh
kubectl apply -f https://raw.githubusercontent.com/devantler-tech/provider-anthropic/main/examples/install.yaml
kubectl get providers.pkg.crossplane.io provider-anthropic
```

The provider is ready when the second command shows `INSTALLED` and `HEALTHY` as `True`. The file
also installs a `DeploymentRuntimeConfig` that the provider needs: it names the provider pod's
Kubernetes service account `provider-anthropic`, and projects a service account token with the
audience `https://api.anthropic.com` into `/var/run/secrets/anthropic.com/token`, the path the
provider reads. Installing the provider only adds resource types to the cluster; nothing reaches
Anthropic until you configure it and create a resource.

Crossplane turns on a provider's resource types only when a `ManagedResourceActivationPolicy`
activates them. The default policy that Crossplane installs activates every type. If your Crossplane
installation disables or replaces that default, apply a policy that activates them:

```yaml
apiVersion: apiextensions.crossplane.io/v1alpha1
kind: ManagedResourceActivationPolicy
metadata:
  name: provider-anthropic
spec:
  activate:
    - "*.anthropic.m.crossplane.io"
```

### Verify the package

With Cosign installed, verify the release named in [`examples/install.yaml`](examples/install.yaml):

```sh
VERSION=v1.0.9
PACKAGE=ghcr.io/devantler-tech/provider-anthropic
cosign verify \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity "https://github.com/devantler-tech/provider-anthropic/.github/workflows/publish-provider-package.yml@refs/tags/${VERSION}" \
  "${PACKAGE}:${VERSION}"
```

After Cosign succeeds, copy the full `docker-manifest-digest` value from its output, including the
`sha256:` prefix. In a local copy of `examples/install.yaml`, set the `Provider` object's
`spec.package` to `ghcr.io/devantler-tech/provider-anthropic@<verified-digest>`, replacing the
placeholder with that value. Apply the local file with `kubectl apply -f install.yaml`.
If verification fails, stop before applying it.

## Configure

The provider stores no key. It exchanges its pod's Kubernetes identity for short-lived Anthropic access
tokens, under a federation rule you create once by hand. The
[reference](docs/reference.md#how-the-provider-authenticates) explains the exchange.

### 1. Bootstrap in the Claude Console

The provider can only manage federation rules with the `workspace:developer` and
`workspace:inference` scopes, so its own `org:admin` access is set up once in the Console:

1. Add a **federation issuer** for your cluster's service account issuer. Anthropic must be able to
   fetch its signing keys: from the issuer's OIDC discovery document, an explicit JWKS URL, or keys
   you paste in.
2. Create a **service account** with the organization role **admin**.
3. Create a **federation rule** with the scope `org:admin` that targets that service account and
   matches the provider's identity: subject `system:serviceaccount:crossplane-system:provider-anthropic`
   (adjust the namespace if Crossplane runs elsewhere) and audience `https://api.anthropic.com`.
   Give it a token lifetime of at least 15 minutes, longer than one rotation of the identity token,
   so that a new identity token is always there before the access token runs out.

Note the rule's ID (`fdrl_…`) and your organization's ID.

### 2. The federation settings Secret

[`examples/providerconfig/secret.yaml`](examples/providerconfig/secret.yaml):

```json
{"organizationId": "...", "federationRuleId": "fdrl_..."}
```

Add `serviceAccountId` and `workspaceId` only if the bootstrap rule needs them. The Secret may also
hold the same settings as separate keys (leave `secretRef.key` out). It can set nothing else:
neither the identity token's path nor the API's address can be changed from a Secret or any other
Kubernetes object. The token path is the `--identity-token-file` flag of the provider, set in the
`DeploymentRuntimeConfig` if you must.

### 3. The ClusterProviderConfig

[`examples/providerconfig/clusterproviderconfig.yaml`](examples/providerconfig/clusterproviderconfig.yaml):

```yaml
apiVersion: anthropic.m.crossplane.io/v1alpha1
kind: ClusterProviderConfig
metadata:
  name: default
spec:
  allowedNamespaces:
    - anthropic-admin
  credentials:
    source: Secret
    secretRef: {name: anthropic-federation, namespace: crossplane-system, key: federation}
```

**Whoever can create these managed resources acts as an Anthropic organization admin.** The
provider therefore refuses, before it calls Anthropic at all, every managed resource whose namespace
is not listed in `spec.allowedNamespaces` (at least one is required). List only namespaces that
platform admins alone can write to, and limit who may create or change `ClusterProviderConfig`s
and read the connection Secrets of `FederationRule`s.

Managed resources use the `ClusterProviderConfig` named `default` unless they set
`spec.providerConfigRef`. Use [one per organization](docs/reference.md#several-provider-configs).

## Use

The examples live in the namespace `anthropic-admin`, the one the example `ClusterProviderConfig`
allows. Create it first:

```sh
kubectl create namespace anthropic-admin
```

Then start from the examples:

- [`workspace.yaml`](examples/workspace.yaml) — a workspace that keeps inference in the US.
- [`serviceaccount.yaml`](examples/serviceaccount.yaml) — a developer service account, a member of
  that workspace.
- [`federationissuer.yaml`](examples/federationissuer.yaml) — trust a cluster's OIDC issuer.
- [`federationrule.yaml`](examples/federationrule.yaml) — let one Kubernetes service account act as
  that service account in that workspace.

Resources refer to each other by Kubernetes name (`workspaceIdRefs`, `issuerIdRef`,
`target.serviceAccountIdRef`, `workspaceIdRef`) or label selector, and the provider fills in the
Anthropic IDs. You can also write the IDs (`wrkspc_…`, `svac_…`, `fdis_…`) directly.

For a `ServiceAccount`, set `spec.forProvider.workspaceIds: []` to remove every explicit
membership. The implicit membership in the default workspace stays. To leave memberships
unmanaged, omit `workspaceIds`. In either case remove `workspaceIdRefs` and
`workspaceIdSelector` too, since they can repopulate the list.

**Before upgrading**, check for existing `workspaceIds: []` values. Earlier versions treated
an empty list as unmanaged. Omit the field to keep that behaviour.

When a resource has no external name yet and exactly one live object in Anthropic has its name, the
provider adopts that object instead of creating a second one; if several have it, the resource reports an
error. The [reference](docs/reference.md) covers
[adoption](docs/reference.md#adoption-by-name), [what can change](docs/reference.md#what-can-change)
after creation, the [connection details](docs/reference.md#federation-rule-connection-details) of a
`FederationRule`, and [running the provider](docs/reference.md#operate).

## Deleting

**Deleting a resource archives its object in Anthropic.** To stop managing an object without archiving
it, leave `Delete` out of `spec.managementPolicies`, for example
`[Observe, Create, Update, LateInitialize]`. The [reference](docs/reference.md#deleting) has the
details.

## Contribute

Build and test with `make` (see [`AGENTS.md`](AGENTS.md) for the layout and the checks a change must
pass). The generated files under `apis/v1alpha1/zz_generated.*` and `package/crds/` come from
`make generate`; never edit them by hand.

## Report a bug

Open an [issue](https://github.com/devantler-tech/provider-anthropic/issues). Report a security
vulnerability privately through
[Report a vulnerability](https://github.com/devantler-tech/provider-anthropic/security/advisories/new)
instead.

## Maintainer

[Devantler Tech](https://devantler.tech/) maintains this provider. For help rolling it out in your
organization, see [integration services](https://devantler.tech/integrations/).

## License

Apache-2.0, see [`LICENSE`](LICENSE).
