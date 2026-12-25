// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

// Command fake-api serves the tests' fake Anthropic on port 8000, so that
// hack/first-use.sh can try the examples in a cluster without an organization.
package main

import (
	"log"
	"net/http"
	"time"

	"github.com/devantler-tech/provider-anthropic/internal/clients/anthropic/anthropictest"
)

func main() {
	fake := anthropictest.NewServer()
	fake.AddOwnRule()

	server := &http.Server{
		Addr:              "127.0.0.1:8000",
		Handler:           fake.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}
