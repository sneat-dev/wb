package main

import (
	"context"
	"os"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/cmdbrief"
	"github.com/sneat-dev/wb/internal/cli/cmdtask"
	"github.com/sneat-dev/wb/internal/taskcheck"
	"github.com/sneat-dev/wb/internal/taskrun"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/spf13/cobra"
)

func newTaskCmd(inv *invocation) *cobra.Command {
	service := taskrun.New(taskrun.DefaultDependencies(newSessionMoveService(inv).Move))
	runtime := newCLIRuntime(inv)
	check := cmdbrief.NewTaskCheck(runtime, taskCheckDependencies(), cmdbrief.TaskDependencies{
		Gather: func(ctx context.Context, request taskcheck.Request) (taskcheck.Gathered, error) {
			return taskcheck.Gather(ctx, taskcheck.DefaultDeps(), request)
		},
		Getwd: os.Getwd,
		NewID: briefcheck.NewTaskCheckID,
	})
	setDiscoveryTerms(check, "validate work verify done acceptance criteria check diff review finished task decision model")
	return cmdtask.New(runtime, cmdtask.Operations{Offload: service.Offload, Pickup: service.Pickup}, check)
}

// taskCheckDependencies are a brief check's, with an arbiter whose prompt
// judges finished work rather than a brief.
func taskCheckDependencies() cmdbrief.Dependencies {
	deps := briefDependencies()
	deps.NewArbiter = func(profile wbconfig.DecisionProfile, excludeEnv []string) (briefcheck.Arbiter, error) {
		return briefcheck.NewArbiter(profile, workArbiterDeps(excludeEnv))
	}
	return deps
}

// workArbiterDeps are the brief-check arbiter's effects with the prompt for
// finished work.
func workArbiterDeps(excludeEnv []string) briefcheck.ArbiterDeps {
	deps := briefcheck.DefaultArbiterDeps()
	deps.ExcludeEnv = excludeEnv
	deps.Prompt = briefcheck.WorkArbiterPrompt
	return deps
}
