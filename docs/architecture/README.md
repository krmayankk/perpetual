# How perpetual works

Read from the top and stop whenever you have enough. Each page goes one layer deeper, and each describes only what
is built. Pull requests that change how it works update these pages.

## The whole thing in one picture

```mermaid
flowchart LR
    you([You]) -- "goal, note, answer, kill" --> page[Live page or terminal]
    page --> store[(SQLite<br/>state + history)]
    store -- every event, live --> page
    controller[Controller<br/>plain code, no LLM] <--> store
    controller -- one brief --> agent[Agent process<br/>planner, worker or verifier]
    agent -- reports --> controller
```

- **Only the store knows the state.** Everything else can crash and be started again.
- **Only the controller decides.** Agents do the work and report. They never talk to each other.
- **The page only shows and asks.** It draws the recorded events, and stores what you ask for.

## Pages

1. [The engine loop](1-engine-loop.md): what the controller does, over and over
2. [The life of a task](2-task-life.md): its states, who holds it, and why two agents never both count
3. [Stopping](3-stopping.md): the kill switch, and agents that stop to ask
4. [Crashes](4-crashes.md): what happens when anything dies at any moment

## What was added when

| Pull request | What it added to the picture |
| --- | --- |
| 1 | An experiment in Python: one agent, one goal, a kill switch. To be deleted |
| 2 | The plan. No code |
| 3 | The Go core: store, controller, live page, and scripted planner, workers and verifier |
| 4 | Safety rules in every brief, and an agent can stop and ask you |
| 5 | Lanes and arrows: who hands what to whom |
| 6 | Crash recovery, proven with random crashes, and no process left behind |

**Not built yet:** a real model, the sandbox, a budget, signed evidence, merging and deploying. The agents are
scripted, so their words and results are made up. [`PLAN.md`](../../PLAN.md) has the full design.
