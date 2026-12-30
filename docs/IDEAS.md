# Agreed, not built yet

What we decided to build, in this order, and why. [`UX.md`](UX.md) lists what is in the way on the page today, and
[`PLAN.md`](../PLAN.md) has the full design. Nothing here is promised or tested.

## Next

1. **Change the plan while it is being built.** Accept, reject or change a plan before work starts, and change it midway. Finished work stays. Whatever the planner wants to leave out is a short question: "I am leaving this out, OK?" Until then, a message to an agent cannot change the steps or their checks.
2. **Ask for a change to a finished project.** Say it in the chat, and it becomes a new checked step. First try: `soup https://www.yahoo.com` should answer "Tell me what to look for, such as `h3`", and a crawl should show how far it is and list each match once.
3. **An agent resolves conflicts.** Today, when two steps change the same lines, the later one is thrown away and done again. An agent should combine them, and the checks run on the result as always.
4. **Fewer false stops.** The planner corrects its own contradictory checks. Heavy checks get more time. At the spending limit an agent waits instead of stopping.
5. **Watch an agent live.** Each command with its output, like a terminal.
6. **One box without a choice.** You just type, and the harness works out whether it is a question, a message to an agent or a change to the plan. It shows what it understood before it acts.

## Then

- **The re-design**, on small components, with a home page for all projects. `UX.md` is its brief.
- **Changes from GitHub.** Take in what was changed there before publishing again. Today a project cannot be published twice once someone else has changed it.
- **Previews and demo videos** of what was built. Agents may prepare them. Only a person publishes, deploys or spends.
- **A next big project** that is popular and actively released, to find out where this breaks.

## Later

- **Merging for any repository.** Agents or people send changes to a repo, and it combines them, resolves conflicts, runs the checks and moves `main` forward. The step that merges today is its core. It comes after the harness has used it on its own projects, at more than two workers.
- **More kinds of agents**, through API keys of other providers, and many projects at once in the cloud.

## For projects built with it

- **Beautiful Soup in Go: ask in plain words.** "Partners at YC, with names and links." A model looks at the page once and writes the query. You see the result and say whether it is right. The query is then saved as a recipe that runs without a model, so it is free, fast and never made up. When the site changes, the model repairs the recipe. Loops such as "open each company" are a second step in the recipe, not a new language. Public pages first. Anything behind a login, such as email, needs its own thinking: a hostile email could try to give the model orders.
- **Install it with one command.**
