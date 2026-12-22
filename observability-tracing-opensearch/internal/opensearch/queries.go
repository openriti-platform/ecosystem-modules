// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package opensearch

import "strings"

const sortOrderDesc = "desc"

// sanitizeWildcardValue escapes OpenSearch wildcard metacharacters from user-provided values
// to prevent wildcard injection attacks. Escaped characters: \, ", *, ?
func sanitizeWildcardValue(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `*`, `\*`)
	s = strings.ReplaceAll(s, `?`, `\?`)
	return s
}

// BuildTracesQuery builds a query for retrieving spans matching the given parameters.
func BuildTracesQuery(params TracesRequestParams) map[string]interface{} {
	filterConditions := []map[string]interface{}{
		{
			"range": map[string]interface{}{
				"startTime": map[string]interface{}{
					"gte": params.StartTime,
				},
			},
		},
		{
			"range": map[string]interface{}{
				"endTime": map[string]interface{}{
					"lte": params.EndTime,
				},
			},
		},
	}

	// Add TraceID filter if present
	if params.TraceID != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"wildcard": map[string]interface{}{
				"traceId": sanitizeWildcardValue(params.TraceID),
			},
		})
	}

	if filter := componentScopeFilter(params.ComponentUIDs, params.ReleaseLineUID, params.AllReleaseLines); filter != nil {
		filterConditions = append(filterConditions, filter)
	}

	// Add EnvironmentUID filter if present
	if params.EnvironmentUID != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"term": map[string]interface{}{
				"resource.openriti.dev/environment-uid": params.EnvironmentUID,
			},
		})
	}

	if params.ProjectUID != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"term": map[string]interface{}{
				"resource.openriti.dev/project-uid": params.ProjectUID,
			},
		})
	}

	if params.Namespace != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"term": map[string]interface{}{
				"resource.openriti.dev/namespace": params.Namespace,
			},
		})
	}

	query := map[string]interface{}{
		"size": params.Limit,
		"query": map[string]interface{}{
			"bool": map[string]interface{}{
				"filter": filterConditions,
			},
		},
		"sort": []map[string]interface{}{
			{
				"startTime": map[string]interface{}{
					"order": params.SortOrder,
				},
			},
		},
	}

	return query
}

// tracesFilter is the window and scope a traces query selects spans by.
func tracesFilter(params TracesRequestParams) []map[string]interface{} {
	filterConditions := []map[string]interface{}{
		{
			"range": map[string]interface{}{
				"startTime": map[string]interface{}{
					"gte": params.StartTime,
				},
			},
		},
		{
			"range": map[string]interface{}{
				"endTime": map[string]interface{}{
					"lte": params.EndTime,
				},
			},
		},
	}

	if filter := componentScopeFilter(params.ComponentUIDs, params.ReleaseLineUID, params.AllReleaseLines); filter != nil {
		filterConditions = append(filterConditions, filter)
	}

	// Add EnvironmentUID filter if present
	if params.EnvironmentUID != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"term": map[string]interface{}{
				"resource.openriti.dev/environment-uid": params.EnvironmentUID,
			},
		})
	}

	if params.ProjectUID != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"term": map[string]interface{}{
				"resource.openriti.dev/project-uid": params.ProjectUID,
			},
		})
	}

	if params.Namespace != "" {
		filterConditions = append(filterConditions, map[string]interface{}{
			"term": map[string]interface{}{
				"resource.openriti.dev/namespace": params.Namespace,
			},
		})
	}

	return filterConditions
}

// BuildTracesAggregationQuery builds an aggregation query that groups spans by traceId,
// so that the limit parameter controls the number of distinct traces returned.
func BuildTracesAggregationQuery(params TracesRequestParams) map[string]interface{} {
	sortOrder := params.SortOrder
	if sortOrder == "" {
		sortOrder = sortOrderDesc
	}

	query := map[string]interface{}{
		"size": 0,
		"query": map[string]interface{}{
			"bool": map[string]interface{}{
				"filter": tracesFilter(params),
			},
		},
		"aggs": map[string]interface{}{
			// Compared with trace_count, tells whether some traces have no root span in scope.
			"all_traces": map[string]interface{}{
				"cardinality": map[string]interface{}{
					"field": "traceId",
				},
			},
			// Count only traces with an in-window root span, matching what's returned.
			"trace_count": map[string]interface{}{
				"filter": map[string]interface{}{
					"term": map[string]interface{}{
						"parentSpanId": "",
					},
				},
				"aggs": map[string]interface{}{
					"distinct_traces": map[string]interface{}{
						"cardinality": map[string]interface{}{
							"field": "traceId",
						},
					},
				},
			},
			"traces": map[string]interface{}{
				"terms": map[string]interface{}{
					"field": "traceId",
					"size":  params.Limit,
					"order": map[string]interface{}{
						"min_start_time": sortOrder,
					},
				},
				"aggs": map[string]interface{}{
					"earliest_span": map[string]interface{}{
						"top_hits": map[string]interface{}{
							"size": 1,
							"sort": []map[string]interface{}{
								{
									"startTime": map[string]interface{}{
										"order": "asc",
									},
								},
							},
							"_source": []string{"spanId", "name", "parentSpanId", "startTime", "kind"},
						},
					},
					"root_span": map[string]interface{}{
						"filter": map[string]interface{}{
							"term": map[string]interface{}{
								"parentSpanId": "",
							},
						},
						"aggs": map[string]interface{}{
							"hit": map[string]interface{}{
								"top_hits": map[string]interface{}{
									"size":    1,
									"_source": []string{"spanId", "name", "startTime", "kind"},
								},
							},
						},
					},
					"latest_span": map[string]interface{}{
						"top_hits": map[string]interface{}{
							"size": 1,
							"sort": []map[string]interface{}{
								{
									"endTime": map[string]interface{}{
										"order": sortOrderDesc,
									},
								},
							},
							"_source": []string{"endTime"},
						},
					},
					"error_span_count": map[string]interface{}{
						"filter": map[string]interface{}{
							"term": map[string]interface{}{
								"status.code": map[string]interface{}{
									"value":            "error",
									"case_insensitive": true,
								},
							},
						},
					},
					"min_start_time": map[string]interface{}{
						"min": map[string]interface{}{
							"field": "startTime",
						},
					},
				},
			},
		},
	}

	return query
}

// BuildRootlessTracesQuery lists up to size traces in scope with the number of root spans
// each has there, those with none first. Unlike BuildTracesAggregationQuery it is not bound
// by the request's limit, so the total can cover traces beyond the page. The size bounds the
// cost: a component whose callers export no spans has only root-less traces.
func BuildRootlessTracesQuery(params TracesRequestParams, size int) map[string]interface{} {
	return map[string]interface{}{
		"size": 0,
		"query": map[string]interface{}{
			"bool": map[string]interface{}{
				"filter": tracesFilter(params),
			},
		},
		"aggs": map[string]interface{}{
			"traces": map[string]interface{}{
				"terms": map[string]interface{}{
					"field": "traceId",
					"size":  size,
					"order": map[string]interface{}{"own_root": "asc"},
				},
				"aggs": map[string]interface{}{
					"own_root": map[string]interface{}{
						"filter": map[string]interface{}{
							"term": map[string]interface{}{"parentSpanId": ""},
						},
					},
				},
			},
		},
	}
}

// BuildRootTracesQuery finds which of traceIDs have a root span (parentSpanId == "") in the
// window, emitted by any service, and returns that span only if it is in the params' scope.
//
// BuildTracesAggregationQuery scopes every span to the component, so a trace whose root
// span belongs to another service (a tracing proxy or ingress in front of the workload)
// shows no root there. This query tells that trace apart from one whose root fell outside
// the window. The ids come from the scoped query already, and a root outside the scope is
// reported by its trace id only, so none of its contents are shown.
//
// A root in scope is possible here: a trace whose spans are in several indices can look
// root-less in a terms aggregation, which cuts each shard's buckets.
func BuildRootTracesQuery(traceIDs []string, params TracesRequestParams) map[string]interface{} {
	return map[string]interface{}{
		"size": 0,
		"query": map[string]interface{}{
			"bool": map[string]interface{}{
				"filter": []map[string]interface{}{
					{"terms": map[string]interface{}{"traceId": traceIDs}},
					{"term": map[string]interface{}{"parentSpanId": ""}},
					{"range": map[string]interface{}{"startTime": map[string]interface{}{"gte": params.StartTime}}},
					{"range": map[string]interface{}{"endTime": map[string]interface{}{"lte": params.EndTime}}},
				},
			},
		},
		"aggs": map[string]interface{}{
			"traces_with_root": map[string]interface{}{
				"terms": map[string]interface{}{
					"field": "traceId",
					"size":  len(traceIDs),
				},
				"aggs": map[string]interface{}{
					"scoped_root": map[string]interface{}{
						"filter": map[string]interface{}{
							"bool": map[string]interface{}{"filter": tracesFilter(params)},
						},
						"aggs": map[string]interface{}{
							"hit": map[string]interface{}{
								"top_hits": map[string]interface{}{
									"size":    1,
									"_source": []string{"spanId", "name", "startTime", "kind"},
								},
							},
						},
					},
				},
			},
		},
	}
}

// BuildSpanDetailsQuery builds a query for retrieving a specific span by traceId and spanId.
func BuildSpanDetailsQuery(traceID string, spanID string) map[string]interface{} {
	filterConditions := []map[string]interface{}{
		{
			"term": map[string]interface{}{
				"traceId": traceID,
			},
		},
		{
			"term": map[string]interface{}{
				"spanId": spanID,
			},
		},
	}

	query := map[string]interface{}{
		"size": 1,
		"query": map[string]interface{}{
			"bool": map[string]interface{}{
				"filter": filterConditions,
			},
		},
	}

	return query
}

const (
	componentUIDAttribute            = "resource.openriti.dev/component-uid"
	releaseLineUIDAttribute          = "resource.openriti.dev/release-line-uid"
	releaseLineComponentUIDAttribute = "resource.openriti.dev/release-line-component-uid"
)

// componentScopeFilter matches spans of components by release line. The component UIDs alone keep
// their main lines' spans, those with a component UID and no release line UID. A release line's
// pods carry the component UID under another label than the main line's, so allLines matches
// either and covers every line. One release line matches on its UID alone. Returns nil without a
// component or a line.
func componentScopeFilter(componentUIDs []string, releaseLineUID string, allLines bool) map[string]interface{} {
	if releaseLineUID != "" {
		return map[string]interface{}{"term": map[string]interface{}{releaseLineUIDAttribute: releaseLineUID}}
	}
	if len(componentUIDs) == 0 {
		return nil
	}
	if allLines {
		return map[string]interface{}{
			"bool": map[string]interface{}{
				"should": []map[string]interface{}{
					{"terms": map[string]interface{}{componentUIDAttribute: componentUIDs}},
					{"terms": map[string]interface{}{releaseLineComponentUIDAttribute: componentUIDs}},
				},
				"minimum_should_match": 1,
			},
		}
	}
	return map[string]interface{}{
		"bool": map[string]interface{}{
			"filter":   []map[string]interface{}{{"terms": map[string]interface{}{componentUIDAttribute: componentUIDs}}},
			"must_not": []map[string]interface{}{{"exists": map[string]interface{}{"field": releaseLineUIDAttribute}}},
		},
	}
}
