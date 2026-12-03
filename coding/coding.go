// Package coding lets a coder character work in a folder the user registered:
// projects, tasks, shadow snapshots, approvals and the routes behind them.
package coding

import "squad/tools"

// Register adds the coder's tools.
func Register(reg *tools.Registry) {
	reg.Add(startTaskTool())
	reg.Add(finishTaskTool())
}
