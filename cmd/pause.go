package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var pauseCmd = &cobra.Command{
	Use:   "pause <id|name>",
	Short: "Freeze a running job (SIGSTOP)",
	Long: `pause sends SIGSTOP to the job's process group. The process is frozen at
the kernel level — no CPU, no progress — but its memory, file descriptors,
and listening sockets remain held. Resume with 'godo resume'.`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		c, cerr := targetClient()
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "godo:", cerr)
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := c.Pause(ctx, args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		fmt.Printf("%s  %s  %s\n", resp.Job.ShortID(), resp.Job.State, resp.Job.Name)
	},
}

var resumeCmd = &cobra.Command{
	Use:   "resume <id|name>",
	Short: "Continue a paused job (SIGCONT)",
	Long:  `resume sends SIGCONT to a previously paused job's process group.`,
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
		resp, err := c.Resume(ctx, args[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		fmt.Printf("%s  %s  %s\n", resp.Job.ShortID(), resp.Job.State, resp.Job.Name)
	},
}
