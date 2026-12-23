// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/openriti-platform/ecosystem-modules/observability-tracing-opensearch/internal/api/gen"
	"github.com/openriti-platform/ecosystem-modules/observability-tracing-opensearch/internal/opensearch"
)

// fakeOpenSearch answers the scoped traces aggregation with tracesAggs, the window's
// root-less traces query with rootlessAggs, and the root-span lookup with rootAggs (or
// rootStatus, if not 200), recording every request body. A query whose body contains
// timedOutQuery, if set, is answered as timed out, and one containing failedShardQuery as
// failed on one shard.
type fakeOpenSearch struct {
	tracesAggs    string
	rootlessAggs  string
	rootAggs      string
	rootStatus    int
	timedOutQuery string

	failedShardQuery string

	mu     sync.Mutex
	bodies []string
}

func (f *fakeOpenSearch) handler(t *testing.T) *TracingHandler {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()

		aggs := f.tracesAggs
		if strings.Contains(body, "traces_with_root") {
			if f.rootStatus != 0 && f.rootStatus != http.StatusOK {
				w.WriteHeader(f.rootStatus)
				_, _ = io.WriteString(w, `{"error":"boom"}`)
				return
			}
			aggs = f.rootAggs
		} else if strings.Contains(body, "own_root") {
			aggs = f.rootlessAggs
		}
		timedOut := f.timedOutQuery != "" && strings.Contains(body, f.timedOutQuery)
		failedShards := 0
		if f.failedShardQuery != "" && strings.Contains(body, f.failedShardQuery) {
			failedShards = 1
		}
		_, _ = io.WriteString(w, `{"took":3,"timed_out":`+strconv.FormatBool(timedOut)+
			`,"_shards":{"total":3,"failed":`+itoa(failedShards)+`},"hits":{"total":{"value":0},"hits":[]},"aggregations":`+aggs+`}`)
	}))
	t.Cleanup(srv.Close)
	client, err := opensearch.NewClient(srv.URL, "reader", "pass", true, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	return NewTracingHandler(client, testLogger())
}

// bucketJSON is one traces bucket. A non-empty rootName gives it a root span of the
// component's own; earliestName is its earliest span in scope.
func bucketJSON(traceID, earliestName, rootName string) string {
	root := `{"doc_count":0,"hit":{"hits":{"hits":[]}}}`
	if rootName != "" {
		root = `{"doc_count":1,"hit":{"hits":{"hits":[{"_source":{"spanId":"root-` + traceID +
			`","name":"` + rootName + `","kind":"SERVER"}}]}}}`
	}
	return `{"key":"` + traceID + `","doc_count":2,` +
		`"earliest_span":{"hits":{"hits":[{"_source":{"spanId":"first-` + traceID + `","name":"` + earliestName +
		`","startTime":"2025-06-01T12:00:00.000000000Z","kind":"SERVER"}}]}},` +
		`"root_span":` + root + `,` +
		`"latest_span":{"hits":{"hits":[{"_source":{"endTime":"2025-06-01T12:00:01.000000000Z"}}]}},` +
		`"error_span_count":{"doc_count":0,"hit":{"hits":{"hits":[]}}}}`
}

func tracesAggsJSON(count int, buckets ...string) string {
	return `{"trace_count":{"doc_count":1,"distinct_traces":{"value":` + itoa(count) + `}},` +
		`"traces":{"buckets":[` + strings.Join(buckets, ",") + `]}}`
}

// fullPageAggsJSON is tracesAggsJSON with the number of traces in scope, rooted or not.
func fullPageAggsJSON(count, all int, buckets ...string) string {
	return `{"all_traces":{"value":` + itoa(all) + `},` + strings.TrimPrefix(tracesAggsJSON(count, buckets...), "{")
}

// rootlessAggsJSON answers the window's root-less traces query: each trace id with its
// number of root spans in scope.
func rootlessAggsJSON(ownRoots map[string]int, traceIDs ...string) string {
	buckets := make([]string, 0, len(traceIDs))
	for _, id := range traceIDs {
		buckets = append(buckets, `{"key":"`+id+`","doc_count":2,"own_root":{"doc_count":`+itoa(ownRoots[id])+`}}`)
	}
	return `{"traces":{"buckets":[` + strings.Join(buckets, ",") + `]}}`
}

func rootAggsJSON(traceIDs ...string) string {
	buckets := make([]string, 0, len(traceIDs))
	for _, id := range traceIDs {
		buckets = append(buckets, `{"key":"`+id+`","doc_count":1}`)
	}
	return `{"traces_with_root":{"buckets":[` + strings.Join(buckets, ",") + `]}}`
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func queryParams() opensearch.TracesRequestParams {
	return opensearch.TracesRequestParams{
		StartTime:     "2025-06-01T00:00:00Z",
		EndTime:       "2025-06-02T00:00:00Z",
		Limit:         20,
		SortOrder:     "desc",
		Namespace:     "default",
		ComponentUIDs: []string{"component-echo"},
	}
}

// The shape from the issue: a tracing proxy's span is the root, the workload's server
// span is its child, so the workload's spans in scope carry no root.
func TestQueryTraces_ListsTraceWhoseRootIsAnotherServicesSpan(t *testing.T) {
	fake := &fakeOpenSearch{
		tracesAggs: tracesAggsJSON(1,
			bucketJSON("own-root", "GET /health", "GET /health"),
			bucketJSON("proxy-root", "GET /echo", ""),
			bucketJSON("clipped", "echo", ""),
		),
		// Only the proxied trace has a root anywhere in the window; the clipped one does not.
		rootAggs: rootAggsJSON("proxy-root"),
	}
	h := fake.handler(t)

	resp, err := h.queryTracesWithAggregation(context.Background(), queryParams())
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(gen.QueryTraces200JSONResponse)
	if !isOK {
		t.Fatalf("expected a 200 response, got %T", resp)
	}
	traces := *ok.Body.Traces
	if len(traces) != 2 {
		t.Fatalf("expected 2 traces (own root and proxy root; clipped dropped), got %d", len(traces))
	}

	if *traces[0].TraceId != "own-root" || *traces[0].RootSpanName != "GET /health" {
		t.Errorf("expected the own-root trace first with its root, got %+v", traces[0])
	}

	proxied := traces[1]
	if *proxied.TraceId != "proxy-root" {
		t.Fatalf("expected the proxy-rooted trace second, got %q", *proxied.TraceId)
	}
	if proxied.TraceName == nil || *proxied.TraceName != "GET /echo" {
		t.Errorf("expected the proxied trace named from its earliest component span, got %v", proxied.TraceName)
	}
	if proxied.RootSpanId != nil || proxied.RootSpanName != nil || proxied.RootSpanKind != nil {
		t.Errorf("expected no root fields for a root outside the scope, got id=%v name=%v kind=%v",
			proxied.RootSpanId, proxied.RootSpanName, proxied.RootSpanKind)
	}

	if *ok.Body.Total != 2 {
		t.Errorf("expected total 2 (1 own root + 1 proxy root), got %d", *ok.Body.Total)
	}

	if len(fake.bodies) != 2 {
		t.Fatalf("expected 2 OpenSearch requests, got %d", len(fake.bodies))
	}
	lookup := fake.bodies[1]
	if !strings.Contains(lookup, `"traceId":["proxy-root","clipped"]`) {
		t.Errorf("expected the root lookup to ask only about the root-less traces, got %s", lookup)
	}
}

func TestQueryTraces_NoSecondQueryWhenEveryTraceHasItsOwnRoot(t *testing.T) {
	fake := &fakeOpenSearch{
		tracesAggs: tracesAggsJSON(2,
			bucketJSON("t1", "GET /a", "GET /a"),
			bucketJSON("t2", "GET /b", "GET /b"),
		),
	}
	h := fake.handler(t)

	resp, err := h.queryTracesWithAggregation(context.Background(), queryParams())
	if err != nil {
		t.Fatal(err)
	}
	ok := resp.(gen.QueryTraces200JSONResponse)
	if len(*ok.Body.Traces) != 2 || *ok.Body.Total != 2 {
		t.Errorf("expected 2 traces and total 2, got %d and %d", len(*ok.Body.Traces), *ok.Body.Total)
	}
	if len(fake.bodies) != 1 {
		t.Errorf("expected a single OpenSearch request, got %d", len(fake.bodies))
	}
}

func TestQueryTraces_StillDropsTraceWithNoRootInTheWindow(t *testing.T) {
	fake := &fakeOpenSearch{
		tracesAggs: tracesAggsJSON(0, bucketJSON("clipped", "execute_task", "")),
		rootAggs:   rootAggsJSON(),
	}
	h := fake.handler(t)

	resp, err := h.queryTracesWithAggregation(context.Background(), queryParams())
	if err != nil {
		t.Fatal(err)
	}
	ok := resp.(gen.QueryTraces200JSONResponse)
	if len(*ok.Body.Traces) != 0 || *ok.Body.Total != 0 {
		t.Errorf("expected the clipped trace dropped, got %d traces, total %d", len(*ok.Body.Traces), *ok.Body.Total)
	}
}

func TestQueryTraces_RootLookupFailureIs500(t *testing.T) {
	fake := &fakeOpenSearch{
		tracesAggs: tracesAggsJSON(0, bucketJSON("proxy-root", "GET /echo", "")),
		rootStatus: http.StatusInternalServerError,
	}
	h := fake.handler(t)

	resp, err := h.queryTracesWithAggregation(context.Background(), queryParams())
	if err != nil {
		t.Fatal(err)
	}
	if _, is500 := resp.(gen.QueryTraces500JSONResponse); !is500 {
		t.Errorf("expected a 500 response when the root lookup fails, got %T", resp)
	}
}

// The page holds one of the window's three proxy-rooted traces; the total counts them all.
func TestQueryTraces_TotalCountsExternalRootsBeyondThePage(t *testing.T) {
	fake := &fakeOpenSearch{
		tracesAggs: fullPageAggsJSON(1, 5, bucketJSON("proxy-1", "GET /echo", "")),
		rootlessAggs: rootlessAggsJSON(map[string]int{"own-root": 1},
			"proxy-1", "proxy-2", "proxy-3", "clipped", "own-root"),
		rootAggs: rootAggsJSON("proxy-1", "proxy-2", "proxy-3"),
	}
	h := fake.handler(t)
	params := queryParams()
	params.Limit = 1

	resp, err := h.queryTracesWithAggregation(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(gen.QueryTraces200JSONResponse)
	if !isOK {
		t.Fatalf("expected a 200 response, got %T", resp)
	}
	if len(*ok.Body.Traces) != 1 {
		t.Errorf("expected the page to hold 1 trace, got %d", len(*ok.Body.Traces))
	}
	if *ok.Body.Total != 4 {
		t.Errorf("expected total 4 (1 own root + 3 proxy roots), got %d", *ok.Body.Total)
	}
	if len(fake.bodies) != 3 {
		t.Fatalf("expected 3 OpenSearch requests, got %d", len(fake.bodies))
	}
	if !strings.Contains(fake.bodies[2], `"traceId":["clipped","proxy-1","proxy-2","proxy-3"]`) {
		t.Errorf("expected the root lookup to ask once about each root-less trace, got %s", fake.bodies[2])
	}
}

func TestQueryTraces_FullPageWithOnlyOwnRootsRunsOneQuery(t *testing.T) {
	fake := &fakeOpenSearch{tracesAggs: fullPageAggsJSON(5, 5, bucketJSON("t1", "GET /a", "GET /a"))}
	h := fake.handler(t)
	params := queryParams()
	params.Limit = 1

	resp, err := h.queryTracesWithAggregation(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	ok := resp.(gen.QueryTraces200JSONResponse)
	if *ok.Body.Total != 5 {
		t.Errorf("expected total 5, got %d", *ok.Body.Total)
	}
	if len(fake.bodies) != 1 {
		t.Errorf("expected a single OpenSearch request, got %d", len(fake.bodies))
	}
}

// The page's aggregation can miss a root of the component's own that is in another index than
// the trace's other spans. The trace is listed with that root, and not counted twice.
func TestQueryTraces_FillsInOwnRootThePageMissed(t *testing.T) {
	fake := &fakeOpenSearch{
		tracesAggs: tracesAggsJSON(1, bucketJSON("split", "query db", "")),
		rootAggs: `{"traces_with_root":{"buckets":[{"key":"split","doc_count":1,"scoped_root":{"doc_count":1,` +
			`"hit":{"hits":{"hits":[{"_source":{"spanId":"root-split","name":"GET /echo","kind":"SERVER"}}]}}}}]}}`,
	}
	h := fake.handler(t)

	resp, err := h.queryTracesWithAggregation(context.Background(), queryParams())
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(gen.QueryTraces200JSONResponse)
	if !isOK {
		t.Fatalf("expected a 200 response, got %T", resp)
	}
	if len(*ok.Body.Traces) != 1 || *ok.Body.Total != 1 {
		t.Fatalf("expected 1 trace and total 1, got %d and %d", len(*ok.Body.Traces), *ok.Body.Total)
	}
	trace := (*ok.Body.Traces)[0]
	if trace.RootSpanId == nil || *trace.RootSpanId != "root-split" || *trace.TraceName != "GET /echo" {
		t.Errorf("expected the trace listed with its own root, got %+v", trace)
	}
}

// OpenSearch answers a search that timed out or failed on some shards with 200 and partial
// results, which would silently drop traces or lower the total.
func TestQueryTraces_PartialLookupIs500(t *testing.T) {
	for name, partial := range map[string]struct{ timedOutQuery, failedShardQuery string }{
		"root lookup timed out":           {timedOutQuery: "traces_with_root"},
		"root-less traces timed out":      {timedOutQuery: "own_root"},
		"root lookup failed on a shard":   {failedShardQuery: "traces_with_root"},
		"root-less traces failed a shard": {failedShardQuery: "own_root"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeOpenSearch{
				tracesAggs:       fullPageAggsJSON(0, 2, bucketJSON("proxy-1", "GET /echo", "")),
				rootlessAggs:     rootlessAggsJSON(nil, "proxy-1"),
				rootAggs:         rootAggsJSON(),
				timedOutQuery:    partial.timedOutQuery,
				failedShardQuery: partial.failedShardQuery,
			}
			h := fake.handler(t)
			params := queryParams()
			params.Limit = 1

			resp, err := h.queryTracesWithAggregation(context.Background(), params)
			if err != nil {
				t.Fatal(err)
			}
			if _, is500 := resp.(gen.QueryTraces500JSONResponse); !is500 {
				t.Errorf("expected a 500 response, got %T", resp)
			}
		})
	}
}

func TestBucketsToTraces_ListsExternalRootWithoutRootFields(t *testing.T) {
	buckets := []opensearch.TraceBucket{
		makeBucket("own", "span-root", "GET /api", 3),
		makeBucket("external", "", "", 2),
		makeBucket("clipped", "", "", 1),
	}

	traces := bucketsToTraces(buckets, map[string]bool{"external": true})

	if len(traces) != 2 {
		t.Fatalf("expected 2 traces, got %d", len(traces))
	}
	if traces[1].TraceID != "external" {
		t.Fatalf("expected the external-root trace kept, got %q", traces[1].TraceID)
	}
	if traces[1].TraceName != "earliest-op" {
		t.Errorf("expected trace name from the earliest span, got %q", traces[1].TraceName)
	}
	if traces[1].RootSpanID != "" || traces[1].RootSpanName != "" || traces[1].RootSpanKind != "" {
		t.Errorf("expected no root fields, got %+v", traces[1])
	}
}
