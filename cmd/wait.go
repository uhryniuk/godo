package cmd

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/autospawn"
	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

var (
	waitAny     bool
	waitQuiet   bool
	waitUntil   string
	waitTimeout string
)

const waitPollInterval = 250 * time.Millisecond
const untilBufCap = 8 << 10 // rolling scan window for --until

var waitCmd = &cobra.Command{
	Use:   "wait [id|name...] [--any] [--timeout D] [--until pattern]",
	Short: "Block until jobs finish — or until a log pattern appears (readiness)",
	Long: `Waits for one or more jobs to reach a terminal state, then exits.

Exit codes: 0 all succeeded; 1 any failed/cancelled (--any: the first
terminal state decides); 124 on timeout (matches timeout(1)).

--until scans the job's log (history + live) for a regex and returns as
soon as it appears — the readiness check for "start a server, wait for
it to listen":

    godo run --name srv ./server.sh
    godo wait srv --until "Listening on" --timeout 30 && curl ...`,
	Args: cobra.MinimumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		if waitUntil != "" && len(args) != 1 {
			fmt.Fprintln(os.Stderr, "godo: --until takes exactly one target")
			os.Exit(2)
		}
		if _, err := regexp.Compile(waitUntil); waitUntil != "" && err != nil {
			fmt.Fprintf(os.Stderr, "godo: --until: %v\n", err)
			os.Exit(2)
		}
		timeout, err := parseWaitTimeout(waitTimeout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "godo: --timeout: %v\n", err)
			os.Exit(2)
		}

		config.InitConfig()
		sock := config.GetSocketPath()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := autospawn.EnsureRunning(ctx, sock, autospawn.SpawnSupervisor); err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		client := proto.NewClient(sock)

		list, err := client.List(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		matches, err := resolveWaitTargets(list.Jobs, args)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(2)
		}

		var deadline <-chan time.Time
		if timeout > 0 {
			t := time.NewTimer(timeout)
			defer t.Stop()
			deadline = t.C
		}

		var code int
		if waitUntil != "" {
			code = waitUntilReady(ctx, client, matches[0], waitUntil, deadline)
		} else {
			code = waitTerminal(ctx, client, matches, waitAny, deadline)
		}
		if !waitQuiet && code == 124 {
			fmt.Fprintln(os.Stderr, "godo: wait timed out")
		}
		os.Exit(code)
	},
}

// resolveWaitTargets maps CLI targets to jobs: exact name first, then
// hash prefix — mirroring the daemon's resolver closely enough for
// scripting; unknown targets are an error.
func resolveWaitTargets(jobs []job.Job, args []string) ([]job.Job, error) {
	var out []job.Job
	for _, arg := range args {
		var match *job.Job
		for i := range jobs {
			if jobs[i].Name == arg {
				match = &jobs[i]
				break
			}
		}
		if match == nil {
			for i := range jobs {
				if strings.HasPrefix(jobs[i].Hash, arg) {
					if match != nil {
						return nil, fmt.Errorf("ambiguous target %q", arg)
					}
					match = &jobs[i]
				}
			}
		}
		if match == nil {
			return nil, fmt.Errorf("no such job: %s", arg)
		}
		out = append(out, *match)
	}
	return out, nil
}

func isTerminalState(s job.State) bool {
	return s == job.Completed || s == job.Failed || s == job.Cancelled
}

// waitTerminal polls until all targets are terminal (--any: the first).
func waitTerminal(ctx context.Context, client *proto.Client, targets []job.Job, any bool, deadline <-chan time.Time) int {
	hashes := map[string]string{} // hash -> display name
	for _, t := range targets {
		hashes[t.Hash] = t.Name
	}
	states := map[string]job.State{}

	sample := func() (int, bool) {
		list, err := client.List(ctx)
		if err != nil {
			return 1, true // daemon gone: treat as failure
		}
		terminal := 0
		failed := false
		for _, j := range list.Jobs {
			if _, watched := hashes[j.Hash]; !watched {
				continue
			}
			states[j.Hash] = j.State
			if isTerminalState(j.State) {
				terminal++
				if j.State != job.Completed {
					failed = true
				}
			}
		}
		if any && terminal > 0 {
			if failed {
				return 1, true
			}
			return 0, true
		}
		if terminal == len(hashes) {
			if failed {
				return 1, true
			}
			return 0, true
		}
		return -1, false
	}

	for {
		code, done := sample()
		if done {
			if !waitQuiet {
				for h, name := range hashes {
					fmt.Printf("%s: %s\n", name, states[h])
				}
			}
			return code
		}
		select {
		case <-deadline:
			return 124
		case <-time.After(waitPollInterval):
		case <-ctx.Done():
			return 1
		}
	}
}

// waitUntilReady streams the job's log (history + live, #33/#21 paths)
// scanning for pattern; returns 0 the moment it appears. If the job goes
// terminal without a match, exit 1.
func waitUntilReady(ctx context.Context, client *proto.Client, target job.Job, pattern string, deadline <-chan time.Time) int {
	re := regexp.MustCompile(pattern)
	found := make(chan struct{}, 1)
	followDone := make(chan struct{})
	var buf []byte

	followCtx, followCancel := context.WithCancel(ctx)
	defer followCancel()
	go func() {
		defer close(followDone)
		_, _ = client.LogsFollow(followCtx, target.Name, func(chunk []byte) error {
			buf = append(buf, chunk...)
			if len(buf) > untilBufCap {
				buf = buf[len(buf)-untilBufCap:]
			}
			if re.Match(buf) {
				select {
				case found <- struct{}{}:
				default:
				}
			}
			return nil
		})
	}()

	for {
		select {
		case <-found:
			return 0
		case <-followDone:
			// Stream ended: the job went terminal without a match
			// (or the log closed). One last look at everything we saw.
			if re.Match(buf) {
				return 0
			}
			return 1
		case <-deadline:
			return 124
		case <-ctx.Done():
			return 1
		}
	}
}

// parseWaitTimeout is lenient the way scripts expect: "10" means 10
// seconds, "500ms"/"1m" pass through to time.ParseDuration (#14 — agents
// type --timeout 10, not --timeout 10s).
func parseWaitTimeout(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	if secs, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(secs * float64(time.Second)), nil
	}
	return time.ParseDuration(s)
}

func init() {
	waitCmd.Flags().BoolVar(&waitAny, "any", false, "return as soon as the FIRST target reaches a terminal state")
	waitCmd.Flags().StringVar(&waitTimeout, "timeout", "", "give up after this duration (exit 124); bare numbers = seconds; 0/empty = wait forever")
	waitCmd.Flags().BoolVar(&waitQuiet, "quiet", false, "suppress the final per-target status lines")
	waitCmd.Flags().StringVar(&waitUntil, "until", "", "return as soon as the job's log matches this regex (readiness check)")
}
