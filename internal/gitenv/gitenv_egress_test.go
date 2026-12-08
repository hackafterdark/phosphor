package gitenv

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hackafterdark/phosphor/pkg/egress"
	"github.com/stretchr/testify/require"
)

// armBroker resets the process-wide egress broker and starts it with the
// given policy. Routing is latched alongside the policy. The broker is
// frozen once armed, so every test that arms it must reset it in cleanup.
func armBroker(t *testing.T, policy egress.Policy, route bool) {
	t.Helper()
	egress.ResetBrokerForTest()
	require.NoError(t, egress.Start(policy, route))
	t.Cleanup(func() { egress.ResetBrokerForTest() })
}

// envValues returns every value carried by key in env.
func envValues(env []string, key string) []string {
	var out []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			out = append(out, v)
		}
	}
	return out
}

// setupGit runs a git command in dir with the local-kind neutralized
// environment; it is only for constructing test repositories.
func setupGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = buildEnv(KindLocal)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}

func TestBuildEnv_NoProxyWhenBrokerInactive(t *testing.T) {
	egress.ResetBrokerForTest()
	t.Cleanup(func() { egress.ResetBrokerForTest() })

	env := buildEnv(KindNetwork)
	require.Empty(t, envValues(env, "HTTP_PROXY"))
	require.Empty(t, envValues(env, "HTTPS_PROXY"))
	require.Empty(t, envValues(env, "PHOSPHOR_PROXY_AUTH"))
}

func TestBuildEnv_NetworkInjectsBrokerProxy(t *testing.T) {
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, true)

	netEnv := buildEnv(KindNetwork)
	// Both cases of the proxy entries are injected: git reads the
	// lowercase keys while Go clients read either.
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		require.Len(t, envValues(netEnv, key), 1, "key %s", key)
	}
	require.Len(t, envValues(netEnv, "PHOSPHOR_PROXY_AUTH"), 1)
	require.Contains(t, envValues(netEnv, "NO_PROXY"), "localhost,127.0.0.1,::1")
}

func TestBuildEnv_LocalNoProxyWhenArmed(t *testing.T) {
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, true)
	proxyEnv := egress.SubprocessProxyEnv()
	require.NotNil(t, proxyEnv)

	localEnv := buildEnv(KindLocal)
	for _, kv := range proxyEnv {
		require.NotContains(t, localEnv, kv)
	}
	require.Empty(t, envValues(localEnv, "PHOSPHOR_PROXY_AUTH"))
	require.Empty(t, envValues(localEnv, "HTTPS_PROXY"))
}

func TestBuildEnv_NoProxyWhenRoutingOff(t *testing.T) {
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, false)
	require.Nil(t, egress.SubprocessProxyEnv())

	env := buildEnv(KindNetwork)
	require.Empty(t, envValues(env, "PHOSPHOR_PROXY_AUTH"))
	require.Empty(t, envValues(env, "HTTPS_PROXY"))
}

func TestBuildEnv_NetworkStripsAmbientProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://ambient:9999")
	t.Setenv("HTTPS_PROXY", "http://ambient:9999")
	t.Setenv("http_proxy", "http://ambient:9999")
	t.Setenv("https_proxy", "http://ambient:9999")
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, true)

	env := buildEnv(KindNetwork)
	// Every proxy key carries exactly one entry, the broker's, not the
	// ambient one: libc getenv resolves a duplicate key to the first
	// match, so an unstripped ambient proxy would silently win.
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		vals := envValues(env, key)
		require.Len(t, vals, 1, "key %s", key)
		require.NotContains(t, vals[0], "ambient", "key %s", key)
	}
}

func TestRun_NetworkDeniedByBroker(t *testing.T) {
	armBroker(t, egress.Policy{
		Enabled:       true,
		HTTPSOnly:     false,
		DeniedHosts:   []string{"denied.example.com"},
		DefaultPolicy: "allow",
	}, true)

	dir := t.TempDir()
	ctx := context.Background()
	out, code, err := Run(ctx, dir, 30*time.Second, 0, "ls-remote", "http://denied.example.com/repo.git")
	require.NoError(t, err)
	require.NotZero(t, code)
	// The 403 proves the broker answered (it denies before dialing, so
	// no DNS or upstream connection is needed); a resolution failure or
	// refused connection would report something else.
	require.Contains(t, out, "403")
}

func TestRun_NetworkDeniedByAllowlist(t *testing.T) {
	armBroker(t, egress.Policy{
		Enabled:      true,
		HTTPSOnly:    false,
		AllowedHosts: []string{"allowed.example.com"},
	}, true)

	dir := t.TempDir()
	ctx := context.Background()
	out, code, err := Run(ctx, dir, 30*time.Second, 0, "ls-remote", "http://notallowlisted.example.com/repo.git")
	require.NoError(t, err)
	require.NotZero(t, code)
	require.Contains(t, out, "403")
}

func TestRun_SSHRemoteFailsClosedUnderEgress(t *testing.T) {
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, true)

	dir := t.TempDir()
	setupGit(t, dir, "init", "-q")
	setupGit(t, dir, "remote", "add", "origin", "git@github.com:org/repo.git")

	ctx := context.Background()
	_, _, err := Run(ctx, dir, 30*time.Second, 0, "ls-remote", "origin")
	require.Error(t, err)
	require.Contains(t, err.Error(), "bypasses egress isolation")
}

func TestRun_InsteadOfRewriteToSSH_FailsClosed(t *testing.T) {
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, true)

	dir := t.TempDir()
	setupGit(t, dir, "init", "-q")
	setupGit(t, dir, "remote", "add", "origin", "https://github.com/org/repo.git")
	setupGit(t, dir, "config", `url."git@github.com:".insteadOf`, "https://github.com/")

	ctx := context.Background()
	_, _, err := Run(ctx, dir, 30*time.Second, 0, "ls-remote", "origin")
	require.Error(t, err)
	require.Contains(t, err.Error(), "bypasses egress isolation")
}

func TestRun_LocalOpsSucceedUnderEgress(t *testing.T) {
	armBroker(t, egress.Policy{Enabled: true, HTTPSOnly: false, DefaultPolicy: "allow"}, true)

	dir := t.TempDir()
	setupGit(t, dir, "init", "-q")

	ctx := context.Background()
	out, code, err := Run(ctx, dir, 30*time.Second, 0, "rev-parse", "--is-inside-work-tree")
	require.NoError(t, err)
	require.Equal(t, 0, code)
	require.Contains(t, out, "true")

	out, code, err = Run(ctx, dir, 30*time.Second, 0, "status")
	require.NoError(t, err)
	require.Equal(t, 0, code)
}

func TestIsScpLikeURL(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"git@github.com:org/repo.git", true},
		{"user@host:path", true},
		{"host:path", true},
		{"ssh://github.com/org/repo.git", false},
		{"https://github.com/org/repo.git", false},
		{"file:///tmp/repo", false},
		{"/tmp/repo", false},
		{"relative/path", false},
		{`C:\Users\repo`, false}, // Windows drive letter.
		{"origin", false},
	}
	for _, c := range cases {
		require.Equal(t, c.want, isScpLikeURL(c.in), "input %q", c.in)
	}
}

func TestIsUnbrokeredTransport(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"ssh://github.com/org/repo.git", true},
		{"git://github.com/org/repo.git", true},
		{"git@github.com:org/repo.git", true},
		{"https://github.com/org/repo.git", false},
		{"http://github.com/org/repo.git", false},
		{"file:///tmp/repo", false},
		{"/tmp/repo", false},
	}
	for _, c := range cases {
		require.Equal(t, c.want, isUnbrokeredTransport(c.in), "input %q", c.in)
	}
}
