# UX gaps: where the page gets in the way

Found by using it on real goals. [`GAP.md`](GAP.md) compares what is built with the plan. This file is only about
what it is like to use, and is the brief for the re-design.

**The test for all of it:** someone who opens the page knows within ten seconds what is being built, how far it is,
and whether anything needs them. They never need a terminal or the raw record to find out.

## Open

| # | What happens | What should happen |
| --- | --- | --- |
| 2 | An achieved goal opens on the chat, not on what you can do with the result | It shows how to use it by itself, with sample data. Since #25 you can run it in the page |
| 3 | The planner guesses what you want | It goes back and forth with you, using concrete examples, before anything is built |
| 6 | The list of projects shows name, state, cost and last activity, but not what is published or what it is for | A home page that shows this for all of them |
| 9 | During planning, which can take many minutes, the page says only "working out the tasks" | It says what the planner has learned and decided so far |
| 12 | A page left open during an upgrade stays old and does not say so | It reloads itself, or says that it is out of date |
| 14 | A check that contradicts the plan stops the work and lands on you | The planner corrects its own mistake, and tells you |
| 13 | When the budget is used up, a step stops. It carries on from its files, but the agent has to read its way in again | The agent waits, with everything it knows, until there is more |

## Fixed

| What happened | Fixed by |
| --- | --- |
| "Where are you stuck right now?" was taken for the answer of a paused step. The guide did not know why a step was stuck, and "yes, go ahead" withdrew the plan it was about | #52 |
| An agent's window stood still for minutes, because most long commands print nothing until they end | #50 |
| A step ran out of time three times. The page said "It failed 3 times" and "What should they do differently?", though nothing was wrong, and the chat had no button | #51 |
| A stuck agent asked its question at the end of 20 lines of technical text, without saying what it would do | #20 |
| A program that needs a model, such as `soup ask`, did not work in the terminal | #49 |
| "Is it still trying? Why again? Did it get my message? Do I have to do anything?" needed a look into the database | #48 |
| Steps lit up and faded as the mouse moved, and nobody knew why | #48 |
| A new step contradicted an old check, and no answer of yours could solve that. It was tried again and again | #46 |
| A check that was slow, but fine, failed good work after 2 minutes. It now has 10 | #42 |
| You had to know who to write to, and a question sent to "Everyone" got no answer. Nothing showed how far a check was | #41 |
| Answers were far from their questions, and the chat ended with bare commands | #39 |
| A question to a planner at work got an answer that the page did not show, and nothing said why its plan was refused | #38 |
| After you sent a request nothing said what happens next, Work opened scrolled to its end, and agents were described by raw commands | #36 |
| Once a goal was finished you could not ask for a change to it | #35 |
| A plan could not be accepted, rejected or changed, and work began before you had read it | #34 |
| Opening an agent showed the whole goal again, and its work was a list of cut-off lines without any output | #32 |
| The timeline was one click further away, and who is doing what could be seen in one place only | #31 |
| Nine tabs of equal weight, two of which sounded like a chat, and the steps were one flat list | #29 |
| "Plan the work" looked like the plan, but showed the goal | #29 |
| Agents that were working did not hear "Tell the team", and nobody replied | #28 |
| With three or more tabs open the newest stayed empty, and a command that printed nothing looked broken | #27 |
| Ctrl+V did not paste into the terminal | #26 |
| You could not open the project, or a worker's folder, and run things in it from the page | #25 |
| A long goal filled the left side and hid every other project, and the box for a goal was two lines high | #24 |
| A finished project did not say what it cost, how long it took or what went wrong | #22 |
| Raising the budget needed a restart | #21 |
| A question covered half the page, whatever you were looking at | #20 |
| A used-up budget looked like a step that had failed three times | #20 |
| The steps did not show who was on which, for how long, or what was there already | #19 |
| Nobody answered a note, so there was no way to ask what is going on | #18 |
| The details panel jumped to the top whenever something happened | #14 |
| The plan was written for the workers, and did not say what the result is good for | #14 |
