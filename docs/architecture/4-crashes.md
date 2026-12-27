# 4. Crashes

Anything can die at any moment: an agent, the harness, or both. The rule is that **work already accepted is never lost
or redone, and work in progress is simply done again.**

```mermaid
flowchart TD
    crash([The harness dies]) --> agents["The kernel ends its agents<br/>with it"]
    agents --> restart([It is started again])
    restart --> sweep["End anything those agents<br/>left running"]
    sweep --> back["Mark their runs lost,<br/>put the tasks back"]
    back --> loop[Carry on with the engine loop]
```

There is no special recovery data. The database holds the state, each change to it is all or nothing, and so the
restart only has to deal with runs that were cut off.

| What dies | What happens |
| --- | --- |
| An agent | Its task goes back. That counts as one failure, and three ask you |
| The harness | Every running task goes back. No failure is counted, because it was not the agent's fault |
| The harness, just after you pressed "Start a goal" | The page shows an error. The same request sent again counts once |

## How it is tested

[`crash_test.go`](../../internal/store/crash_test.go) runs the real program and kills it at random moments, sometimes
killing an agent as well. Some agents are quick, some slow and some hang. After every crash it checks that:

- no event is missing or changed
- every state matches what the events say
- no accepted work was started again
- no agent process is left

At the end, every goal must be achieved, once per request.

**What this does not cover:** power loss and disk failure. SQLite is set to flush every commit to disk, which is
meant for exactly that, but killing a process does not test it.
