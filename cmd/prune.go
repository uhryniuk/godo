package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/autospawn"
	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/proto"
)

var pruneApply bool

var pruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Report (default) or apply registry + log-dir housekeeping",
	Long: `Retention sweep: terminal-state jobs beyond [retention] limits in
config.toml, plus orphaned log dirs in the state dir (dirs with no
registry entry). Running, paused, and pending jobs are never touched.

Default is a DRY RUN — it shows what would go and deletes nothing.
Pass --apply to execute.`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		sock := config.GetSocketPath()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := autospawn.EnsureRunning(ctx, sock, autospawn.SpawnSupervisor); err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		resp, err := proto.NewClient(sock).Prune(ctx, pruneApply)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}

		label := "would remove"
		if resp.DryRun {
			fmt.Println("dry run — nothing was deleted (pass --apply to execute)")
		} else {
			label = "removed"
			fmt.Println("pruned:")
		}
		fmt.Printf("  orphaned log dirs: %d\n", resp.OrphanDirs)
		fmt.Printf("  jobs beyond retention: %d (%d cron-fired)\n", resp.Jobs, resp.CronJobs)
		if len(resp.Samples) > 0 {
			fmt.Printf("  %s:\n", label)
			for _, s := range resp.Samples {
				fmt.Printf("    - %s\n", s)
			}
		}
		if resp.Jobs == 0 && resp.OrphanDirs == 0 {
			fmt.Println("nothing to prune — registry and state dir are clean")
		}
	},
}

func init() {
	pruneCmd.Flags().BoolVar(&pruneApply, "apply", false, "execute the sweep (default is a dry run)")
}
