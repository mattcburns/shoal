// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
)

type ParamSpec struct {
	Name        string
	Description string
	Required    bool
	SchemaType  string
}

type OperationSpec struct {
	Method       string
	Path         string
	OperationID  string
	Summary      string
	Tags         []string
	PathParams   []ParamSpec
	QueryParams  []ParamSpec
	RequestType  any
	ResponseType any
	ContentType  string
	StatusCode   int
	ErrorCodes   []int
	Permission   string
	Capability   string
	Primitive    string
	Group        string
	CLI          string
	Actionless   bool
	Public       bool
}

var (
	openAPIOnce    sync.Once
	openAPIBytes   []byte
	openAPIETag    string
	openAPIErr     error
	pathParamRegex = regexp.MustCompile(`\{([^}]+)\}`)
)

func BuildOpenAPISpec() ([]byte, error) {
	sb := newSchemaBuilder()
	paths := make(map[string]map[string]any)
	ops := openAPIOperations()
	for _, op := range ops {
		method := strings.ToLower(op.Method)
		pathItem := paths[op.Path]
		if pathItem == nil {
			pathItem = make(map[string]any)
			paths[op.Path] = pathItem
		}

		params := make([]any, 0, len(op.PathParams)+len(op.QueryParams))
		seenPath := make(map[string]bool)
		for _, pp := range op.PathParams {
			seenPath[pp.Name] = true
			typ := pp.SchemaType
			if typ == "" {
				typ = "string"
			}
			params = append(params, map[string]any{
				"name":        pp.Name,
				"in":          "path",
				"required":    true,
				"description": pp.Description,
				"schema":      map[string]any{"type": typ},
			})
		}
		for _, m := range pathParamRegex.FindAllStringSubmatch(op.Path, -1) {
			name := m[1]
			if !seenPath[name] {
				params = append(params, map[string]any{
					"name":     name,
					"in":       "path",
					"required": true,
					"schema":   map[string]any{"type": "string"},
				})
			}
		}
		for _, qp := range op.QueryParams {
			typ := qp.SchemaType
			if typ == "" {
				typ = "string"
			}
			params = append(params, map[string]any{
				"name":        qp.Name,
				"in":          "query",
				"required":    qp.Required,
				"description": qp.Description,
				"schema":      map[string]any{"type": typ},
			})
		}

		status := op.StatusCode
		if status == 0 {
			status = http.StatusOK
		}
		ct := op.ContentType
		if ct == "" {
			ct = "application/json"
		}
		respSchema := map[string]any{"type": "object"}
		if op.ResponseType != nil {
			respSchema = sb.schemaFor(op.ResponseType)
		} else if ct != "application/json" {
			respSchema = map[string]any{"type": "string"}
		}

		responses := map[string]any{
			fmt.Sprintf("%d", status): map[string]any{
				"description": http.StatusText(status),
				"content": map[string]any{
					ct: map[string]any{"schema": respSchema},
				},
			},
		}
		errCodes := op.ErrorCodes
		if len(errCodes) == 0 {
			errCodes = defaultErrorCodes(op)
		}
		for _, code := range errCodes {
			responses[fmt.Sprintf("%d", code)] = map[string]any{
				"description": http.StatusText(code),
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": map[string]any{"$ref": "#/components/schemas/ErrorEnvelope"},
					},
				},
			}
		}

		entry := map[string]any{
			"operationId": op.OperationID,
			"summary":     op.Summary,
			"tags":        op.Tags,
			"responses":   responses,
		}
		if len(params) > 0 {
			entry["parameters"] = params
		}
		if op.RequestType != nil {
			entry["requestBody"] = map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": sb.schemaFor(op.RequestType),
					},
				},
			}
		} else if !op.Actionless && isMutatingMethod(op.Method) {
			entry["requestBody"] = map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": map[string]any{"type": "object"},
					},
				},
			}
		}
		if !op.Public {
			entry["security"] = []any{map[string]any{"BearerAuth": []any{}}}
		}
		perm := op.Permission
		if perm == "" && !op.Public {
			perm = requiredPermission(op.Method, strings.ReplaceAll(strings.ReplaceAll(op.Path, "{", "x"), "}", "x"))
		}
		if perm != "" {
			entry["x-shoal-permission"] = perm
		}
		if op.Capability != "" {
			entry["x-shoal-capability"] = op.Capability
		}
		if op.Primitive != "" {
			entry["x-shoal-primitive"] = op.Primitive
		}
		pathItem[method] = entry
	}

	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Shoal API",
			"version":     "1.0.0",
			"description": "Bare-metal lifecycle capability kernel REST API.",
		},
		"paths": paths,
		"components": map[string]any{
			"schemas": sb.schemas,
			"securitySchemes": map[string]any{
				"BearerAuth": map[string]any{
					"type":   "http",
					"scheme": "bearer",
				},
			},
		},
	}

	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("openapi: marshal: %w", err)
	}
	return append(raw, '\n'), nil
}

func defaultErrorCodes(op OperationSpec) []int {
	if op.Public {
		return []int{http.StatusBadRequest}
	}
	codes := []int{http.StatusUnauthorized, http.StatusForbidden}
	if strings.Contains(op.Path, "{") {
		codes = append(codes, http.StatusNotFound)
	}
	if isMutatingMethod(op.Method) {
		codes = append([]int{http.StatusBadRequest}, codes...)
	}
	return codes
}

func isMutatingMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		return true
	default:
		return false
	}
}

func cachedOpenAPISpec() (raw []byte, etag string, err error) {
	openAPIOnce.Do(func() {
		raw, err := BuildOpenAPISpec()
		if err != nil {
			openAPIErr = err
			return
		}
		sum := sha256.Sum256(raw)
		openAPIBytes = raw
		openAPIETag = `W/"` + hex.EncodeToString(sum[:8]) + `"`
	})
	return openAPIBytes, openAPIETag, openAPIErr
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	raw, etag, err := cachedOpenAPISpec()
	if err != nil {
		writeAPIError(w, r, s.log, err)
		return
	}
	if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/openapi+json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func ValidateOpenAPI(doc []byte) error {
	var parsed map[string]any
	if err := json.Unmarshal(doc, &parsed); err != nil {
		return fmt.Errorf("openapi: invalid JSON: %w", err)
	}
	if parsed["openapi"] != "3.1.0" {
		return fmt.Errorf("openapi: expected version 3.1.0, got %v", parsed["openapi"])
	}
	info, _ := parsed["info"].(map[string]any)
	if info == nil || strings.TrimSpace(fmt.Sprint(info["title"])) == "" || strings.TrimSpace(fmt.Sprint(info["version"])) == "" {
		return fmt.Errorf("openapi: info.title and info.version are required")
	}
	components, _ := parsed["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	paths, _ := parsed["paths"].(map[string]any)
	if len(paths) == 0 {
		return fmt.Errorf("openapi: paths must not be empty")
	}

	seenOps := make(map[string]bool)
	for p, rawItem := range paths {
		item, ok := rawItem.(map[string]any)
		if !ok {
			return fmt.Errorf("openapi: path %s must be an object", p)
		}
		pathParams := make([]string, 0)
		for _, m := range pathParamRegex.FindAllStringSubmatch(p, -1) {
			pathParams = append(pathParams, m[1])
		}
		for method, rawOp := range item {
			op, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			opID, _ := op["operationId"].(string)
			if strings.TrimSpace(opID) == "" {
				return fmt.Errorf("openapi: %s %s missing operationId", strings.ToUpper(method), p)
			}
			if seenOps[opID] {
				return fmt.Errorf("openapi: duplicate operationId %q", opID)
			}
			seenOps[opID] = true
			if summary, _ := op["summary"].(string); strings.TrimSpace(summary) == "" {
				return fmt.Errorf("openapi: %s %s missing summary", strings.ToUpper(method), p)
			}
			tags, _ := op["tags"].([]any)
			if len(tags) == 0 {
				return fmt.Errorf("openapi: %s %s missing tags", strings.ToUpper(method), p)
			}
			declaredPath := make(map[string]bool)
			if rawParams, ok := op["parameters"].([]any); ok {
				for _, rp := range rawParams {
					pm, _ := rp.(map[string]any)
					if pm["in"] == "path" {
						name, _ := pm["name"].(string)
						req, _ := pm["required"].(bool)
						if !req {
							return fmt.Errorf("openapi: %s %s path param %q must be required", strings.ToUpper(method), p, name)
						}
						declaredPath[name] = true
					}
				}
			}
			for _, pp := range pathParams {
				if !declaredPath[pp] {
					return fmt.Errorf("openapi: %s %s missing path parameter declaration %q", strings.ToUpper(method), p, pp)
				}
			}
			responses, _ := op["responses"].(map[string]any)
			has2xx := false
			for code := range responses {
				if len(code) == 3 && code[0] == '2' {
					has2xx = true
					break
				}
			}
			if !has2xx {
				return fmt.Errorf("openapi: %s %s missing 2xx response", strings.ToUpper(method), p)
			}
		}
	}

	var refs []string
	collectRefs(parsed, &refs)
	slices.Sort(refs)
	refs = slices.Compact(refs)
	for _, ref := range refs {
		if after, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
			if _, exists := schemas[after]; !exists {
				return fmt.Errorf("openapi: dangling $ref %q", ref)
			}
		}
	}
	return nil
}

func collectRefs(v any, out *[]string) {
	switch cur := v.(type) {
	case map[string]any:
		if ref, ok := cur["$ref"].(string); ok {
			*out = append(*out, ref)
		}
		for _, val := range cur {
			collectRefs(val, out)
		}
	case []any:
		for _, val := range cur {
			collectRefs(val, out)
		}
	}
}
