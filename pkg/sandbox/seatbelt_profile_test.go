package sandbox

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// seatbeltTestSpec returns a representative workspace-mode spec without
// touching the host filesystem.
func seatbeltTestSpec() Spec {
	return Spec{
		WorkspaceRoot:  "/Users/dev/ws",
		ReadOnlyRoots:  []string{"/usr", "/bin"},
		ReadWriteRoots: []string{"/var/folders/xx/T"},
		ReadWriteFiles: []string{"/dev/null"},
	}
}

// writeRules returns only the file-write* rules of a profile.
func writeRules(t *testing.T, profile string) string {
	t.Helper()
	var b strings.Builder
	for _, line := range strings.Split(profile, "\n") {
		if strings.Contains(line, "file-write*") {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func TestSeatbeltProfileDenyDefault(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	require.True(t, strings.HasPrefix(profile, "(version 1)\n(deny default)\n"),
		"profile must open with the deny-default preamble")
}

func TestSeatbeltProfileWorkspaceWritable(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	writes := writeRules(t, profile)
	require.Contains(t, writes, `(subpath "/Users/dev/ws")`)
}

func TestSeatbeltProfileCanonicalizesPrivateVariants(t *testing.T) {
	t.Parallel()

	// /var/folders/... resolves through the /var symlink; Seatbelt sees
	// the canonicalized /private path, so both forms must be in the rule.
	profile := seatbeltProfile(seatbeltTestSpec())
	writes := writeRules(t, profile)
	require.Contains(t, writes, `(subpath "/var/folders/xx/T")`)
	require.Contains(t, writes, `(subpath "/private/var/folders/xx/T")`)
}

func TestSeatbeltProfileReadOnlyRootsNotWritable(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	writes := writeRules(t, profile)
	require.NotContains(t, writes, `"/usr"`)
	require.NotContains(t, writes, `"/bin"`)
}

func TestSeatbeltProfileDevNullWritable(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	writes := writeRules(t, profile)
	require.Contains(t, writes, `(literal "/dev/null")`)
}

func TestSeatbeltProfileQuotesPaths(t *testing.T) {
	t.Parallel()

	spec := Spec{WorkspaceRoot: `/Users/dev/my "ws"`}
	profile := seatbeltProfile(spec)
	writes := writeRules(t, profile)
	require.Contains(t, writes, `(subpath "/Users/dev/my \"ws\"")`)
}

func TestSeatbeltProfileBaseCapabilities(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	for _, rule := range []string{
		"(allow process-exec)",
		"(allow process-fork)",
		"(allow signal (target same-sandbox))",
		"(allow file-ioctl (regex #\"^/dev/\"))",
		"(allow sysctl-read)",
		"(allow file-read*)",
	} {
		require.Contains(t, profile, rule)
	}
}

func TestSeatbeltProfileMachLookupGrants(t *testing.T) {
	t.Parallel()

	// DNS resolution and TLS trust evaluation reach these Mach
	// services; without the grants a confined child's getaddrinfo or
	// certificate validation fails under (deny default).
	profile := seatbeltProfile(seatbeltTestSpec())
	for _, name := range []string{
		"com.apple.dnssd.service",
		"com.apple.SystemConfiguration.configd",
		"com.apple.SystemConfiguration.DNSConfiguration",
		"com.apple.SecurityServer",
		"com.apple.trustd.agent",
	} {
		require.Contains(t, profile, `(global-name "`+name+`")`)
	}
}

func TestSeatbeltProfileAllowNetworkByDefault(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	require.Contains(t, profile, "(allow network*)")
	require.NotContains(t, profile, "(deny network*)")
}

func TestSeatbeltProfileNetworkGrammarLimits(t *testing.T) {
	t.Parallel()

	// The default posture keeps raw egress open: the SBPL host grammar
	// accepts only `*` or `localhost` in a remote-ip rule, so an
	// instance-metadata deny cannot be expressed. sandbox-exec rejects
	// numeric hosts outright ("host must be * or localhost in network
	// address"), which would invalidate the whole profile.
	profile := seatbeltProfile(seatbeltTestSpec())
	require.Contains(t, profile, "(allow network*)")
	require.NotContains(t, profile, "169.254.169.254")

	// The stricter postures deny raw egress entirely, so the metadata
	// endpoint is unreachable under them too.
	spec := seatbeltTestSpec()
	spec.Network = NetworkDeny
	require.Contains(t, seatbeltProfile(spec), "(deny network*)")
}

func TestSeatbeltProfileProxyOnlyNetwork(t *testing.T) {
	t.Parallel()

	spec := seatbeltTestSpec()
	spec.Network = NetworkProxyOnly
	spec.ProxyPort = 3128
	profile := seatbeltProfile(spec)

	// ProxyOnly must deny raw egress and allow only the loopback broker.
	require.Contains(t, profile, "(deny network*)")
	require.Contains(t, profile, `(allow network-outbound (remote ip "127.0.0.1:3128"))`)
	require.NotContains(t, profile, "(allow network*)")
}

func TestSeatbeltProfileProxyOnlyInvalidPortFailsClosed(t *testing.T) {
	t.Parallel()

	spec := seatbeltTestSpec()
	spec.Network = NetworkProxyOnly
	spec.ProxyPort = 0
	profile := seatbeltProfile(spec)

	// A bad port must fall to deny-all, never the raw network surface.
	require.Contains(t, profile, "(deny network*)")
	require.NotContains(t, profile, "(allow network*)")
}

func TestSeatbeltProfileDenyNetwork(t *testing.T) {
	t.Parallel()

	spec := seatbeltTestSpec()
	spec.Network = NetworkDeny
	profile := seatbeltProfile(spec)

	require.Contains(t, profile, "(deny network*)")
	require.NotContains(t, profile, "(allow network*)")
}

func TestSeatbeltProfileDenyRead(t *testing.T) {
	t.Parallel()

	spec := seatbeltTestSpec()
	spec.DenyRead = []string{"/Users/dev/.ssh", "/Users/dev/.aws"}
	profile := seatbeltProfile(spec)

	// The global read grant stays open, but credential paths carry an
	// explicit deny (Seatbelt deny rules win over allows).
	require.Contains(t, profile, "(allow file-read*)")
	require.Contains(t, profile, `(deny file-read* (subpath "/Users/dev/.ssh") (subpath "/Users/dev/.aws") )`)
}

func TestSeatbeltProfileNoDenyReadRulesWhenEmpty(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(seatbeltTestSpec())
	require.NotContains(t, profile, "(deny file-read*")
}

func TestSeatbeltProfileDeniesGitMetadataWrites(t *testing.T) {
	t.Parallel()

	// Repository metadata stays unwritable even inside the workspace:
	// .git/config and .git/hooks execute on the next git invocation, so
	// arbitrary scripts must not be able to mutate them. Seatbelt deny
	// rules win over the workspace allow grant.
	profile := seatbeltProfile(seatbeltTestSpec())
	writes := writeRules(t, profile)
	require.Contains(t, writes, `(deny file-write* (subpath "/Users/dev/ws/.git")`)
}

func TestSeatbeltProfileNoGitDenyWithoutWorkspace(t *testing.T) {
	t.Parallel()

	profile := seatbeltProfile(Spec{})
	require.NotContains(t, profile, `(deny file-write* (subpath ""`)
}
