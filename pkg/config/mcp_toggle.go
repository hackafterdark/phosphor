package config

import (
	"fmt"
)

// SetMCPDisabled sets the disabled state for an MCP server and persists it.
// It checks both workspace and global scopes to find where the server is
// defined, then updates the disabled field in that scope.
func (s *ConfigStore) SetMCPDisabled(name string, disabled bool) error {
	serverKey := "mcp." + name
	disabledKey := serverKey + ".disabled"

	// Check workspace scope first, then global.
	if s.HasConfigField(ScopeWorkspace, serverKey) {
		if err := s.SetConfigField(ScopeWorkspace, disabledKey, disabled); err != nil {
			return fmt.Errorf("failed to update workspace config: %w", err)
		}
		return nil
	}

	if s.HasConfigField(ScopeGlobal, serverKey) {
		if err := s.SetConfigField(ScopeGlobal, disabledKey, disabled); err != nil {
			return fmt.Errorf("failed to update global config: %w", err)
		}
		return nil
	}

	return fmt.Errorf("MCP server %q not found in workspace or global config", name)
}
