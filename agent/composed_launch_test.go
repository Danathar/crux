package agent_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/crux/agent"
	"github.com/hivecommons/crux/api"
	"github.com/hivecommons/crux/api/callback"
	"github.com/hivecommons/crux/cli"
	"github.com/hivecommons/crux/config"
	"github.com/hivecommons/crux/defs"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestComposedLaunchFromDefinitionFile runs `crux serve` as cmd/crux composes
// it: a definition file on disk, the real defs.Loader, cli's runtime wiring
// and a tmux-backed Manager, with only the backend CLI stubbed (#433).
func TestComposedLaunchFromDefinitionFile(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	const (
		name = "e2e433"
		// Neither value is a default, so both can only come from the file.
		backend = "gemini"
		model   = "e2e-stub-model"
		session = "=hive-" + name
	)

	// Not t.TempDir: a unix socket path is capped near 100 bytes.
	root, err := os.MkdirTemp("", "e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	defsDir := filepath.Join(root, "defs")
	if err := os.Mkdir(defsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	definition := fmt.Sprintf("apiVersion: hive.kubestellar.io/v1\nkind: %s\nmetadata:\n  name: %s\nspec:\n  backend: %s\n  model: %s\n",
		defs.DefinitionKind, name, backend, model)
	if err := os.WriteFile(filepath.Join(defsDir, name+defs.Ext), []byte(definition), 0o644); err != nil {
		t.Fatal(err)
	}

	pidFile := filepath.Join(root, "cli.pid")
	stub := filepath.Join(agent.StubBinDirForTest(), backend)
	original, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(stub, original, 0o755) })
	script := `#!/bin/sh
prev=
for arg in "$@"; do
	if [ "$prev" = --model ]; then echo "stub-cli model=$arg"; fi
	prev=$arg
done
echo $$ > '` + pidFile + `'
exec cat
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Ambient settings would change what serve composes. HIVE_WORK_DIR is
	// set so the value --workdir exports is undone after the test.
	for _, env := range []string{
		config.ServeTokenEnvVar, config.CheckoutAllowlistEnvVar,
		callback.SocketEnvVar, "CRUX_LANES_CONFIG", "CRUX_RUNS_CONFIG",
	} {
		t.Setenv(env, "")
	}
	workDir := filepath.Join(root, "work")
	t.Setenv("HIVE_WORK_DIR", workDir)

	t.Cleanup(func() { _ = agent.TmuxCommandForTest("kill-session", "-t", session).Run() })

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel) // not defer: ctx must outlive the cleanups below

	socket := filepath.Join(root, "s.sock")
	stdout, stderr := &syncBuffer{}, &syncBuffer{}
	env := &cli.Env{Loader: defs.Loader{}, Stdout: stdout, Stderr: stderr}
	serveCtx, stopServe := context.WithCancel(ctx)
	served := make(chan struct{})
	exit := 0
	go func() {
		defer close(served)
		exit = env.Run(serveCtx, []string{"--workdir", workDir, "--defs", defsDir, "serve", "--socket", socket})
	}()
	t.Cleanup(func() {
		stopServe()
		select {
		case <-served:
			if exit != cli.ExitOK {
				t.Errorf("serve exit = %d, want %d", exit, cli.ExitOK)
			}
		case <-time.After(30 * time.Second):
			t.Error("serve did not return after its context was cancelled")
		}
		if t.Failed() {
			t.Logf("serve stdout:\n%s\nserve stderr:\n%s", stdout.String(), stderr.String())
		}
	})

	client, err := api.NewClient(socket, "")
	if err != nil {
		t.Fatal(err)
	}
	// Stopping cancels the launch goroutines if an assertion below fails.
	t.Cleanup(func() {
		stopCtx, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_, _ = client.Stop(stopCtx, name)
	})
	readyCtx, readyDone := context.WithTimeout(ctx, 20*time.Second)
	defer readyDone()
	if err := client.WaitReady(readyCtx, 0); err != nil {
		t.Fatalf("serve never became ready: %v", err)
	}

	checkProcess := func(stage, state string, p api.Process) {
		t.Helper()
		if p.ID != name || p.State != state || p.Backend != backend || p.Model != model {
			t.Fatalf("%s: id=%q state=%q backend=%q model=%q, want id=%q state=%q backend=%q model=%q",
				stage, p.ID, p.State, p.Backend, p.Model, name, state, backend, model)
		}
	}
	status := func(stage, state string) {
		t.Helper()
		p, err := client.Get(ctx, name)
		if err != nil {
			t.Fatalf("%s: get: %v", stage, err)
		}
		checkProcess(stage, state, p)
	}

	status("loaded", string(agent.StateStopped))
	started, err := client.Run(ctx, api.RunRequest{Name: name})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if started.Process == nil {
		t.Fatal("run: response carries no process")
	}
	checkProcess("run", string(agent.StateRunning), *started.Process)
	status("running", string(agent.StateRunning))
	if out, err := agent.TmuxCommandForTest("has-session", "-t", session).CombinedOutput(); err != nil {
		t.Fatalf("no tmux session %s after start: %v: %s", session, err, out)
	}

	// The stub prints this from the argv it was launched with; the command
	// line typed into the pane does not contain it.
	want := "stub-cli model=" + model
	for _, source := range []string{api.LogSourcePane, api.LogSourceBuffer} {
		var lines []string
		eventually(t, ctx, func() bool {
			logs, err := client.Logs(ctx, name, source, 100)
			if err != nil {
				t.Fatalf("logs %s: %v", source, err)
			}
			lines = logs.Lines
			return slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, want) })
		}, func() string {
			return fmt.Sprintf("%s output never contained %q:\n%s", source, want, strings.Join(lines, "\n"))
		})
	}

	var pid int
	eventually(t, ctx, func() bool {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	}, func() string { return "stub CLI never recorded its pid" })

	stopped, err := client.Stop(ctx, name)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if stopped.Process == nil {
		t.Fatal("stop: response carries no process")
	}
	checkProcess("stop", string(agent.StateStopped), *stopped.Process)
	// Stop interrupts the CLI and leaves the pane's shell for an operator to
	// attach to, so the process is what must be gone, not the session.
	eventually(t, ctx, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) },
		func() string { return fmt.Sprintf("stub CLI (pid %d) still running after stop", pid) })
}

func eventually(t *testing.T, ctx context.Context, ok func() bool, failure func() string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Fatal(failure())
		}
		time.Sleep(100 * time.Millisecond)
	}
}
