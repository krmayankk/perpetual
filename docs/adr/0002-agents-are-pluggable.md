# 2. Agents and model vendors are pluggable

**Decided** 2026-12-26.

**Context.** Some users have a coding-agent subscription. Others have an API key from Anthropic, OpenAI or
OpenRouter. The harness must work for all of them and depend on none.

**Decision.** The core knows one port, `AgentRuntime`. A runtime is chosen per role in configuration, so a
worker and its reviewer can come from different vendors.

| Adapter | For | Order |
| --- | --- | --- |
| Claude Code, started as the user's own unmodified program | A Claude subscription or an Anthropic key | First |
| Codex | A second vendor, which proves the port is real | Milestone 4 |
| Built-in loop: a small agent with a shell and file tools | Any API key: Anthropic, OpenAI, OpenRouter | Milestone 4 |
| Agent Client Protocol | Any other agent that speaks it | When someone needs it |

An adapter is supported only if it passes the shared conformance suite: start, prompt, cancel, resume, events, close.

**Rejected: the Agent Client Protocol as the port itself.** Its Claude adapter
([`claude-agent-acp`](https://github.com/agentclientprotocol/claude-agent-acp)) is built on the Claude Agent SDK.
Anthropic's [terms](https://code.claude.com/docs/en/legal-and-compliance) are clear about a subscriber running
unmodified Claude Code, and point products built on the SDK to API keys.

**Rejected: only our own loop.** Existing agents are maintained by others and work with a subscription.

**Subscriptions, checked again on 2026-12-27.** The harness adds an API key outside the sandbox, which Anthropic
[recommends](https://code.claude.com/docs/en/agent-sdk/secure-deployment.md). It does not do so for a subscription:
the [terms](https://code.claude.com/docs/en/legal-and-compliance) say developers may not "collect, store, or
intermediate" those logins, and do not say whether a tool you run for yourself is different. Until that is clear,
Claude Code here works with an API key only.

**Cost.** Several adapters to keep working. The conformance suite is what keeps that honest.
