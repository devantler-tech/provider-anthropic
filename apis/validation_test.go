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

const group = "healthchecks.m.crossplane.io"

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
	defaulting.Default(obj, c.structural)
	var errs field.ErrorList
	opts := structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true}
	for _, p := range pruning.PruneWithOptions(obj, c.structural, true, opts) {
		errs = append(errs, field.Invalid(field.NewPath(p), nil, "unknown field"))
	}
	errs = append(errs, validation.ValidateCustomResource(nil, obj, c.schema)...)
	celErrs, _ := c.cel.Validate(context.Background(), nil, c.structural, obj, nil, celconfig.RuntimeCELCostBudget)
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

// TestCheckValidation proves the CRD's field rules and CEL rules: a check
// has a timeout or a schedule, a timezone only with a schedule, and every
// field the Healthchecks API bounds is bounded the same way.
func TestCheckValidation(t *testing.T) {
	crds := loadCRDs(t)
	cases := map[string]struct {
		manifest string
		wantErr  string
	}{
		"Empty": {
			manifest: `{kind: Check, spec: {forProvider: {}}}`,
		},
		"ObservedWithoutSpec": {
			manifest: `{kind: Check, spec: {managementPolicies: [Observe], forProvider: {}}}`,
		},
		"SimpleCheck": {
			manifest: `{kind: Check, spec: {forProvider: {name: Backups, slug: prod-backups_1, tags: [prod, db], timeout: 300, grace: 60, methods: POST, channels: [My Phone], successKeywords: [ok, all done]}}}`,
		},
		"CronCheck": {
			manifest: `{kind: Check, spec: {forProvider: {schedule: "0 3 * * *", timezone: Europe/Copenhagen, grace: 31536000}}}`,
		},
		"EmptyLists": {
			manifest: `{kind: Check, spec: {forProvider: {tags: [], channels: [], startKeywords: []}}}`,
		},
		"TimeoutAndSchedule": {
			manifest: `{kind: Check, spec: {forProvider: {timeout: 300, schedule: "0 3 * * *"}}}`,
			wantErr:  "spec.forProvider.timeout and spec.forProvider.schedule are mutually exclusive",
		},
		"TimezoneWithoutSchedule": {
			manifest: `{kind: Check, spec: {forProvider: {timeout: 300, timezone: UTC}}}`,
			wantErr:  "spec.forProvider.timezone is only allowed with spec.forProvider.schedule",
		},
		"TimeoutTooShort": {
			manifest: `{kind: Check, spec: {forProvider: {timeout: 59}}}`,
			wantErr:  "spec.forProvider.timeout: Invalid value: 59: spec.forProvider.timeout in body should be greater than or equal to 60",
		},
		"GraceTooLong": {
			manifest: `{kind: Check, spec: {forProvider: {grace: 31536001}}}`,
			wantErr:  "spec.forProvider.grace in body should be less than or equal to",
		},
		"UppercaseSlug": {
			manifest: `{kind: Check, spec: {forProvider: {slug: Prod}}}`,
			wantErr:  "spec.forProvider.slug in body should match",
		},
		"LongName": {
			manifest: `{kind: Check, spec: {forProvider: {name: "` + strings.Repeat("n", 101) + `"}}}`,
			wantErr:  "spec.forProvider.name: Too long",
		},
		"UnknownMethods": {
			manifest: `{kind: Check, spec: {forProvider: {methods: GET}}}`,
			wantErr:  "Unsupported value",
		},
		"TagWithSpace": {
			manifest: `{kind: Check, spec: {forProvider: {tags: ["prod db"]}}}`,
			wantErr:  "spec.forProvider.tags[0] in body should match",
		},
		"ChannelWithComma": {
			manifest: `{kind: Check, spec: {forProvider: {channels: ["a,b"]}}}`,
			wantErr:  "spec.forProvider.channels[0] in body should match",
		},
		"KeywordWithComma": {
			manifest: `{kind: Check, spec: {forProvider: {failureKeywords: ["fail,error"]}}}`,
			wantErr:  "spec.forProvider.failureKeywords[0] in body should match",
		},
		"KeywordWithOuterSpace": {
			manifest: `{kind: Check, spec: {forProvider: {startKeywords: [" start"]}}}`,
			wantErr:  "spec.forProvider.startKeywords[0] in body should match",
		},
		"EmptySchedule": {
			manifest: `{kind: Check, spec: {forProvider: {schedule: ""}}}`,
			wantErr:  "spec.forProvider.schedule in body should be at least 1 chars long",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			obj := map[string]any{}
			if err := yaml.Unmarshal([]byte(tc.manifest), &obj); err != nil {
				t.Fatal(err)
			}
			obj["apiVersion"] = group + "/v1alpha1"
			obj["metadata"] = map[string]any{"name": "example", "namespace": "default"}
			c, ok := crds[key(obj)]
			if !ok {
				t.Fatalf("no CRD for %s", key(obj))
			}
			errs := c.validate(obj)
			if tc.wantErr == "" {
				if len(errs) > 0 {
					t.Fatalf("validation errors = %v, want none", errs)
				}
				return
			}
			if !strings.Contains(errs.ToAggregate().Error(), tc.wantErr) {
				t.Fatalf("validation errors = %v, want one containing %q", errs, tc.wantErr)
			}
		})
	}
}
