// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Command fake-api serves the tests' fake Anthropic on port 8000, so that
// hack/first-use.sh can try the examples in a cluster without an organization.
package main

import (
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
)

// The identity that examples/install.yaml gives the provider, and that the
// README tells users to match in their bootstrap rule.
const (
	audience = "https://api.anthropic.com"
	subject  = "system:serviceaccount:crossplane-system:provider-anthropic"
)

func main() {
	fake := anthropictest.NewServer()
	fake.AddOwnRule()
	fake.AcceptAssertion = fromInstallExample

	server := &http.Server{
		Addr:              "127.0.0.1:8000",
		Handler:           fake.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}

// fromInstallExample reports whether a service account token has the audience
// and subject of the install example. It does not check the signature.
func fromInstallExample(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Audience []string `json:"aud"`
		Subject  string   `json:"sub"`
	}
	return json.Unmarshal(payload, &claims) == nil && slices.Contains(claims.Audience, audience) && claims.Subject == subject
}
