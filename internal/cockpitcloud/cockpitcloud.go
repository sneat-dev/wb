// Package cockpitcloud implements `wb cockpit` cloud commands (spec/features/cockpit-connect):
// the browser-approved connection of this machine to Sneat Dev Cockpit, its status,
// pushing state, disconnection, and the hand-over of the person's task key.
package cockpitcloud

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

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitclient"
	"github.com/sneat-dev/wb/internal/cockpitpublish"
	"github.com/sneat-dev/wb/internal/cockpitrun"
	"github.com/sneat-dev/wb/internal/credentialfile"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// Client is the part of the Cockpit client these commands use.
type Client interface {
	Start(context.Context, cockpit.ConnectStartRequest) (cockpit.ConnectStartResponse, error)
	Token(context.Context, string) (cockpit.ConnectTokenResponse, error)
	Self(context.Context) (cockpit.MachineSelf, error)
	Revoke(context.Context) error
	Publish(context.Context, cockpit.SnapshotRequest) (cockpit.SnapshotReceipt, error)
	Heartbeat(context.Context, cockpit.HeartbeatRequest) error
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

// NewClient is the production NewClient.
func NewClient(url, credentialFile string) (Client, error) {
	return cockpitclient.New(url, cockpitclient.Options{CredentialFile: credentialFile})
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
	return filepath.Join(credentialsDir(configPath), cockpitpublish.TaskKeyFile)
}

// ConnectRequest is `wb cockpit connect`.
type ConnectRequest struct {
	ProjectsRoot  string
	CockpitURL    string
	Machine       string
	Detail        cockpit.Level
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
	CockpitURL      string          `json:"cockpit_url"`
	PersonalSpaceID string          `json:"personal_space_id"`
	Shares          []cockpit.Share `json:"shares,omitempty"`
	Detail          cockpit.Level   `json:"detail"`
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
		return false, fmt.Errorf("cockpit settings saved, but daemon restart failed: %w", err)
	}
	return true, nil
}

// Connect enrolls this machine (cockpit-connect#req:device-code-enrollment), or,
// on a connected machine given only --detail, changes its detail level.
func (s *Service) Connect(ctx context.Context, request ConnectRequest) (ConnectResult, error) {
	configPath := s.deps.ConfigPath()
	config, err := wbconfig.LoadCockpitCloud(configPath)
	if err != nil {
		return ConnectResult{}, s.exit(2, err.Error())
	}
	if request.DetailChanged && !request.Detail.Valid() {
		return ConnectResult{}, s.exit(2, fmt.Sprintf("--detail must be %q or %q", cockpit.LevelRepositories, cockpit.LevelFull))
	}
	if config.Installed() && request.DetailChanged && request.CockpitURL == "" && request.SpaceHint == "" && !request.TaskKeyStdin && request.Machine == "" {
		return s.changeDetail(ctx, request, config, configPath)
	}
	cockpitURL := strings.TrimSpace(request.CockpitURL)
	if cockpitURL == "" {
		cockpitURL = config.URL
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
	start := cockpit.ConnectStartRequest{SchemaVersion: cockpit.SchemaVersion, Machine: cockpit.MachineRef{ID: machineID, Name: machine},
		WBVersion: s.deps.WBVersion, OS: s.deps.OS, Arch: s.deps.Arch, Detail: detail, SpaceHint: strings.TrimSpace(request.SpaceHint)}
	if err := start.Validate(); err != nil {
		return ConnectResult{}, s.exit(2, fmt.Sprintf("cannot connect machine %q: %v (pass a valid --machine)", machine, err))
	}
	piped, err := s.pipedTaskKey(request)
	if err != nil {
		return ConnectResult{}, err
	}
	client, err := s.deps.NewClient(cockpitURL, "")
	if err != nil {
		return ConnectResult{}, s.exit(2, err.Error())
	}
	grant, err := client.Start(ctx, start)
	if err != nil {
		return ConnectResult{}, s.exit(1, "open a Cockpit connection: "+err.Error())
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
	credentialFile := filepath.Join(credentialsDir(configPath), "cockpit-"+issued.Machine.Name+".token")
	if err := s.install(ctx, cockpitURL, credentialFile, issued.Credential); err != nil {
		return ConnectResult{}, err
	}
	// Only once Cockpit has accepted the credential does the task key change on
	// disk: a denied, expired or failed connect writes nothing.
	key, keyCreated, err := s.taskKey(configPath, piped)
	if err != nil {
		return ConnectResult{}, err
	}
	shared := make([]string, 0, len(issued.Shares))
	for _, share := range issued.Shares {
		shared = append(shared, share.SpaceID)
	}
	connection := wbconfig.CockpitCloudConnection{URL: cockpitURL, Machine: issued.Machine.Name, MachineID: issued.Machine.ID, SpaceID: issued.PersonalSpaceID,
		SharedSpaceIDs: shared, CredentialFile: credentialFile, Detail: detail}
	if err := wbconfig.SetCockpitCloud(configPath, connection); err != nil {
		return ConnectResult{}, err
	}
	restarted, err := s.restart(ctx, request.ProjectsRoot, request.NoRestart)
	if err != nil {
		return ConnectResult{}, err
	}
	return ConnectResult{Machine: issued.Machine.Name, MachineID: issued.Machine.ID, CockpitURL: cockpitURL,
		PersonalSpaceID: issued.PersonalSpaceID, Shares: issued.Shares, Detail: detail, CredentialFile: credentialFile,
		TaskKeyID: key.ID(), TaskKeyCreated: keyCreated, ConfigPath: configPath, DaemonRestarted: restarted}, nil
}

func (s *Service) changeDetail(ctx context.Context, request ConnectRequest, config wbconfig.CockpitCloudConfig, configPath string) (ConnectResult, error) {
	key, created, err := cockpitpublish.LoadOrCreateTaskKey(TaskKeyPath(configPath), s.deps.Random)
	if err != nil {
		return ConnectResult{}, err
	}
	if err := wbconfig.SetCockpitCloudDetail(configPath, request.Detail); err != nil {
		return ConnectResult{}, err
	}
	restarted, err := s.restart(ctx, request.ProjectsRoot, request.NoRestart)
	if err != nil {
		return ConnectResult{}, err
	}
	return ConnectResult{Machine: config.Machine, MachineID: config.MachineID, CockpitURL: config.URL, PersonalSpaceID: config.SpaceID,
		Detail: request.Detail, CredentialFile: config.CredentialFile, TaskKeyID: key.ID(), TaskKeyCreated: created,
		ConfigPath: configPath, DetailOnly: true, DaemonRestarted: restarted}, nil
}

// pipedTaskKey reads and checks the key piped in with --task-key-stdin, before
// anything is sent, so a bad key fails fast; it is nil without the flag.
func (s *Service) pipedTaskKey(request ConnectRequest) (*cockpitpublish.TaskKey, error) {
	if !request.TaskKeyStdin {
		return nil, nil
	}
	text, err := credentialfile.ReadToken(request.Input)
	if err != nil {
		return nil, s.exit(2, "--task-key-stdin: expected one task key on stdin, as wb cockpit task-key export writes it")
	}
	key, err := cockpitpublish.ParseTaskKey(text)
	if err != nil {
		return nil, s.exit(2, "--task-key-stdin: "+err.Error())
	}
	return &key, nil
}

// taskKey installs the piped key, or loads or creates this machine's
// (cockpit-connect#req:task-keys-correlate-without-names).
func (s *Service) taskKey(configPath string, piped *cockpitpublish.TaskKey) (cockpitpublish.TaskKey, bool, error) {
	path := TaskKeyPath(configPath)
	if piped == nil {
		return cockpitpublish.LoadOrCreateTaskKey(path, s.deps.Random)
	}
	if err := cockpitpublish.InstallTaskKey(path, *piped); err != nil {
		if errors.Is(err, cockpitpublish.ErrTaskKeyMismatch) {
			return cockpitpublish.TaskKey{}, false, s.exit(1, err.Error()+": remove "+path+" first to adopt the piped one")
		}
		return cockpitpublish.TaskKey{}, false, err
	}
	return *piped, false, nil
}

func (s *Service) poll(ctx context.Context, client Client, grant cockpit.ConnectStartResponse) (cockpit.ConnectTokenResponse, error) {
	deadline := s.deps.Now().Add(time.Duration(grant.ExpiresIn) * time.Second)
	interval := time.Duration(grant.Interval) * time.Second
	for {
		if err := s.deps.Sleep(ctx, interval); err != nil {
			return cockpit.ConnectTokenResponse{}, err
		}
		answer, err := client.Token(ctx, grant.DeviceCode)
		if err != nil {
			return cockpit.ConnectTokenResponse{}, s.exit(1, "wait for approval: "+err.Error())
		}
		switch answer.Error {
		case "":
			return answer, nil
		case cockpit.GrantSlowDown:
			interval += 5 * time.Second
		case cockpit.GrantAccessDenied:
			return cockpit.ConnectTokenResponse{}, s.exit(1, "the connection was denied in the browser; nothing was changed")
		case cockpit.GrantExpired:
			return cockpit.ConnectTokenResponse{}, s.exit(1, "the code expired before it was approved; run wb cockpit connect again")
		}
		if !s.deps.Now().Before(deadline) {
			return cockpit.ConnectTokenResponse{}, s.exit(1, "the code expired before it was approved; run wb cockpit connect again")
		}
	}
}

// install stages the credential, verifies it with Cockpit, and only then moves
// it into place, so a credential Cockpit does not accept is never installed.
func (s *Service) install(ctx context.Context, cockpitURL, credentialFile, credential string) error {
	pending := credentialFile + ".pending"
	if err := credentialfile.ReplacePrivate(pending, credential); err != nil {
		return err
	}
	defer func() { _ = os.Remove(pending) }()
	verifier, err := s.deps.NewClient(cockpitURL, pending)
	if err != nil {
		return err
	}
	if _, err := verifier.Self(ctx); err != nil {
		return s.exit(1, "verify the Cockpit credential: "+err.Error())
	}
	if err := filewrite.Rename(pending, credentialFile, nil); err != nil {
		return fmt.Errorf("install the Cockpit credential: %w", err)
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

// Disconnect revokes at Cockpit, then removes the credential and the cockpit.cloud:
// fields (cockpit-connect#req:disconnect-revokes). When Cockpit cannot be reached
// it still removes them locally and reports revoked=false.
func (s *Service) Disconnect(ctx context.Context, projectsRoot string, noRestart bool) (DisconnectResult, error) {
	configPath := s.deps.ConfigPath()
	config, err := wbconfig.LoadCockpitCloud(configPath)
	if err != nil {
		return DisconnectResult{}, s.exit(2, err.Error())
	}
	if !config.Installed() {
		return DisconnectResult{}, s.exit(1, "this machine is not connected to Cockpit")
	}
	result := DisconnectResult{CredentialFile: config.CredentialFile, ConfigPath: configPath}
	client, err := s.deps.NewClient(config.URL, config.CredentialFile)
	if err == nil {
		err = client.Revoke(ctx)
	}
	result.Revoked = err == nil || cockpitclient.CodeOf(err) == cockpit.ErrorRevoked
	if err := os.Remove(config.CredentialFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("remove the Cockpit credential: %w", err)
	}
	if err := wbconfig.ClearCockpitCloud(configPath); err != nil {
		return result, err
	}
	if result.DaemonRestarted, err = s.restart(ctx, projectsRoot, noRestart); err != nil {
		return result, err
	}
	return result, nil
}

// StatusResult is `wb cockpit status --json`.
type StatusResult struct {
	Connected       bool              `json:"connected"`
	Paused          bool              `json:"paused,omitempty"`
	Problem         string            `json:"problem,omitempty"`
	CockpitURL      string            `json:"cockpit_url,omitempty"`
	Machine         string            `json:"machine,omitempty"`
	MachineID       string            `json:"machine_id,omitempty"`
	PersonalSpaceID string            `json:"personal_space_id,omitempty"`
	Shares          []cockpit.Share   `json:"shares,omitempty"`
	Detail          cockpit.Level     `json:"detail,omitempty"`
	LastSnapshotAt  *time.Time        `json:"last_snapshot_at,omitempty"`
	LastHeartbeatAt *time.Time        `json:"last_heartbeat_at,omitempty"`
	CockpitError    cockpit.ErrorCode `json:"cockpit_error,omitempty"`
	Fix             string            `json:"fix,omitempty"`
}

// Status reads the configuration and Cockpit's record of this machine. Not
// being connected, or a Cockpit error, is reported in the result; the command
// turns either into exit 1.
func (s *Service) Status(ctx context.Context) (StatusResult, error) {
	config, err := wbconfig.LoadCockpitCloud(s.deps.ConfigPath())
	if err != nil {
		return StatusResult{}, s.exit(2, err.Error())
	}
	if !config.Installed() {
		return StatusResult{Fix: "wb cockpit connect"}, nil
	}
	result := StatusResult{Connected: true, Paused: !config.Enabled, CockpitURL: config.URL, Machine: config.Machine, MachineID: config.MachineID,
		PersonalSpaceID: config.SpaceID, Detail: config.Detail}
	client, err := s.deps.NewClient(config.URL, config.CredentialFile)
	var self cockpit.MachineSelf
	if err == nil {
		self, err = client.Self(ctx)
	}
	if errors.Is(err, cockpitclient.ErrCredential) {
		// The problem is on this machine, not on the way to Cockpit.
		result.Problem = "the credential file " + config.CredentialFile + " is missing, readable by other users, or not one token"
		result.Fix = "chmod 600 " + config.CredentialFile + ", or wb cockpit connect"
		return result, nil
	}
	if err != nil {
		result.CockpitError = cockpitclient.CodeOf(err)
		if result.CockpitError == "" {
			result.CockpitError = cockpit.ErrorUnreachable
		}
		if result.CockpitError == cockpit.ErrorRevoked {
			result.Fix = "wb cockpit connect"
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
		return s.exit(2, "refusing to print the task key to a terminal; pipe it, for example: wb cockpit task-key export | ssh vm1 wb cockpit connect --task-key-stdin")
	}
	path := TaskKeyPath(s.deps.ConfigPath())
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return s.exit(1, "this machine has no Cockpit task key yet; run wb cockpit connect first")
	}
	key, _, err := cockpitpublish.LoadOrCreateTaskKey(path, nil)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, key.Text())
	return err
}

// PushResult is `wb cockpit push --json`.
type PushResult struct {
	CockpitURL string        `json:"cockpit_url"`
	Detail     cockpit.Level `json:"detail"`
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
	config, err := wbconfig.LoadCockpitCloud(configPath)
	if err != nil {
		return PushResult{}, s.exit(2, err.Error())
	}
	if !config.Installed() {
		return PushResult{}, s.exit(1, "this machine is not connected to Cockpit; run wb cockpit connect")
	}
	if !config.Enabled {
		return PushResult{}, s.exit(1, "publishing to Cockpit is paused (cockpit.cloud.enabled: false); set it to true to push")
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
	key, _, err := cockpitpublish.LoadOrCreateTaskKey(TaskKeyPath(configPath), s.deps.Random)
	if err != nil {
		if config.Detail != cockpit.LevelFull {
			return PushResult{}, err
		}
		// At `full` the key only builds the repositories copy, so an unusable
		// key costs the copy, not the publish.
		key = cockpitpublish.TaskKey{}
		warnings = append(warnings, "the Cockpit task key is unusable, so the full snapshot is sent without its repositories copy: "+err.Error())
	}
	snapshot, err := cockpitpublish.Reduce(envelope, exported.Throughput, config.Detail, key)
	if err != nil {
		return PushResult{}, s.exit(1, "nothing to publish: "+err.Error())
	}
	client, err := s.deps.NewClient(config.URL, config.CredentialFile)
	if err != nil {
		return PushResult{}, s.exit(2, err.Error())
	}
	now := s.deps.Now()
	_, receipt, fellBack, err := cockpitpublish.PublishFalling(ctx, client, snapshot, now)
	if fellBack {
		warnings = append(warnings, cockpitpublish.FallbackWarning)
	}
	if err != nil {
		return PushResult{}, s.exit(1, "publish to Cockpit: "+err.Error())
	}
	beat := client.Heartbeat(ctx, cockpit.HeartbeatRequest{SchemaVersion: cockpit.SchemaVersion, ObservedAt: now,
		WBVersion: s.deps.WBVersion, LastSnapshotHash: receipt.Hash,
		IntervalSeconds: int(config.HeartbeatInterval / time.Second)}) == nil
	return PushResult{CockpitURL: config.URL, Detail: config.Detail, Hash: receipt.Hash, AcceptedAt: receipt.AcceptedAt,
		Heartbeat: beat, Warnings: warnings}, nil
}
