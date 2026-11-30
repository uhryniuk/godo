package cmd

import (
	"context"
	"errors"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"
	"io"
	"net"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var shutdownCmd = &cobra.Command{
	Use:   "shutdown",
	Short: "Stop the supervisor daemon (and every job it owns)",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Fprintln(os.Stderr, "godo: 'shutdown' is deprecated — use 'godo daemon shutdown'")
		runShutdown()
	},
	Hidden: true,
}

// runShutdown stops the daemon (shared by `godo daemon shutdown` and the
// deprecated shutdown alias). No auto-spawn: nothing running = nothing
// to shut down.
func runShutdown() {
	config.InitConfig()
	c, cerr := targetClient()
	if cerr != nil {
		fmt.Fprintln(os.Stderr, "godo:", cerr)
		os.Exit(1)
	}

	client := c
	if !client.Reachable(time.Second) {
		fmt.Println("(daemon not running)")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Shutdown(ctx); err != nil {
		// EOF / connection close is expected because the daemon closes
		// the conn as part of shutting down. Anything else is real.
		if errors.Is(err, io.EOF) {
			return
		}
		var nerr *net.OpError
		if errors.As(err, &nerr) {
			return
		}
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
	fmt.Println("daemon shutting down")
}
