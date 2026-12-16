# Agent Skill

[`slopack/SKILL.md`](slopack/SKILL.md) teaches a coding agent to use slopack: check a project, explain what a snapshot would take and leave out, take it with the user's consent, prove that it restores, and restore it. The agent works through the CLI and its JSON reports; no MCP server is needed. The CLI itself enforces every approval, so the skill only explains when to ask.

The skill is a folder with a `SKILL.md`, the format Cursor, Claude Code, and Codex share. Copy the `slopack` folder, or symlink it, where your agent looks for skills:

| Agent | For you | For one repository |
|---|---|---|
| Claude Code | `~/.claude/skills/slopack/` | `.claude/skills/slopack/` |
| Codex | `~/.agents/skills/slopack/` | `.agents/skills/slopack/` |
| Cursor | `~/.cursor/skills/slopack/` or `~/.agents/skills/slopack/` | `.cursor/skills/slopack/` or `.agents/skills/slopack/` |

Cursor also reads the Claude Code and Codex folders, so one copy in `~/.agents/skills/` serves Codex and Cursor, and one in `~/.claude/skills/` serves Claude Code and Cursor.

```bash
git clone https://github.com/getslopack/slopack
mkdir -p ~/.claude/skills ~/.agents/skills
cp -R slopack/docs/agent-skill/slopack ~/.claude/skills/
cp -R slopack/docs/agent-skill/slopack ~/.agents/skills/
```

For a project on a server, run the agent there, over SSH or with your editor's remote mode, and install slopack and the skill on the server, or put the skill into the project. Only the recipients file goes to the server; keep the private key on the machine where you open the archives.

These folders were checked in December 2026; agents change them from time to time, so check your agent's documentation if the skill does not show up. Then ask the agent, for example, "can this project be restored on another machine?"
