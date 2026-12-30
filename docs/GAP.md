# Gap report: what exists, and how far it is from the plan

2026-12-27. The Go core runs a scripted planner, two workers and a verifier. Claude Code can
plan and build, and has only run against a made-up model.

## By milestone

| Milestone | State | Missing |
| --- | --- | --- |
| 0. Fake agent completes a goal in CI | Exit test passes | `SPEC.md` skeleton |
| 1. Crash-safe core | Mostly built | Stopping a run that shows no progress. The outbox waits for the first effect outside the harness |
| 2. Independent proof | Sandbox built, in Go | A second look by an independent agent, signed evidence, `replay`, a first run with a real model |
| 3. Live view and steering | Team, conversation, record, state, kill, a terminal to try the product, messages that agents hear while they work | Replay, pause, changing the plan |
| 4 to 8 | Not started | |

## By invariant

| Invariant | Today |
| --- | --- |
| I1 Atomic history | **Holds.** One transaction writes both. Random histories confirm that events alone explain the state |
| I2 One holder | **Holds.** Modelled, and tested with expired leases and many agents asking at once |
| I3 Exactly-once effect | Holds for incoming requests. There are no outgoing effects yet |
| I4 No proof, no merge | **Holds** inside a project: only the exact commit that passed becomes the main version. Nothing is merged elsewhere yet |
| I5 Separation | Partly. Only a verifier can pass a task, in its own process and without the worker's reasoning. Checks are fixed before the work starts, and code being checked cannot report its own success |
| I6 Stop wins | **Holds.** Tested with a frozen harness, agents that ignore signals, a program that hides in the sandbox, and kills while a container is starting |
| I7 Bounded spend | **Holds** in total. The most a call could cost is set aside before it is sent. No limit per goal or day yet |
| I8 Crash safety | **Holds** for processes that die at random moments, over 1,000 crashes. Not tested with power loss |
| I9 Attributable | Partly. Events name the run and model, with no bundle or evidence |
| I10 Neutral core | Holds. The Go core knows only a command to start and JSON lines |
| I11 Secrets stay out | **Holds**, and tested: agents run without our files, environment or network. An API key is added outside the sandbox. A subscription login is inside, an accepted risk: work that contains it is refused |
| I12 No deploy without a way back | Not built. There is no deploy |
| I13 An honest way out | **Holds** for the mechanism, tested in every role. Whether models use it needs evals |

## Keep, change, delete

| Part | Decision |
| --- | --- |
| `spec/Gate.tla` and `spec/check.sh` | **Keep.** Extend to leases and merging. The broken variant must still be caught |
| The gate: check and record in one transaction | **Keep the idea**, rewrite in Go |
| Worst-case budget reservation | **Keep the idea**, extend to runs, tasks and goals |
| `sandbox.py`, `sandbox.Dockerfile` | **Change.** Same flags, plus rootless and a cgroup stop. Workers get a clone and return a patch |
| `tests/` | **Change.** The cases become Go tests, especially the race test and the kill tests |
| `ui.html`, `server.py` | **Change.** Keep the event stream and the cross-site checks; redesign the page |
| `agent.py`, `model.py` | **Change.** They become the built-in loop for API keys, after the Claude Code adapter |
| State computed only from events | **Change.** Tasks and leases need ordinary tables with rejected illegal transitions, written with their event |
| `engine.py`, `store.py` | **Delete** once the Go core passes the same tests |
