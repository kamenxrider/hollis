# Hollis roadmap

[Getting started](getting-started.md) · [Contributor checks](../CONTRIBUTING.md) · [Release evidence](releases/unreleased.md)

## What is ready for review

Use [GitHub main](https://github.com/kamenxrider/hollis) as the development
baseline. Keep private experiments and recovery archives outside the public
source tree. A [downstream mirror](mirror.md) tracks main and release tags
once enabled. Use [published releases](releases/README.md) for installation.

| Owner | Change | Acceptance check |
| --- | --- | --- |
| Chat and storage | Preserve the future text route, require a decision for unresolved history, keep generated file details local | Restart an image-first On-Device chat. Only On-Device receives the continuation. A legacy automatic chat launches nothing until a route is chosen. |
| Runtime and API | Choose a destination before launch and report the route that answered | A failed launch never dispatches a second request. JSON Chat Completions agree with recorded calls. |
| Tool integrations | Show the effects of completed tools and disclose saved excerpts | A counting tool runs once. Quiet output and filtered JSON still flag partial results. |
| CLI and setup | Preview the requested operation and install only requested bridges | Preview makes zero inference calls and leaves configuration untouched. Local installation opens zero windows. |
| Release engineering | Verify the packaged pair and compare Go with Swift | A skipped comparison, incorrect helper or incomplete package fails qualification. |

## Next decisions

1. **Release maintainer** verifies the exact candidate on an eligible fresh Mac
   account, including first consent, restart, unattended use, upgrade and
   recovery. Keep the candidate separate from the published downloads.
2. **Repository maintainer** enables the protected mirror only after approval.
   Verify a real main update and release tag, then confirm the drift alert.
3. **Product maintainer** compares the guide and preview with five consenting
   Mac automation users. Ask each to predict destinations for first Local use,
   changed availability on resume, JSON-only Cloud and tool-assisted work.
   Record completions, errors and voluntary reuse over a week. Keep the preview
   if at least 18 of 20 predictions are correct, no remote transfer surprises
   anyone and at least three people repeat the task. Reconsider if the guide
   performs equally well.

## Conditional work

Profile batch recovery and lock contention if a user reports stalls or a
representative job misses an agreed latency target. Compare 50, 200, 500 and
1,000 items with interruption and tamper checks. Require a repeatable gain
without weaker recovery before changing the implementation.

Keep the Go CLI, Swift helper and distinct Shortcuts routes. Revisit a Swift
prototype only after measured startup or maintenance costs, or a material
platform change. Compare identical inputs, capabilities and failure behavior
before considering a migration.
