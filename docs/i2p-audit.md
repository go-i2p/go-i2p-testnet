Understood. Here’s an **end-to-end implementation sequence** for building i2p-audit, from an empty Go project through the full 81-repository audit. The completed pilot is treated as validation input—not as a future phase.

| Channel | Key Action | KPI | Cost | Deadline |
|---|---|---|---|---|
| 1. Contracts & scope | Define config, finding statuses, run provenance, and the versioned manifest for all 81 repositories | Every repo has an explicit include/exclude status; output schemas agreed | Low | First |
| 2. Foundation | Create Go module, CLI, structured logging, config loading, SQLite migrations, and run IDs | CLI starts; migrations and config validation pass tests | Low | 1 |
| 3. Repository sync | Implement repeatable fetch/checkout at pinned commits; capture module and repo metadata | All 81 accounted for; fetch failures are explicit and resumable | Medium | 2 |
| 4. Spec indexing | Implement RST sectionization, provenance, `spec_map.yaml`, and invariant records | Sections retain source and line references; unmapped specs are reported | Medium | 3 |
| 5. Go indexing | Load packages under recorded Go/workspace/build settings; build import graph and chunk inventory | Package-load errors and graph gaps are visible; indexes are reproducible | High | 4 |
| 6. Deterministic checks | Run pinned tools in isolated workers; store outputs and data freshness | Each check is passed, failed, incomplete, or not run—never silently skipped | High | 5 |
| 7. Model client & schemas | Add backend adapters, request/response validation, retries, timeouts, and provenance | Invalid responses are rejected; each backend passes schema conformance tests | Medium | 6 |
| 8. Work scheduler | Implement persistent queues, bounded workers, dependency waves, cancellation, and recovery | Jobs resume safely after interruption; concurrency stays within configured limits | High | 7 |
| 9. Review & verification | Add candidate review states, evidence capture, dismissal rationale, and reviewed test proposals | “Confirmed” requires reproducible evidence and review, not model agreement | Medium–high | 8 |
| 10. Export & full run | Generate SARIF and repository reports, then execute the complete 81-repo scope | Every repo appears in the final coverage summary with a clear status | Medium–high | 9 |

## Stage details and exit criteria

**1. Contracts and scope.** Create the authoritative 81-repository manifest, including repository URL, module path, tier, status, and any exclusion reason. Define the YAML configuration, finding lifecycle (`candidate`, `needs_review`, `confirmed`, `dismissed`), and provenance fields before implementing the pipeline. Treat tiers as scheduling metadata; derive actual dependencies from package/module data.

**2. Foundation.** Establish the Go project layout and CLI subcommands: `sync`, `index`, `lint`, `run`, and `export`. Add config validation, structured logs, graceful shutdown, run IDs, SQLite migrations, and basic health/status commands. Make each command safe to rerun.

**3. Repository sync.** Fetch the manifest’s repositories into a workspace at pinned commits. Record commit SHA, fetch status, module metadata, and timestamps. Make retries resumable, and report missing or inaccessible repos instead of silently dropping them. Don’t execute repository code during sync.

**4. Spec indexing.** Build the native RST sectionizer and routing configuration. Store each section’s source file, title, line range, hash, and raw text. Keep model-extracted invariants as sourced candidates, not authoritative rules. Add tests for heading variants, literal blocks, and malformed documents.

**5. Go indexing.** Load packages using a recorded Go version, workspace/module setup, build tags, and relevant environment. Store package paths, files, test files, dependencies, and load errors. Build the import graph and work waves from that graph; report cycles or incomplete loads. Record chunk boundaries and inputs so a chunk can be reconstructed.

**6. Deterministic checks.** Add pinned tool wrappers and a common result format. Execute builds, tests, and analyzers in disposable, least-privilege workers without secrets; control network access and record any required data that was unavailable or stale. A check that could not run is `incomplete`, not `passed`.

**7. Model client and schemas.** Implement separate adapters for the configured endpoints, with immutable model/artifact IDs and server versions. Validate requests and responses locally, enforce timeouts and token limits, and preserve raw responses for review. Test each schema against each deployed backend; don’t assume that compatible APIs support identical schema features.

**8. Scheduler and analysis queues.** Add persistent work items, bounded worker pools, retries, cancellation, and crash recovery. Run surface inventory, package review, and cross-repository review as distinct queues. Include dependency and spec fingerprints in cache keys; invalidate affected downstream work when relevant inputs change.

**9. Review and verification.** Store candidate evidence, exact source locations, spec references, tool output, and model provenance. Provide a human-review path for confirm, dismiss, or request-more-evidence decisions. Generated fuzz tests remain review-required drafts until they compile and are approved; do not automatically commit generated code. A model’s agreement is not verification.

**10. Export and full run.** Implement SARIF 2.1.0 and per-repository reports with findings grouped by review status. Include commit SHAs, tool and model versions, source references, and coverage limitations. Run all 81 repositories in dependency-ordered batches sized to available resources, then export a summary accounting for every repository as audited, incomplete, failed, or intentionally excluded.

**Creative angle:** Make each finding a self-contained evidence card—code location, relevant spec passage, deterministic check output, model rationale, and review decision—so maintainers can assess it without reconstructing the run.

**Measurement tip:** Track end-to-end coverage, reproducibility, incomplete checks, candidate-to-confirmed and candidate-to-dismissed rates, elapsed time, and compute cost by repository and analysis stage. This will show whether the implementation is both comprehensive and useful.