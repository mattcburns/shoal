// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
)

func (s *Server) registerSecurityRoutes() {
	s.mux.HandleFunc("GET /v1/security/signing-key", s.handleSecuritySigningKey)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/secure-boot", s.handleJobRedfishSecureBoot)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/attest/tpm", s.handleJobAttestTPM)
	s.mux.HandleFunc("GET /v1/attest/receipts", s.handleAttestReceiptsList)
	s.mux.HandleFunc("GET /v1/attest/receipts/{id}", s.handleAttestReceiptGet)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/guest/sanitize", s.handleJobGuestSanitize)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/redfish/sanitize", s.handleJobRedfishSanitize)
	s.mux.HandleFunc("GET /v1/sanitization/certificates", s.handleSanitizeCertsList)
	s.mux.HandleFunc("GET /v1/sanitization/certificates/{id}", s.handleSanitizeCertGet)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/cc/configure", s.handleJobCCConfigure)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/cc/probe", s.handleJobCCProbe)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/cc/attest", s.handleJobCCAttest)
	s.mux.HandleFunc("POST /v1/agent/jobs/{id}/verify/confidential-compute", s.handleJobVerifyCC)
}

func (s *Server) handleSecuritySigningKey(w http.ResponseWriter, _ *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	writeJSON(w, http.StatusOK, s.primitives.ReceiptSigner().PublicKeyInfo())
}

func (s *Server) handleJobRedfishSecureBoot(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.RedfishSecureBootRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := s.primitives.RedfishSecureBoot(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleJobAttestTPM(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.AttestTPMRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
			return
		}
	}
	rec, seq, err := s.primitives.AttestTPM(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipt": rec, "latest_seq": seq})
}

func (s *Server) listAuthorizedAttestReceipts(ctx context.Context, deviceID, jobID string, limit int, cursor string) (attest.ReceiptPage, error) {
	if s.primitives == nil {
		return attest.ReceiptPage{Receipts: []attest.Receipt{}}, nil
	}
	deviceID = strings.TrimSpace(deviceID)
	jobID = strings.TrimSpace(jobID)
	if err := authorizeEventQuery(ctx, s.primitives, jobID, deviceID); err != nil {
		return attest.ReceiptPage{}, err
	}
	limit = sqlite.ClampPageLimit(limit, sqlite.DefaultPageLimit)
	out := make([]attest.Receipt, 0, limit)
	cur := strings.TrimSpace(cursor)
	next := ""
	for len(out) < limit {
		page, err := s.primitives.AttestStore().ListReceiptsPage(ctx, attest.ReceiptListQuery{
			DeviceID: deviceID,
			JobID:    jobID,
			Limit:    limit,
			Cursor:   cur,
		})
		if err != nil {
			return attest.ReceiptPage{}, err
		}
		hasMore := false
		for i, rec := range page.Receipts {
			if rec.DeviceID != "" && s.primitives.AuthorizeDevice(ctx, rec.DeviceID) != nil {
				continue
			}
			out = append(out, rec)
			if len(out) >= limit {
				for _, rem := range page.Receipts[i+1:] {
					if rem.DeviceID == "" || s.primitives.AuthorizeDevice(ctx, rem.DeviceID) == nil {
						hasMore = true
						break
					}
				}
				break
			}
		}
		if len(out) >= limit {
			if hasMore || page.NextCursor != "" {
				last := out[len(out)-1]
				tok, encErr := sqlite.EncodeCursor(sqlite.FormatTimestamp(last.IssuedAt), last.ReceiptID)
				if encErr != nil {
					return attest.ReceiptPage{}, encErr
				}
				next = tok
			}
			break
		}
		if page.NextCursor == "" {
			break
		}
		cur = page.NextCursor
	}
	return attest.ReceiptPage{Receipts: out, NextCursor: next}, nil
}

func (s *Server) listAuthorizedSanitizeCerts(ctx context.Context, deviceID, jobID string, limit int, cursor string) (sanitize.CertPage, error) {
	if s.primitives == nil {
		return sanitize.CertPage{Certificates: []sanitize.Certificate{}}, nil
	}
	deviceID = strings.TrimSpace(deviceID)
	jobID = strings.TrimSpace(jobID)
	if err := authorizeEventQuery(ctx, s.primitives, jobID, deviceID); err != nil {
		return sanitize.CertPage{}, err
	}
	limit = sqlite.ClampPageLimit(limit, sqlite.DefaultPageLimit)
	out := make([]sanitize.Certificate, 0, limit)
	cur := strings.TrimSpace(cursor)
	next := ""
	for len(out) < limit {
		page, err := s.primitives.SanitizeStore().ListPage(ctx, sanitize.CertListQuery{
			DeviceID: deviceID,
			JobID:    jobID,
			Limit:    limit,
			Cursor:   cur,
		})
		if err != nil {
			return sanitize.CertPage{}, err
		}
		hasMore := false
		for i, cert := range page.Certificates {
			if cert.Device.DeviceID != "" && s.primitives.AuthorizeDevice(ctx, cert.Device.DeviceID) != nil {
				continue
			}
			out = append(out, cert)
			if len(out) >= limit {
				for _, rem := range page.Certificates[i+1:] {
					if rem.Device.DeviceID == "" || s.primitives.AuthorizeDevice(ctx, rem.Device.DeviceID) == nil {
						hasMore = true
						break
					}
				}
				break
			}
		}
		if len(out) >= limit {
			if hasMore || page.NextCursor != "" {
				last := out[len(out)-1]
				tok, encErr := sqlite.EncodeCursor(sqlite.FormatTimestamp(last.CompletedAt), last.CertID)
				if encErr != nil {
					return sanitize.CertPage{}, encErr
				}
				next = tok
			}
			break
		}
		if page.NextCursor == "" {
			break
		}
		cur = page.NextCursor
	}
	return sanitize.CertPage{Certificates: out, NextCursor: next}, nil
}

func (s *Server) handleAttestReceiptsList(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeJSON(w, http.StatusOK, map[string]any{"receipts": []attest.Receipt{}})
		return
	}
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
	page, err := s.listAuthorizedAttestReceipts(r.Context(), r.URL.Query().Get("device_id"), r.URL.Query().Get("job_id"), limit, cursor)
	if err != nil {
		if errors.Is(err, primitives.ErrPolicyBlocked) || errors.Is(err, primitives.ErrNotFound) {
			writePrimitiveErr(w, err)
			return
		}
		if errors.Is(err, sqlite.ErrInvalidCursor) {
			writePageError(w, errInvalidCursor)
			return
		}
		writeUpstreamError(w, s.log, "list attest receipts", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipts": page.Receipts, "next_cursor": page.NextCursor})
}

func (s *Server) handleAttestReceiptGet(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeAttestError(w, attest.ErrNotFound)
		return
	}
	rec, err := s.primitives.AttestStore().GetReceipt(r.Context(), r.PathValue("id"))
	if err != nil {
		writeAttestError(w, err)
		return
	}
	if rec.DeviceID != "" {
		if err := s.primitives.AuthorizeDevice(r.Context(), rec.DeviceID); err != nil {
			writePrimitiveErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleJobGuestSanitize(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.GuestSanitizeRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
			return
		}
	}
	res, err := s.primitives.GuestSanitize(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleJobRedfishSanitize(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.RedfishSanitizeRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
			return
		}
	}
	res, err := s.primitives.RedfishSanitize(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSanitizeCertsList(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeJSON(w, http.StatusOK, map[string]any{"certificates": []sanitize.Certificate{}})
		return
	}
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
	page, err := s.listAuthorizedSanitizeCerts(r.Context(), r.URL.Query().Get("device_id"), r.URL.Query().Get("job_id"), limit, cursor)
	if err != nil {
		if errors.Is(err, primitives.ErrPolicyBlocked) || errors.Is(err, primitives.ErrNotFound) {
			writePrimitiveErr(w, err)
			return
		}
		if errors.Is(err, sqlite.ErrInvalidCursor) {
			writePageError(w, errInvalidCursor)
			return
		}
		writeUpstreamError(w, s.log, "list sanitize certificates", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"certificates": page.Certificates, "next_cursor": page.NextCursor})
}

func (s *Server) handleSanitizeCertGet(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "certificate not found", "code": "not_found"})
		return
	}
	cert, err := s.primitives.SanitizeStore().Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
		return
	}
	if cert.Device.DeviceID != "" {
		if err := s.primitives.AuthorizeDevice(r.Context(), cert.Device.DeviceID); err != nil {
			writePrimitiveErr(w, err)
			return
		}
	}
	if strings.EqualFold(r.URL.Query().Get("format"), "markdown") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		md := sanitize.RenderMarkdown(cert)
		_, _ = io.Copy(w, strings.NewReader(md))
		return
	}
	writeJSON(w, http.StatusOK, cert)
}

func (s *Server) handleJobCCConfigure(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.CCConfigureRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := s.primitives.CCConfigure(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleJobCCProbe(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req struct {
		SerialTarget string `json:"serial_target,omitempty"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	rep, seq, err := s.primitives.CCProbe(r.Context(), r.PathValue("id"), req.SerialTarget)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"report": rep, "latest_seq": seq})
}

func (s *Server) handleJobCCAttest(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.CCAttestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
		return
	}
	rec, seq, err := s.primitives.CCAttest(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipt": rec, "latest_seq": seq})
}

func (s *Server) handleJobVerifyCC(w http.ResponseWriter, r *http.Request) {
	if s.primitives == nil {
		writePrimitiveErr(w, primitives.ErrValidation)
		return
	}
	var req primitives.VerifyConfidentialComputeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON: " + err.Error(), "code": "validation_error"})
		return
	}
	res, err := s.primitives.VerifyConfidentialCompute(r.Context(), r.PathValue("id"), req)
	if err != nil {
		writePrimitiveErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeAttestError(w http.ResponseWriter, err error) {
	writeAPIError(w, nil, nil, err)
}
