package wbconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sneat-dev/wb/api/console"
	"github.com/sneat-dev/wb/internal/hubaddress"
	"gopkg.in/yaml.v3"
)

// Console intervals (console-connect#req:publish-on-change, console-connect#req:heartbeat).
const (
	DefaultConsolePublishMinInterval = 60 * time.Second
	MinConsolePublishMinInterval     = 30 * time.Second
	DefaultConsoleHeartbeatInterval  = 5 * time.Minute
	MinConsoleHeartbeatInterval      = time.Minute
	// MaxConsoleHeartbeatInterval is the longest interval a heartbeat may report
	// (api/console MaxHeartbeatIntervalSeconds).
	MaxConsoleHeartbeatInterval = 24 * time.Hour
)

// ConsoleConfig is the `console:` section (console-connect#req:console-configuration).
type ConsoleConfig struct {
	URL                string
	Machine            string
	MachineID          string
	SpaceID            string
	SharedSpaceIDs     []string
	CredentialFile     string
	Detail             console.Level
	Enabled            bool
	PublishMinInterval time.Duration
	HeartbeatInterval  time.Duration
}

// Connected reports whether the section names an installed machine
// credential; only then may the daemon make a Console request.
func (config ConsoleConfig) Connected() bool {
	return config.Enabled && config.Installed()
}

// Installed reports whether a machine credential is configured, whether or
// not publishing is paused with enabled: false. Disconnect and status act on
// an installed credential.
func (config ConsoleConfig) Installed() bool {
	return config.CredentialFile != "" && config.MachineID != ""
}

// DefaultConsoleConfig is the configuration of a machine never connected.
func DefaultConsoleConfig() ConsoleConfig {
	return ConsoleConfig{URL: console.DefaultURL, Detail: console.LevelRepositories, Enabled: true,
		PublishMinInterval: DefaultConsolePublishMinInterval, HeartbeatInterval: DefaultConsoleHeartbeatInterval}
}

type consoleSection struct {
	URL            *string  `yaml:"url"`
	Machine        *string  `yaml:"machine"`
	MachineID      *string  `yaml:"machine_id"`
	SpaceID        *string  `yaml:"space_id"`
	SharedSpaceIDs []string `yaml:"shared_space_ids"`
	CredentialFile *string  `yaml:"credential_file"`
	Detail         *string  `yaml:"detail"`
	Enabled        *bool    `yaml:"enabled"`
	Publish        *struct {
		MinInterval *string `yaml:"min_interval"`
	} `yaml:"publish"`
	Heartbeat *struct {
		Interval *string `yaml:"interval"`
	} `yaml:"heartbeat"`
}

var (
	consoleMachineID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	consoleName      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// consoleInterval parses a duration, raising one below floor to floor as
// remote.publish.interval does.
func consoleInterval(key string, raw *string, fallback, floor time.Duration) (time.Duration, error) {
	if raw == nil {
		return fallback, nil
	}
	interval, err := time.ParseDuration(strings.TrimSpace(*raw))
	if err != nil || interval <= 0 {
		return 0, fmt.Errorf("console.%s must be a positive duration such as 5m, got %q", key, *raw)
	}
	return max(interval, floor), nil
}

func parseConsole(raw []byte) (ConsoleConfig, error) {
	var file struct {
		Console yaml.Node `yaml:"console"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return ConsoleConfig{}, fmt.Errorf("parse config: %w", err)
	}
	config := DefaultConsoleConfig()
	if file.Console.Kind == 0 {
		return config, nil
	}
	subtree, _ := yaml.Marshal(&file.Console)
	decoder := yaml.NewDecoder(bytes.NewReader(subtree))
	decoder.KnownFields(true)
	var section consoleSection
	if err := decoder.Decode(&section); err != nil && !errors.Is(err, io.EOF) {
		return ConsoleConfig{}, fmt.Errorf("parse console section: %w", err)
	}
	if section.URL != nil {
		config.URL = strings.TrimSpace(*section.URL)
		if !hubaddress.Valid(config.URL) {
			return ConsoleConfig{}, fmt.Errorf("console.url must be https, or http on a loopback host, with no path, got %q", config.URL)
		}
		config.URL = hubaddress.Origin(config.URL)
	}
	if section.Machine != nil {
		config.Machine = strings.TrimSpace(*section.Machine)
		if !consoleName.MatchString(config.Machine) {
			return ConsoleConfig{}, fmt.Errorf("console.machine %q is not a valid machine name", config.Machine)
		}
	}
	if section.MachineID != nil {
		config.MachineID = strings.TrimSpace(*section.MachineID)
		if !consoleMachineID.MatchString(config.MachineID) {
			return ConsoleConfig{}, errors.New("console.machine_id must be 32 lower-case hex characters")
		}
	}
	for _, id := range append([]string{deref(section.SpaceID)}, section.SharedSpaceIDs...) {
		if id != "" && !consoleName.MatchString(id) {
			return ConsoleConfig{}, fmt.Errorf("console space id %q is not a valid space id", id)
		}
	}
	config.SpaceID, config.SharedSpaceIDs = deref(section.SpaceID), section.SharedSpaceIDs
	if section.CredentialFile != nil {
		config.CredentialFile = strings.TrimSpace(*section.CredentialFile)
		if !filepath.IsAbs(config.CredentialFile) {
			return ConsoleConfig{}, errors.New("console.credential_file must be an absolute path")
		}
	}
	if section.Detail != nil {
		config.Detail = console.Level(strings.TrimSpace(*section.Detail))
		if !config.Detail.Valid() {
			return ConsoleConfig{}, fmt.Errorf("console.detail must be %q or %q, got %q", console.LevelRepositories, console.LevelFull, *section.Detail)
		}
	}
	if section.Enabled != nil {
		config.Enabled = *section.Enabled
	}
	var err error
	if section.Publish != nil {
		if config.PublishMinInterval, err = consoleInterval("publish.min_interval", section.Publish.MinInterval,
			DefaultConsolePublishMinInterval, MinConsolePublishMinInterval); err != nil {
			return ConsoleConfig{}, err
		}
	}
	if section.Heartbeat != nil {
		if config.HeartbeatInterval, err = consoleInterval("heartbeat.interval", section.Heartbeat.Interval,
			DefaultConsoleHeartbeatInterval, MinConsoleHeartbeatInterval); err != nil {
			return ConsoleConfig{}, err
		}
		if config.HeartbeatInterval > MaxConsoleHeartbeatInterval {
			// Console derives a machine's freshness from the interval it reports,
			// which the contract caps at a day: a longer one would show the
			// machine offline for part of every cycle.
			return ConsoleConfig{}, fmt.Errorf("console.heartbeat.interval must be at most %s, got %q", MaxConsoleHeartbeatInterval, *section.Heartbeat.Interval)
		}
	}
	return config, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// LoadConsole reads the `console:` section of the configuration at path.
func LoadConsole(path string) (ConsoleConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultConsoleConfig(), nil
	}
	if err != nil {
		return ConsoleConfig{}, fmt.Errorf("read config %s: %w", path, err)
	}
	config, err := parseConsole(raw)
	if err != nil {
		return ConsoleConfig{}, fmt.Errorf("config %s: %w", path, err)
	}
	return config, nil
}

// ConsoleConnection is what `wb console connect` owns in the `console:` section.
type ConsoleConnection struct {
	URL            string
	Machine        string
	MachineID      string
	SpaceID        string
	SharedSpaceIDs []string
	CredentialFile string
	Detail         console.Level
}

// consoleOwnedKeys are the keys SetConsole writes and ClearConsole removes; enabled
// and the intervals are the operator's.
var consoleOwnedKeys = []string{"url", "machine", "machine_id", "space_id", "shared_space_ids", "credential_file", "detail"}

// SetConsole atomically writes only the `console:` keys connect owns, keeping
// every other setting (console-connect#req:credential-installed-privately).
func SetConsole(path string, connection ConsoleConnection) error {
	document, root, err := loadDocument(path)
	if err != nil {
		return err
	}
	consoleNode, err := section(path, root, "console")
	if err != nil {
		return err
	}
	setMappingScalar(consoleNode, "url", connection.URL)
	setMappingScalar(consoleNode, "machine", connection.Machine)
	setMappingScalar(consoleNode, "machine_id", connection.MachineID)
	setMappingScalar(consoleNode, "space_id", connection.SpaceID)
	removeMappingKey(consoleNode, "shared_space_ids")
	if len(connection.SharedSpaceIDs) > 0 {
		list := &yaml.Node{Kind: yaml.SequenceNode}
		for _, id := range connection.SharedSpaceIDs {
			list.Content = append(list.Content, scalar(id))
		}
		consoleNode.Content = append(consoleNode.Content, scalar("shared_space_ids"), list)
	}
	setMappingScalar(consoleNode, "credential_file", connection.CredentialFile)
	setMappingScalar(consoleNode, "detail", string(connection.Detail))
	return writeDocument(path, document, nil)
}

// SetConsoleDetail changes only `console.detail`.
func SetConsoleDetail(path string, detail console.Level) error {
	document, root, err := loadDocument(path)
	if err != nil {
		return err
	}
	consoleNode, err := section(path, root, "console")
	if err != nil {
		return err
	}
	setMappingScalar(consoleNode, "detail", string(detail))
	return writeDocument(path, document, nil)
}

// ClearConsole removes the keys connect owns, and the section when nothing else
// is left in it (console-connect#req:disconnect-revokes). A missing file or
// section is already clear.
func ClearConsole(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	document, root, err := loadDocument(path)
	if err != nil {
		return err
	}
	consoleNode := mappingValue(root, "console")
	if consoleNode == nil {
		return nil
	}
	if consoleNode.Kind == yaml.MappingNode {
		for _, key := range consoleOwnedKeys {
			removeMappingKey(consoleNode, key)
		}
	}
	if consoleNode.Kind != yaml.MappingNode || len(consoleNode.Content) == 0 {
		removeMappingKey(root, "console")
	}
	return writeDocument(path, document, nil)
}

func removeMappingKey(mapping *yaml.Node, key string) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
			return
		}
	}
}
