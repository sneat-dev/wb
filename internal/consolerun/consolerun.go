// Package consolerun implements `wb console` (spec/features/console-connect): the
// browser-approved connection of this machine to Sneat Dev Console, its status,
// disconnection, and the hand-over of the person's task key.
package consolerun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/sneat-dev/wb/api/console"
	"github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitrun"
	"github.com/sneat-dev/wb/internal/consoleclient"
	"github.com/sneat-dev/wb/internal/consolepublish"
	"github.com/sneat-dev/wb/internal/credentialfile"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// Client is the part of the Console client these commands use.
type Client interface {
	Start(context.Context, console.ConnectStartRequest) (console.ConnectStartResponse, error)
	Token(context.Context, string) (console.ConnectTokenResponse, error)
	Self(context.Context) (console.MachineSelf, error)
	Revoke(context.Context) error
	Publish(context.Context, console.SnapshotRequest) (console.SnapshotReceipt, error)
	Heartbeat(context.Context, console.HeartbeatRequest) error
}

// Dependencies are the effects the commands have, replaced in tests.
type Dependencies struct {
	ConfigPath  func() string
	NewClient   func(url, credentialFile string) (Client, error)
	MachineName func(configPath string) string
	MachineID   func(projectsRoot string) (string, error)
	OpenBrowser func(string) error
	Restart     func(ctx context.Context, projectsRoot string) error
	Sleep       func(context.Context, time.Duration) error
	Now         func() time.Time
	Random      io.Reader
	// Export reads this machine's export from its running daemon, with the
	// throughput block (cockpitrun.Export with WithThroughput).
	Export    func(ctx context.Context, projectsRoot string) cockpitrun.ExportResult
	WBVersion string
	OS, Arch  string
}

// DefaultPlatform fills OS and Arch from the running binary.
func DefaultPlatform(deps Dependencies) Dependencies {
	deps.OS, deps.Arch = runtime.GOOS, runtime.GOARCH
	return deps
}

// ExportFromDaemon is the production Export.
func ExportFromDaemon(ctx context.Context, projectsRoot string) cockpitrun.ExportResult {
	return cockpitrun.Export(ctx, cockpitrun.DefaultExportDependencies(), cockpitrun.ExportRequest{Root: projectsRoot, WithThroughput: true})
}

// NewConsoleClient is the production NewClient.
func NewConsoleClient(url, credentialFile string) (Client, error) {
	return consoleclient.New(url, consoleclient.Options{CredentialFile: credentialFile})
}

// Sleep waits for d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Service runs the commands.
type Service struct {
	deps Dependencies
	exit func(int, string) error
}

// New returns a Service; exit builds WB's coded exit errors.
func New(deps Dependencies, exit func(int, string) error) *Service {
	return &Service{deps: deps, exit: exit}
}

func credentialsDir(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "credentials")
}

// TaskKeyPath is where the person's task key lives.
func TaskKeyPath(configPath string) string {
	return filepath.Join(credentialsDir(configPath), consolepublish.TaskKeyFile)
}

// ConnectRequest is `wb console connect`.
type ConnectRequest struct {
	ProjectsRoot  string
	ConsoleURL    string
	Machine       string
	Detail        console.Level
	DetailChanged bool
	SpaceHint     string
	NoBrowser     bool
	CanOpen       bool
	NoRestart     bool
	TaskKeyStdin  bool
	Input         io.Reader
	Notice        io.Writer
}

// ConnectResult is what connect reports. It never carries the credential or
// the task key, only the key's public fingerprint.
type ConnectResult struct {
	Machine         string          `json:"machine"`
	MachineID       string          `json:"machine_id"`
	ConsoleURL      string          `json:"console_url"`
	PersonalSpaceID string          `json:"personal_space_id"`
	Shares          []console.Share `json:"shares,omitempty"`
	Detail          console.Level   `json:"detail"`
	CredentialFile  string          `json:"credential_file"`
	TaskKeyID       string          `json:"task_key_id"`
	TaskKeyCreated  bool            `json:"task_key_created"`
	ConfigPath      string          `json:"config_path"`
	DetailOnly      bool            `json:"detail_only,omitempty"`
	DaemonRestarted bool            `json:"daemon_restarted"`
}

func (s *Service) restart(ctx context.Context, projectsRoot string, skip bool) (bool, error) {
	if skip {
		return false, nil
	}
	if err := s.deps.Restart(ctx, projectsRoot); err != nil {
		return false, fmt.Errorf("console settings saved, but daemon restart failed: %w", err)
	}
	return true, nil
}

// Connect enrolls this machine (console-connect#req:device-code-enrollment), or,
// on a connected machine given only --detail, changes its detail level.
func (s *Service) Connect(ctx context.Context, request ConnectRequest) (ConnectResult, error) {
	configPath := s.deps.ConfigPath()
	config, err := wbconfig.LoadConsole(configPath)
	if err != nil {
		return ConnectResult{}, s.exit(2, err.Error())
	}
	if request.DetailChanged && !request.Detail.Valid() {
		return ConnectResult{}, s.exit(2, fmt.Sprintf("--detail must be %q or %q", console.LevelRepositories, console.LevelFull))
	}
	if config.Installed() && request.DetailChanged && request.ConsoleURL == "" && request.SpaceHint == "" && !request.TaskKeyStdin && request.Machine == "" {
		return s.changeDetail(ctx, request, config, configPath)
	}
	consoleURL := strings.TrimSpace(request.ConsoleURL)
	if consoleURL == "" {
		consoleURL = config.URL
	}
	detail := config.Detail
	if request.DetailChanged {
		detail = request.Detail
	}
	machine := strings.TrimSpace(request.Machine)
	if remoteConfig, remoteErr := remotestate.LoadConfig(configPath); remoteErr == nil {
		if machine != "" && machine != remoteConfig.Machine {
			return ConnectResult{}, s.exit(2, fmt.Sprintf("--machine %q conflicts with remote.machine %q: omit --machine or use %q, because this machine already publishes to the remote store under that name", machine, remoteConfig.Machine, remoteConfig.Machine))
		}
		if machine == "" {
			machine = remoteConfig.Machine
		}
	} else if machine == "" && config.Machine != "" {
		machine = config.Machine
	}
	if machine == "" {
		machine = s.deps.MachineName(configPath)
	}
	machineID, err := s.deps.MachineID(request.ProjectsRoot)
	if err != nil {
		return ConnectResult{}, fmt.Errorf("resolve machine id: %w", err)
	}
	start := console.ConnectStartRequest{SchemaVersion: console.SchemaVersion, Machine: console.MachineRef{ID: machineID, Name: machine},
		WBVersion: s.deps.WBVersion, OS: s.deps.OS, Arch: s.deps.Arch, Detail: detail, SpaceHint: strings.TrimSpace(request.SpaceHint)}
	if err := start.Validate(); err != nil {
		return ConnectResult{}, s.exit(2, fmt.Sprintf("cannot connect machine %q: %v (pass a valid --machine)", machine, err))
	}
	piped, err := s.pipedTaskKey(request)
	if err != nil {
		return ConnectResult{}, err
	}
	client, err := s.deps.NewClient(consoleURL, "")
	if err != nil {
		return ConnectResult{}, s.exit(2, err.Error())
	}
	grant, err := client.Start(ctx, start)
	if err != nil {
		return ConnectResult{}, s.exit(1, "open a Console connection: "+err.Error())
	}
	_, _ = fmt.Fprintf(request.Notice, "To connect %s, open %s and enter the code %s (expires in %d minutes).\n",
		machine, grant.VerificationURI, grant.UserCode, max(1, grant.ExpiresIn/60))
	if request.CanOpen && !request.NoBrowser {
		if err := s.deps.OpenBrowser(grant.VerificationURIComplete); err != nil {
			_, _ = fmt.Fprintln(request.Notice, "Could not open a browser; open the address above yourself.")
		}
	}
	issued, err := s.poll(ctx, client, grant)
	if err != nil {
		return ConnectResult{}, err
	}
	credentialFile := filepath.Join(credentialsDir(configPath), "console-"+issued.Machine.Name+".token")
	if err := s.install(ctx, consoleURL, credentialFile, issued.Credential); err != nil {
		return ConnectResult{}, err
	}
	// Only once Console has accepted the credential does the task key change on
	// disk: a denied, expired or failed connect writes nothing.
	key, keyCreated, err := s.taskKey(configPath, piped)
	if err != nil {
		return ConnectResult{}, err
	}
	shared := make([]string, 0, len(issued.Shares))
	for _, share := range issued.Shares {
		shared = append(shared, share.SpaceID)
	}
	connection := wbconfig.ConsoleConnection{URL: consoleURL, Machine: issued.Machine.Name, MachineID: issued.Machine.ID, SpaceID: issued.PersonalSpaceID,
		SharedSpaceIDs: shared, CredentialFile: credentialFile, Detail: detail}
	if err := wbconfig.SetConsole(configPath, connection); err != nil {
		return ConnectResult{}, err
	}
	restarted, err := s.restart(ctx, request.ProjectsRoot, request.NoRestart)
	if err != nil {
		return ConnectResult{}, err
	}
	return ConnectResult{Machine: issued.Machine.Name, MachineID: issued.Machine.ID, ConsoleURL: consoleURL,
		PersonalSpaceID: issued.PersonalSpaceID, Shares: issued.Shares, Detail: detail, CredentialFile: credentialFile,
		TaskKeyID: key.ID(), TaskKeyCreated: keyCreated, ConfigPath: configPath, DaemonRestarted: restarted}, nil
}

func (s *Service) changeDetail(ctx context.Context, request ConnectRequest, config wbconfig.ConsoleConfig, configPath string) (ConnectResult, error) {
	key, created, err := consolepublish.LoadOrCreateTaskKey(TaskKeyPath(configPath), s.deps.Random)
	if err != nil {
		return ConnectResult{}, err
	}
	if err := wbconfig.SetConsoleDetail(configPath, request.Detail); err != nil {
		return ConnectResult{}, err
	}
	restarted, err := s.restart(ctx, request.ProjectsRoot, request.NoRestart)
	if err != nil {
		return ConnectResult{}, err
	}
	return ConnectResult{Machine: config.Machine, MachineID: config.MachineID, ConsoleURL: config.URL, PersonalSpaceID: config.SpaceID,
		Detail: request.Detail, CredentialFile: config.CredentialFile, TaskKeyID: key.ID(), TaskKeyCreated: created,
		ConfigPath: configPath, DetailOnly: true, DaemonRestarted: restarted}, nil
}

// pipedTaskKey reads and checks the key piped in with --task-key-stdin, before
// anything is sent, so a bad key fails fast; it is nil without the flag.
func (s *Service) pipedTaskKey(request ConnectRequest) (*consolepublish.TaskKey, error) {
	if !request.TaskKeyStdin {
		return nil, nil
	}
	text, err := credentialfile.ReadToken(request.Input)
	if err != nil {
		return nil, s.exit(2, "--task-key-stdin: expected one task key on stdin, as wb console task-key export writes it")
	}
	key, err := consolepublish.ParseTaskKey(text)
	if err != nil {
		return nil, s.exit(2, "--task-key-stdin: "+err.Error())
	}
	return &key, nil
}

// taskKey installs the piped key, or loads or creates this machine's
// (console-connect#req:task-keys-correlate-without-names).
func (s *Service) taskKey(configPath string, piped *consolepublish.TaskKey) (consolepublish.TaskKey, bool, error) {
	path := TaskKeyPath(configPath)
	if piped == nil {
		return consolepublish.LoadOrCreateTaskKey(path, s.deps.Random)
	}
	if err := consolepublish.InstallTaskKey(path, *piped); err != nil {
		if errors.Is(err, consolepublish.ErrTaskKeyMismatch) {
			return consolepublish.TaskKey{}, false, s.exit(1, err.Error()+": remove "+path+" first to adopt the piped one")
		}
		return consolepublish.TaskKey{}, false, err
	}
	return *piped, false, nil
}

func (s *Service) poll(ctx context.Context, client Client, grant console.ConnectStartResponse) (console.ConnectTokenResponse, error) {
	deadline := s.deps.Now().Add(time.Duration(grant.ExpiresIn) * time.Second)
	interval := time.Duration(grant.Interval) * time.Second
	for {
		if err := s.deps.Sleep(ctx, interval); err != nil {
			return console.ConnectTokenResponse{}, err
		}
		answer, err := client.Token(ctx, grant.DeviceCode)
		if err != nil {
			return console.ConnectTokenResponse{}, s.exit(1, "wait for approval: "+err.Error())
		}
		switch answer.Error {
		case "":
			return answer, nil
		case console.GrantSlowDown:
			interval += 5 * time.Second
		case console.GrantAccessDenied:
			return console.ConnectTokenResponse{}, s.exit(1, "the connection was denied in the browser; nothing was changed")
		case console.GrantExpired:
			return console.ConnectTokenResponse{}, s.exit(1, "the code expired before it was approved; run wb console connect again")
		}
		if !s.deps.Now().Before(deadline) {
			return console.ConnectTokenResponse{}, s.exit(1, "the code expired before it was approved; run wb console connect again")
		}
	}
}

// install stages the credential, verifies it with Console, and only then moves
// it into place, so a credential Console does not accept is never installed.
func (s *Service) install(ctx context.Context, consoleURL, credentialFile, credential string) error {
	pending := credentialFile + ".pending"
	if err := credentialfile.ReplacePrivate(pending, credential); err != nil {
		return err
	}
	defer func() { _ = os.Remove(pending) }()
	verifier, err := s.deps.NewClient(consoleURL, pending)
	if err != nil {
		return err
	}
	if _, err := verifier.Self(ctx); err != nil {
		return s.exit(1, "verify the Console credential: "+err.Error())
	}
	if err := filewrite.Rename(pending, credentialFile, nil); err != nil {
		return fmt.Errorf("install the Console credential: %w", err)
	}
	return nil
}

// DisconnectResult is what disconnect reports.
type DisconnectResult struct {
	Revoked         bool   `json:"revoked"`
	CredentialFile  string `json:"credential_file"`
	ConfigPath      string `json:"config_path"`
	DaemonRestarted bool   `json:"daemon_restarted"`
}

// Disconnect revokes at Console, then removes the credential and the console:
// fields (console-connect#req:disconnect-revokes). When Console cannot be reached
// it still removes them locally and reports revoked=false.
func (s *Service) Disconnect(ctx context.Context, projectsRoot string, noRestart bool) (DisconnectResult, error) {
	configPath := s.deps.ConfigPath()
	config, err := wbconfig.LoadConsole(configPath)
	if err != nil {
		return DisconnectResult{}, s.exit(2, err.Error())
	}
	if !config.Installed() {
		return DisconnectResult{}, s.exit(1, "this machine is not connected to Console")
	}
	result := DisconnectResult{CredentialFile: config.CredentialFile, ConfigPath: configPath}
	client, err := s.deps.NewClient(config.URL, config.CredentialFile)
	if err == nil {
		err = client.Revoke(ctx)
	}
	result.Revoked = err == nil || consoleclient.CodeOf(err) == console.ErrorRevoked
	if err := os.Remove(config.CredentialFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("remove the Console credential: %w", err)
	}
	if err := wbconfig.ClearConsole(configPath); err != nil {
		return result, err
	}
	if result.DaemonRestarted, err = s.restart(ctx, projectsRoot, noRestart); err != nil {
		return result, err
	}
	return result, nil
}

// StatusResult is `wb console status --json`.
type StatusResult struct {
	Connected       bool              `json:"connected"`
	Paused          bool              `json:"paused,omitempty"`
	Problem         string            `json:"problem,omitempty"`
	ConsoleURL      string            `json:"console_url,omitempty"`
	Machine         string            `json:"machine,omitempty"`
	MachineID       string            `json:"machine_id,omitempty"`
	PersonalSpaceID string            `json:"personal_space_id,omitempty"`
	Shares          []console.Share   `json:"shares,omitempty"`
	Detail          console.Level     `json:"detail,omitempty"`
	LastSnapshotAt  *time.Time        `json:"last_snapshot_at,omitempty"`
	LastHeartbeatAt *time.Time        `json:"last_heartbeat_at,omitempty"`
	ConsoleError    console.ErrorCode `json:"console_error,omitempty"`
	Fix             string            `json:"fix,omitempty"`
}

// Status reads the configuration and Console's record of this machine. Not
// being connected, or a Console error, is reported in the result; the command
// turns either into exit 1.
func (s *Service) Status(ctx context.Context) (StatusResult, error) {
	config, err := wbconfig.LoadConsole(s.deps.ConfigPath())
	if err != nil {
		return StatusResult{}, s.exit(2, err.Error())
	}
	if !config.Installed() {
		return StatusResult{Fix: "wb console connect"}, nil
	}
	result := StatusResult{Connected: true, Paused: !config.Enabled, ConsoleURL: config.URL, Machine: config.Machine, MachineID: config.MachineID,
		PersonalSpaceID: config.SpaceID, Detail: config.Detail}
	client, err := s.deps.NewClient(config.URL, config.CredentialFile)
	var self console.MachineSelf
	if err == nil {
		self, err = client.Self(ctx)
	}
	if errors.Is(err, consoleclient.ErrCredential) {
		// The problem is on this machine, not on the way to Console.
		result.Problem = "the credential file " + config.CredentialFile + " is missing, readable by other users, or not one token"
		result.Fix = "chmod 600 " + config.CredentialFile + ", or wb console connect"
		return result, nil
	}
	if err != nil {
		result.ConsoleError = consoleclient.CodeOf(err)
		if result.ConsoleError == "" {
			result.ConsoleError = console.ErrorUnreachable
		}
		if result.ConsoleError == console.ErrorRevoked {
			result.Fix = "wb console connect"
		}
		return result, nil
	}
	if self.Machine.Name != "" {
		result.Machine = self.Machine.Name
	}
	result.PersonalSpaceID, result.Shares = self.PersonalSpaceID, self.Shares
	if !self.LastSnapshotAt.IsZero() {
		result.LastSnapshotAt = &self.LastSnapshotAt
	}
	if !self.LastHeartbeatAt.IsZero() {
		result.LastHeartbeatAt = &self.LastHeartbeatAt
	}
	return result, nil
}

// ExportTaskKey writes the task key for the person's next machine, only to a
// non-terminal stdout.
func (s *Service) ExportTaskKey(out io.Writer, stdoutIsTerminal bool) error {
	if stdoutIsTerminal {
		return s.exit(2, "refusing to print the task key to a terminal; pipe it, for example: wb console task-key export | ssh vm1 wb console connect --task-key-stdin")
	}
	path := TaskKeyPath(s.deps.ConfigPath())
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return s.exit(1, "this machine has no Console task key yet; run wb console connect first")
	}
	key, _, err := consolepublish.LoadOrCreateTaskKey(path, nil)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, key.Text())
	return err
}

// PushResult is `wb console push --json`.
type PushResult struct {
	ConsoleURL string        `json:"console_url"`
	Detail     console.Level `json:"detail"`
	Hash       string        `json:"hash"`
	AcceptedAt time.Time     `json:"accepted_at"`
	Heartbeat  bool          `json:"heartbeat"`
	// Warnings are problems that did not stop the push, such as a `full`
	// push sent without its repositories copy because the task key is unusable.
	Warnings []string `json:"warnings,omitempty"`
}

// Push publishes this machine's state now, read from its running daemon and
// reduced exactly as the daemon's own publisher reduces it, then sends a
// heartbeat. Without a running daemon there is nothing to read: exit 1.
func (s *Service) Push(ctx context.Context, projectsRoot string) (PushResult, error) {
	configPath := s.deps.ConfigPath()
	config, err := wbconfig.LoadConsole(configPath)
	if err != nil {
		return PushResult{}, s.exit(2, err.Error())
	}
	if !config.Installed() {
		return PushResult{}, s.exit(1, "this machine is not connected to Console; run wb console connect")
	}
	if !config.Enabled {
		return PushResult{}, s.exit(1, "publishing to Console is paused (console.enabled: false); set it to true to push")
	}
	exported := s.deps.Export(ctx, projectsRoot)
	switch exported.Failure {
	case "":
	case cockpitrun.ExportFailure(fleet.ErrorDaemonNotRunning):
		return PushResult{}, s.exit(1, "the WB daemon is not running, so there is no state to publish; start it with wb daemon start")
	default:
		return PushResult{}, s.exit(1, "the daemon's export failed: "+string(exported.Failure))
	}
	var envelope fleet.Envelope
	if err := json.Unmarshal(exported.Body, &envelope); err != nil {
		return PushResult{}, fmt.Errorf("read the daemon's export: %w", err)
	}
	var warnings []string
	key, _, err := consolepublish.LoadOrCreateTaskKey(TaskKeyPath(configPath), s.deps.Random)
	if err != nil {
		if config.Detail != console.LevelFull {
			return PushResult{}, err
		}
		// At `full` the key only builds the repositories copy, so an unusable
		// key costs the copy, not the publish.
		key = consolepublish.TaskKey{}
		warnings = append(warnings, "the Console task key is unusable, so the full snapshot is sent without its repositories copy: "+err.Error())
	}
	snapshot, err := consolepublish.Reduce(envelope, exported.Throughput, config.Detail, key)
	if err != nil {
		return PushResult{}, s.exit(1, "nothing to publish: "+err.Error())
	}
	client, err := s.deps.NewClient(config.URL, config.CredentialFile)
	if err != nil {
		return PushResult{}, s.exit(2, err.Error())
	}
	now := s.deps.Now()
	_, receipt, fellBack, err := consolepublish.PublishFalling(ctx, client, snapshot, now)
	if fellBack {
		warnings = append(warnings, consolepublish.FallbackWarning)
	}
	if err != nil {
		return PushResult{}, s.exit(1, "publish to Console: "+err.Error())
	}
	beat := client.Heartbeat(ctx, console.HeartbeatRequest{SchemaVersion: console.SchemaVersion, ObservedAt: now,
		WBVersion: s.deps.WBVersion, LastSnapshotHash: receipt.Hash,
		IntervalSeconds: int(config.HeartbeatInterval / time.Second)}) == nil
	return PushResult{ConsoleURL: config.URL, Detail: config.Detail, Hash: receipt.Hash, AcceptedAt: receipt.AcceptedAt,
		Heartbeat: beat, Warnings: warnings}, nil
}
