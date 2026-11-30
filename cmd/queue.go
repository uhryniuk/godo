package cmd

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/autospawn"
	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/proto"
)

// queueCmd is the noun group for queue semantics (#64): ls / pause /
// resume. Queue definitions live in config.toml [queues.NAME].
var queueCmd = &cobra.Command{
	Use:   "queue",
	Short: "Queue operations: ls, pause, resume",
	Long: `Queue operations (#64).

Queues are named concurrency domains defined in config.toml:

  [queues.builds]
  max_parallel = 2

Submit with 'godo --queue builds -- make all' (or --queue on 'godo run',
or queue = "builds" in a service spec). Jobs without a queue start
immediately as always. Within a queue, jobs drain FIFO; --priority N
(higher first) jumps the line. A paused (SIGSTOP) job keeps its slot.`,
}

var queueLsCmd = &cobra.Command{
	Use:     "ls",
	Aliases: []string{"list"},
	Short:   "Show per-queue state",
	Args:    cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		sock := config.GetSocketPath()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := autospawn.EnsureRunning(ctx, sock, autospawn.SpawnSupervisor); err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		c := proto.NewClient(sock)
		resp, err := c.QueueList(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		if len(resp.Queues) == 0 {
			fmt.Println("no queues defined — add [queues.NAME] to config.toml, then submit with --queue NAME")
			return
		}
		w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(w, "QUEUE\tRUNNING\tWAITING\tCAP\tSTATE")
		for _, q := range resp.Queues {
			state := "draining"
			if q.Paused {
				state = "PAUSED"
			}
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s\n", q.Name, q.Running, q.Waiting, q.MaxParallel, state)
		}
		_ = w.Flush()
	},
}

var queuePauseCmd = &cobra.Command{
	Use:   "pause <queue>",
	Short: "Stop draining a queue (waiting jobs stay parked)",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		queueOp(args[0], true)
	},
}

var queueResumeCmd = &cobra.Command{
	Use:     "resume",
	Aliases: []string{"start"},
	Short:   "Resume draining a queue (fills freed slots immediately)",
	Args:    cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		queueOp(args[0], false)
	},
}

func queueOp(name string, pause bool) {
	config.InitConfig()
	sock := config.GetSocketPath()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := autospawn.EnsureRunning(ctx, sock, autospawn.SpawnSupervisor); err != nil {
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
	c := proto.NewClient(sock)
	var (
		resp *proto.QueueOpResponse
		err  error
	)
	if pause {
		resp, err = c.QueuePause(ctx, name)
	} else {
		resp, err = c.QueueResume(ctx, name)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
	verb := "resumed"
	if resp.Paused {
		verb = "paused"
	}
	fmt.Printf("queue %s %s\n", resp.Name, verb)
}

func init() {
	queueCmd.AddCommand(queueLsCmd, queuePauseCmd, queueResumeCmd)
	rootCmd.AddCommand(queueCmd)
}
