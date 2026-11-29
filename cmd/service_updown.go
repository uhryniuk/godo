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

var serviceUpCmd = &cobra.Command{
	Use:   "up [name...]",
	Short: "Start services (plus their dependencies) — order handled by the daemon",
	Long: `Starts the named services (default: all installed). Services with
depends_on start only after their dependencies satisfy their conditions,
so a single 'service up' brings up the whole graph in the right order.`,
	Args: cobra.ArbitraryArgs,
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		sock := config.GetSocketPath()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
		names := args
		if len(names) == 0 {
			for _, s := range svcs.Services {
				names = append(names, s.Name)
			}
		}
		for _, name := range names {
			// Dependencies are handled daemon-side (blocked_on + reconciler),
			// so plain starts in any order converge to the right order.
			if _, err := client.StartService(ctx, name); err != nil {
				fmt.Fprintf(os.Stderr, "godo: up %s: %v\n", name, err)
			} else {
				fmt.Printf("up %s\n", name)
			}
		}
	},
}

var serviceDownCmd = &cobra.Command{
	Use:   "down [name...]",
	Short: "Stop services in reverse dependency order (dependents first)",
	Args:  cobra.ArbitraryArgs,
	Run: func(cmd *cobra.Command, args []string) {
		config.InitConfig()
		sock := config.GetSocketPath()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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

		// Resolve stop set: named services + their transitive dependents
		// (default: everything), then stop in reverse dependency order —
		// a server must stop before its database.
		stopOrder := reverseDepOrder(svcs.Services)
		if len(args) > 0 {
			selected := map[string]bool{}
			for _, a := range args {
				selected[a] = true
			}
			// Expand with dependents.
			changed := true
			for changed {
				changed = false
				for _, s := range svcs.Services {
					if selected[s.Name] {
						continue
					}
					for _, dep := range s.DependsOn {
						if selected[dep] {
							selected[s.Name] = true
							changed = true
							break
						}
					}
				}
			}
			filtered := stopOrder[:0]
			for _, s := range stopOrder {
				if selected[s.Name] {
					filtered = append(filtered, s)
				}
			}
			stopOrder = filtered
		}

		for _, s := range stopOrder {
			if _, err := client.Stop(ctx, s.Name); err != nil {
				// "not running" is fine for down.
				fmt.Printf("down %s (was not running)\n", s.Name)
				continue
			}
			fmt.Printf("down %s\n", s.Name)
		}
	},
}

// reverseDepOrder sorts services so dependents come before their
// dependencies (stop order), using depends_on edges.
func reverseDepOrder(svcs []proto.ServiceInfo) []proto.ServiceInfo {
	byName := map[string]proto.ServiceInfo{}
	var names []string
	for _, s := range svcs {
		byName[s.Name] = s
		names = append(names, s.Name)
	}
	// Kahn-style: emit names with no unemitted dependents first.
	var out []proto.ServiceInfo
	remaining := map[string]bool{}
	for _, n := range names {
		remaining[n] = true
	}
	hasDependentPending := func(n string) bool {
		for _, s := range svcs {
			if !remaining[s.Name] {
				continue
			}
			for _, dep := range s.DependsOn {
				if dep == n {
					return true
				}
			}
		}
		return false
	}
	for len(out) < len(names) {
		progressed := false
		for _, n := range names {
			if !remaining[n] || hasDependentPending(n) {
				continue
			}
			out = append(out, byName[n])
			delete(remaining, n)
			progressed = true
		}
		if !progressed {
			// cycle (should be impossible post-validation) — emit rest as-is
			for _, n := range names {
				if remaining[n] {
					out = append(out, byName[n])
				}
			}
			break
		}
	}
	return out
}

func init() {
	serviceCmd.AddCommand(serviceUpCmd, serviceDownCmd)
}
