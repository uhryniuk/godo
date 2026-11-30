package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/config"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var (
	sendNoNewline bool
	sendStdin     bool
)

const sendMaxBytes = 64 << 10 // 64 KiB per send; the wire frame cap is 4 MiB

var sendCmd = &cobra.Command{
	Use:   "send <id|name> [text...] | send <id|name> --stdin",
	Short: "Write to a running job's stdin (no TTY needed — for agents & scripts)",
	Long: `Injects keystrokes into a running job's PTY — the same path 'godo attach'
input takes, so agents can drive interactive jobs and a human can 'godo attach'
to take over whenever they like.

A trailing newline is appended unless --no-newline is set (send simulates
typing). Pipe via --stdin for larger payloads:

    echo y | godo confirm-job --stdin

Sent bytes land in output.log too (PTY echo), so the log records the whole
session. Works fine while a human is attached — input interleaves.`,
	Args: cobra.MinimumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		target := args[0]
		rest := args[1:]

		var data []byte
		switch {
		case sendStdin || (len(rest) == 1 && rest[0] == "-"):
			b, err := io.ReadAll(io.LimitReader(os.Stdin, sendMaxBytes+1))
			if err != nil {
				fmt.Fprintln(os.Stderr, "godo: read stdin:", err)
				os.Exit(1)
			}
			if len(b) > sendMaxBytes {
				fmt.Fprintf(os.Stderr, "godo: stdin exceeds %d bytes — split the send\n", sendMaxBytes)
				os.Exit(1)
			}
			data = b
		case len(rest) > 0:
			text := strings.Join(rest, " ")
			if !sendNoNewline {
				text += "\n"
			}
			data = []byte(text)
		default:
			fmt.Fprintln(os.Stderr, "godo: send needs text after the target, or --stdin")
			os.Exit(1)
		}
		if len(data) == 0 {
			fmt.Fprintln(os.Stderr, "godo: nothing to send")
			os.Exit(1)
		}

		config.InitConfig()
		c, cerr := targetClient()
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "godo:", cerr)
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		n, err := c.Send(ctx, target, data)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		fmt.Printf("sent %d bytes to %s\n", n, target)
	},
}

func init() {
	sendCmd.Flags().BoolVar(&sendNoNewline, "no-newline", false, "send the bytes raw (no trailing newline)")
	sendCmd.Flags().BoolVar(&sendStdin, "stdin", false, "read the payload from stdin (max 64KiB)")
}
