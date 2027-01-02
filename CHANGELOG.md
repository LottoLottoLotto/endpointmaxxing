# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `emx doctor` and `emx model list` name the files and directories that a launch
  would use and that do not exist: weights passed as an engine argument, bind
  mounts of a container, paths in `vars`. `emx run` warns about them. `emx
  doctor` also lists models that no installed engine serves.
- `emx verify` compares endpoints statistically: weights, cache parity and
  equivalence of mesh replicas.
- The gateway sends an idle chat model a short greedy probe about every 15
  minutes and compares the answer with its first one. A model whose answers
  drifted is marked unhealthy, and restarted if the gateway started it and
  `gateway.restart_crashed` is on.
- Mesh routing estimates how long a request takes on each node from its live
  prefill and decode speeds.
- Cross-node KV-cache affinity in mesh routing (`gateway.cache_routing`):
  continuations of a conversation stick to the mesh node (local or peer) whose
  prefix cache holds the previous turn while it has a free slot, spilling to
  the lowest-cost node if saturated; new conversations break equal-cost ties
  by shared prefix warmth.
- Hot-reloading of user engine manifests (`engines/*.yaml`): `emx engine add`
  and manifest edits are picked up automatically by a running `emx serve`
  gateway without restart.
- `emx mesh promote`: promotes a mesh follower node to primary for keys, teams,
  prices, and aliases (merging its cached `mesh-shared.yaml` into
  `config.yaml`) for one-command control-plane failover when the primary node
  is down.
- Custom model formats, wildcard `"*"` formats, and declarative `detect:` rules
  in `emx.engine/v1` manifests (`files`, `extensions`, and optional nested
  `config` paths for HF metadata), allowing third-party engines to auto-detect
  and auto-route their own bundle/file formats without changes to `emx`.
- Native Tundra (`alesha-pro/Tundra`) builtin engine: Ampere-first CUDA serving
  of the configs its `configs/prepare.py` writes, recognized as their own
  format (`tundra-config`) apart from the Strata configs they resemble, with
  FROST3, FROST3.5 and FROST4 weights labelled as such. Benchmarks are
  published under LocalMaxxing's `tundra` engine.
- Native TensorFold (`ashhart/TensorFold`) builtin engine manifest with
  live-verified `context` and `slots` probes.
- GPU placement on AMD and Apple hardware: discrete AMD GPUs from sysfs (in
  HIP's order, passed as `HIP_VISIBLE_DEVICES` to vLLM, SGLang and llama.cpp),
  the unified pool of an AMD APU (Strix Halo and others: VRAM carve-out plus
  GTT, capped by `ttm.pages_limit`), of an NVIDIA GB10 (whose `nvidia-smi`
  reports no memory total, so placement saw 0 MiB before) and of Apple
  silicon (the GPU's wired limit). Per-process AMD memory comes from DRM
  fdinfo, so eviction knows what each instance holds. `emx doctor` shows the
  vendor and how each pool was worked out. Adapted from
  [WS Model Proxy](https://github.com/FlyCockpit/ws-model-proxy) by
  Christopher Kapic (FlyCockpit LLC), MIT; see `NOTICE`.
- `emx detect` finds OpenAI-compatible servers already running on this
  machine's loopback ports (vLLM, SGLang, llama.cpp, Ollama, LM Studio, TGI)
  and `emx detect --add` adds them as **endpoints**: the gateway lists their
  models in `/v1/models` and routes requests for them there, and never
  starts, stops or evicts them. `emx endpoint add|list|rm` manages endpoints
  by hand, including ones on other machines (`endpoints:` in `config.yaml`).
  Detection adapted from
  [WS Model Proxy](https://github.com/FlyCockpit/ws-model-proxy) by
  Christopher Kapic (FlyCockpit LLC), MIT; see `NOTICE`.
- Cache-aware routing between a model's replicas (`gateway.cache_routing`,
  on by default): a conversation's next turn goes back to the replica whose
  prefix cache holds it, instead of round-robin; when that replica is busy
  the request waits for it up to the time recomputing the conversation
  elsewhere would take (at the measured prompt speed, at most 30 s), then
  goes to the least loaded replica. New conversations go to the least loaded
  replica. Responses say what happened in `X-Emx-Cache-Route`, and
  `emx_cache_route_total` counts it. Design follows
  [WS Model Proxy](https://github.com/FlyCockpit/ws-model-proxy) by
  Christopher Kapic (FlyCockpit LLC); see `NOTICE`.

### Changed

- The model's prompt speed (used by cache isolation to hold answers back, and
  now by cache routing) is measured from when the request is sent to the
  engine, not from when it arrived, so time spent queued no longer makes the
  engine look slower.
- `emx.weights` counts tt-metal `.tensorbin` files as weight files, so the
  fingerprint of a TT-native release covers its converted tensors and a
  LocalMaxxing listing serving one can be verified with them. A model directory
  holding `.tensorbin` files reports a new weights id: run `lmx rent publish`
  again for listings that serve one.

### Fixed

- With `gateway.cache_isolation`, answers to long prompts were held back many
  times too long (20 s for a 6,600-token prompt an engine reads in 0.6 s): the
  prompt speed was learned from short prompts, whose time is mostly start-up,
  and from answers that had themselves been held. Prompt times are now measured
  per prompt length, and when the engine answers.
- Configured endpoints that stop answering back off for another TTL and
  deduplicate concurrent `/v1/models` refreshes instead of stalling every
  request; `soleModel` also includes configured endpoints.
- Local health probes (`probeClient`) and endpoint model probes no longer use
  `HTTP_PROXY` or follow redirects.
- Cache-aware routing atomically reserves the freed slot in `waitSlot`,
  `cache_isolation` bounds buffered response memory at 32 MiB, `/v1/models`
  only reloads config when files changed on disk, and `TokensPerDay`
  rejections no longer consume RPM slots.

## [0.3.6] - 2026-11-28

### Added

- `hyperflare` engine: NVIDIA's [Hyperflare](https://github.com/NVIDIA/hyperflare-inference)
  `flare` runtime for SM120/SM121 GPUs. Its models are prepared runtime cores,
  a new `flare-core` format: a packed `.safetensors` file or a core directory,
  recognized by the format their safetensors headers declare (`flare`,
  `flare-snapshot`, `flare-payload`). A core directory with symlinked files
  (the Hugging Face cache's layout) is refused when added, since Flare does
  not load one; download it with `--local-dir`. Unmodified cores from Hugging
  Face can be verified on LocalMaxxing (packed cores in the Hugging Face cache
  report their origin; others take `origin:` or `lmx rent publish --source`).
  The engine's API key reaches `flare` through a pipe (`--api-key-file`),
  never a file or the command line.

### Changed

- `emx.weights` fingerprints files up to 1 TiB (was 100 GiB): a packed
  Hyperflare core is one file of the whole model.
- A lone `.safetensors` file that is not a Hyperflare core is refused with a
  pointer to its checkpoint directory instead of "unrecognized model file".

## [0.3.5] - 2026-11-27

### Fixed

- Under `gateway.cache_isolation`, a streamed answer's headers are sent at
  once; only its first byte is held. The headers waited with the first byte,
  so a long prompt left clients and proxies with no response at all until the
  prompt was read, and those that drop a silent request (Cloudflare after
  100 seconds, the LocalMaxxing relay after 120) cut it off. Stream headers
  reveal nothing to hold back: engines send them on accepting a request, cached
  prompt or not. A JSON answer's headers still come with the answer.

## [0.3.4] - 2026-11-19

### Fixed

- Usage records of Anthropic-style answers (`/v1/messages`) count the whole
  prompt: their `input_tokens` leaves out `cache_read_input_tokens` and
  `cache_creation_input_tokens`, so a prompt-cache hit was recorded as a
  1-token prompt and costs, budgets and cache isolation undercounted it.

## [0.3.3] - 2026-11-18

### Security

- Under `gateway.cache_isolation`, llama.cpp's `timings` (`prompt_n`,
  `cache_n`, `prompt_ms`, ...), `prompt_progress` and `tokens_cached` no longer
  reach clients, in JSON answers and stream chunks: they showed prompt-cache
  hits on other clients' prompts that the lowered cached-token counts hide.
  The `return_progress` and `timings_per_token` request options are dropped.
  Anthropic-style usage (`input_tokens` without cache reads) gets what is
  taken off `cache_read_input_tokens` added to `input_tokens`.

## [0.3.2] - 2026-11-18

### Added

- `/v1/models` entries (aliases too) carry `emx.weights`: the sha256 of each
  weight file and the git SHA-1 of each small file (what Hugging Face reports
  for them), an `id` that is equal for every copy of the same weights whatever
  the file names, and the `origin` repo and commit for a source in the Hugging
  Face cache. The gateway hashes in the background (`status: hashing` until
  done) and keeps the hashes in `weights.json` in the state directory, so a
  restart does not hash again.
- `origin: <org>/<name>[@<revision>]` on a model in `models.yaml` names the
  Hugging Face repo of files downloaded outside its cache.

## [0.3.1] - 2026-11-16

### Added

- Under `gateway.cache_isolation`, a prompt prefix that
  `gateway.cache_share_after` different clients sent (default 5) counts as
  everyone's cache: common system prompts are fast and cheap for all again,
  while a prefix one client sent stays its own.
- Clients that trust each other share their cache: a key with
  `--cache-shared`, or a group a delegating key names in
  `X-Emx-Cache-Group` (`lmx rent host --shared-cache <listing>`).

### Fixed

- Alias entries in `/v1/models` now carry `emx.cache_isolation`.

## [0.3.0] - 2026-11-16

### Added

- `gateway.cache_isolation`: clients cannot see each other's prompt-cache
  hits, with any engine. Cached-token counts in responses are lowered to
  what the client's own earlier prompts explain (the engine's count is kept
  as `cached_reported`), and answers are held back for the time computing
  the rest of the prompt takes, so another client's cache does not make
  them start sooner. See docs/gateway.md.
- Delegating keys (`emx key add --delegate`): a key that acts for clients of
  its own names them in `X-Emx-Client`; each is recorded as `sub_client`
  and is its own cache domain. Mesh calls carry it.
- The usage database moves to schema version 8 (`sub_client`,
  `cached_reported`).
- `/v1/models` shows each model's `emx price` as `emx.price` to admin and
  auditor keys, so a rental listing can be priced from it (`lmx rent
  publish`).

## [0.2.1] - 2026-11-15

### Added

- Mesh routing compares how soon each machine would answer: requests ahead
  per slot over the model's measured decode speed there, so a fast GPU is
  chosen over an idle CPU.
- A machine that answers 5xx (it could not start the model, say) is
  followed by the next machine that has the model.
- `X-Emx-Node` on an inference request names the machine to serve it.
- Management calls take `?node=NAME` to act on another machine, relayed
  with the caller's role and checked again there. New commands: `emx mesh
  status`, `ps`, `run`, `stop`, `usage` (`emx mesh` alone was the status).
- Changes to keys, teams, prices and aliases can be made through any
  machine's API; it takes them to the machine that holds them. That
  machine tells the others to copy at once instead of at their next poll.
- `entered=1` / `emx usage --entered` leaves out forwarded requests, so
  machine totals add up; `emx mesh usage` sums them.
- Admin UI: a Mesh page with each machine's status, instances and usage.

### Fixed

- A relayed management call or forwarded request to a peer that accepts
  the connection but never answers no longer waits forever: relayed calls
  stop after a minute (model starts excepted), forwarded requests after
  `gateway.upstream_header_timeout`.
- `emx service install` suggested `loginctl enable-linger` when lingering
  was already on.

- The resource sampler logged the same GPU listing error every sample on a
  machine where `nvidia-smi` is installed but has no working driver; it is
  logged once until it changes.

## [0.2.0] - 2026-11-14

### Added

- Mesh: gateways on several machines form one endpoint (`mesh` in
  `config.yaml`, [docs/mesh.md](docs/mesh.md)). A client can send any
  request to any machine. The request is served by this machine or by a peer
  that has the model ready (the least busy first), or started on one that
  can start it. `/v1/models` lists the models of every machine, with
  `emx.nodes`. Calls between machines are signed with a shared secret
  (HMAC-SHA256, 60 s window, no replays).
- One machine holds the keys, teams, prices and aliases; the others copy
  them and refuse local changes (409). Daily token quotas and team budgets
  count use on every machine.
- `emx mesh` and `GET /emx/v1/mesh` show the machines, whether they answer,
  and what each serves. `emx doctor` checks the mesh secret and warns about
  plain HTTP between machines.
- Request records have `node` (where a forwarded request was served) and
  `mesh_from` (where it came from); `emx usage --by node`. The usage
  database moves to schema version 7.

### Fixed

- Admin UI: the State column of the models page showed
  `[object HTMLSpanElement]` instead of the status of running instances.

## [0.1.5] - 2026-11-14

### Security

- An engine key registered with a model (`flags.api_key`) is no longer
  returned by `GET /emx/v1/models` (readable by auditors), `emx models --json`
  or the MCP model list; it is shown as `***`.
- `emx run --dry-run` masks keys and tokens in the plan (also ones that come
  from the model's registration or the engine's `env`); through MCP every
  environment value is masked.
- Secrets an engine prints into its own log (SGLang logs its arguments) are
  replaced in `emx logs`, in the error a client gets when a start fails, in
  event records, and in the log file once the engine has stopped.
- SGLang's API key is passed in `SGLANG_API_KEY` instead of on its command
  line.

### Fixed

- The gateway no longer restarts a model that `emx stop` (run from another
  process) stopped on purpose: it could notice the engine gone before the
  stop had finished and treat it as a crash, leaving an engine running that
  nothing tracked.

## [0.1.4] - 2026-11-14

### Added

- Strata models report their concurrency: a running Strata is asked
  (`total_slots`), and a stopped one reads the `"parallel"` setting of its
  config (one request at a time without it).

### Fixed

- A Strata model whose weight files were deleted is reported as
  `files missing` and left out of `/v1/models`; only the config file was
  checked before.

## [0.1.3] - 2026-11-14

### Added

- `/v1/models` tells clients how many requests share each model
  (`emx.concurrency`: `mode` single or shared, how many run at once, the
  engine's slots, the gateway's limit, and how many are running and queued
  now). Engine manifests say how to learn it with a `slots` block. `emx models`
  shows a PARALLEL column and the admin UI an "At once" column.

## [0.1.2] - 2026-11-14

### Added

- `/v1/models` says more about each model: whether it takes images
  (`architecture.input_modalities`), the longest reply (`limits.max_output_tokens`),
  and under `emx`: the request formats it serves, its last load time, its
  measured speed over 30 days, and the hardware it needs with whether that is
  free now. Engine manifests can say where to read image support with a
  `vision` block.

## [0.1.1] - 2026-11-14

### Added

- `/v1/models` reports each model's context window (`max_model_len` and
  `context_length`): what the running engine reports, else what the model is
  registered to start with. Engine manifests say where to read it with the new
  `context` block.
- `emx models` shows CONTEXT and STATUS columns (`--json`: `context`,
  `unavailable`); the admin UI shows the context too.

### Changed

- `/v1/models` no longer lists registered models that cannot be started (files
  missing, or no installed engine serves them) or aliases pointing at them;
  `?unavailable=1` includes them with the reason. The `emx.source_missing`
  field is replaced by `emx.unavailable`.

### Fixed

- A binary built with `go install ...@<version>` reports that version instead
  of `dev`.

## [0.1.0] - 2026-11-13

The first public release.

### Added

- Release binaries for Linux, macOS and Windows (amd64 and arm64), built and
  run on each system by the release workflow before publishing.

- Engine manifests: engines join through a YAML manifest
  ([docs/SPEC.md](docs/SPEC.md)) that declares how to find, install, launch
  and health-check them; builtin manifests for `llama.cpp`, `buun-llama-cpp`,
  `vllm`, `sglang`, `strata`, `tt-vllm` and `tt-multihost`.
- Unified flags (`--ctx`, `--gpus`, `--tp`, `--kv-cache`, `--mem-fraction`,
  ...) translated into each engine's own flags, with an error when an engine
  has no equivalent.
- Capability routing: GGUF metadata, checkpoint quantization and Strata
  configs are inspected to pick the best installed engine for a model.
- Lifecycle commands for every engine: `run`, `ensure`, `ps`, `stop`, `logs`,
  `health`, with whole-process-group shutdown and cleanup of orphaned
  workers.
- `emx serve`: one OpenAI- and Anthropic-compatible gateway
  (`/v1/chat/completions`, `/v1/completions`, `/v1/responses`,
  `/v1/messages`, `/v1/embeddings`, `/v1/rerank`) that routes by `model`,
  starts registered models on demand and fails over between replicas.
- Gateway limits and health: per-model concurrency with queueing, upstream
  timeouts, health checks, automatic restart, idle unload, model aliases and
  configuration reload without restart.
- GPU placement: memory estimates, GPU choice and least-recently-used
  eviction, with `memory`, `exclusive` and `off` modes.
- Tenstorrent support: whole-chip assignment, shared per-chip lock files,
  swapping between models, and the `tt-multihost` engine that keeps several
  models loaded on one chip group.
- API keys with `user`, `auditor` and `admin` roles, model globs, expiry,
  rotation with a grace period, disable/enable, request and token quotas with
  rate-limit headers, and output-token caps.
- Teams, prices and budgets: per-model prices, per-request cost, team token
  and cost limits, and budget alerts.
- Usage database (SQLite): requests with tokens, latency and cost, lifecycle
  events, GPU and instance memory samples, with `usage`, `requests`,
  `report`, `flagged`, `errors`, `events`, `samples` and `prune` commands and
  CSV output.
- Prompt policy and classification: local rule-based detectors, keywords and
  patterns that flag or block requests, task categories, and stable error
  kinds.
- Data protection: owner-only files, `secure_delete`, separate usage and
  audit retention, per-client erasure, and a hash-chained, self-rotating
  audit file with `emx audit verify`.
- Management API and settings API under `/emx/v1/`, a web admin UI at
  `/admin/`, alert webhooks and an admin trail of every administrative
  change.
- Agent support: JSON output, stable exit codes, `emx commands --json`
  and `emx mcp` (every command as an MCP tool).
- Operations: TLS with certificate reload and optional mutual TLS,
  Prometheus `/metrics`, `emx service` (systemd user unit),
  `emx backup` and `emx doctor`.
- `emx bench`: measures a served model and publishes results to
  LocalMaxxing through `lmx`.

### Changed

Entries marked "breaking" can break existing clients.

- Breaking: every POST, PUT, PATCH or DELETE under `/emx/v1/` with a
  body must send `Content-Type: application/json` (415 otherwise), including
  `ensure`, `stop`, `reload` and `policy/test`.
- Breaking: inference request bodies must be exactly one JSON object;
  repeated top-level fields and non-lower-case spellings of `model`,
  `messages`, `prompt`, `input`, `stream`, `stream_options`, `tools`,
  `system`, `instructions`, `query` and `documents` get 400.
- Breaking: with `gateway.stream_usage` on (default), the final usage chunk
  is always sent on streamed chat and completions, even when the client sent
  `stream_options.include_usage: false`.
- Breaking: inference request bodies are limited to `gateway.max_body_mb`
  (default 64 MiB, was 256 MiB; 413 beyond it).
- Breaking: a client's `X-Request-Id` is no longer the usage record's id.
  The gateway always generates the id and returns it as
  `X-Emx-Request-Id` and `X-Request-Id`; the client's value is stored
  as `client_request_id`, and `requests?id=` matches either.
- Breaking: instance output (`GET /emx/v1/instances`, the `ensure`
  response, `ps`, `inspect`) shows every `env` value and secret-looking
  argument values as `***`.
- Rate limits and budgets are checked before the request body is read, and
  every request of a key counts toward `rpm`, including ones refused later.
- A request without `model` is subject to the model globs and model-scoped
  policy rules of the only ready model, and the engine receives that name.
- New `gateway.max_buffered_mb` (default 1024): memory for all in-flight
  request bodies; beyond it 503 with `Retry-After: 1`. Bodies must arrive
  within 5 minutes.
- Stored `path`, `user_agent` and `client` are cut to 256 bytes, `error` to
  1024; unrouted requests with an invalid model name are recorded as model
  `invalid`; metrics count unrouted model names beyond the first 200 as
  `other`.
- At most 60 `auth_failed` (401) records are stored per minute; the rest are
  counted in the new metric `emx_auth_denials_unstored_total`. New
  gauge `emx_request_body_buffered_bytes`.
- Usage database schema version 6 (`requests.client_request_id`); older
  binaries refuse a migrated database.
- Manifest field `launch.api_key_env`; `vllm` (`VLLM_API_KEY`), `llama.cpp`
  and `buun-llama-cpp` (`LLAMA_API_KEY`) now receive the engine key in the
  environment. `emx flags --json` reports `host_only` per flag.
- `emx key rm` and `key disable` warn on stderr when no usable key is
  left.
- `emx backup --audit` also archives the audit head anchor.
- A missing model source is reported as written
  (`~/x/m.gguf: no such file or directory`).

### Security

- `emx mcp` no longer offers inputs that choose what the host runs or
  reads (`engine add`, `engine set`, engine arguments, `--var`, `--pre-arg`,
  `--trust-remote-code`, file-path flags) unless started with `--allow-host`.
  Breaking for agents that used them.
- `emx engine add` lists the commands a manifest makes emx run
  and installs it only with `--trust`. Breaking: scripts must add the flag.
- `bench run` passes the model's API key to `lmx` in `LMX_MODEL_API_KEY`
  instead of on its command line; an `lmx` without that feature is refused
  unless `--key-in-args` is given.
- Request-body memory is counted as bytes arrive and one key may hold at most
  half of `gateway.max_buffered_mb`, so idle uploads or one key cannot make
  the gateway answer 503 to everyone.
- The `tt-multihost` server accepts only `enable_thinking` and `thinking` in
  `chat_template_kwargs` (a client can no longer supply a chat template),
  requires `Content-Type: application/json` on POST, answers only when
  addressed by IP address or as localhost, and caps bodies at 64 MiB.
- `emx logs` no longer reads files outside the logs directory.
- A model file with endlessly nested metadata arrays is refused instead of
  crashing the process; names taken from model files are cut to 64 printable
  characters.
- Human-readable output shows control characters as `\xNN` instead of
  sending them to the terminal, and `--csv` output prefixes cells that a
  spreadsheet would run as formulas with an apostrophe.
- `emx backup` never removes or overwrites an existing file at `--out`.
- Tenstorrent chip locks: a symbolic link in a lock's place is not followed,
  an unreadable lock counts as held, and a chip reset holds the chip's lock.
- `audit verify` fails when the oldest lines were deleted (retention records
  what it removed in `<audit file>.first`); new `--expect-first`.
- Windows: stopping an engine whose main process already exited no longer
  reaches processes that later reused its process id.
- Release workflow: actions pinned to commits, tag names validated and passed
  through the environment.
- Open mode is decided when `serve` starts (loopback listen address or
  `--insecure`): removing the last key from any other gateway makes it
  answer 401 instead of opening it.
- Open-mode requests must be addressed to a loopback host (unless
  `--insecure`) and must not come from another origin (`Origin`,
  `Sec-Fetch-Site: cross-site`); 403 otherwise.
- Policy rules also scan tool definitions, tool-call arguments, tool results
  and rerank `query` / `documents`; a request too large to scan
  (`policy.scan_max_bytes`) is refused when a blocking rule applies
  (detector `too_large`).
- Settings API: `POST /emx/v1/models` refuses host-only flags
  (`trust_remote_code`) and `$` in `source`.
- Instance ids are validated (`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`), so
  `stop` and lookups cannot leave the instances directory.
- Engine API keys no longer appear on the command line for `vllm`,
  `llama.cpp`, `buun-llama-cpp`, `strata` and `tt-vllm`; `sglang` still
  receives `--api-key` there.
- Audit file: lines carry `seq`, the chain head is recorded in
  `<audit file>.head`, and `gateway.audit_key_file` keys the chain
  (HMAC-SHA256). `emx audit verify` detects a truncated or rewritten
  tail and gained `--key-file`, `--expect-head` and `--expect-count`.
- Webhook delivery failures are logged without the URL's path.

[Unreleased]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.6...HEAD
[0.3.6]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.5...v0.3.6
[0.3.5]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.4...v0.3.5
[0.3.4]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.1.5...v0.2.0
[0.1.5]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/LottoLottoLotto/endpointmaxxing/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/LottoLottoLotto/endpointmaxxing/releases/tag/v0.1.0
