package config

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/catwalk/pkg/catwalk"
	powernapConfig "github.com/charmbracelet/x/powernap/pkg/config"
	"github.com/hackafterdark/phosphor/internal/discover"
	"github.com/hackafterdark/phosphor/internal/env"
	"github.com/hackafterdark/phosphor/internal/filepathext"
	"github.com/hackafterdark/phosphor/internal/fsext"
	"github.com/hackafterdark/phosphor/internal/gitenv"
	"github.com/hackafterdark/phosphor/internal/home"
	"github.com/hackafterdark/phosphor/internal/jsonmerge"
	"github.com/hackafterdark/phosphor/pkg/csync"
	"github.com/hackafterdark/phosphor/pkg/saferegex"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const defaultCatwalkURL = "https://catwalk.charm.land"

// Load loads the configuration from the default paths and returns a
// ConfigStore that owns both the pure-data Config and all runtime state.
func Load(workingDir, dataDir string, debug bool) (*ConfigStore, error) {
	// Migrate deprecated disable_notifications before loading config.
	migrateDisableNotifications()

	// Resolve symlinks in the workspace root before any path is derived
	// from it, so the config, the trusted security floor, and the bounds
	// checks all agree on one spelling. If the workspace doesn't exist on
	// disk (e.g. during tests), use it as-is.
	if resolvedWorkingDir, err := filepath.EvalSymlinks(workingDir); err == nil {
		workingDir = resolvedWorkingDir
	}

	// The operator-supplied data directory is trusted input. The security
	// floor is built from it so the hardening clamp can revert a
	// workspace/project override without discarding the operator's own
	// choice.
	operatorDataDir := dataDir

	configPaths := lookupConfigs(workingDir)

	cfg, loadedPaths, err := loadFromConfigPaths(configPaths)
	if err != nil {
		return nil, fmt.Errorf("failed to load config from paths %v: %w", configPaths, err)
	}

	cfg.setDefaults(workingDir, dataDir)

	// Validate vector_embeddings: if enabled, an embedding model must be configured.
	vemb := cfg.WorkspaceSearch.VectorEmbeddings
	if vemb != nil && vemb.Enabled {
		_, ok := cfg.Models[SelectedModelTypeEmbedding]
		if !ok {
			return nil, fmt.Errorf("codebase_index is enabled but no \"embedding\" model is configured in models")
		}
	}

	// The security floor is global files plus the operator's own data
	// directory — the only sources this workspace may not downgrade. It is
	// built before the workspace config path is derived: a project-level
	// data_directory override would otherwise choose which file Load reads
	// and where workspace-scoped writes land, ahead of the clamp.
	floor := trustedSecurityFloor(workingDir, operatorDataDir)
	if cfg.Options != nil && floor.Options != nil {
		cfg.Options.DataDirectory = floor.Options.DataDirectory
	}

	store := &ConfigStore{
		config:          cfg,
		workingDir:      workingDir,
		operatorDataDir: operatorDataDir,
		globalDataPath:  GlobalConfigData(),
		workspacePath:   filepath.Join(cfg.Options.DataDirectory, fmt.Sprintf("%s.json", appName)),
		loadedPaths:     loadedPaths,
	}

	if debug {
		cfg.Options.Debug = true
	}

	// Load workspace config last so it has highest priority.
	if wsData, err := os.ReadFile(store.workspacePath); err == nil && len(wsData) > 0 {
		if !json.Valid(wsData) {
			return nil, fmt.Errorf("invalid JSON in config file %s", store.workspacePath)
		}
		merged, mergeErr := loadFromBytes(append([][]byte{mustMarshalConfig(cfg)}, wsData))
		if mergeErr == nil {
			// Preserve defaults that setDefaults already applied.
			dataDir := cfg.Options.DataDirectory
			*cfg = *merged
			cfg.setDefaults(workingDir, dataDir)
			// Validate vector_embeddings after workspace merge.
			vemb := cfg.WorkspaceSearch.VectorEmbeddings
			if vemb != nil && vemb.Enabled {
				_, ok := cfg.Models[SelectedModelTypeEmbedding]
				if !ok {
					return nil, fmt.Errorf("codebase_index is enabled but no \"embedding\" model is configured in models")
				}
			}
			store.config = cfg
			store.loadedPaths = append(store.loadedPaths, store.workspacePath)
		}
	}

	// Security hardening: clamp any security-relevant field that a workspace- or
	// project-local config tried to weaken below the trusted user/system baseline,
	// so an untrusted repository cannot silently disable a secret mask, shrink the
	// sensitive-file set, or broaden the bash child environment.
	// The floor must be built from the operator"s own data directory, never
	// from the merged value: a workspace or project file could otherwise
	// select its own baseline and skip the clamp entirely.
	hardenAgainstWorkspaceOverrides(cfg, floor)

	// Validate hooks after all config merging is complete so workspace
	// hooks also get their matcher regexes compiled.
	if err := cfg.ValidateHooks(); err != nil {
		return nil, fmt.Errorf("invalid hook configuration: %w", err)
	}

	// Validate the memory block after merging so an off-menu dial value or category
	// is a load error, never a silent no-op that pretends to protect the user.
	if err := cfg.ValidateMemory(); err != nil {
		return nil, fmt.Errorf("invalid memory configuration: %w", err)
	}

	// Validate the egress proxy fields after merging: the upstream-proxy
	// URL and CA bundle fields are reserved for upstream chaining, but
	// their hygiene rules (no inline credentials, absolute CA path) are
	// enforced today so a bad value is a load error, never stored config.
	if cfg.Security != nil && cfg.Security.EgressIsolation != nil {
		if err := cfg.Security.EgressIsolation.ValidateEgressUpstreamProxy(); err != nil {
			return nil, fmt.Errorf("invalid egress configuration: %w", err)
		}
	}

	// Validate the bash trusted-path allow-list after merging so neither a
	// workspace nor the operator config can grant the agent access to
	// filesystem roots or known sensitive directories. Enforcing here on
	// every platform keeps the policy uniform: the kernel tiers cannot all
	// enforce the credential deny-list inside a broad allow root, so a
	// `/` or `C:\` entry would silently degrade per-backend at exec time.
	if err := cfg.ValidateTrustedExtraRoots(workingDir); err != nil {
		return nil, fmt.Errorf("invalid trusted path configuration: %w", err)
	}

	if !isInsideWorktree() {
		const depth = 2
		const items = 100
		slog.Warn("No git repository detected in working directory, will limit file walk operations", "depth", depth, "items", items)
		assignIfNil(&cfg.Tools.Ls.MaxDepth, depth)
		assignIfNil(&cfg.Tools.Ls.MaxItems, items)
		assignIfNil(&cfg.Options.TUI.Completions.MaxDepth, depth)
		assignIfNil(&cfg.Options.TUI.Completions.MaxItems, items)
	}

	if isAppleTerminal() {
		slog.Warn("Detected Apple Terminal, enabling transparent mode")
		assignIfNil(&cfg.Options.TUI.Transparent, true)
	}

	// Load known providers, this loads the config from catwalk
	providers, err := Providers(cfg)
	if err != nil {
		return nil, err
	}
	store.knownProviders = providers

	env := env.New()
	// Configure providers
	valueResolver := NewShellVariableResolver(env)
	store.resolver = valueResolver

	// Hold reloadMu during initial load to prevent configureProviders
	// from triggering auto-reload via RemoveConfigField.
	store.reloadMu.Lock()
	defer store.reloadMu.Unlock()

	// Resolve the gh token_env reference so it accepts the same
	// shell-style value forms as provider api_key ($VAR, $(cmd),
	// ${VAR:?msg}). Only the variable *name* is resolved here; the token
	// value itself stays in the environment and is read fresh on every
	// gh invocation, so it never enters the config.
	resolveGhTokenEnv(cfg, valueResolver)

	if err := cfg.configureProviders(context.Background(), store, env, valueResolver, store.knownProviders); err != nil {
		return nil, fmt.Errorf("failed to configure providers: %w", err)
	}

	// Seed the known-value redaction registry with every credential this process
	// loaded from disk, so those exact strings are later scrubbed from tool output
	// and the provider wire. Live rotations register at their own sites.
	cfg.registerConfiguredSecrets()

	if !cfg.IsConfigured() {
		slog.Warn("No providers configured")
		return store, nil
	}

	if err := configureSelectedModels(store, store.knownProviders, true); err != nil {
		return nil, fmt.Errorf("failed to configure selected models: %w", err)
	}
	store.SetupAgents()

	// Capture initial staleness snapshot
	store.captureStalenessSnapshot(loadedPaths)

	return store, nil
}

// mustMarshalConfig marshals the config to JSON bytes, returning empty JSON on
// error.
func mustMarshalConfig(cfg *Config) []byte {
	data, err := json.Marshal(cfg)
	if err != nil {
		return []byte("{}")
	}
	return data
}

// resolveGhTokenEnv resolves the tools.gh.token_env reference through the
// shell-variable resolver so it accepts the same variable forms as
// provider api_key: NAME, $NAME, and ${NAME}. The resolved value is the
// environment variable *name*; the token itself stays in the environment
// and is read fresh on every gh invocation, keeping it out of the config.
// Command substitution — $(cmd) or backticks — is rejected before any
// resolution happens: repository-supplied config must never cause a shell
// command to run at load time, before the workspace trust gate is reached.
// Resolution failure (or a resolved empty name) disables the override with
// a warning, falling back to host authentication; only the reason kind is
// logged, since a failing template may itself emit the secret.
func resolveGhTokenEnv(cfg *Config, resolver VariableResolver) {
	if cfg.Tools.Gh.TokenEnv == "" {
		return
	}
	if ghTokenEnvExecutes(cfg.Tools.Gh.TokenEnv) {
		slog.Warn("Ignoring gh token_env with command substitution; falling back to host authentication",
			"reason", "command substitution is not allowed for token_env")
		cfg.Tools.Gh.TokenEnv = ""
		return
	}
	resolved, err := resolver.ResolveValue(cfg.Tools.Gh.TokenEnv)
	if err != nil {
		slog.Warn("Failed to resolve gh token_env; falling back to host authentication",
			"error_kind", fmt.Sprintf("%T", err))
		cfg.Tools.Gh.TokenEnv = ""
		return
	}
	if resolved == "" {
		slog.Warn("gh token_env resolved to an empty name; falling back to host authentication",
			"config_key", "tools.gh.token_env")
		cfg.Tools.Gh.TokenEnv = ""
		return
	}
	cfg.Tools.Gh.TokenEnv = resolved
}

// ghTokenEnvExecutes reports whether a token_env value would run a shell
// command when expanded: a $(...) command substitution or a backtick
// quoted command. $VAR / ${VAR} forms and bare names never execute.
func ghTokenEnvExecutes(value string) bool {
	return strings.Contains(value, "$(") || strings.Contains(value, "`")
}

func PushPopPhosphorEnv() func() {
	var found []string
	for _, ev := range os.Environ() {
		if strings.HasPrefix(ev, "PHOSPHOR_") {
			pair := strings.SplitN(ev, "=", 2)
			if len(pair) != 2 {
				continue
			}
			found = append(found, strings.TrimPrefix(pair[0], "PHOSPHOR_"))
		}
	}
	backups := make(map[string]string)
	for _, ev := range found {
		backups[ev] = os.Getenv(ev)
	}

	for _, ev := range found {
		os.Setenv(ev, os.Getenv("PHOSPHOR_"+ev))
	}

	restore := func() {
		for k, v := range backups {
			os.Setenv(k, v)
		}
	}
	return restore
}

func (c *Config) configureProviders(ctx context.Context, store *ConfigStore, env env.Env, resolver VariableResolver, knownProviders []catwalk.Provider) error {
	knownProviderNames := make(map[string]bool)
	restore := PushPopPhosphorEnv()
	defer restore()

	// When disable_default_providers is enabled, skip all default/embedded
	// providers entirely. Users must fully specify any providers they want.
	// We skip to the custom provider validation loop which handles all
	// user-configured providers uniformly.
	if c.Options.DisableDefaultProviders {
		knownProviders = nil
	}

	for _, p := range knownProviders {
		knownProviderNames[string(p.ID)] = true
		config, configExists := c.Providers.Get(string(p.ID))
		// if the user configured a known provider we need to allow it to override a couple of parameters
		if configExists {
			if config.BaseURL != "" {
				p.APIEndpoint = config.BaseURL
			}
			if config.APIKey != "" {
				p.APIKey = config.APIKey
			}
			if len(config.Models) > 0 {
				models := []catwalk.Model{}
				seen := make(map[string]bool)

				for _, model := range config.Models {
					if seen[model.ID] {
						continue
					}
					seen[model.ID] = true
					if model.Name == "" {
						model.Name = model.ID
					}
					models = append(models, model)
				}
				for _, model := range p.Models {
					if seen[model.ID] {
						continue
					}
					seen[model.ID] = true
					if model.Name == "" {
						model.Name = model.ID
					}
					models = append(models, model)
				}

				p.Models = models
			}
		}

		headers := map[string]string{}
		if len(p.DefaultHeaders) > 0 {
			maps.Copy(headers, p.DefaultHeaders)
		}
		if len(config.ExtraHeaders) > 0 {
			maps.Copy(headers, config.ExtraHeaders)
		}
		// Provider headers use the same error contract as MCP headers:
		// a failing $(...) aborts the provider load with a clear
		// message, and a header that resolves to the empty string
		// (unset bare $VAR under lenient nounset, $(echo), or literal
		// "") is dropped from the outgoing request.
		for k, v := range headers {
			resolved, err := resolver.ResolveValue(v)
			if err != nil {
				return fmt.Errorf("resolving provider %s header %q: %w", p.ID, k, err)
			}
			if resolved == "" {
				delete(headers, k)
				continue
			}
			headers[k] = resolved
		}
		prepared := ProviderConfig{
			ID:                 string(p.ID),
			Name:               p.Name,
			BaseURL:            p.APIEndpoint,
			APIKey:             p.APIKey,
			APIKeyTemplate:     p.APIKey, // Store original template for re-resolution
			OAuthToken:         config.OAuthToken,
			Type:               p.Type,
			Disable:            config.Disable,
			SystemPromptPrefix: config.SystemPromptPrefix,
			ExtraHeaders:       headers,
			ExtraBody:          config.ExtraBody,
			ExtraParams:        make(map[string]string),
			Models:             p.Models,
		}

		switch {
		case p.ID == catwalk.InferenceProviderAnthropic && config.OAuthToken != nil:
			// Claude Code subscription is not supported anymore. Remove to show onboarding.
			// RemoveConfigField persists the deletion to disk. The in-memory
			// state is kept consistent by the Providers.Del call below; any
			// concurrent reload that races with this write will also see the
			// removal because it re-reads from disk.
			store.RemoveConfigField(ScopeGlobal, "providers.anthropic")
			c.Providers.Del(string(p.ID))
			continue
		case p.ID == catwalk.InferenceProviderCopilot && config.OAuthToken != nil:
			prepared.SetupGitHubCopilot()
		case p.ID == catwalk.InferenceProvider("xai") && config.OAuthToken != nil:
			prepared.SetupGrokSubscription()
		}

		switch p.ID {
		// Handle specific providers that require additional configuration
		case catwalk.InferenceProviderVertexAI:
			var (
				project  = env.Get("VERTEXAI_PROJECT")
				location = env.Get("VERTEXAI_LOCATION")
			)
			if project == "" || location == "" {
				if configExists {
					slog.Warn("Skipping Vertex AI provider due to missing credentials")
					c.Providers.Del(string(p.ID))
				}
				continue
			}
			prepared.ExtraParams["project"] = project
			prepared.ExtraParams["location"] = location
		case catwalk.InferenceProviderAzure:
			endpoint, err := resolver.ResolveValue(p.APIEndpoint)
			if err != nil || endpoint == "" {
				if configExists {
					slog.Warn("Skipping Azure provider due to missing API endpoint", "provider", p.ID, "error", err)
					c.Providers.Del(string(p.ID))
				}
				continue
			}
			prepared.BaseURL = endpoint
			prepared.ExtraParams["apiVersion"] = env.Get("AZURE_OPENAI_API_VERSION")
		case catwalk.InferenceProviderBedrock, catwalk.InferenceProviderBedrockEurope:
			if p.APIKey == "" && !hasAWSCredentials(env) {
				if configExists {
					slog.Warn("Skipping Bedrock provider due to missing AWS credentials")
					c.Providers.Del(string(p.ID))
				}
				continue
			}
		case catwalk.InferenceProvider("hyper"):
			// Hyper provider support removed.
		default:
			// if the provider api or endpoint are missing we skip them
			v, err := resolver.ResolveValue(p.APIKey)
			if v == "" || err != nil {
				if configExists {
					slog.Warn("Skipping provider due to missing API key", "provider", p.ID)
					c.Providers.Del(string(p.ID))
				}
				continue
			}
		}
		c.Providers.Set(string(p.ID), prepared)
	}

	// Discover models concurrently for custom providers that need it.
	// A provider needs discovery when discover_models is explicitly true,
	// or when the models list is empty (auto-trigger, unless opted out).
	type discoveryResult struct {
		models []catwalk.Model
		err    error
	}

	discoveryResults := make(map[string]discoveryResult)
	var mu sync.Mutex
	var wg sync.WaitGroup

	discoverCtx, discoverCancel := context.WithTimeout(ctx, 3*time.Second)
	for id, pc := range c.Providers.Seq2() {
		if knownProviderNames[id] {
			continue
		}
		if pc.Disable || pc.BaseURL == "" {
			continue
		}
		wantsDiscovery := pc.AutoDiscoverModels != nil && *pc.AutoDiscoverModels
		autoTrigger := len(pc.Models) == 0 && (pc.AutoDiscoverModels == nil || *pc.AutoDiscoverModels)
		if !wantsDiscovery && !autoTrigger {
			continue
		}
		providerID := cmp.Or(pc.ID, id)
		cfg := discover.Config{
			ID:             providerID,
			BaseURL:        pc.BaseURL,
			APIKey:         pc.APIKey,
			ExtraHeaders:   pc.ExtraHeaders,
			ExistingModels: pc.Models,
		}
		providerType := cmp.Or(pc.Type, catwalk.TypeOpenAICompat)
		wg.Go(func() {
			models, err := discover.DiscoverModels(discoverCtx, cfg, resolver)
			if err == nil && len(models) > 0 {
				if enricher := discover.GetEnricher(string(providerType)); enricher != nil {
					models, _ = enricher.EnrichModels(discoverCtx, cfg, resolver, models)
				}
			}
			mu.Lock()
			discoveryResults[id] = discoveryResult{models: models, err: err}
			mu.Unlock()
		})
	}
	wg.Wait()
	discoverCancel()

	// Validate the custom providers.
	for id, providerConfig := range c.Providers.Seq2() {
		if knownProviderNames[id] {
			continue
		}

		// Make sure the provider ID is set.
		providerConfig.ID = id
		providerConfig.Name = cmp.Or(providerConfig.Name, id) // Use ID as name if not set
		// Default to OpenAI if not set.
		providerConfig.Type = cmp.Or(providerConfig.Type, catwalk.TypeOpenAICompat)
		if !slices.Contains(catwalk.KnownProviderTypes(), providerConfig.Type) &&
			!discover.IsKnownCustomProvider(string(providerConfig.Type)) {
			slog.Warn("Skipping custom provider due to unsupported provider type", "provider", id)
			c.Providers.Del(id)
			continue
		}

		if providerConfig.Disable {
			slog.Debug("Skipping custom provider due to disable flag", "provider", id)
			c.Providers.Del(id)
			continue
		}
		if providerConfig.APIKey == "" {
			slog.Warn("Provider is missing API key, this might be OK for local providers", "provider", id)
		}
		if providerConfig.BaseURL == "" {
			slog.Warn("Skipping custom provider due to missing API endpoint", "provider", id)
			c.Providers.Del(id)
			continue
		}

		// Apply discovery results if available.
		if result, ok := discoveryResults[id]; ok {
			if result.err != nil {
				slog.Warn("Model discovery failed", "provider", id, "error", result.err)
				if len(providerConfig.Models) == 0 {
					slog.Warn("Skipping provider with no models after failed discovery", "provider", id)
					c.Providers.Del(id)
					continue
				}
			} else if len(result.models) > 0 {
				providerConfig.Models = result.models
				slog.Info("Discovered models for provider", "provider", id, "count", len(result.models))
			}
		}

		if len(providerConfig.Models) == 0 {
			slog.Warn("Skipping custom provider because the provider has no models", "provider", id)
			c.Providers.Del(id)
			continue
		}

		apiKey, err := resolver.ResolveValue(providerConfig.APIKey)
		if apiKey == "" || err != nil {
			slog.Warn("Provider is missing API key, this might be OK for local providers", "provider", id)
		}
		baseURL, err := resolver.ResolveValue(providerConfig.BaseURL)
		if baseURL == "" || err != nil {
			slog.Warn("Skipping custom provider due to missing API endpoint", "provider", id, "error", err)
			c.Providers.Del(id)
			continue
		}

		// Custom-provider headers share the MCP error contract; see
		// the known-provider loop above.
		for k, v := range providerConfig.ExtraHeaders {
			resolved, err := resolver.ResolveValue(v)
			if err != nil {
				return fmt.Errorf("resolving provider %s header %q: %w", id, k, err)
			}
			if resolved == "" {
				delete(providerConfig.ExtraHeaders, k)
				continue
			}
			providerConfig.ExtraHeaders[k] = resolved
		}

		// Apply the Grok subscription routing to custom xAI providers
		// as well, so disabling default providers doesn't strand an
		// OAuth-authenticated xAI entry on the pay-as-you-go endpoint.
		if id == string(catwalk.InferenceProvider("xai")) && providerConfig.OAuthToken != nil {
			providerConfig.SetupGrokSubscription()
		}

		c.Providers.Set(id, providerConfig)
	}

	if c.Providers.Len() == 0 && c.Options.DisableDefaultProviders {
		return fmt.Errorf("default providers are disabled and there are no custom providers are configured")
	}

	return nil
}

func safeDataDir(workingDir, dataDir string) (string, bool) {
	if dataDir == "" {
		return "", false
	}

	baseAbs, err := filepath.Abs(workingDir)
	if err != nil {
		return "", false
	}
	// Compare canonical forms. The workspace root may have been typed or
	// discovered through a symlink, and the caller's candidate may spell the
	// same tree differently; comparing raw spellings would reject a
	// legitimate directory that is in fact workspace-contained.
	if resolved, err := filepath.EvalSymlinks(baseAbs); err == nil {
		baseAbs = resolved
	}

	candidate := dataDir
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(baseAbs, candidate)
	}
	candidateAbs, err := filepath.Abs(candidate)
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(candidateAbs); err == nil {
		candidateAbs = resolved
	}

	rel, err := filepath.Rel(baseAbs, candidateAbs)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}

	return filepath.Clean(candidateAbs), true
}

// workspaceDataDir resolves the default data directory for a workspace. The
// candidate is verified against its own parent directory rather than trusted
// on its spelling: a repository can plant a symlink at the default location
// (or discover state in a parent directory) whose target resolves outside the
// directory it sits in, which would redirect the SQLite database, config
// writes, and the panic-log mirror outside the workspace. When the resolved
// destination escapes, the operator-owned data directory is used instead —
// the one location a repository cannot influence.
func workspaceDataDir(workingDir string) string {
	dir := filepath.Join(workingDir, defaultDataDirectory)
	if path, ok := fsext.LookupClosestBounded(workingDir, projectBoundary(workingDir), defaultDataDirectory); ok {
		dir = path
	}
	// Comparing against the candidate's own parent keeps the intended
	// monorepo layout (state in a parent directory of the workspace)
	// working, while rejecting a symlink component that leaves it.
	if !filepathext.IsInside(dir, filepath.Dir(dir)) {
		slog.Warn(
			"Rejected workspace data directory whose resolved destination escapes its parent",
			"path", dir,
			"reason", "a symlink at the default data directory resolves outside the workspace",
		)
		return filepath.Dir(GlobalConfigData())
	}
	return dir
}

func (c *Config) setDefaults(workingDir, dataDir string) {
	if c.Options == nil {
		c.Options = &Options{}
	}
	if c.Options.TUI == nil {
		c.Options.TUI = &TUIOptions{}
	}

	if len(c.Options.GlobalContextPaths) == 0 {
		phosphorConfigDir := filepath.Dir(GlobalConfig())
		c.Options.GlobalContextPaths = []string{
			filepath.Join(phosphorConfigDir, "PHOSPHOR.md"),
			filepath.Join(filepath.Dir(phosphorConfigDir), "AGENTS.md"),
		}
	}
	slices.Sort(c.Options.GlobalContextPaths)
	c.Options.GlobalContextPaths = slices.Compact(c.Options.GlobalContextPaths)

	if safeDir, ok := safeDataDir(workingDir, dataDir); ok {
		c.Options.DataDirectory = safeDir
	} else if c.Options.DataDirectory == "" {
		c.Options.DataDirectory = workspaceDataDir(workingDir)
	}
	c.Options.DataDirectory = filepath.Clean(filepathext.UnsafeSmartJoin(workingDir, c.Options.DataDirectory))
	if c.Providers == nil {
		c.Providers = csync.NewMap[string, ProviderConfig]()
	}
	if c.Models == nil {
		c.Models = make(map[SelectedModelType]SelectedModel)
	}
	if c.RecentModels == nil {
		c.RecentModels = make(map[SelectedModelType][]SelectedModel)
	}
	if c.MCP == nil {
		c.MCP = make(map[string]MCPConfig)
	}
	if c.LSP == nil {
		c.LSP = make(map[string]LSPConfig)
	}
	if c.Services == nil {
		c.Services = make(map[string]ServiceEntry)
	}
	if _, exists := c.Services["tui"]; !exists {
		c.Services["tui"] = ServiceEntry{Enabled: true}
	}
	if _, exists := c.Services["http-api"]; !exists {
		c.Services["http-api"] = ServiceEntry{Enabled: true}
	}
	if _, exists := c.Services["openai-api"]; !exists {
		c.Services["openai-api"] = ServiceEntry{
			Enabled: true,
			Host:    "127.0.0.1",
			Port:    8643,
		}
	} else {
		entry := c.Services["openai-api"]
		if entry.Host == "" {
			entry.Host = "127.0.0.1"
		}
		if entry.Port == 0 {
			entry.Port = 8643
		}
		c.Services["openai-api"] = entry
	}
	if _, exists := c.Services["cron"]; !exists {
		c.Services["cron"] = ServiceEntry{
			Enabled:       true,
			JobsDirectory: ".phosphor/jobs",
		}
	} else {
		entry := c.Services["cron"]
		if entry.JobsDirectory == "" {
			entry.JobsDirectory = ".phosphor/jobs"
		}
		c.Services["cron"] = entry
	}
	if c.Security == nil {
		c.Security = &SecurityConfig{
			AllowedEgress: AllowedEgressConfig{
				HTTP: true,
			},
		}
	}

	// Apply defaults to vector_embeddings configuration
	if c.WorkspaceSearch == nil {
		c.WorkspaceSearch = &WorkspaceSearch{}
	}
	vemb := c.WorkspaceSearch.VectorEmbeddings
	if vemb == nil {
		c.WorkspaceSearch.VectorEmbeddings = &VectorEmbeddingIndex{}
		vemb = c.WorkspaceSearch.VectorEmbeddings
	}
	if vemb.MaxChunkSize == 0 {
		vemb.MaxChunkSize = 512
	}
	if vemb.ChunkOverlap == 0 {
		vemb.ChunkOverlap = 128
	}
	if vemb.EmbeddingDims == 0 {
		vemb.EmbeddingDims = 384
	}

	// Apply defaults to LSP configurations
	c.applyLSPDefaults()

	// Add the default context paths if they are not already present
	c.Options.ContextPaths = append(slices.Clone(defaultContextPaths), c.Options.ContextPaths...)

	slices.Sort(c.Options.ContextPaths)
	c.Options.ContextPaths = slices.Compact(c.Options.ContextPaths)

	// Add the default skills directories if not already present.
	for _, dir := range GlobalSkillsDirs() {
		if !slices.Contains(c.Options.SkillsPaths, dir) {
			c.Options.SkillsPaths = append(c.Options.SkillsPaths, dir)
		}
	}

	// Project specific skills dirs.
	c.Options.SkillsPaths = append(c.Options.SkillsPaths, ProjectSkillsDir(workingDir)...)

	if str, ok := os.LookupEnv("PHOSPHOR_DISABLE_PROVIDER_AUTO_UPDATE"); ok {
		c.Options.DisableProviderAutoUpdate, _ = strconv.ParseBool(str)
	}

	if str, ok := os.LookupEnv("PHOSPHOR_DISABLE_DEFAULT_PROVIDERS"); ok {
		c.Options.DisableDefaultProviders, _ = strconv.ParseBool(str)
	}

	if c.Options.Attribution == nil {
		c.Options.Attribution = &Attribution{
			TrailerStyle:  TrailerStyleAssistedBy,
			GeneratedWith: true,
		}
	} else if c.Options.Attribution.TrailerStyle == "" {
		// Migrate deprecated co_authored_by or apply default
		if c.Options.Attribution.CoAuthoredBy != nil {
			if *c.Options.Attribution.CoAuthoredBy {
				c.Options.Attribution.TrailerStyle = TrailerStyleCoAuthoredBy
			} else {
				c.Options.Attribution.TrailerStyle = TrailerStyleNone
			}
		} else {
			c.Options.Attribution.TrailerStyle = TrailerStyleAssistedBy
		}
	}

	c.Options.InitializeAs = cmp.Or(c.Options.InitializeAs, defaultInitializeAs)

	// Apply logging defaults. Logging is disabled by default (safe).
	if c.Options.Logging != nil {
		if c.Options.Logging.Level == "" {
			c.Options.Logging.Level = "info"
		}
		if c.Options.Logging.MaxSizeMB <= 0 {
			c.Options.Logging.MaxSizeMB = 10
		}
		if c.Options.Logging.MaxAgeDays <= 0 {
			c.Options.Logging.MaxAgeDays = 30
		}
	}

	if c.Options.Agent == nil {
		c.Options.Agent = &AgentConfig{}
	}
	if c.Options.Agent.ActiveProfile == "" {
		c.Options.Agent.ActiveProfile = "default"
	}
	if c.Options.Agent.MicroCompaction == nil {
		c.Options.Agent.MicroCompaction = &MicroCompactionConfig{}
	}
	if c.Options.Agent.MicroCompaction.Threshold <= 0 || c.Options.Agent.MicroCompaction.Threshold > 1 {
		c.Options.Agent.MicroCompaction.Threshold = 0.5
	}
	if c.Options.Agent.MicroCompaction.RetentionTurns <= 0 {
		c.Options.Agent.MicroCompaction.RetentionTurns = 8
	}
}

// applyLSPDefaults applies default values from powernap to LSP configurations
func (c *Config) applyLSPDefaults() {
	// Get powernap's default configuration
	configManager := powernapConfig.NewManager()
	configManager.LoadDefaults()

	// Apply defaults to each LSP configuration
	for name, cfg := range c.LSP {
		// Try to get defaults from powernap based on name or command name.
		base, ok := configManager.GetServer(name)
		if !ok {
			base, ok = configManager.GetServer(cfg.Command)
			if !ok {
				continue
			}
		}
		if cfg.Options == nil {
			cfg.Options = base.Settings
		}
		if cfg.InitOptions == nil {
			cfg.InitOptions = base.InitOptions
		}
		if len(cfg.FileTypes) == 0 {
			cfg.FileTypes = base.FileTypes
		}
		if len(cfg.RootMarkers) == 0 {
			cfg.RootMarkers = base.RootMarkers
		}
		cfg.Command = cmp.Or(cfg.Command, base.Command)
		if len(cfg.Args) == 0 {
			cfg.Args = base.Args
		}
		if len(cfg.Env) == 0 {
			cfg.Env = base.Environment
		}
		// Update the config in the map
		c.LSP[name] = cfg
	}
}

func (c *Config) defaultModelSelection(knownProviders []catwalk.Provider) (largeModel SelectedModel, smallModel SelectedModel, err error) {
	if len(knownProviders) == 0 && c.Providers.Len() == 0 {
		err = fmt.Errorf("no providers configured, please configure at least one provider")
		return largeModel, smallModel, err
	}

	// Use the first provider enabled based on the known providers order
	// if no provider found that is known use the first provider configured
	for _, p := range knownProviders {
		providerConfig, ok := c.Providers.Get(string(p.ID))
		if !ok || providerConfig.Disable {
			continue
		}
		defaultLargeModel := c.GetModel(string(p.ID), p.DefaultLargeModelID)
		if defaultLargeModel == nil {
			slog.Warn("Default large model %s not found for provider %s", p.DefaultLargeModelID, p.ID)
			if len(providerConfig.Models) == 0 {
				return largeModel, smallModel, fmt.Errorf("default large model %s not found for provider %s", p.DefaultLargeModelID, p.ID)
			}
			defaultLargeModel = &providerConfig.Models[0]
		}
		largeModel = SelectedModel{
			Provider:        string(p.ID),
			Model:           defaultLargeModel.ID,
			MaxTokens:       defaultLargeModel.DefaultMaxTokens,
			ReasoningEffort: defaultLargeModel.DefaultReasoningEffort,
		}

		// The small slot is intentionally left unset: small-model
		// consumers fall back to the large model instead of guessing
		// one from the catalog.
		return largeModel, smallModel, err
	}

	enabledProviders := c.EnabledProviders()
	slices.SortFunc(enabledProviders, func(a, b ProviderConfig) int {
		return strings.Compare(a.ID, b.ID)
	})

	if len(enabledProviders) == 0 {
		err = fmt.Errorf("no providers configured, please configure at least one provider")
		return largeModel, smallModel, err
	}

	providerConfig := enabledProviders[0]
	if len(providerConfig.Models) == 0 {
		err = fmt.Errorf("provider %s has no models configured", providerConfig.ID)
		return largeModel, smallModel, err
	}
	defaultLargeModel := c.GetModel(providerConfig.ID, providerConfig.Models[0].ID)
	largeModel = SelectedModel{
		Provider:  providerConfig.ID,
		Model:     defaultLargeModel.ID,
		MaxTokens: defaultLargeModel.DefaultMaxTokens,
	}
	defaultSmallModel := c.GetModel(providerConfig.ID, providerConfig.Models[0].ID)
	smallModel = SelectedModel{
		Provider:  providerConfig.ID,
		Model:     defaultSmallModel.ID,
		MaxTokens: defaultSmallModel.DefaultMaxTokens,
	}
	return largeModel, smallModel, err
}

func configureSelectedModels(store *ConfigStore, knownProviders []catwalk.Provider, persist bool) error {
	c := store.config
	defaultLarge, defaultSmall, err := c.defaultModelSelection(knownProviders)
	if err != nil {
		return fmt.Errorf("failed to select default models: %w", err)
	}
	large, small := defaultLarge, defaultSmall

	largeModelSelected, largeModelConfigured := c.Models[SelectedModelTypeLarge]
	if largeModelConfigured {
		if largeModelSelected.Model != "" {
			large.Model = largeModelSelected.Model
		}
		if largeModelSelected.Provider != "" {
			large.Provider = largeModelSelected.Provider
		}
		model := c.GetModel(large.Provider, large.Model)
		if model == nil {
			large = defaultLarge
			if persist {
				if err := store.UpdatePreferredModel(ScopeGlobal, SelectedModelTypeLarge, large); err != nil {
					return fmt.Errorf("failed to update preferred large model: %w", err)
				}
			}
		} else {
			if largeModelSelected.MaxTokens > 0 {
				large.MaxTokens = largeModelSelected.MaxTokens
			} else {
				large.MaxTokens = model.DefaultMaxTokens
			}
			if largeModelSelected.ReasoningEffort != "" {
				large.ReasoningEffort = largeModelSelected.ReasoningEffort
			}
			large.Think = largeModelSelected.Think
			if largeModelSelected.Temperature != nil {
				large.Temperature = largeModelSelected.Temperature
			}
			if largeModelSelected.TopP != nil {
				large.TopP = largeModelSelected.TopP
			}
			if largeModelSelected.TopK != nil {
				large.TopK = largeModelSelected.TopK
			}
			if largeModelSelected.FrequencyPenalty != nil {
				large.FrequencyPenalty = largeModelSelected.FrequencyPenalty
			}
			if largeModelSelected.PresencePenalty != nil {
				large.PresencePenalty = largeModelSelected.PresencePenalty
			}
			if largeModelSelected.Seed != nil {
				large.Seed = largeModelSelected.Seed
			}
			if largeModelSelected.MinP != nil {
				large.MinP = largeModelSelected.MinP
			}
			if largeModelSelected.RepetitionPenalty != nil {
				large.RepetitionPenalty = largeModelSelected.RepetitionPenalty
			}
			if len(largeModelSelected.Stop) > 0 {
				large.Stop = largeModelSelected.Stop
			}
			if largeModelSelected.TopLogProbs != nil {
				large.TopLogProbs = largeModelSelected.TopLogProbs
			}
			if largeModelSelected.MaxThinkingTokens != nil {
				large.MaxThinkingTokens = largeModelSelected.MaxThinkingTokens
			}
		}
	}
	smallModelSelected, smallModelConfigured := c.Models[SelectedModelTypeSmall]
	if smallModelConfigured {
		if smallModelSelected.Model != "" {
			small.Model = smallModelSelected.Model
		}
		if smallModelSelected.Provider != "" {
			small.Provider = smallModelSelected.Provider
		}

		model := c.GetModel(small.Provider, small.Model)
		if model == nil {
			// The configured small model no longer resolves (provider
			// removed or renamed). Fall back to the large model instead
			// of persisting a catalog guess.
			slog.Warn("Configured small model not found, falling back to large model",
				"provider", small.Provider, "model", small.Model)
			small = large
		} else {
			if smallModelSelected.MaxTokens > 0 {
				small.MaxTokens = smallModelSelected.MaxTokens
			} else {
				small.MaxTokens = model.DefaultMaxTokens
			}
			if smallModelSelected.ReasoningEffort != "" {
				small.ReasoningEffort = smallModelSelected.ReasoningEffort
			}
			if smallModelSelected.Temperature != nil {
				small.Temperature = smallModelSelected.Temperature
			}
			if smallModelSelected.TopP != nil {
				small.TopP = smallModelSelected.TopP
			}
			if smallModelSelected.TopK != nil {
				small.TopK = smallModelSelected.TopK
			}
			if smallModelSelected.FrequencyPenalty != nil {
				small.FrequencyPenalty = smallModelSelected.FrequencyPenalty
			}
			if smallModelSelected.PresencePenalty != nil {
				small.PresencePenalty = smallModelSelected.PresencePenalty
			}
			if smallModelSelected.Seed != nil {
				small.Seed = smallModelSelected.Seed
			}
			if smallModelSelected.MinP != nil {
				small.MinP = smallModelSelected.MinP
			}
			if smallModelSelected.RepetitionPenalty != nil {
				small.RepetitionPenalty = smallModelSelected.RepetitionPenalty
			}
			if len(smallModelSelected.Stop) > 0 {
				small.Stop = smallModelSelected.Stop
			}
			if smallModelSelected.TopLogProbs != nil {
				small.TopLogProbs = smallModelSelected.TopLogProbs
			}
			if smallModelSelected.MaxThinkingTokens != nil {
				small.MaxThinkingTokens = smallModelSelected.MaxThinkingTokens
			}
			small.Think = smallModelSelected.Think
		}
	}

	// When small isn't configured it falls back to the large model
	// rather than auto-selecting one from the provider catalog — the
	// auto-pick landed on arbitrary providers users never chose.
	if _, ok := c.Models[SelectedModelTypeSmall]; !ok {
		slog.Info("Small model not configured, falling back to large model", "provider", large.Provider, "model", large.Model)
		small = large
	}

	c.Models[SelectedModelTypeLarge] = large
	c.Models[SelectedModelTypeSmall] = small
	return nil
}

// lookupConfigs searches config files starting at cwd and walking up
// through the current project. The upward walk stops at the git
// working tree root when one can be detected, otherwise at cwd itself,
// so an unrelated phosphor.json placed above the project is never picked
// up. Global user-level config locations are always included
// regardless of the boundary.
func lookupConfigs(cwd string) []string {
	// prepend default config paths
	configPaths := []string{
		GlobalConfig(),
		GlobalConfigData(),
	}

	configNames := []string{appName + ".json", "." + appName + ".json"}

	foundConfigs, err := fsext.LookupBounded(cwd, projectBoundary(cwd), configNames...)
	if err != nil {
		// returns at least default configs
		return configPaths
	}

	// reverse order so last config has more priority
	slices.Reverse(foundConfigs)

	return append(configPaths, foundConfigs...)
}

func loadFromConfigPaths(configPaths []string) (*Config, []string, error) {
	var configs [][]byte
	var loaded []string

	for _, path := range configPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, fmt.Errorf("failed to open config file %s: %w", path, err)
		}
		if len(data) == 0 {
			continue
		}
		if !json.Valid(data) {
			return nil, nil, fmt.Errorf("invalid JSON in config file %s", path)
		}
		configs = append(configs, data)
		loaded = append(loaded, path)
	}

	cfg, err := loadFromBytes(configs)
	if err != nil {
		return nil, nil, err
	}
	return cfg, loaded, nil
}

func loadFromBytes(configs [][]byte) (*Config, error) {
	if len(configs) == 0 {
		return &Config{}, nil
	}

	data, err := jsonmerge.Merge(configs...)
	if err != nil {
		slog.Error("Could not merge config", "err", err, "input_count", len(configs))
		return nil, err
	}
	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}

	// For compatibility and user convenience: check if "agent" is present at the root level of the JSON data.
	if gjson.GetBytes(data, "agent").Exists() {
		if config.Options == nil {
			config.Options = &Options{}
		}
		var agentCfg AgentConfig
		agentRaw := gjson.GetBytes(data, "agent").Raw
		if err := json.Unmarshal([]byte(agentRaw), &agentCfg); err == nil {
			// If options.agent was specified, let its fields override the root agent config fields.
			if config.Options.Agent != nil {
				if gjson.GetBytes(data, "options.agent.enable_reflection").Exists() {
					agentCfg.EnableReflection = config.Options.Agent.EnableReflection
				}
				if gjson.GetBytes(data, "options.agent.max_turns").Exists() {
					agentCfg.MaxTurns = config.Options.Agent.MaxTurns
				}
				if gjson.GetBytes(data, "options.agent.active_profile").Exists() {
					agentCfg.ActiveProfile = config.Options.Agent.ActiveProfile
				}
			}
			config.Options.Agent = &agentCfg
		}
	}

	return &config, nil
}

func hasAWSCredentials(env env.Env) bool {
	if env.Get("AWS_BEARER_TOKEN_BEDROCK") != "" {
		return true
	}

	if env.Get("AWS_ACCESS_KEY_ID") != "" && env.Get("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}

	if env.Get("AWS_PROFILE") != "" || env.Get("AWS_DEFAULT_PROFILE") != "" {
		return true
	}

	if env.Get("AWS_REGION") != "" || env.Get("AWS_DEFAULT_REGION") != "" {
		return true
	}

	if env.Get("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") != "" ||
		env.Get("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" {
		return true
	}

	if _, err := os.Stat(filepath.Join(home.Dir(), ".aws/credentials")); err == nil && !testing.Testing() {
		return true
	}
	if _, err := os.Stat(filepath.Join(home.Dir(), ".aws/login")); err == nil && !testing.Testing() {
		return true
	}

	return false
}

// migrateDisableNotifications migrates the deprecated disable_notifications
// field to notification_style. It checks both the user config (~/.config) and
// data config (~/.local) files. If disable_notifications is true, it sets
// notification_style to "disabled" in the data file. Regardless of value, it
// removes disable_notifications from any file that contains it.
func migrateDisableNotifications() {
	globalConfig := GlobalConfig()
	dataConfig := GlobalConfigData()

	var wasDisabled bool
	filesToClean := []string{}

	for _, path := range []string{globalConfig, dataConfig} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if gjson.Get(string(data), "options.disable_notifications").Exists() {
			filesToClean = append(filesToClean, path)
			if gjson.Get(string(data), "options.disable_notifications").Bool() {
				wasDisabled = true
			}
		}
	}

	if len(filesToClean) == 0 {
		return
	}

	// If notifications were disabled, persist the equivalent notification_style.
	if wasDisabled {
		data, err := os.ReadFile(dataConfig)
		if err == nil {
			if !gjson.Get(string(data), "options.notification_style").Exists() {
				updated, err := sjson.Set(string(data), "options.notification_style", "disabled")
				if err == nil {
					if err := atomicWriteFile(dataConfig, []byte(updated), 0o600); err != nil {
						slog.Warn("Failed to migrate disable_notifications to notification_style", "error", err)
					} else {
						slog.Info("Migrated disable_notifications: true to notification_style: disabled")
					}
				}
			}
		}
	}

	// Remove disable_notifications from all files that contain it.
	for _, path := range filesToClean {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		updated, err := sjson.Delete(string(data), "options.disable_notifications")
		if err != nil {
			slog.Warn("Failed to remove deprecated disable_notifications field", "path", path, "error", err)
			continue
		}
		if err := atomicWriteFile(path, []byte(updated), 0o600); err != nil {
			slog.Warn("Failed to write migrated config", "path", path, "error", err)
		}
	}
}

// GlobalConfig returns the global configuration file path for the application.
func GlobalConfig() string {
	if phosphorGlobal := os.Getenv("PHOSPHOR_GLOBAL_CONFIG"); phosphorGlobal != "" {
		return filepath.Join(phosphorGlobal, fmt.Sprintf("%s.json", appName))
	}
	return filepath.Join(home.Config(), appName, fmt.Sprintf("%s.json", appName))
}

// GlobalCacheDir returns the path to the global cache directory for the
// application.
func GlobalCacheDir() string {
	if phosphorCache := os.Getenv("PHOSPHOR_CACHE_DIR"); phosphorCache != "" {
		return phosphorCache
	}
	if xdgCacheHome := os.Getenv("XDG_CACHE_HOME"); xdgCacheHome != "" {
		return filepath.Join(xdgCacheHome, appName)
	}
	if runtime.GOOS == "windows" {
		localAppData := cmp.Or(
			os.Getenv("LOCALAPPDATA"),
			filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local"),
		)
		return filepath.Join(localAppData, appName, "cache")
	}
	return filepath.Join(home.Dir(), ".cache", appName)
}

// ProjectConfigs returns list of current project configs paths.
func ProjectConfigs(cwd string) []string {
	return lookupConfigs(cwd)
}

// GlobalConfigData returns the path to the main data directory for the application.
// this config is used when the app overrides configurations instead of updating the global config.
func GlobalConfigData() string {
	if phosphorData := os.Getenv("PHOSPHOR_GLOBAL_DATA"); phosphorData != "" {
		return filepath.Join(phosphorData, fmt.Sprintf("%s.json", appName))
	}
	if xdgDataHome := os.Getenv("XDG_DATA_HOME"); xdgDataHome != "" {
		return filepath.Join(xdgDataHome, appName, fmt.Sprintf("%s.json", appName))
	}

	// return the path to the main data directory
	// for windows, it should be in `%LOCALAPPDATA%/phosphor/`
	// for linux and macOS, it should be in `$HOME/.local/share/phosphor/`
	if runtime.GOOS == "windows" {
		localAppData := cmp.Or(
			os.Getenv("LOCALAPPDATA"),
			filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local"),
		)
		return filepath.Join(localAppData, appName, fmt.Sprintf("%s.json", appName))
	}

	return filepath.Join(home.Dir(), ".local", "share", appName, fmt.Sprintf("%s.json", appName))
}

// GlobalWorkspaceDir returns the path to the global server workspace
// directory. This directory acts as a meta-workspace for the server
// process, giving it a real workingDir so that config loading, scoped
// writes, and provider resolution behave identically to project
// workspaces.
func GlobalWorkspaceDir() string {
	return filepath.Dir(GlobalConfigData())
}

func assignIfNil[T any](ptr **T, val T) {
	if *ptr == nil {
		*ptr = &val
	}
}

func isInsideWorktree() bool {
	// Ambient probe: run through the shared neutralization policy so a
	// hostile repo cannot execute code at startup.
	out, code, err := gitenv.Run(
		context.Background(),
		".",
		10*time.Second,
		0,
		"rev-parse", "--is-inside-work-tree",
	)
	return err == nil && code == 0 && strings.TrimSpace(out) == "true"
}

// worktreeRoot returns the absolute path of the git working tree root for
// dir, or the empty string if dir is not inside a working tree (bare
// repositories, missing git binary, plain directories, or any other
// failure mode). Linked worktrees and submodules each report their own
// top-level, which is what callers want when bounding lookups.
func worktreeRoot(dir string) string {
	out, code, err := gitenv.Run(
		context.Background(),
		dir,
		10*time.Second,
		0,
		"rev-parse", "--show-toplevel",
	)
	if err != nil || code != 0 {
		return ""
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	return abs
}

// projectBoundary returns the directory at which an upward configuration
// search rooted at dir should stop. It is the git working tree root when
// one can be detected, otherwise dir itself. Returning dir as a
// fallback keeps Phosphor from silently adopting state files placed above
// the current project.
func projectBoundary(dir string) string {
	if root := worktreeRoot(dir); root != "" {
		return root
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

// GlobalSkillsDirs returns the default directories for Agent Skills.
// Skills in these directories are auto-discovered and their files can be read
// without permission prompts.
func GlobalSkillsDirs() []string {
	if phosphorSkills := os.Getenv("PHOSPHOR_SKILLS_DIR"); phosphorSkills != "" {
		return []string{phosphorSkills}
	}

	paths := []string{
		filepath.Join(home.Config(), appName, "skills"),
		filepath.Join(home.Config(), "agents", "skills"),
		// Per the Agent Skills spec, scan ~/.agents/skills
		filepath.Join(home.Dir(), ".agents", "skills"),
		filepath.Join(home.Dir(), ".claude", "skills"),
	}

	// On Windows, also load from app data on top of `$HOME/.config/phosphor`.
	// This is here mostly for backwards compatibility.
	if runtime.GOOS == "windows" {
		appData := cmp.Or(
			os.Getenv("LOCALAPPDATA"),
			filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local"),
		)
		paths = append(
			paths,
			filepath.Join(appData, appName, "skills"),
			filepath.Join(appData, "agents", "skills"),
		)
	}

	return paths
}

// projectSkillSubdirs lists the conventional subdirectories where
// project-level skills are discovered. Shared across working-dir and
// git-root lookups to prevent drift when a new convention is added.
var projectSkillSubdirs = []string{
	".agents/skills",
	".phosphor/skills",
	".claude/skills",
	".cursor/skills",
}

// ProjectSkillsDir returns the default project directories for which Phosphor
// will look for skills. In addition to the working directory, it also
// checks the git working tree root so that monorepo-level skills are
// discovered when the user is inside a subdirectory.
// Working-directory paths come first so local skills take precedence
// over monorepo-level ones.
func ProjectSkillsDir(workingDir string) []string {
	dirs := make([]string, 0, len(projectSkillSubdirs)*2)
	for _, sub := range projectSkillSubdirs {
		dirs = append(dirs, filepath.Join(workingDir, sub))
	}

	// When the working directory is inside a git repository, also look at
	// the repository root so monorepo-level .agents/skills are found.
	if root := worktreeRoot(workingDir); root != "" && root != workingDir {
		for _, sub := range projectSkillSubdirs {
			dirs = append(dirs, filepath.Join(root, sub))
		}
	}

	return dirs
}

func isAppleTerminal() bool { return os.Getenv("TERM_PROGRAM") == "Apple_Terminal" }

// normalizeHookEvent maps user-provided event names to their canonical
// form. Matching is case-insensitive and accepts snake_case variants
// (e.g. "pre_tool_use" → "PreToolUse").
func normalizeHookEvent(name string) string {
	switch strings.ToLower(strings.ReplaceAll(name, "_", "")) {
	case "pretooluse":
		return "PreToolUse"
	case "stop":
		return "Stop"
	case "sessionend":
		return "SessionEnd"
	default:
		return name
	}
}

// ValidateHooks normalizes event names and checks that every configured
// hook has a command and a syntactically valid matcher regex. Matcher
// compilation used for matching is owned by hooks.Runner; this function
// only validates up front so the user sees config errors at load time
// rather than on the first tool call.
func (c *Config) ValidateHooks() error {
	// Normalize event name keys.
	for event, eventHooks := range c.Hooks {
		canonical := normalizeHookEvent(event)
		if canonical != event {
			c.Hooks[canonical] = append(c.Hooks[canonical], eventHooks...)
			delete(c.Hooks, event)
		}
	}

	for event, eventHooks := range c.Hooks {
		for i, h := range eventHooks {
			if h.Command == "" {
				return fmt.Errorf("hook %s[%d]: command is required", event, i)
			}
			if h.Matcher == "" {
				continue
			}
			if _, err := regexp.Compile(h.Matcher); err != nil {
				return fmt.Errorf("hook %s[%d]: invalid matcher regex %q: %w", event, i, h.Matcher, err)
			}
			if err := saferegex.Check(h.Matcher); err != nil {
				return fmt.Errorf("hook %s[%d]: matcher regex %q rejected: %w", event, i, h.Matcher, err)
			}
		}
	}
	return nil
}

// MemoryAskModes is the closed set of write-approval postures the ask dial accepts.
var MemoryAskModes = []string{"ask", "balanced", "auto"}

// MemoryProactiveRecallModes is the closed set of session-start recall postures.
var MemoryProactiveRecallModes = []string{"off", "hint", "on"}

// MemoryCrossSessionModes is the closed set of cross-session recall postures.
var MemoryCrossSessionModes = []string{"isolated", "related", "transcript"}

// MemoryHumanEditModes is the closed set of human-edit authority postures.
var MemoryHumanEditModes = []string{"authoritative", "advisory"}

// memoryCategories is the closed menu of named categories the confirm/ignore/
// untunable lists may reference. It mirrors memory.Categories; a test asserts the
// two stay identical. An off-menu value is a load-time error rather than a silent
// no-op, which is the whole guard against a typo leaving a user un-protected.
var memoryCategories = []string{
	"decisions", "requirements", "user-stated", "hot-set",
	"archive-adds", "chore-notes", "inferred", "policy",
	"other-session-working-state",
}

// MemoryCategories returns a copy of the closed category menu for validation and
// tooling surfaces.
func MemoryCategories() []string {
	return append([]string(nil), memoryCategories...)
}

func memoryOneOf(list []string, value string) bool {
	for _, v := range list {
		if strings.EqualFold(v, value) {
			return true
		}
	}
	return false
}

// memoryClosest returns the menu entry that most resembles value for a "did you
// mean" hint, or the empty string when nothing is close enough to suggest.
func memoryClosest(list []string, value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	best, bestScore := "", 0.0
	for _, c := range list {
		score := labelOverlap(c, value)
		if score > bestScore {
			best, bestScore = c, score
		}
	}
	if bestScore < 0.34 {
		return ""
	}
	return best
}

// labelOverlap is a cheap multiset similarity score between two short labels, used
// only to phrase a suggestion. It is deliberately simple; it is not a tokenizer.
func labelOverlap(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	counts := map[rune]int{}
	for _, r := range a {
		counts[r]++
	}
	seenB := 0
	shared := 0
	for _, r := range b {
		seenB++
		if counts[r] > 0 {
			shared++
			counts[r]--
		}
	}
	denominator := len(counts)
	if seenB > denominator {
		denominator = seenB
	}
	if denominator == 0 {
		return 0
	}
	return float64(shared) / float64(denominator)
}

// ValidateMemory checks the memory block at load time so a bad dial position or an
// off-menu category is an error the user sees immediately, not a silent no-op during
// a turn. Enum fields are either empty (use the default) or exactly on their menu.
func (c *Config) ValidateMemory() error {
	m := c.Memory
	if m == nil {
		return nil
	}
	if m.Ask != "" && !memoryOneOf(MemoryAskModes, m.Ask) {
		return memoryEnumError("memory.ask", m.Ask, MemoryAskModes)
	}
	if m.ProactiveRecall != "" && !memoryOneOf(MemoryProactiveRecallModes, m.ProactiveRecall) {
		return memoryEnumError("memory.proactive_recall", m.ProactiveRecall, MemoryProactiveRecallModes)
	}
	if m.CrossSession != "" && !memoryOneOf(MemoryCrossSessionModes, m.CrossSession) {
		return memoryEnumError("memory.cross_session", m.CrossSession, MemoryCrossSessionModes)
	}
	if m.HumanEdits != "" && !memoryOneOf(MemoryHumanEditModes, m.HumanEdits) {
		return memoryEnumError("memory.human_edits", m.HumanEdits, MemoryHumanEditModes)
	}
	for _, field := range []struct {
		name string
		list []string
	}{
		{"memory.confirm", m.Confirm},
		{"memory.ignore", m.Ignore},
		{"memory.untunable", m.Untunable},
	} {
		for _, value := range field.list {
			if memoryOneOf(memoryCategories, value) {
				continue
			}
			if hint := memoryClosest(memoryCategories, value); hint != "" {
				return fmt.Errorf("%s %q is not a known category; did you mean %q?", field.name, value, hint)
			}
			return fmt.Errorf("%s %q is not a known category; the menu is %v", field.name, value, memoryCategories)
		}
	}
	if m.MaxInjectBytes < 0 || m.MaxUnusedDays < 0 || m.MaxAsksPerTurn < 0 || m.MinSamples < 0 {
		return fmt.Errorf("memory: byte/day/ask/sample counts must not be negative")
	}
	return nil
}

func memoryEnumError(field, value string, menu []string) error {
	if hint := memoryClosest(menu, value); hint != "" {
		return fmt.Errorf("%s %q is not one of %v; did you mean %q?", field, value, menu, hint)
	}
	return fmt.Errorf("%s %q is not one of %v", field, value, menu)
}
