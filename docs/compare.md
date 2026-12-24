# Choosing a Go library for coding agents

## What agentkit is for

A Go service that shares coding sessions with developers across Claude Code,
Codex and opencode. We read the code of seven other Go libraries for coding
agents and found none that has all of this for the three CLIs:

- **Live sessions and project settings.** A service can work with a
  developer's [live session](capabilities.md#modes), edit existing
  [Claude Code settings](../claude/settings.go) and [Codex configuration](../codex/config.go),
  or install an [opencode plugin](../opencode/plugin.go).
- **Per-run accounting on resume.** [`Run`](../run.go) takes the usage already
  accounted for in a session. The caller can distinguish reported, estimated
  and unknown costs and [classify failures](../failure.go) across all three CLIs.
- **Tests without model credentials.** The [test packages](../README.md#packages)
  let a service exercise CLI processes, a Claude Code terminal, a Codex daemon
  and an opencode service. For example, the [Codex reconnection test](../codex/example_test.go)
  recovers an answer after a disconnect and verifies that the client started
  the turn only once.

Other jobs have closer matches. **agent-wrapper** is closest to `Run` for
one-shot execution. For parallel runs where the first success wins, look at
**go-agent-agnostic**; for moving a conversation between different agents, at
**oneagent**. In agentkit the application coordinates parallel runs, and
`Spec.Session` resumes a session within its original CLI.

## Which library fits the job?

| If you need to… | Start with | What to consider |
|---|---|---|
| Run a CLI, edit project settings and work alongside a developer | [agentkit](../README.md#packages) | Supports three CLIs. Your application owns scheduling, retries and budgets. |
| Intercept tool calls and apply a budget handler at the end of a turn | [smallnest/agent-wrapper](https://github.com/smallnest/agent-wrapper/blob/6cdffa65b65b73244ff11b17c615bb4b9365258c/orchestrator.go#L80-L166) | A budget handler error ends forwarding. [RunSync](https://github.com/smallnest/agent-wrapper/blob/6cdffa65b65b73244ff11b17c615bb4b9365258c/orchestrator.go#L168-L204) can return a successful result in that case. |
| Run several agents and take the first successful answer | [j3ssie/go-agent-agnostic](https://github.com/j3ssie/go-agent-agnostic/blob/91ae454341b6c9bb8de130cd555d3d39ee592ff4/multi.go#L10-L79) | `RunFirst` cancels the other agents and returns immediately. Allow for cleanup before reusing a shared checkout. |
| Pass a conversation between different agents | [1broseidon/oneagent](https://github.com/1broseidon/oneagent/blob/cb21929765da88121334b479807b08ee2442565f/thread.go#L397-L442) | With a file-backed thread, the next agent may need access to the history file. Check its path inside containers. |
| Apply different retry policies to text generation and workspace changes | [golbi-ai/agentrouter](https://github.com/golbi-ai/agentrouter/blob/b1cb5d865f299fe89ccb766b717fc890edb01db4/llm/agentcli.go#L142-L155) | Batch requests can retry. An agent run that might have edited files gets one attempt. |

## Three decisions that affect an integration

### Who owns the session?

If your service owns the terminal, replaying recent output can be enough to
reconnect a viewer. If a developer also uses the session, a turn may finish
while your client is offline and someone else may start another one.

With Codex, save the turn ID. After reconnecting, call `ThreadResume` and
compare the ID returned by `LastTurn` with the one you saved before using
the answer. The [reconnection example](../codex/example_test.go) checks that
the daemon received just one start request.

Claude Code exposes hooks, a status line and a transcript. agentkit can also
drive its TUI in tmux. For opencode, subscribe to the service and query its
state after a disconnect. See [live session support by CLI](capabilities.md#modes).

### What does a second run cost?

A CLI can return totals for the whole session. If the first run used 200
input tokens and the next report shows 1,200 cumulative input tokens, the
second run accounts for 1,000. After each run, update the session's totals
with `spent = spent.Add(result)`. Save them with the session ID and pass
them in `Spec.Spent` on resume.

`Cost.Source` distinguishes a reported price, an estimate and an unknown cost.
Keep a partial result even when a run fails. A [budget based on Spend](../example_run_test.go)
is a soft limit because a CLI may report usage only after a billable action.

### How will you test failures?

agentkit ships recorded CLI output, a fake Claude Code TUI and test servers
for the Codex and opencode clients. The [same cancellation test](../run_events_test.go)
runs against all three CLIs using local processes and no model credentials.

## Scope

This comparison is based on source reviewed on 23 and 24 December 2026. Links to
other libraries point to the revisions reviewed. We did not run those
libraries or benchmark them. Three of the seven are not in the table, as their
repositories were not public on 24 December, though the Go module proxy still
serves the modules: `github.com/hollis-labs/go-agent-sessions` v0.10.0,
`github.com/hollis-labs/go-providers` v0.46.0 and `github.com/dmora/agentrun`
v0.9.0. For the CLI versions tested with agentkit, see
[versions and platforms](../README.md#versions-and-platforms).
