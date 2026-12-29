# Reference

How `provider-anthropic` behaves in detail. To install it and create a first resource, start with the
[README](../README.md).

## How the provider authenticates

The Admin API accepts only an OAuth access token with the `org:admin` scope. The provider gets one
through Anthropic Workload Identity Federation:

1. It reads its pod's projected service account token from `/var/run/secrets/anthropic.com/token`.
2. It exchanges that token at `POST /v1/oauth/token` (an RFC 7523 JWT bearer grant) under a
   federation rule you create once, by hand, in the Claude Console.
3. It uses the access token until two minutes before it expires, then exchanges the identity token
   again. The kubelet rotates a projected token after 80% of its lifetime, so with the 600-second
   token of the example runtime config a new one appears about every eight minutes.

No key is stored anywhere: the settings Secret holds only IDs. An identity token that carries a `jti`
claim can be exchanged only once, so the provider re-reads the file for every exchange and does not
present a token again once Anthropic has answered with anything but a rate limit (429) or a server
error (5xx); if the kubelet has not rotated it yet, the provider waits and retries. After such an
answer, or when no readable answer arrives at all, the provider may present the same token again. If
Anthropic had in fact accepted it, that second exchange is refused as a replay, and the provider waits
for the next token.
The identity tokens are shared by every ClusterProviderConfig of the same organization, so use one
ClusterProviderConfig per organization: one whose exchange is refused still uses up tokens the
others need.

## Several provider configs

There is **no namespaced `ProviderConfig`** kind: the provider's Anthropic identity is its pod's own,
and a namespaced config would hand it to every namespace. A managed resource whose
`spec.providerConfigRef.kind` is anything but `ClusterProviderConfig` is refused. Managed resources
use the `ClusterProviderConfig` named `default` unless they set `spec.providerConfigRef`.

Several `ClusterProviderConfig`s work, but they share the one pod identity, and each exchange uses
up the current token for that organization: a second one for the same organization waits for the
kubelet to rotate it (at most about eight minutes with the example's `expirationSeconds: 600`).
Configurations for different organizations do not wait for each other. Prefer one per organization.

## Adoption by name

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

## What can change

| Kind               | Updated in place                                                                     | Fixed once created (CEL rule or error) |
|--------------------|--------------------------------------------------------------------------------------|----------------------------------------|
| `Workspace`        | name, display colour, allowed and default inference geos                             | `dataResidency.workspaceGeo`           |
| `ServiceAccount`   | description, organization role (`developer` only from the provider), workspaces      | name                                   |
| `FederationIssuer` | name, issuer URL, JWKS, `checkJti`, `maxJwtLifetimeSeconds`                          | —                                      |
| `FederationRule`   | name, description, match, target, scope, token lifetime, workspace or all workspaces | issuer                                 |

Only fields the spec sets are compared and sent. A `ServiceAccount`'s `workspaceIds` sets its
explicit workspace memberships. The provider adds missing memberships and removes the others.
Use `workspaceIds: []` to remove every explicit membership. Omit `workspaceIds` to leave memberships
unmanaged. Remove any `workspaceIdRefs` and `workspaceIdSelector` first so they cannot refill the list.
Without a `workspaceRole`, the account keeps the role it already has in a listed workspace, and a new
membership gets `workspace_developer`.

Up to v1.0.7 an unset `workspaceRole` was stored as `workspace_developer`. Upgrading does not remove
the stored value, so the provider keeps enforcing it. If you did not set the field yourself, remove it
once, after the upgrade, from each `ServiceAccount` that existed before it:

```bash
kubectl patch serviceaccounts.anthropic.m.crossplane.io <name> -n <namespace> --type json \
  -p '[{"op": "remove", "path": "/spec/forProvider/workspaceRole"}]'
```

A new `ServiceAccount` that lists the default workspace without a `workspaceRole` now stays
`workspace_user` there. Up to v1.0.7 it became `workspace_developer`.

Every service account is an implicit `workspace_user` of the default workspace. List that workspace
and set `workspaceRole` to give the account another role there. Removing this workspace from the list or
setting `workspaceIds: []` removes the explicit role and restores the implicit `workspace_user` role.

The provider cannot give a service account the `admin` organization role — only the Console can — but
an admin service account made there can still be adopted and managed. The exception is the service
account the provider itself signs in with: a wrong role there would lock the provider out, so the
provider refuses it with an error, even for `[Observe]`, and it is managed in the Console. The check
covers the `ClusterProviderConfig` the resource uses, not the accounts of other configs.

## Federation rule connection details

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
