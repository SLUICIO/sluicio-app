// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// Package xregistry reads the schemas of an xRegistry (https://xregistry.io,
// 1.0-rc4): from its API, or from a document that holds the whole registry.
// It only reads. Attributes it does not know are ignored, since the
// specification is still a release candidate and lets servers add their own.
package xregistry

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxContent bounds one schema's document. The catalogue keeps it as text
// and shows it in a drawer; past this it is data, not a schema.
const MaxContent = 1 << 20

// MaxVersions bounds one registry. Past it the read stops with an error
// rather than filling the catalogue with part of it.
const MaxVersions = 5000

// Version is one version of one schema, as the registry describes it.
type Version struct {
	Group   string
	Schema  string
	Version string
	// Name is the registry's display name for this version, when it has one.
	Name          string
	Description   string
	Documentation string
	// Format is the registry's own string, such as "JsonSchema/draft-07".
	Format      string
	ContentType string
	Labels      map[string]string
	Default     bool
	Epoch       int64
	ModifiedAt  time.Time
	// URL is where the version is in the registry; empty for a document.
	URL string
	// Content is the schema itself. Nil means it was not read: it has not
	// changed, or Problem says why.
	Content *string
	Problem string

	documentURL string
}

// Key is what a version is recognised by from one read to the next.
func (v Version) Key() [3]string { return [3]string{v.Group, v.Schema, v.Version} }

// entity is a schema or one version of it; the specification gives them the
// same attributes.
type entity struct {
	SchemaID      string            `json:"schemaid"`
	VersionID     string            `json:"versionid"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Documentation string            `json:"documentation"`
	Labels        map[string]string `json:"labels"`
	Epoch         int64             `json:"epoch"`
	CreatedAt     string            `json:"createdat"`
	ModifiedAt    string            `json:"modifiedat"`
	IsDefault     bool              `json:"isdefault"`
	Format        string            `json:"format"`
	ContentType   string            `json:"contenttype"`
	Schema        json.RawMessage   `json:"schema"`
	SchemaBase64  *string           `json:"schemabase64"`
	SchemaURL     string            `json:"schemaurl"`
	Meta          *struct {
		DefaultVersionID string `json:"defaultversionid"`
		XRef             string `json:"xref"`
	} `json:"meta"`
	Versions map[string]entity `json:"versions"`
}

type group struct {
	Name         string            `json:"name"`
	SchemasCount int               `json:"schemascount"`
	Schemas      map[string]entity `json:"schemas"`
}

type registry struct {
	SpecVersion  string           `json:"specversion"`
	SchemaGroups map[string]group `json:"schemagroups"`
}

// checkSpecVersion accepts every 1.x, release candidates included.
func checkSpecVersion(v string) error {
	switch {
	case v == "":
		return errors.New("this is not an xRegistry: it has no specversion")
	case v != "1" && !strings.HasPrefix(v, "1."):
		return fmt.Errorf("the registry follows version %s of the specification, and Sluicio reads version 1", short(v))
	}
	return nil
}

// short keeps what a server said out of an error message when it is long.
func short(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

// hasDocument says whether the entity carries its schema or says where it is.
func (e entity) hasDocument() bool {
	return len(e.Schema) > 0 || e.SchemaBase64 != nil || e.SchemaURL != ""
}

func (e entity) version(groupID, schemaID string) Version {
	v := Version{
		Group: clean(groupID), Schema: clean(schemaID), Version: clean(e.VersionID),
		Name: strings.TrimSpace(clean(e.Name)), Description: clean(e.Description), Documentation: clean(e.Documentation),
		Format: clean(e.Format), ContentType: e.ContentType,
		Default: e.IsDefault, Epoch: e.Epoch, documentURL: e.SchemaURL,
	}
	if len(e.Labels) > 0 {
		v.Labels = make(map[string]string, len(e.Labels))
		for k, l := range e.Labels {
			v.Labels[clean(k)] = clean(l)
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, e.ModifiedAt); err == nil {
		// Postgres keeps microseconds; what is compared later must match.
		v.ModifiedAt = t.UTC().Truncate(time.Microsecond)
	}
	v.setDocument(e)
	return v
}

// clean drops the NUL a JSON string may hold and Postgres text may not.
func clean(s string) string { return strings.ReplaceAll(s, "\x00", "") }

// setDocument takes the schema the entity carries inline.
func (v *Version) setDocument(e entity) {
	switch {
	case len(e.Schema) > 0:
		v.setContent(inlineText(e.Schema))
	case e.SchemaBase64 != nil:
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*e.SchemaBase64))
		if err != nil {
			v.Problem = "its document is not valid base64"
			return
		}
		v.setContent(raw)
	}
}

func (v *Version) setContent(raw []byte) {
	switch {
	case len(raw) > MaxContent:
		v.Problem = "its document is larger than 1 MB"
	case !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0:
		v.Problem = "its document is not text"
	default:
		s := string(raw)
		v.Content, v.Problem = &s, ""
	}
}

// inlineText is the document as text. A JSON one is laid out for reading
// with its members in the registry's order; one sent as a JSON string, as
// Protobuf may be, is the string.
func inlineText(raw json.RawMessage) []byte {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []byte(s)
	}
	var out bytes.Buffer
	if json.Indent(&out, raw, "", "  ") != nil {
		return raw
	}
	return out.Bytes()
}

// versions lists a schema's versions. One without a versions collection,
// which a document written by hand may have, is its own only version.
func (e entity) versions(groupID, schemaID string) []Version {
	if len(e.Versions) == 0 {
		if e.VersionID == "" {
			return nil
		}
		v := e.version(groupID, schemaID)
		v.Default = true
		return []Version{v}
	}
	def := e.VersionID
	if e.Meta != nil && e.Meta.DefaultVersionID != "" {
		def = e.Meta.DefaultVersionID
	}
	out := make([]Version, 0, len(e.Versions))
	for _, id := range sortedKeys(e.Versions) {
		x := e.Versions[id]
		if x.VersionID == "" {
			x.VersionID = id
		}
		v := x.version(groupID, schemaID)
		v.Default = v.Default || id == def
		out = append(out, v)
	}
	if def == "" && !slices.ContainsFunc(out, func(v Version) bool { return v.Default }) {
		out[e.newest()].Default = true
	}
	return out
}

// newest is the position, in the order of the keys, of the version that is
// the default when nothing says which is, as a document written by hand may
// not: the one created last, and then the one whose id sorts last.
func (e entity) newest() int {
	keys := sortedKeys(e.Versions)
	best, at := 0, time.Time{}
	for i, id := range keys {
		created, _ := time.Parse(time.RFC3339Nano, e.Versions[id].CreatedAt)
		if c := created.Compare(at); c > 0 || (c == 0 && strings.ToLower(id) >= strings.ToLower(keys[best])) {
			best, at = i, created
		}
	}
	return best
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// decodeDocument reads a whole registry, as GET /export returns it.
func decodeDocument(raw []byte) (registry, error) {
	var r registry
	if err := json.Unmarshal(raw, &r); err != nil {
		var typ *json.UnmarshalTypeError
		if errors.As(err, &typ) {
			return r, fmt.Errorf("the document's %s is not what the specification says", short(typ.Field))
		}
		return r, errors.New("the document is not valid JSON")
	}
	return r, checkSpecVersion(r.SpecVersion)
}

// documentVersions lists the versions in the chosen groups. A schema that
// only refers to another (meta.xref) has that one's versions.
func documentVersions(r registry, groups []string) (out []Version, problems []string, err error) {
	problems = missingGroups(r.SchemaGroups, groups)
	for _, gid := range sortedKeys(r.SchemaGroups) {
		if len(groups) > 0 && !slices.Contains(groups, gid) {
			continue
		}
		g := r.SchemaGroups[gid]
		for _, sid := range sortedKeys(g.Schemas) {
			e := g.Schemas[sid]
			if e.Meta != nil && e.Meta.XRef != "" && len(e.Versions) == 0 {
				target, ok := r.resolve(e.Meta.XRef)
				if !ok {
					problems = append(problems, fmt.Sprintf("%s/%s refers to a schema that is not in the document", gid, sid))
					continue
				}
				e = target
			}
			out = append(out, e.versions(gid, sid)...)
			if len(out) > MaxVersions {
				return nil, nil, errTooMany
			}
		}
	}
	return out, problems, nil
}

var errTooMany = fmt.Errorf("the registry has more than %d schema versions: choose the groups to read", MaxVersions)

func (r registry) resolve(xid string) (entity, bool) {
	p := strings.Split(strings.Trim(xid, "/"), "/")
	if len(p) != 4 || p[0] != "schemagroups" || p[2] != "schemas" {
		return entity{}, false
	}
	e, ok := r.SchemaGroups[p[1]].Schemas[p[3]]
	return e, ok
}

func missingGroups(have map[string]group, want []string) []string {
	var out []string
	for _, g := range want {
		if _, ok := have[g]; !ok {
			out = append(out, fmt.Sprintf("the group %s is not in the registry", g))
		}
	}
	return out
}

// CatalogueFormat is the catalogue's name for a registry's format string.
// The specification leaves upper and lower case open, and servers use both.
func CatalogueFormat(format, content string) string {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(format)), "/")
	switch name {
	case "jsonschema", "jsonstructure":
		return "json"
	case "avro", "protobuf", "openapi":
		return name
	case "xsd":
		return "xml"
	}
	switch s := strings.TrimSpace(content); {
	case s != "" && json.Valid([]byte(s)):
		return "json"
	case strings.HasPrefix(s, "<"):
		return "xml"
	}
	return "text"
}
