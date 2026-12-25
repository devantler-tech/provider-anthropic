// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package apis_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

const (
	group = "anthropic.m.crossplane.io"

	// unsupported is how the API server refuses a value outside an enum.
	unsupported = "Unsupported value"

	// sameNamespace is how a reference or selector into another namespace is
	// refused.
	sameNamespace = "references and selectors stay in the resource's own namespace: leave namespace unset"
)

// A crd validates objects of one kind as the API server does on create:
// defaulting, pruning of unknown fields, OpenAPI schema validation and the
// CEL rules (x-kubernetes-validations).
type crd struct {
	structural *structuralschema.Structural
	schema     validation.SchemaValidator
	cel        *cel.Validator
}

// loadCRDs reads the generated CRDs, keyed by apiVersion and kind.
func loadCRDs(t *testing.T) map[string]*crd {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "package", "crds", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no CRDs found under package/crds: %v", err)
	}
	out := map[string]*crd{}
	for _, f := range files {
		data, err := os.ReadFile(f) //nolint:gosec // Test fixture paths from the repository.
		if err != nil {
			t.Fatal(err)
		}
		def := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.UnmarshalStrict(data, def); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, v := range def.Spec.Versions {
			internal := &apiextensions.JSONSchemaProps{}
			if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v.Schema.OpenAPIV3Schema, internal, nil); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			s, err := structuralschema.NewStructural(internal)
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			sv, _, err := validation.NewSchemaValidator(internal)
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			out[def.Spec.Group+"/"+v.Name+"/"+def.Spec.Names.Kind] = &crd{
				structural: s,
				schema:     sv,
				cel:        cel.NewValidator(s, true, celconfig.PerCallLimit),
			}
		}
	}
	return out
}

// validate returns every reason the API server would reject obj on create.
func (c *crd) validate(obj map[string]any) field.ErrorList {
	return c.validateUpdate(obj, nil)
}

// validateUpdate returns every reason the API server would reject obj, as
// an update of old when old is not nil, so that transition rules apply.
func (c *crd) validateUpdate(obj, old map[string]any) field.ErrorList {
	defaulting.Default(obj, c.structural)
	var errs field.ErrorList
	opts := structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true}
	for _, p := range pruning.PruneWithOptions(obj, c.structural, true, opts) {
		errs = append(errs, field.Invalid(field.NewPath(p), nil, "unknown field"))
	}
	errs = append(errs, validation.ValidateCustomResource(nil, obj, c.schema)...)
	var oldObj any
	if old != nil {
		defaulting.Default(old, c.structural)
		oldObj = old
	}
	celErrs, _ := c.cel.Validate(context.Background(), nil, c.structural, obj, oldObj, celconfig.RuntimeCELCostBudget)
	return append(errs, celErrs...)
}

// documents returns every YAML document of a file.
func documents(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // Test fixture paths from the repository.
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // Read-only file.
	var out []map[string]any
	dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	for {
		doc := map[string]any{}
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(doc) > 0 {
			out = append(out, doc)
		}
	}
}

func key(obj map[string]any) string {
	apiVersion, _ := obj["apiVersion"].(string)
	kind, _ := obj["kind"].(string)
	return apiVersion + "/" + kind
}

// TestExamples validates every manifest of this provider's API group under
// examples/ against the generated CRDs, and requires an example of each kind.
func TestExamples(t *testing.T) {
	crds := loadCRDs(t)
	seen := map[string]bool{}
	err := filepath.WalkDir(filepath.Join("..", "examples"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".yaml") {
			return err
		}
		for _, doc := range documents(t, path) {
			if !strings.HasPrefix(key(doc), group+"/") {
				continue
			}
			c, ok := crds[key(doc)]
			if !ok {
				t.Errorf("%s: no CRD for %s", path, key(doc))
				continue
			}
			for _, e := range c.validate(doc) {
				t.Errorf("%s: %s", path, e)
			}
			seen[key(doc)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for k := range crds {
		if !strings.HasSuffix(k, "/ProviderConfigUsage") && !seen[k] {
			t.Errorf("no example of %s under examples/", k)
		}
	}
}

// manifest decodes a manifest of this provider's API group and gives it
// metadata.
func manifest(t *testing.T, m string) map[string]any {
	t.Helper()
	obj := map[string]any{}
	if err := yaml.Unmarshal([]byte(m), &obj); err != nil {
		t.Fatal(err)
	}
	obj["apiVersion"] = group + "/v1alpha1"
	if _, ok := obj["metadata"]; !ok {
		obj["metadata"] = map[string]any{"name": "example", "namespace": "anthropic-admin"}
	}
	return obj
}

func wantErrors(t *testing.T, errs field.ErrorList, wantErr string) {
	t.Helper()
	if wantErr == "" {
		if len(errs) > 0 {
			t.Fatalf("validation errors = %v, want none", errs)
		}
		return
	}
	if len(errs) == 0 || !strings.Contains(errs.ToAggregate().Error(), wantErr) {
		t.Fatalf("validation errors = %v, want one containing %q", errs, wantErr)
	}
}

// TestValidation proves the CRDs' field rules and CEL rules on create.
func TestValidation(t *testing.T) {
	crds := loadCRDs(t)
	const (
		rule   = `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:serviceaccount:apps:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"`
		issuer = `{kind: FederationIssuer, spec: {forProvider: {name: cluster, issuerUrl: "https://oidc.example.com"`
	)
	cases := map[string]struct {
		manifest string
		wantErr  string
	}{
		"WorkspaceMinimal": {manifest: `{kind: Workspace, spec: {forProvider: {name: Apps Team}}}`},
		"WorkspaceFull": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps, displayColor: "#6c5bB9", dataResidency: {allowedInferenceGeos: [us, global], defaultInferenceGeo: us, workspaceGeo: us}}}}`,
		},
		"WorkspaceUnrestricted": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps, dataResidency: {allowedInferenceGeos: [unrestricted], defaultInferenceGeo: global}}}}`,
		},
		"WorkspaceUnrestrictedAndUS": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps, dataResidency: {allowedInferenceGeos: [unrestricted, us]}}}}`,
			wantErr:  "unrestricted cannot be combined with specific geos",
		},
		"WorkspaceDefaultGeoNotAllowed": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps, dataResidency: {allowedInferenceGeos: [us], defaultInferenceGeo: global}}}}`,
			wantErr:  "defaultInferenceGeo must",
		},
		"WorkspaceUnknownGeo": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps, dataResidency: {workspaceGeo: eu}}}}`,
			wantErr:  unsupported,
		},
		"WorkspaceBadColor": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps, displayColor: purple}}}`,
			wantErr:  "spec.forProvider.displayColor in body should match",
		},
		"WorkspaceNoName": {
			manifest: `{kind: Workspace, spec: {forProvider: {}}}`,
			wantErr:  "spec.forProvider.name: Required value",
		},
		"WorkspaceLongName": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: "` + strings.Repeat("n", 256) + `"}}}`,
			wantErr:  "spec.forProvider.name: Too long",
		},
		"WorkspaceDefaultsToClusterProviderConfig": {
			manifest: `{kind: Workspace, spec: {forProvider: {name: apps}, providerConfigRef: {kind: ClusterProviderConfig, name: default}}}`,
		},

		"ServiceAccount": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci-bot, description: CI, organizationRole: developer, workspaceIdRefs: [{name: apps}], workspaceRole: workspace_user}}}`,
		},
		"ServiceAccountUppercaseName": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: CI}}}`,
			wantErr:  "spec.forProvider.name in body should match '^[a-z0-9-]+$'",
		},
		"ServiceAccountUnknownRole": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci, organizationRole: owner}}}`,
			wantErr:  unsupported,
		},
		"ServiceAccountWorkspaceIDNotAnID": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci, workspaceIds: [apps]}}}`,
			wantErr:  "spec.forProvider.workspaceIds[0] in body should match '^wrkspc_'",
		},
		"ServiceAccountUnknownWorkspaceRole": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci, workspaceRole: workspace_owner}}}`,
			wantErr:  unsupported,
		},
		"ServiceAccountWorkspaceSelector": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci, workspaceIdSelector: {matchLabels: {team: apps}}}}}`,
		},
		"ServiceAccountWorkspaceRefOtherNamespace": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci, workspaceIdRefs: [{name: apps}, {name: other, namespace: other}]}}}`,
			wantErr:  "spec.forProvider.workspaceIdRefs: Invalid value: " + sameNamespace,
		},
		"ServiceAccountWorkspaceSelectorOtherNamespace": {
			manifest: `{kind: ServiceAccount, spec: {forProvider: {name: ci, workspaceIdSelector: {namespace: other, matchLabels: {team: apps}}}}}`,
			wantErr:  "spec.forProvider.workspaceIdSelector: Invalid value: " + sameNamespace,
		},

		"IssuerDiscovery":   {manifest: issuer + `, jwks: {type: discovery, discoveryBase: "https://keys.example.com"}, checkJti: true, maxJwtLifetimeSeconds: 3600}}}`},
		"IssuerExplicitURL": {manifest: issuer + `, jwks: {type: explicit_url, url: "https://keys.example.com/jwks.json"}}}}`},
		"IssuerInline":      {manifest: issuer + `, jwks: {type: inline, keys: [{kty: RSA, kid: k1, n: abc, e: AQAB}]}}}}`},
		"IssuerNoURL": {
			manifest: `{kind: FederationIssuer, spec: {forProvider: {name: cluster}}}`,
			wantErr:  "spec.forProvider.issuerUrl: Required value",
		},
		"IssuerDiscoveryWithURL": {
			manifest: issuer + `, jwks: {type: discovery, url: "https://keys.example.com"}}}}`,
			wantErr:  "a discovery JWKS takes only discoveryBase and caCertPem",
		},
		"IssuerExplicitURLWithoutURL": {
			manifest: issuer + `, jwks: {type: explicit_url}}}}`,
			wantErr:  "an explicit_url JWKS needs url",
		},
		"IssuerInlineWithoutKeys": {
			manifest: issuer + `, jwks: {type: inline}}}}`,
			wantErr:  "an inline JWKS needs keys",
		},
		"IssuerUnknownJWKSType": {
			manifest: issuer + `, jwks: {type: static}}}}`,
			wantErr:  unsupported,
		},
		"IssuerLifetimeTooLong": {
			manifest: issuer + `, maxJwtLifetimeSeconds: 176401}}}`,
			wantErr:  "spec.forProvider.maxJwtLifetimeSeconds in body should be less than or equal to 176400",
		},

		"Rule":      {manifest: rule + `, description: CI, tokenLifetimeSeconds: 3600}}}`},
		"RuleByIDs": {manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerId: fdis_1, match: {claims: {repository: org/repo}}, target: {serviceAccountId: svac_1}, workspaceId: wrkspc_1, oauthScope: "workspace:inference"}}}`},
		"RuleAllWorkspaces": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {condition: "claims.env == 'prod'"}, target: {serviceAccountIdRef: {name: ci}}, appliesToAllWorkspaces: true, oauthScope: "workspace:developer"}}}`,
		},
		"RuleAdminScope": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "org:admin"}}}`,
			wantErr:  "Unsupported value: \"org:admin\"",
		},
		"RuleWithoutIssuer": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "set spec.forProvider.issuerId, issuerIdRef or issuerIdSelector",
		},
		"RuleWithoutTarget": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "set serviceAccountId, serviceAccountIdRef or serviceAccountIdSelector",
		},
		"RuleWithoutWorkspace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "set exactly one of spec.forProvider.workspaceId",
		},
		"RuleWorkspaceAndAll": {
			manifest: rule + `, appliesToAllWorkspaces: true}}}`,
			wantErr:  "set exactly one of spec.forProvider.workspaceId",
		},
		"RuleAllWorkspacesFalse": {
			manifest: rule + `, appliesToAllWorkspaces: false}}}`,
		},
		"RuleEmptyMatch": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {audience: "https://api.anthropic.com"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "set at least one of subjectPrefix, claims and condition",
		},
		"RuleLoneWildcard": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "*"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "subjectPrefix cannot be a lone *",
		},
		"RuleIssuerIDNotAnID": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerId: cluster, match: {subjectPrefix: "system:"}, target: {serviceAccountId: svac_1}, workspaceId: wrkspc_1, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.issuerId in body should match '^fdis_'",
		},
		"RuleTokenLifetimeTooShort": {
			manifest: rule + `, tokenLifetimeSeconds: 59}}}`,
			wantErr:  "spec.forProvider.tokenLifetimeSeconds in body should be greater than or equal to 60",
		},
		"RuleRefSameNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdSelector: {matchLabels: {app: ci}}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
		},
		"RuleIssuerRefOtherNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster, namespace: other}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.issuerIdRef: Invalid value: " + sameNamespace,
		},
		"RuleIssuerSelectorOtherNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdSelector: {namespace: other, matchLabels: {app: ci}}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.issuerIdSelector: Invalid value: " + sameNamespace,
		},
		"RuleTargetRefOtherNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci, namespace: team-a}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.target.serviceAccountIdRef: Invalid value: " + sameNamespace,
		},
		"RuleTargetSelectorOtherNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdSelector: {namespace: team-a, matchLabels: {app: ci}}}, workspaceIdRef: {name: apps}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.target.serviceAccountIdSelector: Invalid value: " + sameNamespace,
		},
		"RuleWorkspaceRefOtherNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdRef: {name: apps, namespace: other}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.workspaceIdRef: Invalid value: " + sameNamespace,
		},
		"RuleWorkspaceSelectorOtherNamespace": {
			manifest: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerIdRef: {name: cluster}, match: {subjectPrefix: "system:"}, target: {serviceAccountIdRef: {name: ci}}, workspaceIdSelector: {namespace: other, matchLabels: {app: ci}}, oauthScope: "workspace:developer"}}}`,
			wantErr:  "spec.forProvider.workspaceIdSelector: Invalid value: " + sameNamespace,
		},

		"ClusterProviderConfig": {
			manifest: `{kind: ClusterProviderConfig, metadata: {name: default}, spec: {allowedNamespaces: [anthropic-admin], credentials: {source: Secret, secretRef: {namespace: crossplane-system, name: anthropic, key: federation}}}}`,
		},
		"ClusterProviderConfigNoNamespaces": {
			manifest: `{kind: ClusterProviderConfig, metadata: {name: default}, spec: {allowedNamespaces: [], credentials: {source: Secret, secretRef: {namespace: crossplane-system, name: anthropic}}}}`,
			wantErr:  "spec.allowedNamespaces: Invalid value: 0: spec.allowedNamespaces in body should have at least 1 items",
		},
		"ClusterProviderConfigWithoutNamespaces": {
			manifest: `{kind: ClusterProviderConfig, metadata: {name: default}, spec: {credentials: {source: Secret, secretRef: {namespace: crossplane-system, name: anthropic}}}}`,
			wantErr:  "spec.allowedNamespaces: Required value",
		},
		"ClusterProviderConfigWildcardNamespace": {
			manifest: `{kind: ClusterProviderConfig, metadata: {name: default}, spec: {allowedNamespaces: ["*"], credentials: {source: Secret, secretRef: {namespace: crossplane-system, name: anthropic}}}}`,
			wantErr:  "spec.allowedNamespaces[0] in body should match",
		},
		"ClusterProviderConfigOtherSource": {
			manifest: `{kind: ClusterProviderConfig, metadata: {name: default}, spec: {allowedNamespaces: [a], credentials: {source: InjectedIdentity, secretRef: {namespace: crossplane-system, name: anthropic}}}}`,
			wantErr:  unsupported,
		},
		"ClusterProviderConfigTokenPath": {
			manifest: `{kind: ClusterProviderConfig, metadata: {name: default}, spec: {allowedNamespaces: [a], identityTokenFile: /etc/passwd, credentials: {source: Secret, secretRef: {namespace: crossplane-system, name: anthropic}}}}`,
			wantErr:  "spec.identityTokenFile: Invalid value: null: unknown field",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			obj := manifest(t, tc.manifest)
			c, ok := crds[key(obj)]
			if !ok {
				t.Fatalf("no CRD for %s", key(obj))
			}
			wantErrors(t, c.validate(obj), tc.wantErr)
		})
	}
}

// TestNoDefaultWorkspaceRole proves that an unset role stays unset: a default
// would change the role an account already has in a workspace.
func TestNoDefaultWorkspaceRole(t *testing.T) {
	c := loadCRDs(t)[group+"/v1alpha1/ServiceAccount"]
	obj := manifest(t, `{kind: ServiceAccount, spec: {forProvider: {name: ci, workspaceIds: [wrkspc_a]}}}`)
	wantErrors(t, c.validate(obj), "")
	p := obj["spec"].(map[string]any)["forProvider"].(map[string]any)
	if got, ok := p["workspaceRole"]; ok {
		t.Fatalf("workspaceRole = %v, want it unset", got)
	}
}

// TestTransitionRules proves the rules that guard fields Anthropic cannot
// change.
func TestTransitionRules(t *testing.T) {
	crds := loadCRDs(t)
	const rule = `{kind: FederationRule, spec: {forProvider: {name: ci, match: {subjectPrefix: "system:"}, target: {serviceAccountId: svac_1}, workspaceId: wrkspc_1, oauthScope: "workspace:developer"`
	cases := map[string]struct {
		old, new string
		wantErr  string
	}{
		"WorkspaceRename": {
			old: `{kind: Workspace, spec: {forProvider: {name: apps}}}`,
			new: `{kind: Workspace, spec: {forProvider: {name: applications}}}`,
		},
		"WorkspaceGeoChanged": {
			old:     `{kind: Workspace, spec: {forProvider: {name: apps, dataResidency: {workspaceGeo: us}}}}`,
			new:     `{kind: Workspace, spec: {forProvider: {name: apps, dataResidency: {workspaceGeo: other}}}}`,
			wantErr: "Unsupported value",
		},
		"ServiceAccountRename": {
			old:     `{kind: ServiceAccount, spec: {forProvider: {name: ci}}}`,
			new:     `{kind: ServiceAccount, spec: {forProvider: {name: cd}}}`,
			wantErr: "spec.forProvider.name is immutable",
		},
		"ServiceAccountDescription": {
			old: `{kind: ServiceAccount, spec: {forProvider: {name: ci}}}`,
			new: `{kind: ServiceAccount, spec: {forProvider: {name: ci, description: CI}}}`,
		},
		"RuleIssuerChanged": {
			old:     rule + `, issuerId: fdis_1}}}`,
			new:     rule + `, issuerId: fdis_2}}}`,
			wantErr: "spec.forProvider.issuerId is immutable once set",
		},
		"RuleIssuerRemoved": {
			old:     rule + `, issuerId: fdis_1}}}`,
			new:     rule + `, issuerIdRef: {name: cluster}}}}`,
			wantErr: "spec.forProvider.issuerId is immutable once set",
		},
		"RuleIssuerResolved": {
			old: rule + `, issuerIdRef: {name: cluster}}}}`,
			new: rule + `, issuerIdRef: {name: cluster}, issuerId: fdis_1}}}`,
		},
		"RuleWorkspaceChanged": {
			old: rule + `, issuerId: fdis_1}}}`,
			new: `{kind: FederationRule, spec: {forProvider: {name: ci, issuerId: fdis_1, match: {subjectPrefix: "system:"}, target: {serviceAccountId: svac_1}, workspaceId: wrkspc_2, oauthScope: "workspace:developer"}}}`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			old, obj := manifest(t, tc.old), manifest(t, tc.new)
			c, ok := crds[key(obj)]
			if !ok {
				t.Fatalf("no CRD for %s", key(obj))
			}
			wantErrors(t, c.validateUpdate(obj, old), tc.wantErr)
		})
	}
}
