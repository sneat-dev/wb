package worktreeclaims

import (
	"fmt"
	"net/url"
	"strings"
)

// SpecRef is the portable structured reference envelope linking a local
// worktree manifest or runlog event to an authoritative SpecsCore (or sibling
// ecosystem) artifact without overloading Manifest.EffortID (ARG-05, ARG-10).
type SpecRef struct {
	Provider    string `yaml:"provider" json:"provider"`
	Scope       string `yaml:"scope" json:"scope"`
	Kind        string `yaml:"kind" json:"kind"`
	ID          string `yaml:"id" json:"id"`
	ExternalURL string `yaml:"external_url,omitempty" json:"external_url,omitempty"`
}

var validSpecRefProviders = map[string]bool{
	"specscore":   true,
	"codegrapher": true,
	"datatug":     true,
	"rehearse":    true,
	"wb":          true,
	"github":      true,
}

var validSpecRefKinds = map[string]bool{
	"feature":  true,
	"ac":       true,
	"req":      true,
	"plan":     true,
	"epic":     true,
	"effort":   true,
	"task":     true,
	"decision": true,
	"symbol":   true,
	"query":    true,
	"worktree": true,
}

// ValidateSpecRef enforces the canonical Sneat Dev structured reference
// contract so invalid providers, empty identifiers, or unsafe URL schemes are
// rejected before persistence.
func ValidateSpecRef(ref SpecRef) error {
	if !validSpecRefProviders[ref.Provider] {
		return fmt.Errorf("invalid spec_ref provider %q", ref.Provider)
	}
	if strings.TrimSpace(ref.Scope) == "" {
		return fmt.Errorf("spec_ref requires non-empty scope")
	}
	if !validSpecRefKinds[ref.Kind] {
		return fmt.Errorf("invalid spec_ref kind %q", ref.Kind)
	}
	if strings.TrimSpace(ref.ID) == "" {
		return fmt.Errorf("spec_ref requires non-empty id")
	}
	if ref.ExternalURL != "" {
		parsed, err := url.Parse(ref.ExternalURL)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			return fmt.Errorf("invalid spec_ref external_url %q", ref.ExternalURL)
		}
	}
	return nil
}
