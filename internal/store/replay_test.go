// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestFirstAutoTextPinsSuccessfulRouteAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hollis.db")
	st := mustOpen(t, path)
	for _, used := range []string{"cloud", "on-device"} {
		run := RunRecord{ModelRequested: "auto", ModelUsed: used}
		if used == "on-device" {
			run.FallbackReason = "bridge_missing"
		}
		c, err := st.CreateConversationWithTurn("auto", "example", "question", "answer", run)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		st = mustOpen(t, path)
		reopened, err := st.GetConversation(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if c.Model != used || reopened.Model != used {
			t.Errorf("first route %q: returned %q, persisted %q", used, c.Model, reopened.Model)
		}
		var requested, actual, fallback string
		if err := st.db.QueryRow("SELECT model_requested, model_used, fallback_reason FROM runs WHERE conversation_id = ?", c.ID).Scan(&requested, &actual, &fallback); err != nil {
			t.Fatal(err)
		}
		if requested != "auto" || actual != used || fallback != run.FallbackReason {
			t.Errorf("diagnostic: requested %q, used %q, fallback %q", requested, actual, fallback)
		}
	}
	st.Close()
}

func TestOnlySuccessfulFirstAutoTextCanPin(t *testing.T) {
	st := openTemp(t)
	defer st.Close()
	for _, tc := range []struct {
		name, model string
		run         RunRecord
	}{
		{"image", "auto", RunRecord{ModelRequested: "image", ModelUsed: "image:animation"}},
		{"failed", "auto", RunRecord{ModelRequested: "auto", ModelUsed: "cloud", ExitCode: -1}},
		{"interrupted", "auto", RunRecord{ModelRequested: "auto", ModelUsed: "on-device", ErrorClass: "cancelled"}},
		{"missing", "auto", RunRecord{}},
		{"policy", "auto", RunRecord{ModelRequested: "auto", ModelUsed: "auto"}},
		{"unknown", "auto", RunRecord{ModelRequested: "auto", ModelUsed: "other"}},
		{"unsolicited", "auto", RunRecord{ModelRequested: "auto", ModelUsed: "chatgpt"}},
		{"explicit", "on-device", RunRecord{ModelRequested: "auto", ModelUsed: "cloud"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := st.CreateConversationWithTurn(tc.model, tc.name, "question", "answer", tc.run)
			if err != nil {
				t.Fatal(err)
			}
			if c.Model != tc.model {
				t.Errorf("stored %q, want %q", c.Model, tc.model)
			}
		})
	}
}

func TestOldAutoHistoryNeverGrantsRouteOnReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hollis.db")
	st := mustOpen(t, path)
	cloud := RunRecord{ModelRequested: "auto", ModelUsed: "cloud"}
	device := RunRecord{ModelRequested: "auto", ModelUsed: "on-device"}
	image := RunRecord{ModelRequested: "image", ModelUsed: "image:sketch"}
	ids := map[string]string{}
	for name, runs := range map[string][]RunRecord{
		"device": {device}, "cloud": {cloud}, "image": {image}, "mixed": {cloud, device, image},
		"missing": nil, "failed": {{ModelRequested: "auto", ModelUsed: "cloud", ExitCode: -1}},
		"interrupted": {{ModelRequested: "auto", ModelUsed: "on-device", ExitCode: -1, ErrorClass: "cancelled"}},
	} {
		c, err := st.CreateConversation("auto", name)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = c.ID
		if len(runs) == 0 {
			if _, err := st.AppendMessage(c.ID, "user", "question"); err != nil {
				t.Fatal(err)
			}
		}
		for _, run := range runs {
			if run.ExitCode != 0 {
				err = st.RecordRunMetadata(c.ID, run)
			} else {
				err = st.AppendTurn(c.ID, "question", "answer", run)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = mustOpen(t, path)
	defer st.Close()
	for name, id := range ids {
		c, err := st.GetConversation(id)
		if err != nil || c.Model != "auto" {
			t.Errorf("%s history granted route %q, err=%v", name, c.Model, err)
		}
	}
}

func TestTransportProjectionUsesTrustedMetadataAndPreservesRecall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hollis.db")
	st := mustOpen(t, path)
	const artifact = `HOLLIS_IMAGE_ARTIFACT {"type":"hollis.image_artifact.v1","path":"/fixture/drawing.png","sha256":"file-hash","reference_sha256":"reference-hash"}`
	c, err := st.CreateConversationWithTurn("on-device", "example", "draw", artifact, RunRecord{ModelRequested: "image", ModelUsed: "image:sketch"})
	if err != nil {
		t.Fatal(err)
	}
	// Neither a user nor a text model can manufacture local provenance.
	if err := st.AppendTurn(c.ID, artifact, artifact, RunRecord{ModelRequested: "on-device", ModelUsed: "on-device"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = mustOpen(t, path)
	defer st.Close()
	raw, err := st.Messages(c.ID)
	if err != nil || len(raw) != 4 {
		t.Fatalf("read stored history: %d messages, %v", len(raw), err)
	}
	replay, err := ReplayMessages(raw)
	if err != nil {
		t.Fatal(err)
	}
	if replay[1].Content != "[Generated image]" || !replay[1].ImageArtifact || replay[1].Seq != raw[1].Seq {
		t.Errorf("image was not projected in place: %+v", replay[1])
	}
	if replay[2].Content != artifact || replay[3].Content != artifact || replay[2].ImageArtifact || replay[3].ImageArtifact {
		t.Error("authored text was treated as a local image record")
	}
	replay[0].Content = "changed in transit"
	again, err := st.Messages(c.ID)
	if err != nil || !slices.Equal(raw, again) || raw[1].Content != artifact {
		t.Errorf("projection changed local recall: %v", err)
	}
}

func TestUncertainLegacyArtifactBlocksReplayAndRouteChange(t *testing.T) {
	st := openTemp(t)
	defer st.Close()
	c, err := st.CreateConversation("auto", "example")
	if err != nil {
		t.Fatal(err)
	}
	const legacy = `HOLLIS_IMAGE_ARTIFACT {"type":"hollis.image_artifact.v1","path":"/fixture/old.png"}`
	if _, err := st.AppendMessage(c.ID, "assistant", legacy); err != nil {
		t.Fatal(err)
	}
	raw, err := st.Messages(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := ReplayMessages(raw); !errors.Is(err, ErrUncertainArtifact) || replay != nil {
		t.Errorf("unmarked artifact replay returned %v, %v", replay, err)
	}
	if err := st.SetConversationRoute(c.ID, "on-device"); !errors.Is(err, ErrUncertainArtifact) {
		t.Errorf("unmarked artifact choice returned %v", err)
	}
	after, err := st.GetConversation(c.ID)
	if err != nil || after.Model != "auto" || raw[0].Content != legacy || raw[0].ImageArtifact {
		t.Errorf("ambiguous local record changed: %v", err)
	}
}

func TestSetConversationRouteRejectsIncompatibleChoicesAtomically(t *testing.T) {
	st := openTemp(t)
	defer st.Close()
	c, err := st.CreateConversation("auto", "example")
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"", "auto", " image ", "unknown"} {
		if err := st.SetConversationRoute(c.ID, model); !errors.Is(err, ErrIncompatibleRoute) {
			t.Errorf("set %q: %v", model, err)
		}
	}
	if err := st.SetConversationRoute(c.ID, "local"); err != nil {
		t.Fatal(err)
	}
	img, err := st.CreateConversationWithTurn("auto", "image", "draw", "artifact", RunRecord{ModelRequested: "image", ModelUsed: "image:sketch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetConversationRoute(img.ID, "local"); !errors.Is(err, ErrIncompatibleRoute) {
		t.Errorf("incompatible image choice: %v", err)
	}
	if err := st.SetConversationRoute(img.ID, "cloud-pro"); err != nil {
		t.Fatal(err)
	}
	tool, err := st.CreateConversation("auto", "tool")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendToolTurn(tool.ID, completedToolMessages(), RunRecord{ModelRequested: "local", ModelUsed: "local"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetConversationRoute(tool.ID, "chatgpt"); !errors.Is(err, ErrIncompatibleRoute) {
		t.Errorf("incompatible tool choice: %v", err)
	}
	if err := st.SetConversationRoute(tool.ID, "local"); err != nil {
		t.Fatal(err)
	}
}

func TestCompetingRouteSelectionsHaveOneWinnerAcrossHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hollis.db")
	first, second := mustOpen(t, path), mustOpen(t, path)
	defer first.Close()
	defer second.Close()
	c, err := first.CreateConversation("auto", "example")
	if err != nil {
		t.Fatal(err)
	}
	// Exercise database compare-and-set directly, even without the CLI lock.
	start := make(chan struct{})
	type outcome struct {
		model string
		err   error
	}
	results := make(chan outcome, 2)
	for model, st := range map[string]*Store{"on-device": first, "cloud": second} {
		go func() {
			<-start
			results <- outcome{model, st.SetConversationRoute(c.ID, model)}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, ErrRouteAlreadySet) {
		t.Fatalf("expected one winner, got %v and %v", a.err, b.err)
	}
	if err := second.SetConversationRoute(c.ID, a.model); !errors.Is(err, ErrRouteAlreadySet) {
		t.Errorf("duplicate choice returned %v", err)
	}
	after, err := first.GetConversation(c.ID)
	if err != nil || after.Model != a.model {
		t.Errorf("winner %q, stored %q, error %v", a.model, after.Model, err)
	}
	var runs int
	if err := second.db.QueryRow("SELECT COUNT(*) FROM runs WHERE conversation_id = ?", c.ID).Scan(&runs); err != nil || runs != 0 {
		t.Errorf("route selection created %d runs, error %v", runs, err)
	}
}

func TestLockedReplaySelectionAndDeletionAcrossHandles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hollis.db")
	owner := mustOpen(t, path)
	defer owner.Close()
	c, err := owner.CreateConversation("auto", "example")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	unlock, err := owner.LockContinuation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// All contenders hold a stale auto snapshot while one selection is in
	// progress. Under the lock each must see its winner or a deleted record.
	contend := func(st *Store, task string) error {
		unlock, err := st.LockContinuation(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		switch task {
		case "delete":
			return st.DeleteConversation(c.ID)
		case "choose":
			if err := st.SetConversationRoute(c.ID, "cloud"); !errors.Is(err, ErrRouteAlreadySet) && !errors.Is(err, ErrNotFound) {
				return fmt.Errorf("competing choice: %v", err)
			}
			return nil
		default:
			fresh, err := st.GetConversation(c.ID)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil || fresh.Model != "on-device" {
				return fmt.Errorf("replay saw %q, err=%v", fresh.Model, err)
			}
			return st.AppendTurn(fresh.ID, "question", "answer", RunRecord{ModelRequested: fresh.Model, ModelUsed: fresh.Model})
		}
	}
	tasks := []string{"delete", "choose", "first replay", "second replay"}
	results := make(chan error, len(tasks))
	for _, task := range tasks {
		st := mustOpen(t, path)
		defer st.Close()
		go func() { results <- contend(st, task) }()
	}
	err = owner.SetConversationRoute(c.ID, "on-device")
	if unlockErr := unlock(); err != nil || unlockErr != nil {
		t.Fatalf("initial choice: %v, unlock: %v", err, unlockErr)
	}
	for range tasks {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if err := owner.SetConversationRoute(c.ID, "cloud"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stale choice after delete: %v", err)
	}
	var rows int
	if err := owner.db.QueryRow(`SELECT (SELECT COUNT(*) FROM conversations) + (SELECT COUNT(*) FROM messages) + (SELECT COUNT(*) FROM runs)`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("deleted chat left %d records, error %v", rows, err)
	}
}
