// Copyright 2026 kamenxrider and contributors. Licensed under Apache-2.0. See LICENSE.

package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

var (
	// ErrRouteAlreadySet means another choice already won or this chat
	// was created with a concrete route.
	ErrRouteAlreadySet = errors.New("conversation already has a concrete route")
	// ErrIncompatibleRoute rejects unsupported destinations and transcripts.
	ErrIncompatibleRoute = errors.New("incompatible conversation route")
	// ErrUncertainArtifact withholds ambiguous legacy content from transport.
	ErrUncertainArtifact = errors.New("cannot verify a stored image record")
)

const (
	imageArtifactMetadata = `{"hollis_image_artifact":true}`
	textResponseMetadata  = `{"hollis_text_response":true}`
)

// firstConversationRoute is applied only to the initial atomic write. Historical
// diagnostics cannot grant permission to replay an existing auto conversation.
func firstConversationRoute(model string, run RunRecord) string {
	if model == "auto" && run.ModelRequested == "auto" && run.ExitCode == 0 && run.ErrorClass == "" &&
		(run.ModelUsed == "cloud" || run.ModelUsed == "on-device") {
		return run.ModelUsed
	}
	return model
}

// SetConversationRoute resolves an auto conversation once. The caller holds
// LockContinuation across its policy check and this call, after all user input.
// BEGIN IMMEDIATE and the conditional UPDATE protect against independent writers.
func (s *Store) SetConversationRoute(id, model string) error {
	// Limit the persisted choices to supported chat destinations. The CLI
	// separately validates selectors against the runner's current catalog.
	if model != "cloud" && model != "on-device" && model != "cloud-pro" && model != "chatgpt" && model != "local" {
		return ErrIncompatibleRoute
	}
	return s.withWriteTx(func(db dbConn) error {
		ctx := context.Background()
		var current string
		if err := db.QueryRowContext(ctx, "SELECT model FROM conversations WHERE id = ?", id).Scan(&current); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if current != "auto" {
			return ErrRouteAlreadySet
		}
		history, err := messagesDB(db, id)
		if err != nil {
			return err
		}
		for _, m := range history {
			if uncertainArtifact(m) {
				return ErrUncertainArtifact
			}
			if (model == "local" && m.ImageArtifact) || (model != "local" && m.Role == "tool") {
				return ErrIncompatibleRoute
			}
		}

		at := time.Now().UTC()
		res, err := db.ExecContext(ctx, `UPDATE conversations SET model = ?, updated_at = ?, updated_at_ns = ?
			WHERE id = ? AND model = 'auto'`, model, at.Format(time.RFC3339Nano), at.UnixNano(), id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrRouteAlreadySet
		}
		return nil
	})
}

// ReplayMessages returns a transport copy. Validate the original transcript's
// size first and keep it for local recall and trusted image reference lookup.
func ReplayMessages(history []Message) ([]Message, error) {
	out := slices.Clone(history)
	for i, m := range out {
		if uncertainArtifact(m) {
			return nil, ErrUncertainArtifact
		}
		if m.ImageArtifact {
			out[i].Content = "[Generated image]"
		}
	}
	return out, nil
}

func uncertainArtifact(m Message) bool {
	if m.ImageArtifact {
		return m.Role != "assistant"
	}
	// Old assistant rows may contain local paths but no provenance. A
	// marker can veto replay, never authorize redaction or a file read.
	return m.Role == "assistant" && !m.textResponse &&
		strings.HasPrefix(strings.TrimSpace(m.Content), "HOLLIS_IMAGE_ARTIFACT ")
}
