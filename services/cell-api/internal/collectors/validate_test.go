// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package collectors

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The Configuration tab checks the effective configuration as the collector
// reported it; a configuration to send is checked as written. Only the
// first may tell OTelFlow to accept what the collector leaves out.
func TestValidateSaysWhichConfigurationItChecks(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		if body["version"] == "9.9.9" {
			http.Error(w, "unknown version", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(Validation{Valid: true})
	}))
	defer srv.Close()
	v := &Validator{BaseURL: srv.URL + "/otelflow/"}

	if _, err := v.Validate(context.Background(), "receivers: {}", "v0.166.0", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[0]["effective"]; ok {
		t.Fatalf("a configuration as written was sent as effective: %v", got[0])
	}
	if got[0]["version"] != "0.166.0" {
		t.Fatalf("version = %v", got[0]["version"])
	}

	// An unknown version falls back to OTelFlow's default and keeps saying
	// the configuration is the effective one.
	res, err := v.Validate(context.Background(), "receivers: {}", "9.9.9", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1]["effective"] != true || got[2]["effective"] != true || got[2]["version"] != "" {
		t.Fatalf("requests = %v", got)
	}
	if res.CheckedVersion != "" {
		t.Fatalf("checked version = %q, want OTelFlow's default", res.CheckedVersion)
	}
}
