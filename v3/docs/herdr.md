# Herdr sessions in Factory → Agents

Herdr is optional. Its tiles show local session activity independently of ledger
assignments, leases, account health and dispatch. Leave `MW_HERDR_CONFIG` unset
to omit them. Set it separately for each dashboard process to the absolute path
of a private JSON file owned by the account running mw. Use mode 0600 in an
operator-controlled directory outside checkouts. Keep the executable and its
parent directories under trusted control. The file must be regular, at most
64 KiB and cannot be a symlink.

```json
{
  "repo": "/srv/git/example.git",
  "executable": "/usr/local/bin/herdr",
  "session": "default",
  "panes": [
    {"name":"Blue", "pane_id":"p1", "workspace_id":"w1", "terminal_id":"t1", "agent":"codex", "prompt":false},
    {"name":"Gold", "pane_id":"p2", "workspace_id":"w1", "terminal_id":"t2", "agent":"claude", "prompt":true}
  ]
}
```

Use the exact resolved repository path bound to the ledger. Privately verify
each project pane against `herdr --session default pane list` on Herdr 0.9.5.
Copy all four identity fields exactly. Only enroll dedicated project agents.
Choose distinct public names of up to 24 ASCII letters, digits and spaces,
starting with a letter. Never use account names, identifiers or secrets.
Restart the listeners after editing. Changed files invalidate live access.

Bound agents in `idle`, `working`, `blocked` or `done` support previews and
opted-in prompts. `done` means the last turn finished. Unknown or unrecognized
states and missing or changed bindings disable both actions.

`mw serve` publishes names and fixed activity states only. Sign in to the
loopback `mw operator` console to open multiple previews. Each reads 40 visible
lines and checks the binding before and after. Escape closes fullscreen.
Refresh pauses when hidden or frozen. Secret suppression is best effort.
Treat every preview as sensitive and keep credentials out of terminals.

Only opted-in live agents offer Send prompt. A single printable line of up to
2048 UTF-8 bytes goes to `herdr agent prompt` as one argument, visible to local
process inspectors. Never enter secrets. Check delivery before retrying.
