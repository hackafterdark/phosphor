package commands

// SlashCommand represents a user-typeable slash command.
type SlashCommand struct {
	Name        string
	Description string
	Arguments   []string
}

// SlashCommands is a registry of available slash commands.
var SlashCommands = []SlashCommand{
	{
		Name:        "goal",
		Description: "Manage session goal",
		Arguments:   []string{"clear"},
	},
	{
		Name:        "menu",
		Description: "Open the command menu",
	},
	{
		Name:        "stats",
		Description: "Open the usage statistics dialog",
	},
	{
		Name:        "learn",
		Description: "Teach the agent a new skill from a URL, directory, or text",
		Arguments:   []string{"<url, path, or description>"},
	},
	{
		Name:        "quit",
		Description: "Quit the application",
	},
	{
		Name:        "name",
		Description: "Name or rename the current session",
		Arguments:   []string{"<title>"},
	},
	{
		Name:        "languages",
		Description: "Configure structural search languages",
	},
	{
		Name:        "pin",
		Description: "Pin or unpin the current session",
	},
	{
		Name:        "compact",
		Description: "On-demand session summarization (compaction)",
	},
	{
		Name:        "memory",
		Description: "Inspect and manage the memory vault (bare opens the status dialog; review, sources, fsck, budget, policy, key)",
		Arguments:   []string{"[review|sources|fsck|budget|policy|key|pin|unpin|demote|dispute|retire|cite]"},
	},
	{
		Name:        "update",
		Description: "Check for and install a phosphor update",
	},
}

// GetSlashCommands returns all registered slash commands.
func GetSlashCommands() []SlashCommand {
	return SlashCommands
}

// GetSlashCommandNames returns the names of all registered slash commands.
func GetSlashCommandNames() []string {
	names := make([]string, len(SlashCommands))
	for i, cmd := range SlashCommands {
		names[i] = cmd.Name
	}
	return names
}
