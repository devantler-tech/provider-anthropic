# AGENTS.md — provider-anthropic

Conventions for AI agents working in this repo. This is the **canonical** instructions file (plain
Markdown, read natively by GitHub Copilot, Cursor, Codex, … and by Claude Code via the `CLAUDE.md` →
`@AGENTS.md` shim). The monorepo's root [`AGENTS.md`](https://github.com/devantler-tech/monorepo/blob/main/AGENTS.md)
holds the **shared engineering contract** (PR/commit conventions, trust gate, guardrails, draft-PR
discipline); the rules below are what's **specific to this repo**.

## What this repo is

A native [Crossplane](https://crossplane.io) provider for the administration of an
[Anthropic](https://www.anthropic.com) organization. It manages four namespaced kinds in the API
group `anthropic.m.crossplane.io`, version `v1alpha1`: `Workspace`, `ServiceAccount`,
`FederationIssuer` and `FederationRule`, so a GitOps repository can declare them instead of someone
clicking them together in the Claude Console. It is hand-written Go on
[crossplane-runtime](https://github.com/crossplane/crossplane-runtime) v2, adapted from
`devantler-tech/provider-healthchecks`: no Upjet and no Terraform. It calls the Anthropic Admin API
through the official SDK, `github.com/anthropics/anthropic-sdk-go/v2`, which sends
`anthropic-version: 2026-10-21`.

## Repository layout

| Path                                                                             | Contents                                                                       |
|----------------------------------------------------------------------------------|--------------------------------------------------------------------------------|
| `apis/v1alpha1/*_types.go`                                                       | the four kinds and the provider config: fields, validation markers, CEL rules  |
| `apis/v1alpha1/zz_generated.*.go`                                                | **generated** deepcopy, managed-resource methods and reference resolvers       |
| `package/crds/**`                                                                | **generated** CRDs                                                             |
| `apis/validation_test.go`                                                        | checks `examples/` and the CRD rules against the generated CRDs, offline       |
| `internal/clients/anthropic`                                                     | the client: federation settings, token exchange, one method per operation      |
| `internal/clients/anthropic/anthropictest`                                       | an in-memory fake of the Admin API and the token endpoint, for tests           |
| `internal/controller/reconciler`                                                 | what every controller shares: ClusterProviderConfig → client, adoption, wiring |
| `internal/controller/{workspace,serviceaccount,federationissuer,federationrule}` | one controller per kind                                                        |
| `internal/controller/controllertest`                                             | connects controller tests to the fake                                          |
| `internal/controller/config`                                                     | the `ClusterProviderConfig` usage controller                                   |
| `cmd/provider`                                                                   | the provider binary                                                            |
| `examples/**`                                                                    | install, provider config and one example per kind (placeholders, no IDs)       |
| `hack/first-use.sh`, `hack/fake-api`                                             | tries `examples/` in a kind cluster, against the fake API (CI)                 |
| `hack/validate-examples.sh`                                                      | applies `examples/` to a throwaway cluster with `--dry-run=server` (CI)        |
| `build/`                                                                         | the `crossplane/build` submodule: make targets for build, lint, test, xpkg     |

## Authentication

The Admin API accepts only an `org:admin` OAuth bearer token. The provider gets it by Workload
Identity Federation: it exchanges its own pod's projected service account token (fixed path
`/var/run/secrets/anthropic.com/token`, audience `https://api.anthropic.com`) at `POST /v1/oauth/token`
with the SDK's `config.ExchangeFederationAssertion`, under an `org:admin` bootstrap rule the user
creates in the Console. Only a `ClusterProviderConfig` exists; its Secret holds
`organizationId`, `federationRuleId` and optionally `serviceAccountId`, `workspaceId` (JSON under
`secretRef.key`, or one key each), and nothing else. The token path is the `--identity-token-file`
flag and the base URL the hidden `--api-base-url` flag (tests only); neither reads an environment
variable, and no Kubernetes object can set them.

`TokenSource` (`internal/clients/anthropic/federation.go`) caches the access token per
`ClusterProviderConfig` (the `Pool` keeps one client per config) and exchanges again two minutes
before expiry. It does not use the SDK's own federation token cache: that one re-exchanges the same
assertion on an advisory refresh or a 401, which Anthropic refuses for a token with a `jti`. The
`Pool` keeps one `ledger` per organization, shared by every client of that organization; it
remembers the hash of the last assertion presented and serializes the exchanges, so the same
identity token is never presented twice to one organization, even by two configs. Configs of
different organizations exchange the same token independently: each organization has its own
issuers, and a `jti` is single-use per issuer.

## Behaviour that must not regress

- **Namespaces not in `spec.allowedNamespaces` are refused before anything else.** `NewClient`
  (`internal/controller/reconciler/reconciler.go`) checks the allow-list before tracking usage,
  reading the Secret or calling Anthropic. `TestNewClient` and `TestConnectRefusesBeforeAnyCall`
  guard it. A `providerConfigRef` of any kind but `ClusterProviderConfig` is refused the same way.
- **No user-writable object sets the token path or the API address.** `TestParseFederation`,
  `TestFederationHasNoPathOrURL`, `TestSettingsBaseURL`, `TestNewClient/SecretCannotSetTokenPath`
  and `TestValidation/ClusterProviderConfigTokenPath` guard it.
- **A single-use assertion is never replayed.** `TestTokenCachedUntilRefresh`,
  `TestTokenExpiredWithoutRotation`, `TestTokenNotReplayedAfter401`,
  `TestTokenSharedIdentityAcrossConfigs`, `TestTokenExchangeServerErrorMayRetry`,
  `TestTokenExchangeRateLimitedMayRetry` and `TestPoolReusesClientUntilSettingsChange` guard it.
- **Nothing secret reaches a log, condition or event.** Errors carry the status, Anthropic's error
  type, a truncated message and the request ID, never the token, the assertion, a request URL or a
  body; transport errors lose their URL (`withoutPath`). `TestErrorMapping`,
  `TestTransportErrorIsSanitized`, `TestExchangeTransportErrorIsSanitized`, `TestWithoutPath`,
  `TestTokenExchangeRefusedIsSanitized` and
  `TestAuthorizeRefusesOtherHosts` (the bearer token goes only to the API's own host) guard it.
- **Adoption by name.** Without an ID as external name, exactly one live object with the spec's name
  is adopted (`ResourceLateInitialized`), several are an error, none means create. An unknown or
  archived ID counts as gone and is dropped from the external name, so a replacement whose create
  response was lost is adopted by name, not created twice. `TestFind`, `TestFindForgetsGoneID`
  and every controller's `TestObserve*` guard it.
- **Only Anthropic's own 404 means gone.** It has the error type `not_found_error`. Any other 404,
  such as a proxy's page, is an error, never "does not exist". Anthropic may answer an unknown
  route with that type too, so a wrong path could still read as gone. `TestOnlyAnthropicSaysMissing` and
  `TestObserveProxyNotFound` guard it.
- **Update sends only what the user set and what differs.** `Update` uses the spec as it was before
  `Observe` late-initialized it in the same reconcile. Every controller's
  `TestUpdateSendsOnlyChangedFields` (or `…ManagedFields`) guards it; `TestUpdateKeepsConsoleAdmin`
  guards that an unchanged `admin` role is never sent.
- **Explicit memberships match `workspaceIds` when set.** An empty list clears all explicit
  memberships. Omitting the list leaves them unmanaged. Implicit memberships are never removed.
  `TestMemberships*` and `TestServiceAccountWorkspaceIDsRoundTrip` guard this distinction.
- **A federation rule's connection details are exactly** `FEDERATION_RULE_ID`, `ORGANIZATION_ID`,
  `SERVICE_ACCOUNT_ID`, `WORKSPACE_ID`. `TestConnectionDetailKeys` and `wantDetails` in
  `federationrule_test.go` guard it.
- **Only workspace scopes.** `oauthScope` is `workspace:developer` or `workspace:inference`;
  `TestValidation/RuleAdminScope` guards it.

## Anthropic API behaviour the code assumes

Not confirmed by the documentation; each is handled defensively and mirrored by `anthropictest`:

- A rule created or updated with `workspace_id` may report it in `workspace_ids` or only in the
  legacy `workspace_id` (`EnabledWorkspaces` reads both; `TestCreateLegacyWorkspace`).
- An update with `workspace_id` replaces a single enablement but is refused when there are several,
  so the controller first disables all but one.
- Names are unique among live service accounts, issuers and rules (409 otherwise); not assumed for
  workspaces. Duplicates are handled by the ambiguity error either way.
- Archiving an issuer or service account in use by a live rule is refused (400); archiving an
  archived object succeeds; a missing object answers 404, which `Delete` treats as gone.
- `ca_cert_pem` and inline JWKS keys may not be returned; they are compared only when reported.
- A federated token cannot give a service account the `admin` role; the client refuses it before
  sending.
- A refused exchange (4xx other than 429) may have recorded the assertion's `jti`, so it is treated
  as used. A rate limit (429) or a server error (5xx) refuses the request before the token is looked
  at, so the same assertion may be presented again (`consumed`).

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
publishes on release. `make local-deploy` installs it into Crossplane on a kind cluster, `make first-use`
then tries `examples/` there against the fake API, and
`hack/validate-examples.sh` dry-runs `examples/` against a disposable cluster; CI runs all three. No test
ever contacts the real Anthropic API.

## Generated artifacts — never hand-edit

`apis/v1alpha1/zz_generated.*.go` and `package/crds/**` are produced by `make generate` (controller-gen
and angryjet, pinned as `tool` dependencies in `go.mod`). Change the API in `apis/v1alpha1/*_types.go`
(field markers, `+kubebuilder:validation:XValidation` rules, `+crossplane:generate:reference` markers),
then **re-run the generator**.

## Maintenance

The **roadmap of record** is this repo's GitHub Issues (native `Epic` issue types, sub-issue links and
milestones). Triage incoming issues into that structure; use native issue types rather than duplicate
classification labels. Implementing PRs use `Fixes #N`. Shared cross-repo rules and the draft-PR
discipline live in the monorepo root `AGENTS.md`.

Repo-specific watch-list for the daily engineer:

- **Track the SDK and the Admin API.** When `anthropic-sdk-go` ships a release, check the
  `Organization` services (workspaces, service accounts, federation issuers and rules), the
  `config.ExchangeFederationAssertion` helper and the default `anthropic-version`; confirm or retire
  the assumptions above, and update `internal/clients/anthropic` and `anthropictest` together.
- **Dependencies.** crossplane-runtime, crossplane/apis and controller-tools move together; regenerate
  after bumping them and check the CRD diff.
- **CI/CD health.** CI runs lint, `make generate` drift, unit tests, example validation, a local deploy
  and the package build; the release workflow publishes and signs the xpkg at
  `ghcr.io/devantler-tech/provider-anthropic`. Keep both green; root-cause failures.
- **Agent-file freshness.** Keep this `AGENTS.md` in sync with the layout, the validate commands, the
  assumptions and the generated-artifact list. Copilot reads `AGENTS.md` directly — don't let it drift.
