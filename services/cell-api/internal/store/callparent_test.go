// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import "testing"

// The reported dapr trace: the loader's consumer span has the publish span
// as its parent and links to its own sidecar's delivery span, in the same
// trace. The call came through the sidecar.
func TestCallParentFollowsTheDeliveringSpan(t *testing.T) {
	consumer := SpanRow{TraceID: "t", SpanID: "process", ParentSpanID: "publish",
		LinkTraceIDs: []string{"t"}, LinkSpanIDs: []string{"deliver"}}
	if got := consumer.CallParent(); got != "deliver" {
		t.Errorf("a consumer delivered within its trace came through %q, want deliver", got)
	}

	// A link into another trace is a hand-off: the call is still the parent's.
	handoff := SpanRow{TraceID: "t2", SpanID: "pick-up", ParentSpanID: "poll",
		LinkTraceIDs: []string{"t1"}, LinkSpanIDs: []string{"send"}}
	if got := handoff.CallParent(); got != "poll" {
		t.Errorf("a hand-off from another trace came through %q, want its parent", got)
	}

	plain := SpanRow{TraceID: "t", SpanID: "b", ParentSpanID: "a"}
	if got := plain.CallParent(); got != "a" {
		t.Errorf("a plain span came through %q, want its parent", got)
	}
}
