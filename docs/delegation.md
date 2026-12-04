# Delegation — task workers, orchestrator, draft-verify

The common thread: **the main conversation's context is the scarcest
resource**. Heavy work happens in isolated child loops; only a final
report re-enters the chat. Files: `internal/agent/agent_tool.go`,
`builtin.go`, `orchestrator.go`, `draftverify.go`.

## The `task` tool

**What.** The model delegates a self-contained subtask to a fresh worker
loop with its own context and a restricted tool registry; only the
worker's final report returns.

**Schema.** `{"prompt": "...", "expect"?: "...", "agent"?: "...",
"advise"?: bool}` — a bare `{"prompt": ...}` is valid and gets the
`general` worker (full tool set minus delegation). `expect` is folded
into the briefing ("your final report must contain: ..."). Other builtin
kinds: `advisor` (read-only), `explore`, `plan`, `review`, `code` — each
with a short system prompt and a tool allowlist (builtin.go).

**Hard limits.**
- **Depth 1, structurally.** `restrictedRegistry` strips
  `task`/`send_message`/`task_stop` from every worker registry, including
  the inherit-everything case — a worker can never spawn a worker, no
  matter what a spec says.
- **No step cap.** A worker runs until its task is done, it is stopped, or
  the loop detectors find it is not progressing (the same call with the same
  arguments and result, the same error, no file change over a relative
  window; `loop_window.go`, `loop_reflect.go`). A suspected loop does not
  stop the worker: it is paused (`paused_loop`, "paused - possible loop, the
  coordinator is checking") with its context, and its report gives the
  coordinator the evidence (what repeated, last actions, files changed, its
  progress file). That report starts an automatic turn; the coordinator
  resumes it with guidance or as is, stops it, or reports to the user. An
  automatic turn may resume it at most 2 times per task.
- **Optional budgets, off by default**: `task_max_steps` (steps of one run),
  `task_max_minutes` (time of one run), `task_max_tokens` (tokens; a resume
  grants a new budget). Reaching one pauses the worker (`paused`, "paused -
  budget"), not a failure; an automatic turn may continue it (at most 2 times
  per pause). Only an internal backstop of 10,000 steps per run remains,
  treated like a budget; normal work never reaches it.
- **Long turns** do not overflow the context: when one running turn no
  longer fits, its oldest steps are summarized (the task message and the
  newest steps stay verbatim; `running_turn_compact.go`).
- **Timeout**: `TimeoutPerStep × MaxSteps` (30 s/step default), additionally
  bounded by cancellation of the parent task.

**Inheritance.** A worker inherits the coordinator's thin-tools flag,
stable-toolset flag and sandbox root, so it is exactly as cache-friendly
and small-model-reliable as the main session. Its cold prefill is the
accepted cost of isolation. If `preflight_repo` is on, the repo-state
block rides the worker's briefing (see performance.md) — a cold context
benefits from it most.

**Why.** The coordinator's history stays lean: the tail cost of carrying
`task` is ~28 tokens/turn, while the worker's whole exploration happens
off-chat. Live-confirmed on qwen3.5-9b (worker does real multi-tool work,
report returns, commit 0009f8f).

## Delegation policy (`orchestrator`, default AUTO)

The setting has three distinct states:

- unset / `auto`: the normal coordinator keeps its full tools and delegates
  only when useful;
- `true` / `on`: hard orchestration restricts the parent to delegation and
  read-only lookup tools;
- `false` / `off`: worker tools are physically absent, so delegation cannot
  occur.

**What.** The HARD delegation switch. The main loop's registry is
physically restricted to delegation + read-only lookup
(`orchestratorTools`: task, send_message, task_stop, tool_search,
read_lines, read_context, list_dir, recall, ask_user, goal, remember).
Every mutating/executing tool is absent — `Registry.Execute` on one
returns "unknown tool". Workers keep the full base registry.

**Why hard, not prompted.** Coordinator mode is a prompt-only nudge that
leaves every tool reachable via tool_search; a model under pressure will
"just quickly edit it itself". The registry makes the boundary a fact,
not a request. The payoff is context economics: heavy tool traffic
happens in workers, and the orchestrator's schema-core is *lighter* than
the normal thin-core (it drops ctx_execute and edit_line — the heaviest
schemas). Measured in the 2026-07-04 live test: main-conversation context
per turn dropped ~41%, and the model delegated spontaneously.

**Why new-session only.** Swapping the tool list mid-session would change
the serialized `tools` block at the front of the prompt and break the KV
prefix. `/orchestrator auto|on|off` persists to config.toml and takes effect
on the next launch.

**When to enable.** Use ON for long sessions where the chat is the control
plane and the work has many delegable chunks. AUTO is the general-purpose
default. Use OFF only when no background/child worker may be created.

## Background workers and automatic wake-up (`background_wake`, default `each`)

`task{"async":true}` starts a worker in the background and returns its ID at
once. Since 1.0.35 the coordinator's turn no longer blocks until such workers
finish: it ends normally, the user can keep talking, and every finished (or
failed / stopped) worker report is queued to the conversation as a
task-notification message.

- **Idle conversation:** after a short debounce (`background_wake_debounce_ms`,
  default 1.5 s, so close completions share one turn) an **automatic turn**
  starts. No user message is added; the reports are already in history and a
  request-only line tells the model the turn is an automated event, not user
  input. The TUI prints `[automatic turn — not your message]`, the GUI shows
  the same marker on the live turn in every window.
- **Busy conversation:** the running turn receives reports at its next tool
  boundary or before its final answer; a report that arrives too late wakes
  the conversation right after that turn.
- **Policy:** `background_wake = "each" | "all" | "off"`. `all` waits until no
  background worker of the conversation runs. `off` never wakes; reports wait
  for the next message and the old in-turn wait is kept.
- **Loop guard:** at most `background_wake_max_auto` (default 20) consecutive
  automatic turns **without progress** (no worker started or resumed, no file
  change, command or goal update); a turn with progress resets the count, so a
  coordinator that keeps refilling a worker pool is never held. At the limit
  the reports are held (TUI line; GUI banner "Automatic wake-up paused" with a
  **Resume** button, also `POST /api/background/resume`) until you resume or
  write again. Settings → Modes: "Automatic wake-ups without progress".
- **Goal across wake-ups:** every automatic turn repeats the user's latest
  instructions (up to 3 messages, 500 characters each, request-only) and asks
  the coordinator to keep pursuing them, next to the persisted goal state.
- **Compact reports:** a long report is stored in full and enters the context
  as a bounded preview with a `read_output` handle, so small local models
  (e.g. 32k context) are not flooded; the model fetches the rest on demand.
- **Indicators:** TUI header `N in background`; GUI composer badge per
  conversation (sync frame `background_agents`, replayed in snapshots).

Workers are independent of the main turn: they run on their own context
(cancelled only by `task_stop`, the worker's Stop control in the GUI, its own
limits, or app shutdown). Stopping/interrupting the main turn or sending a new
message does not stop or pause them. In the GUI a finished run hands its loop
to a per-conversation pump, so worker progress and completions of an earlier
turn keep reaching every window (`background_event` frames) while a newer turn
runs. Cloud workers stream truly in parallel; a single local server slot (LM
Studio, llama.cpp with one slot) may serialize requests on the server side —
SuperCli does not pause them, they simply queue at the backend. 429 retry/backoff
applies to each request on its own: a worker waiting out a rate limit never
holds the chat turn or other workers (only an explicit shared
`requests_per_minute` budget can delay the next request to that endpoint).

## Resumable workers and liveness

Every worker's own conversation (briefing, tool calls and results, reports),
identity and status are saved per conversation in the session store
(`session_workers`) after creation and after every run. `send_message` to a
worker that is not in memory — stopped, failed, interrupted, evicted, or from
before an app restart — restores it from that transcript under the same id and
appends the follow-up as a new turn; no context is lost and no new task is
needed. New workers never reuse a saved id.

A saved worker that claims to be running but has no live runner in this
process (app closed or crashed) is reconciled to **interrupted** with a reason:
when the conversation's next turn starts (the coordinator receives an
interruption notice with the way to resume it) and whenever the GUI polls
worker status (`/api/workers?session=…`). GUI cards therefore never stay
"status unconfirmed": a card whose runner is missing twice in a row, or whose
run was superseded by a finished newer run, becomes interrupted. Stopped,
failed and interrupted cards show **Resume**, which asks the coordinator to
continue that worker with `send_message`.

## Long runs: watchdog, automatic resume, waiting and disk

- **No-progress watchdog** (`worker_idle_minutes`, default 30): a worker run
  is stopped only after that long with no model reply, no finished tool call
  and no output or CPU from a command it runs. A long build that prints or
  computes keeps going. `worker_max_hours` (default 24) is the absolute cap.
- **Automatic resume** (`auto_resume_workers`, off by default): in a
  conversation where the user granted it (they ask the coordinator, which
  calls `worker_auto_resume` in that user turn; the worker panel shows the
  grant and revokes it), automatic turns may resume workers stopped by a
  usage limit, network error, the watchdog, a restart or a transient provider
  error, at most `auto_resume_per_day` (3) times per worker per day. Never a
  worker the user stopped. Each resume is a chat notice.
- **Workers that ended with an error** (without the grant): an automatic
  turn is told, for each failed or interrupted worker, why it ended and how
  many automatic resumes it has left today. A cut stream or connection
  (HTTP/2 `INTERNAL_ERROR`, GOAWAY, reset, EOF), a lost network, a 5xx or
  overload, and a login that could not be renewed offline are external, not
  failures of the task; the cause is classified from the typed error when the
  run ends and from the saved error text after a restart. The coordinator
  decides whether to resume; the only rule is a cap against loops,
  `auto_resume_failed_per_day` (default 2) automatic resumes per worker per
  day. A worker the user stopped is never restarted by an automatic turn.
- **No network during a token refresh** (Claude, ChatGPT, rotation): a
  transient failure, not a rejected login. The account stays signed in and in
  the rotation, the error says "no network connection", a model call waits
  for the network and continues, statistics retry after 5 s, 10 s, … (up to a
  minute), and the account's refresh button always makes a new request on a
  fresh connection. A rejected refresh token says "sign in again".
- **Waiting**: wait for a command with `process_session wait` or let a
  background command's notification arrive. Three steps in a row that only
  sleep (`sleep`, `Start-Sleep`, `time.sleep`) get a loop warning.
- **Benchmarks**: once per change, not repeatedly.
- **Disk**: `dir_size` measures a folder natively (biggest subfolders and
  files, partial results on timeout). When the drive is tight, delete build
  caches (`zig-out`, `.zig-cache` and similar) after a successful test. Each
  worker report's summary ends with a disk line: free space on the workspace
  drive and what the run used.
- Background commands keep their output tail when they fail or time out;
  their `bgcmd-…` handles stay unique across app restarts.

## Model-per-task (`task_model`, default empty)

**What.** Workers run on a different model/host than the coordinator.
Two forms: `"model-id"` (same transport, different model) or
`"providerName/model-id"` (a named `[[providers]]` entry — different
host/key).

**How.** `AgentTool.WorkerProvider` + a lazy one-time `WorkerPing`
(GET /v1/models, 5 s) on the *first* delegation, never at startup. An
unreachable worker backend downgrades all delegation to the
coordinator's provider with a single warning line — never a hard error.
Host-specific gates (cache_prompt etc.) are decided per instance from
the *worker's* base URL, so a local worker behind a cloud coordinator
(or vice versa) gets the right hints. Telemetry appends `model=...` to
the worker summary only when it differs from the coordinator, keeping
the single-model output byte-identical.

**Live (2026-07-06):** coordinator Qwen3.5-9B on :8089, worker
Ministral-3-3B on :8091 — delegated worker made exactly one completion
on :8091, report returned; with the knob unset, zero requests hit :8091.

## Draft-verify ladder (`draft_verify`, default OFF)

**What.** For delegated work that changes files: the (small, cheap)
worker DRAFTS → an objective sieve runs for free → the (big) coordinator
model issues a verdict **on the diff and the sieve evidence, never on the
worker's narration**.

```text
task ──► worker drafts (task_model)          [small model, cheap]
              │
              ▼
        sieve: verify_commands in sandbox     [0 LLM tokens]
        (first non-zero exit = RED evidence)
              │
              ▼
        verdict: big model sees prompt+expect
        + git diff + sieve output             [1 short turn]
              │
     ┌────────┼──────────────┐
   ACCEPT   REVISE          TAKEOVER / broken verdict
   return   instruction+RED   hand back draft+diff+evidence
   draft    back to worker,   to the coordinator to finish
            ≤ max_rounds      itself (safe fallback)
```

**Why verdict-on-diff, not on-report.** The live test that shaped this
(2026-07-06, scenario 2): a worker was given a repo with a planted bug
and a failing test; the worker *correctly narrated* the situation but
changed nothing — a confident report over a red tree. The sieve
(`go test ./...`, exit 1) caught it at zero token cost, and the verdict
model said TAKEOVER despite the worker's confident text, because it stood
on the failing test, not the narration. Small models routinely report
success at failure; evidence-bound verdicts are the fix.

**Bounded rounds.** `draft_verify_max_rounds` (default 2) caps REVISE
ping-pong; past the limit the best draft is handed back annotated. A
verdict that fails to parse falls back to TAKEOVER — a broken verdict can
never auto-accept a draft.

**When it pays off** (and why it is OFF by default): (a) the drafter is
much cheaper than the verdict model (small `task_model`), (b) an
objective sieve exists (build/test commands) so junk is rejected before
the big model spends anything, (c) the task is mechanically verifiable.
No sieve + drafter ≈ verdict model = the asymmetry disappears. The
`draft-verify:` telemetry line (outcome · rounds · draft/verify token
split · red sieves) exists to measure this case-by-case.

## Second opinion (`advise: true`)

**What.** `task` with `advise:true` routes to the read-only `advisor`
worker: search+read tools only, one concise recommendation, zero side
effects, never enters the draft-verify ladder (nothing to verify — no
diff). Runs on `task_model` when set, so a "which of these two designs?"
question can go to another model for one cheap turn.

**Why not an N-model council.** A council multiplies cost N× per
question and mostly produces agreement noise; one deliberately-requested
dissenting opinion on a *specific decision* is the useful unit. (A
separate `/council` command exists for the times you really want the
roster.) Live: advisor answered a design question in 1 step / ~500
tokens, sentinel file untouched (read-only asserted by test).

## Reliable continuation and live worker view

A retained worker's `send_message` invocation uses the current parent tool-call
ID and question channel. Its progress belongs to the new continuation card;
earlier reports stay intact, with a link back to the previous delegation.
Parallel workers of the same agent type are matched by call ID.

The GUI shows a compact, collapsible worker overview above the composer:
stable Worker 1/2/... labels, current tool/activity, and running/done/error states.
Click a worker to open its latest card. The TUI keeps a bounded worker panel
above the input; very small terminals use the transcript and `/workers`.
Both views use existing events, with no additional model calls or polling.

Independent `send_message` calls share the task parallelism policy; two calls
to the same worker remain ordered. Local/cloud defaults are based on the
resolved worker backend. Explicit `task_parallel` settings still apply.
Worker tool search/invocation uses the child's own restricted registry, with
stable tool ordering. Thin workers always receive discovery and dispatch tools,
even when a specialized role's functional allowlist omits them. These gateways
can reach only that worker's allowed tools. Only the last assistant report
returns to the coordinator, without intermediate commentary or reasoning.
Long structured reports use the existing bounded output preview to preserve a
heading outline alongside beginning/end excerpts. The full report and tool
observations remain accessible through `read_output`; omission markers make
clear that heading titles do not replace the detailed evidence.

For a separate `task_model`, CLI/TUI and GUI resolve the tool protocol, stable
schema setting and catalog placement from the worker's actual model/backend.
A failed CLI worker probe falls back to both the coordinator's provider and its
tool/context settings. Existing `small_full_tools`, `stable_toolset` and catalog
overrides still apply; a resumed worker keeps its established profile.

General workers with tool discovery inherit common and already-visible schemas,
while optional tools remain registered and are exposed on demand. Registries
without discovery retain their complete visible set. This avoids sending every
optional tool schema to a native-tool worker just because it was delegated.

Code workers also keep document/archive schemas and process_session available
on demand in native mode. Their tool_search is rebuilt against the child
allowlist; ordinary code tools stay ready immediately. Thin workers retain
these capabilities in the compact catalog, and Word tasks retain automatic
Word-tool activation. The code role can start and await managed processes;
read-only roles still cannot execute commands.

Continuing an in-memory worker retains its earlier tool calls and results in
the model context. Inheriting search_history does not make the worker's own
transcript retrievable: that tool may search only the parent/global store.
Completed tool envelopes are omitted only with a configured session writer,
history search, and no pending/lost transcript writes. Context-budget pruning
and compaction still bound long conversations; no extra prompt or model call
is added. When budget-driven pruning removes an older large-result preview,
its existing read_output reference survives in the marker; the retained result
can be inspected without repeating the original operation, subject to the
existing bounded retention. Regression tests reproduce the lost evidence in both thin and native
tool modes and verify that the existing conversation prefix survives resume.

Concurrent user questions are queued in TUI and presented separately in the
GUI. Answer, cancellation, and expiry close only the matching question.
Question delivery itself is bounded by its timeout.

Regression coverage: `go test ./...` includes worker continuation across two
web runs, isolated tool discovery, sequential/parallel continuations, concurrent
questions, Unicode layouts, and scroll preservation. Run
`go run ./scripts/ui-checks -case delegation-ui` to check real browser cards,
worker overview, continuation links, and narrow layout with an existing
Chrome/Chromium installation.
Browser profile and screenshots stay under `.tmp/delegation-ui`.

These changes do not add model instructions, change OpenCode Zen's special
transport/tool gate, or move application data out of its portable directory.


Within a mixed tool-call response, adjacent independent delegations retain the
same backend parallelism policy as an all-delegation response. A following read
waits for those workers to finish. Two messages to the same worker split groups,
so its continuation cannot race its earlier instruction; completed results stay
in the original call order. This adds no automatic worker creation.


Failed delegations keep their worker ID/status and a bounded, explicitly partial
report in the coordinator-visible error. Full report/evidence retrieval remains
available. A retained failed worker can be continued with `send_message`; stopped,
canceled and exhausted-budget cases do not receive retry guidance. Creating a
worker activates continuation for the stable dispatcher, and fresh GUI parent
loops restore it while workers remain in memory. No helper inference or automatic
restart is performed; worker retention and tool restrictions still apply.
See [recovery regressions](evals/2026-09-25-worker-recovery.md).
