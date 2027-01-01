// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func (s *Server) WithPrimitives(k *primitives.Kernel) *Server {
	s.primitives = k
	return s
}

func (s *Server) registerPrimitiveRoutes() {
	s.mux.HandleFunc("GET /v1/primitives", s.handlePrimitivesList)
	s.mux.HandleFunc("GET /v1/primitives/{name}", s.handlePrimitivesDescribe)

	s.mux.HandleFunc("GET /v1/events/since", s.handleEventsSince)
	s.mux.HandleFunc("GET /v1/events/wait", s.handleEventsWait)
	s.mux.HandleFunc("GET /v1/events/history", s.handleEventsHistory)

	s.mux.HandleFunc("GET /v1/agent/jobs", s.handleAgentJobList)
	s.mux.HandleFunc("POST /v1/agent/jobs", s.handleAgentJobStart)
	s.mux.HandleFunc("GET /v1/agent/jobs/{id}", s.handleAgentJobGet)
	s.mux.HandleFunc("GET /v1/agent/jobs/{id}/trace", s.handleAgentJobTrace)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/complete", s.handleAgentJobComplete)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/cancel", s.handleAgentJobCancel)

	s.mux.HandleFunc("PUT /v1/agent/jobs/{id}/plan", s.handleAgentPlanSet)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/plan/checkpoint", s.handleAgentPlanCheckpoint)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/plan/pause", s.handleAgentPlanPause)

	s.mux.HandleFunc("GET /v1/agent/jobs/{id}/redfish/map", s.handleAgentRedfishMap)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/request", s.handleAgentRedfishRequest)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/power", s.handleAgentRedfishPower)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/boot-override", s.handleAgentRedfishBootOverride)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/wait-task", s.handleAgentRedfishWaitTask)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/rotate-password", s.handleAgentRedfishRotatePassword)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/push-firmware", s.handleAgentRedfishPushFirmware)
	s.mux.HandleFunc("GET /v1/agent/jobs/{id}/redfish/cert", s.handleAgentRedfishCertInspect)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/cert/csr", s.handleAgentRedfishCertCSR)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/cert/install", s.handleAgentRedfishCertInstall)

	s.mux.HandleFunc("GET /v1/agent/blobs", s.handleAgentBlobList)
	s.mux.HandleFunc("POST /v1/agent/blobs/put", s.handleAgentBlobPut)
	s.mux.HandleFunc("POST /v1/agent/blobs/fetch", s.handleAgentBlobFetch)
	s.mux.HandleFunc("POST /v1/agent/blobs/pull-oci", s.handleAgentBlobPullOCI)
	s.mux.HandleFunc("GET /v1/agent/blobs/{id}/inspect-iso", s.handleAgentBlobInspectISO)
	s.mux.HandleFunc("DELETE /v1/agent/blobs/{id}", s.handleAgentBlobEvict)
	s.mux.HandleFunc("POST /v1/agent/blobs/expose", s.handleAgentBlobExpose)

	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/media/compose-iso", s.handleAgentMediaCompose)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/media/insert", s.handleAgentMediaInsert)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/media/eject", s.handleAgentMediaEject)

	s.mux.HandleFunc("GET /v1/agent/jobs/{id}/console/read", s.handleAgentConsoleRead)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/console/expect", s.handleAgentConsoleExpect)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/console/send", s.handleAgentConsoleSend)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/console/screenshot", s.handleAgentConsoleScreenshot)

	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/guest/boot-live", s.handleAgentGuestBootLive)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/guest/rpc", s.handleAgentGuestRPC)

	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/verify/bmc-hygiene", s.handleAgentVerifyHygiene)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/verify/redfish", s.handleAgentVerifyRedfish)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/verify/inband", s.handleAgentVerifyInband)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/verify/boot-evidence", s.handleAgentVerifyBoot)

	s.mux.HandleFunc("GET /v1/agent/jobs/{id}/guidance", s.handleAgentJobGuidance)
	s.mux.HandleFunc("GET /v1/agent/guidance", s.handleAgentGuidanceSearch)
	s.mux.HandleFunc("GET /v1/agent/guidance/{id}", s.handleAgentGuidanceGet)
	s.mux.HandleFunc("POST /v1/agent/guidance", s.handleAgentGuidanceSave)
	s.mux.HandleFunc("DELETE /v1/agent/guidance/{id}", s.handleAgentGuidanceDelete)
	s.mux.HandleFunc("POST /v1/agent/guidance/{id}/feedback", s.handleAgentGuidanceFeedback)
}

func (s *Server) requireKernel(w http.ResponseWriter) *primitives.Kernel {
	if s.primitives == nil {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "primitives kernel is not enabled on this server")
		return nil
	}
	return s.primitives
}

func writePrimitiveErr(w http.ResponseWriter, err error) {
	writeAPIError(w, nil, nil, err)
}

func (s *Server) handlePrimitivesList(w http.ResponseWriter, r *http.Request) {
	group := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("group")))
	all := primitives.Catalog()
	if group != "" {
		filtered := make([]primitives.PrimitiveSpec, 0, len(all))
		for _, sp := range all {
			if strings.EqualFold(sp.Group, group) {
				filtered = append(filtered, sp)
			}
		}
		all = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"primitives": all})
}

func (s *Server) handlePrimitivesDescribe(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	sp, ok := primitives.Describe(name)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown primitive " + name, "code": "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func parseCSVQuery(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(v, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) handleEventsSince(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	q := r.URL.Query()
	jobID := strings.TrimSpace(q.Get("job_id"))
	devID := strings.TrimSpace(q.Get("device_id"))
	if err := authorizeEventQuery(r.Context(), k, jobID, devID); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	afterSeq, _ := strconv.ParseUint(q.Get("after_seq"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	res, err := k.Events().Since(r.Context(), eventlog.SinceFilter{
		JobID:    jobID,
		DeviceID: devID,
		AfterSeq: afterSeq,
		Types:    parseCSVQuery(q.Get("types")),
		Limit:    limit,
	})
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	res.Events = filterAuthorizedEvents(r.Context(), k, res.Events)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEventsWait(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	q := r.URL.Query()
	jobID := strings.TrimSpace(q.Get("job_id"))
	devID := strings.TrimSpace(q.Get("device_id"))
	if err := authorizeEventQuery(r.Context(), k, jobID, devID); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	afterSeq, _ := strconv.ParseUint(q.Get("after_seq"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	timeout := 60 * time.Second
	if rawT := strings.TrimSpace(q.Get("timeout")); rawT != "" {
		if d, err := time.ParseDuration(rawT); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	res, err := k.Events().Wait(ctx, eventlog.WaitFilter{
		JobID:    jobID,
		DeviceID: devID,
		AfterSeq: afterSeq,
		Types:    parseCSVQuery(q.Get("types")),
		Until:    parseCSVQuery(q.Get("until")),
		Limit:    limit,
	})
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	res.Events = filterAuthorizedEvents(r.Context(), k, res.Events)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEventsHistory(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	q := r.URL.Query()
	jobID := strings.TrimSpace(q.Get("job_id"))
	devID := strings.TrimSpace(q.Get("device_id"))
	if err := authorizeEventQuery(r.Context(), k, jobID, devID); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	var since time.Time
	if rawS := strings.TrimSpace(q.Get("since")); rawS != "" {
		if d, err := time.ParseDuration(rawS); err == nil {
			since = time.Now().UTC().Add(-d)
		} else if t, err := time.Parse(time.RFC3339, rawS); err == nil {
			since = t.UTC()
		}
	}
	evs, err := k.Events().History(r.Context(), eventlog.HistoryFilter{
		DeviceID: devID,
		JobID:    jobID,
		Since:    since,
		Types:    parseCSVQuery(q.Get("types")),
		Limit:    limit,
	})
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	evs = filterAuthorizedEvents(r.Context(), k, evs)
	writeJSON(w, http.StatusOK, map[string]any{
		"events":     evs,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func authorizeEventQuery(ctx context.Context, k *primitives.Kernel, jobID, deviceID string) error {
	if jobID != "" {
		if err := k.AuthorizeJob(ctx, jobID); err != nil {
			return err
		}
	}
	if deviceID != "" {
		if err := k.AuthorizeDevice(ctx, deviceID); err != nil {
			return err
		}
	}
	return nil
}

func filterAuthorizedEvents(ctx context.Context, k *primitives.Kernel, events []eventlog.Event) []eventlog.Event {
	out := make([]eventlog.Event, 0, len(events))
	for _, ev := range events {
		if ev.DeviceID != "" && k.AuthorizeDevice(ctx, ev.DeviceID) != nil {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func (s *Server) handleAgentJobList(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	devID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	limit, err := parsePageLimit(r)
	if err != nil {
		writePageError(w, err)
		return
	}
	cursor, err := parseCursor(r)
	if err != nil {
		writePageError(w, err)
		return
	}
	out := make([]primitives.AgentJob, 0, limit)
	next := ""
	for len(out) < limit {
		page, err := k.ListJobsPage(primitives.JobListQuery{
			DeviceID: devID,
			Limit:    limit,
			Cursor:   cursor,
		})
		if err != nil {
			if errors.Is(err, sqlite.ErrInvalidCursor) {
				writePageError(w, errInvalidCursor)
				return
			}
			writeUpstreamError(w, s.log, "list jobs", err)
			return
		}
		hasMoreOnPage := false
		for i, j := range page.Jobs {
			if k.AuthorizeDevice(r.Context(), j.DeviceID) != nil {
				continue
			}
			out = append(out, j)
			if len(out) >= limit {
				for _, rem := range page.Jobs[i+1:] {
					if k.AuthorizeDevice(r.Context(), rem.DeviceID) == nil {
						hasMoreOnPage = true
						break
					}
				}
				break
			}
		}
		if len(out) >= limit {
			if hasMoreOnPage || page.NextCursor != "" {
				last := out[len(out)-1]
				tok, encErr := sqlite.EncodeCursor(sqlite.FormatTimestamp(last.CreatedAt), last.ID)
				if encErr != nil {
					writePrimitiveErr(w, encErr)
					return
				}
				next = tok
			} else {
				next = ""
			}
			break
		}
		if page.NextCursor == "" {
			next = ""
			break
		}
		cursor = page.NextCursor
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":        out,
		"next_cursor": next,
		"latest_seq":  k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentJobStart(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var in primitives.StartJobInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		in.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	}
	if strings.TrimSpace(in.TraceID) == "" {
		if tid, psid, ok := observability.ParseTraceparent(r.Header.Get("traceparent")); ok {
			in.TraceID = tid
			in.ParentSpanID = psid
		}
	}
	res, err := k.StartJob(r.Context(), in)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	metricJobsStarted.Add(1)
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleAgentJobGet(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	id := r.PathValue("id")
	if err := k.AuthorizeJob(r.Context(), id); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	j, err := k.GetJob(id)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleAgentJobTrace(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	jobID := r.PathValue("id")
	if err := k.AuthorizeJob(r.Context(), jobID); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	traceID, spans, err := k.JobTrace(jobID)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job_id":   jobID,
		"trace_id": traceID,
		"spans":    spans,
	})
}

func (s *Server) handleAgentJobComplete(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Summary    string `json:"summary"`
		HoldRescue bool   `json:"hold_rescue"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	j, err := k.CompleteJob(r.Context(), r.PathValue("id"), body.Summary, body.HoldRescue)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleAgentJobCancel(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	j, err := k.CancelJob(r.Context(), r.PathValue("id"), body.Reason)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	metricJobsCancel.Add(1)
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleAgentPlanSet(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Tasks     []primitives.PlanTask `json:"tasks"`
		Rationale string                `json:"rationale"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	j, err := k.SetPlan(r.Context(), r.PathValue("id"), body.Tasks, body.Rationale)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleAgentPlanCheckpoint(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		TaskID   string `json:"task_id"`
		Status   string `json:"status"`
		Evidence string `json:"evidence"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	j, err := k.CheckpointTask(r.Context(), r.PathValue("id"), body.TaskID, body.Status, body.Evidence)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleAgentPlanPause(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Prompt        string `json:"prompt"`
		DetectedState string `json:"detected_state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	j, err := k.PauseForApproval(r.Context(), r.PathValue("id"), body.Prompt, body.DetectedState)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) handleAgentRedfishMap(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	rm, err := k.RedfishMap(r.Context(), r.PathValue("id"))
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"map":        rm,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentRedfishRequest(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req redfish.RawHTTPRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	resp, seq, err := k.RedfishRequest(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"response":   resp,
		"latest_seq": seq,
	})
}

func (s *Server) handleAgentRedfishWaitTask(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		TaskURI           string `json:"task_uri"`
		BMCRebootExpected bool   `json:"bmc_reboot_expected"`
		Timeout           string `json:"timeout"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	timeout := 10 * time.Minute
	if body.Timeout != "" {
		if d, err := time.ParseDuration(body.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	taskDoc, err := k.RedfishWaitTask(ctx, r.PathValue("id"), body.TaskURI, body.BMCRebootExpected, 0)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task":       taskDoc,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentRedfishPower(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.RedfishPowerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := k.RedfishPower(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentRedfishBootOverride(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.RedfishBootOverrideRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := k.RedfishBootOverride(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentRedfishRotatePassword(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.RedfishRotatePasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := k.RedfishRotatePassword(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentRedfishCertInspect(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	res, err := k.RedfishCertInspect(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentRedfishCertCSR(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.RedfishCertCSRRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorEnvelope(w, r, http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: "invalid json: " + err.Error()})
		return
	}
	res, err := k.RedfishCertCSR(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentRedfishCertInstall(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.RedfishCertInstallRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorEnvelope(w, r, http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: "invalid json: " + err.Error()})
		return
	}
	res, err := k.RedfishCertInstall(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentRedfishPushFirmware(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		primitives.RedfishPushFirmwareRequest
		Timeout string `json:"timeout"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	timeout := 15 * time.Minute
	if body.Timeout != "" {
		if d, err := time.ParseDuration(body.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	res, err := k.RedfishPushFirmware(ctx, r.PathValue("id"), body.RedfishPushFirmwareRequest)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentBlobList(w http.ResponseWriter, _ *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"blobs":      k.Blobs().List(),
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentBlobPut(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		JobID         string `json:"job_id"`
		Filename      string `json:"filename"`
		ContentText   string `json:"content_text"`
		ContentBase64 string `json:"content_base64"`
		Secret        bool   `json:"secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	var data []byte
	if body.ContentBase64 != "" {
		b, err := base64.StdEncoding.DecodeString(body.ContentBase64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid content_base64: " + err.Error(), "code": "validation_error"})
			return
		}
		data = b
	} else {
		data = []byte(body.ContentText)
	}
	meta, err := k.BlobPut(r.Context(), body.JobID, body.Filename, data, body.Secret)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"blob":       meta,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentBlobFetch(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		JobID          string `json:"job_id"`
		Source         string `json:"source"`
		ExpectedSHA256 string `json:"sha256"`
		Filename       string `json:"filename"`
		Passthrough    bool   `json:"passthrough"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	meta, err := k.BlobFetchWithOptions(r.Context(), blobstore.FetchRequest{
		JobID:          body.JobID,
		Source:         body.Source,
		ExpectedSHA256: body.ExpectedSHA256,
		Filename:       body.Filename,
		Passthrough:    body.Passthrough,
	})
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"blob":       meta,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentBlobPullOCI(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		JobID    string `json:"job_id"`
		ImageRef string `json:"image_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	meta, err := k.BlobPullOCI(r.Context(), body.JobID, body.ImageRef)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"blob":       meta,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentBlobInspectISO(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	blobID := r.PathValue("id")
	readPath := r.URL.Query().Get("read_path")
	idx, content, err := k.BlobInspectISO(blobID, readPath)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	resp := map[string]any{
		"index":      idx,
		"latest_seq": k.Events().LatestSeq(),
	}
	if readPath != "" {
		resp["file_content"] = content
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAgentBlobEvict(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	if err := k.BlobEvict(r.PathValue("id")); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"evicted": r.PathValue("id")})
}

func (s *Server) handleAgentBlobExpose(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		JobID    string `json:"job_id"`
		BlobID   string `json:"blob_id"`
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	if err := k.AuthorizeJob(r.Context(), body.JobID); err != nil {
		writePrimitiveErr(w, err)
		return
	}
	bmcURL, exp, err := k.BlobExpose(r.Context(), body.JobID, body.BlobID, body.Filename)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bmc_url":    bmcURL,
		"exposure":   exp,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentMediaCompose(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.ComposeISORequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	req.JobID = r.PathValue("id")
	res, err := k.ComposeISO(r.Context(), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleAgentMediaInsert(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		URL      string `json:"url"`
		BootOnce bool   `json:"boot_once"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	seq, err := k.MediaInsert(r.Context(), r.PathValue("id"), body.URL, body.BootOnce)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "latest_seq": seq})
}

func (s *Server) handleAgentMediaEject(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	seq, err := k.MediaEject(r.Context(), r.PathValue("id"))
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "latest_seq": seq})
}

func (s *Server) handleAgentConsoleRead(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	q := r.URL.Query()
	sinceOff, _ := strconv.Atoi(q.Get("since_offset"))
	tailLines, _ := strconv.Atoi(q.Get("tail"))
	res, err := k.ConsoleRead(r.Context(), r.PathValue("id"), sinceOff, tailLines, q.Get("serial_target"))
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentConsoleExpect(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Patterns      []string `json:"patterns"`
		ErrorPatterns []string `json:"error_patterns"`
		StallTimeout  string   `json:"stall_timeout"`
		Timeout       string   `json:"timeout"`
		SerialTarget  string   `json:"serial_target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	var stallDur time.Duration
	if body.StallTimeout != "" {
		stallDur, _ = time.ParseDuration(body.StallTimeout)
	}
	timeout := 5 * time.Minute
	if body.Timeout != "" {
		if d, err := time.ParseDuration(body.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	res, err := k.ConsoleExpect(ctx, r.PathValue("id"), body.Patterns, body.ErrorPatterns, stallDur, body.SerialTarget)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentConsoleSend(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Text         string `json:"text"`
		Key          string `json:"key"`
		SerialTarget string `json:"serial_target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	n, seq, err := k.ConsoleSend(r.Context(), r.PathValue("id"), body.Text, body.Key, body.SerialTarget)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bytes_written": n, "latest_seq": seq})
}

func (s *Server) handleAgentConsoleScreenshot(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Kind   string `json:"kind"`
		Inline bool   `json:"inline"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	qInline := r.URL.Query().Get("inline")
	inline := body.Inline || strings.EqualFold(qInline, "true") || qInline == "1"
	res, err := k.ConsoleScreenshot(r.Context(), r.PathValue("id"), redfish.ScreenshotKind(body.Kind), inline)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentGuestBootLive(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var req primitives.GuestBootLiveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	req.JobID = r.PathValue("id")
	timeout := 5 * time.Minute
	if req.TimeoutStr != "" {
		if d, err := time.ParseDuration(req.TimeoutStr); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	res, err := k.GuestBootLive(ctx, req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAgentGuestRPC(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Request       agent.GuestRPCRequest `json:"request"`
		FirmwareFlash bool                  `json:"firmware_flash"`
		SerialTarget  string                `json:"serial_target"`
		Timeout       string                `json:"timeout"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	timeout := 15 * time.Minute
	if body.Timeout != "" {
		if d, err := time.ParseDuration(body.Timeout); err == nil && d > 0 {
			timeout = d
		}
	} else if body.Request.Timeout != "" {
		if d, err := time.ParseDuration(body.Request.Timeout); err == nil && d > 0 {
			timeout = d
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	resp, seq, err := k.CallGuestRPC(ctx, r.PathValue("id"), body.Request, body.FirmwareFlash, body.SerialTarget)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"response":   resp,
		"latest_seq": seq,
	})
}

func (s *Server) handleAgentVerifyHygiene(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	a, err := k.VerifyBMCHygiene(r.Context(), r.PathValue("id"))
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assertion": a, "latest_seq": k.Events().LatestSeq()})
}

func (s *Server) handleAgentVerifyRedfish(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Path         string            `json:"path"`
		Expectations map[string]string `json:"expectations"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	a, err := k.VerifyRedfish(r.Context(), r.PathValue("id"), body.Path, body.Expectations)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assertion": a, "latest_seq": k.Events().LatestSeq()})
}

func (s *Server) handleAgentVerifyInband(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Checks       []agent.InbandCheckSpec `json:"checks"`
		SerialTarget string                  `json:"serial_target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	a, err := k.VerifyInband(r.Context(), r.PathValue("id"), body.Checks, body.SerialTarget)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assertion": a, "latest_seq": k.Events().LatestSeq()})
}

func (s *Server) handleAgentVerifyBoot(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		Scheme     string         `json:"scheme"`
		SOLPattern string         `json:"sol_pattern"`
		Params     map[string]any `json:"params"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	a, err := k.VerifyBootEvidence(r.Context(), r.PathValue("id"), body.Scheme, body.SOLPattern, body.Params)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assertion": a, "latest_seq": k.Events().LatestSeq()})
}

func (s *Server) handleAgentJobGuidance(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	j, err := k.GetJob(r.PathValue("id"))
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	matches := k.Guidance().Match(j.FingerprintTags, j.Intent, 10)
	writeJSON(w, http.StatusOK, map[string]any{
		"guidance":   matches,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentGuidanceSearch(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	q := r.URL.Query()
	incOutdated := strings.EqualFold(q.Get("include_outdated"), "true")
	limit, _ := strconv.Atoi(q.Get("limit"))
	hits := k.Guidance().Search(q.Get("q"), parseCSVQuery(q.Get("tags")), incOutdated, limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"guidance":   hits,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentGuidanceGet(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	e, ok := k.Guidance().Get(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "guidance entry not found", "code": "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) handleAgentGuidanceSave(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		JobID string   `json:"job_id"`
		ID    string   `json:"id"`
		Kind  string   `json:"kind"`
		Title string   `json:"title"`
		Tags  []string `json:"tags"`
		Body  string   `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	saved, err := k.SaveGuidance(r.Context(), body.JobID, guidance.Entry{
		ID:    body.ID,
		Kind:  body.Kind,
		Title: body.Title,
		Tags:  body.Tags,
		Body:  body.Body,
	})
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"entry":      saved,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentGuidanceFeedback(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	var body struct {
		JobID   string `json:"job_id"`
		Outcome string `json:"outcome"`
		Note    string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json: " + err.Error(), "code": "validation_error"})
		return
	}
	updated, err := k.Guidance().Feedback(r.PathValue("id"), body.JobID, body.Outcome, body.Note)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entry":      updated,
		"latest_seq": k.Events().LatestSeq(),
	})
}

func (s *Server) handleAgentGuidanceDelete(w http.ResponseWriter, r *http.Request) {
	k := s.requireKernel(w)
	if k == nil {
		return
	}
	id := r.PathValue("id")
	if err := k.Guidance().Delete(id); err != nil {
		switch {
		case errors.Is(err, guidance.ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
		case errors.Is(err, guidance.ErrBundleReadOnly):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "conflict"})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"id":      strings.ToLower(strings.TrimSpace(id)),
	})
}
