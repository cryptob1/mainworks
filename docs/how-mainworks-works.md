# How Mainworks works

## Why Mainworks exists

A coding agent such as Claude Code or Codex is a very fast developer with no team around it. It can write a feature in minutes. What it cannot do alone is everything around the code:

| Alone, an agent… | So someone must… | Mainworks… |
|---|---|---|
| grades its own work, with the blind spots that wrote it | review every change | has a different agent review each change and run its proof |
| tests its branch, not main after forty other changes landed | re-run tests after merging | tries every change on latest main, checks main again, and reverts the change that broke it |
| stops at a context limit, usage cap, crash or question | notice, restart and hand over | rotates sessions and accounts and relaunches the work where it stopped |
| forgets what yesterday's session learned | repeat the lesson | keeps a product brief, lessons and each item's history |
| collides with other agents on files, ports, databases and branches | serialise the agents | gives each change an owner, a lease and its own workspace |
| stops at the pull request | merge, release, watch and roll back | deploys only verified main, watches it, and rolls back |

Without that, adding agents raises output until you become the limit: reviewing, re-running and babysitting sessions.

"Software factory" is an old idea: turn software from one-off craft into a production line with defined stations, a quality check at each, and measured throughput. Mainworks applies it to AI agents. The agents are the workers; Mainworks is the line, and the records that prove each change was built, reviewed, tested and shipped. You set goals, spend money and grant access; agents decide everything else.
