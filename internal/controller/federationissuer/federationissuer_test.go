// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package federationissuer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"

	"github.com/devantler-tech/provider-anthropic/apis/v1alpha1"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic"
	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
	"github.com/devantler-tech/provider-anthropic/internal/controller/controllertest"
)

const issuerURL = "https://oidc.example.com"

func newCR(name string) *v1alpha1.FederationIssuer {
	return &v1alpha1.FederationIssuer{
		ObjectMeta: metav1.ObjectMeta{Namespace: "anthropic-admin", Name: "example"},
		Spec: v1alpha1.FederationIssuerSpec{ForProvider: v1alpha1.FederationIssuerParameters{
			Name: name, IssuerURL: issuerURL,
		}},
	}
}

func lastBody(t *testing.T, srv *anthropictest.Server, path string) map[string]any {
	t.Helper()
	var body string
	for _, r := range srv.RequestsTo("POST", path) {
		if r.Path == path {
			body = r.Body
		}
	}
	if body == "" {
		t.Fatalf("no POST %s request", path)
	}
	out := map[string]any{}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestObserveNotFound(t *testing.T) {
	_, c := controllertest.Client(t)
	cr := newCR("cluster")
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists || meta.GetExternalName(cr) != "" {
		t.Fatalf("Observe() = %+v, %v; want no issuer", obs, err)
	}
}

func TestObserveAdoptsByName(t *testing.T) {
	srv, c := controllertest.Client(t)
	i := srv.AddIssuer("cluster", issuerURL)
	cr := newCR("cluster")
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.ResourceExists || !obs.ResourceUpToDate || !obs.ResourceLateInitialized || meta.GetExternalName(cr) != i.ID {
		t.Fatalf("Observe() = %+v, external name %q; want %s adopted", obs, meta.GetExternalName(cr), i.ID)
	}
	p := cr.Spec.ForProvider
	if !ptr.Deref(p.CheckJTI, false) || ptr.Deref(p.MaxJWTLifetimeSeconds, 0) != 3600 {
		t.Fatalf("late-initialized spec = %+v", p)
	}
	if a := cr.Status.AtProvider; a.ID != i.ID || a.JWKSType != anthropic.JWKSDiscovery || a.IssuerURL != issuerURL {
		t.Fatalf("status.atProvider = %+v", a)
	}
}

func TestObserveAmbiguousName(t *testing.T) {
	srv, c := controllertest.Client(t)
	srv.AddIssuer("cluster", issuerURL)
	i := srv.AddIssuer("other", issuerURL)
	srv.Lock()
	i.Name = "cluster"
	srv.Unlock()
	_, err := NewExternal(c).Observe(context.Background(), newCR("cluster"))
	if err == nil || !strings.Contains(err.Error(), `2 live federation issuers are named "cluster"`) {
		t.Fatalf("Observe() error = %v, want the ambiguity", err)
	}
}

func TestObserveArchived(t *testing.T) {
	srv, c := controllertest.Client(t)
	i := srv.AddIssuer("cluster", issuerURL)
	srv.Lock()
	i.ArchivedAt = ptr.To(time.Now())
	srv.Unlock()
	for name, externalName := range map[string]string{"ByID": i.ID, "ByName": ""} {
		t.Run(name, func(t *testing.T) {
			cr := newCR("cluster")
			meta.SetExternalName(cr, externalName)
			obs, err := NewExternal(c).Observe(context.Background(), cr)
			if err != nil || obs.ResourceExists {
				t.Fatalf("Observe() = %+v, %v; an archived issuer does not exist", obs, err)
			}
		})
	}
}

func inlineJWKS(keys ...string) *v1alpha1.JWKS {
	j := &v1alpha1.JWKS{Type: anthropic.JWKSInline}
	for _, k := range keys {
		j.Keys = append(j.Keys, runtime.RawExtension{Raw: []byte(k)})
	}
	return j
}

func TestCreateInline(t *testing.T) {
	srv, c := controllertest.Client(t)
	cr := newCR("cluster")
	cr.Spec.ForProvider.JWKS = inlineJWKS(`{"kty":"RSA","kid":"k1","n":"abc","e":"AQAB"}`)
	cr.Spec.ForProvider.MaxJWTLifetimeSeconds = ptr.To[int64](600)
	if _, err := NewExternal(c).Create(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(meta.GetExternalName(cr), anthropic.FederationIssuerIDPrefix) {
		t.Fatalf("external name = %q", meta.GetExternalName(cr))
	}
	body := lastBody(t, srv, "/v1/organizations/federation_issuers")
	jwks, _ := body["jwks"].(map[string]any)
	keys, _ := jwks["keys"].([]any)
	if body["name"] != "cluster" || body["issuer_url"] != issuerURL || jwks["type"] != "inline" || len(keys) != 1 || body["max_jwt_lifetime_seconds"] != float64(600) {
		t.Fatalf("create body = %v", body)
	}
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate {
		t.Fatalf("Observe() after Create() = %+v, %v", obs, err)
	}
}

func TestCreateRefusesKeyThatIsNotAnObject(t *testing.T) {
	srv, c := controllertest.Client(t)
	cr := newCR("cluster")
	cr.Spec.ForProvider.JWKS = inlineJWKS(`{"kid":"k1"}`, `"not-a-key"`)
	if _, err := NewExternal(c).Create(context.Background(), cr); err == nil || !strings.Contains(err.Error(), "jwks.keys[1]") {
		t.Fatalf("Create() error = %v, want the second key refused", err)
	}
	if n := len(srv.RequestsTo("POST", "/v1/organizations/federation_issuers")); n != 0 {
		t.Fatalf("Create() sent %d requests with an invalid key", n)
	}
}

func TestCreateNameTaken(t *testing.T) {
	srv, c := controllertest.Client(t)
	srv.AddIssuer("cluster", issuerURL)
	if _, err := NewExternal(c).Create(context.Background(), newCR("cluster")); !anthropic.IsConflict(err) {
		t.Fatalf("Create() error = %v, want a conflict", err)
	}
}

// TestUpdateSendsOnlyChangedFields switches the issuer to an explicit JWKS
// URL: neither the unchanged fields nor those Observe late-initialized are
// sent.
func TestUpdateSendsOnlyChangedFields(t *testing.T) {
	srv, c := controllertest.Client(t)
	i := srv.AddIssuer("cluster", issuerURL)
	cr := newCR("cluster")
	meta.SetExternalName(cr, i.ID)
	cr.Spec.ForProvider.JWKS = &v1alpha1.JWKS{Type: anthropic.JWKSExplicitURL, URL: ptr.To("https://keys.example.com/jwks.json")}
	e := NewExternal(c)
	obs, err := e.Observe(context.Background(), cr)
	if err != nil || obs.ResourceUpToDate || obs.Diff != "jwks" {
		t.Fatalf("Observe() = %+v, %v; want the JWKS to differ", obs, err)
	}
	if _, err := e.Update(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	body := lastBody(t, srv, "/v1/organizations/federation_issuers/"+i.ID)
	if len(body) != 1 || body["jwks"] == nil {
		t.Fatalf("update body = %v, want only the JWKS", body)
	}
	obs, err = NewExternal(c).Observe(context.Background(), cr)
	if err != nil || !obs.ResourceUpToDate {
		t.Fatalf("Observe() after Update() = %+v, %v", obs, err)
	}
}

func TestDelete(t *testing.T) {
	srv, c := controllertest.Client(t)
	i := srv.AddIssuer("cluster", issuerURL)
	cr := newCR("cluster")
	meta.SetExternalName(cr, i.ID)
	if _, err := NewExternal(c).Delete(context.Background(), cr); err != nil {
		t.Fatal(err)
	}
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil || obs.ResourceExists {
		t.Fatalf("Observe() after Delete() = %+v, %v", obs, err)
	}
}

func TestDeleteWhileUsed(t *testing.T) {
	srv, c := controllertest.Client(t)
	i := srv.AddIssuer("cluster", issuerURL)
	a := srv.AddServiceAccount("ci")
	srv.AddRule("ci", i.ID, a.ID, anthropictest.DefaultWorkspaceID)
	cr := newCR("cluster")
	meta.SetExternalName(cr, i.ID)
	if _, err := NewExternal(c).Delete(context.Background(), cr); !anthropic.IsBadRequest(err) {
		t.Fatalf("Delete() error = %v, want Anthropic's refusal while a rule uses the issuer", err)
	}
}

func TestDeleteGone(t *testing.T) {
	_, c := controllertest.Client(t)
	cr := newCR("cluster")
	meta.SetExternalName(cr, "fdis_missing")
	if _, err := NewExternal(c).Delete(context.Background(), cr); err != nil {
		t.Fatalf("Delete() of an issuer that is gone = %v", err)
	}
}

func TestSameJWKS(t *testing.T) {
	discovery := &v1alpha1.JWKS{Type: anthropic.JWKSDiscovery, CACertPEM: ptr.To("PEM")}
	cases := map[string]struct {
		want *v1alpha1.JWKS
		got  anthropic.JWKS
		same bool
	}{
		"Unmanaged":     {want: nil, got: anthropic.JWKS{Type: anthropic.JWKSInline}, same: true},
		"OtherType":     {want: discovery, got: anthropic.JWKS{Type: anthropic.JWKSExplicitURL}},
		"CANotReported": {want: discovery, got: anthropic.JWKS{Type: anthropic.JWKSDiscovery}, same: true},
		"CADiffers":     {want: discovery, got: anthropic.JWKS{Type: anthropic.JWKSDiscovery, CACertPEM: "OTHER"}},
		// An update replaces the whole JWKS, so sending the spec removes a CA
		// or discovery base that it leaves out.
		"CARemoved":            {want: &v1alpha1.JWKS{Type: anthropic.JWKSDiscovery}, got: anthropic.JWKS{Type: anthropic.JWKSDiscovery, CACertPEM: "PEM"}},
		"DiscoveryBaseRemoved": {want: &v1alpha1.JWKS{Type: anthropic.JWKSDiscovery}, got: anthropic.JWKS{Type: anthropic.JWKSDiscovery, DiscoveryBase: "https://oidc.example"}},
		"KeysNotReported":      {want: inlineJWKS(`{"kid":"k1"}`), got: anthropic.JWKS{Type: anthropic.JWKSInline}, same: true},
		"KeysSameAsNumbers":    {want: inlineJWKS(`{"kid":"k1","x":1}`), got: anthropic.JWKS{Type: anthropic.JWKSInline, Keys: []map[string]any{{"kid": "k1", "x": int64(1)}}}, same: true},
		"KeysDiffer":           {want: inlineJWKS(`{"kid":"k1"}`), got: anthropic.JWKS{Type: anthropic.JWKSInline, Keys: []map[string]any{{"kid": "k2"}}}},
		"ExplicitURLDiffers":   {want: &v1alpha1.JWKS{Type: anthropic.JWKSExplicitURL, URL: ptr.To("https://a")}, got: anthropic.JWKS{Type: anthropic.JWKSExplicitURL, URL: "https://b"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			same, err := sameJWKS(tc.want, tc.got)
			if err != nil || same != tc.same {
				t.Fatalf("sameJWKS() = %v, %v; want %v", same, err, tc.same)
			}
		})
	}
}

func TestObserveWithoutLateInitializeKeepsSpec(t *testing.T) {
	srv, c := controllertest.Client(t)
	i := srv.AddIssuer("cluster", issuerURL)
	cr := newCR("cluster")
	controllertest.WithoutLateInitialize(cr)
	obs, err := NewExternal(c).Observe(context.Background(), cr)
	if err != nil {
		t.Fatal(err)
	}
	if !obs.ResourceLateInitialized || meta.GetExternalName(cr) != i.ID {
		t.Fatalf("Observe() = %+v, external name %q; want %s adopted", obs, meta.GetExternalName(cr), i.ID)
	}
	if p := cr.Spec.ForProvider; p.CheckJTI != nil || p.MaxJWTLifetimeSeconds != nil {
		t.Fatalf("spec = %+v; want it left unset without LateInitialize", p)
	}
}
