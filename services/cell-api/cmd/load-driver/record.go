// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package main

import (
	"math"
	"sort"
	"sync"
	"time"
)

// recorder keeps every latency of a run by endpoint. A run is minutes of
// a few requests a second, so keeping each sample is cheaper than being
// clever and gives exact percentiles.
type recorder struct {
	mu      sync.Mutex
	samples map[string][]time.Duration
	errors  map[string]int
	codes   map[string]map[int]int
	// timeline keeps when each request of the endpoints worth matching
	// against the background jobs ran, for the overlap analysis.
	timeline []request
}

// request is one timed request: when it started and how long it took.
type request struct {
	Endpoint string    `json:"endpoint"`
	Start    time.Time `json:"start"`
	Ms       float64   `json:"ms"`
}

// timelined are the reads a person waits on, matched against the
// background jobs that ran at the same time.
var timelined = map[string]bool{
	"dashboard stats batch": true, "dashboard pass": true, "dashboard list": true,
	"integration": true, "integration flow": true, "integration page load": true,
}

func newRecorder() *recorder {
	return &recorder{samples: map[string][]time.Duration{}, errors: map[string]int{}, codes: map[string]map[int]int{}}
}

func (r *recorder) add(endpoint string, d time.Duration, status int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil || status >= 400 {
		r.errors[endpoint]++
		if r.codes[endpoint] == nil {
			r.codes[endpoint] = map[int]int{}
		}
		r.codes[endpoint][status]++
		return
	}
	r.samples[endpoint] = append(r.samples[endpoint], d)
	if timelined[endpoint] {
		r.timeline = append(r.timeline, request{endpoint, time.Now().Add(-d), round1(float64(d) / float64(time.Millisecond))})
	}
}

// endpointStats is one endpoint's latencies over a run, in milliseconds.
type endpointStats struct {
	Endpoint string      `json:"endpoint"`
	Count    int         `json:"count"`
	Errors   int         `json:"errors"`
	Codes    map[int]int `json:"error_codes,omitempty"`
	P50      float64     `json:"p50_ms"`
	P95      float64     `json:"p95_ms"`
	P99      float64     `json:"p99_ms"`
	Max      float64     `json:"max_ms"`
	Mean     float64     `json:"mean_ms"`
}

func (r *recorder) summary() []endpointStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := map[string]bool{}
	for k := range r.samples {
		names[k] = true
	}
	for k := range r.errors {
		names[k] = true
	}
	var out []endpointStats
	for name := range names {
		s := summarize(r.samples[name])
		s.Endpoint, s.Errors, s.Codes = name, r.errors[name], r.codes[name]
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Endpoint < out[j].Endpoint })
	return out
}

func summarize(ds []time.Duration) endpointStats {
	if len(ds) == 0 {
		return endpointStats{}
	}
	ms := make([]float64, len(ds))
	var sum float64
	for i, d := range ds {
		ms[i] = float64(d) / float64(time.Millisecond)
		sum += ms[i]
	}
	sort.Float64s(ms)
	return endpointStats{
		Count: len(ms),
		P50:   round1(quantile(ms, 0.50)),
		P95:   round1(quantile(ms, 0.95)),
		P99:   round1(quantile(ms, 0.99)),
		Max:   round1(ms[len(ms)-1]),
		Mean:  round1(sum / float64(len(ms))),
	}
}

// quantile is the nearest-rank quantile of sorted values.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	return sorted[i]
}

func round1(x float64) float64 { return math.Round(x*10) / 10 }
