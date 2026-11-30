package cmd

// daemon noun group (#13 PR C). Legacy top-level shutdown/upgrade and
// the old foreground `daemon` command remain as hidden deprecated
// aliases; removal at v2.0 per the RFC migration plan.

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var daemonCmdGroup = &cobra.Command{
	Use:   "daemon",
	Short: "Manage the supervisor daemon (status/shutdown/upgrade)",
	Long: `Everything about the daemon itself:

  godo daemon status     ping: PID, uptime, daemon + CLI builds
  godo daemon shutdown   stop the daemon and every job it owns
  godo daemon upgrade    stop the daemon so the next call spawns the new binary
  godo daemon run --fg   run the supervisor in the foreground (debug)`,
}

var daemonStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show daemon PID, uptime and build info",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		ping := pingDaemonOrExit()
		fmt.Printf("daemon pid      %d\n", ping.PID)
		fmt.Printf("uptime          %s\n", formatUptime(ping.UptimeSecs))
		fmt.Printf("protocol        %s\n", ping.Version)
		fmt.Printf("daemon build    %s\n", ping.BuildVersion)
		if cliBuild := cliBuildShort(); cliBuild != ping.BuildVersion {
			fmt.Printf("cli build       %s  (run 'godo daemon upgrade' to refresh)\n", cliBuild)
		} else {
			fmt.Printf("cli build       %s\n", cliBuild)
		}
	},
}

var daemonShutdownCmd = &cobra.Command{
	Use:   "shutdown",
	Short: "Stop the daemon and every job it owns",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		runShutdown()
	},
}

var daemonUpgradeCmd = &cobra.Command{
	Use:   "upgrade",
	Short: "Stop the daemon (or --live: swap with zero downtime)",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		runUpgrade()
	},
}

var daemonRunCmd = &cobra.Command{
	Use:    "run",
	Short:  "Run the supervisor in the foreground (debug)",
	Hidden: true,
	Args:   cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		if err := runDaemonForeground(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	},
}

func init() {
	daemonCmdGroup.AddCommand(daemonStatusCmd, daemonShutdownCmd, daemonUpgradeCmd, daemonRunCmd)
	// The upgrade flags live on package vars shared with the deprecated
	// top-level alias (which registers the same flags for its own flag
	// set) — both spellings must accept them (#54 follow-up: the noun
	// command lost them in the refactor, making --yes/--force unknown).
	daemonUpgradeCmd.Flags().BoolVar(&upgradeYes, "yes", false, "skip the interactive confirmation")
	daemonUpgradeCmd.Flags().BoolVar(&upgradeForce, "force", false, "shut down even if CLI and daemon report the same build")
	daemonUpgradeCmd.Flags().BoolVar(&upgradeLive, "live", false, "zero-downtime handoff: keep jobs running across the swap (#67)")
}

func formatUptime(secs int64) string {
	d := secs / 86400
	h := (secs % 86400) / 3600
	m := (secs % 3600) / 60
	s := secs % 60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd%dh%dm", d, h, m)
	case h > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm%ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}
