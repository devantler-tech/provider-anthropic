// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package reconciler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/devantler-tech/provider-healthchecks/apis/v1alpha1"
	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks"
	"github.com/devantler-tech/provider-healthchecks/internal/clients/healthchecks/healthcheckstest"
)

const (
	mrNamespace = "monitoring"
	pcName      = "default"
)

type tracker struct{ tracked int }

func (t *tracker) Track(context.Context, resource.ModernManaged) error {
	t.tracked++
	return nil
}

func credentialsSecret(ns, name, url string) *corev1.Secret {
	data := fmt.Sprintf(`{"apiKey":%q,"baseURL":%q}`, healthcheckstest.APIKey, url)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Data:       map[string][]byte{"credentials": []byte(data)},
	}
}

// toFake sends every request to the fake, whatever host it names, so that
// credentials for the hosted service are tested offline.
type toFake struct{ target *url.URL }

func (t toFake) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = t.target.Scheme, t.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func secretSource(ns, name string) v1alpha1.ProviderCredentials {
	return v1alpha1.ProviderCredentials{
		Source: xpv2.CredentialsSourceSecret,
		CommonCredentialSelectors: xpv2.CommonCredentialSelectors{SecretRef: &xpv2.SecretKeySelector{
			SecretReference: xpv2.SecretReference{Namespace: ns, Name: name},
			Key:             "credentials",
		}},
	}
}

func check(kind string) *v1alpha1.Check {
	cr := &v1alpha1.Check{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: "example"}}
	cr.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: kind, Name: pcName})
	return cr
}

func TestNewClient(t *testing.T) {
	s := healthcheckstest.New(t)
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		objs    []client.Object
		mg      *v1alpha1.Check
		wantErr string
	}{
		// The hosted service; toFake sends its requests to the fake.
		"ProviderConfig": {
			objs: []client.Object{
				credentialsSecret(mrNamespace, "healthchecks", ""),
				&v1alpha1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: pcName}, Spec: v1alpha1.ProviderConfigSpec{Credentials: secretSource("", "healthchecks")}},
			},
			mg: check(v1alpha1.ProviderConfigKind),
		},
		"ProviderConfigCannotSetBaseURL": {
			objs: []client.Object{
				credentialsSecret(mrNamespace, "healthchecks", s.URL),
				&v1alpha1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: pcName}, Spec: v1alpha1.ProviderConfigSpec{Credentials: secretSource("", "healthchecks")}},
			},
			mg:      check(v1alpha1.ProviderConfigKind),
			wantErr: "may only use the hosted Healthchecks",
		},
		"ProviderConfigCannotReadAnotherNamespace": {
			objs: []client.Object{
				credentialsSecret("crossplane-system", "healthchecks", s.URL),
				&v1alpha1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: pcName}, Spec: v1alpha1.ProviderConfigSpec{Credentials: secretSource("crossplane-system", "healthchecks")}},
			},
			mg:      check(v1alpha1.ProviderConfigKind),
			wantErr: "cannot get credentials",
		},
		"ProviderConfigCannotReadEnvironment": {
			objs: []client.Object{
				&v1alpha1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: pcName}, Spec: v1alpha1.ProviderConfigSpec{Credentials: v1alpha1.ProviderCredentials{
					Source:                    xpv2.CredentialsSourceEnvironment,
					CommonCredentialSelectors: xpv2.CommonCredentialSelectors{Env: &xpv2.EnvSelector{Name: "HOME"}},
				}}},
			},
			mg:      check(v1alpha1.ProviderConfigKind),
			wantErr: "must read its credentials from a Secret",
		},
		"ClusterProviderConfig": {
			objs: []client.Object{
				credentialsSecret("crossplane-system", "healthchecks", s.URL),
				&v1alpha1.ClusterProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: pcName}, Spec: v1alpha1.ProviderConfigSpec{Credentials: secretSource("crossplane-system", "healthchecks")}},
			},
			mg: check(v1alpha1.ClusterProviderConfigKind),
		},
		"MissingProviderConfig": {
			mg:      check(v1alpha1.ProviderConfigKind),
			wantErr: "cannot get ProviderConfig",
		},
		"UnknownKind": {
			mg:      check("SomethingElse"),
			wantErr: "unsupported provider config kind",
		},
		"MalformedCredentials": {
			objs: []client.Object{
				&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: "healthchecks"}, Data: map[string][]byte{"credentials": []byte(`{"baseURL":"https://healthchecks.example.com"}`)}},
				&v1alpha1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Namespace: mrNamespace, Name: pcName}, Spec: v1alpha1.ProviderConfigSpec{Credentials: secretSource("", "healthchecks")}},
			},
			mg:      check(v1alpha1.ProviderConfigKind),
			wantErr: "cannot parse credentials",
		},
	}
	target, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	viaFake := healthchecks.WithHTTPClient(&http.Client{Transport: toFake{target}})
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objs...).Build()
			tr := &tracker{}
			c, err := NewClient(context.Background(), kube, tr, tc.mg, viaFake)
			if tr.tracked != 1 {
				t.Errorf("usage tracked %d times, want 1", tr.tracked)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("NewClient error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			// The client authenticates with the key it was given.
			if _, err := c.ListChannels(context.Background()); err != nil {
				t.Errorf("ListChannels with the resolved client: %v", err)
			}
		})
	}
}
