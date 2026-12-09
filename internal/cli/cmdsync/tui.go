package cmdsync

import (
	"context"
	"fmt"
	"io"

	tea "charm.land/bubbletea/v2"
	"github.com/sneat-dev/wb/internal/discover"
	"github.com/sneat-dev/wb/internal/fleetsync"
	"github.com/sneat-dev/wb/internal/syncrun"
	"github.com/sneat-dev/wb/internal/tui"
)

func runSyncTUI(ctx context.Context, prepare syncrun.PrepareSync, projectsRoot string, workers int, dryRun, pruneArchived bool, errOut io.Writer, programOptions ...tea.ProgramOption) (syncrun.PreparedSync, []fleetsync.Result) {
	workerContext, cancel := context.WithCancel(ctx)
	p := tea.NewProgram(tui.NewDiscoveringModel("Starting sync…", workers), programOptions...)
	workersDone := make(chan struct{})
	var prepared syncrun.PreparedSync
	go func() {
		defer close(workersDone)
		prepared = prepare(workerContext, func(stage string) {
			p.Send(tui.DiscoveryStage{Stage: stage})
		})
		if prepared.AuthErr != nil || prepared.DiscErr != nil || len(prepared.Repos) == 0 || workerContext.Err() != nil {
			p.Send(tui.SyncDone{})
			return
		}
		p.Send(tui.SyncPlan{OrgTotal: prepared.OrgTotal})
		fleetsync.Batch(workerContext, prepared.Repos, fleetsync.BatchOptions{ProjectsRoot: projectsRoot, Workers: workers, DryRun: dryRun, PruneArchived: pruneArchived, StopPendingOnCancel: true}, fleetsync.BatchObserver{Started: func(repo discover.Repo) { p.Send(tui.RepoStarted{Org: repo.Org, Name: repo.Name}) }, Done: func(result fleetsync.Result) { p.Send(tui.RepoDone{Result: result}) }})
		p.Send(tui.SyncDone{})
	}()
	final, err := p.Run()
	cancel()
	<-workersDone
	if err != nil {
		_, _ = fmt.Fprintln(errOut, "tui error:", err)
	}
	pm, _ := final.(tui.ProgressModel)
	return prepared, pm.Results
}
