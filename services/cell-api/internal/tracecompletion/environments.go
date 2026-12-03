// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Which environments a trace-completion rule follows (issue #40). The
// same two modes as every other check bound to an integration, kept in
// the same alert_rules columns, so configuration transfer and the
// "production environments" role work alike.
//
// Other checks are evaluated once per environment because they read a
// number over many traces. A completion rule judges one trace at a time
// and each delayed trace already fires on its own, labelled and routed by
// its environment, so here the mode only decides which traces it judges.

package tracecompletion

import (
	"errors"
	"sort"
	"strings"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/envrole"
)

const (
	// EnvironmentEach follows the traces of every environment. The default.
	EnvironmentEach = "each"
	// EnvironmentOnly follows the traces of the listed environments only.
	EnvironmentOnly = "only"
)

// EnvironmentScope is the environments a rule follows.
type EnvironmentScope struct {
	EnvironmentMode string
	// Environments of mode only: names, "" for traces that name none, or
	// envrole.ProductionToken for every production environment.
	Environments []string
}

// NormalizeEnvironments trims, dedups and sorts the list, and empties it
// for a rule that follows every environment.
func (s *EnvironmentScope) NormalizeEnvironments() {
	s.EnvironmentMode = strings.TrimSpace(s.EnvironmentMode)
	if s.EnvironmentMode == "" {
		s.EnvironmentMode = EnvironmentEach
	}
	out := []string{}
	if s.EnvironmentMode != EnvironmentEach {
		seen := map[string]bool{}
		for _, e := range s.Environments {
			if e = strings.TrimSpace(e); !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
		sort.Strings(out)
	}
	s.Environments = out
}

func (s EnvironmentScope) validateEnvironments() error {
	switch s.EnvironmentMode {
	case "", EnvironmentEach:
		return nil
	case EnvironmentOnly:
	default:
		return errors.New(`environment_mode must be "each" or "only"`)
	}
	if len(s.Environments) == 0 {
		return errors.New(`environment_mode "only" needs at least one environment`)
	}
	for _, e := range s.Environments {
		if len(e) > 128 {
			return errors.New("environment name too long (max 128)")
		}
	}
	return nil
}

// Covers reports whether the rule follows a trace of env ("" for none).
// The production role is read now, not when the rule was saved, so a new
// production environment is followed from its first trace.
func (s EnvironmentScope) Covers(env string) bool {
	if s.EnvironmentMode != EnvironmentOnly {
		return true
	}
	for _, e := range s.Environments {
		if e == env || (e == envrole.ProductionToken && envrole.IsProduction(env)) {
			return true
		}
	}
	return false
}
