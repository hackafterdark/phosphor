package config

import (
	"context"
	"errors"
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

func TestResolveGhTokenEnv_ResolutionErrorDisablesOverride(t *testing.T) {
	t.Parallel()

	fe := &fakeExpander{
		expand: func(_ context.Context, _ string, _ []string) (string, error) {
			return "", errors.New("boom")
		},
	}
	cfg := &Config{}
	cfg.Tools.Gh.TokenEnv = "$(false)"
	r := NewShellVariableResolver(env.NewFromMap(nil), WithExpander(fe.Expand))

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
