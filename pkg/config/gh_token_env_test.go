package config

import (
	"context"
	"testing"

	"github.com/hackafterdark/phosphor/internal/env"
	"github.com/stretchr/testify/require"
)

func TestResolveGhTokenEnv_BareNameUnchanged(t *testing.T) {
	t.Parallel()

	cfg := &Config{}
	cfg.Tools.Gh.TokenEnv = "PHOSPHOR_GH_TOKEN"
	r := NewShellVariableResolver(env.NewFromMap(nil))

	resolveGhTokenEnv(cfg, r)
	require.Equal(t, "PHOSPHOR_GH_TOKEN", cfg.Tools.Gh.TokenEnv)
}

func TestResolveGhTokenEnv_DollarVarResolvesToName(t *testing.T) {
	t.Parallel()

	// The template resolves to the *name* of the token variable; the
	// token value itself is read later, fresh, from that variable.
	cfg := &Config{}
	cfg.Tools.Gh.TokenEnv = "$PHOSPHOR_GH_TOKEN_NAME"
	r := NewShellVariableResolver(env.NewFromMap(map[string]string{
		"PHOSPHOR_GH_TOKEN_NAME": "PHOSPHOR_GH_TOKEN",
	}))

	resolveGhTokenEnv(cfg, r)
	require.Equal(t, "PHOSPHOR_GH_TOKEN", cfg.Tools.Gh.TokenEnv)
}

func TestResolveGhTokenEnv_UnsetVarDisablesOverride(t *testing.T) {
	t.Parallel()

	cfg := &Config{}
	cfg.Tools.Gh.TokenEnv = "${PHOSPHOR_GH_TOKEN:?missing}"
	r := NewShellVariableResolver(env.NewFromMap(nil))

	resolveGhTokenEnv(cfg, r)
	// ${VAR:?msg} fails loudly; the override is disabled so gh falls
	// back to host authentication instead of a broken override.
	require.Equal(t, "", cfg.Tools.Gh.TokenEnv)
}

func TestResolveGhTokenEnv_CommandSubstitutionRejected(t *testing.T) {
	t.Parallel()

	// A workspace-supplied $(cmd) value must never reach the resolver:
	// expanding it would execute a shell command at config load, before
	// the workspace trust gate. The override is disabled instead and gh
	// falls back to host authentication.
	cfg := &Config{}
	cfg.Tools.Gh.TokenEnv = "$(false)"
	r := NewShellVariableResolver(env.NewFromMap(nil), WithExpander(
		func(_ context.Context, _ string, _ []string) (string, error) {
			t.Fatal("resolver must not run for command-substitution token_env")
			return "", nil
		},
	))

	resolveGhTokenEnv(cfg, r)
	require.Equal(t, "", cfg.Tools.Gh.TokenEnv)
}

func TestResolveGhTokenEnv_BacktickRejected(t *testing.T) {
	t.Parallel()

	cfg := &Config{}
	cfg.Tools.Gh.TokenEnv = "`false`"
	r := NewShellVariableResolver(env.NewFromMap(nil))

	resolveGhTokenEnv(cfg, r)
	require.Equal(t, "", cfg.Tools.Gh.TokenEnv)
}

func TestResolveGhTokenEnv_EmptyIsNoop(t *testing.T) {
	t.Parallel()

	cfg := &Config{}
	r := NewShellVariableResolver(env.NewFromMap(nil))

	resolveGhTokenEnv(cfg, r)
	require.Equal(t, "", cfg.Tools.Gh.TokenEnv)
}
