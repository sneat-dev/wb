package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sneat-dev/wb/internal/agents"
	"github.com/sneat-dev/wb/internal/cockpit"
	"github.com/sneat-dev/wb/internal/cockpit/machinemetrics"
	"github.com/sneat-dev/wb/internal/discover"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// DefaultInterval is the refresh interval when cockpit.refresh_interval is
// not set (cockpit#req:snapshot-refresh). It was chosen from a one-off
// measurement of the production local collectors on the founder's projects
// root on 2026-10-01 (the measuring test was removed: it read a real
// directory named by the environment, which no test may do): for 417
// repositories, 490 worktrees and 3824 branches the first partial document
// took 64 ms, the whole first pass 3.1 s and a pass in which no fingerprint
// moved 0.45 s. A full pass is about 5% of a minute, inside the
// 10% budget, and the minute is the floor an interval is allowed to have.
const DefaultInterval = time.Minute

const (
	// maxWorkers caps the repositories one pass reads at once.
	maxWorkers = 8
	// defaultRepositoryTimeout bounds one repository's read, so a slow or
	// broken repository cannot stall the pass.
	defaultRepositoryTimeout = 30 * time.Second
	// sourceTimeout bounds each source that is not per repository.
	sourceTimeout = time.Minute
	// defaultStopWait is how long stopping the snapshotter waits for a read of
	// the other machines that is still running.
	defaultStopWait = 2 * time.Second
	// publishInterval is the shortest time between two publications while a
	// pass runs; the pass publishes once more when it ends.
	publishInterval = 250 * time.Millisecond
	// runningState is the agent run state that counts as an active agent.
	runningState = "running"
)

// defaultWorkers sizes the worker pool from the CPU count, capped.
func defaultWorkers() int { return max(1, min(runtime.NumCPU(), maxWorkers)) }

// ErrUnknownRepository is returned by RefreshRepository for an id the last
// scan did not produce.
var ErrUnknownRepository = errors.New("unknown repository")

// errPanicked is what a collector that panicked is reported as.
var errPanicked = errors.New("a collector panicked")

// catch runs work and turns a panic in it into an error, so one collector's
// panic marks its repository or source and never ends the daemon. The error
// names the type of what was panicked with and nothing of its text, which could
// carry a path.
func catch(work func() error) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%w (%T)", errPanicked, recovered)
		}
	}()
	return work()
}

// defaultBranchOf is the default branch of a repository: the one its listing
// names, else the one Git resolved. The document and the README route both use
// it.
func defaultBranchOf(repo discover.Repo, resolved string) string {
	return firstNonEmpty(repo.DefaultBranch, resolved)
}

// ErrorGitTooOld is the document's error code when Git is older than the
// oldest version that is safe to run against a repository.
const ErrorGitTooOld = "git_too_old"

// Options configures a Snapshotter.
type Options struct {
	// Machine is this machine's name and Version its WB version. Login is the
	// login this machine publishes its own snapshot under, when known at the
	// start: the machine's own publication is skipped by login and name
	// together, and by name and projects root while the login is not known.
	Machine string
	Version string
	Login   string
	// LoginSource says the login once something has learned it (the daemon's
	// periodic publisher resolves it for its first publish), and "" until then;
	// nil means nothing will. It is read from memory on each read of the other
	// machines and must not run anything. The snapshotter also learns the login
	// from this machine's own publication in the store. Until the login is
	// known, no published entry is taken for a configured machine's
	// (cachedMachinesOf): a name alone could be another login's machine.
	LoginSource func() string
	// ProjectsRoot is this machine's projects root, which is compared (never
	// emitted) with a snapshot's to recognise this machine's own publication
	// when Login is not known.
	ProjectsRoot string
	// Collectors are the sources; a nil Remote means no other machines.
	Collectors Collectors
	// Interval is the refresh interval; zero or less means DefaultInterval.
	Interval time.Duration
	// Workers bounds the repositories read at once; zero or less means the
	// CPU count, at most eight.
	Workers int
	// RepositoryTimeout bounds one repository's read; zero or less means 30s.
	RepositoryTimeout time.Duration
	// StopWait bounds how long stopping waits for a read of the other
	// machines; zero or less means two seconds.
	StopWait time.Duration
	// ActivityTimeout bounds the herdr read of one refresh; zero or less means
	// three seconds.
	ActivityTimeout time.Duration
	// ProviderTimeout bounds one code-index provider ask and ProviderBudget all
	// the asks of one repository's read; zero or less means 20 s and 2 min.
	ProviderTimeout time.Duration
	ProviderBudget  time.Duration
	// Hardware is this machine's hardware facts for its machine entry; the zero
	// value omits them. The daemon passes LocalHardware().
	Hardware Hardware
	// Sampler is this machine's metrics history. It alone answers for this
	// machine's id on the machine-metrics route (`local`); nil means this machine
	// has none (`none`). The snapshotter starts and stops it with itself.
	Sampler *machinemetrics.Sampler
	// Metrics are the sources of the machine-metrics route for other machines,
	// asked in order (the live remote, then the cached source).
	Metrics []MetricsSource
	// Publisher publishes this machine's snapshot to the remote store after a
	// successful pass (cockpit-views#req:periodic-remote-publish); nil, the
	// default, publishes nothing. It is called off the pass, in a goroutine of
	// its own, and decides for itself whether the time has come.
	Publisher RemotePublisher
	// Cloud publishes this machine's state to Sneat Dev Cockpit after a successful
	// pass (cockpit-connect#req:publish-on-change); nil, the default, makes no
	// Cockpit Cloud request. It runs beside Publisher, independently of it.
	Cloud CloudPublisher
	// Remotes are the other machines the local configuration names, each read
	// in the background through Transports, in that order
	// (cockpit-views#req:remote-exporter-transports). With no transport nothing
	// is read. A target named as this machine is ignored: an export is never
	// applied to this machine's own entries.
	Remotes    []RemoteTarget
	Transports []RemoteTransport
	// SSHRoutes are the SSH routes the local configuration gives other machines,
	// by their configured key, whether or not the daemon reads them: an owner
	// session's "Copy command" entries are built from them (MachineRoutes).
	SSHRoutes map[string]SSHRoute
	// RemoteTick delivers the ticks on which the background loop looks for a due
	// export, as Tick does for the refresh; nil means a time.Ticker.
	RemoteTick func(interval time.Duration) (<-chan time.Time, func())
	// Compress compresses a stored body; nil means cockpit.Gzip. It runs once
	// for each snapshot stored and once for each repository's branch list that
	// is first asked for after a change, never per request; a test counts it.
	Compress func([]byte) []byte
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Tick delivers the refresh ticks for an interval and a function that
	// stops them; nil means a time.Ticker. A test supplies its own.
	Tick func(interval time.Duration) (<-chan time.Time, func())
	// Fingerprint computes a clone's fingerprint; nil means Fingerprint.
	Fingerprint func(checkout string) (string, error)
	// PullRequests observes the pull requests recorded locally on the
	// snapshotter's own ticker; nil means none is observed (the daemon passes a
	// *prwatch.Watcher). PullRequestLimit is the most observed per pass (zero
	// or less means DefaultPullRequestLimit), PullRequestHourlyBudget the most
	// observations in a rolling hour (zero or less means
	// DefaultPullRequestHourlyBudget) and PullRequestTimeout
	// the bound of one observation (zero or less means 30 s).
	PullRequests            PullRequestObserver
	PullRequestLimit        int
	PullRequestHourlyBudget int
	PullRequestTimeout      time.Duration
	// Terminals is this machine's sealed terminal records, the source of the
	// throughput block; nil means the document has none. ThroughputInterval is
	// the time between scans (zero or less means DefaultThroughputInterval),
	// TerminalReadLimit the most records read in one scan and TerminalTotalLimit
	// the most known at once (zero or less means the defaults).
	Terminals          TerminalRecords
	ThroughputInterval time.Duration
	TerminalReadLimit  int
	TerminalTotalLimit int
	// Logf reports a refresh that failed, in whole or in part; nil discards.
	Logf func(format string, args ...any)
	// DiscoverLocalAgents opts into bounded read-only discovery of independently
	// launched unregistered agent sessions (Effort 004b). Disabled by default.
	DiscoverLocalAgents bool
	// DiscoverHomeDir overrides the home directory read when DiscoverLocalAgents
	// is true; empty falls back to os.UserHomeDir.
	DiscoverHomeDir string
	// DiscoverIsPIDAlive optionally filters stale session metadata files by PID.
	DiscoverIsPIDAlive func(pid int) bool
}

// RemotePublisher is the periodic remote publisher the snapshotter hands the
// end of each successful pass to. The snapshotter is the source it asks for the
// extras it publishes and for the change token that lets it skip a scan.
// Diagnostic is the code of its last attempt ("" when healthy), which the
// document shows on this machine's entry as publish_error.
type RemotePublisher interface {
	Publish(ctx context.Context, source remotestate.PublishSource)
	Diagnostic() string
}

// repoState is what the snapshotter keeps of one local repository between
// refreshes: the clone, the Git state it was last read at (its fingerprint,
// worktrees, branches and default branch), and what it contributed to the
// document then. Every read takes a ticket when it starts, and only the read
// holding the newest ticket seen so far may store its result, so an older read
// that finishes late never overwrites a newer one.
type repoState struct {
	recorded      []recordedWorktree
	repo          discover.Repo
	fingerprint   string
	gitRead       bool
	linked        []LinkedWorktree
	refs          []BranchRef
	defaultBranch string
	scanned       bool
	identity      string
	indexKey      string
	indexed       bool
	codeIndex     localCodeIndex
	ticket        int
	applied       int
	passPrint     string
	entries       repoEntries
	// branches is the branch list's body prepared for serving, built on the
	// first request after entries changed and dropped when they change again.
	branches *cockpit.Payload
}

// Snapshotter builds the fleet document in the background and holds the last
// one. A request reads Document or Body and nothing else: it never reaches a
// collector, so it never waits for Git (cockpit#req:no-fleet-scan-on-the-
// request-path).
type Snapshotter struct {
	reviewGit runner.Runner
	machine   string
	version   string
	// login is this machine's login, "" until it is known; it is guarded by mu
	// and, once set, never changes. loginSource is Options.LoginSource.
	login             string
	loginSource       func() string
	projectsRoot      string
	hardware          Hardware
	compress          func([]byte) []byte
	collectors        Collectors
	interval          time.Duration
	workers           int
	repositoryTimeout time.Duration
	stopWait          time.Duration
	activityTimeout   time.Duration
	providerTimeout   time.Duration
	providerBudget    time.Duration
	now               func() time.Time
	tick              func(time.Duration) (<-chan time.Time, func())
	fingerprint       func(string) (string, error)
	logf              func(string, ...any)
	pullObserver      PullRequestObserver
	pullLimit         int
	pullBudget        int
	pullTimeout       time.Duration
	discoverAgents    bool
	discoverHomeDir   string
	discoverPIDAlive  func(pid int) bool

	// refresh serialises full passes. side counts the read of the other
	// machines, which outlives the pass that started it, and remoteBusy keeps
	// at most one such read running. mu guards everything below.
	refresh    sync.Mutex
	side       sync.WaitGroup
	remoteBusy atomic.Bool
	// activityBusy keeps one herdr read at a time, like remoteBusy.
	activityBusy atomic.Bool
	pullBusy     atomic.Bool
	mu           sync.RWMutex

	doc     Document
	payload cockpit.Payload
	// complete says the warm-up has ended: the first pass ran to its end, or no
	// listing of the repositories has ever worked (listed) and the document says
	// so in its error.
	complete   bool
	listed     bool
	passing    bool
	listError  string
	gitChecked bool
	gitOld     bool
	// lastPublish is when the document was last assembled, whether or not it
	// had changed, and publishes counts the documents that were published: it is
	// the document's version, and moves only when its content does.
	lastPublish time.Time
	publishes   int
	repos       map[string]*repoState
	agents      []agentRecord
	truncated   bool
	// activity is herdr's status by harness session id, as of the last herdr
	// read that answered; nil when herdr is absent or did not answer.
	activity map[string]string
	// bindings are the pull request records of the last read that succeeded, at
	// boundAt; bindingsRecent says that no later read of them has failed.
	bindings       []worktrees.RegisteredPullRequestBinding
	boundAt        time.Time
	bindingsRecent bool
	// observed holds the last successful observation of each recorded pull
	// request, by pullKey; attempts when each was last asked about and how
	// many reads in a row failed; spent when the observations of the last hour
	// began; throttled that the hourly budget cut the last pass short.
	observed  map[string]pullObservation
	attempts  map[string]pullAttempt
	spent     []time.Time
	throttled bool
	// pullCause is the PullRequests* code of the cause, when it is this machine's,
	// that kept the last pass from reading any pull request.
	pullCause string
	remote    remoteView
	// remoteSampleVersion changes whenever the published metrics samples of the
	// other machines do; it is the version of the cached metrics source.
	remoteSampleVersion uint64
	// remoteBranches holds the prepared empty branch lists of the repositories
	// cached from other machines, dropped whenever remote is replaced.
	remoteBranches map[string]cockpit.Payload
	codePass       CodeIndexPass
	codeErr        string

	// metricsSources answer the machine-metrics route in order; metrics holds
	// the bodies prepared from their answers.
	sampler        *machinemetrics.Sampler
	metricsSources []MetricsSource
	metrics        metricsCache
	// exports holds this machine's export prepared for the hub route.
	exports exportCache

	// live is the configured machines read through transports, by their
	// configured key, and liveKeys those keys in order. liveIDs says which
	// machine ids of the published document stand for which key. All three are
	// guarded by mu; the set of keys never changes.
	live     map[string]*liveMachine
	liveKeys []string
	// sshRoutes is the configured machines' SSH routes and sshKeys their keys in
	// order; both are fixed once built.
	sshRoutes map[string]SSHRoute
	sshKeys   []string
	// fleetAsked is when a reader on this machine last read the fleet document,
	// and fleetOwnerAsked when an owner session did, in nanoseconds since the
	// epoch and zero for never; kick wakes the background loop.
	fleetAsked      atomic.Int64
	fleetOwnerAsked atomic.Int64
	kick            chan struct{}
	liveIDs         map[string]string
	transports      []RemoteTransport
	remoteTick      func(time.Duration) (<-chan time.Time, func())
	// mapper maps an accepted fleet to a machine's entries (mapLive; a test
	// replaces it). generation counts the documents assembled, so that one
	// prepared outside the lock is stored only if none was assembled after it.
	// maxDocument is the size over which the other machines' entries are left
	// out, leftOut whether the live machines' are out of the published document
	// and cachedOut whether the published store's are, and baseBytes the size of
	// that document less the other machines' entries.
	baseBytes   int
	mapper      func(key, machineID string, fleet *Document, observed time.Time, dropped int) liveView
	generation  uint64
	maxDocument int
	leftOut     bool
	cachedOut   bool

	// throughputs scans the terminal records on its own cadence (nil without a
	// source); throughput is its last block, guarded by mu.
	throughputs    *throughputCollector
	throughputBusy atomic.Bool
	throughput     *Throughput

	// publisher is the periodic remote publisher (nil without one) and
	// publishBusy keeps one hand-off running at a time, like remoteBusy.
	publisher   RemotePublisher
	publishBusy atomic.Bool
	// publishDiag is the publisher's diagnostic as of its last attempt.
	publishDiag string
	// cloud, cloudBusy and cloudDiag are the same for the Cockpit Cloud publisher.
	cloud     CloudPublisher
	cloudBusy atomic.Bool
	cloudDiag string
}

// New builds a Snapshotter that has taken no snapshot: Document is the empty
// warming-up document until the first repository completes.
func New(options Options) *Snapshotter {
	snapshotter := &Snapshotter{
		machine: options.Machine, version: options.Version, login: options.Login, loginSource: options.LoginSource, projectsRoot: options.ProjectsRoot, hardware: options.Hardware, compress: options.Compress, collectors: options.Collectors,
		interval: options.Interval, workers: options.Workers, repositoryTimeout: options.RepositoryTimeout,
		stopWait: options.StopWait, activityTimeout: options.ActivityTimeout, providerTimeout: options.ProviderTimeout, providerBudget: options.ProviderBudget, now: options.Now, tick: options.Tick,
		fingerprint: options.Fingerprint, logf: options.Logf,
		repos: map[string]*repoState{}, observed: map[string]pullObservation{}, metricsSources: slices.Clone(options.Metrics),
		metrics:      metricsCache{entries: map[string]cachedMetrics{}},
		pullObserver: options.PullRequests, pullLimit: options.PullRequestLimit, pullBudget: options.PullRequestHourlyBudget, attempts: map[string]pullAttempt{}, pullTimeout: options.PullRequestTimeout,
		discoverAgents: options.DiscoverLocalAgents, discoverHomeDir: options.DiscoverHomeDir, discoverPIDAlive: options.DiscoverIsPIDAlive,
	}
	if snapshotter.pullLimit <= 0 {
		snapshotter.pullLimit = DefaultPullRequestLimit
	}
	if snapshotter.pullBudget <= 0 {
		snapshotter.pullBudget = DefaultPullRequestHourlyBudget
	}
	if snapshotter.pullTimeout <= 0 {
		snapshotter.pullTimeout = defaultPullRequestTimeout
	}
	snapshotter.sampler = options.Sampler
	snapshotter.publisher = options.Publisher
	snapshotter.cloud = options.Cloud
	snapshotter.live, snapshotter.transports, snapshotter.remoteTick = map[string]*liveMachine{}, slices.Clone(options.Transports), options.RemoteTick
	if len(snapshotter.transports) > 0 {
		for _, target := range options.Remotes {
			if target.Machine == "" || target.Machine == options.Machine || snapshotter.live[target.Machine] != nil {
				continue
			}
			snapshotter.live[target.Machine] = &liveMachine{target: target}
			snapshotter.liveKeys = append(snapshotter.liveKeys, target.Machine)
		}
		sort.Strings(snapshotter.liveKeys)
	}
	snapshotter.kick = make(chan struct{}, 1)
	snapshotter.sshRoutes = map[string]SSHRoute{}
	for key, route := range options.SSHRoutes {
		if key != "" && key != options.Machine && route.valid() {
			snapshotter.sshRoutes[key] = route
			snapshotter.sshKeys = append(snapshotter.sshKeys, key)
		}
	}
	sort.Strings(snapshotter.sshKeys)
	if len(snapshotter.liveKeys) > 0 {
		snapshotter.metricsSources = append([]MetricsSource{liveMetrics{snapshotter: snapshotter}}, snapshotter.metricsSources...)
	}
	// The cached source answers last, after the live remote one (in front of
	// Metrics) and any other source in Metrics.
	snapshotter.metricsSources = append(snapshotter.metricsSources, cachedMetricsSource{snapshotter})
	if snapshotter.remoteTick == nil {
		snapshotter.remoteTick = tickEvery
	}
	snapshotter.mapper, snapshotter.maxDocument = mapLive, defaultMaxDocumentBytes
	if snapshotter.interval <= 0 {
		snapshotter.interval = DefaultInterval
	}
	if snapshotter.workers <= 0 {
		snapshotter.workers = defaultWorkers()
	}
	if snapshotter.repositoryTimeout <= 0 {
		snapshotter.repositoryTimeout = defaultRepositoryTimeout
	}
	if snapshotter.stopWait <= 0 {
		snapshotter.stopWait = defaultStopWait
	}
	if snapshotter.activityTimeout <= 0 {
		snapshotter.activityTimeout = activityTimeout
	}
	if snapshotter.providerTimeout <= 0 {
		snapshotter.providerTimeout = defaultProviderTimeout
	}
	if snapshotter.providerBudget <= 0 {
		snapshotter.providerBudget = defaultProviderBudget
	}
	if snapshotter.compress == nil {
		snapshotter.compress = cockpit.Gzip
	}
	if snapshotter.now == nil {
		snapshotter.now = time.Now
	}
	if snapshotter.tick == nil {
		snapshotter.tick = tickEvery
	}
	if snapshotter.fingerprint == nil {
		snapshotter.fingerprint = Fingerprint
	}
	if snapshotter.logf == nil {
		snapshotter.logf = func(string, ...any) {}
	}
	if options.Terminals != nil {
		snapshotter.throughputs = newThroughputCollector(options.Terminals, options.ThroughputInterval, options.TerminalReadLimit, options.TerminalTotalLimit, snapshotter.logf)
	}
	snapshotter.store(emptyDocument(snapshotter.interval))
	return snapshotter
}

// tickEvery is the production tick source.
func tickEvery(interval time.Duration) (<-chan time.Time, func()) {
	ticker := time.NewTicker(interval)
	return ticker.C, ticker.Stop
}

// store makes document the published one and prepares its body once: the JSON,
// its gzip encoding and their strong ETags, so a request copies bytes and runs
// neither an encoder nor a compressor (cockpit-views#req:compressed-responses).
// The document types cannot fail to marshal.
func (s *Snapshotter) store(document Document) {
	s.doc, s.payload = document, s.prepare(document)
}

// prepare is document's body prepared for serving. It needs no lock.
func (s *Snapshotter) prepare(document Document) cockpit.Payload {
	body, _ := json.Marshal(document)
	return cockpit.NewPayload(append(body, '\n'), s.compress)
}

// Payload returns the last published document prepared for serving.
func (s *Snapshotter) Payload() cockpit.Payload {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.payload
}

// CheckedAt is when the daemon last assembled the document and found the
// published one current (or published the one that had changed): the freshness
// of what a reader holds, which the body does not carry because a body that did
// not change keeps its bytes and its ETag. It is zero before the first look.
func (s *Snapshotter) CheckedAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastPublish
}

// sameContent reports whether two documents say the same but for when they
// were taken: the document's own snapshot_at and the observed_at of this
// machine's entries, which a pass stamps anew whether or not anything changed.
// Every other time is content (a pull request's checked_at, an activity, the
// time another machine's entries were observed at).
func sameContent(held, assembled Document) bool {
	held.SnapshotAt, assembled.SnapshotAt = time.Time{}, time.Time{}
	collections := [][2]any{
		{held.Machines, assembled.Machines}, {held.Repositories, assembled.Repositories}, {held.Worktrees, assembled.Worktrees},
		{held.PullRequests, assembled.PullRequests}, {held.Agents, assembled.Agents},
	}
	held.Machines, held.Repositories, held.Worktrees, held.PullRequests, held.Agents = nil, nil, nil, nil, nil
	assembled.Machines, assembled.Repositories, assembled.Worktrees, assembled.PullRequests, assembled.Agents = nil, nil, nil, nil, nil
	if !reflect.DeepEqual(held, assembled) {
		return false
	}
	return sameEntries(collections[0][0].([]Machine), collections[0][1].([]Machine), func(item *Machine) *Entry { return &item.Entry }) &&
		sameEntries(collections[1][0].([]Repository), collections[1][1].([]Repository), func(item *Repository) *Entry { return &item.Entry }) &&
		sameEntries(collections[2][0].([]Worktree), collections[2][1].([]Worktree), func(item *Worktree) *Entry { return &item.Entry }) &&
		sameEntries(collections[3][0].([]PullRequest), collections[3][1].([]PullRequest), func(item *PullRequest) *Entry { return &item.Entry }) &&
		sameEntries(collections[4][0].([]Agent), collections[4][1].([]Agent), func(item *Agent) *Entry { return &item.Entry })
}

// sameEntries compares two lists of entries, taking two entries of this
// machine for the same whatever time each was observed at.
func sameEntries[T any](held, assembled []T, entry func(*T) *Entry) bool {
	return slices.EqualFunc(held, assembled, func(a, b T) bool {
		if first, second := entry(&a), entry(&b); first.Route == RouteLocal && second.Route == RouteLocal {
			first.ObservedAt, second.ObservedAt = time.Time{}, time.Time{}
		}
		return reflect.DeepEqual(a, b)
	})
}

// Branches returns the branch list of the local repository with id, prepared for
// serving, from the last scan and without running anything (cockpit-views#req:
// lazy-branches-route). A repository cached from another machine is known and has no
// branches here: the answer is an empty list and its reason. An id that is
// neither is not found.
func (s *Snapshotter) Branches(id string) (payload cockpit.Payload, found bool) {
	s.mu.RLock()
	state, local := s.repos[id]
	if local && state.scanned {
		if state.branches != nil {
			defer s.mu.RUnlock()
			return *state.branches, true
		}
		// Copy what the build needs, then build outside every lock: marshalling
		// and compressing a long list must never hold up Payload or a refresh.
		branches, generation := slices.Clone(state.entries.branches), state.applied
		s.mu.RUnlock()
		sortByName(branches, func(item Branch) string { return item.Name }, func(item Branch) string { return item.ID })
		built := s.branchesPayload(BranchesResponse{Repository: id, Branches: branches})
		s.mu.Lock()
		defer s.mu.Unlock()
		// A scan that stored newer entries meanwhile wins; this answer is still
		// the list as it was when asked for.
		if current, held := s.repos[id]; held && current.applied == generation && current.branches == nil {
			current.branches = built
		}
		return *built, true
	}
	if payload, held := s.remoteBranches[id]; held {
		s.mu.RUnlock()
		return payload, true
	}
	known := slices.ContainsFunc(s.remote.repositories, func(repository Repository) bool { return repository.ID == id }) || s.liveRepository(id)
	s.mu.RUnlock()
	if !known {
		return cockpit.Payload{}, false
	}
	built := *s.branchesPayload(BranchesResponse{Repository: id, Reason: ReasonCachedRepository})
	s.mu.Lock()
	defer s.mu.Unlock()
	// Two requests that raced build the same bytes; the later store is harmless.
	if s.remoteBranches == nil {
		s.remoteBranches = map[string]cockpit.Payload{}
	}
	s.remoteBranches[id] = built
	return built, true
}

// sameBranches reports whether two branch lists are the same but for the time
// they were observed at.
func sameBranches(old, current []Branch) bool {
	return slices.EqualFunc(old, current, func(a, b Branch) bool {
		a.ObservedAt, b.ObservedAt = time.Time{}, time.Time{}
		return a == b
	})
}

// branchesPayload marshals response, with a list that is never null.
func (s *Snapshotter) branchesPayload(response BranchesResponse) *cockpit.Payload {
	if response.Branches == nil {
		response.Branches = []Branch{}
	}
	body, _ := json.Marshal(response)
	payload := cockpit.NewPayload(append(body, '\n'), s.compress)
	return &payload
}

// readmeTarget is the repository with id and its default branch, which is empty
// until the repository's Git state has been read.
func (s *Snapshotter) readmeTarget(id string) (repo discover.Repo, branch string, found bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, found := s.repos[id]
	if !found {
		return discover.Repo{}, "", false
	}
	return state.repo, defaultBranchOf(state.repo, state.defaultBranch), true
}

// gitTooOld reports whether Git was found too old to run.
func (s *Snapshotter) gitTooOld() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.gitOld
}

// Start refreshes now and then on every interval until the returned function
// is called or ctx ends, and runs this machine's metrics sampler, when it has
// one, and the background reads of the configured machines, when there are any,
// for the same time. The function stops the loops, waits for them, and then
// waits a short, bounded time for a read of the other machines still running;
// no repository read outlives it.
func (s *Snapshotter) Start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	stopSampler := func() {}
	if s.sampler != nil {
		stopSampler = s.sampler.Start(ctx)
	}
	if starter, ok := s.cloud.(cloudStarter); ok {
		starter.Start(ctx)
	}
	go func() {
		defer close(done)
		s.run(ctx)
	}()
	remotes := make(chan struct{})
	go func() {
		defer close(remotes)
		if len(s.liveKeys) > 0 {
			s.runRemotes(ctx)
		}
	}()
	return func() {
		cancel()
		<-done
		<-remotes
		stopSampler()
		waited := make(chan struct{})
		go func() {
			s.side.Wait()
			close(waited)
		}()
		select {
		case <-waited:
		case <-time.After(s.stopWait):
		}
	}
}

func (s *Snapshotter) run(ctx context.Context) {
	ticks, stopTicks := s.tick(s.interval)
	defer stopTicks()
	for {
		if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
			s.logf("cockpit fleet refresh: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// Refresh runs one pass. The agents and the pull-request records are read
// beside it, every repository is read by a bounded worker pool, and the
// document is republished as repositories complete (at most every
// publishInterval), so it is readable while the first pass runs. A
// repository's Git state is read only when its fingerprint moved; its
// worktrees' manifests and heartbeats, which live outside Git, are read every
// pass. A repository or source that fails keeps what it last contributed, a
// repository carrying an error code, and the failures come back joined. The
// other machines' snapshots are read by their own goroutine, which neither
// delays the pass nor ends the warm-up. If the repositories cannot be listed
// the document says so in its error field and the agents and other machines
// are still read. The first full pass ends the warm-up; a cancelled pass does
// not. A listing that fails before any has worked ends it too, in the error
// state (the document is then empty and says why), and the first listing that
// works starts the warm-up of the first pass.
func (s *Snapshotter) Refresh(ctx context.Context) error {
	s.refresh.Lock()
	defer s.refresh.Unlock()
	s.checkGit(ctx)
	var discovered []discover.Repo
	listErr := catch(func() (err error) {
		discovered, err = s.collectors.Repositories.Repositories(ctx)
		return err
	})
	s.startRemote(ctx)
	s.startActivity(ctx)
	if listErr != nil {
		failures := s.refreshMachineState(ctx)
		s.startPullRequests(ctx)
		s.startThroughput(ctx)
		s.mu.Lock()
		s.listError = ErrorRepositoriesUnreadable
		if !s.listed && ctx.Err() == nil {
			// No listing has ever worked, and this pass has nothing more to learn:
			// the warm-up ends in the error state, so that a reader is told why the
			// document is empty instead of waiting for a first pass that never ends.
			s.complete = true
		}
		s.publishLocked()
		s.mu.Unlock()
		return errors.Join(append(failures, fmt.Errorf("list repositories: %w", listErr))...)
	}
	s.beginCodeIndex()
	ids := s.track(discovered)
	var machineFailures []error
	var beside sync.WaitGroup
	beside.Add(1)
	go func() {
		defer beside.Done()
		machineFailures = s.refreshMachineState(ctx)
	}()
	failures := s.forEach(ctx, ids, s.scanOne)
	beside.Wait()
	// Pull requests are observed once the worktrees are known, so the records of
	// a worktree this machine has are asked about before the others.
	s.startPullRequests(ctx)
	s.startThroughput(ctx)
	s.mu.Lock()
	s.passing = false
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.complete = true
	s.publishLocked()
	s.startPublish(ctx)
	s.startCloudPublish(ctx)
	return errors.Join(append(failures, machineFailures...)...)
}

// checkGit reads the Git version at the start of a pass that runs with a live
// context, until it has a definite answer, and records whether Git may be run.
// A Git that is too old is a definite answer and is not asked about again. A
// version that could not be read (the command failed, timed out or panicked) is
// not: Git-backed reads are off for that pass, which cannot know that they are
// safe, and the next pass asks again, so one failed `git version` does not turn
// Git off until the daemon restarts. When Git becomes usable after such a pass
// every repository's Git state is read on that pass, whatever its fingerprint.
func (s *Snapshotter) checkGit(ctx context.Context) {
	if s.gitChecked || s.collectors.Git == nil || ctx.Err() != nil {
		return
	}
	usable := false
	checkCtx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	unreadable := catch(func() (err error) { usable, err = s.collectors.Git.GitUsable(checkCtx); return err }) != nil
	off := unreadable || !usable
	s.mu.Lock()
	was := s.gitOld
	s.gitOld = off
	if was && !off {
		// What was recorded while Git was off holds no Git state.
		for _, state := range s.repos {
			state.gitRead = false
		}
	}
	s.mu.Unlock()
	switch {
	case off && !was && unreadable:
		s.logf("cockpit fleet: the Git version could not be read; Git-backed reads are off for this pass (%s) and the next pass asks again", ErrorGitTooOld)
	case off && !was:
		s.logf("cockpit fleet: Git is too old; Git-backed reads are off (%s)", ErrorGitTooOld)
	case was && !off:
		s.logf("cockpit fleet: the Git version was read and Git is usable; Git-backed reads are on again")
	}
	s.gitChecked = !unreadable
}

// beginCodeIndex reads the indexer receipts for a pass and keeps the result
// for the repositories it reads. With no collector, or with Git too old to
// compare a receipt with HEAD, or when the receipts cannot be read, the pass
// is nil and no entry carries a code index; a failure is logged when it
// changes, not on every pass. It returns the pass.
func (s *Snapshotter) beginCodeIndex() CodeIndexPass {
	var pass CodeIndexPass
	failure := ""
	if s.collectors.CodeIndex != nil && !s.gitTooOld() {
		if err := catch(func() (err error) {
			pass, err = s.collectors.CodeIndex.Begin()
			return err
		}); err != nil {
			pass, failure = nil, err.Error()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if failure != s.codeErr && failure != "" {
		s.logf("cockpit fleet: code-index freshness is off: %s", failure)
	}
	s.codePass, s.codeErr = pass, failure
	return pass
}

// codeIndexPassForRead is the pass a repository read uses: the one the
// running pass began, or a fresh one for a read outside a pass.
func (s *Snapshotter) codeIndexPassForRead() CodeIndexPass {
	s.mu.RLock()
	pass, passing := s.codePass, s.passing
	s.mu.RUnlock()
	if passing {
		return pass
	}
	return s.beginCodeIndex()
}

// hostOfIdentity is the forge host of a host/owner/name identity, empty for
// none.
func hostOfIdentity(identity string) string {
	host, _, _ := strings.Cut(identity, "/")
	return host
}

// codeIndexOf is the code-index state of a repository's checkouts. Its Git
// state is read again only when Git state was just read or the receipts, the
// queue or the checkouts for it are not what the held state was computed
// from, or a provider answer is still owed; otherwise the held state is reused
// and no Git command runs. ctx is the repository's Git budget and parent the
// pass's context, from which the provider's own budget is derived.
func (s *Snapshotter) codeIndexOf(ctx, parent context.Context, held repoState, recorded []recordedWorktree, gitRead bool) (key string, indexed bool, index localCodeIndex) {
	pass := s.codeIndexPassForRead()
	if pass == nil {
		return "", false, localCodeIndex{}
	}
	identity := held.repo.Identity()
	if s.collectors.Identity != nil {
		// The worker names a repository by its origin, whatever the layout, so
		// a clone whose origin names no forge has no indexer.
		if identity = held.identity; identity == "" {
			return "", false, localCodeIndex{}
		}
	}
	paths := []string{held.repo.Path}
	for _, item := range recorded {
		paths = append(paths, item.linked.Path)
	}
	key = pass.Key(identity, paths)
	if !gitRead && held.indexed && key == held.indexKey && !held.codeIndex.retry {
		return key, true, held.codeIndex
	}
	var states map[string][]CodeIndex
	if err := catch(func() error { states, indexed = pass.States(ctx, identity, paths); return nil }); err != nil {
		return "", false, localCodeIndex{}
	}
	asked, retry := s.attachStatistics(parent, states, held.codeIndex.asked)
	// The receipt key has done its work; the held states carry only what the
	// document does.
	for _, items := range states {
		for index := range items {
			items[index].receiptKey = ""
		}
	}
	return key, indexed, localCodeIndex{repository: states[held.repo.Path], byPath: states, asked: asked, retry: retry}
}

// attachStatistics puts the provider's statistics on the code-index entry of
// the indexer the provider follows, for each checkout in states, and returns
// what was answered and whether an answer is still owed.
//
// Only a checkout the indexer has a receipt for is asked: the provider's
// command opens the index read-write and may run Git and scan the tree, which
// the snapshotter's read-only rule forbids for a checkout WB's hook never
// indexed (it could hold an index a hostile repository committed). Such a
// checkout is reported as not indexed and no process starts.
//
// A checkout whose receipt (time, commit and status) is the one the held answer
// was for keeps that answer, so the provider is asked once per receipt, here
// inside the fingerprint-gated read and never on a request. A failed answer is
// asked again on later passes, at most maxProviderAttempts per receipt, then
// the code stays. An ask that never ran or was cut short by the budget ending
// records nothing. A checkout no longer in states drops out of the answers.
func (s *Snapshotter) attachStatistics(parent context.Context, states map[string][]CodeIndex, held map[string]askedStatistics) (asked map[string]askedStatistics, retry bool) {
	provider := s.collectors.CodeIndexProvider
	if provider == nil {
		return nil, false
	}
	budget, cancel := context.WithTimeout(parent, s.providerBudget)
	defer cancel()
	asked = map[string]askedStatistics{}
	for path, items := range states {
		for index := range items {
			item := &items[index]
			if item.Indexer != provider.Indexer() {
				continue
			}
			if item.ReceiptAt.IsZero() {
				item.Statistics = &CodeStatistics{Kinds: []KindCount{}}
				continue
			}
			previous, found := held[path]
			same := found && previous.receipt.Equal(item.ReceiptAt) && previous.key == item.receiptKey
			if !same || (!previous.final && previous.attempts < maxProviderAttempts) {
				stats, answered := CodeStatistics{}, false
				if budget.Err() == nil {
					stats, answered = askProvider(budget, provider, path, s.providerTimeout)
				}
				switch {
				case answered:
					attempts := 1
					if same {
						attempts = previous.attempts + 1
					}
					previous = askedStatistics{receipt: item.ReceiptAt, key: item.receiptKey, stats: stats, attempts: attempts, final: stats.Error == ""}
					retry = retry || (!previous.final && attempts < maxProviderAttempts)
				case same:
					retry = true
				default:
					retry = true
					continue
				}
			}
			asked[path] = previous
			statistics := previous.stats
			item.Statistics = &statistics
		}
	}
	return asked, retry
}

// track makes the repositories discovered the ones the snapshotter holds,
// keeping what it knows of those it already had and forgetting the rest, and
// returns their ids in order. It starts a pass.
func (s *Snapshotter) track(discovered []discover.Repo) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[string]*repoState, len(discovered))
	for _, repo := range discovered {
		if repo.Path == "" {
			continue
		}
		id := localRepositoryID(s.machine, repo)
		state := s.repos[id]
		if state == nil {
			state = &repoState{}
		}
		state.repo = repo
		next[id] = state
	}
	s.repos = next
	s.listError, s.passing = "", true
	if !s.listed {
		// The first listing that works starts the first pass, whatever error
		// state came before it: the document warms up until that pass ends.
		s.listed, s.complete = true, false
	}
	ids := make([]string, 0, len(next))
	for id := range next {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// forEach runs work for every id with at most s.workers at a time and returns
// the errors. It starts no new work once ctx ends. A panic in work is recovered
// and recorded on the repository, never propagated.
func (s *Snapshotter) forEach(ctx context.Context, ids []string, work func(context.Context, string) error) []error {
	var (
		group    sync.WaitGroup
		failures []error
		recorded sync.Mutex
	)
	slots := make(chan struct{}, s.workers)
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		group.Add(1)
		go func() {
			defer group.Done()
			defer func() { <-slots }()
			err := catch(func() error { return work(ctx, id) })
			if errors.Is(err, errPanicked) {
				s.markFailed(id)
			}
			if err != nil {
				recorded.Lock()
				failures = append(failures, err)
				recorded.Unlock()
			}
		}()
	}
	group.Wait()
	return failures
}

// markFailed records a repository whose read panicked outside a collector
// with an error code, keeping what it last held.
func (s *Snapshotter) markFailed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, found := s.repos[id]; found {
		if state.scanned {
			state.entries.repository.Error = ErrorReadFailed
		} else {
			state.entries = mapLocalRepository(s.machine, state.repo, "", nil, nil, ErrorReadFailed, localCodeIndex{}, "", s.now())
			state.branches = nil
		}
		state.scanned = true
	}
}

// fingerprintOf is a clone's fingerprint, empty when it cannot be computed.
func (s *Snapshotter) fingerprintOf(path string) string {
	fingerprint, err := s.fingerprint(path)
	if err != nil {
		return ""
	}
	return fingerprint
}

// scanOne reads one repository as part of a pass. Its fingerprint is computed
// once, here. A repository whose Git state moved is read through
// RefreshRepository, which is handed that fingerprint; one whose Git state is
// unchanged costs only its worktrees' records.
func (s *Snapshotter) scanOne(ctx context.Context, id string) error {
	s.mu.RLock()
	state := s.repos[id]
	path, last, read := state.repo.Path, state.fingerprint, state.gitRead
	s.mu.RUnlock()
	current := s.fingerprintOf(path)
	s.mu.Lock()
	state.passPrint = current
	s.mu.Unlock()
	if !read || current == "" || current != last {
		return s.RefreshRepository(ctx, id)
	}
	err := s.scanRepository(ctx, id, false)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishMaybeLocked()
	return err
}

// RefreshRepository reads one repository now, its Git state included whatever
// its fingerprint, and republishes the document (at once outside a pass, within
// the publication rate during one), so the daemon can reflect a finished
// operation without waiting for the interval. A repository that could not be
// read is recorded with an error code, shown in the republished document, and
// its failure is returned.
//
// It is the read a pass makes of each repository whose fingerprint moved
// (scanOne), and the on-request refresh that
// cockpit#req:snapshot-refresh requires the daemon to be able to make. No
// operation of the daemon completes inside it yet (the mutating routes are a
// later task), so outside a pass nothing but that capability's tests calls it.
func (s *Snapshotter) RefreshRepository(ctx context.Context, id string) error {
	err := s.scanRepository(ctx, id, true)
	if errors.Is(err, ErrUnknownRepository) {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishMaybeLocked()
	return err
}

// scanRepository reads one repository under its own timeout and takes a ticket
// for it. Its Git state is read when force is set, when it has never been read,
// or when its fingerprint is not the one it was read at; otherwise the Git
// state held is reused and no Git work runs. Its worktrees' records are read in
// every case. A failure, a timeout or a panic in a collector is recorded as an
// error code on the repository, which keeps its last Git state, and returned
// for the log; the code carries no path or command output.
func (s *Snapshotter) scanRepository(parent context.Context, id string, force bool) error {
	s.mu.Lock()
	state, found := s.repos[id]
	if !found {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRepository, id)
	}
	state.ticket++
	ticket, held, current := state.ticket, *state, state.passPrint
	state.passPrint = ""
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, s.repositoryTimeout)
	defer cancel()
	// The fingerprint is taken before the read, so a change made during the
	// read is seen by the next pass instead of being recorded as read.
	if current == "" {
		current = s.fingerprintOf(held.repo.Path)
	}
	var readErr error
	gitRead := false
	if force || !held.gitRead || current == "" || current != held.fingerprint {
		var linked []LinkedWorktree
		var refs []BranchRef
		var defaultBranch, identity string
		readErr = catch(func() (err error) {
			if linked, err = s.collectors.Worktrees.Worktrees(ctx, held.repo); err != nil {
				return err
			}
			if s.gitTooOld() {
				return nil
			}
			if refs, err = s.collectors.Branches.Branches(ctx, held.repo); err != nil {
				return err
			}
			defaultBranch = s.collectors.Branches.DefaultBranch(ctx, held.repo)
			if s.collectors.Identity != nil {
				identity, err = s.collectors.Identity.Identity(ctx, held.repo)
			}
			return err
		})
		if readErr == nil {
			held.linked, held.refs, held.defaultBranch, held.identity, held.fingerprint, held.gitRead = linked, refs, defaultBranch, identity, current, true
			gitRead = true
		}
	}
	if err := parent.Err(); err != nil {
		return err
	}
	var recorded []recordedWorktree
	if recordErr := catch(func() error {
		for _, linked := range held.linked {
			if record, ok := s.collectors.Records.Record(linked.Path); ok {
				recorded = append(recorded, recordedWorktree{linked: linked, record: record})
			}
		}
		return nil
	}); readErr == nil {
		readErr = recordErr
	}
	indexKey, indexed, codeIndex := s.codeIndexOf(ctx, parent, held, recorded, gitRead)
	errCode := ""
	if readErr != nil {
		errCode = ErrorReadFailed
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			errCode = ErrorTimeout
		}
	}
	entries := mapLocalRepository(s.machine, held.repo, defaultBranchOf(held.repo, held.defaultBranch), recorded, held.refs, errCode, codeIndex, hostOfIdentity(held.identity), s.now())
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, found := s.repos[id]; found && ticket > state.applied {
		state.applied = ticket
		state.fingerprint, state.gitRead, state.linked, state.refs, state.defaultBranch, state.identity = held.fingerprint, held.gitRead, held.linked, held.refs, held.defaultBranch, held.identity
		// The prepared branch list survives a scan that left the branches as they
		// were, so a polling client causes no recompression.
		if !state.scanned || !sameBranches(state.entries.branches, entries.branches) {
			state.branches = nil
		}
		state.scanned, state.entries, state.recorded = true, entries, recorded
		state.indexKey, state.indexed, state.codeIndex = indexKey, indexed, codeIndex
	}
	if errCode != "" {
		return fmt.Errorf("%s: %s", held.repo.Slug(), errCode)
	}
	return nil
}

// refreshMachineState re-reads what is not per repository and is local: the
// agents on this machine and the pull requests recorded locally. Each source
// has its own timeout, a panic in it is a failure of that source, and one that
// fails keeps its last value.
func (s *Snapshotter) refreshMachineState(parent context.Context) []error {
	ctx, cancel := context.WithTimeout(parent, sourceTimeout)
	defer cancel()
	var failures []error
	at := s.now()
	var sessions []session.View
	var runs []agents.Result
	if err := catch(func() (err error) {
		if sessions, err = s.collectors.Sessions.Sessions(ctx); err != nil {
			return err
		}
		runs, err = s.collectors.Runs.Runs(ctx)
		return err
	}); err != nil {
		failures = append(failures, fmt.Errorf("read agents: %w", err))
	} else {
		mapped, truncated := mapAgents(s.machine, sessions, runs, at)
		s.mu.Lock()
		s.agents, s.truncated = mapped, truncated
		s.mu.Unlock()
	}
	var bindings []worktrees.RegisteredPullRequestBinding
	if err := catch(func() (err error) {
		bindings, err = s.collectors.PullRequests.PullRequests(ctx)
		return err
	}); err != nil {
		failures = append(failures, fmt.Errorf("read pull request records: %w", err))
		s.mu.Lock()
		s.bindingsRecent = false
		s.mu.Unlock()
	} else {
		s.bindingsRead(bindings, at)
	}
	return failures
}

// startRemote reads the other machines' snapshots in a goroutine of its own,
// under its own timeout, unless a read is still running. The pass does not wait
// for it: its result is published when it arrives, and a failure is only
// logged.
func (s *Snapshotter) startRemote(ctx context.Context) {
	if s.collectors.Remote == nil || !s.remoteBusy.CompareAndSwap(false, true) {
		return
	}
	s.side.Add(1)
	go func() {
		defer s.side.Done()
		defer s.remoteBusy.Store(false)
		ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
		defer cancel()
		var entries []remotestate.Entry
		if err := catch(func() (err error) {
			entries, err = s.collectors.Remote.Machines(ctx)
			return err
		}); err != nil {
			s.logf("cockpit fleet: read other machines: %v", err)
			return
		}
		login := s.knownLogin()
		view := mapRemote(s.machine, login, s.projectsRoot, entries, s.now())
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.login == "" {
			// Learned now, from the source or from this machine's own publication:
			// the configured machines' published entries are found by it from this
			// publication on.
			s.login = firstNonEmpty(login, view.ownLogin)
		}
		if !maps.EqualFunc(s.remote.samples, view.samples, sameSample) {
			s.remoteSampleVersion++
		}
		s.remote, s.remoteBranches = view, nil
		s.publishMaybeLocked()
	}()
}

// knownLogin is this machine's login as far as it is known now: the one it was
// given or has learned, else what the source says, else "".
func (s *Snapshotter) knownLogin() string {
	s.mu.RLock()
	login := s.login
	s.mu.RUnlock()
	if login == "" && s.loginSource != nil {
		login = s.loginSource()
	}
	return login
}

// startPublish hands the end of a successful pass to the periodic remote
// publisher, in a goroutine of its own that the pass does not wait for, unless a
// hand-off is still running. A successful pass is one that listed the
// repositories and ended uncancelled; a repository that failed carries its
// error code and does not hold the publication back, as in `wb remote publish`.
func (s *Snapshotter) startPublish(ctx context.Context) {
	if s.publisher == nil || !s.publishBusy.CompareAndSwap(false, true) {
		return
	}
	s.side.Add(1)
	go func() {
		defer s.side.Done()
		defer s.publishBusy.Store(false)
		_ = catch(func() error { s.publisher.Publish(ctx, s); return nil })
		diagnostic := s.publisher.Diagnostic()
		s.mu.Lock()
		defer s.mu.Unlock()
		if !slices.Contains(publishErrorCodes, diagnostic) {
			diagnostic = ""
		}
		if diagnostic != s.publishDiag {
			s.publishDiag = diagnostic
			s.publishMaybeLocked()
		}
	}()
}

// ChangeToken is the same string for as long as nothing the snapshotter
// observes of this machine's repositories and worktrees has changed: the change
// fingerprint of each clone (which it already computes to skip Git work) and the
// worktree and pull-request facts it reads on every pass outside Git (owner
// state, lifecycle, ahead and behind, pull-request state, and the last activity at
// remotestate.ActivityBucket granularity). It is empty, which opens the publisher's
// gate, until a full pass has completed and whenever a clone's fingerprint could
// not be computed.
//
// The invariant is a property of the fields it takes, not of the whole snapshot:
// for those fields the token moves exactly when the published digest would
// (remotestate.Snapshot.Digest truncates the same last-activity time to the same
// bucket, so a heartbeat inside a bucket moves neither), and an edit that moves
// none of them (a new untracked file, an unstaged edit of a tracked file, which
// no fingerprint and no fact the snapshotter reads sees) waits for the next change
// of one, or for the keepalive.
func (s *Snapshotter) ChangeToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.complete {
		return ""
	}
	ids := make([]string, 0, len(s.repos))
	for id := range s.repos {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	sum := sha256.New()
	for _, id := range ids {
		state := s.repos[id]
		if state.fingerprint == "" {
			return ""
		}
		_, _ = fmt.Fprintf(sum, "repo\x00%s\x00%s\x00%s\n", id, state.fingerprint, state.entries.repository.Error)
		for _, worktree := range state.entries.worktrees {
			facts, _ := json.Marshal([]any{worktree.ID, worktree.Branch, worktree.Lifecycle, worktree.OwnerState, worktree.LastActivityAt.UTC().Truncate(remotestate.ActivityBucket), worktree.Ahead, worktree.Behind, worktree.UpstreamGone, worktree.HasUpstream})
			_, _ = fmt.Fprintf(sum, "wt\x00%s\n", facts)
		}
	}
	for _, pull := range s.doc.PullRequests {
		if pull.Route == RouteLocal {
			_, _ = fmt.Fprintf(sum, "pr\x00%s\x00%d\x00%s\n", pull.ID, pull.Number, pull.State)
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// PublishExtras is this machine's agents and its latest metrics sample, as
// the publisher may add them to a snapshot: only the entries and the sample the
// document already carries, with the repository of an agent named by the
// repository's name (owner/name), never its id or its path.
func (s *Snapshotter) PublishExtras() remotestate.Extras {
	s.mu.RLock()
	document := s.doc
	s.mu.RUnlock()
	names := map[string]string{}
	for _, repository := range document.Repositories {
		if repository.Route == RouteLocal {
			names[repository.ID] = repository.Name
		}
	}
	var extras remotestate.Extras
	for _, agent := range document.Agents {
		if agent.Route != RouteLocal {
			continue
		}
		extras.Agents = append(extras.Agents, remotestate.AgentState{
			Kind: agent.Kind, SessionID: agent.SessionID, RunID: agent.RunID, Runtime: agent.Runtime, Model: agent.Model,
			State: agent.State, Activity: agent.Activity, Task: agent.Task, Repository: names[agent.Repository], StartedAt: agent.StartedAt,
		})
	}
	if s.sampler != nil {
		if samples := s.sampler.Snapshot().Samples; len(samples) > 0 && samples[len(samples)-1].HasData() {
			latest := samples[len(samples)-1]
			extras.Metrics = &remotestate.MetricsSample{
				CPUPercent: latest.CPUPercent, Load1: latest.Load1, MemoryUsedBytes: latest.MemoryUsedBytes, MemoryTotalBytes: latest.MemoryTotalBytes,
				DiskFreeBytes: latest.DiskFreeBytes, DiskTotalBytes: latest.DiskTotalBytes, SampledAt: latest.SampledAt,
			}
		}
	}
	return extras
}

// cachedMetricsSource answers the machine-metrics route from the latest
// sample another machine published (cockpit-views#req:machine-metrics-route's
// `cached` route): one sample, from memory only, with the sample's own time.
// A sample older than MaxCachedSampleAge is not served: the answer is `none`
// with the reason `stale`, so a month-old sample is never drawn as a current one.
type cachedMetricsSource struct{ snapshotter *Snapshotter }

// MaxCachedSampleAge is the age after which a published sample is expired.
const MaxCachedSampleAge = 24 * time.Hour

func (c cachedMetricsSource) MachineMetrics(machineID string) (MetricsAnswer, bool) {
	c.snapshotter.mu.RLock()
	defer c.snapshotter.mu.RUnlock()
	sample, found := c.snapshotter.remote.samples[machineID]
	if !found {
		return MetricsAnswer{}, false
	}
	if c.snapshotter.now().Sub(sample.SampledAt) > MaxCachedSampleAge {
		return MetricsAnswer{Route: RouteNone, Reason: ReasonStale, Version: c.snapshotter.remoteSampleVersion}, true
	}
	return MetricsAnswer{Route: RouteCached, Samples: []machinemetrics.Sample{sample}, Version: c.snapshotter.remoteSampleVersion}, true
}

// startActivity lists herdr's agents in a goroutine of its own, once per
// refresh and under activityTimeout, unless a read is still running. The pass
// does not wait for it: the statuses are published when they arrive. A herdr
// that is absent, fails or is too slow leaves every agent with no activity
// ("state not reported"), without a diagnostic: most machines have no herdr.
func (s *Snapshotter) startActivity(ctx context.Context) {
	if s.collectors.Activity == nil || !s.activityBusy.CompareAndSwap(false, true) {
		return
	}
	s.side.Add(1)
	go func() {
		defer s.side.Done()
		defer s.activityBusy.Store(false)
		ctx, cancel := context.WithTimeout(ctx, s.activityTimeout)
		defer cancel()
		var activity map[string]string
		if err := catch(func() (err error) {
			activity, err = s.collectors.Activity.Activity(ctx)
			return err
		}); err != nil {
			activity = nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.activity = activity
		s.publishMaybeLocked()
	}()
}

// publishMaybeLocked publishes unless a pass is running and the last
// publication was less than publishInterval ago; the pass publishes once more
// when it ends. The caller holds s.mu.
func (s *Snapshotter) publishMaybeLocked() {
	if s.passing && s.publishes > 0 && s.now().Sub(s.lastPublish) < publishInterval {
		return
	}
	s.publishLocked()
}

// publishLocked assembles the document and, when it says something the
// published one does not, prepares its body and makes it the published one. A
// document that says the same is not published again: the published one keeps
// its bytes, its snapshot_at and its ETag, so a client that revalidates is
// answered 304 for as long as the fleet is quiet, and only the time it was
// last found current moves (CheckedAt). The caller holds s.mu.
func (s *Snapshotter) publishLocked() {
	now := s.now()
	document, sizes := s.assemble(now)
	if s.current(document, now) {
		return
	}
	s.commit(document, s.prepare(document), now, sizes)
}

// current reports whether the published document already says what document
// does, and if so records that it was found current at now. Before anything was
// published nothing is current. The caller holds s.mu.
func (s *Snapshotter) current(document Document, now time.Time) bool {
	if s.publishes == 0 || !sameContent(s.doc, document) {
		return false
	}
	s.lastPublish = now
	return true
}

// documentSizes is what the size guard decided for one assembled document: the
// encoded bytes of the live machines' entries and of the published store's
// entries that are in it, and whether each was left out.
type documentSizes struct {
	liveBytes, cachedBytes int
	leftOut, cachedOut     bool
}

// commit makes a prepared document the published one and records what the size
// guard needs for the next: the size of everything but the other machines'
// entries, and whether those were left out (logged when that changes). The
// caller holds s.mu, and calls it only for the newest document assembled.
func (s *Snapshotter) commit(document Document, payload cockpit.Payload, now time.Time, sizes documentSizes) {
	s.doc, s.payload = document, payload
	s.lastPublish, s.publishes = now, s.publishes+1
	s.baseBytes = max(payload.Size()-sizes.liveBytes-sizes.cachedBytes, 0)
	if sizes.leftOut && !s.leftOut {
		s.logf("cockpit fleet: the fleet document would be over %d bytes with the live machines' entries; they are left out (%s) and their published entries shown", s.maxDocument, RemoteErrorExportTooLarge)
	}
	if sizes.cachedOut && !s.cachedOut {
		s.logf("cockpit fleet: the fleet document would be over %d bytes with the other machines' published entries; they are left out (%s) and only their machine entries shown", s.maxDocument, RemoteErrorExportTooLarge)
	}
	s.leftOut, s.cachedOut = sizes.leftOut, sizes.cachedOut
}

// publishUnlocked publishes as publishLocked does for a caller that does not
// hold s.mu, without encoding or compressing under it: the document is
// assembled under the lock, its body prepared outside it, and stored only if no
// later document was assembled meanwhile (the later one wins, and a discarded
// one changes nothing). During a pass it keeps to the pass's publication rate;
// the pass publishes when it ends.
func (s *Snapshotter) publishUnlocked() {
	now := s.now()
	s.mu.Lock()
	if s.passing && s.publishes > 0 && now.Sub(s.lastPublish) < publishInterval {
		s.mu.Unlock()
		return
	}
	document, sizes := s.assemble(now)
	if s.current(document, now) {
		s.mu.Unlock()
		return
	}
	generation := s.generation
	s.mu.Unlock()
	payload := s.prepare(document)
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation == s.generation {
		s.commit(document, payload, now, sizes)
	}
}

// assemble builds the document from what the snapshotter holds: the
// repositories scanned so far, the agents, the pull-request records and the
// other machines: the configured ones read live, which replace their
// published-store entries while fresh, and the published store's. The caller
// holds s.mu.
//
// The size guard is decided here, before anything is encoded, so the document
// is encoded once, and it covers every entry that is another machine's, live or
// published. When the size of this machine's part of the last published
// document plus the encoded size of the published store's entries is over the
// bound, those entries are left out and each published machine is shown by its
// machine entry alone, carrying remote_error export_too_large. When what is
// then in the document plus the encoded size of the fresh live views is over
// the bound, the live machines' entries are left out, each such machine shown
// by its published entries or a bare entry carrying export_too_large. Each of
// the two counts one more diagnostic. It returns what the guard decided.
func (s *Snapshotter) assemble(now time.Time) (assembled Document, sizes documentSizes) {
	liveBytes := 0
	for _, key := range s.liveKeys {
		if machine := s.live[key]; machine.fresh(now, s.remoteInterval()) {
			liveBytes += machine.viewBytes
		}
	}
	withCached := s.remote.bytes == 0 || s.baseBytes+s.remote.bytes <= s.maxDocument
	sizes.cachedBytes, sizes.cachedOut = s.remote.bytes, !withCached
	if !withCached {
		sizes.cachedBytes = s.remote.machineBytes
	}
	withLive := liveBytes == 0 || s.baseBytes+sizes.cachedBytes+liveBytes <= s.maxDocument
	document := emptyDocument(s.interval)
	document.WarmingUp, document.SnapshotAt, document.Error = !s.complete, now, s.listError
	if s.gitOld && document.Error == "" {
		document.Error = ErrorGitTooOld
	}
	document.RepositoriesTotal = len(s.repos)
	if provider := s.collectors.CodeIndexProvider; provider != nil {
		document.CodeIndexProvider = provider.Name()
	}
	document.AgentsTruncated = s.truncated
	document.PullRequestsThrottled = s.throttled
	document.PullRequestsReason = pullRequestsReason(s.bindings, s.bindingsRecent, s.observed, s.attempts, s.pullCause)
	document.Throughput = s.throughput
	ids := make([]string, 0, len(s.repos))
	idsBySlug := map[string][]string{}
	for id, state := range s.repos {
		idsBySlug[state.repo.Slug()] = append(idsBySlug[state.repo.Slug()], id)
		if state.scanned {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	document.RepositoriesScanned = len(ids)
	worktreesOf := map[string][]Worktree{}
	for _, id := range ids {
		worktreesOf[id] = s.repos[id].entries.worktrees
	}
	ownersByPID := map[int][]ownerLink{}
	for _, id := range ids {
		for _, link := range s.repos[id].entries.owners {
			ownersByPID[link.pid] = append(ownersByPID[link.pid], link)
		}
	}
	pullRequests, diagnostics := mapPullRequests(s.machine, s.bindings, s.boundAt, idsBySlug, worktreesOf, s.observed)
	document.Diagnostics = diagnostics
	activeOf := map[string]int{}
	for _, record := range s.agents {
		if owners := idsBySlug[record.slug]; record.slug != "" && record.agent.State == runningState && len(owners) == 1 {
			activeOf[owners[0]]++
		}
	}
	for _, id := range ids {
		entries := s.repos[id].entries
		repository := entries.repository
		localBranches := countWhere(entries.branches, func(branch Branch) bool { return branch.Scope == BranchLocal })
		remoteBranches := countWhere(entries.branches, func(branch Branch) bool { return branch.Scope == BranchRemote })
		active := activeOf[id]
		repository.WorktreeCount = len(entries.worktrees)
		repository.LocalBranchCount, repository.RemoteBranchCount, repository.ActiveAgentCount = &localBranches, &remoteBranches, &active
		document.Repositories = append(document.Repositories, repository)
		document.Worktrees = append(document.Worktrees, entries.worktrees...)
	}
	document.PullRequests = append(document.PullRequests, pullRequests...)
	for _, record := range s.agents {
		repositoryID := ""
		if owners := idsBySlug[record.slug]; len(owners) == 1 {
			repositoryID = owners[0]
		}
		document.Agents = append(document.Agents, completeAgent(record, repositoryID, worktreesOf, ownersByPID, s.activity))
	}
	document.Machines = append(document.Machines, Machine{
		Entry:     localEntry(localMachineID(s.machine), s.machine, now),
		WBVersion: s.version, RepositoryCount: len(document.Repositories), WorktreeCount: len(document.Worktrees),
		OS: s.hardware.OS, Arch: s.hardware.Arch, CPUCount: s.hardware.CPUCount, BootTime: s.hardware.BootTime,
		PublishError: s.publishDiag, CockpitError: s.cloudDiag,
	})
	localHosts := map[string]bool{}
	for _, repository := range document.Repositories {
		if repository.Host != "" {
			localHosts[strings.ToLower(repository.Host)] = true
		}
	}
	hidden, failures := s.overlayLive(&document, now, withLive, localHosts)
	s.appendCached(&document, hidden, failures, localHosts, withCached)
	sortByName(document.Machines, func(item Machine) string { return item.Machine }, func(item Machine) string { return item.ID })
	sortByName(document.Repositories, func(item Repository) string { return item.Name }, func(item Repository) string { return item.ID })
	sortByName(document.Worktrees, func(item Worktree) string { return item.Task }, func(item Worktree) string { return item.ID })
	sortByName(document.PullRequests, func(item PullRequest) string { return fmt.Sprintf("%09d", item.Number) }, func(item PullRequest) string { return item.ID })
	sortByName(document.Agents, func(item Agent) string { return item.Kind }, func(item Agent) string { return item.ID })
	if !withLive {
		// The live machines were left out for the document's size: one diagnostic.
		document.Diagnostics++
	}
	if !withCached {
		document.Diagnostics++
	}
	if s.remote.machinesCut > 0 {
		// More machines are published than the document carries: one diagnostic.
		document.Diagnostics++
	}
	s.generation++
	if sizes.leftOut = !withLive; withLive {
		sizes.liveBytes = liveBytes
	}
	return document, sizes
}

// sameSample compares two samples by value: a sample holds pointers, which a
// plain comparison would take as different on every read.
func sameSample(a, b machinemetrics.Sample) bool {
	if !a.SampledAt.Equal(b.SampledAt) {
		return false
	}
	a.SampledAt, b.SampledAt = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}
