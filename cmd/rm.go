package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var (
	rmForce bool
)

var rmCmd = &cobra.Command{
	Use:   "rm <id|name>",
	Short: "Remove a stopped job and its log directory (--force stops a live one)",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		c, cerr := targetClient()
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "godo:", cerr)
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := c.Remove(ctx, args[0], rmForce)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		fmt.Println("removed", resp.ID[:8])
	},
}

func init() {
	rmCmd.Flags().BoolVar(&rmForce, "force", false,
		"stop the job first if it is running or paused (TERM, then KILL after a grace window)")
}
