// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

// How a registry is read: its API, a document at an address, or a document
// somebody uploaded.
const (
	RegistryAPI      = "api"
	RegistryDocument = "document"
	RegistryUpload   = "upload"
)

// What a registry asks for.
const (
	RegistryAuthNone   = "none"
	RegistryAuthBearer = "bearer"
	RegistryAuthHeader = "header"
)

const (
	registryInterval    = 60
	registryMinInterval = 5
	registryMaxInterval = 7 * 24 * 60
	// MaxRegistryDocument bounds an uploaded document.
	MaxRegistryDocument = 32 << 20
	// maxReported bounds the lists in a sync's result; the counts beside
	// them are whole.
	maxReported = 50
)

var (
	ErrReadOnly           = errors.New("schemas: a registry keeps this schema")
	ErrRegistryNotFound   = errors.New("schemas: registry not found")
	ErrRegistryNameExists = errors.New("schemas: registry name already in use")
	// ErrRegistryChanged stops a sync whose connection was changed or
	// deleted while the registry was being read.
	ErrRegistryChanged = errors.New("schemas: the registry connection changed")
)

// Registry is a connection to a schema registry (#44), without its
// credential: SecretSet says whether it has one.
type Registry struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	Source          string    `json:"source"`
	URL             string    `json:"url"`
	Auth            string    `json:"auth"`
	AuthHeader      string    `json:"auth_header,omitempty"`
	SecretSet       bool      `json:"secret_set"`
	Groups          []string  `json:"groups"`
	AllowedHosts    []string  `json:"allowed_hosts"`
	IntervalMinutes int       `json:"interval_minutes"`
	// DocumentSet says whether an uploaded document is kept.
	DocumentSet bool `json:"document_set"`
	// Schemas and Removed count what the catalogue has from it: versions it
	// holds now, and versions it no longer has.
	Schemas       int         `json:"schemas"`
	Removed       int         `json:"removed"`
	LastAttemptAt *time.Time  `json:"last_attempt_at,omitempty"`
	LastSuccessAt *time.Time  `json:"last_success_at,omitempty"`
	LastError     string      `json:"last_error,omitempty"`
	LastResult    *SyncResult `json:"last_result,omitempty"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
	// Syncing is set by the API from the running job.
	Syncing bool `json:"syncing"`

	secret string
}

// SyncResult is what one sync did to the catalogue.
type SyncResult struct {
	Schemas int `json:"schemas"`
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Removed int `json:"removed"`
	// Messages are the message definitions that name one of its schemas,
	// which suggestions are made from.
	Messages int `json:"messages"`
	// Collisions are versions left out because the catalogue already has
	// another schema with that name and version.
	Collisions     []Collision `json:"collisions"`
	CollisionCount int         `json:"collision_count"`
	// Problems are versions, or groups, that could not be read in full.
	Problems     []string `json:"problems"`
	ProblemCount int      `json:"problem_count"`
}

// CatalogueChanged says whether the sync changed anything.
func (r SyncResult) CatalogueChanged() bool { return r.Added+r.Changed+r.Removed > 0 }

func (r *SyncResult) problem(p string) {
	if r.ProblemCount++; len(r.Problems) < maxReported {
		r.Problems = append(r.Problems, p)
	}
}

func (r *SyncResult) collision(c Collision) {
	if r.CollisionCount++; len(r.Collisions) < maxReported {
		r.Collisions = append(r.Collisions, c)
	}
}

// Collision is a version the sync left out, and who has its name.
type Collision struct {
	Group   string `json:"group"`
	Schema  string `json:"schema"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// With is the registry that has it, or empty for one added by hand.
	With string `json:"with,omitempty"`
}

// RegistryRef is where a schema in the catalogue came from.
type RegistryRef struct {
	// ID and Name are empty when the connection has been deleted.
	ID     *uuid.UUID `json:"id,omitempty"`
	Name   string     `json:"name,omitempty"`
	Group  string     `json:"group"`
	Schema string     `json:"schema"`
	// Format is the registry's own string, such as "Avro/1.11".
	Format string `json:"format,omitempty"`
	// URL is where the version is in the registry.
	URL string `json:"url,omitempty"`
	// Default marks the version the registry gives when none is named.
	Default    bool       `json:"default"`
	ModifiedAt *time.Time `json:"modified_at,omitempty"`
}

// RegistryInput is what creates or changes a connection. Secret and
// Document are left as they are when nil.
type RegistryInput struct {
	Name            string   `json:"name"`
	Source          string   `json:"source"`
	URL             string   `json:"url"`
	Auth            string   `json:"auth"`
	AuthHeader      string   `json:"auth_header"`
	Secret          *string  `json:"secret"`
	Groups          []string `json:"groups"`
	AllowedHosts    []string `json:"allowed_hosts"`
	IntervalMinutes int      `json:"interval_minutes"`
	Document        *string  `json:"document"`
}

// Normalize validates the input against the connection it changes, or nil
// for a new one, and returns it as it is stored.
func (in RegistryInput) Normalize(prev *Registry) (RegistryInput, error) {
	bad := func(format string, args ...any) (RegistryInput, error) {
		return in, fmt.Errorf("%w: "+format, append([]any{ErrValidation}, args...)...)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.URL = strings.TrimSpace(in.URL)
	in.AuthHeader = strings.TrimSpace(in.AuthHeader)
	if in.Name == "" || len(in.Name) > 100 {
		return bad("name is required, up to 100 characters")
	}
	if in.Source == "" {
		in.Source = RegistryAPI
	}
	if in.Auth == "" {
		in.Auth = RegistryAuthNone
	}
	if in.IntervalMinutes == 0 {
		in.IntervalMinutes = registryInterval
	}
	if in.IntervalMinutes < registryMinInterval || in.IntervalMinutes > registryMaxInterval {
		return bad("interval_minutes must be between %d and %d", registryMinInterval, registryMaxInterval)
	}
	if in.Document != nil && len(*in.Document) > MaxRegistryDocument {
		return bad("the document is larger than 32 MB")
	}
	switch in.Source {
	case RegistryUpload:
		in.URL, in.Auth = "", RegistryAuthNone
		if in.Document == nil && (prev == nil || !prev.DocumentSet) {
			return bad("document is required")
		}
	case RegistryAPI, RegistryDocument:
		in.Document = nil
		u, err := url.Parse(in.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return bad("url must be a full http or https address")
		}
		// The address is shown to people and exported; a password in it
		// would be too.
		if u.User != nil {
			return bad("url must not hold a user name or password: use auth")
		}
		u.Fragment = ""
		in.URL = u.String()
	default:
		return bad("source must be api, document or upload")
	}
	switch in.Auth {
	case RegistryAuthNone:
		in.AuthHeader, in.Secret = "", new(string)
	case RegistryAuthBearer, RegistryAuthHeader:
		if in.Auth == RegistryAuthBearer {
			in.AuthHeader = ""
		} else if !validHeader(in.AuthHeader) {
			return bad("auth_header must be the name of a header, such as X-API-Key")
		}
		if in.Secret != nil {
			s := strings.TrimSpace(*in.Secret)
			if s == "" || strings.ContainsAny(s, "\r\n\x00") {
				return bad("secret is required")
			}
			in.Secret = &s
		} else if prev == nil || !prev.SecretSet {
			return bad("secret is required")
		} else if !xregistry.SameOrigin(prev.URL, in.URL) {
			// Or a changed address would be sent the old server's key.
			return bad("secret is required again when the address is on another server")
		}
	default:
		return bad("auth must be none, bearer or header")
	}
	in.Groups = trimmedSet(in.Groups)
	in.AllowedHosts = trimmedSet(in.AllowedHosts)
	for i, h := range in.AllowedHosts {
		h = strings.ToLower(h)
		u, err := url.Parse("https://" + h)
		if err != nil || u.Host != h || u.Hostname() == "" || strings.Contains(h, "*") {
			return bad("allowed_hosts: %q is not a host name", h)
		}
		in.AllowedHosts[i] = h
	}
	return in, nil
}

// validHeader leaves out the headers that frame a request.
func validHeader(name string) bool {
	if name == "" || len(name) > 100 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return !slices.Contains([]string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer"}, http.CanonicalHeaderKey(name))
}

func trimmedSet(in []string) []string {
	out := []string{}
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// source is how the reader reaches the registry.
func (r Registry) source() xregistry.Source {
	return xregistry.Source{
		URL: r.URL, Document: r.Source == RegistryDocument,
		Header: r.AuthHeader, Secret: r.secret,
		Groups: r.Groups, AllowedHosts: r.AllowedHosts,
	}
}

// WithInput is the connection as the input would make it, for trying it
// before it is saved. The input must be normalized.
func (r Registry) WithInput(in RegistryInput) xregistry.Source {
	r.Source, r.URL, r.AuthHeader, r.Groups, r.AllowedHosts = in.Source, in.URL, in.AuthHeader, nil, in.AllowedHosts
	if in.Secret != nil {
		r.secret = *in.Secret
	}
	return r.source()
}
