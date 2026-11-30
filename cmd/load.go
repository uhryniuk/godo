package cmd

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
)

var loadCmd = &cobra.Command{
	Use:   "load <file.toml>",
	Short: "Import a TOML service file into ~/.godo/services and register it",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Fprintln(os.Stderr, "godo: 'load' is deprecated — use 'godo service add'")
		runLoad(args[0])
	},
	Hidden: true,
}

// runLoad installs a service file (shared by `godo service add` and the
// deprecated load alias).
func runLoad(file string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, cerr := targetClient()
	if cerr != nil {
		fmt.Fprintln(os.Stderr, "godo:", cerr)
		os.Exit(1)
	}
	resp, err := c.LoadService(ctx, file)
	if err != nil {
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
	fmt.Printf("loaded %s  command=%s  autostart=%v\n",
		resp.Service.Name, resp.Service.Command, resp.Service.Autostart)
}
