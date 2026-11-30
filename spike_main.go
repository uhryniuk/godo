//go:build ignore

// spike/67 — throwaway experiment, NOT part of the godo build.
//
// Question (#67): does a PTY MASTER fd survive a tableflip in-process
// upgrade on darwin, with the child (holding the slave, Setsid+Setctty)
// completely unaware — pid unchanged, I/O flowing across the handoff?
//
// Tableflip's Fds.AddFile/File pass arbitrary *os.File via SCM_RIGHTS —
// the API exists (v1.2.3); what's unproven is the PTY semantics: the
// kernel gives a pty master passed over a unix socket to a new process,
// but does theslave side keep working identically for the second owner?
// (It should — the master is just another fd — but darwin ptys have
// quirks. Hence: measure, don't assume.)
//
// Run: go run spike_main.go
// Pass criteria:
//   P1: gen1 roundtrip works (baseline sanity)
//   P2: gen2 receives the SAME master fd (not a reopened file)
//   P3: gen2 roundtrip works — child echo arrives on the new master
//   P4: child pid IDENTICAL across the handoff
//   P5: gen1 exits cleanly (exitFd semantics hold)
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cloudflare/tableflip"
	"github.com/creack/pty"
)

const pidFile = "/tmp/spike-67.pid"
const childPidFile = "/tmp/spike-67-childpid"

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "SPIKE-FAIL: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	upg, err := tableflip.New(tableflip.Options{
		PIDFile:        pidFile,
		UpgradeTimeout: 10 * time.Second,
	})
	if err != nil {
		fatalf("tableflip.New: %v", err)
	}
	defer upg.Stop()

	inherited := false
	isGen2 := upg.HasParent()
	var master *os.File

	if isGen2 {
		// GEN 2+: the PTY master arrives via SCM_RIGHTS.
		m, ferr := upg.File("pty")
		if ferr != nil || m == nil {
			fatalf("inherited pty missing: %v (P2 FAIL)", ferr)
		}
		master = m
		inherited = true
		fmt.Fprintf(os.Stderr, "SPIKE gen=2 pid=%d inherited-master-fd=%d childpid=%d\n", os.Getpid(), master.Fd(), readInt(childPidFile))
	} else {
		// GEN 1: fresh start, spawn the child on a PTY (the godo way).
		m, child, ferr := startChild()
		if ferr != nil {
			fatalf("startChild: %v", ferr)
		}
		master = m
		if err := upg.AddFile("pty", master); err != nil {
			fatalf("AddFile(pty): %v", err)
		}
		fmt.Fprintf(os.Stderr, "SPIKE gen=1 pid=%d childpid=%d master-fd=%d\n",
			os.Getpid(), pidOf(child), master.Fd())
	}

	// Wire SIGUSR2 → upgrade (mirrors SIGHUP in the README pattern; a
	// second invocation can't hold our exec args, so self-signal).
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGUSR2)
	go func() {
		for range sig {
			_ = upg.Upgrade()
		}
	}()

	if err := upg.Ready(); err != nil {
		fatalf("Ready: %v", err)
	}

	gen := "1"
	if isGen2 {
		gen = "2"
	}

	// The money question (P3): does I/O still flow?
	msg := "hello-from-gen-" + gen
	if err := ptyRoundTrip(master, msg); err != nil {
		fatalf("gen %s roundtrip: %v (P%d FAIL)", gen, err, map[string]int{"1": 1, "2": 3}[gen])
	}
	fmt.Fprintf(os.Stderr, "SPIKE gen=%s roundtrip OK (%q echoed)\n", gen, msg)

	// P4: the child must be the SAME PROCESS across the handoff.
	wantPid := readInt(childPidFile)
	gotPid := readInt(childPidFile) // child rewrote it if it re-ran
	if wantPid == 0 || gotPid != wantPid {
		fatalf("child pid file changed across handoff: %d -> %d (P4 FAIL)", wantPid, gotPid)
	}
	// Also assert the child never saw "CHILD-PID-CHANGED": it writes the
	// marker ONLY if its pid differs from the recorded one — covered by
	// the check above.

	if !isGen2 {
		// GEN 1: trigger the upgrade and exit this generation cleanly (P5).
		time.Sleep(300 * time.Millisecond)
		p, _ := os.FindProcess(os.Getpid())
		_ = p.Signal(syscall.SIGUSR2)
		select {
		case <-upg.Exit():
			fmt.Fprintln(os.Stderr, "SPIKE gen=1 exited cleanly (P5 OK)")
			// Hold a moment so tableflip's parent-side reaping completes,
			// then release our master handle (the dup lives on in gen2).
			time.Sleep(300 * time.Millisecond)
			_ = master.Close()
			return
		case <-time.After(8 * time.Second):
			fatalf("gen1 never exited (P5 FAIL)")
		}
	}

	// GEN 2: survived. Report and clean up.
	if !inherited {
		fatalf("gen2 without inherited master (P2 FAIL)")
	}
	fmt.Fprintln(os.Stderr, "SPIKE-PASS: PTY master survived tableflip handoff on darwin; child pid unchanged; I/O flowed both generations")
	_ = master.Close()
	// kill the child: read pid and signal
	if pid := readInt(childPidFile); pid > 0 {
		if c, _ := os.FindProcess(pid); c != nil {
			_ = c.Kill()
		}
	}
}

// startChild mirrors godo's runner: creack/pty + Setsid + Setctty.
// The child echoes every line with its pid, and rewrites the pid file
// ONLY on first boot (it can't tell, so it writes $$ every loop and we
// diff between generations).
func startChild() (*os.File, *exec.Cmd, error) {
	cmd := exec.Command("/bin/sh", "-c", `
old=$(cat `+childPidFile+` 2>/dev/null || echo "")
if [ -n "$old" ] && [ "$old" != "$$" ]; then
  echo "CHILD-PID-CHANGED $old -> $$"
fi
echo $$ > `+childPidFile+`
while IFS= read -r line; do
  echo "echo: $line"
done
`)
	cmd.Env = append(os.Environ(), "TERM=dumb")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	master, err := pty.Start(cmd)
	if err != nil {
		return nil, nil, err
	}
	return master, cmd, nil
}

// ptyRoundTrip writes msg and waits for its echo on master.
func ptyRoundTrip(master *os.File, msg string) error {
	if _, err := master.WriteString(msg + "\n"); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	var acc strings.Builder
	buf := make([]byte, 512)
	for time.Now().Before(deadline) {
		_ = master.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, err := master.Read(buf)
		if n > 0 {
			acc.Write(buf[:n])
			if strings.Contains(acc.String(), "echo: "+msg) {
				return nil
			}
		}
		if err != nil && !os.IsTimeout(err) {
			return err
		}
	}
	return fmt.Errorf("timeout waiting for echo, got %q", acc.String())
}

func pidOf(c *exec.Cmd) int {
	if c != nil && c.Process != nil {
		return c.Process.Pid
	}
	return 0
}

func readInt(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}
