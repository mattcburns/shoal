// SPDX-License-Identifier: AGPL-3.0-or-later

package profiles

import "strings"

type TemplateVars struct {
	System    string
	SystemID  string
	Manager   string
	ManagerID string
	Drive     string
}

func ExpandPath(tpl string, vars TemplateVars) (expanded string, ok bool) {
	if !isValidTemplatePath(tpl) {
		return "", false
	}
	values := map[string]string{
		"system":     strings.TrimSuffix(strings.TrimSpace(vars.System), "/"),
		"system_id":  strings.TrimSpace(vars.SystemID),
		"manager":    strings.TrimSuffix(strings.TrimSpace(vars.Manager), "/"),
		"manager_id": strings.TrimSpace(vars.ManagerID),
		"drive":      strings.TrimSuffix(strings.TrimSpace(vars.Drive), "/"),
	}
	var b strings.Builder
	rest := tpl
	for {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:open])
		closeIdx := strings.IndexByte(rest[open+1:], '}')
		if closeIdx < 0 {
			return "", false
		}
		name := rest[open+1 : open+1+closeIdx]
		val := values[name]
		if val == "" || strings.Contains(val, "..") || strings.Contains(val, "://") {
			return "", false
		}
		b.WriteString(val)
		rest = rest[open+1+closeIdx+1:]
	}
	out := b.String()
	if !strings.HasPrefix(out, "/") || strings.Contains(out, "..") || strings.Contains(out, "://") {
		return "", false
	}
	return out, true
}
