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

You need a Kubernetes cluster with Crossplane v2 installed. Apply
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

## Configure

### How the provider authenticates

The Admin API accepts only an OAuth access token with the `org:admin` scope. The provider gets one
through Anthropic Workload Identity Federation:

1. It reads its pod's projected service account token from `/var/run/secrets/anthropic.com/token`.
2. It exchanges that token at `POST /v1/oauth/token` (an RFC 7523 JWT bearer grant) under a
   federation rule you create once, by hand, in the Claude Console.
3. It uses the access token until two minutes before it expires, then exchanges the identity token
   again. The kubelet rotates a projected token after 80% of its lifetime, so with the 600-second
   token of the example runtime config a new one appears about every eight minutes.

No key is stored anywhere: the Secret below holds only IDs. An identity token that carries a `jti`
claim can be exchanged only once, so the provider re-reads the file for every exchange and does not
present a token again once Anthropic has answered with anything but a rate limit (429) or a server
error (5xx); if the kubelet has not rotated it yet, the provider waits and retries. After such an
answer, or when no readable answer arrives at all, the provider may present the same token again. If
Anthropic had in fact accepted it, that second exchange is refused as a replay, and the provider waits
for the next token.
The identity tokens are shared by every ClusterProviderConfig of the same organization, so use one
ClusterProviderConfig per organization: one whose exchange is refused still uses up tokens the
others need.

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

There is **no namespaced `ProviderConfig`** kind: the provider's Anthropic identity is its pod's own,
and a namespaced config would hand it to every namespace. A managed resource whose
`spec.providerConfigRef.kind` is anything but `ClusterProviderConfig` is refused. Managed resources
use the `ClusterProviderConfig` named `default` unless they set `spec.providerConfigRef`.

Several `ClusterProviderConfig`s work, but they share the one pod identity, and each exchange uses
up the current token for that organization: a second one for the same organization waits for the
kubelet to rotate it (at most about eight minutes with the example's `expirationSeconds: 600`).
Configurations for different organizations do not wait for each other. Prefer one per organization.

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

### Adoption by name

Each resource's external name (`crossplane.io/external-name`) is its Anthropic ID. When the
annotation is absent, or is not an ID of that kind, the provider looks for a live object with
`spec.forProvider.name`:

- exactly one: it is adopted, and its ID becomes the external name;
- several: an error that says how many, until you set the annotation to the ID of the right one;
- none: the provider creates one.

An ID that is unknown or archived counts as gone. When the management policies allow `Create` (the
default `*` does), the provider drops it from the annotation and creates a new object; without
`Create` the ID stays, and the resource reports the object missing rather than taking over another
one of the same name. When `spec.managementPolicies` includes `LateInitialize` (the default `*`
does), an adopted object's unset optional fields are filled in from Anthropic (late initialization)
and its ID is saved with the resource. Without it, such as with `[Observe]`, those fields stay unset,
and an adoption may not be saved, so the provider finds the object by name again on each poll.

### What can change

| Kind               | Updated in place                                                                     | Fixed once created (CEL rule or error) |
|--------------------|--------------------------------------------------------------------------------------|----------------------------------------|
| `Workspace`        | name, display colour, allowed and default inference geos                             | `dataResidency.workspaceGeo`           |
| `ServiceAccount`   | description, organization role (`developer` only from the provider), workspaces      | name                                   |
| `FederationIssuer` | name, issuer URL, JWKS, `checkJti`, `maxJwtLifetimeSeconds`                          | —                                      |
| `FederationRule`   | name, description, match, target, scope, token lifetime, workspace or all workspaces | issuer                                 |

Only fields the spec sets are compared and sent. A `ServiceAccount`'s `workspaceIds`, when they list
at least one workspace, are its explicit workspace memberships, exactly: missing ones are added with
`workspaceRole` and others are removed. Leave `workspaceIds` unset or empty to not manage memberships:
an empty list removes none.

Every service account is an implicit `workspace_user` of the default workspace. List that workspace
to give the account another role there. Taking it off the list while other workspaces stay listed
returns the account to `workspace_user`. Emptying the list leaves the last role in place, so set
`workspaceRole: workspace_user` first to drop it.

The provider cannot give a service account the `admin` organization role — only the Console can — but
an admin service account made there can still be adopted and managed. The exception is the service
account the provider itself signs in with: a wrong role there would lock the provider out, so the
provider refuses it with an error, even for `[Observe]`, and it is managed in the Console. The check
covers the `ClusterProviderConfig` the resource uses, not the accounts of other configs.

### Federation rule connection details

A `FederationRule` with `writeConnectionSecretToRef` writes what a workload needs for its own token
exchange: `FEDERATION_RULE_ID`, `ORGANIZATION_ID`, `SERVICE_ACCOUNT_ID` and `WORKSPACE_ID`
(empty when the rule applies to all workspaces).

## Deleting

Anthropic archives instead of deleting, so deleting a resource archives its object. If Anthropic
refuses to archive an issuer or a service account while a live federation rule uses it, the provider
retries until the rule is gone.

To stop managing an object without archiving it, leave `Delete` out of `spec.managementPolicies`,
for example `[Observe, Create, Update, LateInitialize]`. With `[Observe]` alone the provider only
reports the object's state in `status.atProvider` and never changes it.

The same setting removes a resource for the service account or federation rule the provider signs in
with: such a resource reports an error, and its deletion waits until `Delete` is left out.

## Operate

The provider polls each resource every 5 minutes by default (`--poll`); observing one costs one to
three requests, and adopting by name lists the kind. It logs no token, assertion, request URL or
body, and puts none in conditions or events.

Only one provider pod works at a time, even during a rollout (`--leader-election`, on by default).
A pod that runs without it, such as one from a version where it was off by default, does not take
part: the old and the new pod can then overlap briefly during an upgrade or a rollback.

The provider reads a Secret directly when a resource or provider config names it, and keeps no
others in memory; `--enable-secret-cache` caches every Secret it may list instead.

## Contribute

Build and test with `make` (see [`AGENTS.md`](AGENTS.md) for the layout and the checks a change must
pass). The generated files under `apis/v1alpha1/zz_generated.*` and `package/crds/` come from
`make generate`; never edit them by hand.

## Report a bug

Open an [issue](https://github.com/devantler-tech/provider-anthropic/issues). Report a security
vulnerability privately through
[Report a vulnerability](https://github.com/devantler-tech/provider-anthropic/security/advisories/new)
instead.

## License

Apache-2.0, see [`LICENSE`](LICENSE).
