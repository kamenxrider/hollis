// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kamenxrider/hollis/internal/chat"
	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/kamenxrider/hollis/internal/store"
)

// chatRouteFixture keeps real argument parsing, bridge resolution, private
// prompt staging and SQLite restarts. The executable is a recording fixture.
type chatRouteFixture struct {
	t                      *testing.T
	dir, trace, executable string
	generator              *recordingImageGenerator
}

func newChatRouteFixture(t *testing.T, names ...string) *chatRouteFixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOLLIS_STATE_DIR", dir)
	t.Setenv("HOLLIS_MODEL", "")
	if err := os.Unsetenv("HOLLIS_MODEL"); err != nil {
		t.Fatal(err)
	}
	stubConfigPath(t)
	stubResolution(t, names, true, 27)
	old := interactiveStdin
	interactiveStdin = func() bool { return false }
	t.Cleanup(func() { interactiveStdin = old })
	f := &chatRouteFixture{t: t, dir: dir, trace: filepath.Join(dir, "calls"), executable: filepath.Join(dir, "fixture"), generator: &recordingImageGenerator{dir: dir}}
	t.Setenv("HOLLIS_FIXTURE_CALLS", f.trace)
	script := `#!/bin/sh
set -eu
printf 'RUN|%s|%s|%s\n' "$2" "$4" "$#" >> "$HOLLIS_FIXTURE_CALLS"
cat "$6" >> "$HOLLIS_FIXTURE_CALLS"
printf '\n' >> "$HOLLIS_FIXTURE_CALLS"
printf 'SYNTHETIC_REPLY'
`
	if err := os.WriteFile(f.executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *chatRouteFixture) run(input string, args ...string) (string, string, error) {
	f.t.Helper()
	cmd, flags := newRootCmdWithImageGenerator(func() runner.Runner {
		r := runner.New()
		r.ShortcutsPath = f.executable
		return r
	}, f.generator)
	var out, notice bytes.Buffer
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&out)
	cmd.SetErr(&notice)
	err := executeResolvedCommand(cmd, flags, args)
	return out.String(), notice.String(), err
}

func (f *chatRouteFixture) ok(args ...string) map[string]any {
	f.t.Helper()
	out, notice, err := f.run("", args...)
	if err != nil {
		f.t.Fatalf("command failed: %v (%s, %s)", err, out, notice)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		f.t.Fatalf("bad JSON: %v (%s)", err, out)
	}
	return got
}

func (f *chatRouteFixture) calls() string {
	f.t.Helper()
	b, err := os.ReadFile(f.trace)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	return string(b)
}

func (f *chatRouteFixture) conversation(id string) store.Conversation {
	f.t.Helper()
	st, err := openStore()
	if err != nil {
		f.t.Fatal(err)
	}
	defer st.Close()
	conv, err := st.GetConversation(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return conv
}

const routeFixtureDevice = "AFM Bridge - On-Device"
const routeFixtureCloud = "AFM Bridge - Cloud"

func TestChatRouteImageFirstRestart(t *testing.T) {
	for _, tc := range []struct {
		name       string
		selector   []string
		env, saved string
	}{
		{"flag", []string{"--model", "on-device"}, "", ""},
		{"position", []string{"model", "on-device", "--model", "cloud"}, "cloud-pro", "chatgpt"},
		{"environment", nil, "on-device", "cloud"},
		{"preference", nil, "", "on-device"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatRouteFixture(t, routeFixtureCloud, routeFixtureDevice)
			if tc.env != "" {
				t.Setenv("HOLLIS_MODEL", tc.env)
			}
			if tc.saved != "" {
				if err := updateConfig(func(c *config) error { c.DefaultModel = tc.saved; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(f.dir, "synthetic-private.png")
			args := append([]string{"chat", "--json"}, tc.selector...)
			first := f.ok(append(args, "--generate-image", "--image-bridge", "fixture", "--output", path, "SYNTHETIC_SUBJECT")...)
			id := first["conversation_id"].(string)
			conv := f.conversation(id)
			if n, _, _ := f.generator.snapshot(); n != 1 || f.calls() != "" || first["model_used"] != "image_generation" || first["operation"] != "image_generation" {
				t.Fatalf("image calls=%d, text=%q, result=%v", n, f.calls(), first)
			}
			next := f.ok("chat", "--json", "--continue", id, "SYNTHETIC_FOLLOWUP")
			trace := f.calls()
			if conv.Model != "on-device" || first["model_requested"] != "on-device" || next["model_used"] != "on-device" || !strings.HasPrefix(trace, "RUN|"+routeFixtureDevice+"|public.plain-text|6\n") || strings.Count(trace, "RUN|") != 1 {
				t.Errorf("stored=%q requested=%v next=%v launches=%d cloud=%t", conv.Model, first["model_requested"], next["model_used"], strings.Count(trace, "RUN|"), strings.Contains(trace, routeFixtureCloud))
			}
			if !strings.Contains(trace, "SYNTHETIC_SUBJECT") || !strings.Contains(trace, "[Generated image]") || strings.Contains(trace, path) || strings.Contains(trace, first["checksum"].(string)) {
				t.Errorf("replay prior text=%t path=%t checksum=%t", strings.Contains(trace, "SYNTHETIC_SUBJECT"), strings.Contains(trace, path), strings.Contains(trace, first["checksum"].(string)))
			}
			shown := f.ok("chats", "show", id, "--json")
			artifact := shown["messages"].([]any)[1].(map[string]any)["content"].(string)
			if !strings.Contains(artifact, path) || !strings.Contains(artifact, first["checksum"].(string)) {
				t.Fatal("local recall lost PNG metadata")
			}
		})
	}
}

func TestChatRoutePinsFirstSuccessfulAutoText(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureDevice)
	first := f.ok("chat", "--json", "--model", "auto", "SYNTHETIC_START")
	id := first["conversation_id"].(string)
	stubResolution(t, []string{routeFixtureCloud, routeFixtureDevice}, true, 27)
	next := f.ok("chat", "--json", "--continue", id, "SYNTHETIC_NEXT")
	if first["model_requested"] != "auto" || first["model_used"] != "on-device" || f.conversation(id).Model != "on-device" || next["model_requested"] != "on-device" || next["model_used"] != "on-device" || strings.Count(f.calls(), "RUN|"+routeFixtureDevice) != 2 || strings.Contains(f.calls(), routeFixtureCloud) {
		t.Fatalf("first=%v next=%v stored=%s cloud=%t", first, next, f.conversation(id).Model, strings.Contains(f.calls(), routeFixtureCloud))
	}
}

func TestChatRouteUnresolvedAutoRequiresExplicitChoice(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureDevice, routeFixtureCloud)
	first := f.ok("chat", "--json", "--generate-image", "--image-bridge", "fixture", "--output", filepath.Join(f.dir, "image.png"), "SYNTHETIC_ORIGINAL")
	id := first["conversation_id"].(string)
	out, _, err := f.run("", "chat", "--agent", "--continue", id, "SYNTHETIC_FOLLOWUP")
	if ExitCode(err) != 2 || errorCode(err) != "chat_route_required" || !strings.Contains(out, "hollis chats set-route "+id+" --model on-device") || strings.Contains(out, "SYNTHETIC") || f.calls() != "" {
		t.Fatalf("unresolved replay err=%v, output=%s, dispatched=%t", err, out, f.calls() != "")
	}
	chosen := f.ok("chats", "set-route", id, "--model", "on-device", "--json")
	if chosen["model"] != "on-device" || chosen["conversation_id"] != id || f.calls() != "" {
		t.Fatalf("route choice=%v", chosen)
	}
	next := f.ok("chat", "--json", "--continue", id, "SYNTHETIC_REVIEWED")
	if next["model_used"] != "on-device" || strings.Count(f.calls(), "RUN|") != 1 || strings.Contains(f.calls(), routeFixtureCloud) {
		t.Fatalf("next=%v", next)
	}
}

func TestChatRouteImageSelectionFailsBeforeSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name       string
		selector   []string
		env, saved string
	}{
		{"local flag", []string{"-m", "local"}, "", ""},
		{"local positional", []string{"model", "local", "-m", "cloud"}, "", ""},
		{"local environment", nil, "local", "on-device"},
		{"local saved", nil, "", "local"},
		{"invalid flag", []string{"--model", "unknown"}, "", ""},
		{"invalid environment", nil, "unknown", "cloud"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatRouteFixture(t, routeFixtureCloud)
			if tc.env != "" {
				t.Setenv("HOLLIS_MODEL", tc.env)
			}
			if tc.saved != "" {
				if err := saveConfig(config{DefaultModel: tc.saved}); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(f.dir, "blocked.png")
			args := append([]string{"chat", "--agent", "--generate-image", "--image-bridge", "fixture", "--output", path}, tc.selector...)
			out, _, err := f.run("", append(args, "SYNTHETIC_DRAW")...)
			if ExitCode(err) != 2 || (strings.HasPrefix(tc.name, "local") && !strings.Contains(out, "hollis image generate")) {
				t.Fatalf("exit=%v output=%s", err, out)
			}
			if n, _, _ := f.generator.snapshot(); n != 0 || f.calls() != "" {
				t.Fatal("unexpected dispatch")
			}
			for _, p := range []string{path, filepath.Join(f.dir, "hollis.db")} {
				if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected file %s: %v", filepath.Base(p), err)
				}
			}
		})
	}
}

func TestChatRouteMissingExplicitTierNeverWidens(t *testing.T) {
	for _, model := range []string{"chatgpt", "cloud-pro", "on-device"} {
		t.Run(model, func(t *testing.T) {
			f := newChatRouteFixture(t, routeFixtureCloud)
			t.Setenv("HOLLIS_MODEL", "local")
			path := filepath.Join(f.dir, "standalone.png")
			out, _, err := f.run("SYNTHETIC_STDIN", "chat", "--agent", "-m", model, "--generate-image", "--image-bridge", "fixture", "--output", path)
			var envelope struct{ Results map[string]any }
			if err != nil || json.Unmarshal([]byte(out), &envelope) != nil {
				t.Fatalf("err=%v output=%s", err, out)
			}
			first := envelope.Results
			id := first["conversation_id"].(string)
			if first["model_requested"] != model || first["history_sent"] != false || first["reference_source"] != "none" || first["route_required"] != false {
				t.Fatalf("result=%v", first)
			}
			if _, _, err := f.run("", "chat", "--continue", id, "SYNTHETIC_NEXT"); err == nil || f.calls() != "" || f.conversation(id).Model != model {
				t.Fatalf("missing tier err=%v trace=%q", err, f.calls())
			}
		})
	}
}

func TestChatRouteInteractiveImageDoesNotDiscoverText(t *testing.T) {
	f := newChatRouteFixture(t)
	interactiveStdin = func() bool { return true }
	listInstalledShortcuts = func(context.Context) ([]string, error) {
		t.Fatal("image-only REPL discovered text bridges")
		return nil, nil
	}
	out, notes, err := f.run("/image Requested scene\n/quit\n", "chat", "model", "on-device", "--image-bridge", "fixture", "--output", filepath.Join(f.dir, "interactive.png"))
	if err != nil || !strings.Contains(out, "Saved PNG") || !strings.Contains(notes, "Future text route: on-device") || !strings.Contains(notes, "reference: none") || f.calls() != "" {
		t.Fatalf("err=%v out=%s notes=%s", err, out, notes)
	}
	if n, _, _ := f.generator.snapshot(); n != 1 {
		t.Fatalf("calls=%d", n)
	}
}

func TestChatRouteAutoImageBlocksEveryReplay(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureCloud, routeFixtureDevice)
	first := f.ok("chat", "--json", "-m", "auto", "--generate-image", "--image-bridge", "fixture", "--output", filepath.Join(f.dir, "image.png"), "SYNTHETIC_ORIGINAL")
	id := first["conversation_id"].(string)
	if first["route_required"] != true || first["model_requested"] != "auto" {
		t.Fatalf("result=%v", first)
	}
	listInstalledShortcuts = func(context.Context) ([]string, error) {
		t.Fatal("blocked replay discovered text bridges")
		return nil, nil
	}
	for _, args := range [][]string{
		{"--generate-image", "--image-bridge", "fixture", "--output", filepath.Join(f.dir, "never.png"), "--image-reference", filepath.Join(f.dir, "never-read.png")},
		{"--image", filepath.Join(f.dir, "never-read.png")},
		{"--retry"},
		{"--mcp", "unconfigured"},
		nil,
	} {
		argv := append([]string{"chat", "--continue", id, "--json"}, args...)
		out, _, err := f.run("", append(argv, "SYNTHETIC_REPLAY")...)
		if errorCode(err) != "chat_route_required" || !strings.Contains(out, "hollis chats set-route "+id+" --model on-device") || strings.Contains(out, "SYNTHETIC") {
			t.Fatalf("args=%v err=%v out=%s", args, err, out)
		}
	}
	if _, _, err := f.run("", "chats", "set-route", id, "--model", "local"); ExitCode(err) != 2 {
		t.Fatalf("incompatible image route=%v", err)
	}
	if n, _, _ := f.generator.snapshot(); n != 1 || f.calls() != "" || f.conversation(id).Model != "auto" {
		t.Fatal("blocked operation had side effects")
	}
}

func TestChatRouteRemoteChoiceRequiresExplicitReplayApproval(t *testing.T) {
	for _, model := range []string{"cloud", "cloud-pro", "chatgpt"} {
		t.Run(model, func(t *testing.T) {
			f := newChatRouteFixture(t)
			st, err := openStore()
			if err != nil {
				t.Fatal(err)
			}
			conv, err := st.CreateConversation("auto", "SYNTHETIC_TITLE")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.AppendMessage(conv.ID, "user", "SYNTHETIC_STORED"); err != nil {
				t.Fatal(err)
			}
			st.Close()
			listInstalledShortcuts = func(context.Context) ([]string, error) {
				t.Fatal("local route repair attempted discovery")
				return nil, nil
			}
			for _, args := range [][]string{{"--model", model}, {"--model", model, "--yes"}, {"--model", "auto"}, {"--model", "on-device", "--select", "bogus"}, nil} {
				argv := append([]string{"chats", "set-route", conv.ID, "--json"}, args...)
				if out, _, err := f.run("", argv...); ExitCode(err) != 2 || strings.Contains(out, "SYNTHETIC") || f.conversation(conv.ID).Model != "auto" {
					t.Fatalf("args=%v err=%v out=%s", args, err, out)
				}
			}
			got := f.ok("chats", "set-route", conv.ID, "--model", model, "--allow-remote-replay", "--json", "--select", "model")
			if len(got) != 1 || got["model"] != model || f.conversation(conv.ID).Model != model || f.calls() != "" {
				t.Fatalf("repair=%v", got)
			}
			if _, _, err := f.run("", "chats", "set-route", conv.ID, "--model", "on-device"); ExitCode(err) != 2 || f.conversation(conv.ID).Model != model {
				t.Fatal("second choice replaced the winning route")
			}
		})
	}
}

func TestChatRouteBlocksUnprovenImageRecordsBeforeReadOrLaunch(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureCloud)
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversation("cloud", "SYNTHETIC_TITLE")
	if err != nil {
		t.Fatal(err)
	}
	const legacy = `HOLLIS_IMAGE_ARTIFACT {"type":"hollis.image_artifact.v1","path":"SYNTHETIC_PRIVATE_PATH"}`
	if _, err := st.AppendMessage(conv.ID, "assistant", legacy); err != nil {
		t.Fatal(err)
	}
	st.Close()
	listInstalledShortcuts = func(context.Context) ([]string, error) {
		t.Fatal("ambiguous replay attempted discovery")
		return nil, nil
	}
	for _, args := range [][]string{
		nil, {"--image", "missing.png"}, {"--generate-image", "--image-bridge", "fixture", "--image-reference", "missing.png", "--output", filepath.Join(f.dir, "never.png")},
	} {
		cmd := append([]string{"chat", "--agent", "--continue", conv.ID}, args...)
		out, _, err := f.run("", append(cmd, "SYNTHETIC_NEXT")...)
		if ExitCode(err) != 10 || !strings.Contains(out, "hollis chats show "+conv.ID) || strings.Contains(out, "SYNTHETIC") {
			t.Fatalf("err=%v out=%s", err, out)
		}
	}
	if n, _, _ := f.generator.snapshot(); n != 0 || f.calls() != "" {
		t.Fatal("ambiguous history dispatched")
	}
	if data := f.ok("chats", "show", conv.ID, "--json"); data["messages"].([]any)[0].(map[string]any)["content"] != legacy {
		t.Fatal("legacy record no longer inspectable")
	}
}

func TestChatRouteStoredImageAndAuthoredMarkers(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureDevice)
	if err := saveConfig(config{ImageBridge: "fixture"}); err != nil {
		t.Fatal(err)
	}
	input, hash := writeReferenceFlagPNG(t)
	path := filepath.Join(f.dir, "generated.png")
	one := f.ok("chat", "--json", "-m", "on-device", "--generate-image", "--output", path, "--image-reference", input, "Original subject")
	id := one["conversation_id"].(string)
	if one["reference_sha256"] != hash || one["reference_source"] != "explicit" {
		t.Fatal("explicit reference was not recorded")
	}
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	const user = `HOLLIS_IMAGE_ARTIFACT {"type":"hollis.image_artifact.v1","path":"USER_MARKER"}`
	const assistant = `HOLLIS_IMAGE_ARTIFACT {"type":"hollis.image_artifact.v1","path":"ANSWER_MARKER"}`
	if err := st.AppendTurn(id, user, assistant, store.RunRecord{ModelRequested: "on-device", ModelUsed: "on-device", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	two := f.ok("chat", "--json", "--continue", id, "--generate-image", "--output", filepath.Join(f.dir, "revision.png"), "Make it blue")
	if two["history_sent"] != true || two["reference_source"] != "stored" || two["reference_sha256"] != one["checksum"] {
		t.Fatalf("second image=%v", two)
	}
	f.ok("chat", "--json", "--continue", id, "Describe the revision")
	n, _, reqs := f.generator.snapshot()
	if n != 2 || reqs[1].Reference == nil || reqs[1].Reference.SHA256 != one["checksum"] {
		t.Fatal("lost reference or read authored marker")
	}
	for _, sent := range []string{f.calls(), reqs[1].Prompt} {
		for _, want := range []string{user, assistant, "Original subject"} {
			if !strings.Contains(sent, want) {
				t.Fatalf("authored text missing from replay: %s", want)
			}
		}
		for _, private := range []string{path, hash, input, one["checksum"].(string), two["path"].(string)} {
			if strings.Contains(sent, private) {
				t.Fatal("generated metadata leaked to provider")
			}
		}
	}
}

func TestChatRoutePendingTextAndImageRecheckStoredRow(t *testing.T) {
	for _, change := range []string{"chosen", "deleted"} {
		t.Run(change, func(t *testing.T) {
			f := newChatRouteFixture(t)
			owner, err := openStore()
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			model := "auto"
			if change == "deleted" {
				model = "on-device"
			}
			before, err := owner.CreateConversation(model, "SYNTHETIC_OLD")
			if err != nil {
				t.Fatal(err)
			}
			waiter, err := openStore()
			if err != nil {
				t.Fatal(err)
			}
			defer waiter.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			unlock, err := owner.LockContinuation(ctx)
			if err != nil {
				t.Fatal(err)
			}
			r := &atomicCountingRunner{}
			result := make(chan error, 2)
			options := explicitChatImageOptions(f.generator, filepath.Join(f.dir, "unexpected.png"))
			options.Enabled = true
			go func() {
				_, err := runTurnResult(ctx, waiter, before, "stale text", func() runner.Runner { return r }, 0)
				result <- err
			}()
			go func() {
				_, err := runChatImageTurn(ctx, waiter, before, "stale image", options)
				result <- err
			}()
			wantExit := 2
			if change == "deleted" {
				err = owner.DeleteConversation(before.ID)
				wantExit = 3
			} else {
				err = owner.SetConversationRoute(before.ID, "on-device")
			}
			if unlockErr := unlock(); err != nil || unlockErr != nil {
				t.Fatalf("mutation=%v unlock=%v", err, unlockErr)
			}
			for range 2 {
				if err := <-result; ExitCode(err) != wantExit {
					t.Fatalf("unexpected stale request outcome %v", err)
				}
			}
			if n, _, _ := f.generator.snapshot(); n != 0 || r.calls.Load() != 0 {
				t.Fatal("stale dispatch reached a provider")
			}
		})
	}
}

func TestChatRouteMutationsRespectContinuationLock(t *testing.T) {
	f := newChatRouteFixture(t)
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	conv, err := st.CreateConversation("auto", "locked")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := st.LockContinuation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, args := range [][]string{{"chats", "set-route", conv.ID, "-m", "on-device"}, {"chats", "delete", conv.ID, "--yes"}} {
		cmd, flags := newRootCmdWithImageGenerator(func() runner.Runner { t.Fatal("constructed runner"); return nil }, f.generator)
		cmd.SetOut(new(bytes.Buffer))
		cmd.SetErr(new(bytes.Buffer))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		cmd.SetContext(ctx)
		err := executeResolvedCommand(cmd, flags, args)
		cancel()
		if ExitCode(err) != 7 || f.conversation(conv.ID).Model != "auto" {
			t.Fatalf("args=%v err=%v", args, err)
		}
	}
}

func TestChatRouteInputImageRemainsATextTurn(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureCloud)
	attachment, _ := writeReferenceFlagPNG(t)
	first := f.ok("chat", "--json", "-m", "cloud", "--image", attachment, "Describe this image.")
	id := first["conversation_id"].(string)
	if n, _, _ := f.generator.snapshot(); n != 0 || first["model_used"] != "cloud" || first["operation"] != nil || f.conversation(id).Model != "cloud" || !strings.HasPrefix(f.calls(), "RUN|"+routeFixtureCloud+"|public.plain-text|8\n") || strings.Contains(f.calls(), attachment) {
		t.Fatalf("attachment confused with image generation: %v", first)
	}
}

func TestChatRouteInteractiveAutoPinsBeforeNextTurn(t *testing.T) {
	f := newChatRouteFixture(t)
	interactiveStdin = func() bool { return true }
	lists := 0
	listInstalledShortcuts = func(context.Context) ([]string, error) {
		lists++
		if lists == 1 {
			return []string{routeFixtureDevice}, nil
		}
		return []string{routeFixtureCloud, routeFixtureDevice}, nil
	}
	out, notes, err := f.run("first\nsecond\n/quit\n", "chat")
	if err != nil || lists != 2 || strings.Count(out, "SYNTHETIC_REPLY") != 2 || !strings.Contains(notes, "Cloud first") || strings.Count(f.calls(), "RUN|"+routeFixtureDevice) != 2 || strings.Contains(f.calls(), routeFixtureCloud) {
		t.Fatalf("err=%v lists=%d out=%q notes=%q", err, lists, out, notes)
	}
}

func TestChatRouteProjectionCannotBypassOriginalByteLimit(t *testing.T) {
	f := newChatRouteFixture(t, routeFixtureDevice)
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	conv, err := st.CreateConversationWithTurn("on-device", "large artifact", "draw", strings.Repeat("x", chat.MaxRenderedPromptBytes), store.RunRecord{ModelRequested: "image", ModelUsed: "image:sketch", StartedAt: time.Now()})
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"--generate-image", "--image-bridge", "fixture", "--image-reference", "none", "--output", filepath.Join(f.dir, "never.png")}} {
		cmd := append([]string{"chat", "--continue", conv.ID}, args...)
		if _, _, err := f.run("", append(cmd, "again")...); ExitCode(err) != 2 || !strings.Contains(err.Error(), "rendered prompt") {
			t.Fatalf("err=%v", err)
		}
	}
	if n, _, _ := f.generator.snapshot(); n != 0 || f.calls() != "" {
		t.Fatal("oversized history reached a provider")
	}
}

type chatInputAfterReview struct{ beforeRead func() }

func (r chatInputAfterReview) Read(p []byte) (int, error) {
	r.beforeRead()
	return copy(p, "SYNTHETIC_QUESTION"), io.EOF
}

func TestChatRouteDeleteWhileWaitingForInputStopsAttachments(t *testing.T) {
	for _, model := range []string{"cloud", "local"} {
		t.Run(model, func(t *testing.T) {
			f := newChatRouteFixture(t, routeFixtureCloud)
			st, err := openStore()
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			conv, err := st.CreateConversation(model, "SYNTHETIC")
			if err != nil {
				t.Fatal(err)
			}
			cmd, flags := newRootCmdWithImageGenerator(func() runner.Runner { t.Fatal("deleted chat constructed runner"); return nil }, f.generator)
			cmd.SetIn(chatInputAfterReview{func() {
				unlock, err := st.LockContinuation(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
				if err := st.DeleteConversation(conv.ID); err != nil {
					t.Fatal(err)
				}
			}})
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			args := []string{"chat", "--continue", conv.ID, "--json"}
			if model == "local" {
				old := mcpConfigPath
				mcpConfigPath = func() (string, error) { t.Fatal("deleted chat tried to attach tools"); return "", nil }
				t.Cleanup(func() { mcpConfigPath = old })
				args = append(args, "--mcp", "unconfigured")
			} else {
				args = append(args, "--image", filepath.Join(f.dir, "never-read.png"))
			}
			if err := executeResolvedCommand(cmd, flags, args); ExitCode(err) != 3 {
				t.Fatalf("want missing chat before attachment, got %v", err)
			}
		})
	}
}
