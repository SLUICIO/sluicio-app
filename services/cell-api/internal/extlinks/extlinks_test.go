// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package extlinks

import (
	"strings"
	"testing"
)

func TestNormalizeKeepsOrderAndDropsEmptyRows(t *testing.T) {
	got, err := Normalize([]Link{
		{Label: " Runbook ", URL: " https://wiki.example.com/orders "},
		{},
		{Label: "  ", URL: "  "},
		{URL: "http://console.example.com:8080/x?y=1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Link{
		{Label: "Runbook", URL: "https://wiki.example.com/orders"},
		{URL: "http://console.example.com:8080/x?y=1"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNormalizeRefusesWhatIsNotAWebAddress(t *testing.T) {
	// Each of these would render as a link that runs or reveals
	// something on click, or goes nowhere.
	for _, u := range []string{
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
		"file:///etc/passwd",
		"//example.com/no-scheme",
		"example.com",
		"https://",
		"ftp://example.com",
	} {
		if _, err := Normalize([]Link{{URL: u}}); err == nil || !IsValidationError(err) {
			t.Errorf("%q was accepted (err %v)", u, err)
		}
	}
}

func TestNormalizeWantsAURLForALabel(t *testing.T) {
	if _, err := Normalize([]Link{{Label: "Runbook"}}); err == nil {
		t.Error("a label without a URL was accepted")
	}
}

func TestNormalizeLimits(t *testing.T) {
	many := make([]Link, MaxLinks+1)
	for i := range many {
		many[i] = Link{URL: "https://example.com"}
	}
	if _, err := Normalize(many); err == nil {
		t.Errorf("%d links were accepted", len(many))
	}
	if _, err := Normalize(many[:MaxLinks]); err != nil {
		t.Errorf("%d links were refused: %v", MaxLinks, err)
	}
	if _, err := Normalize([]Link{{Label: strings.Repeat("x", MaxLabelLen+1), URL: "https://example.com"}}); err == nil {
		t.Error("an overlong label was accepted")
	}
	if _, err := Normalize([]Link{{URL: "https://example.com/" + strings.Repeat("x", MaxURLLen)}}); err == nil {
		t.Error("an overlong URL was accepted")
	}
}
