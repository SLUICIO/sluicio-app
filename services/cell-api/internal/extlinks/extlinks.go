// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Package extlinks keeps the external links of integrations, services and
// systems: the runbook, the vendor console, the repository. Sluicio only
// shows the address; it never fetches what is behind it.
//
// A subject's links are always written as a whole list. The editor shows
// every link at once and saves them together, so replacing the list keeps
// the order the person arranged without a reorder endpoint.
package extlinks

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Limits keep a link list a list of links rather than a document store.
// MaxLinks is generous on purpose: the header folds several links behind
// one "Links" button, so a long list costs no room on the page.
const (
	MaxLinks    = 50
	MaxLabelLen = 120
	MaxURLLen   = 2048
)

// ErrNotFound is returned when the subject (integration or system) does
// not exist in the organization.
var ErrNotFound = errors.New("not found")

// Link is one external link. An empty Label is shown as the URL's host.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// MemberLink is a link of a system's member service, shown on the system
// with the service it came from.
type MemberLink struct {
	Service string `json:"service"`
	Label   string `json:"label"`
	URL     string `json:"url"`
}

type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

// IsValidationError reports whether err came from Normalize.
func IsValidationError(err error) bool {
	var v *validationError
	return errors.As(err, &v)
}

func invalid(format string, args ...any) error {
	return &validationError{msg: fmt.Sprintf(format, args...)}
}

// Normalize trims the links, drops rows left wholly empty by the editor
// and rejects anything that is not an absolute http or https URL. Other
// schemes are refused rather than escaped: a javascript: or data: URL
// behind a link is a script waiting for a click.
func Normalize(in []Link) ([]Link, error) {
	out := make([]Link, 0, len(in))
	for i, l := range in {
		label := strings.TrimSpace(l.Label)
		raw := strings.TrimSpace(l.URL)
		if label == "" && raw == "" {
			continue
		}
		if raw == "" {
			return nil, invalid("link %d: a URL is required", i+1)
		}
		if len(raw) > MaxURLLen {
			return nil, invalid("link %d: the URL is longer than %d characters", i+1, MaxURLLen)
		}
		if len(label) > MaxLabelLen {
			return nil, invalid("link %d: the label is longer than %d characters", i+1, MaxLabelLen)
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, invalid("link %d: %q is not an http or https address", i+1, raw)
		}
		out = append(out, Link{Label: label, URL: raw})
	}
	if len(out) > MaxLinks {
		return nil, invalid("at most %d links", MaxLinks)
	}
	return out, nil
}
