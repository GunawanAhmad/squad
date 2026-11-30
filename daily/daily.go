// Package daily is the daily routine an agent gets when its file sets
// "daily": true: the task, activity and reminder tools, the day's records in
// its prompt, the morning and evening check-ins, and the Today panel's API.
// Code every agent uses lives in runner/ and tools/; this package builds on it.
package daily

import "squad/tools"

// Register adds the daily tools to reg. Only a daily agent may list them
// (character.Validate).
func Register(reg *tools.Registry) {
	for _, t := range []*tools.Tool{
		planTasksTool(), updateTaskTool(), completeTaskTool(), listTasksTool(),
		logActivityTool(), queryActivitiesTool(),
		overviewTool(), summaryTool(),
		remindMeTool(), listRemindersTool(), cancelReminderTool(),
		skipCheckinTool(), undoTool(),
	} {
		reg.Add(t)
	}
}

func text(s string) tools.Result { return tools.Result{Text: s} }
