// SPDX-License-Identifier: AGPL-3.0-or-later

package redact

import (
	"log/slog"
	"net/url"
	"regexp"
	"strings"
)

var (
	secretValueRe = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|authorization|psid)\s*[:=]\s*\S+|shoal_ak_[A-Za-z0-9_-]+|gtok_[A-Za-z0-9_-]+|gsess_[A-Za-z0-9_-]+`)
	embeddedURLRe = regexp.MustCompile(`https?://[^\s"'<>]+`)
)

func URL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		return raw
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return raw
	}
	changed := false
	if u.User != nil {
		u.User = url.User("[REDACTED]")
		changed = true
	}
	if u.RawQuery != "" {
		u.RawQuery = "REDACTED"
		changed = true
	}
	if !changed {
		return raw
	}
	return u.String()
}

func Text(s string) string {
	if s == "" {
		return s
	}
	out := embeddedURLRe.ReplaceAllStringFunc(s, URL)
	return secretValueRe.ReplaceAllString(out, "[REDACTED]")
}

var sensitiveKeys = map[string]struct{}{
	"password":      {},
	"passwd":        {},
	"secret":        {},
	"token":         {},
	"authorization": {},
	"api_key":       {},
	"apikey":        {},
	"bmc_password":  {},
	"bmcpassword":   {},
	"access_token":  {},
	"refresh_token": {},
	"private_key":   {},
	"client_secret": {},
}

func IsSensitiveKey(key string) bool {
	n := normalizeKey(key)
	if _, ok := sensitiveKeys[n]; ok {
		return true
	}
	for sk := range sensitiveKeys {
		if strings.HasSuffix(n, "_"+sk) || strings.HasSuffix(n, sk) && len(n) > len(sk) {
			if strings.HasSuffix(n, "_"+sk) {
				return true
			}
		}
	}
	if strings.Contains(n, "password") || strings.Contains(n, "passwd") {
		return true
	}
	if strings.Contains(n, "secret") || strings.Contains(n, "api_key") {
		return true
	}
	if n == "authorization" || strings.HasSuffix(n, "_token") || strings.HasSuffix(n, "token") && strings.Contains(n, "token") {
		if n == "token" || strings.HasSuffix(n, "_token") {
			return true
		}
	}
	return false
}

func normalizeKey(key string) string {
	k := strings.ToLower(strings.TrimSpace(key))
	k = strings.ReplaceAll(k, "-", "_")
	k = strings.ReplaceAll(k, " ", "_")
	return k
}

func Map(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if IsSensitiveKey(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = redactValue(v)
	}
	return out
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return Map(t)
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if IsSensitiveKey(k) {
				out[k] = "[REDACTED]"
			} else {
				out[k] = val
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, el := range t {
			out[i] = redactValue(el)
		}
		return out
	default:
		return v
	}
}

func ContainsSensitiveKey(m map[string]any) bool {
	if m == nil {
		return false
	}
	for k, v := range m {
		if IsSensitiveKey(k) {
			if s, ok := v.(string); !ok || s != "[REDACTED]" {
				return true
			}
		}
		switch t := v.(type) {
		case map[string]any:
			if ContainsSensitiveKey(t) {
				return true
			}
		case []any:
			for _, el := range t {
				if nested, ok := el.(map[string]any); ok && ContainsSensitiveKey(nested) {
					return true
				}
			}
		}
	}
	return false
}

func ReplaceAttr(_ []string, a slog.Attr) slog.Attr {
	if IsSensitiveKey(a.Key) {
		return slog.String(a.Key, "[REDACTED]")
	}
	if a.Value.Kind() == slog.KindGroup {
		attrs := a.Value.Group()
		redacted := make([]any, 0, len(attrs)*2)
		for _, ga := range attrs {
			ra := ReplaceAttr(nil, ga)
			redacted = append(redacted, ra.Key, ra.Value.Any())
		}
		return slog.Group(a.Key, redacted...)
	}
	return a
}
