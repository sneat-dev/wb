// Package codexpolicy holds the hardening every non-interactive codex launch
// WB makes carries, so the writing-agent harness (internal/agents) and the
// brief-check arbiter (internal/briefcheck) cannot drift apart.
package codexpolicy

// CredentialPatterns are the environment-variable name patterns the codex
// shell tool never passes on to a subprocess.
var CredentialPatterns = []string{"*KEY*", "*TOKEN*", "*SECRET*"}

// HardeningOverrides returns the "-c key=value" arguments of every
// non-interactive codex launch: never block on an approval prompt nothing can
// answer, and let shell-tool subprocesses inherit only the core environment
// minus anything named like a credential. Values are TOML, which JSON strings
// and arrays of strings already are.
func HardeningOverrides() []string {
	return []string{
		"-c", `approval_policy="never"`,
		"-c", `shell_environment_policy.inherit="core"`,
		"-c", `shell_environment_policy.exclude=["*KEY*","*TOKEN*","*SECRET*"]`,
	}
}
