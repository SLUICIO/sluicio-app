// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestParseLogLevels(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/v1/logs?level=Warn&level=&level=fatal", nil)
	got, err := parseLogLevels(r)
	if err != nil || !reflect.DeepEqual(got, []string{"warn", "fatal"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	r = httptest.NewRequest("GET", "/api/v1/logs?level=critical", nil)
	if _, err := parseLogLevels(r); err == nil {
		t.Fatal("an unknown level must be refused, not silently read as every level")
	}
}
