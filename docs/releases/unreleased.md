# Development changes

**Unreleased.** These changes follow runtime 0.7.1 and plugin 0.4.0.
The pinned installer still downloads the published runtime. New CLI behavior
requires a build from this source.

## Check Shortcut JSON before using it

Use [local validation](../cli.md#check-fields-and-values-locally) to reject
unexpected fields and types with `--validate-schema` or check known answers
with `--expect-json`. Chat Completions and Responses accept the same checks
through `hollis_validation`. Failures identify the stage and reason without
returning the answer. Default JSON validation, model instructions and Local
guided output are unchanged. The CLI now respects `--quiet` for the
missing JSON bridge hint on stderr. These checks detect mistakes and cannot
guarantee that a model will produce the right result.

## Before continuing an older conversation

Review stored messages with `hollis chats show CHAT_ID`. If the saved model
is `auto`, select one destination with
`hollis chats set-route CHAT_ID --model on-device` before resuming.
Remote replay requires explicit consent. See [saved chats](../cli.md#persistent-chats).
New automatic conversations retain the first successful text destination.
Generating an image preserves the requested future text route. Generated
paths and checksums remain available locally and are omitted from text replay.

## Other changes

- Automatic routing can choose On-Device when Cloud is confirmed absent
  before launch. A failed launch ends the attempt. A configured text workflow
  stays in control when requesting JSON.
- Chat Completions reports the route that answered a JSON request. Clients
  comparing the returned model to the literal `auto` should accept the
  concrete route. See [API behavior](../api.md).
- [MCP tools](../mcp.md) can have completed before an oversized result is
  rejected. Inspect their effects before repeating a call. Excerpts stay
  visible in quiet and filtered output.
- [Route preview](../cli.md#model-discovery-and-next-steps) shows where a new
  request would go. Discovery runs without inference or permission repair.
- The [script installer](../getting-started.md#install) now defaults to
  runtime-only. Use `--all-bridges` for all missing imports or repeat
  `--import ROUTE` for selected imports. It rejects a versioned runtime
  folder as the executable link directory to protect installed copies.
- The [native release check](../testing.md) rejects skipped schema comparisons
  and tests helper mismatches before publication.

## Qualification

### Initial development check on 12 December 2026

These observations apply to a local Apple-silicon build on macOS 27.3.
The development bundle and the published runtime both identify as 0.7.1.
Keep their package digests and qualification records separate.

| Check | Result and remaining work |
| --- | --- |
| Source and package | Go tests and race checks passed. Go and Swift agreed on 128 schema cases. Packaged extraction passed and incompatible helpers returned no answer. Repeat the [contributor checks](../../CONTRIBUTING.md) on the release revision. |
| Installation | A temporary home passed runtime-only installation of the published package. A manual switch to the development bundle and back preserved the published executables. First consent, a clean Mac account, a reboot and a published upgrade remain untested. |
| Live routes | One request per case. Local text, Local guided output and Cloud Pro text met their expected answers. Image generation produced a PNG with a matching checksum. A separate On-Device process resumed the chat and answered correctly. Image quality and the ChatGPT extension were untested. |
| Cloud JSON | The expected route returned a valid object. Its content failed the exact-answer check. An earlier build passed this case. Keep the failed observation and check application-specific values even after successful JSON validation. |
| Repository | Both hosts agreed on main and ten tags at the time of comparison. Automatic propagation and failure alerts remain unverified. |

Keep package digests, live receipts and local recovery material outside the
public repository. A route receipt identifies the Hollis transport. Apple's
internal backend selection is unknown.

### Follow-up with local JSON checks on 12 December 2026

The original six live checks passed five cases on the validation build.
Local text, Local guided output, Cloud Pro text, PNG generation and
On-Device chat continuation passed. The Cloud JSON answer contained an
undeclared property. Hollis rejected it with `invalid_json_output` and
reported `schema` / `unexpected_key` without returning the answer.
This identifies the mismatch on this run. The earlier mismatch remains
unclassified.

Three separate Cloud JSON checks passed for a string, a boolean and an
integer calculation. A separate experimental build with stronger wording
about field names failed the original Cloud case again. Testing stopped
there and that wording was excluded. Every live attempt was serial, with
at least 46 seconds between calls. No case was retried on the same build.

The checks establish that Hollis can reject an incorrect object when given
an appropriate contract. A small passing sample cannot establish model
reliability. Keep exact values under independent verification.

No release or hosted mirror activation is implied by these notes.
[Earlier results](../../EVIDENCE.md) apply to the versions named there.
