// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package xregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	requestTimeout = 30 * time.Second
	maxResponse    = 64 << 20
	maxRequests    = 5000
)

// Source is a registry and how to read it.
type Source struct {
	// URL is the registry's root, where GET /model answers, or with
	// Document the address of a file that holds the whole registry.
	URL      string
	Document bool
	// Header and Secret are sent to the registry, and to nothing else.
	Header string
	Secret string
	// Groups to read; empty is all of them.
	Groups []string
	// AllowedHosts are the other hosts a schema's document may be read from.
	AllowedHosts []string
}

// Group is one schema group, for choosing which to read.
type Group struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Schemas int    `json:"schemas"`
}

// Read is what one pass over a registry found.
type Read struct {
	Versions []Version
	// Messages are the message definitions that name one of the registry's
	// schemas. Nil when they could not be read, and nothing is known.
	Messages []Message
	// Problems are what kept something from being read while the rest was.
	Problems []string
}

// define fills in the message definitions.
func (r *Read) define(d definitions, problems []string) {
	messages, more := d.messages()
	if messages == nil {
		messages = []Message{}
	}
	r.Messages = messages
	r.Problems = append(append(r.Problems, problems...), more...)
}

// Client reads registries.
type Client struct {
	http *http.Client
}

// NewClient returns a client. restricted keeps it off the private network:
// for an instance run on behalf of somebody else, where whoever sets up a
// connection should not reach what surrounds the cell.
func NewClient(restricted bool) *Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		// Checked here, after the name was resolved, so that a name which
		// points somewhere else by now is caught too.
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !mayReach(ap.Addr(), restricted) {
			return errBlocked
		}
		return nil
	}}
	t := &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}
	if !restricted {
		t.Proxy = http.ProxyFromEnvironment
	}
	return &Client{http: &http.Client{
		Timeout:   requestTimeout,
		Transport: t,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// A redirect to another origin would take a named header with
			// the credential along.
			if len(via) >= 5 || origin(req.URL) != origin(via[0].URL) {
				return errRedirect
			}
			return nil
		},
	}}
}

var (
	errBlocked  = errors.New("this address may not be read from here")
	errRedirect = errors.New("it redirects to another host: use that address instead")
)

// mayReach leaves out link-local addresses everywhere: nothing there is a
// registry, and cloud instances hand out their credentials there.
func mayReach(ip netip.Addr, restricted bool) bool {
	ip = ip.Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if !restricted {
		return true
	}
	return !ip.IsLoopback() && !ip.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return strings.ToLower(u.Scheme + "://" + u.Hostname() + ":" + port)
}

// SameOrigin says whether two addresses are the same server, which is what
// decides whether a stored credential may be sent to the second.
func SameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	return errA == nil && errB == nil && origin(ua) == origin(ub)
}

// reader is one pass.
type reader struct {
	c        *Client
	src      Source
	base     *url.URL
	requests int
	// noInline is set once the server has refused ?inline: a set of static
	// files knows no query parameters.
	noInline bool
}

func (c *Client) open(src Source) (*reader, error) {
	u, err := url.Parse(strings.TrimSpace(src.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("the address must be a full http or https URL")
	}
	return &reader{c: c, src: src, base: u}, nil
}

// statusError is an answer that was not 200.
type statusError struct{ code int }

func (e statusError) Error() string {
	switch e.code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("the registry refused the credentials (%d)", e.code)
	case http.StatusNotFound:
		return "nothing was found at the address (404)"
	}
	return fmt.Sprintf("the registry answered %d %s", e.code, http.StatusText(e.code))
}

// get reads one address. The credential goes with it only to the registry.
// What the server said is never part of an error: it may be a page from
// something that is no registry at all.
func (r *reader) get(ctx context.Context, u *url.URL) ([]byte, http.Header, error) {
	if r.requests++; r.requests > maxRequests {
		return nil, nil, fmt.Errorf("the registry needs more than %d requests: choose the groups to read", maxRequests)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json, */*;q=0.5")
	req.Header.Set("User-Agent", "sluicio")
	if r.src.Secret != "" && origin(u) == origin(r.base) {
		if r.src.Header == "" {
			req.Header.Set("Authorization", "Bearer "+r.src.Secret)
		} else {
			req.Header.Set(r.src.Header, r.src.Secret)
		}
	}
	resp, err := r.c.http.Do(req)
	if err != nil {
		return nil, nil, reachError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, nil, statusError{resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, nil, reachError(err)
	}
	if len(raw) > maxResponse {
		return nil, nil, errors.New("the registry's answer is larger than 64 MB: choose the groups to read")
	}
	return raw, resp.Header, nil
}

// reachError says what went wrong without the address, which may carry a
// key, and without the layers Go wraps around it.
func reachError(err error) error {
	for _, known := range []error{errBlocked, errRedirect, context.Canceled} {
		if errors.Is(err, known) {
			return known
		}
	}
	var dns *net.DNSError
	var timeout net.Error
	switch {
	case errors.As(err, &dns):
		return errors.New("the host name was not found")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the registry did not answer in time")
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("the connection was refused")
	}
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return fmt.Errorf("the registry could not be read: %s", short(err.Error()))
}

// at is an address under the registry's root. The root may itself have a
// query, which some servers select a registry with.
func (r *reader) at(inline string, path ...string) *url.URL {
	u := *r.base
	esc := strings.TrimRight(u.EscapedPath(), "/")
	for _, p := range path {
		esc += "/" + url.PathEscape(p)
	}
	if len(path) == 0 {
		esc += "/"
	}
	u.Path, _ = url.PathUnescape(esc)
	u.RawPath = esc
	if inline != "" && !r.noInline {
		q := u.Query()
		q.Set("inline", inline)
		u.RawQuery = q.Encode()
	}
	return &u
}

// collection reads a collection through all its pages. A server that does
// not know ?inline is asked again without, once and for all.
func collection[T any](ctx context.Context, r *reader, inline string, path ...string) (map[string]T, error) {
	out := map[string]T{}
	next := r.at(inline, path...)
	seen := map[string]bool{}
	for next != nil {
		if seen[next.String()] {
			return nil, errors.New("the registry's pages lead back to each other")
		}
		seen[next.String()] = true
		raw, header, err := r.get(ctx, next)
		var status statusError
		if inline != "" && !r.noInline && errors.As(err, &status) && status.code >= 400 && status.code != 401 && status.code != 403 && status.code != 404 {
			r.noInline = true
			return collection[T](ctx, r, "", path...)
		}
		if err != nil {
			return nil, err
		}
		page := map[string]T{}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, errors.New("the registry's answer is not what the specification says")
		}
		for k, v := range page {
			out[k] = v
		}
		next = r.follow(next, header)
	}
	return out, nil
}

// follow is the next page, or nil. A registry behind a proxy often gives
// links with the name it knows itself by, so only the path and the query of
// the link are used: the host stays the one that was connected.
func (r *reader) follow(from *url.URL, header http.Header) *url.URL {
	for _, line := range header.Values("Link") {
		for _, link := range splitLinks(line) {
			target, params, ok := strings.Cut(link, ">")
			if !ok || !isNext(params) {
				continue
			}
			u, err := from.Parse(strings.TrimPrefix(strings.TrimSpace(target), "<"))
			if err != nil {
				continue
			}
			u.Scheme, u.Host, u.User, u.Fragment = r.base.Scheme, r.base.Host, r.base.User, ""
			return u
		}
	}
	return nil
}

// splitLinks separates the links of one header line. The specification's
// example has the address without quotes around a comma, so the split is on
// what starts a link rather than on every comma.
func splitLinks(line string) []string {
	var out []string
	for i, part := range strings.Split(line, "<") {
		if i > 0 {
			out = append(out, "<"+part)
		}
	}
	return out
}

func isNext(params string) bool {
	for _, p := range strings.FieldsFunc(params, func(c rune) bool { return c == ';' || c == ',' }) {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		if strings.EqualFold(strings.TrimSpace(k), "rel") && slices.Contains(strings.Fields(strings.Trim(strings.TrimSpace(v), `"`)), "next") {
			return true
		}
	}
	return false
}

// root checks that a registry answers at the address.
func (r *reader) root(ctx context.Context) error {
	raw, _, err := r.get(ctx, r.at(""))
	if err != nil {
		return err
	}
	var reg struct {
		SpecVersion string `json:"specversion"`
	}
	if json.Unmarshal(raw, &reg) != nil {
		return errors.New("this is not an xRegistry: the answer is not JSON")
	}
	return checkSpecVersion(reg.SpecVersion)
}

// groups lists the schema groups. A registry without the schema model has
// none, and says so with 404.
func (r *reader) groups(ctx context.Context) (map[string]group, error) {
	out, err := collection[group](ctx, r, "", "schemagroups")
	if errors.As(err, new(statusError)) && err.(statusError).code == http.StatusNotFound {
		return nil, errors.New("the registry has no schema groups")
	}
	return out, err
}

// Groups lists what there is to choose from.
func (c *Client) Groups(ctx context.Context, src Source) ([]Group, error) {
	r, err := c.open(src)
	if err != nil {
		return nil, err
	}
	var found map[string]group
	if src.Document {
		raw, _, err := r.get(ctx, r.base)
		if err != nil {
			return nil, err
		}
		return DocumentGroups(raw)
	}
	if err := r.root(ctx); err != nil {
		return nil, err
	}
	if found, err = r.groups(ctx); err != nil {
		return nil, err
	}
	return listGroups(found), nil
}

// DocumentGroups lists the groups in a document.
func DocumentGroups(raw []byte) ([]Group, error) {
	reg, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	return listGroups(reg.SchemaGroups), nil
}

func listGroups(found map[string]group) []Group {
	out := make([]Group, 0, len(found))
	for _, id := range sortedKeys(found) {
		g := found[id]
		out = append(out, Group{ID: id, Name: g.Name, Schemas: max(g.SchemasCount, len(g.Schemas))})
	}
	return out
}

// Unchanged says whether the catalogue already has this version as it is in
// the registry now, so that its document need not be read again.
type Unchanged func(Version) bool

// Read reads the chosen groups. An error means nothing is known about what
// the registry holds now, and the catalogue must be left as it is.
func (c *Client) Read(ctx context.Context, src Source, unchanged Unchanged) (Read, error) {
	r, err := c.open(src)
	if err != nil {
		return Read{}, err
	}
	if src.Document {
		raw, _, err := r.get(ctx, r.base)
		if err != nil {
			return Read{}, err
		}
		return r.document(ctx, raw)
	}
	if err := r.root(ctx); err != nil {
		return Read{}, err
	}
	found, err := r.groups(ctx)
	if err != nil {
		return Read{}, err
	}
	out := Read{Problems: missingGroups(found, src.Groups)}
	for _, gid := range sortedKeys(found) {
		if len(src.Groups) > 0 && !slices.Contains(src.Groups, gid) {
			continue
		}
		versions, err := r.group(ctx, gid, unchanged)
		if err != nil {
			return Read{}, fmt.Errorf("the group %s: %w", short(gid), err)
		}
		if out.Versions = append(out.Versions, versions...); len(out.Versions) > MaxVersions {
			return Read{}, errTooMany
		}
	}
	// The schemas are what the catalogue is for: a server that fails on
	// the rest has still given those.
	defs, problems, err := r.definitions(ctx)
	if ctx.Err() != nil {
		return Read{}, ctx.Err()
	}
	if err != nil {
		out.Problems = append(out.Problems, fmt.Sprintf("the message definitions could not be read: %v", err))
		return out, nil
	}
	out.define(defs, problems)
	return out, nil
}

// ReadDocument reads a document that was uploaded. Schemas it refers to
// elsewhere are read from the allowed hosts.
func (c *Client) ReadDocument(ctx context.Context, raw []byte, src Source) (Read, error) {
	r := &reader{c: c, src: src, base: &url.URL{}}
	return r.document(ctx, raw)
}

func (r *reader) document(ctx context.Context, raw []byte) (Read, error) {
	reg, err := decodeDocument(raw)
	if err != nil {
		return Read{}, err
	}
	out := Read{}
	if out.Versions, out.Problems, err = documentVersions(reg, r.src.Groups); err != nil {
		return Read{}, err
	}
	for i := range out.Versions {
		v := &out.Versions[i]
		switch {
		case v.documentURL != "":
			r.external(ctx, v)
		case v.Content == nil && v.Problem == "":
			v.Problem = "the document does not include it"
		}
	}
	out.define(documentDefinitions(raw))
	return out, ctx.Err()
}

// group reads one group's schemas: first what there is and when it last
// changed, then the documents of what changed. With nothing in the
// catalogue yet, both at once.
func (r *reader) group(ctx context.Context, gid string, unchanged Unchanged) ([]Version, error) {
	schemas, err := collection[entity](ctx, r, "versions", "schemagroups", gid, "schemas")
	if err != nil {
		return nil, err
	}
	var out []Version
	for _, sid := range sortedKeys(schemas) {
		e := schemas[sid]
		if len(e.Versions) == 0 {
			if e.Versions, err = collection[entity](ctx, r, "", "schemagroups", gid, "schemas", sid, "versions"); err != nil {
				return nil, fmt.Errorf("the schema %s: %w", short(sid), err)
			}
		}
		versions := e.versions(gid, sid)
		if err := r.documents(ctx, gid, sid, versions, unchanged); err != nil {
			return nil, fmt.Errorf("the schema %s: %w", short(sid), err)
		}
		if out = append(out, versions...); len(out) > MaxVersions {
			return nil, errTooMany
		}
	}
	return out, nil
}

// documents fills in the documents of the versions that changed: all of a
// schema's in one request when the server can, else one by one.
func (r *reader) documents(ctx context.Context, gid, sid string, versions []Version, unchanged Unchanged) error {
	var wanted []*Version
	for i := range versions {
		v := &versions[i]
		v.URL = r.at("", "schemagroups", gid, "schemas", sid, "versions", v.Version).String() + "$details"
		if v.Content == nil && v.Problem == "" && !unchanged(*v) {
			if v.documentURL != "" {
				r.external(ctx, v)
				continue
			}
			wanted = append(wanted, v)
		}
	}
	if len(wanted) == 0 {
		return ctx.Err()
	}
	if !r.noInline {
		full, err := collection[entity](ctx, r, "schema", "schemagroups", gid, "schemas", sid, "versions")
		if err != nil {
			return err
		}
		for _, v := range wanted {
			if e := full[v.Version]; e.hasDocument() {
				v.setDocument(e)
			}
		}
	}
	for _, v := range wanted {
		if v.Content != nil || v.Problem != "" {
			continue
		}
		raw, _, err := r.get(ctx, r.at("", "schemagroups", gid, "schemas", sid, "versions", v.Version))
		var status statusError
		switch {
		case errors.As(err, &status) && status.code == http.StatusNotFound:
			v.Problem = "its document was not found"
		case err != nil:
			return err
		default:
			v.setContent(raw)
		}
	}
	return ctx.Err()
}

// external reads a document the registry keeps somewhere else. Only from
// the registry's own server and from the hosts the connection allows: the
// address is the registry's word, and must not make the cell read others.
func (r *reader) external(ctx context.Context, v *Version) {
	u, err := r.base.Parse(v.documentURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		v.Problem = "its document is at an address that is not a web address"
		return
	}
	if origin(u) != origin(r.base) && !slices.ContainsFunc(r.src.AllowedHosts, func(h string) bool { return hostMatches(h, u) }) {
		v.Problem = fmt.Sprintf("its document is on %s, which the connection does not allow", short(u.Host))
		return
	}
	raw, _, err := r.get(ctx, u)
	if err != nil {
		v.Problem = fmt.Sprintf("its document on %s could not be read: %v", short(u.Host), err)
		return
	}
	v.setContent(raw)
}

// hostMatches compares with a port only when the allowed host names one.
func hostMatches(allowed string, u *url.URL) bool {
	return strings.EqualFold(allowed, u.Host) || strings.EqualFold(allowed, u.Hostname())
}
