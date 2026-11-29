package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/uhryniuk/godo/internal/autospawn"
	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/proto"
)

// The `service` noun group (#13 PR B): one family for declarative
// service files. The old top-level commands (services/load/template/
// reload) remain as hidden deprecated aliases printing a one-line
// notice — removal is scheduled for v2.0.

var serviceCmd = &cobra.Command{
	Use:   "service",
	Short: "Manage declarative service files (ls/add/new/rm/reload)",
	Long: `Everything about service files in one family:

  godo service            list installed services (alias: service ls)
  godo service add FILE   install a service file from anywhere
  godo service new NAME   scaffold ~/.godo/services/NAME.toml and edit it
  godo service rm NAME    remove the file and stop its job
  godo service reload     rescan the services dir (added start, removed stop)`,
}

var serviceRmYes bool

var serviceLsCmd = &cobra.Command{
	Use:   "ls",
	Short: "List installed services",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		runServicesList()
	},
}

var serviceAddCmd = &cobra.Command{
	Use:   "add <file.toml>",
	Short: "Install a service file into ~/.godo/services/",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		runLoad(args[0])
	},
}

var serviceNewCmd = &cobra.Command{
	Use:   "new <name>",
	Short: "Scaffold a new service file and open it in $EDITOR",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		runTemplate(args[0])
	},
}

var serviceRmCmd = &cobra.Command{
	Use:   "rm <name>",
	Short: "Remove a service file and stop its job",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		name := args[0]

		if !serviceRmYes {
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				fmt.Fprintln(os.Stderr, "godo: refusing to remove interactively without a TTY — pass --yes")
				os.Exit(1)
			}
			fmt.Printf("remove service %q (stops its job and deletes the file)? [y/N] ", name)
			var answer string
			_, _ = fmt.Scanln(&answer) // empty input = No
			answer = strings.ToLower(strings.TrimSpace(answer))
			if answer != "y" && answer != "yes" {
				fmt.Println("aborted")
				return
			}
		}

		config.InitConfig()
		sock := config.GetSocketPath()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := autospawn.EnsureRunning(ctx, sock, autospawn.SpawnSupervisor); err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		client := proto.NewClient(sock)

		svcs, err := client.ListServices(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		var path string
		for _, s := range svcs.Services {
			if s.Name == name {
				path = s.Path
				break
			}
		}
		if path == "" {
			fmt.Fprintf(os.Stderr, "godo: no service named %q; see 'godo service ls'\n", name)
			os.Exit(1)
		}

		// Removing the file is the whole operation: the next reload diffs
		// the dir, stops the job (kept in the registry as cancelled so
		// logs stay readable), and drops the spec.
		if err := os.Remove(path); err != nil {
			fmt.Fprintln(os.Stderr, "godo: remove", path+":", err)
			os.Exit(1)
		}
		if _, err := client.ReloadServices(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "godo: reload:", err)
			os.Exit(1)
		}
		fmt.Printf("removed service %s (%s)\n", name, filepath.Base(path))
	},
}

var serviceReloadCmd = &cobra.Command{
	Use:   "reload",
	Short: "Rescan the services dir: added autostart, removed stop",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		runReload()
	},
}

func init() {
	serviceCmd.AddCommand(serviceLsCmd, serviceAddCmd, serviceNewCmd, serviceRmCmd, serviceReloadCmd)
	serviceRmCmd.Flags().BoolVar(&serviceRmYes, "yes", false, "skip the confirmation prompt")
	serviceNewCmd.Flags().BoolVarP(&forceTemplate, "force", "f", false, "overwrite an existing service file")
	serviceNewCmd.Flags().BoolVar(&noEditTemplate, "no-edit", false, "skip launching the editor after writing the file")
}
