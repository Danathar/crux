package prosefilter

import (
	"reflect"
	"testing"
)

// hivecommons/hive#26730: a tool or a model does not sign off a commit; only
// the committer does. These cover the identity matcher both trailer rules
// share and the sign-off removal a hive-composed message applies.

func TestAITrailerMatcher(t *testing.T) {
	tools := []string{
		"Claude Opus 5.5 <noreply@anthropic.com>",
		"claude sonnet 4 <someone@example.com>",
		"Claude Code",
		"CLAUDE CODE <x@example.com>",
		"Claude <noreply@anthropic.com>",
		"Anthropic <team@example.com>",
		"Copilot <223556219+Copilot@users.noreply.github.com>",
		"GitHub Copilot",
		"somebody <198982749+copilot-swe-agent[bot]@users.noreply.github.com>",
		"Codex <codex@openai.com>",
		"OpenAI Codex",
		"OpenAI",
		"Gemini <gemini@example.com>",
		"Gemini CLI",
		"Goose",
		"Cursor Agent <cursoragent@cursor.com>",
	}
	people := []string{
		"Claude Dupont <claude.dupont@example.com>",
		"Claude <claude@example.com>",
		"Gemini Rossi <gemini.rossi@example.com>",
		"Dana Copilot <dana@example.com>",
		"Codex Smith <codex.smith@openai.com>",
		"Ada Goose <ada@example.com>",
		"Sam Anthropic <sam@anthropic.com>",
		"octo <123+octo@users.noreply.github.com>",
		"claudette <7+claudette@users.noreply.github.com>",
	}
	for _, kind := range []string{"Co-authored-by: ", "Signed-off-by: ", "  signed-OFF-by:  ", "CO-AUTHORED-BY:"} {
		for _, id := range tools {
			if line := kind + id; !isLaneAttributionLine(line) {
				t.Errorf("%q is not matched as an AI tool trailer", line)
			}
		}
		for _, id := range people {
			if line := kind + id; isLaneAttributionLine(line) {
				t.Errorf("%q is a person's trailer and was matched", line)
			}
		}
	}
	if IsAISignoffLine("Co-authored-by: Claude Code <noreply@anthropic.com>") {
		t.Error("IsAISignoffLine matched a Co-authored-by")
	}
	if IsAIAttributionLine("Signed-off-by: Claude Code <noreply@anthropic.com>") {
		t.Error("IsAIAttributionLine matched a Signed-off-by: only the lane and squash rules may")
	}
}

func TestStripAISignoffsKeepsPeople(t *testing.T) {
	in := "fix: a\n\nWhy.\n\n" +
		"Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>\n\n" +
		"Signed-off-by: Claude Code\n" +
		"Signed-off-by: Claude Dupont <claude.dupont@example.com>\n" +
		"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
		"Signed-off-by: octo <123+octo@users.noreply.github.com>\n"
	wantLines := []string{"Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>", "Signed-off-by: Claude Code"}
	if got := AISignoffLines(in); !reflect.DeepEqual(got, wantLines) {
		t.Fatalf("AISignoffLines = %q, want %q", got, wantLines)
	}
	got, n := StripAISignoffs(in)
	want := "fix: a\n\nWhy.\n\n" +
		"Signed-off-by: Claude Dupont <claude.dupont@example.com>\n" +
		"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n" +
		"Signed-off-by: octo <123+octo@users.noreply.github.com>\n"
	if n != 2 || got != want {
		t.Fatalf("StripAISignoffs removed %d lines and left:\n%q\nwant:\n%q", n, got, want)
	}
	if lines := AIAttributionLines(in); !reflect.DeepEqual(lines, []string{"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"}) {
		t.Fatalf("AIAttributionLines = %q", lines)
	}
	clean := "fix: b\n\nSigned-off-by: octo <123+octo@users.noreply.github.com>\n"
	if got, n := StripAISignoffs(clean); n != 0 || got != clean {
		t.Fatalf("a message with nothing to remove changed: %d, %q", n, got)
	}
}
