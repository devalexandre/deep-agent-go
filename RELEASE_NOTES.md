# Release Notes

## v0.5.0 — Teams and AgentOS

Deep agents can now work together as a **team** that remembers the
conversation, and agents and teams can be served over HTTP with the **AgentOS**
of Agno Go. Both are optional.

### Teams

- **`TeamDispatch`** (default): a leader sends tasks to the members, several at
  the same time, reads the results and sends more until the request is done.
- **`TeamChain`**: the first member does the work and each of the others
  approves or rejects it. A rejection sends it back to the first, with the
  reason. After `MaxRounds` without approval, `Run` returns `ErrNotApproved`
  with the work so far.
- **Sessions:** a team sees its last 10 runs, so a follow-up works. `SessionID`
  continues a conversation later, also in another process.
- **Brain:** members with `Brain` on look up what they know before a task and
  save what they learned after it. A chain saves only approved work.
- **Follow the work:** `RunWith` reports what each member does, the approvals
  and rejections, and gives the answer while it is written.
- **`Name` and `Role`** are new in `DeepAgentConfig`. A team needs both.

```go
team, err := deepagent.NewTeam(deepagent.TeamConfig{
	Name:    "Release squad",
	Mode:    deepagent.TeamChain,
	Members: []*deepagent.DeepAgent{writer, reviewer, approver},
})
if err != nil {
	log.Fatal(err)
}
defer team.Close()
out, err := team.Run(ctx, "Add a health endpoint")
```

### AgentOS

- **The new `agentos` package** serves agents and teams, with sessions. A
  program that does not import it does not link the HTTP server.
- **Closed by default:** it listens on `127.0.0.1:7777` and requires a key, from
  `SecurityKey` or `OS_SECURITY_KEY`.
- **`Configure`** reaches the other AgentOS options, such as MCP, A2A and JWT.
- **`AgnoAgent()`** returns a deep agent or a team as an Agno Go agent, for your
  own code.

```go
server, err := agentos.New(agentos.Config{
	Agents: []agentos.Agent{coder, team},
})
if err != nil {
	log.Fatal(err)
}
err = server.ListenAndServe(ctx)
```

### Other

- Agents that share a brain directory in one process no longer write to its
  files at the same time.
- Teams and AgentOS use the `agent` strategy. An agent with `phased` returns an
  error.

### Upgrading

Nothing changes for existing code. `go.mod` gains indirect dependencies, used
only by the `agentos` package.

Documentation: [Teams](https://devalexandre.github.io/deep-agent-go/teams) and
[AgentOS](https://devalexandre.github.io/deep-agent-go/agentos).

## v0.0.1 — Enriched brain entries

The persistent **brain** now stores a lightweight, structured layer on every
entry — a one-line **description** and free-form **metadata** (search hints) — so
knowledge is far easier to find without ever loading full bodies into context.

### Highlights

- **Descriptions & metadata on every entry.** Each brain entry can now carry a
  one-line `description` (the summary the agent reads to judge relevance) and
  `metadata` — free-form hints like method/function signatures, tags, file paths,
  and short comments. Stored as YAML frontmatter above the body.
- **Findable by symbol, tag, or path.** `Brain_Recall` now matches against
  descriptions and metadata too, not just titles and bodies — so an entry
  surfaces when you search for a function name or file it concerns, even if that
  text isn't in the body.
- **A more useful, still-cheap index.** The injected catalogue and
  `Brain_ListTopics` now show title + description + metadata (never the body), so
  the agent can decide what to recall from context alone.
- **Smarter `Brain_Remember`.** Now accepts `description` and `metadata`
  alongside `topic`/`subtopic`/`content`. On append, content appends, a non-empty
  description replaces the old one, and metadata keys merge (new keys win);
  `replace=true` overwrites all three.

### Entry format

Each entry is a `## ` subtopic with optional YAML frontmatter:

```markdown
# Config

## Env bool parser
---
description: Reads a boolean flag from the environment with a default
metadata:
  method: "func envBool(name string, def bool) bool"
  tags: [env, config]
  file: agent/config.go
---
Returns the default when the var is unset; treats 0/false/no/off/empty as false.
```

### Backward compatibility

- **Existing brain files keep working unchanged.** Entries without frontmatter
  parse as plain content (empty description, no metadata).
- New writes only emit frontmatter when an entry actually has a description or
  metadata, so untouched topics aren't rewritten gratuitously.

### Breaking change (SDK consumers)

- `BrainStore.Remember` gained two parameters; the signature is now:

  ```go
  Remember(topic, subtopic, content string, replace bool, description string, metadata map[string]any) error
  ```

  Callers using the previous four-argument form should pass `"", nil` for the new
  arguments. The agent-facing `Brain_Remember` tool is additive — `description`
  and `metadata` are optional.

### Other

- Updated the `brain` skill and README to document the entry format and the
  "always write a description, fill metadata with search hints" discipline.
- `gopkg.in/yaml.v3` is now a direct dependency (frontmatter marshal/unmarshal).
