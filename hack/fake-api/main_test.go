// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/base64"
	"testing"
)

func TestFromInstallExample(t *testing.T) {
	cases := map[string]struct {
		claims string
		want   bool
	}{
		"Example":       {claims: `{"aud":["` + audience + `"],"sub":"` + subject + `"}`, want: true},
		"OtherAudience": {claims: `{"aud":["https://kubernetes.default.svc"],"sub":"` + subject + `"}`},
		"OtherAccount":  {claims: `{"aud":["` + audience + `"],"sub":"system:serviceaccount:crossplane-system:default"}`},
		"NoClaims":      {claims: `{}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			token := "header." + base64.RawURLEncoding.EncodeToString([]byte(tc.claims)) + ".signature"
			if got := fromInstallExample(token); got != tc.want {
				t.Errorf("fromInstallExample() = %t, want %t", got, tc.want)
			}
		})
	}
	if fromInstallExample("not-a-token") {
		t.Error("fromInstallExample() = true for a value that is no token")
	}
}
