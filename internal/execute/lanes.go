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
	orderedByScope := make(map[string]int)
	resourceByKey := make(map[resourceLaneKey]int)

	for i, call := range calls {
		assignCallLane(&lanes, orderedByScope, resourceByKey, i, call, lookup)
	}
	return lanes
}

func assignCallLane(
	lanes *[][]int,
	orderedByScope map[string]int,
	resourceByKey map[resourceLaneKey]int,
	callIdx int,
	call content.ToolUse,
	lookup func(name string) tools.Tool,
) {
	sched, ok := lookupSchedule(call.Name, lookup)
	if !ok {
		*lanes = append(*lanes, []int{callIdx})
		return
	}
	if sched.Ordered {
		appendToKeyedLane(lanes, orderedByScope, sched.Scope, callIdx)
		return
	}
	argName := strings.TrimSpace(sched.SerializeBy)
	if argName == "" {
		*lanes = append(*lanes, []int{callIdx})
		return
	}
	resource, ok := extractSerializeResource(call.Input, argName)
	if !ok {
		*lanes = append(*lanes, []int{callIdx})
		return
	}
	key := resourceLaneKey{scope: sched.Scope, resource: resource}
	appendToKeyedLane(lanes, resourceByKey, key, callIdx)
}

func lookupSchedule(name string, lookup func(name string) tools.Tool) (tools.Schedule, bool) {
	if lookup == nil {
		return tools.Schedule{}, false
	}
	st, ok := lookup(name).(tools.ScheduledTool)
	if !ok {
		return tools.Schedule{}, false
	}
	return st.Schedule(), true
}

func appendToKeyedLane[K comparable](lanes *[][]int, laneByKey map[K]int, key K, callIdx int) {
	if idx, exists := laneByKey[key]; exists {
		(*lanes)[idx] = append((*lanes)[idx], callIdx)
		return
	}
	laneByKey[key] = len(*lanes)
	*lanes = append(*lanes, []int{callIdx})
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
		return trimmed, trimmed != ""
	}
	trimmed := strings.TrimSpace(string(rawVal))
	if trimmed == "" || trimmed == "null" || trimmed[0] == '{' || trimmed[0] == '[' {
		return "", false
	}
	return trimmed, true
}
