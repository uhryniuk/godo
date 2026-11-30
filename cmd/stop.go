package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var stopCmd = &cobra.Command{
	Use:   "stop <id|name>",
	Short: "Stop a running job",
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
		resp, err := c.Stop(ctx, args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		fmt.Printf("%s  %s  %s\n", resp.Job.ShortID(), resp.Job.State, resp.Job.Name)
	},
}
