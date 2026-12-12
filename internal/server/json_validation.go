// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package server

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/kamenxrider/hollis/internal/runner"
)

// Use a value field so explicit null and repeated hollis_validation members
// cannot silently disable or replace a contract. Only the local checker is
// retained. Neither document is part of the prompt or the runner request.
type requestJSONValidation struct {
	check *runner.JSONValidation
}

func (v *requestJSONValidation) UnmarshalJSON(data []byte) error {
	if v.check != nil {
		return unsupportedParameter("hollis_validation must appear only once")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return unsupportedParameter("hollis_validation must be an object")
	}
	var schema, expected json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		var field *json.RawMessage
		switch key {
		case "schema":
			field = &schema
		case "expected":
			field = &expected
		default:
			return unsupportedParameter("hollis_validation supports only schema and expected")
		}
		if *field != nil {
			return unsupportedParameter("hollis_validation fields must appear only once")
		}
		if err := decoder.Decode(field); err != nil {
			return err
		}
	}
	// UnmarshalJSON receives one syntactically complete value.
	if schema == nil && expected == nil {
		return unsupportedParameter("hollis_validation requires schema or expected")
	}
	check, err := runner.NewJSONValidation(schema, expected)
	if err != nil {
		return unsupportedParameter("hollis_validation: " + err.Error())
	}
	v.check = check
	return nil
}

func (v requestJSONValidation) supported(w http.ResponseWriter, model string, jsonObject bool) bool {
	if v.check != nil && (!jsonObject || model == string(runner.ModelLocal)) {
		writeRequestValidationError(w, unsupportedParameter("hollis_validation requires json_object on a Shortcut route"))
		return false
	}
	return true
}

func writeJSONValidationFailure(w http.ResponseWriter, model runner.Model, failure *runner.JSONFailure) {
	contract := runner.ErrorContractFor(runner.KindInvalidJSONOutput)
	writeJSON(w, contract.HTTPStatus, map[string]any{"error": map[string]any{
		"type": contract.HTTPType, "code": contract.HTTPCode, "message": failure.Error(),
		"details": map[string]any{"validation": failure, "model_used": model},
	}})
}
