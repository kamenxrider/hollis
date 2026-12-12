// Copyright 2026 Hollis contributors. Licensed under Apache-2.0. See LICENSE.

package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/kamenxrider/hollis/internal/runner"
	"github.com/spf13/cobra"
)

// Read both local contracts before consuming a prompt or discovering a bridge.
// Neither file is ever added to the model's instructions or generation options.
func readJSONValidation(cmd *cobra.Command) (*runner.JSONValidation, error) {
	schema, err := readValidationFile(cmd, "validate-schema")
	if err != nil {
		return nil, usageErr(err)
	}
	expected, err := readValidationFile(cmd, "expect-json")
	if err != nil {
		return nil, usageErr(err)
	}
	validation, err := runner.NewJSONValidation(schema, expected)
	if err != nil {
		return nil, usageErr(err)
	}
	return validation, nil
}

func readValidationFile(cmd *cobra.Command, name string) ([]byte, error) {
	if !cmd.Flags().Changed(name) {
		return nil, nil
	}
	path, err := cmd.Flags().GetString(name)
	if err != nil || path == "" || path == "-" {
		return nil, fmt.Errorf("--%s requires a file path", name)
	}
	invalid := fmt.Errorf("--%s requires a readable regular file without symlinks", name)
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, invalid
	}
	// A replacement FIFO cannot stall the open. Verify the opened descriptor
	// and enforce the limit during the read in case the file grows.
	file, err := runner.OpenDirectInput(path)
	if err != nil {
		return nil, invalid
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) {
		_ = file.Close()
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, runner.SchemaMaxBytes+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return nil, invalid
	}
	if len(data) > runner.SchemaMaxBytes {
		return nil, fmt.Errorf("--%s exceeds the 64 KiB limit", name)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("--%s file is empty", name)
	}
	if int64(len(data)) != info.Size() {
		return nil, fmt.Errorf("--%s file changed while reading", name)
	}
	return data, nil
}

func jsonValidationError(failure *runner.JSONFailure, used runner.Model, hint string) error {
	contract := runner.ErrorContractFor(runner.KindInvalidJSONOutput)
	details := map[string]any{"validation": failure}
	if used != "" && used != runner.ModelAuto {
		details["model_used"] = string(used)
	}
	if hint != "" {
		details["json_bridge_hint"] = hint
	}
	return &cliError{code: contract.ExitCode, machineCode: contract.MachineCode,
		err: failure, details: details}
}
