package proxy

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var errResidueInjected = errors.New("injected residue test failure")

type residueErrorReadCloser struct{}

func (residueErrorReadCloser) Read([]byte) (int, error) { return 0, errResidueInjected }
func (residueErrorReadCloser) Close() error             { return nil }

type residueTestConn struct {
	bytes.Buffer
	writeErr error
}

func (c *residueTestConn) Read(p []byte) (int, error)  { return c.Buffer.Read(p) }
func (c *residueTestConn) Close() error                { return nil }
func (c *residueTestConn) LocalAddr() net.Addr         { return nil }
func (c *residueTestConn) RemoteAddr() net.Addr        { return nil }
func (c *residueTestConn) SetDeadline(time.Time) error { return nil }
func (c *residueTestConn) SetReadDeadline(time.Time) error {
	return nil
}
func (c *residueTestConn) SetWriteDeadline(time.Time) error {
	return nil
}
func (c *residueTestConn) Write(p []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.Buffer.Write(p)
}
func (c *residueTestConn) WriteString(s string) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.Buffer.WriteString(s)
}

func TestResidueAgentGitHubBudgetDefaults(t *testing.T) {
	fixed := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	b := newAgentGitHubBudget(func() time.Time { return fixed })
	if got := b.now(); !got.Equal(fixed) {
		t.Fatalf("custom clock = %v, want %v", got, fixed)
	}
	defaults := newAgentGitHubBudget(nil)
	if defaults.now == nil || defaults.events == nil || defaults.warned == nil || defaults.nudged == nil || defaults.refused == nil {
		t.Fatal("nil clock must leave a fully initialized budget with a real clock")
	}
	p := &GitHubProxy{githubBudget: b}
	if got := p.agentGitHubBudgetNow(); !got.Equal(fixed) {
		t.Errorf("proxy budget clock = %v, want %v", got, fixed)
	}
	for name, proxy := range map[string]*GitHubProxy{"nil proxy": nil, "no budget": {}, "no clock": {githubBudget: &agentGitHubBudget{}}} {
		t.Run(name, func(t *testing.T) {
			if got := proxy.agentGitHubBudgetNow(); got.IsZero() {
				t.Fatal("fallback clock returned the zero time")
			}
		})
	}

	var nilBudget *agentGitHubBudget
	nilBudget.markRefused("scanner", 1)
	b.refused = nil
	b.markRefused(" ", 1)
	if len(b.refused) != 0 {
		t.Fatal("a blank agent must not allocate a refusal")
	}
	b.markRefused("scanner", -1)
	refusal, ok := b.refused["scanner"]
	if !ok || !refusal.at.Equal(fixed) || !refusal.clears.Equal(fixed) {
		t.Fatalf("negative retry refusal = %+v, %v; want recorded at and clearing at %v", refusal, ok, fixed)
	}
}

func TestResidueRetryAfterSeconds(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name string
		then time.Time
		want int
	}{
		{"past", now.Add(-time.Second), 1},
		{"equal", now, 1},
		{"subsecond", now.Add(time.Nanosecond), 1},
		{"round up", now.Add(1500 * time.Millisecond), 2},
		{"whole seconds", now.Add(3 * time.Second), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryAfterSeconds(now, tc.then); got != tc.want {
				t.Fatalf("retryAfterSeconds = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestResidueAnthropicErrorTypes(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusBadRequest:            "invalid_request_error",
		http.StatusUnauthorized:          "authentication_error",
		http.StatusForbidden:             "permission_error",
		http.StatusNotFound:              "not_found_error",
		http.StatusRequestEntityTooLarge: "request_too_large",
		http.StatusTooManyRequests:       "rate_limit_error",
		http.StatusServiceUnavailable:    "overloaded_error",
		529:                              "overloaded_error",
		http.StatusInternalServerError:   "api_error",
	} {
		if got := anthropicErrorType(status); got != want {
			t.Errorf("anthropicErrorType(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestResidueStartAnthropicSSEConn(t *testing.T) {
	if _, err := startAnthropicSSEConn(&residueTestConn{writeErr: errResidueInjected}, "model"); !errors.Is(err, errResidueInjected) {
		t.Fatalf("write failure = %v, want injected error", err)
	}
	conn := &residueTestConn{}
	stream, err := startAnthropicSSEConn(conn, "test-model")
	if err != nil {
		t.Fatal(err)
	}
	if stream == nil || !strings.Contains(conn.String(), anthropicSSEHeaders) || !strings.Contains(conn.String(), `"model":"test-model"`) {
		t.Fatalf("successful stream did not write headers and message_start: %q", conn.String())
	}
}

func TestResidueGHETrustDescribe(t *testing.T) {
	if got := (&gheHostTrust{}).describe(); got != "validation pending" {
		t.Errorf("empty error description = %q", got)
	}
	if got := (&gheHostTrust{LastError: "dial failed"}).describe(); got != "dial failed" {
		t.Errorf("error description = %q", got)
	}
}

func TestResidueInferenceErrorJSON(t *testing.T) {
	for _, tc := range []struct {
		errorType string
		wantType  string
	}{
		{"", "api_error"},
		{"rate_limit_error", "rate_limit_error"},
	} {
		body := inferenceErrorJSON(tc.errorType, "a message with \"quotes\"")
		var envelope inferenceErrorEnvelope
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatalf("invalid error body %q: %v", body, err)
		}
		if envelope.Type != "error" || envelope.Error.Type != tc.wantType || envelope.Error.Message != "a message with \"quotes\"" {
			t.Errorf("error envelope = %+v", envelope)
		}
	}
}

func TestResidueGenerateCAKeyFailure(t *testing.T) {
	old := rand.Reader
	rand.Reader = residueErrorReadCloser{}
	t.Cleanup(func() { rand.Reader = old })
	if _, _, err := generateCA(); !errors.Is(err, errResidueInjected) {
		t.Fatalf("generateCA with a failing random reader = %v, want injected error", err)
	}
}

func TestResidueProxyCopilotRequestBodyReadFailure(t *testing.T) {
	client, proxyClient := net.Pipe()
	upstream, proxyUpstream := net.Pipe()
	defer client.Close()
	defer proxyClient.Close()
	defer upstream.Close()
	defer proxyUpstream.Close()

	go func() {
		_, _ = fmt.Fprint(client, "POST /chat/completions HTTP/1.1\r\nHost: api.githubcopilot.com\r\nContent-Length: 20\r\nConnection: close\r\n\r\nshort")
		_ = client.Close()
	}()
	newTestProxy().proxyCopilotHTTP(proxyClient, proxyUpstream, "api.githubcopilot.com", "scanner")
}

func TestResidueIssueCreateRESTWrite(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, "/repos/o/r/issues", true},
		{http.MethodPost, "/repos/o/r/issues?per_page=1", true},
		{http.MethodPost, "/repos/o/r/issues/1", false},
		{http.MethodPatch, "/repos/o/r/issues", false},
		{http.MethodGet, "/repos/o/r/issues", false},
	} {
		if got := isIssueCreateRESTWrite(tc.method, tc.path); got != tc.want {
			t.Errorf("isIssueCreateRESTWrite(%s, %s) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestResidueTranslatorStatusRecorderWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   int
	}{
		{"implicit 200", 0, http.StatusOK},
		{"explicit status", http.StatusCreated, http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			underlying := httptest.NewRecorder()
			recorder := &translatorStatusRecorder{ResponseWriter: underlying, status: tc.status}
			if _, err := recorder.Write([]byte("body")); err != nil {
				t.Fatal(err)
			}
			if recorder.status != tc.want || underlying.Body.String() != "body" {
				t.Fatalf("status = %d, body = %q; want %d and body", recorder.status, underlying.Body.String(), tc.want)
			}
		})
	}
}

func TestResidueTranslatorStatusClass(t *testing.T) {
	for status, want := range map[int]string{99: "1xx", 199: "1xx", 200: "2xx", 299: "2xx", 300: "3xx", 399: "3xx", 400: "4xx", 499: "4xx", 500: "5xx", 599: "5xx"} {
		if got := translatorStatusClass(status); got != want {
			t.Errorf("translatorStatusClass(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestResiduePRBodyRewriteGraphQLBody(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"invalid JSON", `{`, false},
		{"missing query", `{}`, false},
		{"wrong query type", `{"query":1}`, false},
		{"other operation", `{"query":"query { viewer { login } }"}`, false},
		{"PR body rewrite", `{"query":"mutation { updatePullRequest(input:{pullRequestId:\"PR_1\",body:\"new\"}) { pullRequest { id } } }"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isPRBodyRewriteGraphQLBody([]byte(tc.body)); got != tc.want {
				t.Fatalf("isPRBodyRewriteGraphQLBody = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResidueGetPRAuthorGraphQL(t *testing.T) {
	p := newTestProxy()
	req := httptest.NewRequest(http.MethodPost, "https://api.github.com/graphql", nil)
	for _, body := range []string{
		`{`,
		`{}`,
		`{"variables":null}`,
		`{"variables":{}}`,
		`{"variables":{"input":null}}`,
		`{"variables":{"input":{}}}`,
		`{"variables":{"input":{"pullRequestId":""}}}`,
	} {
		if author, err := p.getPRAuthorGraphQL(req, []byte(body), "scanner"); err != nil || author != "" {
			t.Errorf("incomplete body %s = %q, %v; want empty author and no error", body, author, err)
		}
	}

	body := []byte(`{"variables":{"input":{"pullRequestId":"PR_1"}}}`)
	p.graphQLLookup = func(string, string, []byte) ([]byte, error) { return nil, errResidueInjected }
	if _, err := p.getPRAuthorGraphQL(req, body, "scanner"); !errors.Is(err, errResidueInjected) {
		t.Fatalf("lookup error = %v, want injected error", err)
	}
	p.graphQLLookup = func(string, string, []byte) ([]byte, error) {
		return []byte(`{"data":{"nodes":[{"id":"PR_1"}]}}`), nil
	}
	if author, err := p.getPRAuthorGraphQL(req, body, "scanner"); err != nil || author != "" {
		t.Fatalf("authorless node = %q, %v; want empty author", author, err)
	}
	p.graphQLLookup = func(string, string, []byte) ([]byte, error) {
		return []byte(`{"data":{"nodes":[{"id":"PR_1","author":{"__typename":"Bot","login":"Example"}}]}}`), nil
	}
	if author, err := p.getPRAuthorGraphQL(req, body, "scanner"); err != nil || author != "Example[bot]" {
		t.Fatalf("bot author = %q, %v; want Example[bot]", author, err)
	}
	p.graphQLLookup = func(string, string, []byte) ([]byte, error) {
		return []byte(`{"data":{"nodes":[{"id":"PR_1","author":{"__typename":"User","login":"person"}}]}}`), nil
	}
	if author, err := p.getPRAuthorGraphQL(req, body, "scanner"); err != nil || author != "person" {
		t.Fatalf("user author = %q, %v; want person", author, err)
	}
}

func TestResidueExemptPushPackLoadFailures(t *testing.T) {
	req := &http.Request{Header: make(http.Header)}
	pack := &exemptPushPack{}
	if _, err := pack.load(req); err == nil || !strings.Contains(err.Error(), "no push body") {
		t.Fatalf("nil body error = %v", err)
	}

	req = httptest.NewRequest(http.MethodPost, "https://github.com/o/r.git/git-receive-pack", strings.NewReader("body"))
	req.Header.Set("Content-Encoding", "gzip")
	pack = &exemptPushPack{}
	if _, err := pack.load(req); err == nil || !strings.Contains(err.Error(), "content-encoded") {
		t.Fatalf("encoded body error = %v", err)
	}

	req = httptest.NewRequest(http.MethodPost, "https://github.com/o/r.git/git-receive-pack", nil)
	req.Body = residueErrorReadCloser{}
	pack = &exemptPushPack{}
	if _, err := pack.load(req); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("read failure = %v", err)
	}

	cached := map[string]pushCommit{"abc": {sha: "abc"}}
	pack = &exemptPushPack{loaded: true, commits: cached}
	got, err := pack.load(nil)
	if err != nil || got["abc"].sha != "abc" {
		t.Fatalf("cached load = %v, %v", got, err)
	}
}

func TestResidueApplyPackDelta(t *testing.T) {
	base := []byte("hello world")
	copyDelta := append(deltaVarintBytes(len(base)), deltaVarintBytes(5)...)
	copyDelta = append(copyDelta, 0x91, 6, 5)
	got, err := applyPackDelta(base, copyDelta)
	if err != nil || string(got) != "world" {
		t.Fatalf("copy delta = %q, %v; want world", got, err)
	}
	got, err = applyPackDelta(base, insertOnlyDelta(len(base), "replacement"))
	if err != nil || string(got) != "replacement" {
		t.Fatalf("insert delta = %q, %v", got, err)
	}

	for _, tc := range []struct {
		name  string
		base  []byte
		delta []byte
	}{
		{"missing source size", base, nil},
		{"missing destination size", base, deltaVarintBytes(len(base))},
		{"wrong source size", base, []byte{0, 0}},
		{"truncated copy offset", base, []byte{11, 1, 0x81}},
		{"truncated copy size", base, []byte{11, 1, 0x90}},
		{"copy beyond base", base, []byte{11, 1, 0x91, 12, 1}},
		{"insert beyond output", base, []byte{11, 1, 2, 'x', 'y'}},
		{"truncated insert", base, []byte{11, 2, 2, 'x'}},
		{"reserved opcode", base, []byte{11, 0, 0}},
		{"short output", base, []byte{11, 2, 1, 'x'}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := applyPackDelta(tc.base, tc.delta); err == nil {
				t.Fatalf("malformed delta succeeded with %q", out)
			}
		})
	}
}

func TestResidueReferenceRequestHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://url.example/path", nil)
	req.Host = "API.GitHub.com:443"
	if got := referenceRequestHost(req); got != "api.github.com" {
		t.Errorf("request host = %q", got)
	}
	req.Host = ""
	if got := referenceRequestHost(req); got != "url.example" {
		t.Errorf("URL fallback host = %q", got)
	}
	if got := referenceRequestHost(&http.Request{}); got != "" {
		t.Errorf("empty request host = %q", got)
	}
}

func TestResidueSandboxReadDialUpstream(t *testing.T) {
	injected := &residueTestConn{}
	r := &SandboxReadRelay{dial: func(host string) (net.Conn, error) {
		if host != "api.github.com" {
			t.Fatalf("dial host = %q", host)
		}
		return injected, nil
	}}
	conn, err := r.dialUpstream("api.github.com")
	if err != nil || conn != injected {
		t.Fatalf("injected dial = %v, %v", conn, err)
	}

	r = &SandboxReadRelay{p: newTestProxy()}
	if conn, err := r.dialUpstream("["); err == nil {
		_ = conn.Close()
		t.Fatal("malformed upstream host unexpectedly connected")
	}
}

func TestResidueGraphQLSkipString(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
		want int
		ok   bool
	}{
		{"empty", `""`, 2, true},
		{"ordinary", `"plain"`, 7, true},
		{"escaped quote", `"a\"b"`, 6, true},
		{"newline", "\"a\nb\"", 0, false},
		{"carriage return", "\"a\rb\"", 0, false},
		{"unterminated", `"abc`, 0, false},
		{"trailing escape", `"abc\`, 0, false},
		{"block", `"""block"""`, 11, true},
		{"escaped block quote", `"""a\"""b"""`, 12, true},
		{"unterminated block", `"""abc`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end, ok := graphQLSkipString(tc.doc, 0)
			if end != tc.want || ok != tc.ok {
				t.Fatalf("graphQLSkipString(%q) = %d, %v; want %d, %v", tc.doc, end, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestResidueWriteFileAtomic(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "nested", "keys.json")
		if err := writeFileAtomic(path, []byte("keys")); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "keys" {
			t.Fatalf("read persisted file = %q, %v", data, err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != sandboxReadKeyFileMode {
			t.Fatalf("persisted file mode = %v, %v", info.Mode(), err)
		}
	})
	t.Run("parent is a file", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(filepath.Join(parent, "keys.json"), []byte("keys")); err == nil {
			t.Fatal("write below a regular file succeeded")
		}
	})
	t.Run("rename target is a directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "keys.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(path, []byte("keys")); err == nil {
			t.Fatal("rename over a directory succeeded")
		}
	})
}

func TestResidueSandboxReadRepoRefString(t *testing.T) {
	if got := (sandboxReadRepoRef{id: "42"}).String(); got != "repository 42" {
		t.Errorf("id ref = %q", got)
	}
	if got := (sandboxReadRepoRef{owner: "Org", name: "Repo"}).String(); got != "Org/Repo" {
		t.Errorf("owner ref = %q", got)
	}
}

func TestResidueFitToolResult(t *testing.T) {
	if got, elided := fitToolResult("short", "", 100); got != "short" || elided {
		t.Fatalf("small result = %q, %v", got, elided)
	}
	for _, body := range []string{strings.Repeat("ordinary log output\n", 100), strings.Repeat(`"`, 500)} {
		got, elided := fitToolResult(body, "", 128)
		if !elided || serializedLen(got) > 128 {
			t.Fatalf("compact result has elided=%v and serialized length %d", elided, serializedLen(got))
		}
	}
}

func TestResidueToolResultSpillFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workspace string
		want      string
	}{
		{"unknown workspace", "", "workspace unknown"},
		{"unsafe workspace", "relative", "unsafe spill path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := (&toolResultCompactor{workspace: tc.workspace}).spill("body"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("spill error = %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("missing root", func(t *testing.T) {
		workspace := filepath.Join(t.TempDir(), "missing")
		if _, err := (&toolResultCompactor{workspace: workspace}).spill("body"); err == nil || !strings.Contains(err.Error(), "open workspace root") {
			t.Fatalf("spill error = %v", err)
		}
	})
	t.Run("spill parent is a file", func(t *testing.T) {
		workspace := t.TempDir()
		if err := os.WriteFile(filepath.Join(workspace, ".hive"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&toolResultCompactor{workspace: workspace}).spill("body"); err == nil || !strings.Contains(err.Error(), "create spill dir") {
			t.Fatalf("spill error = %v", err)
		}
	})
}

func TestResidueSplitToolResult(t *testing.T) {
	body := strings.Repeat("a", 10) + "é" + strings.Repeat("b", 10)
	for _, budget := range []int{0, 1, 13, 14, 512, 1024, 2048} {
		head, tail := splitToolResult(body, budget)
		if head < 0 || tail < head || tail > len(body) {
			t.Fatalf("budget %d split = %d, %d for %d-byte body", budget, head, tail, len(body))
		}
		if head < len(body) && !utf8.RuneStart(body[head]) {
			t.Fatalf("budget %d cut head inside a rune", budget)
		}
		if tail < len(body) && !utf8.RuneStart(body[tail]) {
			t.Fatalf("budget %d cut tail inside a rune", budget)
		}
	}
	if head, tail := splitToolResult(body, 14); head != 10 || tail != 19 {
		t.Fatalf("rune-boundary split = %d, %d; want 10, 19", head, tail)
	}
}

func TestResidueRemoteIP(t *testing.T) {
	if got := remoteIP(nil); got != "" {
		t.Errorf("nil address = %q", got)
	}
	addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 443}
	if got := remoteIP(addr); got != "192.0.2.10" {
		t.Errorf("TCP address = %q", got)
	}
}

func TestResidueRecordBlockedRequest(t *testing.T) {
	reader := tunnelTestMeter(t)
	recordBlockedRequest("")
	recordBlockedRequest(blockedReasonPushGuard)
	points := tunnelPointsWith(t, reader, blockedCountMetric)
	if len(points) != 2 {
		t.Fatalf("blocked-request points = %+v, want default and explicit reasons", points)
	}
	for _, point := range points {
		if point.value != 1 {
			t.Errorf("blocked-request value = %d, want 1", point.value)
		}
		reason := point.attrs["reason"]
		if reason != blockedReasonUnspecified && reason != blockedReasonPushGuard {
			t.Errorf("blocked-request reason = %q", reason)
		}
	}
}

func TestResidueRepoListedForReads(t *testing.T) {
	p := newTestProxy()
	p.allowedRepos = map[string]bool{"Org/Repo": true}
	if listed, ok := p.repoListedForReads(nil, "org/repo"); !listed || !ok {
		t.Fatal("case-insensitive allowed repo was not listed")
	}
	if listed, ok := p.repoListedForReads(nil, "other/repo"); listed || !ok {
		t.Fatal("unknown fallback repo was listed")
	}
	p.SetReferenceRepos([]ReferenceRepoPolicy{{Repo: "Ref/Repo"}})
	if listed, ok := p.repoListedForReads(func(string) bool { return false }, "ref/repo"); !listed || !ok {
		t.Fatal("reference repo must be listed without calling the fallback predicate")
	}
	if listed, ok := p.repoListedForReads(listedOnly("Org/Repo"), "ORG/REPO"); !listed || !ok {
		t.Fatal("live repo predicate result was not returned")
	}
}

func TestResidueRequestUnlistedGraphQLReadFailure(t *testing.T) {
	p := newTestProxy()
	p.SetUnlistedRepoReadPolicy(enforceOnly("sec-check"), listedOnly("org/repo"))
	req := httptest.NewRequest(http.MethodPost, "https://api.github.com/graphql", nil)
	req.Body = residueErrorReadCloser{}
	if reason, refused := p.requestUnlistedRepoReadRefusal("sec-check", req); !refused || reason != unlistedRepoUnknownReason {
		t.Fatalf("body read failure = %q, %v; want fail closed", reason, refused)
	}

	req = httptest.NewRequest(http.MethodPost, "https://api.github.com/graphql", strings.NewReader("not json"))
	if reason, refused := p.requestUnlistedRepoReadRefusal("scanner", req); refused || reason != "" {
		t.Fatalf("unlisted lane GraphQL read = %q, %v; want allowed", reason, refused)
	}
}

func TestResidueWireUsageLifecycle(t *testing.T) {
	var nilLedger *FileWireUsageLedger
	nilLedger.Record(WireUsageEvent{})
	nilLedger.Close()

	ledger := newWireUsageLedgerWithWriter(func(WireUsageEvent) error { return nil }, discardLogger())
	ledger.Record(WireUsageEvent{Agent: "scanner"})
	ledger.Close()
	ledger.Close()
	ledger.Record(WireUsageEvent{Agent: "after-close"})

	full := &FileWireUsageLedger{logger: discardLogger(), ch: make(chan WireUsageEvent)}
	full.Record(WireUsageEvent{Agent: "dropped"})
}

func TestResidueWireProviderRequestID(t *testing.T) {
	var nilRequest *wireRequest
	nilRequest.setProviderRequestID("provider-id")
	req := &wireRequest{}
	req.setProviderRequestID("")
	if req.ev.ProviderRequestID != "" {
		t.Fatal("empty provider id changed the row")
	}
	req.setProviderRequestID("provider-id")
	if req.ev.ProviderRequestID != "provider-id" {
		t.Fatalf("provider id = %q", req.ev.ProviderRequestID)
	}
}
