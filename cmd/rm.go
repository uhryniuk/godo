package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/config"
)

var (
	rmForce bool
	rmAll   bool
)

var rmCmd = &cobra.Command{
	Use:   "rm <id|name>... | --all",
	Short: "Remove jobs and their log directories (--all: every non-running job)",
	Long: `Remove jobs and their log directories.

  godo rm <id|name> [...]   remove specific jobs
  godo rm --all             remove every job that is NOT running
                            (terminal + queued + scheduled)

--force stops live jobs first (TERM, then KILL after a grace window):
with --all it means "remove absolutely everything".`,
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		c, cerr := targetClient()
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "godo:", cerr)
			os.Exit(1)
		}

		if rmAll {
			if len(args) > 0 {
				fmt.Fprintln(os.Stderr, "godo: --all takes no targets")
				os.Exit(1)
			}
			n, err := c.RemoveAll(ctx, rmForce)
			if err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			}
			fmt.Printf("removed %d job(s)\n", n)
			return
		}

		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "godo: rm needs a target (or --all)")
			os.Exit(1)
		}
		for _, target := range args {
			resp, err := c.Remove(ctx, target, rmForce)
			if err != nil {
				fmt.Fprintf(os.Stderr, "godo: rm %s: %v\n", target, err)
				os.Exit(1)
			}
			fmt.Println("removed", resp.ID[:8])
		}
	},
}

func init() {
	rmCmd.Flags().BoolVar(&rmForce, "force", false,
		"stop the job first if it is running or paused (TERM, then KILL after a grace window)")
	rmCmd.Flags().BoolVar(&rmAll, "all", false,
		"remove every non-running job (with --force: absolutely everything)")
}
