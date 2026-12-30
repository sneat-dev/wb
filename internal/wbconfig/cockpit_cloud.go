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

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/hubaddress"
	"gopkg.in/yaml.v3"
)

// Cockpit Cloud intervals (cockpit-connect#req:publish-on-change, cockpit-connect#req:heartbeat).
const (
	// DefaultCockpitCloudPublishMinInterval keeps a machine whose fleet changes
	// all the time within the 12 snapshots an hour hosted Cockpit accepts.
	DefaultCockpitCloudPublishMinInterval = 5 * time.Minute
	MinCockpitCloudPublishMinInterval     = 30 * time.Second
	DefaultCockpitCloudHeartbeatInterval  = 5 * time.Minute
	MinCockpitCloudHeartbeatInterval      = time.Minute
	// MaxCockpitCloudHeartbeatInterval is the longest interval a heartbeat may
	// report (api/cockpit MaxHeartbeatIntervalSeconds).
	MaxCockpitCloudHeartbeatInterval = 24 * time.Hour
)

// CockpitCloudConfig is the `cockpit.cloud:` section (cockpit-connect#req:cockpit-configuration).
type CockpitCloudConfig struct {
	URL                string
	Machine            string
	MachineID          string
	SpaceID            string
	SharedSpaceIDs     []string
	CredentialFile     string
	Detail             cockpit.Level
	Enabled            bool
	PublishMinInterval time.Duration
	HeartbeatInterval  time.Duration
}

// Connected reports whether the section names an installed machine
// credential; only then may the daemon make a Cockpit Cloud request.
func (config CockpitCloudConfig) Connected() bool {
	return config.Enabled && config.Installed()
}

// Installed reports whether a machine credential is configured, whether or
// not publishing is paused with enabled: false. Disconnect and status act on
// an installed credential.
func (config CockpitCloudConfig) Installed() bool {
	return config.CredentialFile != "" && config.MachineID != ""
}

// DefaultCockpitCloudConfig is the configuration of a machine never connected.
func DefaultCockpitCloudConfig() CockpitCloudConfig {
	return CockpitCloudConfig{URL: cockpit.DefaultURL, Detail: cockpit.LevelRepositories, Enabled: true,
		PublishMinInterval: DefaultCockpitCloudPublishMinInterval, HeartbeatInterval: DefaultCockpitCloudHeartbeatInterval}
}

type cockpitCloudSection struct {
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
	cockpitCloudMachineID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	cockpitCloudName      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// cockpitCloudInterval parses a duration, raising one below floor to floor as
// remote.publish.interval does.
func cockpitCloudInterval(key string, raw *string, fallback, floor time.Duration) (time.Duration, error) {
	if raw == nil {
		return fallback, nil
	}
	interval, err := time.ParseDuration(strings.TrimSpace(*raw))
	if err != nil || interval <= 0 {
		return 0, fmt.Errorf("cockpit.cloud.%s must be a positive duration such as 5m, got %q", key, *raw)
	}
	return max(interval, floor), nil
}

func parseCockpitCloud(raw []byte) (CockpitCloudConfig, error) {
	var file struct {
		Cockpit struct {
			Cloud yaml.Node `yaml:"cloud"`
		} `yaml:"cockpit"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return CockpitCloudConfig{}, fmt.Errorf("parse config: %w", err)
	}
	config := DefaultCockpitCloudConfig()
	if file.Cockpit.Cloud.Kind == 0 {
		return config, nil
	}
	subtree, _ := yaml.Marshal(&file.Cockpit.Cloud)
	decoder := yaml.NewDecoder(bytes.NewReader(subtree))
	decoder.KnownFields(true)
	var section cockpitCloudSection
	if err := decoder.Decode(&section); err != nil && !errors.Is(err, io.EOF) {
		return CockpitCloudConfig{}, fmt.Errorf("parse cockpit.cloud section: %w", err)
	}
	if section.URL != nil {
		config.URL = strings.TrimSpace(*section.URL)
		if !hubaddress.Valid(config.URL) {
			return CockpitCloudConfig{}, fmt.Errorf("cockpit.cloud.url must be https, or http on a loopback host, with no path, got %q", config.URL)
		}
		config.URL = hubaddress.Origin(config.URL)
	}
	if section.Machine != nil {
		config.Machine = strings.TrimSpace(*section.Machine)
		if !cockpitCloudName.MatchString(config.Machine) {
			return CockpitCloudConfig{}, fmt.Errorf("cockpit.cloud.machine %q is not a valid machine name", config.Machine)
		}
	}
	if section.MachineID != nil {
		config.MachineID = strings.TrimSpace(*section.MachineID)
		if !cockpitCloudMachineID.MatchString(config.MachineID) {
			return CockpitCloudConfig{}, errors.New("cockpit.cloud.machine_id must be 32 lower-case hex characters")
		}
	}
	for _, id := range append([]string{deref(section.SpaceID)}, section.SharedSpaceIDs...) {
		if id != "" && !cockpitCloudName.MatchString(id) {
			return CockpitCloudConfig{}, fmt.Errorf("cockpit.cloud space id %q is not a valid space id", id)
		}
	}
	config.SpaceID, config.SharedSpaceIDs = deref(section.SpaceID), section.SharedSpaceIDs
	if section.CredentialFile != nil {
		config.CredentialFile = strings.TrimSpace(*section.CredentialFile)
		if !filepath.IsAbs(config.CredentialFile) {
			return CockpitCloudConfig{}, errors.New("cockpit.cloud.credential_file must be an absolute path")
		}
	}
	if section.Detail != nil {
		config.Detail = cockpit.Level(strings.TrimSpace(*section.Detail))
		if !config.Detail.Valid() {
			return CockpitCloudConfig{}, fmt.Errorf("cockpit.cloud.detail must be %q or %q, got %q", cockpit.LevelRepositories, cockpit.LevelFull, *section.Detail)
		}
	}
	if section.Enabled != nil {
		config.Enabled = *section.Enabled
	}
	var err error
	if section.Publish != nil {
		if config.PublishMinInterval, err = cockpitCloudInterval("publish.min_interval", section.Publish.MinInterval,
			DefaultCockpitCloudPublishMinInterval, MinCockpitCloudPublishMinInterval); err != nil {
			return CockpitCloudConfig{}, err
		}
	}
	if section.Heartbeat != nil {
		if config.HeartbeatInterval, err = cockpitCloudInterval("heartbeat.interval", section.Heartbeat.Interval,
			DefaultCockpitCloudHeartbeatInterval, MinCockpitCloudHeartbeatInterval); err != nil {
			return CockpitCloudConfig{}, err
		}
		if config.HeartbeatInterval > MaxCockpitCloudHeartbeatInterval {
			// Cockpit derives a machine's freshness from the interval it reports,
			// which the contract caps at a day: a longer one would show the
			// machine offline for part of every cycle.
			return CockpitCloudConfig{}, fmt.Errorf("cockpit.cloud.heartbeat.interval must be at most %s, got %q", MaxCockpitCloudHeartbeatInterval, *section.Heartbeat.Interval)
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

// LoadCockpitCloud reads the `cockpit.cloud:` section of the configuration at path.
func LoadCockpitCloud(path string) (CockpitCloudConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultCockpitCloudConfig(), nil
	}
	if err != nil {
		return CockpitCloudConfig{}, fmt.Errorf("read config %s: %w", path, err)
	}
	config, err := parseCockpitCloud(raw)
	if err != nil {
		return CockpitCloudConfig{}, fmt.Errorf("config %s: %w", path, err)
	}
	return config, nil
}

// CockpitCloudConnection is what `wb cockpit connect` owns in the `cockpit.cloud:` section.
type CockpitCloudConnection struct {
	URL            string
	Machine        string
	MachineID      string
	SpaceID        string
	SharedSpaceIDs []string
	CredentialFile string
	Detail         cockpit.Level
}

// cockpitCloudOwnedKeys are the keys SetCockpitCloud writes and ClearCockpitCloud
// removes; enabled and the intervals are the operator's.
var cockpitCloudOwnedKeys = []string{"url", "machine", "machine_id", "space_id", "shared_space_ids", "credential_file", "detail"}

func childSection(path string, parent *yaml.Node, fullName, key string) (*yaml.Node, error) {
	value := mappingValue(parent, key)
	if value == nil {
		value = &yaml.Node{Kind: yaml.MappingNode}
		parent.Content = append(parent.Content, scalar(key), value)
	} else if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("parse config %s: %s must be a mapping", path, fullName)
	}
	return value, nil
}

// SetCockpitCloud atomically writes only the `cockpit.cloud:` keys connect owns,
// keeping every other setting (cockpit-connect#req:credential-installed-privately).
func SetCockpitCloud(path string, connection CockpitCloudConnection) error {
	document, root, err := loadDocument(path)
	if err != nil {
		return err
	}
	cockpitNode, err := section(path, root, "cockpit")
	if err != nil {
		return err
	}
	cloudNode, err := childSection(path, cockpitNode, "cockpit.cloud", "cloud")
	if err != nil {
		return err
	}
	setMappingScalar(cloudNode, "url", connection.URL)
	setMappingScalar(cloudNode, "machine", connection.Machine)
	setMappingScalar(cloudNode, "machine_id", connection.MachineID)
	setMappingScalar(cloudNode, "space_id", connection.SpaceID)
	removeMappingKey(cloudNode, "shared_space_ids")
	if len(connection.SharedSpaceIDs) > 0 {
		list := &yaml.Node{Kind: yaml.SequenceNode}
		for _, id := range connection.SharedSpaceIDs {
			list.Content = append(list.Content, scalar(id))
		}
		cloudNode.Content = append(cloudNode.Content, scalar("shared_space_ids"), list)
	}
	setMappingScalar(cloudNode, "credential_file", connection.CredentialFile)
	setMappingScalar(cloudNode, "detail", string(connection.Detail))
	return writeDocument(path, document, nil)
}

// SetCockpitCloudDetail changes only `cockpit.cloud.detail`.
func SetCockpitCloudDetail(path string, detail cockpit.Level) error {
	document, root, err := loadDocument(path)
	if err != nil {
		return err
	}
	cockpitNode, err := section(path, root, "cockpit")
	if err != nil {
		return err
	}
	cloudNode, err := childSection(path, cockpitNode, "cockpit.cloud", "cloud")
	if err != nil {
		return err
	}
	setMappingScalar(cloudNode, "detail", string(detail))
	return writeDocument(path, document, nil)
}

// ClearCockpitCloud removes the keys connect owns, and the section when nothing
// else is left in it (cockpit-connect#req:disconnect-revokes). A missing file or
// section is already clear.
func ClearCockpitCloud(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	document, root, err := loadDocument(path)
	if err != nil {
		return err
	}
	cockpitNode := mappingValue(root, "cockpit")
	if cockpitNode == nil || cockpitNode.Kind != yaml.MappingNode {
		return nil
	}
	cloudNode := mappingValue(cockpitNode, "cloud")
	if cloudNode == nil {
		return nil
	}
	if cloudNode.Kind == yaml.MappingNode {
		for _, key := range cockpitCloudOwnedKeys {
			removeMappingKey(cloudNode, key)
		}
	}
	if cloudNode.Kind != yaml.MappingNode || len(cloudNode.Content) == 0 {
		removeMappingKey(cockpitNode, "cloud")
	}
	if len(cockpitNode.Content) == 0 {
		removeMappingKey(root, "cockpit")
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
