# Prior art: what we learned from each project

Reviewed 2026-12-26. Companion to `PLAN.md`. Sorted by project, so you can look up where an idea came from.

**Depth** says how far to trust an entry. *Code*: selected source files read. *Docs*: README, spec or architecture docs from the repository. *Page*: a web page or paper only. Nothing was run. Claims about performance are the projects' own.

Update rule: when you study a project again, change its entry, its commit and the date. When an idea is adopted or dropped, update the plan section named in brackets.

## Closest to what we are building

### Gas Town · Code · `gastownhall/gastown@c781c12` · MIT
- **Learned:** batch merges, test the tip, bisect failures, retest the survivors [8]. Queue messages for the next turn boundary, because typing into a live session cancels tools [7]. Separate evals that contain the answer from those that need reasoning [10].
- **Avoid:** a batch passes when no gate is configured. Gates run beside the merge authority. Agents start with permission checks bypassed. Activity events can be lost. Emergency stop uses a signal programs can catch, and exempts the Mayor.
- **Look at:** `internal/refinery/batch.go`, `internal/nudge/queue.go`, `internal/estop/estop.go`, `gt-model-eval/`

### Gas City · Code and docs · `gastownhall/gascity@536cae3` · MIT
- **Learned:** the engine knows no roles; roles are configuration [4]. Record a prompt version and a hash of the rendered prompt [10]. Providers need behaviour tests, not only start and stop [4]. Treat task text and PR text as untrusted data [12].
- **Avoid:** a versioned database on the hot path; they are moving bookkeeping to SQLite. Event recording is best-effort by default.
- **Look at:** `internal/promptmeta/`, `engdocs/design/worker-conformance.md`, `docs/reference/trust-boundaries.md`

### HAR and Factory Commits · Docs · `os-factory/har@4546f29`, `os-factory/factory-commits@00100b1` · Apache-2.0, spec CC-BY-4.0
- **Why it matters:** the nearest rival on evidence. It binds checks to the exact git tree and records the proof in git, using in-toto and DSSE.
- **Learned:** use a standard proof format rather than our own [8]. A proof made where the agent runs is only *self-reported*; an *independent* one needs the run and the signing key out of the agent's reach.
- **Where it stops:** HAR verifies and hands off to a person. Its docs say agents do not ship. The spec's stronger merge-gate level is a draft extension, and its v0.1 text says it does not prevent an agent from forging a self-reported proof.
- **Useful result:** in its own test on 35 pull requests, every HAR run was verified, but tasks solved were 19 against 17 for the plain agent, which it calls noise. Verification gives trust, not a smarter agent.
- **Look at:** `factory-commits/SPEC.md`, sections 4 and 11, and `extensions/merge-gate.md`

### Archon · Docs · `coleam00/Archon@4b8f349` · MIT
- **Learned:** process as a versioned graph where code decides when a loop is done. A request for the human is one item: what it is, why it matters, a recommendation, and choices [7]. SQLite by default with Postgres optional, which supports our store choice [4].
- **Where it stops:** workflows are written in advance. Ours are planned from a goal.
- **Look at:** `README.md`, `packages/docs-web/src/content/docs/reference/sdlc-workflows.md`

### Agent Orchestrator · Docs · `OrchestratorInc/agent-orchestrator@ee7b832` · Apache-2.0
- **Learned:** never store a display status; derive it from facts each time [7]. Never send input to a session that is waiting on a permission question [7]. CI failures and review comments go back to the run that owns the branch [11]. Its docs report that ACP v1 cannot list all of an agent's background jobs, so only the sandbox can reliably stop everything [7].
- **Look at:** `docs/architecture.md`

## Challenges our design

### Agensh · Docs and paper · `microsoft/Agensh@b1b4a11` · MIT
- **Why it matters:** no central orchestrator. Agents claim work, share findings, verify and merge as peers. The published results are strong: on five hard tasks the mean pass rate rose from 19.3% with one agent to 28.8% with 128, in equal wall-clock time. Version 1.5 reports that 16 agents also beat one agent at equal agent-hours.
- **Conflict:** Cursor reported that equal peers failed. The difference may be coordination: Cursor's agents used locks in a shared file, while Agensh uses a git server, chat and shared findings.
- **What we do:** keep a plain-code controller for leases, budgets and stop, which is not the bottleneck they describe. Do not assume a *model* must plan everything. Milestone 6 tests planner-assigned work against workers claiming their own [14].
- **Look at:** `README.md`, `REPRODUCE.md`, arXiv 2609.26781

### mini-SWE-agent · Docs · `SWE-agent/mini-swe-agent@eea7bc9` · MIT
- **Why it matters:** a coding agent in a single short file, using only a shell, that claims over 74% on SWE-bench Verified. It is the best argument against complexity.
- **What we do:** use it as the simple baseline in milestone 6. If we cannot beat it per dollar, we have not earned the extra parts.

## Engineering discipline and prompts

### pstack by Lauren Tan (poteto) · Code · `cursor/plugins@3f7f415`, `pstack/` · MIT
- **Learned:** fix repeated mistakes in architecture, then types, lint, tests, and prose last [9]. Test prompts blind, with a control and ablation [10]. Verifiers never wrote the code, and a verdict covers one patch [8]. A check counts only after you have seen it fail [8].
- **Where it stops:** it guides agents through instructions. It has no daemon, store or enforced policy, so an agent can skip a step.
- **Look at:** in `skills/`: `poteto-mode/playbooks/eval.md`, `correct/`, `no-prose/`, `create-formal-verification-skill/`

### Cursor orchestrate · Docs · same repository, `orchestrate/` · MIT
- **Learned:** planners publish tasks and do not code. Workers never talk to each other; they return structured handoffs [6].

### Symphony · Docs · `openai/symphony`, `SPEC.md` · Apache-2.0
- **Learned:** publish a language-neutral spec with a test matrix [16]. One authority owns scheduling state, and it reconciles before it dispatches [4].
- **Avoid:** it needs no durable database, so exact scheduler state is lost on restart.

### Meta-Harness and HarnessLens · Docs and papers · `stanford-iris-lab/meta-harness@2e14c54` · MIT
- **Learned:** an agent can improve a harness when it can read raw traces and scores, not only summaries. Accept an edit only with attributable gain and confirmation on fresh tasks [10].
- **What we do:** keep raw traces from day one. Automatic self-improvement comes after the release gate works.

## Runtimes and extension models

### OpenHands SDK · Docs · `OpenHands/software-agent-sdk@4e59909` · MIT
- **Learned:** after a crash, look for actions with no recorded result; those are the ones that may have half happened [5].
- **Look at:** `scripts/event_sourcing_benchmarks/README.md`, `openhands-sdk/openhands/sdk/security/`

### DeepSeek Harness · Docs · `deepseek-ai/deepseek-harness@a27af8b2` · MIT
- **Learned:** separate durable facts from live progress events; only facts must survive a reload [5].
- **Avoid for now:** making everything a plugin, including the agent loop. Our controller stays fixed so its guarantees can be checked.

## Published runs and patterns

| Source | Depth | Learned |
| --- | --- | --- |
| Cursor, scaling long-running agents | Page | File locks cut twenty agents to the output of two or three. A central integrator became a bottleneck. Prompts mattered more than harness or model. |
| Anthropic, C compiler with parallel agents | Page | Near-perfect tests matter most. A reference compiler let agents split one stuck problem. |
| Anthropic, Managed Agents | Page | Keep the log, the loop and the sandbox separate, so each can fail alone. |
| Anthropic, always-on agents | Search excerpt | Five parts: inbox, timers, memory, permissions, outbox. |
| Anthropic, April 23 postmortem | Page | A prompt change passed internal tests, then a broader suite found a 3% drop. |

## Not reviewed yet

- **LangGraph, Temporal, CrewAI, Microsoft Agent Framework:** general workflow or agent frameworks. Temporal is the one to reconsider if our own retry and timer code grows.
- **Factory, Devin, Warp:** closed products.
- **Lists to check for new entries:** `ai-boost/awesome-harness-engineering`, `varun1505/awesome-software-factories`
- **A source-code study of eleven coding-agent systems:** arXiv 2609.00006. Worth reading in full before the public release.
