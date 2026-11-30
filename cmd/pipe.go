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

// pipeCmd wires two live jobs: A's stdout flows into B's stdin (#65).
var pipeCmd = &cobra.Command{
	Use:   "pipe <from> <to>",
	Short: "Pipe a job's output into another job's input, live",
	Long: `pipe wires two RUNNING jobs: everything 'from' writes to stdout flows
into 'to's stdin, live — 'godo pipe A B' ≈ the shell's A | B, but both
halves are supervised jobs that keep running independently.

Backpressure is real: a slow reader slows the writer (no silent loss).
Either endpoint exiting tears the pipe down — the survivor sees a
natural EOF. Edges persist: restart a piped job and the pipe re-arms
once both halves are running again. Cycles are refused (A→B→A).`,
	Args: cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		pipeOp(args[0], args[1], true)
	},
}

var unpipeCmd = &cobra.Command{
	Use:   "unpipe <from> <to>",
	Short: "Remove a live pipe",
	Args:  cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		pipeOp(args[0], args[1], false)
	},
}

func pipeOp(from, to string, arm bool) {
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
		resp *proto.PipeResponse
		err  error
	)
	if arm {
		resp, err = c.Pipe(ctx, from, to)
	} else {
		resp, err = c.Unpipe(ctx, from, to)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
	if arm {
		fmt.Printf("piped %s -> %s\n", resp.From[:8], resp.To[:8])
	} else {
		fmt.Printf("unpiped %s -> %s\n", resp.From[:8], resp.To[:8])
	}
}

func init() {
	rootCmd.AddCommand(pipeCmd, unpipeCmd)
}
