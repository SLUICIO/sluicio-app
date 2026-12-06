// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// How busy the stack's containers are during a step, sampled from podman
// (or docker) stats, so a step shows which limit binds: ClickHouse's
// CPUs, cell-api's, or neither. The query log alone cannot say that.

package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type containerLoad struct {
	Name       string  `json:"name"`
	Samples    int     `json:"samples"`
	CPUAvgPct  float64 `json:"cpu_avg_pct"` // 100 = one core
	CPUMaxPct  float64 `json:"cpu_max_pct"`
	MemMaxMiB  float64 `json:"mem_max_mib"`
	MemLimitMB float64 `json:"mem_limit_mib"`
}

// sampleContainers polls stats every interval until ctx ends. A runtime
// that is not there leaves the result empty rather than failing the step.
func sampleContainers(ctx context.Context, runtime string, names []string, every time.Duration) func() []containerLoad {
	var mu sync.Mutex
	acc := map[string]*containerLoad{}
	// CPU is the change in the container's CPU time between samples: a
	// single stats reading's percentage is the average since it started.
	type mark struct{ cpu, at time.Duration }
	first, prev := map[string]mark{}, map[string]mark{}
	began := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			at := time.Since(began)
			for _, s := range statsOnce(runtime, names) {
				mu.Lock()
				c := acc[s.Name]
				if c == nil {
					c = &containerLoad{Name: s.Name}
					acc[s.Name] = c
					first[s.Name] = mark{s.cpu, at}
				} else if p := prev[s.Name]; at > p.at {
					pct := 100 * float64(s.cpu-p.cpu) / float64(at-p.at)
					c.CPUMaxPct = round1(max(c.CPUMaxPct, pct))
					f := first[s.Name]
					c.CPUAvgPct = round1(100 * float64(s.cpu-f.cpu) / float64(at-f.at))
				}
				prev[s.Name] = mark{s.cpu, at}
				c.Samples++
				c.MemMaxMiB = max(c.MemMaxMiB, s.MemMaxMiB)
				c.MemLimitMB = s.MemLimitMB
				mu.Unlock()
			}
			if !sleep(ctx, every) {
				return
			}
		}
	}()
	return func() []containerLoad {
		<-done
		mu.Lock()
		defer mu.Unlock()
		out := make([]containerLoad, 0, len(names))
		for _, n := range names {
			if c := acc[n]; c != nil {
				out = append(out, *c)
			}
		}
		return out
	}
}

type sample struct {
	containerLoad
	cpu time.Duration
}

func statsOnce(runtime string, names []string) []sample {
	args := append([]string{"stats", "--no-stream", "--format", "json"}, names...)
	out, err := exec.Command(runtime, args...).Output()
	if err != nil {
		return nil
	}
	rows := parseStats(out)
	var res []sample
	for _, r := range rows {
		name, _ := r["name"].(string)
		if name == "" {
			name, _ = r["Name"].(string)
		}
		ct, _ := r["cpu_time"].(string)
		cpu, _ := time.ParseDuration(ct)
		used, limit := parseMem(r["mem_usage"], r["MemUsage"])
		res = append(res, sample{containerLoad: containerLoad{Name: name, MemMaxMiB: used, MemLimitMB: limit}, cpu: cpu})
	}
	return res
}

// parseStats reads podman's JSON array or docker's one object a line
// (docker reports no CPU time, so its CPU columns stay empty).
func parseStats(out []byte) []map[string]any {
	var rows []map[string]any
	if json.Unmarshal(out, &rows) == nil {
		return rows
	}
	for _, line := range strings.Split(string(out), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(line), &r) == nil {
			rows = append(rows, r)
		}
	}
	return rows
}

// parseMem reads "1.2GB / 3.2GB" into MiB used and limit.
func parseMem(vs ...any) (float64, float64) {
	for _, v := range vs {
		s, ok := v.(string)
		if !ok || s == "" {
			continue
		}
		parts := strings.SplitN(s, "/", 2)
		if len(parts) != 2 {
			continue
		}
		return bytesMiB(parts[0]), bytesMiB(parts[1])
	}
	return 0, 0
}

func bytesMiB(s string) float64 {
	s = strings.TrimSpace(s)
	units := []struct {
		suffix string
		mul    float64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"KB", 1e3}, {"B", 1}}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			f, _ := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), 64)
			return round1(f * u.mul / (1 << 20))
		}
	}
	return 0
}
