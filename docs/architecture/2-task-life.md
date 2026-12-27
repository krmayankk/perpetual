# 2. The life of a task

```mermaid
stateDiagram-v2
    [*] --> ready
    ready --> leased: a worker takes it
    leased --> submitted: handed over
    submitted --> verifying: the verifier takes it
    verifying --> verified: every check passes
    verifying --> ready: rejected, with the reason
    leased --> ready: the run was lost or failed
    verifying --> submitted: the run was lost or failed
    leased --> blocked: stuck, or the third failure
    verifying --> blocked: stuck, or the third failure
    blocked --> ready: you answered
    blocked --> submitted: you answered the verifier
    verified --> [*]
```

Stopping a goal moves all its unfinished tasks to `abandoned`. A planning task goes straight from `leased` to
`verified`, because a plan is checked as it is recorded. The list of legal moves is a table in the database, and a
trigger refuses anything else, whoever asks.

## Why two agents never both count

Suppose your laptop goes to sleep while worker 1 holds a task. When it wakes, nobody knows whether worker 1 is still
fine, so the task is given out again. Then worker 1's result arrives after all. Whose counts?

```mermaid
sequenceDiagram
    participant W1 as Worker 1
    participant S as Store
    participant W2 as Worker 2
    S->>W1: task 3, fence 1
    Note over W1,S: everything freezes for a while
    Note over S: the lease has run out
    S->>W2: task 3, fence 2
    W1->>S: my result, fence 1
    S--xW1: refused: the fence is now 2
    W2->>S: my result, fence 2
    S-->>W2: accepted
```

- A **lease** is a hold on a task that runs out after 15 seconds unless the controller renews it, which it does for as
  long as the agent's process exists. It handles a harness that stalls.
- A **fence** is a number that goes up each time the task changes hands. It handles results that arrive too late.

An agent that exists but does nothing is a different problem. Today only a time limit of 45 minutes catches it. The
plan's rule of stopping a run that shows no progress is not built yet.

A lease alone is not enough, because a process that was frozen does not know that its time ran out. That mistake is modelled
too: [`Lease.tla`](../../spec/Lease.tla) without fences must fail, and does.

## State and history cannot disagree

Each change and the event that explains it are written in one transaction. Tests rebuild every state from the events
alone, after random histories, and compare. That is what lets the page draw everything from events.

Next: [stopping](3-stopping.md)
