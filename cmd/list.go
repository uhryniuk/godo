package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/autospawn"
	"github.com/uhryniuk/godo/internal/config"
	"github.com/uhryniuk/godo/internal/job"
	"github.com/uhryniuk/godo/internal/proto"
)

var (
	listOutput string
	listAll    bool
)

var listCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ps", "ls"},
	Short:   "List all jobs",
	Run: func(cmd *cobra.Command, args []string) {
		switch listOutput {
		case "table", "json":
		default:
			fmt.Fprintf(os.Stderr, "godo: --output: unknown format %q (want table|json)\n", listOutput)
			os.Exit(1)
		}

		config.InitConfig()
		sock := config.GetSocketPath()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := autospawn.EnsureRunning(ctx, sock, autospawn.SpawnSupervisor); err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}

		resp, err := proto.NewClient(sock).List(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}

		switch listOutput {
		case "json":
			renderListJSON(resp.Jobs, resp.Dropped)
		default:
			renderListTable(filterListTable(resp.Jobs, listAll))
		}
	},
}

func init() {
	listCmd.Flags().StringVarP(&listOutput, "output", "o", "table", "output format: table|json")
	listCmd.Flags().BoolVarP(&listAll, "all", "a", false, "show every job (default hides all but the 20 newest finished jobs)")
}

// filterListTable implements the table default: non-terminal jobs plus
// the 20 newest finished ones, so cron-fired history doesn't drown daily
// use (#7). -a disables it. JSON output stays complete for scripting.
func filterListTable(jobs []job.Job, all bool) []job.Job {
	if all {
		return jobs
	}
	const keepFinished = 20
	var kept []job.Job
	finished := 0
	for _, j := range jobs {
		switch j.State {
		case job.Completed, job.Failed, job.Cancelled:
			if finished >= keepFinished {
				continue
			}
			finished++
		}
		kept = append(kept, j)
	}
	return kept
}

// whenStr renders the scheduled-start column (#14): blank unless the
// job is waiting for its RunAfter time.
func whenStr(runAfter time.Time, state job.State, now time.Time) string {
	if runAfter.IsZero() || state != job.Pending {
		return ""
	}
	if d := runAfter.Sub(now); d > 0 && d < time.Hour {
		return fmt.Sprintf("in %s", d.Round(time.Second))
	}
	return runAfter.Local().Format("15:04")
}

func renderListTable(jobs []job.Job) {
	if len(jobs) == 0 {
		fmt.Println("(no jobs)")
		return
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATE\tPID\tUPTIME\tEXIT\tWHEN\tPIPES")
	now := time.Now()
	// Pipe edges (#65): render as name arrows, resolved within the list.
	nameByHash := map[string]string{}
	for _, j := range jobs {
		nameByHash[j.Hash] = j.Name
	}
	for _, j := range jobs {
		state := string(j.State)
		if j.BlockedOn != "" {
			state = fmt.Sprintf("blocked:%s", j.BlockedOn)
		}
		pipes := renderPipeCell(j, nameByHash)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
			j.ShortID(), j.Name, state, j.PID,
			uptime(j.StartedAt, j.ExitedAt, now),
			exitStr(j.State, j.ExitCode),
			whenStr(j.RunAfter, j.State, now),
			pipes,
		)
	}
	_ = tw.Flush()
}

// renderPipeCell shows persisted pipe edges (#65): "→to ←from", names
// when resolvable, hash prefixes otherwise.
func renderPipeCell(j job.Job, nameByHash map[string]string) string {
	var parts []string
	for _, to := range j.PipedTo {
		parts = append(parts, "→"+pipePeerName(to, nameByHash))
	}
	for _, from := range j.PipedFrom {
		parts = append(parts, "←"+pipePeerName(from, nameByHash))
	}
	return strings.Join(parts, " ")
}

func pipePeerName(hash string, nameByHash map[string]string) string {
	if n, ok := nameByHash[hash]; ok && n != "" {
		return n
	}
	if len(hash) > 8 {
		return hash[:8]
	}
	return hash
}

// renderListJSON emits the full job records as a JSON array. Empty
// becomes []. Always emits an array — scripts can `jq length` etc.
// without special-casing the no-jobs response.
func renderListJSON(jobs []job.Job, dropped map[string]uint64) {
	if jobs == nil {
		jobs = []job.Job{}
	}
	// Merge per-job viewer-drop counts (#2) as dropped_bytes on each job
	// object, preserving the documented array shape (`jq '.[] …'`).
	out := make([]json.RawMessage, 0, len(jobs))
	for i := range jobs {
		body, err := json.Marshal(jobs[i])
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		if d := dropped[jobs[i].Hash]; d > 0 {
			var m map[string]any
			if err := json.Unmarshal(body, &m); err == nil {
				m["dropped_bytes"] = d
				if body, err = json.Marshal(m); err == nil {
					out = append(out, body)
					continue
				}
			}
		}
		out = append(out, body)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, "godo:", err)
		os.Exit(1)
	}
}

func uptime(started, exited, now time.Time) string {
	if started.IsZero() {
		return "-"
	}
	end := now
	if !exited.IsZero() {
		end = exited
	}
	return end.Sub(started).Round(time.Second).String()
}

func exitStr(state any, code int) string {
	s := fmt.Sprint(state)
	if s == "running" || s == "pending" {
		return "-"
	}
	return fmt.Sprintf("%d", code)
}
