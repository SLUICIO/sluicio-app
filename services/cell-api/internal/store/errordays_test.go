// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"testing"
	"time"
)

type memErrorDays struct {
	days  map[time.Time][]ServiceErrorStat
	saved map[time.Time][]ServiceErrorStat
}

func (m *memErrorDays) LoadErrorDays(_ context.Context, _ string, from, to time.Time) (map[time.Time][]ServiceErrorStat, error) {
	out := map[time.Time][]ServiceErrorStat{}
	for d, st := range m.days {
		if !d.Before(from) && d.Before(to) {
			out[d] = st
		}
	}
	return out, nil
}

func (m *memErrorDays) SaveErrorDays(_ context.Context, _ string, days map[time.Time][]ServiceErrorStat) error {
	for d, st := range days {
		m.days[d], m.saved[d] = st, st
	}
	return nil
}

// The history comes from the stored days, and ClickHouse is asked only for
// the days not stored yet, a run of them at a time; those are stored, days
// without errors too, so the next restart asks for none of them.
func TestHistoryReadsOnlyTheDaysNotStored(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC) }
	at := func(n, h int) time.Time { return day(n).Add(time.Duration(h) * time.Hour) }
	ds := &memErrorDays{saved: map[time.Time][]ServiceErrorStat{}, days: map[time.Time][]ServiceErrorStat{
		day(1): {{ServiceName: "orders", ErrorTraces: 2, FirstErrorAt: at(1, 3), LastErrorAt: at(1, 9), SampleTraceID: "a"}},
		day(2): {},
		day(4): {{ServiceName: "billing", ErrorTraces: 1, FirstErrorAt: at(4, 1), LastErrorAt: at(4, 1), SampleTraceID: "b"}},
	}}
	s := &Store{errorDays: ds}
	var asked [][2]time.Time
	read := func(from, to time.Time) (map[time.Time][]ServiceErrorStat, error) {
		asked = append(asked, [2]time.Time{from, to})
		out := map[time.Time][]ServiceErrorStat{}
		for d := from; d.Before(to); d = d.Add(24 * time.Hour) {
			if d.Equal(day(5)) {
				out[d] = []ServiceErrorStat{{ServiceName: "orders", ErrorTraces: 3, FirstErrorAt: at(5, 2), LastErrorAt: at(5, 20), SampleTraceID: "c"}}
			}
		}
		return out, nil
	}
	got, err := s.historyFromDays(context.Background(), "k", day(1), day(7), read)
	if err != nil {
		t.Fatal(err)
	}
	// Day 3 alone, then days 5 and 6 together.
	if len(asked) != 2 || !asked[0][0].Equal(day(3)) || !asked[0][1].Equal(day(4)) || !asked[1][0].Equal(day(5)) || !asked[1][1].Equal(day(7)) {
		t.Fatalf("asked ClickHouse for %v", asked)
	}
	by := map[string]ServiceErrorStat{}
	for _, st := range got {
		by[st.ServiceName] = st
	}
	if o := by["orders"]; o.ErrorTraces != 5 || !o.FirstErrorAt.Equal(at(1, 3)) || !o.LastErrorAt.Equal(at(5, 20)) || o.SampleTraceID != "c" {
		t.Errorf("orders over the days: %+v", o)
	}
	if b := by["billing"]; b.ErrorTraces != 1 {
		t.Errorf("billing over the days: %+v", b)
	}
	if len(ds.saved) != 3 {
		t.Errorf("stored %d new days, want 3 (days 3, 5, 6)", len(ds.saved))
	}

	// Asked again (a restart): nothing is read.
	asked = nil
	if _, err := s.historyFromDays(context.Background(), "k", day(1), day(7), read); err != nil || len(asked) != 0 {
		t.Errorf("after storing them, asked ClickHouse for %v (err %v)", asked, err)
	}
}
