// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openriti-platform/ecosystem-modules/observability-tracing-opensearch/internal/api/gen"
	"github.com/openriti-platform/ecosystem-modules/observability-tracing-opensearch/internal/opensearch"
)

// tracesAggResponse has three traces for the component: one whose root span is the
// component's, one whose root is another service's (a tracing proxy in front of the
// component), and one whose root fell outside the queried window.
const tracesAggResponse = `{"took":3,"timed_out":false,"hits":{"total":{"value":6},"hits":[]},
"aggregations":{
  "trace_count":{"doc_count":1,"distinct_traces":{"value":1}},
  "traces":{"buckets":[
    {"key":"trace-own","doc_count":2,
     "earliest_span":{"hits":{"hits":[{"_source":{"spanId":"s1","name":"GET /users","parentSpanId":"","startTime":"2025-06-01T12:00:00Z"}}]}},
     "root_span":{"doc_count":1,"hit":{"hits":{"hits":[{"_source":{"spanId":"s1","name":"GET /users","kind":"SERVER"}}]}}},
     "latest_span":{"hits":{"hits":[{"_source":{"endTime":"2025-06-01T12:00:01Z"}}]}},
     "error_span_count":{"doc_count":0}},
    {"key":"trace-proxied","doc_count":2,
     "earliest_span":{"hits":{"hits":[{"_source":{"spanId":"s2","name":"GET /echo","parentSpanId":"proxy-client","startTime":"2025-06-01T12:00:02Z"}}]}},
     "root_span":{"doc_count":0,"hit":{"hits":{"hits":[]}}},
     "latest_span":{"hits":{"hits":[{"_source":{"endTime":"2025-06-01T12:00:03Z"}}]}},
     "error_span_count":{"doc_count":0}},
    {"key":"trace-clipped","doc_count":2,
     "earliest_span":{"hits":{"hits":[{"_source":{"spanId":"s3","name":"inner","parentSpanId":"before-window","startTime":"2025-06-01T00:00:00Z"}}]}},
     "root_span":{"doc_count":0,"hit":{"hits":{"hits":[]}}},
     "latest_span":{"hits":{"hits":[{"_source":{"endTime":"2025-06-01T00:00:01Z"}}]}},
     "error_span_count":{"doc_count":0}}
  ]}
}}`

const rootTracesResponse = `{"took":1,"timed_out":false,"hits":{"total":{"value":1},"hits":[]},
"aggregations":{"root_traces":{"buckets":[{"key":"trace-proxied","doc_count":1}]}}}`

// tracesHandler serves the aggregation query first and the root span lookup second, recording
// the request bodies. rootStatus is the status of the root span lookup.
func tracesHandler(t *testing.T, rootStatus int) (*TracingHandler, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, tracesAggResponse)
			return
		}
		w.WriteHeader(rootStatus)
		if rootStatus == http.StatusOK {
			_, _ = io.WriteString(w, rootTracesResponse)
		}
	}))
	t.Cleanup(srv.Close)
	client, err := opensearch.NewClient(srv.URL, "user", "pass", true, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	return NewTracingHandler(client, testLogger()), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), bodies...)
	}
}

func queryComponentTraces(t *testing.T, h *TracingHandler) gen.TracesListResponse {
	t.Helper()
	component := "comp-uid"
	resp, err := h.QueryTraces(context.Background(), gen.QueryTracesRequestObject{Body: &gen.TracesQueryRequest{
		StartTime:   time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC),
		EndTime:     time.Date(2025, 6, 2, 0, 0, 0, 0, time.UTC),
		SearchScope: gen.ComponentSearchScope{Namespace: "default", Component: &component},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(gen.QueryTraces200JSONResponse)
	if !isOK {
		t.Fatalf("expected a 200 response, got %T", resp)
	}
	return ok.Body
}

func traceIDs(body gen.TracesListResponse) []string {
	var ids []string
	for _, tr := range *body.Traces {
		ids = append(ids, *tr.TraceId)
	}
	return ids
}

func TestQueryTraces_KeepsTraceWhoseRootIsAnotherServices(t *testing.T) {
	h, bodies := tracesHandler(t, http.StatusOK)

	body := queryComponentTraces(t, h)

	got := traceIDs(body)
	if strings.Join(got, ",") != "trace-own,trace-proxied" {
		t.Fatalf("expected traces [trace-own trace-proxied], got %v", got)
	}
	proxied := (*body.Traces)[1]
	if *proxied.TraceName != "GET /echo" {
		t.Errorf("expected the proxied trace named after its earliest component span 'GET /echo', got %q", *proxied.TraceName)
	}
	if *proxied.RootSpanId != "" || *proxied.RootSpanName != "" {
		t.Errorf("expected no root span details for the proxied trace, got id %q name %q", *proxied.RootSpanId, *proxied.RootSpanName)
	}
	if *body.Total != 2 {
		t.Errorf("expected total 2, got %d", *body.Total)
	}

	sent := bodies()
	if len(sent) != 2 {
		t.Fatalf("expected 2 OpenSearch requests, got %d", len(sent))
	}
	var lookup map[string]interface{}
	if err := json.Unmarshal([]byte(sent[1]), &lookup); err != nil {
		t.Fatalf("root span lookup is not JSON: %v", err)
	}
	if strings.Contains(sent[1], "component-uid") || strings.Contains(sent[1], "namespace") {
		t.Errorf("root span lookup must not apply the scope filters: %s", sent[1])
	}
	if !strings.Contains(sent[1], `"trace-proxied"`) || !strings.Contains(sent[1], `"trace-clipped"`) {
		t.Errorf("root span lookup should ask about both root-less traces: %s", sent[1])
	}
	if strings.Contains(sent[1], `"trace-own"`) {
		t.Errorf("root span lookup should not ask about a trace with a root in scope: %s", sent[1])
	}
}

func TestQueryTraces_RootLookupFailureDropsRootlessTraces(t *testing.T) {
	h, _ := tracesHandler(t, http.StatusInternalServerError)

	body := queryComponentTraces(t, h)

	if got := traceIDs(body); strings.Join(got, ",") != "trace-own" {
		t.Fatalf("expected only trace-own when the root lookup fails, got %v", got)
	}
	if *body.Total != 1 {
		t.Errorf("expected total 1, got %d", *body.Total)
	}
}

func TestBucketsToTraces_KeepsTraceRootedOutOfScope(t *testing.T) {
	buckets := []opensearch.TraceBucket{
		makeBucket("trace-with-root", "span-root", "GET /api", 5),
		makeBucket("trace-rooted-elsewhere", "", "", 2),
		makeBucket("trace-clipped", "", "", 1),
	}

	traces := bucketsToTraces(buckets, map[string]bool{"trace-rooted-elsewhere": true})

	if len(traces) != 2 {
		t.Fatalf("expected 2 traces, got %d", len(traces))
	}
	if traces[1].TraceID != "trace-rooted-elsewhere" {
		t.Fatalf("expected second trace 'trace-rooted-elsewhere', got %q", traces[1].TraceID)
	}
	if traces[1].TraceName != "earliest-op" {
		t.Errorf("expected traceName from the earliest span 'earliest-op', got %q", traces[1].TraceName)
	}
	if traces[1].RootSpanID != "" {
		t.Errorf("expected empty rootSpanID, got %q", traces[1].RootSpanID)
	}
	if traces[0].TraceName != "GET /api" {
		t.Errorf("expected the in-scope root to name its trace 'GET /api', got %q", traces[0].TraceName)
	}
}
