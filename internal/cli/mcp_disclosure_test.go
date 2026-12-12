// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kamenxrider/hollis/internal/mcp"
	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/store"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const privateResultLine = "PRIVATE_FIXTURE_TOOL_LINE\n"

func oversizedMCPFixture(t *testing.T, text string) (*boundedFixtureRunner, *atomic.Int64) {
	t.Helper()
	stubMCP(t)
	url, calls := newLoopServer(t, false, &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}})
	configureLoopServer(t, url, true)
	r := &boundedFixtureRunner{toolFixtureRunner: toolFixtureRunner{replies: []string{loopReadCall, "Done."}}, limit: 10000}
	return r, calls
}

func TestMCPResultFailureWarnsBeforeRepeating(t *testing.T) {
	for _, mode := range []string{"default", "hard-cap", "no-room", "save-failed"} {
		t.Run(mode, func(t *testing.T) {
			state := boundedState(t)
			stubConfigPath(t)
			text := strings.Repeat(privateResultLine, 3000)
			if mode == "hard-cap" {
				text += strings.Repeat("x", mcp.MaxResultText)
			}
			r, calls := oversizedMCPFixture(t, text)
			args := []string{"respond", "--model", "local", "--mcp", "fixture", "--agent", "--quiet", "--select", "response", "Read"}
			want := "tool_result_too_large"
			switch mode {
			case "default":
				want = localResultTooLargeCode
			case "no-room":
				args = append(args, "--partial-results")
				r.limit = 1
			case "save-failed":
				want = "transport"
				args = append(args, "--partial-results")
				if err := os.WriteFile(filepath.Join(state, "tool-results"), []byte("unrelated"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			out, diagnostic, err := runPartialCommand(t, r, args...)
			if errorCode(err) != want || calls.Load() != 1 || len(r.requests) != 1 {
				t.Fatalf("error=%v, tool calls=%d, model calls=%d", err, calls.Load(), len(r.requests))
			}
			if !strings.Contains(out, "Check the effect before repeating") || strings.Contains(out, "Re-run") ||
				strings.Contains(out+diagnostic, "PRIVATE_FIXTURE") || strings.Contains(out, "tool_results_bounded") {
				t.Fatal("missing effect warning, misleading retry advice, or private result in diagnostics")
			}
			if mode == "hard-cap" {
				if !strings.Contains(out, "attempted") || strings.Contains(out, "tool returned") {
					t.Fatal("hard cap should report an attempt without claiming completion")
				}
			} else if !strings.Contains(out, "tool returned") {
				t.Fatal("a completed tool response was not disclosed")
			}
			if mode == "save-failed" {
				if b, err := os.ReadFile(filepath.Join(state, "tool-results")); err != nil || string(b) != "unrelated" {
					t.Fatal("save failure changed an unrelated file")
				}
			}
		})
	}
}

func TestMCPPartialDisclosureSurvivesQuietAndSelection(t *testing.T) {
	for _, mode := range []string{"human", "json", "agent", "nested", "synthesis-failed", "chat"} {
		t.Run(mode, func(t *testing.T) {
			state := boundedState(t)
			dbPath := stubMCPChatStore(t)
			if _, _, err := runPartialCommand(t, nil, "config", "set", "partial-results", "on"); err != nil {
				t.Fatal(err)
			}
			text := strings.Repeat(privateResultLine, 3000)
			r, calls := oversizedMCPFixture(t, text)
			args := []string{"respond", "--model", "local", "--mcp", "fixture", "--quiet", "Read"}
			switch mode {
			case "human":
			case "json":
				args = append(args, "--json", "--select", "response")
			case "nested":
				args = append(args, "--json", "--select", "tool_results_bounded.tool")
			case "chat":
				args[0] = "chat"
				args = append(args, "--agent", "--select", "conversation_id,response")
			case "agent", "synthesis-failed":
				args = append(args, "--agent", "--select", "response")
				if mode == "synthesis-failed" {
					r.replies[1] = `{"tool_calls":` // Malformed synthetic second decision.
				}
			}
			out, diagnostic, err := runPartialCommand(t, r, args...)
			if (err != nil) != (mode == "synthesis-failed") || calls.Load() != 1 || len(r.requests) != 2 {
				t.Fatalf("error=%v, tool calls=%d, model calls=%d", err, calls.Load(), len(r.requests))
			}
			files, err := filepath.Glob(filepath.Join(state, "tool-results", "*.txt"))
			if err != nil || len(files) != 1 || strings.Contains(out+diagnostic, "PRIVATE_FIXTURE") {
				t.Fatal("full result missing or private data escaped")
			}
			if mode == "human" {
				if out != "Done.\n" || !strings.Contains(diagnostic, "partial result") || !strings.Contains(diagnostic, files[0]) ||
					!strings.Contains(diagnostic, "Full result saved") || strings.Contains(diagnostic, "offered") {
					t.Fatal("quiet should keep only the essential disclosure on stderr")
				}
				return
			}
			data := decodeResults(t, out)
			records, ok := data["tool_results_bounded"].([]any)
			if !ok || len(records) != 1 || diagnostic != "" || strings.Contains(out, files[0]) {
				t.Fatal("projection hid the disclosure or exposed the private path")
			}
			record := records[0].(map[string]any)
			shown, ok := record["shown_bytes"].(float64)
			if !ok || shown <= 0 || shown >= float64(len(text)) || record["full_bytes"] != float64(len(text)) ||
				record["full_result_saved"] != true || record["server"] != nil || record["path"] != nil ||
				(record["tool"] == "read") != (mode == "nested") {
				t.Fatal("projection did not preserve the byte counts, retention or selected fields")
			}
			if mode == "chat" {
				checkMCPChatDeletion(t, dbPath, data["conversation_id"].(string), files[0], text)
			}
		})
	}
}

func checkMCPChatDeletion(t *testing.T, dbPath, id, resultPath, text string) {
	t.Helper()
	// All connections have closed. Keep a separate copy of the synthetic database.
	snapshot := filepath.Join(filepath.Dir(dbPath), ".hollis.db.backup-fixture")
	db, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshot, db, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPartialCommand(t, nil, "chats", "delete", id, "--yes"); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.GetConversation(id); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("deleted conversation still present", err)
	}
	if b, err := os.ReadFile(resultPath); err != nil || string(b) != text {
		t.Fatal("deleting the chat changed the separately retained tool result")
	}
	messages := readMCPChatMessages(t, snapshot, id)
	if len(messages) != 4 || !strings.Contains(messages[2].Content, "[partial result:") {
		t.Fatal("pre-delete database copy lost the framed excerpt")
	}
}

type failedDisclosureWriter struct{}

func (failedDisclosureWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestMCPQuietDisclosureFailureStopsBeforeSynthesis(t *testing.T) {
	state := boundedState(t)
	stubConfigPath(t)
	r, calls := oversizedMCPFixture(t, strings.Repeat(privateResultLine, 3000))
	cmd, flags := newRootCmdWithImageGenerator(func() runner.Runner { return r }, nil)
	cmd.SetArgs([]string{"respond", "--model", "local", "--mcp", "fixture", "--quiet", "--partial-results", "Read"})
	cmd.SetIn(strings.NewReader(""))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(failedDisclosureWriter{})
	err := executeCommand(cmd, flags)
	files, _ := filepath.Glob(filepath.Join(state, "tool-results", "*.txt"))
	if ExitCode(err) != 5 || calls.Load() != 1 || len(r.requests) != 1 || out.Len() != 0 || len(files) != 1 ||
		!strings.Contains(err.Error(), "Full result saved") || !strings.Contains(err.Error(), "Check the effect before repeating") ||
		strings.Contains(err.Error(), "PRIVATE_FIXTURE") {
		t.Fatal("failed disclosure should report retention and stop before synthesis")
	}
}
