package execute

import (
	"encoding/json"
	"strings"

	"github.com/go-kratos/blades/content"
	"github.com/go-kratos/blades/tools"
)

type resourceLaneKey struct {
	scope    string
	resource string
}

// PlanWaveLanes partitions a batch of tool calls into execution lanes.
// Calls within one lane must execute sequentially in slice order, while
// distinct lanes run concurrently:
//   - tools with Schedule.Ordered == true share one FIFO lane per Scope;
//   - tools with Schedule.SerializeBy != "" share one lane per (Scope, argValue)
//     across all tools in that Scope when the named top-level JSON argument
//     holds a non-empty scalar value;
//   - all other calls receive their own single-call lane.
func PlanWaveLanes(calls []content.ToolUse, lookup func(name string) tools.Tool) [][]int {
	if len(calls) == 0 {
		return nil
	}
	lanes := make([][]int, 0, len(calls))
	orderedLaneByScope := make(map[string]int)
	resourceLaneByKey := make(map[resourceLaneKey]int)

	for i, call := range calls {
		var tool tools.Tool
		if lookup != nil {
			tool = lookup(call.Name)
		}
		st, ok := tool.(tools.ScheduledTool)
		if !ok {
			lanes = append(lanes, []int{i})
			continue
		}
		sched := st.Schedule()
		if sched.Ordered {
			if idx, exists := orderedLaneByScope[sched.Scope]; exists {
				lanes[idx] = append(lanes[idx], i)
			} else {
				orderedLaneByScope[sched.Scope] = len(lanes)
				lanes = append(lanes, []int{i})
			}
			continue
		}
		if argName := strings.TrimSpace(sched.SerializeBy); argName != "" {
			if resource, ok := extractSerializeResource(call.Input, argName); ok {
				key := resourceLaneKey{scope: sched.Scope, resource: resource}
				if idx, exists := resourceLaneByKey[key]; exists {
					lanes[idx] = append(lanes[idx], i)
				} else {
					resourceLaneByKey[key] = len(lanes)
					lanes = append(lanes, []int{i})
				}
				continue
			}
		}
		lanes = append(lanes, []int{i})
	}
	return lanes
}

func extractSerializeResource(raw json.RawMessage, argName string) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", false
	}
	rawVal, exists := fields[argName]
	if !exists || len(rawVal) == 0 {
		return "", false
	}
	var str string
	if err := json.Unmarshal(rawVal, &str); err == nil {
		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			return "", false
		}
		return trimmed, true
	}
	trimmed := strings.TrimSpace(string(rawVal))
	if trimmed == "" || trimmed == "null" || trimmed[0] == '{' || trimmed[0] == '[' {
		return "", false
	}
	return trimmed, true
}
