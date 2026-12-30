// Package fleet is Cockpit's fleet read model: one versioned document of this
// machine's repositories, worktrees, branches, pull requests and agents, and
// of every other machine's published snapshot, kept current by a background
// snapshotter and served without a request ever running Git
// (cockpit#req:fleet-read-model, cockpit#req:no-fleet-scan-on-the-request-path).
//
// The types in this file are the security boundary of the read model. They
// hold exactly the metadata field set of cockpit#req:anonymous-local-reads-
// metadata-only and nothing else, and every source value reaches them through
// the mapping in mapping.go field by field: no source struct is copied, so a
// field a source gains later cannot leak. A path, a file name, a diff, a
// commit subject, a task summary, a prompt or a log body has no field here to
// land in.
package fleet

import "time"

// SchemaVersion is the document format this binary writes: 2 since
// cockpit-views#req:schema-version-2, which took the branches out of the
// document and added the fields below.
const SchemaVersion = 2

// The routes an entry can have (cockpit#req:route-and-freshness-are-
// explicit): local for state this daemon observed itself, cached for state
// read from another machine's published snapshot, and live-remote
// (RouteLiveRemote) for state read in the background from another machine's own
// export (cockpit-views#req:remote-entries-replace-cached).
const (
	RouteLocal  = "local"
	RouteCached = "cached"
)

// The agent kinds: a registered session or a dispatched run.
const (
	AgentSession = "session"
	AgentRun     = "run"
)

// The two branch scopes.
const (
	BranchLocal  = "local"
	BranchRemote = "remote"
)

// The owner states (cockpit-views#req:owner-state-vocabulary), from the
// liveness of the worktree's recorded owner process: a worktree mapped on this
// machine is active or orphaned when that process is alive or gone and unknown
// when none is recorded. A worktree from another machine's snapshot keeps the
// value that machine published when it is one of these four and has none
// otherwise.
const (
	OwnerActive   = "active"
	OwnerIdle     = "idle"
	OwnerOrphaned = "orphaned"
	OwnerUnknown  = "unknown"
)

// The short codes a repository's Error can hold. They name the kind of
// failure and never carry a path or the text a command printed.
const (
	ErrorTimeout    = "timeout"
	ErrorReadFailed = "read_failed"
)

// ErrorRepositoriesUnreadable is the document's own error code when the
// repositories could not be listed.
const ErrorRepositoriesUnreadable = "repositories_unreadable"

// The six states a code index can be in, as code-index-freshness defines them.
const (
	CodeIndexFresh    = "fresh"
	CodeIndexStale    = "stale"
	CodeIndexDiverged = "diverged"
	CodeIndexPending  = "pending"
	CodeIndexFailed   = "failed"
	CodeIndexNever    = "never"
)

// CodeIndex is the freshness of one indexer's index of a checkout
// (cockpit#req:code-index-freshness-is-shown): the indexer's configured name,
// its state, for a stale index the number of commits HEAD is ahead of the
// receipt (Behind), and the time of the receipt the state was read from, when
// there is one. Nothing else of a receipt, and no path, reaches the document.
//
// Statistics is what the configured code-index provider reported for the
// checkout when the receipt was written (cockpit#req:code-index-summary): it is
// present only on the indexer the provider follows, and absent when the
// provider has not been asked. Statistics appear only for a checkout the
// configured indexer has a receipt for: the provider's command opens the index
// read-write and may run Git, which the snapshotter's read-only rule forbids
// for a checkout WB's hook never indexed (it may hold an index a hostile
// repository committed).
type CodeIndex struct {
	Indexer    string          `json:"indexer"`
	State      string          `json:"state"`
	Behind     int             `json:"behind,omitempty"`
	ReceiptAt  time.Time       `json:"receipt_at,omitzero"`
	Statistics *CodeStatistics `json:"statistics,omitempty"`
	// receiptKey identifies the receipt the state was read from (its commit and
	// status); it stays inside the daemon and keys the provider's answer.
	receiptKey string
}

// CodeStatistics is a code index's statistics, counts only
// (cockpit#req:code-index-summary): whether the checkout has an index, and when
// it does the number of files, symbols and edges and the symbols by kind. These
// are statistics of the index, not counts of Cockpit entities. Error is a short
// code when the provider could not answer, and then the counts are zero; it is
// never the text a command printed or a path. Kinds is a list, never null.
type CodeStatistics struct {
	Indexed bool        `json:"indexed"`
	Files   int         `json:"files"`
	Symbols int         `json:"symbols"`
	Edges   int         `json:"edges"`
	Kinds   []KindCount `json:"kinds"`
	Error   string      `json:"error,omitempty"`
}

// KindCount is the number of symbols of one kind. The kind is a short
// lower-case word that matched kindPattern.
type KindCount struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Entry is what every collection's entry carries: a stable identifier unique
// within its collection, the machine it belongs to, its route and when it was
// observed. Machine is the machine's name, which two logins can share;
// MachineID is the id of the machine entry it belongs to, which is unique, and
// is what a client filters by. For a cached entry ObservedAt is the publish time of the snapshot
// it came from.
type Entry struct {
	ID         string    `json:"id"`
	Machine    string    `json:"machine"`
	MachineID  string    `json:"machine_id"`
	Route      string    `json:"route"`
	ObservedAt time.Time `json:"observed_at,omitzero"`
}

// Document is the fleet read model. It is published incrementally: while the
// first pass runs it holds the repositories scanned so far and WarmingUp stays
// true, and RepositoriesScanned of RepositoriesTotal says how far the pass is.
// Before the first repository completes it is empty and well formed.
// Diagnostics counts the pull requests whose repository could not be told.
// Error is a short code when the repositories could not be listed; the
// agents and other machines are still read. AgentsTruncated says the agents
// were capped.
type Document struct {
	SchemaVersion       int       `json:"schema_version"`
	SnapshotAt          time.Time `json:"snapshot_at,omitzero"`
	WarmingUp           bool      `json:"warming_up"`
	RepositoriesTotal   int       `json:"repositories_total"`
	RepositoriesScanned int       `json:"repositories_scanned"`
	Diagnostics         int       `json:"diagnostics"`
	Error               string    `json:"error,omitempty"`
	// CodeIndexProvider is the name of the configured code-index provider, or
	// absent when none is configured, which is a normal state.
	CodeIndexProvider string `json:"code_index_provider,omitempty"`
	// RefreshIntervalSeconds is the daemon's snapshot refresh interval, which
	// the application's freshness chip is measured against.
	RefreshIntervalSeconds int `json:"refresh_interval_seconds"`
	// The branches are not a collection of the document: each repository
	// carries its counts and BranchesResponse serves the list per repository.
	Machines        []Machine     `json:"machines"`
	Repositories    []Repository  `json:"repositories"`
	Worktrees       []Worktree    `json:"worktrees"`
	PullRequests    []PullRequest `json:"pull_requests"`
	Agents          []Agent       `json:"agents"`
	AgentsTruncated bool          `json:"agents_truncated,omitempty"`
	// PullRequestsThrottled says the hourly budget of pull request
	// observations ran out with pull requests due, so their state is older than
	// the cadence promises; each entry's checked_at says how old.
	PullRequestsThrottled bool `json:"pull_requests_throttled,omitempty"`
	// PullRequestsReason says why the state of some pull request of this machine
	// is not known, or no longer kept current: one of the PullRequests* codes,
	// never the text of an error. It is absent when the latest read of the local
	// records and of every pull request in them succeeded. While it is present, a number of open pull
	// requests counted from the entries is not a fact: an entry keeps its last
	// state, whose checked_at says how old it is. It is local only and never
	// exported.
	PullRequestsReason string `json:"pull_requests_reason,omitempty"`
	// Throughput is this machine's landed-task throughput
	// (cockpit-views#req:throughput-block), absent while no landed terminal
	// record has both timestamps. It is local only and never exported.
	Throughput *Throughput `json:"throughput,omitempty"`
}

// BranchesResponse is what the branches route answers for one repository: its
// branches, and for a repository whose branches this machine does not hold (an
// entry cached from another machine) an empty list and a Reason.
type BranchesResponse struct {
	Repository string   `json:"repository"`
	Branches   []Branch `json:"branches"`
	Reason     string   `json:"reason,omitempty"`
}

// ReasonCachedRepository is the reason of an empty branch list for a
// repository cached from another machine, whose snapshot carries no branches.
const ReasonCachedRepository = "cached_repository"

// Machine is this machine or another machine the remote provider has a
// snapshot for.
//
// OS, Arch, CPUCount and BootTime are the machine's hardware facts, for this
// machine and for another whose published snapshot carries them, and omitted
// otherwise. They are names and numbers: no process list, path or environment.
// The document carries no resource samples; the metrics route serves them.
//
// Transport is the transport (`http` or `ssh`) that produced a machine's
// live-remote entries, and RemoteError the code of the last failed read of
// another machine (cockpit-views#req:remote-error-is-visible): one of
// remoteErrorCodes, never the remote's own text. ExportDropped is the number of
// that machine's entries its export left out, or this daemon cut at its caps
// (of a live export and of a published snapshot alike), and AgentsTruncated
// says its agents were cut. None of the four is ever set on this machine's own
// entry.
type Machine struct {
	Entry
	WBVersion       string    `json:"wb_version,omitempty"`
	RepositoryCount int       `json:"repository_count"`
	WorktreeCount   int       `json:"worktree_count"`
	OS              string    `json:"os,omitempty"`
	Arch            string    `json:"arch,omitempty"`
	CPUCount        int       `json:"cpu_count,omitempty"`
	BootTime        time.Time `json:"boot_time,omitzero"`
	Transport       string    `json:"transport,omitempty"`
	RemoteError     string    `json:"remote_error,omitempty"`
	ExportDropped   int       `json:"export_dropped,omitempty"`
	// PublishError is the code of the last failed or degraded periodic publish
	// of this machine's snapshot (cockpit-views#req:periodic-remote-publish),
	// on this machine's own entry only: absent when it is healthy and when
	// publishing is off.
	PublishError string `json:"publish_error,omitempty"`
	// CockpitError is the cockpit.ErrorCode of this machine's last failed Cockpit
	// Cloud publish or heartbeat (cockpit-connect#req:revocation-is-respected), on this
	// machine's own entry only; absent when healthy or not connected.
	CockpitError    string `json:"cockpit_error,omitempty"`
	AgentsTruncated bool   `json:"agents_truncated,omitempty"`
}

// Repository is one repository with its counts. A count that is nil is not
// known for this entry: a cached repository has no branch or agent counts,
// because another machine's snapshot does not carry them. Error is a short
// code when the repository could not be read this pass; what it last held is
// kept.
type Repository struct {
	Entry
	Host                 string `json:"host,omitempty"`
	Name                 string `json:"name"`
	DefaultBranch        string `json:"default_branch,omitempty"`
	WorktreeCount        int    `json:"worktree_count"`
	LocalBranchCount     *int   `json:"local_branch_count,omitempty"`
	RemoteBranchCount    *int   `json:"remote_branch_count,omitempty"`
	OpenPullRequestCount *int   `json:"open_pull_request_count,omitempty"`
	ActiveAgentCount     *int   `json:"active_agent_count,omitempty"`
	Error                string `json:"error,omitempty"`
	// LastActivityAt is the newest local-branch activity time, omitted for an
	// entry cached from another machine. RemoteURLWeb is the
	// https://<host>/<owner>/<name> address built from the forge host and the
	// name alone, only when both are safe (webURL); the origin URL itself is
	// never in the document.
	LastActivityAt time.Time `json:"last_activity_at,omitzero"`
	RemoteURLWeb   string    `json:"remote_url_web,omitempty"`
	// CodeIndex is one state per indexer configured for the repository. It is
	// absent for a cached repository, whose published snapshot does not carry
	// it, and for a local one with no indexer or whose state could not be told.
	CodeIndex []CodeIndex `json:"code_index,omitempty"`
}

// Worktree is one WB task worktree. Repository is the id of its repository.
// Name is its task, never a path. Ahead, Behind, UpstreamGone and HasUpstream
// are the sync facts of its branch, each omitted when unknown. A `local` entry
// carries what this daemon observed. A `live-remote` entry carries them, and its
// lifecycle and owner state, as the other machine reported them: they are that
// machine's word, not an observation of this one, and Route is what says so (no
// entry with another route ever carries an id or the machine id of this
// machine's entries, so a client that reads a fact as "observed here" only from
// a `local` entry cannot be misled). A `cached` entry has no sync facts.
type Worktree struct {
	Entry
	Repository     string    `json:"repository"`
	Name           string    `json:"name"`
	Task           string    `json:"task"`
	Stream         string    `json:"stream,omitempty"`
	Branch         string    `json:"branch"`
	Lifecycle      string    `json:"lifecycle,omitempty"`
	OwnerState     string    `json:"owner_state,omitempty"`
	LastActivityAt time.Time `json:"last_activity_at,omitzero"`
	Ahead          *int      `json:"ahead,omitempty"`
	Behind         *int      `json:"behind,omitempty"`
	UpstreamGone   bool      `json:"upstream_gone,omitempty"`
	HasUpstream    *bool     `json:"has_upstream,omitempty"`
	// CodeIndex is as on Repository.
	CodeIndex []CodeIndex `json:"code_index,omitempty"`
}

// Branch is one local or remote branch, served by the branches route and not
// part of the fleet document. Worktree is the id of the worktree
// that has it checked out, and Task that worktree's task, when there is one.
// Upstream, Ahead, Behind and UpstreamGone describe a local branch's tracking
// state.
type Branch struct {
	Entry
	Repository     string    `json:"repository"`
	Name           string    `json:"name"`
	Scope          string    `json:"scope"`
	Task           string    `json:"task,omitempty"`
	Worktree       string    `json:"worktree,omitempty"`
	Upstream       string    `json:"upstream,omitempty"`
	Ahead          int       `json:"ahead,omitempty"`
	Behind         int       `json:"behind,omitempty"`
	UpstreamGone   bool      `json:"upstream_gone,omitempty"`
	LastActivityAt time.Time `json:"last_activity_at,omitzero"`
}

// PullRequest is one open pull request recorded locally, tied to its
// repository and, where one exists, its worktree. State is empty for a local
// record, which names the pull request but not its state until one is observed; Repository is empty
// when the record's repository slug matches no single local repository.
type PullRequest struct {
	Entry
	Repository string `json:"repository,omitempty"`
	Worktree   string `json:"worktree,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Number     int    `json:"number"`
	State      string `json:"state,omitempty"`
	URL        string `json:"url,omitempty"`
	// Title is local Cockpit metadata. Fleet exports omit it.
	Title string `json:"title,omitempty"`
	// The fields below come from the daemon's last successful observation of
	// the pull request and are omitted until one has succeeded
	// (cockpit-views#req:pull-request-fields). On a `live-remote` entry they,
	// and State (`merged` included), are what the other machine's daemon reported
	// of its own observation, validated and never observed here: Route says
	// whose word they are. A `cached` entry has none of them. The counts and the
	// verdict are pointers because zero and false are values. ChecksGreen is the
	// observation's own verdict, not derived from the counts.
	Mergeable     string    `json:"mergeable,omitempty"`
	ChecksTotal   *int      `json:"checks_total,omitempty"`
	ChecksPassed  *int      `json:"checks_passed,omitempty"`
	ChecksFailed  *int      `json:"checks_failed,omitempty"`
	ChecksSkipped *int      `json:"checks_skipped,omitempty"`
	ChecksPending *int      `json:"checks_pending,omitempty"`
	ChecksGreen   *bool     `json:"checks_green,omitempty"`
	FailedCheck   string    `json:"failed_check,omitempty"`
	CheckedAt     time.Time `json:"checked_at,omitzero"`
}

// The activity values of an agent entry: herdr's five agent statuses, which are
// the only thing the cockpit reads from herdr (never the screen).
const (
	ActivityWorking = "working"
	ActivityBlocked = "blocked"
	ActivityIdle    = "idle"
	ActivityDone    = "done"
	ActivityUnknown = "unknown"
)

// maxAgentWorktrees bounds the worktrees one agent entry lists.
const maxAgentWorktrees = 10

// Agent is a registered session or a dispatched run: identifiers, runtime,
// model and state, the repository, task and worktrees it works in, when it
// started and, for a finished run, when it finished and its exit code.
// Activity is herdr's status of a session of this machine, absent when herdr
// does not report it. A session has Repository, Task and Worktrees only when a
// worktree's declared owner process is the session's; they are never guessed.
type Agent struct {
	Entry
	Kind       string    `json:"kind"`
	SessionID  string    `json:"session_id,omitempty"`
	RunID      string    `json:"run_id,omitempty"`
	Runtime    string    `json:"runtime,omitempty"`
	Model      string    `json:"model,omitempty"`
	State      string    `json:"state"`
	Activity   string    `json:"activity,omitempty"`
	Repository string    `json:"repository,omitempty"`
	Task       string    `json:"task,omitempty"`
	Worktrees  []string  `json:"worktrees,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	ExitCode   *int      `json:"exit_code,omitempty"`
}

// The codes of Machine.publish_error: the diagnostics of the periodic remote
// publisher (internal/remotestate/periodic), a closed list, and never the text of
// an error. A code outside it is dropped.
const (
	PublishErrorCollectFailed = "collect_failed"
	PublishErrorStore         = "store_unavailable"
	PublishErrorFailed        = "publish_failed"
	PublishErrorOptional      = "optional_fields_dropped"
)

var publishErrorCodes = []string{PublishErrorCollectFailed, PublishErrorStore, PublishErrorFailed, PublishErrorOptional}

// The codes of Document.pull_requests_reason: every read of the last pass failed
// because the daemon has no gh to run, or because gh has no valid credentials,
// or, for no such cause, the latest read of at least one recorded pull request or
// of the records themselves failed or has not been made.
const (
	PullRequestsGHNotFound    = "gh_not_found"
	PullRequestsGHNotSignedIn = "gh_not_signed_in"
	PullRequestsNotChecked    = "not_checked"
)

// emptyDocument is the well-formed document served before the first snapshot:
// every collection is an empty list, never null.
func emptyDocument(interval time.Duration) Document {
	return Document{
		SchemaVersion: SchemaVersion, WarmingUp: true, RefreshIntervalSeconds: int(interval / time.Second),
		Machines: []Machine{}, Repositories: []Repository{}, Worktrees: []Worktree{},
		PullRequests: []PullRequest{}, Agents: []Agent{},
	}
}
