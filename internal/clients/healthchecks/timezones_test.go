// SPDX-FileCopyrightText: 2026 The devantler-tech Authors and The Crossplane Authors
//
// SPDX-License-Identifier: Apache-2.0

package healthchecks

import "testing"

func TestCanonicalTimezone(t *testing.T) {
	cases := map[string]string{
		"Europe/Kiev":       "Europe/Kyiv",
		"US/Eastern":        "America/New_York",
		"Zulu":              "Etc/UTC",
		"Europe/Copenhagen": "Europe/Copenhagen",
		"Not/AZone":         "Not/AZone",
	}
	for in, want := range cases {
		if got := CanonicalTimezone(in); got != want {
			t.Errorf("CanonicalTimezone(%q) = %q, want %q", in, got, want)
		}
	}
	// A canonical name is never itself replaced, or a spec could never match.
	for legacy, canonical := range legacyTimezones {
		if _, ok := legacyTimezones[canonical]; ok {
			t.Errorf("%q maps to %q, which is itself a legacy name", legacy, canonical)
		}
	}
}
