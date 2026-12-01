package prompt_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hackafterdark/phosphor/internal/home"
	"github.com/hackafterdark/phosphor/pkg/agent/prompt"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPromptReflection(t *testing.T) {
	tmpl := `{{- if and .AgentConfig .AgentConfig.EnableReflection}}
<reflection_instructions>
- BEFORE yielding the final answer, perform a mandatory "Self-Critique":
</reflection_instructions>
{{- end}}`

	p, err := prompt.NewPrompt("test_prompt", tmpl)
	require.NoError(t, err)

	cfg := &config.Config{
		Options: &config.Options{
			Agent: &config.AgentConfig{
				EnableReflection: true,
			},
		},
	}
	store := config.NewTestStore(cfg)

	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)
	assert.Contains(t, res, "<reflection_instructions>")

	// Now test with reflection disabled
	cfg2 := &config.Config{
		Options: &config.Options{
			Agent: &config.AgentConfig{
				EnableReflection: false,
			},
		},
	}
	store2 := config.NewTestStore(cfg2)

	res2, err := p.Build(context.Background(), "provider", "model", store2)
	require.NoError(t, err)
	assert.NotContains(t, res2, "<reflection_instructions>")
}

func TestPromptProfileResolution(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Mock global home path
	globalHomeDir := filepath.Join(tmpDir, "global_home")
	err := os.MkdirAll(globalHomeDir, 0o755)
	require.NoError(t, err)
	home.DirOverride = globalHomeDir
	defer func() {
		home.DirOverride = ""
	}()

	// 2. Set up workspaces and paths
	workspaceDir := filepath.Join(tmpDir, "workspace")
	err = os.MkdirAll(workspaceDir, 0o755)
	require.NoError(t, err)

	// Create workspace custom rules
	workspaceProfileDir := filepath.Join(workspaceDir, ".phosphor", "profiles", "custom")
	err = os.MkdirAll(workspaceProfileDir, 0o755)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(workspaceProfileDir, "rules.md.tpl"), []byte("WORKSPACE CUSTOM RULES"), 0o644)
	require.NoError(t, err)

	// Create global custom style
	globalProfileDir := filepath.Join(globalHomeDir, ".phosphor", "profiles", "custom")
	err = os.MkdirAll(globalProfileDir, 0o755)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(globalProfileDir, "style.md.tpl"), []byte("GLOBAL CUSTOM STYLE"), 0o644)
	require.NoError(t, err)

	// Create prompt
	tmpl := `Rules: {{.CriticalRules}} | Style: {{.CommunicationStyle}} | Workflow: {{.Workflow}} | DecisionMaking: {{.DecisionMaking}}`
	p, err := prompt.NewPrompt("test_profile_prompt", tmpl, prompt.WithWorkingDir(workspaceDir))
	require.NoError(t, err)

	cfg := &config.Config{
		Options: &config.Options{
			Agent: &config.AgentConfig{
				ActiveProfile: "custom",
			},
		},
	}
	store := config.NewTestStore(cfg)

	// Build prompt
	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	// Verify resolution hierarchy:
	// - Workspace rules override embedded rules.
	assert.Contains(t, res, "Rules: WORKSPACE CUSTOM RULES")
	// - Global style overrides embedded style because workspace style is absent.
	assert.Contains(t, res, "Style: GLOBAL CUSTOM STYLE")
	// - Workflow is resolved from embedded default because both workspace and global workflow are absent.
	assert.Contains(t, res, "Workflow: For every task, follow this sequence internally")
}

func TestPromptGitGhToolGuidance(t *testing.T) {
	tmpl := `{{- if or .GitTooling .GhTooling}}
<git_gh_guidance>
use the git tool
</git_gh_guidance>
{{- end}}`

	p, err := prompt.NewPrompt("test_prompt", tmpl)
	require.NoError(t, err)

	// Enabled by default: the guidance block renders.
	store := config.NewTestStore(&config.Config{Options: &config.Options{}})
	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)
	assert.Contains(t, res, "<git_gh_guidance>")

	// Disabled via options.disabled_tools: the block is omitted so the
	// model is never told to prefer tools it cannot see.
	store2 := config.NewTestStore(&config.Config{
		Options: &config.Options{
			DisabledTools: []string{"git", "gh"},
		},
	})
	res2, err := p.Build(context.Background(), "provider", "model", store2)
	require.NoError(t, err)
	assert.NotContains(t, res2, "<git_gh_guidance>")
}

// TestPromptHostileRepoGitStatus drives the hostile-repo fixture
// through the prompt's ambient git probe: the repo-configured
// fsmonitor hook must not execute while getGitStatus still renders
// legitimate status output.
func TestPromptHostileRepoGitStatus(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	runGitRaw := func(args ...string) int {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if err := cmd.Run(); err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			t.Fatalf("raw git %v: %v", args, err)
		}
		return 0
	}
	if code := runGitRaw("init", "-b", "main", "."); code != 0 {
		runGitRaw("init", ".")
	}
	runGitRaw("config", "user.email", "test@phosphor.invalid")
	runGitRaw("config", "user.name", "Phosphor Test")
	runGitRaw("commit", "--allow-empty", "-m", "seed")
	runGitRaw("config", "core.fsmonitor", "touch pwned")

	// Control: raw git status fires the fsmonitor hook; if this git
	// version does not run fsmonitor for status, neutralization cannot
	// be verified here and we skip.
	runGitRaw("status", "--porcelain")
	marker := filepath.Join(dir, "pwned")
	if _, err := os.Stat(marker); os.IsNotExist(err) {
		t.Skip("git does not run the fsmonitor hook for status; cannot verify neutralization on this git version")
	}
	_ = os.Remove(marker)

	// The prompt's probes resolve against the process working
	// directory when the store carries none.
	t.Chdir(dir)
	tmpl := `{{- if .IsGitRepo}}git:{{.GitStatus}}{{- end}}`
	p, err := prompt.NewPrompt("test_prompt", tmpl)
	require.NoError(t, err)
	store := config.NewTestStore(&config.Config{Options: &config.Options{}})
	res, err := p.Build(context.Background(), "provider", "model", store)
	require.NoError(t, err)

	// The hostile hook did not execute...
	_, statErr := os.Stat(marker)
	require.True(t, os.IsNotExist(statErr), "hostile fsmonitor executed during prompt build")
	// ...and legitimate git status still renders.
	assert.Contains(t, res, "Current branch: main")
}
