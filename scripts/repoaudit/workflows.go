// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

type workflowStep struct {
	uses     string
	usesLine int
	with     map[string]string
}

type workflowJob struct {
	id                  string
	permissions         map[string]string
	permissionsAllWrite bool
	steps               []workflowStep
}

func auditWorkflows(osRoot *os.Root) ([]violation, error) {
	entries, err := fs.ReadDir(osRoot.FS(), ".github/workflows")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var violations []violation
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
			continue
		}
		rel := ".github/workflows/" + name
		src, readErr := osRoot.ReadFile(rel)
		if readErr != nil {
			return nil, readErr
		}
		violations = append(violations, auditWorkflowFile(rel, src)...)
	}
	return violations, nil
}

func auditWorkflowFile(rel string, src []byte) []violation {
	lines := strings.Split(string(src), "\n")
	var violations []violation

	var (
		topSection           string
		inTopPermissions     bool
		jobsChildIndent      = -1
		curJob               *workflowJob
		inJobPermissions     bool
		jobPermissionsIndent = -1
		inSteps              bool
		stepsIndent          = -1
		curStep              *workflowStep
		inWith               bool
		withIndent           = -1
	)

	flushStep := func() {
		if curStep != nil && curJob != nil {
			curJob.steps = append(curJob.steps, *curStep)
		}
		curStep = nil
		inWith = false
		withIndent = -1
	}

	flushJob := func() {
		flushStep()
		if curJob != nil {
			violations = append(violations, validateWorkflowJob(rel, *curJob)...)
		}
		curJob = nil
		inJobPermissions = false
		jobPermissionsIndent = -1
		inSteps = false
		stepsIndent = -1
	}

	for i, raw := range lines {
		lineNum := i + 1
		cleaned := stripYAMLComment(strings.TrimSuffix(raw, "\r"))
		trimmed := strings.TrimSpace(cleaned)
		if trimmed == "" || trimmed == "---" || trimmed == "..." {
			continue
		}
		indent := leadingSpaces(cleaned)

		if indent == 0 {
			flushJob()
			inTopPermissions = false
			key, val, ok := splitYAMLKeyValue(trimmed)
			if !ok {
				topSection = ""
				continue
			}
			topSection = key
			switch key {
			case "permissions":
				switch val {
				case "write-all":
					violations = append(violations, violation{
						file:   rel,
						line:   lineNum,
						col:    1,
						reason: "top-level permissions must not grant write-all",
					})
				case "":
					inTopPermissions = true
				}
			case "jobs":
				jobsChildIndent = -1
			}
			continue
		}

		if inTopPermissions && topSection == "permissions" {
			key, val, ok := splitYAMLKeyValue(trimmed)
			if ok && isWritePermission(val) {
				violations = append(violations, violation{
					file:   rel,
					line:   lineNum,
					col:    indent + 1,
					reason: fmt.Sprintf("top-level permissions must not grant %s: %s", key, val),
				})
			}
			continue
		}

		if topSection != "jobs" {
			continue
		}

		if jobsChildIndent == -1 {
			jobsChildIndent = indent
		}
		if indent == jobsChildIndent {
			flushJob()
			key, _, ok := splitYAMLKeyValue(trimmed)
			if ok {
				curJob = &workflowJob{
					id:          key,
					permissions: make(map[string]string),
				}
			}
			continue
		}
		if curJob == nil || indent < jobsChildIndent {
			continue
		}

		if inJobPermissions {
			if indent > jobPermissionsIndent {
				key, val, ok := splitYAMLKeyValue(trimmed)
				if ok {
					curJob.permissions[key] = unquoteYAML(val)
				}
				continue
			}
			inJobPermissions = false
			jobPermissionsIndent = -1
		}

		if inSteps {
			if indent <= stepsIndent && !strings.HasPrefix(trimmed, "-") {
				flushStep()
				inSteps = false
				stepsIndent = -1
			} else {
				if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
					flushStep()
					curStep = &workflowStep{with: make(map[string]string)}
					rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
					if rest != "" {
						key, val, ok := splitYAMLKeyValue(rest)
						if ok {
							switch key {
							case "uses":
								u := unquoteYAML(val)
								curStep.uses = u
								curStep.usesLine = lineNum
								if v, bad := validateActionRef(rel, lineNum, indent+1, u); bad {
									violations = append(violations, v)
								}
							case "with":
								if val == "" {
									inWith = true
									withIndent = indent + len(cleaned[indent:]) - len(rest)
								}
							}
						}
					}
					continue
				}

				if curStep == nil {
					continue
				}

				if inWith {
					if indent > withIndent {
						key, val, ok := splitYAMLKeyValue(trimmed)
						if ok {
							curStep.with[key] = unquoteYAML(val)
						}
						continue
					}
					inWith = false
					withIndent = -1
				}

				key, val, ok := splitYAMLKeyValue(trimmed)
				if !ok {
					continue
				}
				switch key {
				case "uses":
					u := unquoteYAML(val)
					curStep.uses = u
					curStep.usesLine = lineNum
					if v, bad := validateActionRef(rel, lineNum, indent+1, u); bad {
						violations = append(violations, v)
					}
				case "with":
					if val == "" {
						inWith = true
						withIndent = indent
					}
				}
				continue
			}
		}

		key, val, ok := splitYAMLKeyValue(trimmed)
		if !ok {
			continue
		}
		switch key {
		case "permissions":
			switch val {
			case "write-all":
				curJob.permissionsAllWrite = true
			case "":
				inJobPermissions = true
				jobPermissionsIndent = indent
			}
		case "steps":
			inSteps = true
			stepsIndent = indent
		}
	}

	flushJob()
	return violations
}

func validateWorkflowJob(rel string, job workflowJob) []violation {
	var violations []violation
	for _, step := range job.steps {
		if step.uses == "" {
			continue
		}
		action := actionPath(step.uses)
		switch action {
		case "github/codeql-action/upload-sarif", "github/codeql-action/analyze":
			if !jobHasWritePerm(job, "security-events") {
				violations = append(violations, violation{
					file:   rel,
					line:   step.usesLine,
					col:    1,
					reason: fmt.Sprintf("job %q uses %s without permissions.security-events: write", job.id, action),
				})
			}
		case "zizmorcore/zizmor-action":
			if step.with["advanced-security"] != "false" && !jobHasWritePerm(job, "security-events") {
				violations = append(violations, violation{
					file:   rel,
					line:   step.usesLine,
					col:    1,
					reason: fmt.Sprintf("job %q uses %s with advanced-security enabled without permissions.security-events: write", job.id, action),
				})
			}
		case "ossf/scorecard-action":
			if step.with["publish_results"] == "true" && !jobHasWritePerm(job, "id-token") {
				violations = append(violations, violation{
					file:   rel,
					line:   step.usesLine,
					col:    1,
					reason: fmt.Sprintf("job %q uses %s with publish_results=true without permissions.id-token: write", job.id, action),
				})
			}
		}
	}
	return violations
}

func jobHasWritePerm(job workflowJob, perm string) bool {
	if job.permissionsAllWrite {
		return true
	}
	return job.permissions[perm] == "write"
}

func validateActionRef(rel string, line, col int, ref string) (violation, bool) {
	if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "docker://") {
		return violation{}, false
	}
	_, rev, ok := strings.Cut(ref, "@")
	if !ok || !isFullHexSHA(rev) {
		return violation{
			file:   rel,
			line:   line,
			col:    col,
			reason: fmt.Sprintf("workflow action %q must be pinned to a full 40-character lowercase hex commit SHA", ref),
		}, true
	}
	return violation{}, false
}

func actionPath(ref string) string {
	path, _, _ := strings.Cut(ref, "@")
	return path
}

func isFullHexSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isWritePermission(val string) bool {
	v := unquoteYAML(val)
	return v == "write" || v == "write-all"
}

func stripYAMLComment(line string) string {
	var quote byte
	for i := range len(line) {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return line[:i]
		}
	}
	return line
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func splitYAMLKeyValue(trimmed string) (key, val string, ok bool) {
	idx := strings.IndexByte(trimmed, ':')
	if idx <= 0 {
		return "", "", false
	}
	if idx+1 < len(trimmed) && trimmed[idx+1] != ' ' && trimmed[idx+1] != '\t' {
		return "", "", false
	}
	key = unquoteYAML(strings.TrimSpace(trimmed[:idx]))
	val = strings.TrimSpace(trimmed[idx+1:])
	return key, val, key != ""
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}
