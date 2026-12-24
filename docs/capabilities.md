# Capabilities

What each harness can do through agentkit, how it does it, and what it cannot.
The API is in the [package documentation](https://pkg.go.dev/github.com/vmkteam/agentkit);
this page has what belongs to no single package.

## Versions

| | Oldest supported | Tested |
|---|---|---|
| Claude Code | 2.1.280 | 2.1.358 |
| Codex | 0.175.0 | 0.180.0 |
| opencode | 2.5.1 | 2.5.1 |
| tmux | 3.4 | 3.8 |

"Tested" is the release whose recorded output the tests run on. A newer one
usually works: a harness ships every week, and fields it adds are skipped.
`agentkit.Check` tells which case yours is. tmux is needed for turns in the TUI
of Claude Code only.

agentkit is tested on macOS and Linux. It builds for Windows and has not run
there; see [Limits](#limits).

## Modes

| | Claude Code | Codex | opencode |
|---|---|---|---|
| One-shot run | `claude -p` | `codex exec` | `opencode run`, with a private server |
| Turn in the TUI, in tmux | `claude.Interactive` | – | – |
| Live session of a person | hooks, statusline, transcript | app-server daemon | background service |
| Client of the live session | – | `codex.Client` | `opencode.Client` |
| Hooks | commands in `settings.json` | commands in `hooks.json`, each trusted by the user | a plugin that runs your commands |
| A hook may answer | allow, deny, ask | deny; allow too at `PermissionRequest` | allow, deny, ask |
| Statusline | yes | – | – |
| Person's TUI next to your code | `claude.TUI` | `codex.TUI` on the daemon | `opencode.TUI` on the service |
| Configuration of a project | `claude.Settings`, `claude.MCP` | `codex.Config`, `codex.HooksFile`, trust | `opencode.Plugin` |
| Files of instructions it reads | – | `codex.InstructionFiles` | `opencode.InstructionFiles` |
| Directories of skills | yes | yes | yes |
| Fake for tests | `claudetest`, with a TUI | `codextest`, with a daemon | `opencodetest`, with a service |

A one-shot run goes on this machine (`agentkit.Host`), in a container
(`agentkit.Docker`) or wherever an `Executor` of yours puts it. A turn in the
TUI runs on this machine only: its transcript is read here.

## How a harness carries out a Spec

| `agentkit.Spec` | Claude Code | Codex | opencode |
|---|---|---|---|
| `Session` | `--resume` | `exec resume` | `--session` |
| `Continue` | the latest of the directory | the latest of the directory | the latest of the directory, archived ones skipped |
| `Access: ReadOnly` | `--restricted`, `dontAsk`; only the tools that read and search, for subagents too | sandbox `read-only`: a shell that writes nothing | only the tools that read and search; the project's config is off |
| `Access: Write` | `bypassPermissions` | sandbox `workspace-write`; no network unless `codex.Options.Network` | `--auto` |
| `Access: Full` | as `Write` | no sandbox | as `Write` |
| `Instructions` | system prompt, in an argument | developer instructions, in an argument | in the message, before the prompt |
| `Isolated` | no settings, `CLAUDE.md`, skills, plugins, hooks, memory | no user config, rules, `AGENTS.md` of the project, apps, plugins, hooks; the user's `AGENTS.md` and skills stay | no project config, plugins, `AGENTS.md`, `CLAUDE.md`; the user's config stays |
| `MCP` | `--mcp-config` | `-c mcp_servers…` | `OPENCODE_CONFIG_CONTENT` |
| `MCPServer.Allow` | `--allowedTools=mcp__<name>` | the server's tools approved | `"<name>_*": "allow"` |
| `Effort` | yes | yes | needs `Model` |
| `Telemetry: false` | off | off | sharing and update checks off; it has no telemetry |
| `Attribution: false` | no `Co-Authored-By` | a setting of the account, out of reach | it does not sign |

The login of the harness stays in every case.

**`ReadOnly` and code you do not trust.** `ReadOnly` limits the agent and keeps
the code of the project from running: Claude Code does not read the project's
settings, so its hooks stay off; Codex runs a hook only once a person trusted
it; in opencode a plugin of the project would run before any permission is
asked, so the project's config is off, and its `AGENTS.md` with it. Pass such
instructions in `Instructions`. `Isolated` keeps away the rest — instructions,
MCP servers, settings — but for the skills and the user's `AGENTS.md` in Codex
and the user's config in opencode.

Rules only one harness has widen or narrow this: `claude.Options.AllowedTools`
and `DisallowedTools`, `opencode.Options.Permission`. In Claude Code a denial
wins, so nothing opens the shell to a `ReadOnly` run. In opencode the last rule
that matches wins, so a rule can. opencode's rules also lock the agents of the
base config; an agent of the project keeps its own unless the run is `Isolated`
or `ReadOnly`. A session made with rules of its own, by
`opencode.Client.CreateSession`, keeps them in a run that continues it, and they
win: `ReadOnly` refuses such a `Session` before the start, and `Continue`
always, as which session it takes is not known: `opencode.ErrSessionRules`.

**Code Mode of opencode.** To deny `execute` does not hide its tools: they come
out as the model's own (`automation_*`, `opencode_*` and others). Allow what the
run needs and deny `*`, rather than list what to deny.

## What a Result tells

| `agentkit.Result` | Claude Code | Codex | opencode |
|---|---|---|---|
| `Cost.Source` | reported | estimated by the table | reported; DeepSeek's own models estimated |
| `Turns` | agentic steps | 1 | steps |
| `Models` | every model, subagents' too | one | one |
| `Usage` of cache writes by lifetime | yes | – | – |
| `Usage` of web searches and fetches | yes | – | – |
| `APIDuration` | yes | – | – |
| `ErrNoSession` for an unknown session | yes | yes | yes, by asking first |

Codex does not name the model it ran without `Spec.Model`: the run reads it from
the thread's rollout with a second command. opencode prices DeepSeek at its
off-peak rates whatever the hour, so the estimate replaces its figure, which
stays in `Cost.Raw`. A run stopped before the harness told what it spent has
`Cost.Source` `Unknown`: the call of the model was paid for all the same. A turn
in the TUI of Claude Code reports no cost: it is estimated, without the
subagents.

## Limits

- **`ReadOnly` has no shell** in Claude Code and opencode, so not even
  `git show` runs: put the diff to review in the prompt.
- **`ReadOnly` of Codex reads any file the user may**, not the directory alone;
  a container (`agentkit.Docker`) keeps it in.
- **Codex may answer approvals itself.** Since 0.180.0 a thread in the sandbox
  `workspace-write` has them reviewed by Codex, and a client of the live session
  is not asked: set `codex.ThreadStartParams.ApprovalsReviewer` to
  `codex.ReviewerUser`. A `PermissionRequest` hook is run all the same.
- **A file of the project that is a link out of its repository** is not written
  — settings, hooks, a plugin: `ErrOutsideRepository` of its package. Such a
  link may have come with the repository. A worktree may link to its main
  checkout.
- **Instructions are seen in the process list** with Claude Code and Codex:
  anyone on the machine can list arguments. They are at most 100 KiB. A secret
  goes in `Env`; a header of an MCP server refers to it as `${NAME}`.
- **A prompt of a turn in the TUI** cannot start with `/`, after spaces either:
  it is a command of the TUI, and is refused. One that starts with `!` goes
  after a space. A long one — four lines and more, some 800 characters — reaches
  the model in `<pasted_content>` tags, as a person's long paste does.
- **A directory Claude Code does not trust** stops a turn in the TUI:
  `claude.ErrNotTrusted`, unless `Interactive.TrustDir` trusts it, for good and
  for the person too.
- **Two directories Claude Code names alike**, `app-a` and `app_a`, keep their
  sessions in one place. A turn in the TUI does not go on with a session of the
  other, nor of one renamed so: `ErrNoSession`. `claude -p` does, as Claude Code
  itself.
- **A dialog agentkit does not know** stops a turn in the TUI:
  `claude.ErrNotReady`, and nothing is typed into it.
- **A person who types `/clear` or `/resume`** in the window of a turn takes it to
  another session: the next turn is `claude.ErrStalled`. `Interactive.Kill` closes
  the window, and the turn after goes on with its own session.
- **A handler of `codex.Client` too slow for the daemon** loses the connection
  once 64 MiB of messages wait for it: `codex.ErrInboxFull`.
- **A question of the model to a person** holds the turn until someone answers,
  in Codex and in opencode. A session nobody watches turns the tool off:
  `codex.Config.NoUserInput`, a rule that denies `opencode.ActionQuestion`.
- **An approval in the terminal** ends the wait of a hook of Claude Code only
  when it is a No. A Yes is not told: watch for `PostToolUse`.
- **The service of opencode unloads a directory** about an hour after the last
  call for it, and changing a session's metadata does not count as one.
- **The daemon of Codex updates itself** apart from the CLI:
  `codex.Config.KeepRelease` keeps its release.
- **An agent of Claude Code may set itself a wakeup**, and a one-shot run waits
  for it, up to an hour, with its answer ready.
  `claude.Options.NoBackgroundTasks` takes the wakeups away with the rest that
  outlives a turn; a `ReadOnly` run has none.
- **A subscription's limit** comes with its reset time where the harness tells
  it, in `Failure.ResetAt`; a zero time is not known, not now. Claude Code names
  the time zone: in a container without a zone database import `time/tzdata`.
  opencode tells a used-up plan from an empty balance only by that time: without
  it, `Billing`.
- **In Docker** Codex runs without the seccomp profile of docker, under which
  its own sandbox does not start. A `Home` shared by runs is writable: what one
  agent leaves there, the next one loads.
- **A cancelled run in Docker** returns once its container is removed. When that
  cannot be confirmed — the daemon does not answer — the error is
  `agentkit.ErrContainerCleanup` with the name of the container: it may still
  write into the working directory.
- **The project by a link** is another path to the app-server of Codex than to
  the `codex` process: `codex.ConfigLayers` says how they differ. Give both the
  real path.
- **The clients check who they talk to** — `codex.Dial` the owner of the
  daemon's socket, `opencode.FindService` the process of the service — on unix
  only.
- **Prices** are the list prices of a table. A model it does not have is
  `Unknown`, never a guess; long prompts of some models cost more, and an
  estimate from the totals of a turn is then a lower bound.
- **Without unix process groups** — Windows — a cancel stops the harness alone
  and not what it started, two starts of the opencode service at once are not
  kept apart, and without tmux there are no turns in the TUI.
