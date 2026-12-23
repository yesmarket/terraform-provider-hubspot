// Copyright (c) terraform-provider-hubspot authors
// SPDX-License-Identifier: MPL-2.0

package provider_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
)

// fakeWorkflowsV2 mimics what the real Automation Workflows API
// (2027-03-beta) was observed to do on a sandbox portal: actions come back
// sorted by id, publishing is a separate async call that leaves
// revisionNumber alone, PUT bumps revisionNumber and keeps the published
// state, and archiving needs its own permission.
type fakeWorkflowsV2 struct {
	flows         map[string]map[string]any
	nextID        int
	denyArchive   bool
	failPublish   bool
	publishCalls  []string
	taskResult    map[string]string
	pendingChecks int // status reads that still answer PROCESSING
}

func (f *fakeHubSpot) workflowsV2Route(w http.ResponseWriter, r *http.Request, rest []string) {
	wf := &f.wfv2
	if wf.flows == nil {
		wf.flows, wf.taskResult = map[string]map[string]any{}, map[string]string{}
	}
	var body map[string]any
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeHubSpotError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
			return
		}
	}

	switch {
	case len(rest) == 0 && r.Method == http.MethodPost:
		wf.nextID++
		id := strconv.Itoa(9000 + wf.nextID)
		body["id"], body["revisionNumber"], body["published"], body["archived"] = id, 1, false, false
		body["createdAt"], body["updatedAt"] = "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"
		body["nextAvailableActionId"] = "99"
		sortActionsByID(body)
		wf.flows[id] = body
		writeJSON(w, http.StatusOK, body)

	case len(rest) == 2 && rest[0] == "publish" && rest[1] == "async" && r.Method == http.MethodPost:
		id, _ := body["flowId"].(string)
		kind, _ := body["requestType"].(string)
		flow, ok := wf.flows[id]
		if !ok {
			writeHubSpotError(w, http.StatusNotFound, "OBJECT_NOT_FOUND", "no such workflow")
			return
		}
		if wf.failPublish {
			writeHubSpotError(w, http.StatusBadRequest, "VALIDATION_ERROR", "VALIDATION_FAILED")
			return
		}
		wf.publishCalls = append(wf.publishCalls, kind)
		flow["published"] = kind == "PUBLISH"
		wf.taskResult[id] = map[string]string{"PUBLISH": "PUBLISHED", "UNPUBLISH": "UNPUBLISHED"}[kind]
		writeJSON(w, http.StatusAccepted, map[string]any{"id": id})

	case len(rest) == 5 && rest[0] == "publish" && rest[4] == "status":
		if wf.pendingChecks > 0 {
			wf.pendingChecks--
			writeJSON(w, http.StatusOK, map[string]any{"status": "PROCESSING", "result": "IN_PROGRESS"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "COMPLETE", "result": wf.taskResult[rest[3]]})

	case len(rest) == 1:
		flow, ok := wf.flows[rest[0]]
		if !ok {
			writeHubSpotError(w, http.StatusNotFound, "OBJECT_NOT_FOUND", "no such workflow")
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, flow)
		case http.MethodPut:
			if body["archived"] == true && wf.denyArchive {
				writeHubSpotError(w, http.StatusForbidden, "MISSING_PERMISSIONS", "Missing permissions to archive a workflow")
				return
			}
			rev, _ := flow["revisionNumber"].(int)
			for _, k := range []string{"id", "published", "createdAt", "nextAvailableActionId"} {
				body[k] = flow[k]
			}
			body["revisionNumber"], body["updatedAt"] = rev+1, "2026-01-02T00:00:00Z"
			sortActionsByID(body)
			wf.flows[rest[0]] = body
			writeJSON(w, http.StatusOK, body)
		default:
			writeHubSpotError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.Method)
		}

	default:
		writeHubSpotError(w, http.StatusNotFound, "OBJECT_NOT_FOUND", "unhandled route "+r.Method+" "+r.URL.Path)
	}
}

func sortActionsByID(flow map[string]any) {
	actions, _ := flow["actions"].([]any)
	slices.SortStableFunc(actions, func(a, b any) int {
		id := func(v any) int {
			m, _ := v.(map[string]any)
			s, _ := m["id"].(string)
			n, _ := strconv.Atoi(s)
			return n
		}
		return id(a) - id(b)
	})
}

// workflowV2 returns a snapshot of one stored workflow (nil when absent).
func (f *fakeHubSpot) workflowV2(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wfv2.flows[id]
}

func (f *fakeHubSpot) setWorkflowsV2(mutate func(*fakeWorkflowsV2)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	mutate(&f.wfv2)
}
