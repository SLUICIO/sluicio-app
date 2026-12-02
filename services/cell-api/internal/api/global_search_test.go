// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

// A name is found however its words are joined, and what begins with the
// query comes before what contains it.
func TestNameGroupIsForgivingAndRanked(t *testing.T) {
	cands := []GlobalSearchHit{{Label: "Zeta kalkylator"}, {Label: "Pre-Kalk"}, {Label: "kalk.service"}, {Label: "Kalk_batch"}, {Label: "Orders"}}
	g := nameGroup("integration", "Integrations", "/integrations", normalizeSearch("KALK"), cands)
	var got []string
	for _, h := range g.Hits {
		got = append(got, h.Label)
	}
	if strings.Join(got, "|") != "kalk.service|Kalk_batch|Pre-Kalk|Zeta kalkylator" {
		t.Errorf("got %q", got)
	}
	if g.HasMore {
		t.Error("nothing was left out")
	}
	if g := nameGroup("x", "", "", normalizeSearch("INT 01002"), []GlobalSearchHit{{Label: "INT01002 OrderSync"}}); len(g.Hits) != 1 {
		t.Error("a space in the query kept the name from being found")
	}
	if g := nameGroup("x", "", "", normalizeSearch("försäljning"), []GlobalSearchHit{{Label: "FÖRSÄLJNING"}}); len(g.Hits) != 1 {
		t.Error("letters outside ASCII do not match")
	}
}

func TestGroupsAreCapped(t *testing.T) {
	var hits []GlobalSearchHit
	for i := 0; i < globalSearchFetch; i++ {
		hits = append(hits, GlobalSearchHit{Label: fmt.Sprint(i)})
	}
	g := foundGroup("log", "Logs", "", hits)
	if len(g.Hits) != globalSearchPerGroup || !g.HasMore {
		t.Errorf("%d hits, more %v", len(g.Hits), g.HasMore)
	}
	// Telemetry is the latest first; sorting it by label lost that.
	if g.Hits[0].Label != "0" || g.Hits[9].Label != "9" {
		t.Error("the order it came in is not kept")
	}
}

// A hit opens a page that reads other parameters than the search's own,
// on a range of its own. Both used to be wrong: the logs page reads logq
// and the metrics page metric, and neither reads q.
func TestSearchHrefIsWhatThePageReads(t *testing.T) {
	u, err := url.Parse(searchHref("/logs", "7d", "logq", "a&b=c #1", "log", "id-1"))
	if err != nil || u.Path != "/logs" {
		t.Fatal(u, err)
	}
	if q := u.Query(); q.Get("logq") != "a&b=c #1" || q.Get("log") != "id-1" || q.Get("range") != "7d" {
		t.Errorf("query %v", q)
	}
	if got := searchHref("/metrics", "", "metric", "queue.depth"); got != "/metrics?metric=queue.depth" {
		t.Errorf("no range: %s", got)
	}
}

func TestTextIsCutBetweenCharacters(t *testing.T) {
	if got := truncateSearch(strings.Repeat("å", 100)); !utf8.ValidString(got) || len(got) > 128 {
		t.Errorf("needle: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if got := logSnippet(strings.Repeat("ö", 200) + "\nsecond line"); !utf8.ValidString(got) || utf8.RuneCountInString(got) != 91 {
		t.Errorf("snippet: %d characters, valid %v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
}

func TestGlobalSearchRefusesAnUnknownPart(t *testing.T) {
	for query, want := range map[string]int{"q=a&part=everything": http.StatusBadRequest, "q=&part=names": http.StatusOK, "q=%20": http.StatusOK} {
		rec := httptest.NewRecorder()
		(&Handlers{}).globalSearch(rec, httptest.NewRequest(http.MethodGet, "/api/v1/global-search?"+query, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", query, rec.Code, want)
		}
	}
}
