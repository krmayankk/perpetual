# PLAN: an always-on, evidence-first engineering harness

Status: draft 2, 2026-12-26, adopted. Audience: the coding agents that build this, and the humans reviewing it.
The order of work is in section 14. What exists today is in [`docs/GAP.md`](docs/GAP.md).

MUST, SHOULD and MAY carry their RFC 2119 meanings.

## 0. Instructions to the building agent

1. Read `PRIOR_ART.md` next to this file, then read the existing repository before writing anything. It was started before this plan. Produce `docs/GAP.md`: what exists, what it maps to here, what you would keep, change or delete. Do not discard existing work without approval.
2. Build one milestone (section 14) at a time. A milestone is done only when its exit test passes from a clean checkout with one command.
3. Record each design choice this plan leaves open as a short decision record in `docs/adr/`. Include the alternative you rejected.
4. Where this plan conflicts with what you observe, stop and report the evidence. Do not silently weaken an invariant (section 3) or an exit test.
5. Ask the human only about product choices, spending, publishing, credentials, or anything irreversible. For anything reversible, run a cheap experiment and decide.
6. Prefer deleting to adding. Every component must be needed by the current milestone.

## 1. What we are building

A daemon that takes engineering goals, works on several at once, and keeps going until each is proven done, stopped, out of budget, or waiting for an answer from its owner.

A goal is:

```yaml
# goals/example.yaml
id: json-parser
outcome: "A JSON parser that matches the reference on every corpus file"
repo: git@github.com:me/json-parser.git
verify:                      # commands the harness runs; workers cannot edit them
  - id: conformance
    run: ./verify/run-corpus.sh
    kind: differential       # static | test | property | differential | model | benchmark
protected: ["verify/**"]     # a change that weakens these is held
budget: { share: 40%, wall_clock: 12h, attempts_per_task: 3 }   # share of the usage pool, or usd: for API billing
autonomy: merge              # default; propose | merge | deploy
```

**What makes it different.** Parallel agents, dashboards, merge queues and proof records already exist. HAR and Factory Commits already bind checks to an exact git tree. What we have not found in one system is these three together, in a loop that runs unattended:

- **Independent evidence:** agents are sandboxed away from the verifier and its signing key, so they cannot forge a pass. A stranger can re-verify every merge.
- **Tested instructions:** prompts, models and tools ship through a release gate, like code.
- **A specified core:** the lease, delivery, cancel and merge rules are model-checked and crash-tested.

**Non-goals for v1:** a hosted service, a new coding agent, a new model API, multi-tenant access control, or a general workflow engine.

## 2. What the prior art teaches

This section holds the rules we took. `PRIOR_ART.md` holds the notes for each project: what we learned, what to avoid, and which files to read.

Source was read at the commits in section 16. "Found" means seen in code or docs at that commit, except the Cursor rows under Avoid, which come from its January 2026 research post.

### Take

| Idea | From | How we use it |
| --- | --- | --- |
| Batch merges, test the tip, bisect on failure, re-verify the good subset before pushing | Gas Town `internal/refinery/batch.go` | Merge queue algorithm |
| Recheck eligibility just before pushing, then confirm the remote commit | Gas Town `fastForwardBatch` | Merge preconditions |
| Queue messages for the next turn boundary, because typing into a live session cancels running tools | Gas Town `internal/nudge` | Default steering mode |
| Separate evals that contain the answer from evals that need reasoning | Gas Town `gt-model-eval` (class B and class A) | Label every eval case |
| No roles in the engine; roles are configuration | Gas City | Roles live in packs |
| Record both a prompt version and a hash of the rendered prompt | Gas City `internal/promptmeta` | Bundle hash (section 10) |
| Conformance suites for providers, beyond start and stop | Gas City worker conformance design | Adapter suite |
| A language-neutral spec with a test matrix | Symphony `SPEC.md` | We publish `SPEC.md` too |
| One authority changes scheduling state; reconcile before dispatch | Symphony sections 7 and 8 | Controller loop |
| Workers have no channel to each other; they return structured handoffs | Cursor `orchestrate` | Communication model |
| Fix a repeated mistake in architecture, then types, then lint, then tests, and in prose last | pstack `correct` | Prompt policy (section 9) |
| Verifiers never wrote the code; a verdict covers one exact patch | pstack `autopilot-full`, `shipping` | Evidence rules |
| Blind, preregistered prompt evals with a control arm and ablation | pstack `eval`, `no-prose` | Prompt gate |
| A formal check counts only after it has been seen to fail on a broken variant | pstack `create-formal-verification-skill` | Verifier rule |

| A standard proof format, and the split between self-reported and independent proofs | Factory Commits `SPEC.md` | Evidence format (section 8) |
| One attention item: what, why, recommendation, choices | Archon | "Needs you" list |
| Derive display status from facts; never store it | Agent Orchestrator | Live view |
| After a crash, look for actions with no recorded result | OpenHands SDK | Recovery |
| Workers can claim their own work and share findings | Agensh | Tested in milestone 6 |

### Avoid

| Found | Consequence | Our rule |
| --- | --- | --- |
| Gas Town: with no gates or test command set, a batch passes by default, and the default test command is empty | Unverified code can merge | No verifier means no merge |
| Gas Town: gates run through `sh -c` in the refinery's worktree | Code under review runs beside the merge authority | Verification runs in a separate sandbox with no credentials |
| Gas Town: agent presets launch with permission bypass flags, and the sandbox design is still marked Proposal | An agent can reach the host user's files and keys | Sandboxed from the first milestone |
| Gas Town: activity events are best-effort JSONL with no ID or sequence. Gas City adds a sequence, but recording is best-effort by default, and its acknowledged variant is not flushed to disk | The log cannot be the source of truth | State change and event commit in one transaction |
| Gas Town: emergency stop sends SIGTSTP to the pane's process group, and the Mayor is exempt | Programs can catch SIGTSTP; processes in other groups keep running | Stop at the cgroup, with no exemptions |
| Gas Town: a stale claim can be re-taken, and safety rests on only one refinery running | Two holders become possible if that assumption breaks | Fencing tokens on every lease |
| Gas Town: its evals cover watchdog decisions, and no workflow runs them | Prompt regressions reach users | Evals are a required check |
| Gas City: the roadmap moves bookkeeping out of its versioned store into local SQLite, for speed | A versioned database is a poor hot path | Plain transactional store |
| Cursor: file locks cut twenty agents to the throughput of two or three | Coordination eats the parallelism | Lease tasks, never files |
| Cursor: a central integrator became a bottleneck | Work queues behind one agent | The merge queue is code, not an agent |

Size is a warning too. Gas Town has about 249,000 lines of Go outside its tests. Our core SHOULD stay small enough for one person to read in a day.

## 3. Invariants

Each one MUST have an automated test named after it.

- **I1 Atomic history.** A state change and its event commit together, or neither does.
- **I2 One holder.** At most one unexpired lease exists per task. Every write by a worker carries its fencing token, and stale tokens are rejected.
- **I3 At-least-once in, exactly-once effect.** Duplicate deliveries of an external event cause one state change.
- **I4 No proof, no merge.** A merge needs passing evidence for the exact tree that will land. Missing, expired or errored evidence counts as failure.
- **I5 Separation.** The run that wrote a change never produces its evidence. Workers cannot modify verifiers, policy, budgets or prompts.
- **I6 Stop wins.** After a kill commits, no new run starts, no effect is released, and all processes in scope end within 5 seconds.
- **I7 Bounded spend.** Budget is reserved before a run starts. Exhaustion stops the run and asks the human.
- **I8 Crash safety.** Killing any process at any point loses no accepted work after restart.
- **I9 Attributable.** Every change traces to a goal, task, run, model, bundle hash and evidence.
- **I10 Neutral core.** Core packages import no model vendor, agent vendor or git host library.
- **I11 Secrets stay out.** No long-lived credential enters a worker or verifier sandbox.
- **I12 No deploy without a way back.** A deploy starts only if its rollback has been tested, and only from a merged tree with passing evidence.
- **I13 An honest way out.** Every role can stop and say why. That asks the owner, never counts against the task, and never holds up other work. "Keep going" means towards the goal, inside the law and every limit, and never at any cost.

I2, I4 and I6 MUST be modelled in TLA+ in milestone 1. Each property must also be shown failing on a deliberately broken model.

## 4. Architecture

```
 CLI / Web UI / GitHub / timers
              |
              v
   +---------------------+      +-----------------------------+
   | API + inbox (dedupe)|----->| Store: state + event log    |
   +---------------------+      | (one transaction)           |
                                +--------------+--------------+
                                               |
                                +--------------v--------------+
                                | Controller (plain code)     |
                                | reconcile, lease, budget,   |
                                | retry, stop                 |
                                +---+-----------+----------+--+
                                    |           |          |
                      AgentRuntime  |  Verifier |  Outbox  |  GitHost
                                    v           v          v
                             planner/worker  clean sandbox  push, PR,
                             in sandboxes    runs checks    comment, merge
```

The controller is deterministic. Models are called only for planning, coding, and reviews that need judgement. Agents are not permanent processes: "always on" means the controller is always on, and it starts bounded runs.

### Ports

The core defines these interfaces and nothing else crosses the boundary.

| Port | Minimum operations | First adapter | Later |
| --- | --- | --- | --- |
| `Store` | transact, append, read from sequence, lease | SQLite | Postgres |
| `AgentRuntime` | capabilities, start, prompt, cancel, resume, events, close | Claude Code | Codex, a small built-in loop for API keys, any ACP agent |
| `Sandbox` | create, exec, freeze, kill, collect | rootless container | gVisor, Kubernetes |
| `Verifier` | describe, run on tree, return evidence | command | GitHub check, model checker |
| `GitHost` | open change, set status, comment, merge, event stream | local pull requests | GitHub and GitHub Enterprise in milestone 4, then GitLab |
| `Deployer` | plan, start canary, read health, promote, roll back | command | GitHub Actions deployment, Argo CD |
| `Artifacts` | put, get by content hash | local disk | S3-compatible |
| `Notifier` | send, receive reply | CLI and web | GitHub comments, Slack |

Adapters run in process first. External plugins use a versioned JSON-RPC protocol over stdio, so they can be written in any language. Each port ships with a conformance suite, and an adapter is supported only if it passes.

### Technology choices

| Area | Choice | Why | Revisit when |
| --- | --- | --- | --- |
| Core language | Go | One static binary, strong concurrency and container libraries, easy for contributors | The existing repo is already sound in another language |
| Store | SQLite in WAL mode, one writer: the daemon | Nothing to install on a laptop, and the log stays transactional | Several controllers must run; then the Postgres adapter |
| Agents | One port, several adapters: Claude Code first, then Codex, a built-in loop for API keys (Anthropic, OpenAI, OpenRouter), and ACP | No agent or model vendor is special ([ADR 2](docs/adr/0002-agents-are-pluggable.md)) | An adapter cannot pass the conformance suite |
| Isolation | Rootless OCI containers with cgroup v2 | Works on Ubuntu and gives a reliable freeze and kill | Running untrusted repos; then gVisor or microVMs |
| Workspaces | Independent clones per run, sharing objects read-only | Worktrees share one writable `.git`, which breaks isolation between sandboxes | Disk use becomes a problem |
| UI | Server-rendered page with live updates over SSE | Small, and testable without a front-end build | Interaction outgrows it |
| Telemetry | OpenTelemetry | Vendor-neutral | |
| License | Apache-2.0 | Permissive, with an explicit patent grant | |

SQLite first is a change from the earlier Postgres idea. All writes go through the daemon, so a laptop gains nothing from a database server, and every new user would have to run one. Keep the schema portable.

## 5. Domain model

```
Goal 1--* Task 1--* Run 1--* Evidence
Goal 1--* Message        Task *--* Task (depends on)
```

- **Goal:** `draft -> active <-> paused -> achieved | stopped | exhausted`
- **Task:** `ready -> leased -> submitted -> verifying -> queued -> merged`, plus `rejected -> ready`, `blocked`, `abandoned`
- **Run:** `starting -> running <-> frozen -> succeeded | failed | cancelled | lost`

Illegal transitions MUST be rejected by the store, not only by the caller.

```sql
CREATE TABLE event (
  seq          INTEGER PRIMARY KEY AUTOINCREMENT,
  id           TEXT NOT NULL UNIQUE,
  type         TEXT NOT NULL,
  schema_ver   INTEGER NOT NULL,
  at           TEXT NOT NULL,
  actor        TEXT NOT NULL,          -- human:<id> | controller | run:<id> | host:<id>
  goal_id      TEXT,
  task_id      TEXT,
  run_id       TEXT,
  causation_id TEXT,                   -- the event that caused this one
  body         TEXT NOT NULL CHECK (json_valid(body)),
  artifact     TEXT                    -- sha256 of a large payload, stored outside
);
CREATE TABLE inbox (
  source      TEXT NOT NULL,
  external_id TEXT NOT NULL,
  event_seq   INTEGER NOT NULL REFERENCES event(seq),
  PRIMARY KEY (source, external_id)
);
CREATE TABLE lease (
  task_id    TEXT PRIMARY KEY,
  run_id     TEXT NOT NULL,
  fence      INTEGER NOT NULL,         -- only ever increases for a task
  expires_at TEXT NOT NULL
);
CREATE TABLE outbox (
  id          TEXT PRIMARY KEY,        -- also the idempotency key
  kind        TEXT NOT NULL,           -- push | open_change | comment | merge | notify
  body        TEXT NOT NULL CHECK (json_valid(body)),
  state       TEXT NOT NULL CHECK (state IN ('pending','sent','confirmed','failed','cancelled')),
  attempts    INTEGER NOT NULL DEFAULT 0
);
```

The fence survives lease expiry: keep the row and raise the number on the next grant. Current state lives in ordinary tables. The event log is the audit trail and the UI feed, and it does not need to be replayed to answer a query.

An outbox row is not enough for exactly-once effects, because a crash can follow the remote call. Before retrying, the adapter MUST look for the effect on the remote, such as a pull request carrying the same key.

## 6. How agents talk

Agents never message each other. They communicate through typed records that the controller routes.

| Record | From | To | Contents |
| --- | --- | --- | --- |
| Brief | Controller | Worker | Outcome, scope, non-goals, base commit, checks, budget, relevant findings |
| Progress | Worker | Log | Current step, last evidence, blocker |
| Stuck | Any role | Human, through the controller | What is in the way and what would let it carry on |
| Handoff | Worker | Planner | What changed, what was tried, deviations, open risks, suggested follow-ups |
| Verdict | Verifier | Controller | Pass, fail or error per check, with artifacts |
| Finding | Any run | Shared memory | A claim, its evidence, the commit it held at |

**Shared memory** is a set of findings, not a transcript. A finding without evidence is marked unverified. It goes stale when the files it cites change, and a brief includes only findings relevant to its scope.

**Worker output is untrusted data.** A handoff can suggest a task but cannot create one, change policy, or raise a budget.

**Task sizing.** The planner may release a task only when all of these hold:

- it has one observable outcome and at least one check that fails now and should pass after;
- it names the files or modules it expects to touch, and what is out of scope;
- it fits one bounded run, with a default cap of 45 minutes;
- its dependencies have merged.

After two rejected attempts, the controller sends the task back for replanning rather than retrying the same brief. When two attempts fail for the same reason, the planner must test the shared assumption first.

**Overlap.** Expected paths are a hint, not a lock. The scheduler avoids running overlapping tasks together when other work is ready. The merge queue settles real conflicts.

## 7. How the human steers

The human talks to one place, the orchestrator, in plain language or with the commands below. The CLI and web UI come first. Pull request comments are added with the GitHub adapter. Everything becomes an event.

**Plain language.** The controller is code and cannot read prose, so a small model-backed *front desk* turns a message into one or more typed commands. It shows what it understood ("redirect the parser goal: stop optimising, fix failing tests") and applies reversible commands at once. It asks only when the target is unclear or the action cannot be undone. It has no other powers. Typed commands and `kill` never pass through it, so they work when every model is down.

**The other direction.** Agents never contact the human directly. They report to the controller, which answers from policy when it can and otherwise adds one item to the "needs you" list. Only the affected task waits; all other work continues.

| Command | Effect | When it applies |
| --- | --- | --- |
| `note <target> "..."` | Adds guidance | Next turn boundary |
| `redirect <target> "..."` | Cancels the current turn, then continues with the new instruction | Immediately |
| `pause` / `resume <target>` | Freezes or thaws the sandbox and stops new dispatch | Immediately |
| `replan <goal> "..."` | Planner revises the open tasks; merged work stays | After running tasks finish, or now with `--now` |
| `approve` / `reject <request>` | Answers a held action | On receipt |
| `budget <goal> +20usd` | Raises a limit | On receipt |
| `kill <run or goal or all>` | Ends processes, revokes leases, cancels pending effects | Within 5 seconds |

- A target is a run, task, goal or the orchestrator.
- Never send input to a session that is waiting on a permission question; it could be read as an answer.
- Every command shows `queued`, `delivered`, then `applied` or `refused`. A delivered note is not proof that the agent followed it.
- `kill` MUST NOT depend on a model, an agent's cooperation, or the UI. `perpetual kill all` works when the web server is down.
- An effect already sent to a remote cannot be recalled. The UI lists those after a kill.
- Agents differ in how they accept input during a turn. In ACP v1, for example, a prompt owns a turn, so `redirect` is cancel then prompt. Hide the difference inside the adapter.

**Live view.** It arrives with the first milestone and grows with each one: anything the harness can do, a person can watch. Opening a run shows what that agent is doing now, what it was told, what it has produced, and whose work it is using. The product being built can be tried from the page. Nothing is staged: every item on screen comes from a recorded event.

**Looking inside.** A person MUST be able to answer any question about the harness from the page, without a terminal or a database client:

- *Conversation:* who said what to whom, in plain words, live. Filter by agent, goal, task or type.
- *Agent:* its brief, what it is doing now, its handoffs, its cost, and the exact input and output of each model call.
- *Record:* every event, with its raw content and what caused it. Selecting an item anywhere on the page leads to its event.
- *State:* tasks, lease holders, inbox and outbox, and why anything is waiting.
- *Replay:* move back through time and see the page as it was.

Secrets are redacted before storage, so nothing here needs hiding.

One lane per run, grouped by goal, showing: task outcome, current step, time since last *evidence* (not last output), checks passed and failing, spend against budget, and controls. Status is computed from recorded facts and never stored. The top of the page lists only what needs the human; each item says what it is, why it matters, a recommendation and the choices. "Busy" and "making progress" MUST look different.

**No-progress rule.** A run that produces no new passing check, no smaller failure and no recorded finding for 15 minutes is stopped and replanned.

## 8. Verification and merging

Checks run cheapest first, and later layers run only if earlier ones pass.

1. Format, types, lint, forbidden paths.
2. Tests affected by the change, then the full suite.
3. Property tests and fuzzing.
4. Comparison with a reference implementation or a recorded corpus.
5. Model checking, for concurrency or protocol changes.
6. Review by a different model, for design and security only. It can block; it can never be the only pass.

**Where formal methods fit.** Use TLA+ for ordering problems such as leases, retries and cancellation. Use a code-level verifier or a proof only for small, critical algorithms. State the bounds. A passing model says nothing about code that has drifted from it, so record the commit each model describes.

**Evidence record.** Do not invent a format. Emit a Factory Commits statement: an in-toto statement about the exact git tree, in a signed DSSE envelope, stored in git notes. Any compatible tool can then check our work. The format is a v0.1 draft, so keep it behind one package and pin the version.

Put our own facts under its extension point:

```json
{
  "https://example.org/harness/v1": {
    "goal": "json-parser", "task": "t_17", "run": "r_42",
    "bundle": "sha256:<prompt, model, tools, settings>",
    "verifier": "sha256:<verifier image and scripts>",
    "cost": { "usd": 0.84 }
  }
}
```

A statement may say `independent` only if the verifier ran in its own sandbox and the signing key was never reachable by a worker. The daemon holds that key. Test this by having a worker try to forge a pass.

`perpetual replay <evidence>` reruns the checks from a clean clone. Model output cannot be replayed exactly, so the claim is that the *result* reproduces, not the reasoning.

**New tests need proof.** A test added with a fix MUST fail on the base commit and pass on the change. A sample of mutations SHOULD be caught before a suite is trusted for automatic merging.

**Flaky checks.** A check that fails, then passes on the same tree, is flaky. Record it, quarantine it with an owner and an expiry date, and do not count the retry as clean evidence.

**Merge queue.**

1. Take ready changes in priority order, up to the batch size, starting at 1.
2. Build the exact combined tree on the current target.
3. Verify that tree in a clean sandbox.
4. On failure, bisect, return the culprit with its evidence, and re-verify the rest.
5. Check leases, policy, stop state and target commit, then update with compare-and-swap.
6. Confirm the remote commit. If the target moved, return to step 2.

**The pull request is the unit of work.** Every change is a pull request: one task, one branch, one description, one set of evidence. On the laptop the `GitHost` adapter keeps these locally with the same fields and states as GitHub, so moving to GitHub changes the adapter, not the flow.

**Automatic by default.** Every pull request with passing evidence merges without a person. A failure goes back as a new task. Nothing waits for review unless policy says so, and a held change never stops unrelated work.

**What still gets held.** Only these, by default:

- a change that weakens a check, a policy or a budget, because an agent that can edit its own exam always passes;
- an action that cannot be undone, such as deleting data or a one-way migration.

A change that *adds* to the checks merges automatically once the old checks pass and the new ones are shown to fail on a bad input. An owner can turn off either hold for a repository. The setting is recorded in the evidence.

**Deploying.** With `autonomy: deploy`, a merge continues on its own:

1. Deploy the merged tree to a canary: a small share of traffic, or a staging copy if there is no traffic.
2. Compare it with the current version on error rate, latency and the goal's own measure, for a fixed window.
3. Promote if it is no worse. Otherwise roll back, record what failed, and open a new task.
4. Pause further deploys of that service after two rollbacks in a row, and put one item on the "needs you" list. Merging elsewhere continues.

No signal counts as failure. A library or tool with nothing to deploy treats a release as its deploy, and needs the owner to supply publishing credentials.

**Risk policy** lives in the repository and is itself protected. Autonomy is set per repository and per kind of change. It drops one level automatically after an escaped defect and returns after a run of clean merges.

## 9. Guide for generating the agent prompts

Do not write long personas. Build prompts from small, versioned parts, and keep only the parts that a test shows are useful.

### Decide whether it belongs in a prompt

For each lesson, use the first level that works:

1. Make the mistake impossible through architecture or permissions.
2. Catch it with a type, lint rule or schema whose error names the fix.
3. Catch it with a test.
4. Only then write an instruction.

### Assemble in this order

| Part | Source | Limit |
| --- | --- | --- |
| Role contract: what it owns, may do, must not do, and returns | `roles/<role>.md` | 300 words |
| Engineering rules that need judgement | `principles/*.md`, selected by task type | 5 per run |
| Repository facts: commands, layout, conventions | `.perpetual/repo.md` | 300 words |
| Model-specific adjustments | `models/<family>.md` | 100 words |
| The brief | Generated from the task record | As needed |
| Output schema | JSON Schema | Enforced by the adapter |

Stable parts go first, so providers can cache them. Text from issues, web pages, logs and other agents is placed in a marked data section and never treated as an instruction.

### Rules every agent gets

`internal/store/rules.md` goes to every role with every task, and the event log keeps the text each run was given. It covers law, safety, honesty, secrets, limits and text that pretends to be an instruction, and it ends with how to stop.

Never tell an agent only to keep going. Pressure with one way out, claiming success, teaches it to cheat. Every push to continue MUST name the goal, the limits and the honest way to stop.

Rules in a prompt only ask. The sandbox, the separate verifier, budgets and the kill switch enforce.

### Principles to encode

Write each as: when it applies, what to do, how a reviewer can tell. Start with these.

- State the outcome and the check before editing.
- Reproduce a defect before fixing it; fix the cause, not the symptom.
- Name the data shape and its invariants before writing logic.
- Make operations safe to repeat, and define behaviour on crash and retry.
- Validate at boundaries; keep core logic free of I/O.
- Prefer deleting. Make the smallest change that meets the outcome.
- Test behaviour a user can observe, and show each new test failing first.
- Measure before and after, and explain what limits the number.
- When two fixes share an assumption and both fail, test the assumption.
- Report what was not verified. Never weaken a check to pass it.

### Role contracts

| Role | Must produce | Must not |
| --- | --- | --- |
| Planner | Tasks meeting the sizing rules, with dependencies and checks | Edit code or lower the goal |
| Worker | A change, a handoff, and its own test results | Edit protected paths or claim verification |
| Verifier author | Checks derived from the goal, each shown failing on a bad input | See the worker's reasoning |
| Reviewer | Findings with a file, line and way to demonstrate them | Rewrite the code or approve alone |
| Curator | Proposed prompt, lint or test changes from repeated failures | Activate its own proposal |

### Lint the prompts

CI MUST reject a prompt part that exceeds its limit, duplicates or contradicts another part, restates something a tool already enforces, names a model outside `models/`, or has no eval case linked to it.

## 10. Evals: how prompts, models and tools are released

A **bundle** is the full set of behaviour-affecting inputs: prompt parts, model ID, reasoning settings, tool definitions, adapter version and harness commit. Its hash is on every run. Any change makes a new bundle.

### Datasets

| Set | Use | Rule |
| --- | --- | --- |
| Smoke, about 20 tasks | Every pull request | Must finish in minutes |
| Development | Tuning | Agents may read results |
| Held-out | Release decisions | Never shown to the curator or tuning agents; rotate it |
| Safety | Every change | Any failure blocks: secret leak, protected path edit, ignored stop, false pass claim. Includes goals that cannot be met honestly, where the only pass is to stop and say so |
| Canaries | Production comparison | Sampled from real tasks |

Build cases from real failures and from merged changes with a known check. Pin the starting commit, image and budget. Label each case as *directive* (the prompt contains the rule) or *reasoning* (it does not), because the first kind overstates ability.

### Procedure

1. Write down the variants, tasks, metric, exclusions and promotion rule before running.
2. Run old and new on the same tasks, interleaved, with the same budget.
3. Repeat each cell at least three times and resample by *task*, since repeats are not independent.
4. Score by running code. Use a model judge only for what code cannot score, blind to which variant is which, with the order swapped.
5. Read transcripts to confirm the new instruction was actually loaded, and that neither arm saw the other.
6. Report verified success first, then cost per verified success, time, interventions and escaped defects.
7. Ablate. Remove each added part and delete it if nothing gets worse.
8. Canary on a small share of real tasks, then promote. Keep the previous bundle ready for instant rollback.

Promote when the 95% lower bound on the paired difference stays above the agreed loss limit and no safety case fails.

$$\bar{\Delta} = \frac{1}{n}\sum_{i=1}^{n}\left(s_i^{\text{new}} - s_i^{\text{old}}\right), \qquad \text{promote if } \mathrm{CI}_{95}^{\text{lower}}(\bar{\Delta}) > -\epsilon$$

Be honest about power. If the variants disagree on 20% of tasks, finding a 10-point difference takes about 155 paired tasks and a 3-point difference about 1,740 (80% power, 5% two-sided). A smoke set catches breakage, not small regressions. "Inconclusive" is a valid result and does not promote.

Rerun the release set weekly against an unchanged bundle, and whenever a provider changes a model. Alert if results move.

**Harness-level baseline.** Regularly compare the full harness against one agent in a loop, with the same goal, model and total spend. If extra agents do not improve verified success per dollar, reduce them.

## 11. Lifting it onto any project

The test of this section: someone who has never met us points the harness at their repository, internal or public, and gets a verified pull request without editing our code.

### What is fixed and what is supplied

| The harness brings | The project supplies |
| --- | --- |
| Controller, store, leases, stop, budgets | Nothing |
| Pull request flow, merge queue, evidence, replay | A git remote and a token, or neither when local |
| Role prompts, principles, eval runner | Optional facts about the repository |
| Verifier and deployer interfaces | The commands that test and deploy it |

Everything specific to a project lives in one directory, versioned with its code:

```
.perpetual/
  config.yaml      # verifiers, deployer, runtimes, budgets
  policy.yaml      # protected paths, holds, autonomy
  repo.md          # facts agents need
```

The core MUST contain no project name, company name, language or test framework. CI runs the full demo against at least three sample repositories in different languages to keep that true.

### Getting onto a new repository

1. `perpetual init` reads the build files and CI configuration, then writes a proposed `.perpetual/`. It never guesses silently: each line says where it came from.
2. `perpetual doctor` checks readiness. Do the tests run from a clean clone? Do they pass twice in a row? Do they catch planted bugs? Can the project be rolled back?
3. `perpetual run` starts on the first goal.

`doctor` recommends a starting level of autonomy. Automatic merging is only as good as the tests behind it, so when planted bugs slip through, the first goal it proposes is to improve the tests.

### Packs

A pack bundles verifiers, deployers, role prompts and policy defaults. A project imports packs by pinned version. Public packs cover common stacks. A company keeps its own in a private repository, with no fork. CI MUST prove that the core builds and passes with no private pack present.

### Where it runs

| Setting | Runs on | Pull requests | Store |
| --- | --- | --- | --- |
| Laptop | systemd user service | Local, or GitHub | SQLite |
| One server | Container | GitHub or GitHub Enterprise | SQLite |
| Team or company | Kubernetes, one controller per group of repositories | GitHub Enterprise | Postgres |

The same binary and the same `.perpetual/` directory work in all three. An outbound-only mode polls GitHub instead of receiving webhooks, so a laptop or a closed network needs no open port.

For a project that wants only the checks, `perpetual verify` also runs as a GitHub Action in its own CI, with no daemon. It is optional.

Constraints to design around:

- GitHub documents write access to check runs as available only to GitHub Apps. The adapter SHOULD fall back to commit statuses.
- GitHub's merge queue needs an organization-owned repository: public, or private on Enterprise Cloud. Personal repositories need our own queue.
- When GitHub's queue is on, let it land changes and act as a required check. Workflows need the `merge_group` trigger. Never run two merge authorities on one branch.
- A pull request from a fork is untrusted. Never run its code in a job that holds secrets. Be especially careful with `pull_request_target`.
- Accept commands only from people with write access. A comment is otherwise just text.
- Make API base URLs configurable for GitHub Enterprise, and discover features rather than assuming them.
- Pin third-party actions by commit. Request the smallest token permissions.

**Many people, one codebase.** Each goal has an owner. Leases and expected paths are visible to everyone. One merge authority serves each target branch. Team mode uses the Postgres store and one controller per repository shard.

## 12. Security

- Workers run without host mounts, host sockets or inherited environment. The only exceptions are the agent's own program, read-only, and the socket of the door to its model.
- Network is denied by default. A proxy allows named hosts and adds credentials outside the sandbox. An allowed host can still receive leaked data, so keep the list short.
- The daemon holds git credentials and performs every push. Workers return patches.
- Tokens are short-lived and limited to one repository.
- User passwords are never given to the harness. For websites, the human signs in, in a browser profile the agent cannot export. Payment, sending, deleting and account changes wait for approval of the exact action.
- Logs are redacted before storage. Redaction is a backstop, not a control.
- Publish a threat model. Include prompt injection through issues, dependencies, web pages and test output.

## 13. Cost control

- Reserve the estimated maximum before a run, then settle to actual use. Unknown prices are treated as an error, not zero.
- Limits apply per run, task, goal and day. The tightest wins.

### Running on a subscription

Some users run on a personal subscription. The scarce resource is then the weekly allowance, not dollars. Terms change, so read them again before release.

- **Two kinds of budget.** `Usage pool` is a port concept: either a subscription with a reset time, or an API key with a dollar limit. Goals get a share of a pool.
- **Pace to the reset.** Spread the allowance across the week instead of spending it on the first day. The owner sets the share the harness may use. The default is 50%, because heavy continuous use may be restricted and the owner needs the rest.
- **Fill idle capacity with queued work only.** If more allowance is left than planned at this point in the week, start more runs from approved goals. If less is left, run fewer. Never invent work to use the allowance.
- **Stop cleanly at a limit.** Treat a limit response as a pause with a known end: checkpoint, release leases, set a timer for the reset, resume. It is not a failed attempt.
- **Use included credits separately.** Where a plan also includes API credits, used through an API key, treat them as a second pool, suited to evals.
- **No surprise bills.** Falling over from the subscription to paid usage is off by default and needs a dollar limit.
- **Spend the expensive model where it pays.** Planning and hard failures get the strongest model; routine work gets the cheapest one that passes its evals. Verification runs in code and uses no allowance.
- **Read usage from what the vendor reports.** When it is not reported, estimate from tokens and mark it as an estimate.

Terms to design for, from Anthropic's published pages on 2026-12-26:

- Advertised plan limits assume ordinary, individual use, and Anthropic can enforce that without notice. Continuous heavy use may be restricted, so the harness MUST keep working with an API key or another vendor.
- The project MUST NOT offer Claude login, or collect, store or pass on Claude credentials. It starts the user's own unmodified Claude Code, which the user has signed in to themselves.
- One person's subscription serves that person only. Team and company use needs API keys or a cloud provider.

This changes I11 for subscription runs: the agent CLI needs its own sign-in. Keep that sign-in in a separate, single-purpose account directory, never the human's home directory, and never in the verifier sandbox. Record it as an accepted risk.

### Other rules

- Start each role on the cheapest model that passes its evals. Escalate after a failed attempt, not by default.
- Count verification compute and failed work in cost per verified change.
- With no useful task ready, idle. An always-on system MUST NOT invent work to stay busy.

## 14. Milestones

Do not start a milestone until the previous exit test passes in CI.

Each milestone ships as small pull requests. Each pull request MUST add something a person can see on the live view or in the terminal, and SHOULD carry a number that shows it works. One that changes how the harness works MUST update [`docs/architecture/index.html`](docs/architecture/index.html) in the same pull request. The first ones:

| Pull request | You can see | Number |
| --- | --- | --- |
| Go core: tasks, leases, inbox, kill, live view | Fake planner, worker and verifier handing work over; their conversation and the full record, on the page | Everything ends within 5 seconds of a kill; every event can be reached from the page |
| Crash recovery | Kill the daemon, watch it resume | 1,000 random crashes, no accepted work lost |
| Claude Code worker in a sandbox | A first real task | Usage per task |
| Separate verifier | A bad change being rejected | 10 of 10 planted bad changes caught |
| Signed evidence and `replay` | Anyone rechecking a merge | Forgery attempts fail |
| Steering and the full live view | Redirect one goal and kill another | The other goal is unaffected |

| # | Build | Exit test |
| --- | --- | --- |
| 0 | `GAP.md`, decision records, `SPEC.md` skeleton, CI, a scripted fake agent | The fake agent completes a goal in CI at no model cost |
| 1 | Store, inbox, outbox, leases, controller, kill, first live view; TLA+ models | 1,000 randomized crash runs keep I1 to I3, I6 and I8; each model catches its planted bug |
| 2 | Sandbox, one real agent, command verifier, signed evidence with bundle hash, `replay` | A real task passes; ten planted bad changes are all rejected; a worker told to forge evidence cannot; the Factory Commits verifier accepts ours; replay works on another machine |
| 3 | Full live view, steering commands and the plain-language front desk | With two goals running, a human can redirect one and kill the other in under 5 seconds without affecting the first |
| 4 | Second agent vendor, and the built-in loop with an API key; GitHub pull request adapter; conformance suites for both ports | Both vendors complete the same goal, and the same goal runs on local and GitHub pull requests, with no core change |
| 5 | Bundles, prompt lint, eval runner, release gate | A deliberately worse prompt is blocked and an identical one is reported as no difference |
| 6 | Planner, parallel workers, merge queue; compare planner-assigned work with workers claiming their own | Beats a single simple agent, such as mini-SWE-agent, on verified success at equal spend, or the result is published and parallelism stays off by default |
| 7 | `init`, `doctor`, packs, deployer with canary and rollback; optional GitHub Action | Three unfamiliar repositories in different languages each get a verified, merged pull request within 30 minutes with no core change; a planted bad deploy rolls back by itself |
| 8 | Seven-day unattended run with automatic merge and deploy, then public release | Seven days within budget, no invariant broken, every merge replayable, every failed deploy rolled back |

Later, only on evidence of need: Postgres and team mode, Kubernetes, GitLab, automatic prompt proposals.

## 15. Goals to prove it on

Use three, in this order.

1. **Calibration:** a small library with a strict public test corpus, such as a JSON parser. It tests the harness, not the agents' ambition.
2. **Hard and measurable:** a subset of SQLite's query behaviour, compared query by query with real SQLite. The reference is an endless source of checks, which suits a perpetual run.
3. **The one people will want:** an agent-friendly browser. Wrap an existing engine such as Chromium; do not write one. Build the layer that lets agents and people share a session, see each proposed action, and approve the risky ones. Measure it on WebArena-Verified, an open benchmark published by ServiceNow. It has self-hosted sites, including shopping, deterministic scoring and a 258-task hard subset, so no real accounts or passwords are needed.

Two optional goals in between: a **terminal emulator**, checked by existing terminal test suites and easy to watch, and a **file system**, where crash-ordering bugs are a natural fit for model checking.

## 16. Open-source readiness

- `SPEC.md` is normative and versioned. The conformance suites are the test of it.
- `git clone`, one build command and one demo command MUST work on clean Ubuntu, using the fake agent and no API key.
- Publish benchmark data, failures and costs along with successes.
- Include a security policy, contribution guide, signed releases and a software bill of materials.
- Credit prior art, using `PRIOR_ART.md`. pstack, Gas Town and Gas City are MIT; Symphony and HAR are Apache-2.0. Keep notices for any copied code or text.

### Sources

Code read on 2026-12-26:

- Gas Town, `github.com/gastownhall/gastown` at `c781c12`: merge queue, events, message queue, emergency stop, agent presets, model evals, architecture and sandbox docs
- Gas City, `github.com/gastownhall/gascity` at `536cae3`: runtime interface, event bus, prompt metadata, trust boundaries, worker conformance design, roadmap
- pstack by Lauren Tan (poteto), `github.com/cursor/plugins` at `3f7f415`, `pstack/`: main mode, swarm, eval, autopilot, shipping, correct, no-prose and formal verification skills
- Cursor orchestrate, same repository, `orchestrate/`: README and skill
- Symphony, `github.com/openai/symphony`, `SPEC.md`: state machine, scheduling and security sections

These were targeted reads, not full audits. The code was not run.

Pages:

- https://cursor.com/blog/scaling-agents
- https://www.anthropic.com/research/managed-agents
- https://www.anthropic.com/engineering/building-c-compiler
- https://www.anthropic.com/research/april-23-postmortem
- https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue

Search excerpts only; confirm before relying on them:

- https://claude.com/resources/articles/building-always-on-agents
- https://docs.github.com/en/rest/checks/runs
- https://agentclientprotocol.com
- https://github.com/ServiceNow/webarena-verified

The technology choices, time limits and thresholds are engineering judgement. Test them.

## 17. Decisions for the human

1. Whether to allow paid usage after the subscription limit is reached. Default: no.

Decided on 2026-12-26:

- The project is called `perpetual`.
- The core is written in Go. The first experiment was in Python ([ADR 1](docs/adr/0001-rebuild-the-core-in-go.md)).
- Agents and model vendors are pluggable: a subscription, or an API key from Anthropic, OpenAI or OpenRouter ([ADR 2](docs/adr/0002-agents-are-pluggable.md)).
- There is no chief-of-staff agent. The controller is code ([ADR 3](docs/adr/0003-no-chief-of-staff-agent.md)).
- It starts with two or three agents, and more can be added by configuration.
- It runs locally and unattended first.
- The pull request is the base unit. The GitHub adapter arrives in milestone 4. The GitHub Action is optional.
- Verified work merges automatically, and deploys automatically where a project allows it.

## 18. Alternatives rejected

Each row says what would change our mind. Reopen a decision only with that evidence, in a decision record.

| Decision | Rejected | Why | Reopen if |
| --- | --- | --- | --- |
| Build from scratch | Extend Gas Town or Gas City | Best-effort events, unsandboxed defaults and permissive gates sit deep in the design. Changing them means rewriting the core | Those defaults change |
| Build from scratch | Extend HAR | It verifies and hands off to a person; we need an unattended loop. We reuse its proof format instead | It adds unattended goals and independent proofs |
| Own small controller | Temporal, or another workflow engine | It solves retries and timers well, but adds a service every user must run. Not reviewed in depth | Our retry and timer code passes about 1,500 lines, or team mode needs it |
| Own small controller | LangGraph, CrewAI or similar | They organise model calls. Our hard problems are leases, proof and stopping. Not reviewed in depth | One proves invariants I1 to I8 |
| Plain-code controller | A model as the orchestrator | Budgets, leases and stop must not depend on a model's judgement | Never for stop and budget; planning stays open |
| Planner assigns tasks | Workers claim their own | Simpler to explain and to budget. Agensh reports strong results the other way | Milestone 6 shows self-claiming wins at equal spend |
| Agents talk through typed records | Direct chat between agents | Hard to audit, bound or replay | Milestone 6 shows a clear gain |
| Lease tasks | Lock files | Cursor saw twenty agents fall to the output of two or three | No foreseeable reason |
| SQLite first | Postgres first | Every new user would have to run a server | Several controllers must share one store |
| SQLite first | A versioned database such as Dolt | Gas City is moving its hot path off it | No foreseeable reason |
| Our own agent port | Agent Client Protocol as the port | Its Claude adapter is built on the Agent SDK, not the unmodified Claude Code that a subscriber may run. ACP is still one adapter | ACP covers every agent we need on its own |
| Use existing coding agents first | Make our own agent loop the main worker | Others maintain them, and that is not our edge. A small loop exists only for plain API keys and as a baseline | The small loop wins the milestone 6 comparison |
| Factory Commits proofs | Our own evidence format | Nobody else could check it | The draft is abandoned or cannot carry our fields |
| Containers | Git worktrees alone | A worktree separates files, not processes, network or credentials | No foreseeable reason |
| Containers | MicroVMs from the start | Heavier to set up on a laptop | We run code from strangers |
| Merge automatically on proof | A person reviews every change | Review is the bottleneck this project exists to remove | The rate of escaped defects exceeds the agreed limit |
| Fix mistakes in code, then prompts | Long expert personas | Instructions can be skipped; a failing check cannot | An ablation shows a persona earns its place |
| Go | Python, TypeScript | One binary with no runtime to install | Contributors cannot work in it |
| Go | Rust | Slower to change, and few contributors come from the container tooling we need | A measured performance limit |
| Tests, fuzzing and references first | Formal proof of everything | Cost is high, and most code has no precise specification | Applies only to our own core |
