// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package collectors

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// TrimProcessorName is the instance name of the filter processor that
// the Trim ingestion panels add: what someone chose to drop by hand,
// kept apart from the Advisor's processor, so each says what it was
// asked for.
const TrimProcessorName = "sluicio-trim"

// DatapointSignal drops single data points of a metric (one series),
// where MetricsSignal drops the whole metric.
var DatapointSignal = FilterSignal{Pipeline: "metrics", Section: "metrics", Context: "datapoint"}

// FilterCondition is one OTTL condition and the signal and context it is
// written for.
type FilterCondition struct {
	Signal    FilterSignal
	Condition string
}

// FilterSignalFor is the signal whose conditions are written in the OTTL
// context ("metric", "datapoint", "log_record", "span").
func FilterSignalFor(context string) (FilterSignal, bool) {
	for _, s := range []FilterSignal{MetricsSignal, DatapointSignal, LogsSignal, TracesSignal} {
		if s.Context == context {
			return s, true
		}
	}
	return FilterSignal{}, false
}

// maxTrimConditions bounds one trim: the panels build a few dozen at most.
const maxTrimConditions = 500

// AddFilters adds conds to the filter processor filterType/name and the
// processor to every pipeline of their signals that sends only to
// Sluicio, as AddFilter does for one condition. Pipelines of each signal
// are reported together: Changed and Skipped name them all, and
// AlreadyDropped is set only when every condition was there already.
func AddFilters(config, filterType, name string, conds []FilterCondition, sluicio SluicioExporter) (FilterChange, error) {
	if len(conds) == 0 {
		return FilterChange{}, errors.New("nothing to drop")
	}
	if len(conds) > maxTrimConditions {
		return FilterChange{}, fmt.Errorf("at most %d conditions at a time", maxTrimConditions)
	}
	for _, c := range conds {
		if strings.TrimSpace(c.Condition) == "" || strings.ContainsAny(c.Condition, "\n\r") {
			return FilterChange{}, errors.New("a condition is one line of OTTL")
		}
	}
	out := FilterChange{Config: config, Changed: []string{}, Skipped: []PipelineSkip{}, AlreadyDropped: true}
	eligible := false
	for _, pipeline := range []string{"metrics", "logs", "traces"} {
		var mine []FilterCondition
		for _, c := range conds {
			if c.Signal.Pipeline == pipeline {
				mine = append(mine, c)
			}
		}
		if len(mine) == 0 {
			continue
		}
		res, err := applyProcessor(out.Config, filterType+"/"+name, pipeline, sluicio, addConditions(mine))
		if err != nil {
			return FilterChange{}, err
		}
		out.Changed = append(out.Changed, res.Changed...)
		out.Skipped = append(out.Skipped, res.Skipped...)
		if res.Config != "" {
			out.Config = res.Config
		}
		// A signal with no pipeline to change says nothing about whether
		// the others had the conditions already.
		if res.Config != "" || res.AlreadyDropped {
			eligible = true
			if !res.AlreadyDropped {
				out.AlreadyDropped = false
			}
		}
	}
	if !eligible {
		// No pipeline of any of the signals sends to Sluicio alone: not
		// "already dropped", just nowhere to put it.
		out.AlreadyDropped = false
	}
	if out.AlreadyDropped || out.Config == config {
		out.Config = ""
	}
	return out, nil
}

// addConditions adds each condition to its signal's section of a filter
// processor, and says whether every one was there already.
func addConditions(conds []FilterCondition) func(proc *yaml.Node) bool {
	return func(proc *yaml.Node) bool {
		had := true
		for _, c := range conds {
			if !addCondition(c.Signal, c.Condition)(proc) {
				had = false
			}
		}
		return had
	}
}
