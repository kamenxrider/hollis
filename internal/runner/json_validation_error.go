// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package runner

import "errors"

// PrivateJSONRequestError keeps the transport classification for an opt-in
// JSON check. A failed Shortcut can include partial output in both streams
// and in the nested error. Only carry diagnostic fields safe for this mode.
func PrivateJSONRequestError(err error) error {
	if err == nil {
		return nil
	}
	generic := errors.New("the Shortcut request failed")
	var failure *Error
	if !errors.As(err, &failure) {
		return generic
	}
	return &Error{
		Kind: failure.Kind, ExitCode: failure.ExitCode, Signal: failure.Signal,
		PCCQuota: failure.PCCQuota, Err: generic,
	}
}
