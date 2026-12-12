# Testing Hollis

The public source includes regression tests with synthetic inputs.
They exercise transport, output contracts, terminal safety, context limits,
HTTP streaming, cancellation, storage and installer behaviour without model calls.

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test ./...
go test -race ./...
go build ./cmd/hollis
python3 -m unittest discover -s scripts/native -p 'test_*.py'
python3 -m unittest discover -s scripts/image-install-check -p 'test_*.py'
python3 -m unittest discover -s scripts/plugin -p 'test_*.py'
python3 -m unittest discover -s scripts/release -p 'test_*.py'
python3 scripts/release/privacy.py --source
python3 scripts/check-doc-links.py
```

Live research harnesses, raw prompts/responses, host transcripts, screenshots
and historical run receipts are maintained separately and are not distributed.
Synthetic privacy canaries in tests are fabricated values used to verify that
errors do not disclose request data.

## Qualifying Shortcut JSON

First exercise malformed objects, duplicates, wrong types, missing and extra
keys, wrong values, valid answers and conflicting inputs with synthetic
runners. Verify that invalid input makes zero calls, a rejected answer makes
one call, and validation details contain no answer or unexpected key.

For an authorized live check, fix the build, inputs and success criteria in
advance. Run a small series across strings, booleans and integers separately
from the existing end-to-end checks. Preview each route, use isolated state,
space requests out, and stop on rate limits or uncertain transport. Score each
attempt once against an independent answer. Report both totals separately.
Retain only the build digest, timing, route, result and safe diagnostic fields.
Keep earlier failures visible even when a later run passes.

## Copyable job recipes

`go test ./internal/cli -run TestExamplesRecipes` extracts every
shell block from the same embedded guide that `hollis examples` prints and
runs it unchanged with default Bash and zsh settings (when installed). Each
block gets isolated home, state and working
directories. A test-only executable named `hollis` drives the real command
parser with injected synthetic runners; no production model transport is
constructed. The harness checks request counts, prompts, selected models,
code output, guided JSON and stored chats. Failure tests use a recording shell
stub to check that failed file writes and chat/list commands stop dependent
commands and preserve a failing exit status. It is part of ordinary Go tests
and release CI. This validates recipes, not live model availability or quality.

## Native helper protocol and extraction

The bundled helper (`native/HollisNative.swift`) has its own offline suite in
`scripts/native`. A source contract compares the helper with the Go runner:
version and protocol pins, request and event field names, accepted operations
and events, the accepted error kinds, and the channel's privacy rules (prompt
text only on stdin, no framework diagnostics, no free text in error events). It
runs on any host.

The same suite builds the helper with `scripts/build-native.sh` and runs golden
request cases: protocol and operation guards, malformed and non-canonical JSON,
unsupported schemas, the request-size cap, the status event shape at each
supported protocol, and the prompt guards. Each case either checks rejection
before a generation session exists or asks only for the non-generative status
event. No case makes a model call. The cases skip themselves where a helper
built for macOS 27 cannot execute; the build is still compiled there.

`native/Extraction.swift` (document extraction) is tested the same way with a
driver that creates its own fixtures: a text-layer PDF, a scanned PDF whose
pages carry pixels and no text layer, a rotated scan, a blank page, and
documents past the page and text ceilings. The driver also swaps one OCR step
for a failing or empty one, because a well-formed PDF cannot make rendering or
recognition fail on demand: a failure must refuse the whole document, and only
a recognition that finds nothing is an empty page. `test_ocr_backup.py` uses
the same driver to check the fast four-orientation backup that runs only after
accurate recognition fails. The no-text failure means no
non-whitespace text in the selected pages. Those cases need PDFKit and Vision to
be usable, and skip where the host cannot run a macOS 27 binary.

The helper's `extract` operation has golden guard cases (wrong protocol era,
generation members on extract, extract members on generation, bad page lists,
relative paths) and a dynamic suite that runs the built helper on generated
PDFs and asserts each complete and error event exactly. The Go runner's own
built-helper test drives a hand-built PDF through staging and decoding. CLI
tests cover content sniffing, `--pages` parsing and refusal, framing, the
error taxonomy, and that extracted text reaches the model and never stderr or
an error envelope. None of these call a model.

Generation events are exercised only by the opt-in live file, which is skipped
unless `HOLLIS_NATIVE_LIVE=1` and is never run in CI. It asserts protocol
behavior, not answer quality or any reliability rate.

## Cross-language schema parity

Guided output (see [native local](native-local.md#guided-output)) validates a
schema subset twice: the checked-in Swift helper (`native/SchemaSubset.swift`)
parses it before generation, and Hollis re-checks the returned object against
the same subset. Both parsers are compiled and compared over one case table, so
a divergence in acceptance, JSON pointer or rejection reason fails a test:

```sh
HOLLIS_SCHEMA_PARITY=1 go test ./internal/runner -run TestSchemaSwiftParity -count=1 -v
```

The test skips without `HOLLIS_SCHEMA_PARITY=1` because it compiles Swift, and
it skips on hosts without the macOS 27 SDK or on a non-arm64 machine. It is
offline: it builds the checked-in subset parser and a harness from the same
source tree, runs them locally, and calls no model. The payload cases carry the
value inside a declared property so the per-node checks are actually compared,
and one case straddles the 64 KiB gate with solidus characters, because
Foundation escapes `/` and that decision moves the measured size.

Schema cases are fed to the harness as raw document text, not as a value the
Go side already decoded: the harness runs the helper's own strict scan and
Foundation decode before the subset parser sees anything. That is what makes
the decoder's leniency testable, so the table covers a repeated key at the root,
in `properties`, in `required`, in `additionalProperties`, in a nested node and
in `items`; a repeated key reached through a different escape spelling
(`"a/b"` and `"a\/b"`, `"a"` and `"\u0061"`); a leading byte-order mark;
trailing commas in an object and in an enum array; and a request case that
checks the helper extracts exactly the schema bytes from a whole request whose
prompt contains request-shaped text. The payload rows add a repeated key and a
trailing comma. Mutating the helper by removing its scan, its duplicate-key
check or its payload scan fails these rows.

The two runtimes normalise Unicode differently. A schema whose property name,
`required` name or `enum` choice was precomposed `é` would be one name in
Foundation (canonical equivalence) and a different byte string in Go. Rather
than adding a normalisation library, the subset holds authoring names and enum
choices to printable ASCII, and both parsers reject anything else with the same
pointer and reason. No two ASCII strings are canonically equivalent unless they
are identical, so the rule removes the divergence instead of documenting it,
and both parity directions are exercised by the precomposed/decomposed cases in
the table.

The same table bounds nesting: three object levels as before, plus at most
sixteen schema nodes on one path counting the root. Object depth alone left array
chains (`items` inside `items`) unbounded, and a document deep enough failed in
the helper's decoder after the request had spawned. `array nesting 14` is
accepted, `array nesting 15` and `array nesting 20` are rejected, and a Go-only
case drives 600 levels through `ParseSchema` and the CLI to prove the rejection
happens before any process exists. Foundation's own decoder fails at roughly 512
levels; the 16-node bound is far below it, so through Hollis that limit is
unreachable.

The table also covers each widening of the subset: annotations on root,
property and `items` nodes; string constraints; `additionalProperties` omitted
at the root and when nested, with payloads that carry an undeclared member; and
nullable `anyOf`/`oneOf` collapse, with payloads that send `null`, omit a
property `required` names, and violate the collapsed branch. It keeps the
rejections that must not become acceptances: a multi-type union,
`additionalProperties: true` or a schema value, and an integer `enum` inside a
nullable branch. `TestParseSchemaWideningKeepsStrictCoreBehavior` checks, in Go
alone, that every schema in the pre-widening accept table, plus two added
strict-core schemas, still reaches the helper as the same bytes and judges a
fixed payload set exactly as before, both with annotations added at every node
and with `additionalProperties` omitted.

## Required native package checks

The Apple Silicon CI and release jobs run the following check after building
and inspecting the runtime ZIP. Use a fresh local build from this checkout,
with its matching standalone binaries and bridge archive in the same folder.

```sh
python3 scripts/release/verify_native.py dist --version 0.7.1
```

This step needs macOS 27, SDK 27 and cached Go dependencies. It runs the
cross-language comparison with `HOLLIS_SCHEMA_PARITY=1` and the Go test cache
disabled. It requires a positive comparison count and a passing PDF extraction
through the Go runner using the helper from the ZIP. A skipped or missing test
fails the job, even if `go test` exits successfully.

The check compares the packaged executables with their standalone bytes,
then runs native-only status with the two unpacked siblings in temporary state.
It also pairs copies of the packaged CLI with scripted helpers or no helper.
A protocol mismatch must stop before the request. A same-protocol release
mismatch may receive input before its first event is rejected. Neither mismatch
may return answer content. An available helper without a measured context
window must leave `context_size` absent. Only the scripted fixtures receive
synthetic completion requests. These checks do not qualify live inference,
answer quality or streaming.

## SQLite migration gates

Storage tests use temporary SQLite fixtures, not user databases. Run the two
acceptance groups independently:

```sh
go test ./internal/store -run 'TestMigration39' -count=1
go test ./internal/store -run 'TestTimestamp16' -count=1
```

The older-executable compatibility test needs the schema-v2 runtime built from
the 0.4.0 release source. Without `HOLLIS_SCHEMA_V2_RUNTIME`, only this optional
cross-version test skips. With dependencies cached, build and run it offline:

```sh
old_source=$(mktemp -d)
git archive --format=tar --output="$old_source/source.tar" 3c1caeb470b1017e63cbb263150a0aad33a1d49f
tar -xf "$old_source/source.tar" -C "$old_source"
(cd "$old_source" && GOPROXY=off go build -o "$old_source/hollis-v2" ./cmd/hollis)
HOLLIS_SCHEMA_V2_RUNTIME="$old_source/hollis-v2" GOPROXY=off \
  go test ./internal/store -run 'TestMigration39OlderRuntimeRefusesV3' -count=1 -v
```

The test runs only `chats list --json` against its own temporary state directory.
It requires a clear schema-v3 refusal with exit 10, unchanged logical data and
backups, and retention of a conversation created after migration. It never
restores a backup or calls a model. Executable rollback and explicit
[database recovery](cli.md#database-upgrades-and-recovery) are separate actions.

Before publication, audit the exact commit and each archive using the reviewed
publication file list. Verify checksums and build provenance after publication.
[Back to Hollis](../README.md)
