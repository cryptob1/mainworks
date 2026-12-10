# How Mainworks works

## Why Mainworks exists

A coding agent such as Claude Code or Codex is a robot arm: fast and precise, but it can't pick its next job, judge its own work, or recover when it stops. Mainworks is the factory that turns many arms into output nobody has to stand over.

| In a factory | Alone, an agent… | Mainworks… |
|---|---|---|
| A conveyor brings each arm its next part | waits for you to hand it work, and collides with other agents on the same files | hands out work so each change has one owner, a lease and its own workspace |
| Inspection at every station | grades its own work, with the blind spots that wrote it | has a different agent review each change and run its proof |
| Parts are checked in the assembled product | tests its branch, not main after other changes landed | tries every change on latest main and checks main again |
| A stop cord halts the line on a defect | keeps merging while main is broken | stops the line, reverts the change that broke main, and reopens it |
| A jammed arm's work moves to another | stops at a context limit, usage cap, crash or question | rotates sessions and accounts and resumes the work |
| The process sheet records what works | forgets what yesterday's session learned | keeps the product brief, lessons and each item's history |
| Shipping releases only inspected goods, and recalls bad ones | stops at the pull request | deploys only verified main, watches it and rolls back |

You own the plant: you set goals, spend money and grant access. Agents decide everything else.
