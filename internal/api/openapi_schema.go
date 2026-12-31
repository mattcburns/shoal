// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"maps"
	"path"
	"reflect"
	"sort"
	"strings"
	"time"
)

type schemaBuilder struct {
	schemas    map[string]map[string]any
	typeNames  map[reflect.Type]string
	nameOwners map[string]reflect.Type
	inProgress map[reflect.Type]bool
}

func newSchemaBuilder() *schemaBuilder {
	sb := &schemaBuilder{
		schemas:    make(map[string]map[string]any),
		typeNames:  make(map[reflect.Type]string),
		nameOwners: make(map[string]reflect.Type),
		inProgress: make(map[reflect.Type]bool),
	}
	sb.schemaForType(reflect.TypeFor[ErrorEnvelope]())
	sb.schemaForType(reflect.TypeFor[pageMeta]())
	return sb
}

type pageMeta struct {
	NextCursor string `json:"next_cursor,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

var (
	timeType       = reflect.TypeFor[time.Time]()
	rawMessageType = reflect.TypeFor[json.RawMessage]()
)

func (sb *schemaBuilder) schemaFor(v any) map[string]any {
	if v == nil {
		return map[string]any{"type": "object"}
	}
	t := reflect.TypeOf(v)
	return sb.schemaForType(t)
}

func (sb *schemaBuilder) schemaName(t reflect.Type) string {
	if existing, ok := sb.typeNames[t]; ok {
		return existing
	}
	base := t.Name()
	if owner, taken := sb.nameOwners[base]; taken && owner != t {
		pkg := path.Base(t.PkgPath())
		base = pkg + "_" + base
	}
	sb.typeNames[t] = base
	sb.nameOwners[base] = t
	return base
}

func (sb *schemaBuilder) schemaForType(t reflect.Type) map[string]any {
	if t.Kind() == reflect.Pointer {
		inner := sb.schemaForType(t.Elem())
		if typ, ok := inner["type"].(string); ok && len(inner) == 1 {
			return map[string]any{"type": []string{typ, "null"}}
		}
		if typ, ok := inner["type"].(string); ok {
			out := make(map[string]any, len(inner))
			maps.Copy(out, inner)
			out["type"] = []string{typ, "null"}
			return out
		}
		return map[string]any{"anyOf": []any{inner, map[string]any{"type": "null"}}}
	}

	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t == rawMessageType {
		return map[string]any{}
	}

	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Interface:
		return map[string]any{}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 && t.Elem().Name() == "byte" {
			return map[string]any{"type": "string", "format": "byte"}
		}
		return map[string]any{
			"type":  "array",
			"items": sb.schemaForType(t.Elem()),
		}
	case reflect.Map:
		return map[string]any{
			"type":                 "object",
			"additionalProperties": sb.schemaForType(t.Elem()),
		}
	case reflect.Struct:
		if t.Name() == "" {
			return sb.buildStructObject(t)
		}
		name := sb.schemaName(t)
		if _, exists := sb.schemas[name]; !exists && !sb.inProgress[t] {
			sb.inProgress[t] = true
			sb.schemas[name] = sb.buildStructObject(t)
			delete(sb.inProgress, t)
		}
		return map[string]any{"$ref": "#/components/schemas/" + name}
	default:
		return map[string]any{}
	}
}

func (sb *schemaBuilder) buildStructObject(t reflect.Type) map[string]any {
	props := make(map[string]any)
	required := make([]string, 0)
	sb.collectStructFields(t, props, &required)
	sort.Strings(required)
	out := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func (sb *schemaBuilder) collectStructFields(t reflect.Type, props map[string]any, required *[]string) {
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts := parseJSONTag(tag)
		if f.Anonymous && name == "" {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && ft != timeType {
				sb.collectStructFields(ft, props, required)
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		props[name] = sb.schemaForType(f.Type)
		if !opts.optional && f.Type.Kind() != reflect.Pointer {
			*required = append(*required, name)
		}
	}
}

type jsonTagOpts struct {
	optional bool
}

func parseJSONTag(tag string) (name string, opts jsonTagOpts) {
	if tag == "" {
		return "", jsonTagOpts{}
	}
	parts := strings.Split(tag, ",")
	name = parts[0]
	for _, p := range parts[1:] {
		if p == "omitempty" || p == "omitzero" {
			opts.optional = true
		}
	}
	return name, opts
}
