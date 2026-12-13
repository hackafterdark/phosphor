package cmd

import (
	"fmt"
	"os"

	"github.com/hackafterdark/phosphor/internal/update"
	"github.com/hackafterdark/phosphor/internal/version"
	"github.com/spf13/cobra"
)

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Check for and install phosphor updates",
	Long: `Check for a newer phosphor release and optionally install it.

By default (auto mode), development builds rebuild from the local source
tree while release builds download the latest pre-built asset from the
official GitHub releases. Use --source to force a rebuild or --download to
force a download.

The running binary is never overwritten in place: the new binary is built
or downloaded to a temporary file, verified, smoke-tested, and then swapped
in via an atomic rename. Restart phosphor after updating to activate the
new version.`,
	Example: `
# Check if a newer version is available (no changes)
phosphor update --check

# Auto mode: rebuild for dev builds, download for release builds
phosphor update

# Force rebuild from the local source tree
phosphor update --source

# Force download the latest pre-built release
phosphor update --download
`,
	RunE: runUpdate,
}

func init() {
	updateCmd.Flags().Bool("check", false, "Only check for updates, don't install")
	updateCmd.Flags().Bool("source", false, "Force rebuild from the local source tree")
	updateCmd.Flags().Bool("download", false, "Force download the latest pre-built release")
	updateCmd.Flags().String("source-dir", "", "Source tree for --source (default: directory containing the executable)")
	updateCmd.MarkFlagsMutuallyExclusive("source", "download")
}

func runUpdate(cmd *cobra.Command, args []string) error {
	checkOnly, _ := cmd.Flags().GetBool("check")
	forceSource, _ := cmd.Flags().GetBool("source")
	forceDownload, _ := cmd.Flags().GetBool("download")
	sourceDir, _ := cmd.Flags().GetString("source-dir")

	current := version.Version

	if checkOnly {
		return runUpdateCheck(cmd, current)
	}

	mode := update.ModeAuto
	switch {
	case forceSource:
		mode = update.ModeRebuild
	case forceDownload:
		mode = update.ModeDownload
	}

	logf := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
	}

	result, err := update.Run(cmd.Context(), current, update.RunOptions{
		Mode:      mode,
		SourceDir: sourceDir,
		Logf:      logf,
	})
	if err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, result.Detail)
	return nil
}

// runUpdateCheck performs a check-only update check and prints the result.
func runUpdateCheck(cmd *cobra.Command, current string) error {
	info, err := update.Check(cmd.Context(), current, update.Default)
	if err != nil {
		return err
	}

	fmt.Printf("Current version: %s\n", info.Current)
	fmt.Printf("Latest version:  %s\n", info.Latest)
	fmt.Printf("Release page:    %s\n", info.URL)

	if info.IsDevelopment() {
		fmt.Println("\nThis is a development build. Use 'phosphor update --source' to rebuild from source.")
		return nil
	}

	if info.Available() {
		fmt.Println("\nA newer version is available. Run 'phosphor update' to install it.")
	} else {
		fmt.Println("\nYou're up to date.")
	}
	return nil
}
