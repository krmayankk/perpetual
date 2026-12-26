# Plan

**Idea:** give the harness a goal and a way to check it. It works out the stack, design, tasks and
tests, and keeps going until the check passes. The owner can steer or stop it at any time, and is
never needed for it to continue.

## Principles

- **Fixed rules live in plain code.** Permissions, retries, merges, budget and the kill switch are
  never left to an agent.
- **Everything is an event.** One append-only record drives the live view, recovery and replay.
- **Whoever builds does not judge.** Work is accepted on evidence, not on the builder's word.
- **Prove it the cheapest way that fits:** tests for everything, random inputs for parsers, model
  checking where bugs hide in ordering or shared state.
- **Every part must earn its place.** If a newer model makes one unnecessary, remove it.

## Steps

| Step | Adds | Proven when |
|---|---|---|
| **1. One agent, live** (this) | Engine, gate, kill switch, daily cap, sandbox, live page | A small goal is met on screen; a kill stops it mid-command |
| 2. Survives | Resume after a crash; memory files for decisions and lessons | Killed at random points, it finishes without losing work |
| 3. Verify | A second agent that tries to break the work | Share of planted bugs caught is measured |
| 4. Steering | Add features, reprioritise and pause during a run | A feature asked for mid-run ships |
| 5. Perpetual | Planner, explorer, timers, merging its own product changes | 24 hours unattended |
| 6. A real goal | Build a small browser that draws ten saved pages as Chrome does | All ten match, with no change to the engine |
| 7. Parallel | Several builders sharing work | They beat one builder on the same goal and budget, or they are removed |

Steps 1 to 5 are proven on small throwaway goals.

## Decisions

| Choice | Instead of | Because |
|---|---|---|
| Our own agent loop on the Claude API | Claude Code or a hosted agent service | The loop is the point: every step can be shown, gated and costed |
| SQLite, one table | Queue plus database | One machine, one writer. A transaction is exactly the guarantee the gate needs |
| Engine as code | An agent in charge | An agent can forget a task or talk itself past a rule |
| Reserve the worst case before each call | Add up costs afterwards | Afterwards is too late to respect a cap |
| Local web page | Terminal | Several agents at once, and later pictures, need the space |

## Deferred on purpose

- **Package downloads in the sandbox.** Needs a proxy that allows only package registries. Opening
  the network fully would also expose the local network.
- **Automatic fallback to another model when one declines.** It can bill two models for one call,
  which the reservation does not yet cover. For now the run fails and says why.
- **Shrinking long conversations.** Not needed for small goals. Step 2 brings memory files, and
  measurements will show whether more is needed.
