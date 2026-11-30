package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"
	"os"
	"time"
)

// runReload rescans the services dir and applies the diff (shared by
// `godo service reload` and the deprecated reload alias).
func runReload() {
	config.InitConfig()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c2, cerr := targetClient()
	if cerr != nil {
		fmt.Fprintln(os.Stderr, "godo:", cerr)
		os.Exit(1)
	}
	resp, err := c2.ReloadServices(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
	if len(resp.Added) == 0 && len(resp.Removed) == 0 && len(resp.Modified) == 0 {
		fmt.Println("(no changes)")
	}
	for _, s := range resp.Added {
		fmt.Printf("+ %s\n", s.Name)
	}
	for _, p := range resp.Removed {
		fmt.Printf("- %s\n", p)
	}
	for _, s := range resp.Modified {
		fmt.Printf("~ %s (run `godo restart %s` to apply)\n", s.Name, s.Name)
	}
	for _, e := range resp.Errors {
		fmt.Fprintln(os.Stderr, "godo:", e)
	}
	if len(resp.Errors) > 0 {
		os.Exit(1)
	}
}
