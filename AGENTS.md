# AGENTS.md — provider-healthchecks

Conventions for AI agents working in this repo. This is the **canonical** instructions file (plain
Markdown, read natively by GitHub Copilot, Cursor, Codex, … and by Claude Code via the `CLAUDE.md` →
`@AGENTS.md` shim). The monorepo's root [`AGENTS.md`](https://github.com/devantler-tech/monorepo/blob/main/AGENTS.md)
holds the **shared engineering contract** (PR/commit conventions, trust gate, guardrails, draft-PR
discipline); the rules below are what's **specific to this repo**.

## What this repo is

A native [Crossplane](https://crossplane.io) provider for [Healthchecks.io](https://healthchecks.io),
hosted or self-hosted. It manages Healthchecks **checks** as a namespaced Kubernetes resource, `Check`
(API group `healthchecks.m.crossplane.io`, version `v1alpha1`), so a GitOps repository can declare
them instead of someone clicking them together. It is hand-written Go on
[crossplane-runtime](https://github.com/crossplane/crossplane-runtime) v2, adapted from
`devantler-tech/provider-umami`, which started from
[`crossplane/provider-template`](https://github.com/crossplane/provider-template): no Upjet and no
Terraform. It talks to the Healthchecks Management API v3.

**Integrations (channels) are not managed**: the API can list them but not create or change them. A
`Check` refers to integrations by id or exact name.

## Repository layout

| Path                                             | Contents                                                                   |
|--------------------------------------------------|----------------------------------------------------------------------------|
| `apis/v1alpha1/check_types.go`                   | the `Check` API: fields, validation markers, CEL rules                     |
| `apis/v1alpha1/providerconfig_types.go`          | `ProviderConfig`, `ClusterProviderConfig`, `ProviderConfigUsage`           |
| `apis/v1alpha1/zz_generated.*.go`                | **generated** deepcopy and managed-resource methods                        |
| `package/crds/**`                                | **generated** CRDs                                                         |
| `apis/validation_test.go`                        | checks `examples/` and the CRD rules against the generated CRDs, offline   |
| `internal/clients/healthchecks`                  | the HTTP client: credentials, one method per endpoint, list helpers        |
| `internal/clients/healthchecks/healthcheckstest` | an in-memory fake of the API for tests, mirroring its behaviour            |
| `internal/controller/reconciler`                 | what every controller shares: ProviderConfig → client, reconciler wiring   |
| `internal/controller/check`                      | the `Check` controller: `Observe`, `Create`, `Update`, `Delete`            |
| `internal/controller/config`                     | the `ProviderConfig` and `ClusterProviderConfig` controllers               |
| `cmd/provider`                                   | the provider binary                                                        |
| `examples/**`                                    | install, provider config and a `Check` (placeholders only)                 |
| `hack/validate-examples.sh`                      | applies `examples/` to a throwaway cluster with `--dry-run=server` (CI)    |
| `build/`                                         | the `crossplane/build` submodule: make targets for build, lint, test, xpkg |

## Authentication

A provider config's credentials are one JSON value: `{"apiKey": "...", "baseURL": "..."}`. `apiKey` is
a **read-write** API key of one Healthchecks project; `baseURL` is optional (default
`https://healthchecks.io`, a path prefix is kept). The key goes only in the `X-Api-Key` header. A
namespaced `ProviderConfig` may only read a `Secret` in its own namespace (its `secretRef.namespace` is
ignored) and may only use the default `baseURL`; other credential sources and a self-hosted
Healthchecks need a `ClusterProviderConfig`.

## Healthchecks API

Verified against the [API documentation](https://healthchecks.io/docs/api/) and
`healthchecks/healthchecks` `master` as of 2026-12 (`hc/api/views.py`: `Spec`, `_update`,
`create_check`, `update_check`, `delete_check`, `channels`; `hc/api/models.py`: `Check.to_dict`;
`hc/api/decorators.py`: `authorize`, `authorize_read`):

| Operation                  | Endpoint                         | Answers                                                                                                      |
|----------------------------|----------------------------------|--------------------------------------------------------------------------------------------------------------|
| Observe                    | `GET /api/v3/checks/<uuid>`      | 200 check; 404 (HTML) when missing                                                                           |
| Create                     | `POST /api/v3/checks/`           | 201 new check; with `unique` (sent as `["slug"]` when the spec has a slug), 200 and the found check, updated |
| Update                     | `POST /api/v3/checks/<uuid>`     | 200 check; omitted fields are unchanged                                                                      |
| Delete                     | `DELETE /api/v3/checks/<uuid>`   | 200; 404 counts as gone                                                                                      |
| Integrations               | `GET /api/v3/channels/`          | 200 `{"channels": [{"id", "name", "kind"}]}`                                                                 |
| (unused by the controller) | `GET /api/v3/checks/?slug=&tag=` | 200 `{"checks": [...]}`                                                                                      |

Behaviour the code relies on, each mirrored by `healthcheckstest` and covered by a test: a missing or
wrong key is 401 `{"error": "missing api key" | "wrong api key"}`, and a read-only key is refused on
writes and answered without `uuid`, `ping_url` and `channels` on reads; too many requests is 429; a
validation failure is 400 `{"error": "..."}`; a collection route without its trailing slash is a
redirect (the client follows none, so it builds exact paths); a path that is not a lowercase UUID is
404, so the client refuses non-UUID ids before sending and lowercases the rest; `tz` is stored under
its current name (`check_tz`, `hc/lib/tz.py`); a check is simple (`timeout` in the response) or cron
(`schedule` and `tz` instead); sending `schedule` makes it cron and sending `timeout` without
`schedule` makes it simple (`Spec.kind()`, not in the documentation); `channels` in a response is the
integration ids sorted and comma-joined, `""` for none; integration references are resolved, and
rejected, before Healthchecks saves anything. Rate limit: about 100 requests a minute.

## Behaviour that must not regress

- **The API key never leaks.** Only in the `X-Api-Key` header, never in a URL, body, log line or
  error, and redacted if a proxy echoes it. `TestRequests`, `TestAPIKeyIsRedacted`,
  `TestUnauthorized` and `TestParseCredentials` guard it.
- **The key leaves the cluster only over TLS.** `baseURL` must be `https`, except `localhost` and a
  host ending in `.svc` or `.svc.cluster.local`; never a name without dots, which the node's search
  domains can resolve outside the cluster. `TestPlainHTTPOnlyInsideTheCluster` guards it. No redirect
  is ever followed: `TestRedirectsAreRefused`. Only a `ClusterProviderConfig` may set `baseURL`:
  `TestNewClient`.
- **The ping URL is not in `status`.** It is published only as the connection detail `pingURL`.
  `TestObserveStatus` and `TestAdoption` guard it. This is not secrecy: the check's UUID, its external
  name, pings it too, so the README tells users to limit who may read `Check`s.
- **A repeated create does not add a check when the spec has a slug.** `Create` sends
  `unique: ["slug"]` for a non-empty slug, and nothing for none. `TestCreate` and `TestCreateRepeated`
  guard it.
- **Only a real 404 means "gone".** A 429, a 401, a redirect, an empty body or a non-UUID external name
  is an error, never "the check does not exist", which would create a second check or release one
  without deleting it. `TestObserveRateLimited`, `TestRateLimited`, `TestInvalidUUIDIsNotSent` and
  `TestEmptyBodyIsAnError` guard it. The one exception is a non-UUID external name on a resource being
  deleted, which names no check and must not hold up the deletion: `TestDeleteWithInvalidExternalName`.
- **A read-only key is refused clearly.** `TestReadOnlyKey` guards it.
- **Only real drift updates.** `Observe` compares only the fields the spec sets; tags, integrations
  and keywords compare as sets, and a legacy time zone name as its current one. `TestDrift` covers
  every field; `TestLegacyTimezone` and `TestCanonicalTimezone` the time zones.
- **Update sends only what the user set.** `Update` uses the spec as it was before `Observe`
  late-initialized it in the same reconcile. `TestUpdateSendsOnlyManagedFields` guards it.
- **Late initialization never fills `timeout`, `schedule`, `timezone` or `channels`.** A filled
  timeout would make the CEL rule refuse a schedule added later, and a filled integration id would
  fail every reconcile once someone deletes that integration. `TestSwitchKind` and
  `TestLateInitialize` guard it; `TestLateInitializeEmptyLists` guards that an empty list is saved as
  `[]`.
- **Integration names resolve before anything is sent.** A name matching no integration or several
  is an error and nothing is created. `TestCreateResolvesChannelsFirst` and `TestResolveChannels`
  guard it. The integrations are listed at most once per reconcile, and not at all for `[]`:
  `TestChannelsListedOncePerReconcile`.
- **A deletion is never blocked by a broken integration reference.** `Observe` skips resolving
  names while the resource is being deleted. `TestObserveWhileDeleting` guards it.

## Validate before every PR

```sh
make generate            # go generate ./apis/... + go mod tidy; never hand-edit generated output
git diff --exit-code     # generated tree must be clean (no codegen drift)
go build ./...           # compiles
go vet ./...
go test ./...            # includes the example and CRD-rule validation
make lint                # golangci-lint, 0 issues
```

`make build` additionally assembles the Crossplane package image (xpkg) — it needs Docker and is what CI
publishes on release. `make local-deploy` installs it into Crossplane on a kind cluster, and
`hack/validate-examples.sh` dry-runs `examples/` against a disposable cluster; CI runs both. No test
ever contacts a real Healthchecks.

## Generated artifacts — never hand-edit

`apis/v1alpha1/zz_generated.*.go` and `package/crds/**` are produced by `make generate` (controller-gen
and angryjet, pinned as `tool` dependencies in `go.mod`). Change the API in `apis/v1alpha1/*_types.go`
(field markers, `+kubebuilder:validation:XValidation` rules), then **re-run the generator**.

## Maintenance

The **roadmap of record** is this repo's GitHub Issues (native `Epic` issue types, sub-issue links and
milestones). Triage incoming issues into that structure; use native issue types rather than duplicate
classification labels. Implementing PRs use `Fixes #N`. Shared cross-repo rules and the draft-PR
discipline live in the monorepo root `AGENTS.md`.

Repo-specific watch-list for the daily engineer:

- **Track the Healthchecks API.** When [`healthchecks/healthchecks`](https://github.com/healthchecks/healthchecks)
  ships a release, diff `hc/api/views.py` (`Spec`, `_update`, the check and channel views),
  `Check.to_dict` and `hc/api/decorators.py` against the last verified state, and re-read the
  [API documentation](https://healthchecks.io/docs/api/). Update `internal/clients/healthchecks` and the
  `healthcheckstest` fake together, then the verified date in this file. A `v4` API is a new API
  version, not a bump.
- **Dependencies.** crossplane-runtime, crossplane/apis and controller-tools move together; regenerate
  after bumping them and check the CRD diff.
- **CI/CD health.** CI runs lint, `make generate` drift, unit tests, example validation, a local deploy
  and the package build; the release workflow publishes and signs the xpkg at
  `ghcr.io/devantler-tech/provider-healthchecks`. Keep both green; root-cause failures.
- **Agent-file freshness.** Keep this `AGENTS.md` in sync with the layout, the validate commands, the
  endpoint table and the generated-artifact list. Copilot reads `AGENTS.md` directly — don't let it drift.
