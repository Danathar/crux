package crux

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/hivecommons/crux/config"
)

// The tests in this file close the per-function coverage residue the gate
// recorded for the module root (crux#587, crux#595): exported helpers that
// only other packages' suites called, and the branches the root suite's
// existing tests did not reach.

func TestAgentNotFoundErrorMatchesTheSentinel(t *testing.T) {
	err := fmt.Errorf("lookup: %w", AgentNotFoundError{Name: "scanner"})
	if !errors.Is(err, ErrAgentNotFound) {
		t.Fatalf("errors.Is(%v, ErrAgentNotFound) = false", err)
	}
	if errors.Is(err, errors.New("agent not found")) {
		t.Fatal("Is must match the sentinel's identity, not its text")
	}
	if got := (AgentNotFoundError{Name: "scanner"}).Error(); got != "agent scanner not found" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestBackendRequiresInteractiveAuth(t *testing.T) {
	decisions := map[string]bool{
		"claude": true, "copilot": true, "codex": true, "gemini": true, "omp": true,
		// Every other CLI backend is intentionally classified as
		// non-interactive or configured through credentials outside a login
		// flow.
		"goose": false, "pi": false, "bob": false, "aider": false,
		"agy": false, "opencode": false, "kilo": false, "muse": false,
		"openhands": false, "omnigent": false, "cline": false, "qwen": false,
		"crush": false, "droid": false, "codewhale": false, "kiro": false,
		"grok": false, "hermes": false, "openclaw": false,
	}

	if len(config.CLIBackends) == 0 {
		t.Fatal("config.CLIBackends is empty — this test would vacuously pass")
	}
	for _, backend := range config.CLIBackends {
		want, ok := decisions[backend]
		if !ok {
			t.Errorf("BackendRequiresInteractiveAuth lacks a documented decision for config.CLIBackends member %q", backend)
			continue
		}
		if got := BackendRequiresInteractiveAuth(backend); got != want {
			t.Errorf("BackendRequiresInteractiveAuth(%q) = %v, want %v", backend, got, want)
		}
	}
	for backend := range decisions {
		if !config.IsCLIBackend(backend) {
			t.Errorf("interactive-auth decision for %q is stale: it is no longer in config.CLIBackends", backend)
		}
	}
	for _, backend := range append(append([]string(nil), config.InferenceBackends...), "unknown", "") {
		if BackendRequiresInteractiveAuth(backend) {
			t.Errorf("BackendRequiresInteractiveAuth(%q) = true, want false", backend)
		}
	}
}

func TestClaudeUndatedID(t *testing.T) {
	for id, want := range map[string]string{
		"claude-sonnet-4-5-20250929": "claude-sonnet-4-5",
		"claude-sonnet-4-5":          "claude-sonnet-4-5", // last segment is not 8 long
		"claude-opus-4-1-2025080x":   "claude-opus-4-1-2025080x",
		"nodash":                     "nodash",
		"x-12345678":                 "x",
	} {
		if got := claudeUndatedID(id); got != want {
			t.Errorf("claudeUndatedID(%q) = %q, want %q", id, got, want)
		}
	}
}

// registryRuntime is a runtime with the fan-out registry.
type registryRuntime struct {
	Runtime
	observers []func(KickEvent)
	removed   int
}

func (r *registryRuntime) AddKickObserver(fn func(KickEvent)) func() {
	r.observers = append(r.observers, fn)
	return func() { r.removed++ }
}

func (r *registryRuntime) SetKickObserver(func(string, string, string)) {
	panic("a registry runtime must not be given the single slot")
}

func TestAddLegacyKickObserver_UsesTheRegistry(t *testing.T) {
	rt := &registryRuntime{}
	var got []string
	remove := AddLegacyKickObserver(rt, func(agent, event, detail string) {
		got = append(got, agent+"/"+event+"/"+detail)
	})
	if len(rt.observers) != 1 {
		t.Fatalf("observers registered = %d, want 1", len(rt.observers))
	}
	for _, ev := range []KickEvent{
		{Agent: "a", Event: KickEventDelivered, Detail: "d1"},
		{Agent: "a", Event: "some-other-event", Detail: "skip"},
		{Agent: "b", Event: KickEventArchived, Detail: "d2"},
		{Agent: "c", Event: KickEventDropped, Detail: "d3"},
	} {
		rt.observers[0](ev)
	}
	want := []string{"a/" + KickEventDelivered + "/d1", "b/" + KickEventArchived + "/d2", "c/" + KickEventDropped + "/d3"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("legacy callback got %v, want %v", got, want)
	}
	remove()
	if rt.removed != 1 {
		t.Fatal("the remover must unregister the fan-out observer")
	}
}

func TestWorkflowConfirmation(t *testing.T) {
	stale := &UserSessionWorkflowConfirmation{Commit: "abc"}
	if stale.Error() == "" || stale.Error() == (&UserSessionWorkflowConfirmation{Files: []string{"x"}}).Error() {
		t.Fatal("the stale-branch and workflow-files messages must differ and be non-empty")
	}
	if err := stale.RequireConfirmation(nil); err != nil {
		t.Fatalf("no workflow files and no approval = %v, want nil", err)
	}
	need := &UserSessionWorkflowConfirmation{Commit: "abc", Files: []string{".github/workflows/ci.yml"}}
	for name, confirmed := range map[string]*UserSessionWorkflowConfirmation{
		"absent":        nil,
		"other commit":  {Commit: "def", Files: need.Files},
		"other files":   {Commit: "abc", Files: []string{".github/workflows/other.yml"}},
		"files dropped": {Commit: "abc"},
	} {
		err := need.RequireConfirmation(confirmed)
		var c *UserSessionWorkflowConfirmation
		if !errors.As(err, &c) || c != need {
			t.Errorf("%s approval = %v, want the confirmation itself", name, err)
		}
	}
	if err := need.RequireConfirmation(&UserSessionWorkflowConfirmation{Commit: "abc", Files: []string{".github/workflows/ci.yml"}}); err != nil {
		t.Fatalf("matching approval = %v", err)
	}
}

func TestSandboxReviewSpoolsDir(t *testing.T) {
	if got, want := SandboxReviewSpoolsDir("/w"), filepath.Join("/w", "sandbox-review-spools"); got != want {
		t.Fatalf("SandboxReviewSpoolsDir = %q, want %q", got, want)
	}
}

func TestSanitizeUserSessionInput(t *testing.T) {
	got, err := SanitizeUserSessionInput("a\r\nb\tc é")
	if err != nil || got != "a\nb\tc é" {
		t.Fatalf("SanitizeUserSessionInput = %q, %v", got, err)
	}
	for name, in := range map[string]string{
		"escape":  "hi\x1b[201~rm -rf",
		"bare cr": "a\rb",
		"bad utf": "\xff",
	} {
		if _, err := SanitizeUserSessionInput(in); err == nil {
			t.Errorf("%s: SanitizeUserSessionInput(%q) accepted", name, in)
		}
	}
}
