package tools_test

import (
	"context"
	"testing"

	"squad/tools"
)

func runTool(t *testing.T, env tools.Env, name, args string) tools.Result {
	t.Helper()
	res, err := tools.New().Run(context.Background(), env, name, args)
	if err != nil {
		t.Fatalf("%s(%s): %v", name, args, err)
	}
	return res
}
