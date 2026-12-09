package syncrun

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/sneat-dev/wb/internal/discover"
	"github.com/sneat-dev/wb/internal/fleetdiscovery"
	"github.com/sneat-dev/wb/internal/fleetsync"
	"github.com/sneat-dev/wb/internal/lifecyclehooks"
)

type Options struct {
	ProjectsRoot, Filter                        string
	Owners                                      []string
	Workers                                     int
	DryRun, Publish, PruneArchived, Interactive bool
}

// PreparedSync holds the outcome of owner resolution, repository discovery,
// and transfer reconciliation.
type PreparedSync struct {
	Repos    []discover.Repo
	OrgTotal map[string]int
	AuthErr  error
	DiscErr  error
}

// PrepareSync discovers and reconciles repositories while reporting startup
// progress stages to onStage.
type PrepareSync func(ctx context.Context, onStage func(string)) PreparedSync

type Presentation struct {
	Interactive func(context.Context, PrepareSync, Options, io.Writer) (PreparedSync, []fleetsync.Result)
	Summary     func(io.Writer, []fleetsync.Result, bool, bool)
}
type Completion func(fleetsync.RunMeta, []fleetsync.Result, Options, io.Writer, io.Writer) int
type Dependencies struct {
	Discovery fleetdiscovery.Resolver
	Reconcile func(context.Context, []discover.Repo) []discover.Repo
	Dispatch  func(context.Context, []lifecyclehooks.Event) (lifecyclehooks.Report, error)
	Now       func() time.Time
}
type Service struct {
	deps         Dependencies
	complete     Completion
	presentation Presentation
}

func New(deps Dependencies, completion Completion, presentation Presentation) Service {
	return Service{deps: deps, complete: completion, presentation: presentation}
}
func resolveSyncOwners(
	only []string,
	authUser func() (string, error),
	memberOrgs func() ([]string, error),
) ([]string, error) {
	if len(only) > 0 {
		if _, err := authUser(); err != nil {
			return nil, fmt.Errorf("GitHub authentication failed: %w", err)
		}
		return only, nil
	}
	var (
		wg      sync.WaitGroup
		user    string
		userErr error
		orgs    []string
		orgsErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		user, userErr = authUser()
	}()
	go func() {
		defer wg.Done()
		orgs, orgsErr = memberOrgs()
	}()
	wg.Wait()
	if userErr != nil {
		return nil, fmt.Errorf("GitHub authentication failed: %w", userErr)
	}
	if user == "" {
		return nil, fmt.Errorf("GitHub authentication failed: authenticated user is empty")
	}
	if orgsErr != nil {
		return nil, fmt.Errorf("could not list GitHub organizations: %w", orgsErr)
	}
	return append([]string{user}, orgs...), nil
}
func formatOwnerDiscoveryStage(count int) string {
	if count == 1 {
		return "Discovering repositories for 1 owner…"
	}
	return fmt.Sprintf("Discovering repositories across %d owners…", count)
}
func (service Service) Run(ctx context.Context, options Options, out, errOut io.Writer) int {
	startedAt := service.deps.Now().UTC()
	projectsRoot, filter, only, workers, dryRun, publish, pruneArchived := options.ProjectsRoot, options.Filter, options.Owners, options.Workers, options.DryRun, options.Publish, options.PruneArchived
	_ = publish
	// discovered is filled in once the fleet is known. Until then a report can
	// only describe a run that never got that far.
	discovered := 0
	meta := func(scanned int, runErr error) fleetsync.RunMeta {
		return fleetsync.RunMeta{
			StartedAt:     startedAt,
			ProjectsRoot:  projectsRoot,
			Scanned:       scanned,
			DryRun:        dryRun,
			PruneArchived: pruneArchived,
			RunErr:        runErr,
			// The selection is recorded, not just its size: every run
			// overwrites the same report, so a reader must be able to tell a
			// fleet-wide all-clear from a two-repository one.
			Owners:     only,
			Filter:     filter,
			Discovered: discovered,
		}
	}
	interactive := options.Interactive
	reportOut := syncReportWriter(interactive, out, errOut)

	discovery := service.deps.Discovery
	var bufferedDiagnostics bytes.Buffer
	if interactive && discovery.Diagnostics != nil {
		discovery.Diagnostics = &bufferedDiagnostics
	}

	prepare := func(prepareCtx context.Context, onStage func(string)) PreparedSync {
		onStage("Checking GitHub authentication…")
		owners, err := resolveSyncOwners(only, discovery.AuthUser, discovery.MemberOrgs)
		if err != nil {
			return PreparedSync{AuthErr: err}
		}
		onStage(formatOwnerDiscoveryStage(len(owners)))
		repos, err := discovery.Discover(projectsRoot, filter, func() []string { return owners })
		if err != nil {
			return PreparedSync{DiscErr: err}
		}
		onStage(fmt.Sprintf("Reconciling %d repositories…", len(repos)))
		repos = service.deps.Reconcile(prepareCtx, repos)
		orgTotal := map[string]int{}
		for _, r := range repos {
			orgTotal[r.Org]++
		}
		return PreparedSync{Repos: repos, OrgTotal: orgTotal}
	}

	var (
		prepared PreparedSync
		results  []fleetsync.Result
	)
	// The live progress UI takes over the full terminal immediately, so it
	// opens before discovery begins and runs only when there is a human at a
	// terminal. Its final text report goes to stderr after the alternate screen
	// has been restored; non-interactive output stays on stdout for scripts.
	if interactive {
		prepared, results = service.presentation.Interactive(ctx, prepare, options, errOut)
		if bufferedDiagnostics.Len() > 0 {
			_, _ = io.Copy(service.deps.Discovery.Diagnostics, &bufferedDiagnostics)
		}
	} else {
		prepared = prepare(ctx, func(string) {})
		if prepared.AuthErr == nil && prepared.DiscErr == nil && len(prepared.Repos) > 0 {
			results = fleetsync.Batch(ctx, prepared.Repos, fleetsync.BatchOptions{ProjectsRoot: projectsRoot, Workers: workers, DryRun: dryRun, PruneArchived: pruneArchived}, fleetsync.BatchObserver{})
		}
	}

	if prepared.AuthErr != nil {
		_, _ = fmt.Fprintf(errOut, "wb: %v\nRe-authenticate with: gh auth login -h github.com\n", prepared.AuthErr)
		// Broken authentication leaves every clone unmanaged. That is a
		// finding worth handing to an agent, not something to leave on stderr.
		writeSyncIssuesReport(meta(0, prepared.AuthErr), nil, projectsRoot, reportOut, errOut)
		return 1
	}
	if prepared.DiscErr != nil {
		_, _ = fmt.Fprintln(errOut, "discovery error:", prepared.DiscErr)
		writeSyncIssuesReport(meta(0, prepared.DiscErr), nil, projectsRoot, reportOut, errOut)
		return 1
	}

	discovered = len(prepared.Repos)
	if len(prepared.Repos) == 0 {
		_, _ = fmt.Fprintln(out, "no repos found")
	} else {
		service.presentation.Summary(reportOut, results, pruneArchived, interactive)
	}

	code := service.complete(meta(len(results), nil), results, options, reportOut, errOut)
	if dryRun {
		return code
	}
	hookCode := finishSyncLifecycleHooks(ctx, results, service.deps.Dispatch, errOut)
	if code != 0 {
		return code
	}
	return hookCode
}
func finishSyncLifecycleHooks(ctx context.Context, results []fleetsync.Result, dispatch syncLifecycleDispatch, errOut io.Writer) int {
	events := syncLifecycleEvents(results)
	if len(events) == 0 {
		return 0
	}
	report, err := dispatch(ctx, events)
	for _, warning := range report.Warnings {
		_, _ = fmt.Fprintln(errOut, "warning:", warning)
	}
	if err != nil {
		_, _ = fmt.Fprintln(errOut, "warning: lifecycle hooks were not dispatched:", err)
	}
	return 0
}
func syncLifecycleEvents(results []fleetsync.Result) []lifecyclehooks.Event {
	var events []lifecyclehooks.Event
	for _, result := range results {
		cause := ""
		switch {
		case result.Status == fleetsync.Cloned && result.HeadSHA != "":
			cause = "sync-clone"
		case result.Updated && result.HeadSHA != "":
			cause = "sync-pull"
		default:
			continue
		}
		events = append(events, lifecyclehooks.Event{
			Name: lifecyclehooks.EventCheckoutUpdated, Repository: "github.com/" + result.Repo.Org + "/" + result.Repo.Name,
			Checkout: result.Repo.Path, OldSHA: result.BeforeHeadSHA, NewSHA: result.HeadSHA, Cause: cause,
		})
	}
	return events
}

type syncLifecycleDispatch func(context.Context, []lifecyclehooks.Event) (lifecyclehooks.Report, error)

func syncReportWriter(interactive bool, out, errOut io.Writer) io.Writer {
	if interactive {
		return errOut
	}
	return out
}
