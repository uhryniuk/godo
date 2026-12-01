package cmd

import (
	"context"
	"fmt"
	"github.com/uhryniuk/godo/internal/autospawn"
	"github.com/uhryniuk/godo/internal/config"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/buildinfo"
	"github.com/uhryniuk/godo/internal/proto"
)

// versionNoticeSkip lists commands whose PreRun should not print the
// supervisor build-mismatch notice. Daemon-management commands all skip
// (the notice would be noise: shutdown is going to bring it down anyway,
// version/upgrade explicitly surface build info, supervisor IS the daemon).
var versionNoticeSkip = map[string]bool{
	"supervisor": true,
	"daemon":     true,
	"version":    true,
	"upgrade":    true,
	"shutdown":   true,
}

// warnIfBuildMismatch pings the daemon (without auto-spawning) and prints
// a one-line dim notice on stderr if its build differs from the CLI's.
// Silent on every other condition: daemon unreachable, either side
// reporting "unknown", or matching builds. Always best-effort — never
// blocks or fails the surrounding command.
func warnIfBuildMismatch(cmdName string) {
	if versionNoticeSkip[cmdName] {
		return
	}
	cliBuild := buildinfo.Short()
	if cliBuild == buildinfo.Unknown {
		return
	}
	sock := config.GetSocketPath()
	client := proto.NewClient(sock)
	if !client.Reachable(200 * time.Millisecond) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	ping, err := client.Ping(ctx)
	if err != nil || ping.BuildVersion == "" || ping.BuildVersion == buildinfo.Unknown {
		return
	}
	if ping.BuildVersion == cliBuild {
		return
	}
	const dim, reset = "\x1b[2m", "\x1b[0m"
	fmt.Fprintf(os.Stderr,
		"%sgodo: supervisor running build %s, CLI is %s — run 'godo upgrade' to refresh%s\n",
		dim, ping.BuildVersion, cliBuild, reset)
}

var rootCmd = &cobra.Command{
	Use:   "godo [--name <label>] <command> [args...]",
	Short: "Run and manage long-lived background processes",
	Long: `godo runs commands as supervised background processes that survive shell
logout. Equivalent to 'godo run' — passes its positional args to the daemon
which spawns and tracks the process.

Pass --name (or -n) before the command to label the job; afterwards
'godo stop|restart|rm <label>' resolves to it instead of the hash:

    godo --name web sh -c "python3 -m http.server 8888"
    godo rm web`,
	DisableFlagParsing: true, // pass everything after 'godo' through to the child
	Args:               cobra.MinimumNArgs(0),
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		warnIfBuildMismatch(cmd.Name())
	},
	Run: func(cmd *cobra.Command, args []string) {
		// DisableFlagParsing means the leading --help / -h doesn't get
		// special-cased by cobra. Catch it here so `godo --help` shows
		// help instead of being treated as a child command name.
		if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
			_ = cmd.Help()
			return
		}
		// `godo -i` is the shortcut to launch the TUI dashboard.
		if args[0] == "-i" || args[0] == "--interactive" {
			runMonit()
			return
		}

		// Leading flags may interleave (--queue x --name y -- cmd):
		// keep consuming until neither parser bites, then the first
		// remaining token is the command.
		name := ""
		queue := ""
		priority := 0
		for {
			before := len(args)
			if n, rest, err := consumeLeadingName(args); err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			} else if n != "" {
				name = n
				args = rest
			}
			if q, p, rest, err := consumeLeadingQueue(args); err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			} else {
				if q != "" {
					queue = q
				}
				priority = p
				args = rest
			}
			if r, rest, err := consumeLeadingRemote(args); err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			} else if r != "" {
				flagRemote = r
				args = rest
			}
			if len(args) == before {
				break
			}
		}
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "godo: --name requires a command after it")
			os.Exit(1)
		}

		// Catch the "godo 'python3 -m http.server'" mistake before we
		// spin up the daemon and chase a doomed exec.
		if hint := quotedCommandHint(args[0]); hint != "" {
			fmt.Fprintln(os.Stderr, hint)
			os.Exit(1)
		}

		config.InitConfig()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		// Local only: pre-flight the binary exists HERE before spinning
		// the daemon (#fast-fail). Remote (-R): skip — the binary must
		// exist on the DAEMON, not on this client.
		absCmd := args[0]
		if flagRemote == "" {
			if err := autospawn.EnsureRunning(ctx, config.GetSocketPath(), autospawn.SpawnSupervisor); err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			}
			resolved, err := exec.LookPath(args[0])
			if err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			}
			absCmd = resolved
		}

		client, cerr := targetClient()
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "godo:", cerr)
			os.Exit(1)
		}

		req := proto.RunRequest{
			Command:     absCmd,
			Args:        args[1:],
			Name:        name,
			EnvSnapshot: buildEnvSnapshot(),
			Queue:       queue,
			Priority:    priority,
		}
		resp, err := client.Run(ctx, req)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			os.Exit(1)
		}
		fmt.Printf("%s  pid=%d  %s\n", resp.Job.ShortID(), resp.Job.PID, resp.Job.Name)
		if code := reportIfFastFail(ctx, client, resp.Job.Hash, os.Stderr); code != 0 {
			os.Exit(code)
		}
	},
}

// pingDaemonOrExit pings the daemon (no auto-spawn) and prints a hint +
// exits if unreachable.
func pingDaemonOrExit() *proto.PingResponse {
	sock := config.GetSocketPath()
	client := proto.NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ping, err := client.Ping(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "godo: daemon not running — start any godo command to spawn it")
		os.Exit(1)
	}
	return ping
}

// cliBuildShort is this CLI binary's build identifier.
func cliBuildShort() string { return buildinfo.Short() }

// consumeLeadingName strips an optional --name/-n flag (with either a
// space-separated or =-joined value) from the head of args. Only the
// FIRST token is considered, so 'godo sh -c "echo --name x"' still
// passes --name through to the child untouched. Returns the parsed
// name (or "") and the remaining args.
// buildEnvSnapshot copies the current shell environment for the child
// (#8): scrubbed of shell function exports and oversized entries, capped
// in total size. A nil return means "use the daemon env" (opt-outs).
func buildEnvSnapshot() map[string]string {
	cfg := config.InitConfig()
	if cfg.CopyEnv != nil && !*cfg.CopyEnv {
		return nil
	}
	const (
		maxVar  = 64 << 10  // per-variable cap
		maxVars = 256 << 10 // total cap
	)
	out := make(map[string]string)
	total := 0
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || strings.HasPrefix(k, "BASH_FUNC_") {
			continue
		}
		if len(v) > maxVar {
			fmt.Fprintf(os.Stderr, "godo: dropping oversized env var %s (%d bytes) from job snapshot\n", k, len(v))
			continue
		}
		if total+len(k)+len(v) > maxVars {
			fmt.Fprintln(os.Stderr, "godo: environment snapshot truncated at 256KiB")
			break
		}
		out[k] = v
		total += len(k) + len(v)
	}
	return out
}

func consumeLeadingName(args []string) (string, []string, error) {
	if len(args) == 0 {
		return "", args, nil
	}
	head := args[0]
	switch {
	case head == "--name" || head == "-n":
		if len(args) < 2 {
			return "", nil, fmt.Errorf("%s requires a value", head)
		}
		return args[1], args[2:], nil
	case strings.HasPrefix(head, "--name="):
		v := strings.TrimPrefix(head, "--name=")
		if v == "" {
			return "", nil, fmt.Errorf("--name= requires a value")
		}
		return v, args[1:], nil
	case strings.HasPrefix(head, "-n="):
		v := strings.TrimPrefix(head, "-n=")
		if v == "" {
			return "", nil, fmt.Errorf("-n= requires a value")
		}
		return v, args[1:], nil
	}
	return "", args, nil
}

// registerCommands attaches every command to rootCmd. Split from
// Execute so tests can build the same command tree without running.
func registerCommands() {
	rootCmd.AddCommand(
		supervisorCmd,
		listCmd,
		stopCmd,
		restartCmd,
		pauseCmd,
		resumeCmd,
		rmCmd,
		sendCmd,
		logsCmd,
		waitCmd,
		attachCmd,
		daemonCmdGroup,
		serviceCmd,
		startCmd,
		manCmd,
		monitCmd,
		pruneCmd,
		runCmd,
		versionCmd,
	)
}

func Execute() {
	registerCommands()
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// consumeLeadingQueue strips optional --queue/-q and --priority flags
// (space-separated or =-joined values) from the head of args, mirroring
// consumeLeadingName: only leading tokens are consumed, so the child
// command still receives its own --queue verbatim.
func consumeLeadingQueue(args []string) (string, int, []string, error) {
	var (
		queue    string
		priority int
	)
	for len(args) > 0 {
		tok := args[0]
		switch {
		case tok == "--queue" || tok == "-q":
			if len(args) < 2 {
				return "", 0, nil, fmt.Errorf("--queue requires a value")
			}
			queue = args[1]
			args = args[2:]
		case strings.HasPrefix(tok, "--queue="):
			queue = strings.TrimPrefix(tok, "--queue=")
			args = args[1:]
		case tok == "--priority":
			if len(args) < 2 {
				return "", 0, nil, fmt.Errorf("--priority requires a number")
			}
			n, err := strconv.Atoi(args[1])
			if err != nil {
				return "", 0, nil, fmt.Errorf("--priority: %v", err)
			}
			priority = n
			args = args[2:]
		case strings.HasPrefix(tok, "--priority="):
			n, err := strconv.Atoi(strings.TrimPrefix(tok, "--priority="))
			if err != nil {
				return "", 0, nil, fmt.Errorf("--priority: %v", err)
			}
			priority = n
			args = args[1:]
		default:
			return queue, priority, args, nil
		}
	}
	return queue, priority, args, nil
}

// consumeLeadingRemote strips an optional --remote/-R selector for the
// bare job-spec form (noun commands inherit the root persistent flag).
func consumeLeadingRemote(args []string) (string, []string, error) {
	if len(args) == 0 {
		return "", args, nil
	}
	head := args[0]
	switch {
	case head == "--remote" || head == "-R":
		if len(args) < 2 {
			return "", nil, fmt.Errorf("%s requires a value", head)
		}
		return args[1], args[2:], nil
	case strings.HasPrefix(head, "--remote="):
		v := strings.TrimPrefix(head, "--remote=")
		if v == "" {
			return "", nil, fmt.Errorf("--remote= requires a value")
		}
		return v, args[1:], nil
	}
	return "", args, nil
}

func init() {
	rootCmd.PersistentFlags().StringVarP(&flagRemote, "remote", "R", "",
		"operate on a named remote daemon ([remotes.NAME] in config.toml)")
}
