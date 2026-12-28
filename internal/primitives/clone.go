// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"maps"
	"reflect"
	"slices"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

func cloneJob(j *AgentJob) AgentJob {
	if j == nil {
		return AgentJob{}
	}
	out := *j
	out.SystemMACs = slices.Clone(j.SystemMACs)
	out.ActiveTransports = slices.Clone(j.ActiveTransports)
	out.FingerprintTags = slices.Clone(j.FingerprintTags)
	out.MatchedVendorProfile = cloneMatchSummary(j.MatchedVendorProfile)
	out.Plan = clonePlan(j.Plan)
	out.Mounts = slices.Clone(j.Mounts)
	out.Assertions = cloneAssertions(j.Assertions)
	out.Receipt = cloneReceipt(j.Receipt)
	if j.CompletedAt != nil {
		t := *j.CompletedAt
		out.CompletedAt = &t
	}
	return out
}

func cloneMatchSummary(in *profiles.MatchSummary) *profiles.MatchSummary {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func clonePlan(in PlanLedger) PlanLedger {
	out := in
	out.Tasks = slices.Clone(in.Tasks)
	out.ReplanLog = slices.Clone(in.ReplanLog)
	if in.PendingApproval != nil {
		ap := *in.PendingApproval
		if in.PendingApproval.Approved != nil {
			v := *in.PendingApproval.Approved
			ap.Approved = &v
		}
		out.PendingApproval = &ap
	}
	return out
}

func cloneAssertions(in []VerificationAssertion) []VerificationAssertion {
	if in == nil {
		return nil
	}
	out := make([]VerificationAssertion, len(in))
	for i, a := range in {
		out[i] = a
		out[i].Details = cloneJSONMap(a.Details)
	}
	return out
}

func cloneReceipt(in *VerificationReceipt) *VerificationReceipt {
	if in == nil {
		return nil
	}
	out := *in
	out.Assertions = cloneAssertions(in.Assertions)
	return &out
}

func cloneJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = cloneJSONValue(v)
	}
	return out
}

func cloneJSONValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return cloneJSONMap(t)
	case map[string]string:
		return maps.Clone(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = cloneJSONValue(item)
		}
		return out
	case []string:
		return slices.Clone(t)
	case []agent.InbandCheckResult:
		return slices.Clone(t)
	default:
		if v == nil {
			return nil
		}
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Slice:
			if rv.IsNil() {
				return v
			}
			cp := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
			for i := range rv.Len() {
				val := cloneJSONValue(rv.Index(i).Interface())
				if val != nil {
					cp.Index(i).Set(reflect.ValueOf(val))
				}
			}
			return cp.Interface()
		case reflect.Map:
			if rv.IsNil() {
				return v
			}
			cp := reflect.MakeMapWithSize(rv.Type(), rv.Len())
			iter := rv.MapRange()
			for iter.Next() {
				val := cloneJSONValue(iter.Value().Interface())
				if val != nil {
					cp.SetMapIndex(iter.Key(), reflect.ValueOf(val))
				} else {
					cp.SetMapIndex(iter.Key(), reflect.Zero(rv.Type().Elem()))
				}
			}
			return cp.Interface()
		default:
			return t
		}
	}
}
