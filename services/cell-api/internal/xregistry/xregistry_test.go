// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package xregistry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// stub is a registry small enough to read: two groups, one schema with two
// versions, a Protobuf one sent as a string, and one kept elsewhere.
type stub struct {
	*httptest.Server
	// plain makes it a set of static files: query parameters are refused
	// or, with ignore, not looked at.
	plain, ignore bool
	// messages are the message definitions of the group shop; without
	// them the registry has no message model.
	messages string
	requests []string
	sent     []string
}

const orders = `{"specversion":"1.0-rc4","registryid":"r","somethingnew":{"a":1}}`

func newStub(t *testing.T) *stub {
	t.Helper()
	s := &stub{}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *stub) version(schema, id string, inline bool) map[string]any {
	v := map[string]any{"schemaid": schema, "versionid": id, "epoch": 3, "modifiedat": "2026-01-02T03:04:05.123456789Z", "new-attribute": []int{1}}
	switch schema {
	case "Order":
		v["format"], v["isdefault"], v["description"] = "JSONSchema/Draft-07", id == "2", "An order"
		if id == "2" {
			v["name"], v["documentation"], v["labels"] = "Order placed", "https://docs.example/order", map[string]string{"team": "sales"}
		}
		if inline {
			v["schema"] = json.RawMessage(`{"type":"object","title":"v` + id + `"}`)
		}
	case "Proto":
		v["format"] = "Protobuf/3"
		if inline {
			v["schema"] = `syntax = "proto3";`
		}
	case "Elsewhere":
		v["format"], v["schemaurl"] = "XSD/1.1", "http://other.example/x.xsd"
	}
	return v
}

func (s *stub) schema(id string, versions, inline bool) map[string]any {
	ids := map[string][]string{"Order": {"1", "2"}}[id]
	if ids == nil {
		ids = []string{"1"}
	}
	x := s.version(id, ids[len(ids)-1], false)
	if versions {
		all := map[string]any{}
		for _, v := range ids {
			all[v] = s.version(id, v, inline)
		}
		x["versions"] = all
	}
	return x
}

func (s *stub) serve(w http.ResponseWriter, r *http.Request) {
	s.requests = append(s.requests, r.URL.RequestURI())
	s.sent = append(s.sent, r.Header.Get("Authorization")+r.Header.Get("X-Key"))
	inline := r.URL.Query().Get("inline")
	if inline != "" && s.plain {
		http.Error(w, "no", http.StatusBadRequest)
		return
	}
	if s.ignore {
		inline = ""
	}
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	p := strings.TrimPrefix(r.URL.Path, "/reg")
	switch {
	case p == "/":
		fmt.Fprint(w, orders)
	case p == "/schemagroups":
		// Two pages, linked by the name the server knows itself by.
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<http://inside.internal/reg/schemagroups?page=2>;rel=next;count=2, <http://inside.internal/>;rel="first"`)
			out(map[string]any{"shop": map[string]any{"name": "Shop", "schemascount": 2}})
			return
		}
		out(map[string]any{"old": map[string]any{"schemascount": 1}})
	case p == "/schemagroups/shop/schemas":
		out(map[string]any{"Order": s.schema("Order", inline != "", false), "Proto": s.schema("Proto", inline != "", false)})
	case p == "/schemagroups/old/schemas":
		out(map[string]any{"Elsewhere": s.schema("Elsewhere", inline != "", false)})
	case strings.HasSuffix(p, "/versions"):
		id := strings.Split(p, "/")[4]
		out(s.schema(id, true, inline == "schema")["versions"])
	case p == "/schemagroups/shop/schemas/Order/versions/1", p == "/schemagroups/shop/schemas/Order/versions/2":
		fmt.Fprintf(w, `{"type":"object","title":"v%s"}`, p[len(p)-1:])
	case p == "/schemagroups/shop/schemas/Proto/versions/1":
		fmt.Fprint(w, `syntax = "proto3";`)
	case p == "/messagegroups" && s.messages != "":
		if s.messages == "broken" {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"shop":{"messagescount":1}}`)
	case p == "/messagegroups/shop/messages":
		fmt.Fprint(w, s.messages)
	default:
		http.NotFound(w, r)
	}
}

func changed(Version) bool { return false }

func summary(vs []Version) string {
	var out []string
	for _, v := range vs {
		c := "-"
		if v.Content != nil {
			c = strings.Join(strings.Fields(*v.Content), "")
		}
		def := ""
		if v.Default {
			def = "*"
		}
		out = append(out, fmt.Sprintf("%s/%s@%s%s %s [%s]", v.Group, v.Schema, v.Version, def, c, v.Problem))
	}
	return strings.Join(out, "\n")
}

const want = `old/Elsewhere@1* - [its document is on other.example, which the connection does not allow]
shop/Order@1 {"type":"object","title":"v1"} []
shop/Order@2* {"type":"object","title":"v2"} []
shop/Proto@1* syntax="proto3"; []`

func TestReadFromAPI(t *testing.T) {
	for name, set := range map[string]func(*stub){
		"inline":         func(*stub) {},
		"inline refused": func(s *stub) { s.plain = true },
		"inline ignored": func(s *stub) { s.ignore = true },
	} {
		t.Run(name, func(t *testing.T) {
			s := newStub(t)
			set(s)
			got, err := NewClient(false).Read(context.Background(), Source{URL: s.URL + "/reg/", Secret: "tok"}, changed)
			if err != nil {
				t.Fatal(err)
			}
			if g := summary(got.Versions); g != want {
				t.Errorf("got\n%s\nwant\n%s", g, want)
			}
			if slices.Contains(s.sent, "") {
				t.Errorf("a request went without the credential: %q", s.sent)
			}
			order := got.Versions[2]
			if order.Name != "Order placed" || order.Documentation == "" || order.Labels["team"] != "sales" || order.Epoch != 3 || order.ModifiedAt.Nanosecond() != 123456000 {
				t.Errorf("attributes: %+v", order)
			}
			if u := s.URL + "/reg/schemagroups/shop/schemas/Order/versions/2$details"; order.URL != u {
				t.Errorf("url %q, want %q", order.URL, u)
			}
		})
	}
}

func TestOnlyWhatChangedIsReadAgain(t *testing.T) {
	s := newStub(t)
	got, err := NewClient(false).Read(context.Background(), Source{URL: s.URL + "/reg", Groups: []string{"shop", "gone"}}, func(v Version) bool { return v.Schema == "Order" })
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range s.requests {
		if strings.Contains(r, "/Order/") || strings.Contains(r, "/old/") {
			t.Errorf("%s was read, and need not have been", r)
		}
	}
	if len(got.Versions) != 3 || len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "gone") {
		t.Errorf("%d versions, problems %q", len(got.Versions), got.Problems)
	}
}

// A document elsewhere is read when its host is allowed, and never with the
// registry's credential.
func TestDocumentOnAnotherHost(t *testing.T) {
	var sent string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Get("X-Key") + r.Header.Get("Authorization")
		fmt.Fprint(w, "<xs:schema/>")
	}))
	defer other.Close()
	host := strings.TrimPrefix(other.URL, "http://")
	doc := `{"specversion":"1.0-rc4","schemagroups":{"g":{"schemas":{"X":{"meta":{"defaultversionid":"1"},"versions":{"1":{"format":"XSD/1.1","schemaurl":"` + other.URL + `/x.xsd"}}}}}}}`
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, doc) }))
	defer main.Close()
	src := Source{URL: main.URL + "/export.json", Document: true, Header: "X-Key", Secret: "s3cret"}
	got, err := NewClient(false).Read(context.Background(), src, changed)
	if err != nil || got.Versions[0].Content != nil || !strings.Contains(got.Versions[0].Problem, host) {
		t.Fatalf("not allowed: %v %s", err, summary(got.Versions))
	}
	src.AllowedHosts = []string{host}
	if got, err = NewClient(false).Read(context.Background(), src, changed); err != nil || got.Versions[0].Content == nil {
		t.Fatalf("allowed: %v %s", err, summary(got.Versions))
	}
	if sent != "" {
		t.Errorf("the other host was sent %q", sent)
	}
}

func TestDocument(t *testing.T) {
	doc := `{"specversion":"1.0-rc4","schemagroups":{
	  "a":{"schemas":{
	    "Order":{"meta":{"defaultversionid":"2"},"versions":{"1":{"schemabase64":"PHgvPg=="},"2":{"versionid":"2","schema":{"b":1,"a":2}}}},
	    "Single":{"versionid":"v1","format":"text","schema":"hello"},
	    "Broken":{"versions":{"1":{"schemabase64":"***"}}},
	    "Bare":{"versions":{"1":{"description":"x\u0000y"}}}}},
	  "b":{"schemas":{"Alias":{"meta":{"xref":"/schemagroups/a/schemas/Order"}},"Lost":{"meta":{"xref":"/schemagroups/z/schemas/Q"}}}}}}`
	got, err := NewClient(false).ReadDocument(context.Background(), []byte(doc), Source{})
	if err != nil {
		t.Fatal(err)
	}
	const want = `a/Bare@1* - [the document does not include it]
a/Broken@1* - [its document is not valid base64]
a/Order@1 <x/> []
a/Order@2* {"b":1,"a":2} []
a/Single@v1* hello []
b/Alias@1 <x/> []
b/Alias@2* {"b":1,"a":2} []`
	if g := summary(got.Versions); g != want {
		t.Errorf("got\n%s\nwant\n%s", g, want)
	}
	if got.Versions[0].Description != "xy" {
		t.Errorf("description %q", got.Versions[0].Description)
	}
	if len(got.Problems) != 1 || !strings.Contains(got.Problems[0], "Lost") {
		t.Errorf("problems %q", got.Problems)
	}
	for in, wantErr := range map[string]string{
		`{`:                                      "not valid JSON",
		`{"openapi":"3.0.0"}`:                    "not an xRegistry",
		`{"specversion":"2.0"}`:                  "version 2.0",
		`{"specversion":"1.0","schemagroups":4}`: "schemagroups",
	} {
		if _, err := DocumentGroups([]byte(in)); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%s: %v, want %q", in, err, wantErr)
		}
	}
}

// What a server says is not repeated: it may be anything.
func TestErrorsSayWhatToDo(t *testing.T) {
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"refused":  {func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "internal-detail", 401) }, "refused the credentials"},
		"missing":  {func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "internal-detail", 404) }, "404"},
		"web page": {func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>internal-detail") }, "not an xRegistry"},
		"redirect": {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1/", 302) }, "redirects to another host"},
	} {
		s := httptest.NewServer(c.handler)
		_, err := NewClient(false).Read(context.Background(), Source{URL: s.URL}, changed)
		s.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "internal-detail") {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestWhatMayBeReached(t *testing.T) {
	for addr, want := range map[string][2]bool{ // open, restricted
		"93.184.216.34":    {true, true},
		"10.1.2.3":         {true, false},
		"127.0.0.1":        {true, false},
		"::ffff:127.0.0.1": {true, false},
		"100.64.1.1":       {true, false},
		"fd00::1":          {true, false},
		"169.254.169.254":  {false, false},
		"fe80::1":          {false, false},
		"0.0.0.0":          {false, false},
	} {
		ip := netip.MustParseAddr(addr)
		if got := [2]bool{mayReach(ip, false), mayReach(ip, true)}; got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
	s := newStub(t)
	if _, err := NewClient(true).Groups(context.Background(), Source{URL: s.URL + "/reg"}); err == nil || !strings.Contains(err.Error(), "may not be read") {
		t.Errorf("a restricted client reached this machine: %v", err)
	}
}

func TestCatalogueFormat(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"JSONSchema/Draft-07", ""}: "json", {"JsonStructure/draft-04", ""}: "json", {"Avro/1.11", "{}"}: "avro",
		{"protobuf/3", ""}: "protobuf", {"XSD/1.1", ""}: "xml", {"", `{"a":1}`}: "json", {"", "<a/>"}: "xml", {"Custom/1", "hello"}: "text",
	} {
		if got := CatalogueFormat(in[0], in[1]); got != want {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
}

// A document written by hand may not say which version is the default. It is
// the newest one then, and a schema is never without.
func TestDefaultVersion(t *testing.T) {
	for what, c := range map[string]struct{ schema, want string }{
		"named":            {`{"meta":{"defaultversionid":"1"},"versions":{"1":{},"2":{}}}`, "1"},
		"on the version":   {`{"versions":{"1":{"isdefault":true},"2":{}}}`, "1"},
		"the only one":     {`{"versions":{"1":{}}}`, "1"},
		"created last":     {`{"versions":{"a":{"createdat":"2026-03-01T00:00:00Z"},"b":{"createdat":"2026-01-01T00:00:00+01:00"},"c":{}}}`, "a"},
		"no dates":         {`{"versions":{"v1":{},"V2":{}}}`, "V2"},
		"one not included": {`{"meta":{"defaultversionid":"3"},"versions":{"1":{}}}`, ""},
	} {
		var e entity
		if err := json.Unmarshal([]byte(c.schema), &e); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, v := range e.versions("g", "s") {
			if v.Default {
				got += v.Version
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", what, got, c.want)
		}
	}
}
