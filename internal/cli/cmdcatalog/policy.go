package cmdcatalog

import (
	"sort"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// FlagPolicy says which root persistent flags a command accepts. Help, the
// export and the content lint share it, so none of them advertises or accepts
// a selector the command rejects at runtime.
type FlagPolicy struct {
	// PersistentSupport maps a persistent flag name to the command ids that
	// accept it ("*" accepts everywhere). A flag absent from the map is
	// accepted by every command.
	PersistentSupport map[string]map[string]bool
	// CommandID names a command the way PersistentSupport keys it.
	CommandID func(*cobra.Command) string
}

// AcceptsInherited reports whether target accepts the inherited flag name.
func (policy FlagPolicy) AcceptsInherited(target *cobra.Command, name string) bool {
	support, governed := policy.PersistentSupport[name]
	if !governed || target.Parent() == nil {
		return true
	}
	return support[policy.CommandID(target)] || support["*"] || descendantSupportsPersistentFlag(target, support, policy.CommandID)
}

// DocumentedFlag is one flag a command accepts, as help shows it.
type DocumentedFlag struct {
	Flag      *pflag.Flag
	Inherited bool
}

// AcceptedFlags returns the visible flags command accepts, sorted by name:
// its own flags, then the inherited ones the policy accepts. The help flag is
// implied for every command and left out.
func (policy FlagPolicy) AcceptedFlags(command *cobra.Command) []DocumentedFlag {
	var flags []DocumentedFlag
	command.LocalFlags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden && flag.Name != "help" {
			flags = append(flags, DocumentedFlag{Flag: flag})
		}
	})
	command.InheritedFlags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden && flag.Name != "help" && policy.AcceptsInherited(command, flag.Name) {
			flags = append(flags, DocumentedFlag{Flag: flag, Inherited: true})
		}
	})
	sort.SliceStable(flags, func(i, j int) bool { return flags[i].Flag.Name < flags[j].Flag.Name })
	return flags
}
