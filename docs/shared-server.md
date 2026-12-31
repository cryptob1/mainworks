# A shared Mainworks server on Tailscale

One Linux server runs every Mainworks install you keep. Your own devices reach exactly those installs, privately, over your tailnet.

## The server

Any Linux host you control: a spare machine or a small cloud server. Sessions are confined with Landlock, so the kernel must be Linux 7.0 or later with Landlock ABI 9 or newer (`uname -r`; `mainworks doctor` checks the ABI and names each fix). Check swap with `swapon --show`; a server with none can be killed mid-build by a memory spike, so add a swap file:

```sh
sudo fallocate -l 4G /swapfile
sudo chmod 600 /swapfile
sudo mkswap /swapfile
sudo swapon /swapfile
```

## Several installs on one server

Each repository gets its own install: run `mainworks up --repo OWNER/NAME` once per repository. An install owns its server container and Postgres (`mainworks-OWNER-NAME-server-1`, `mainworks-OWNER-NAME-db-1`), its loop and deploy units (`mainworks-master-OWNER-NAME.service`, `mainworks-deploy-OWNER-NAME.service`, or `mainworks-*` on a fresh install), its port and its sign-in. Run `mainworks paths [--install NAME]` for an install's exact paths and unit names; `mainworks guide infra` lists every part.

To keep Mainworks off the cores another project on the server depends on, set `MAINWORKS_RESERVED_CPUS` where its work starts: the loop's unit, and any shell that runs `mainworks watch`. Sessions, batch gate trials and checks then run on the other cores only, with no limit on how many run. With no setting, placement is unchanged. A drop-in survives `master init` rewriting the unit:

```sh
systemctl --user edit mainworks-master-OWNER-NAME.service
```

```ini
[Service]
Environment=MAINWORKS_RESERVED_CPUS=0-3
```

```sh
systemctl --user restart mainworks-master-OWNER-NAME.service
```

A running session's scope names its CPUs (`systemctl --user show -p AllowedCPUs` on it), and each of its processes says where the kernel lets it run (`Cpus_allowed_list` in `/proc/PID/status`).

### Catalog images on an install without Git

A merge trial's catalog shards start from a catalog image: the warm test image plus this install's harness (`src`, `bin`, `scripts/e2e-shard.mjs`, `package.json` and its `node_modules`). A released archive install is named by its `REVISION` and the verified `../worker.json` beside it, and mismatched or unreadable release metadata stops the build instead of choosing another name. A checkout is named by its Git `HEAD`. An install with neither is named by the bytes, relative paths, link targets and executable bits of exactly those files, never by its path or file times. Identical installs reuse one image, any changed harness or dependency byte builds a new one, and a missing input builds nothing.

To measure a cold and a warm start, use a quiet server where no trial runs, and never remove an image named under `~/.mainworks/warm-in-use`:

1. List the catalog images: `docker images mainworks-warm --format '{{.Repository}}:{{.Tag}} {{.CreatedAt}}'`.
2. Time the harness identity alone, from the install directory; each line reads and hashes every packaged file, so the second shows it with a warm page cache:

   ```sh
   node --import tsx --input-type=module -e "const { installedHarnessIdentity } = await import('./src/merge-writer/remote-shard-images.ts'); const { harnessModules } = await import('./src/merge-writer/trial-container.ts'); for (const run of ['cold', 'warm']) { const start = performance.now(); const id = await installedHarnessIdentity(process.cwd(), harnessModules); console.log(run, id.slice(0, 12), Math.round(performance.now() - start) + 'ms'); }"
   ```

3. Cold: run one merge trial whose selection includes a catalog case, and note the catalog image time in its log and the new `mainworks-warm:` tag from step 1's listing.
4. Warm: run the same trial again, and on a second install of the same release; both reuse step 3's tag, with no `mainworks-catalog-` container in `docker ps -a` while they start.
5. Change one harness file, or install another dependency version, in a scratch copy of the install and rerun step 3 there: a new tag is built, and older tags of its family are pruned to the newest.
6. Record the cold, warm and identity times with the server's CPU and disk.

## Reaching the machine over Tailscale

Install Tailscale on the server, sign in, rerun `mainworks up`: every install is served on the tailnet with `tailscale serve --bg --http=PORT`; nothing is public.

## One Herdr, holding only the Master sessions

One shared Herdr runs on the server (`herdr` opens it; its files live under `~/.config/herdr`). Each install's Master session runs there in its own workspace, and Mainworks never closes, pastes into or reclaims another install's pane. Workers and reviewers run headless, no panes: one run per item, logged per attempt (`mainworks guide runtimes`).

## One port per install

The first install serves at `127.0.0.1:4310`, each next one takes the first free port after it, and `up --port N` picks one. On the tailnet an install answers at `http://SERVER:PORT` — that port alone, as plain HTTP, because WireGuard already carries the tailnet encrypted and Mainworks asks for no tailnet HTTPS certificate.

## Signing in

A browser opens the dashboard without signing in. On the server itself you are the owner; on the tailnet, your Tailscale login says who you are: the owner's (the `mainworks config owner` email) acts as the owner, anyone else reads. To require sign-in anyway, set `MAINWORKS_REQUIRE_BROWSER_TOKEN=true`; then sign in with the one-time link `up` prints, or `mainworks login` for a fresh one. Each install has its own sign-in; one signs you in to no other.

## The missing desktop keyring

A server has no desktop keyring, and nothing needs one: `gh` keeps its login in its own files, and each agent account's sign-in lives under that account's home — a cursor account's at `~/.config/cursor/auth.json` — where its confined sessions read it.

### Temporary login copies

A session borrows its account's login into a private folder in memory, `/dev/shm/mainworks-login-XXXXXX` beside its owner marker; memory-backed storage and swap are left as they are. The folder goes when the session ends, fails or is stopped, and a later session removes one a killed session left. A copy whose conversation files never reached the login home keeps them alone.

For an older installation, first list what would go, changing nothing: `mainworks host login-home clean --dry-run --unmarked`. Then run it without `--dry-run`: unmarked copies quiet for six hours that no process uses lose their login and cache files. Once nothing in a kept copy is needed, add `--discard-unsynced`. Cleanup never follows a link and never touches an account's own home, another user's folder, a mounted folder or one a live process uses.

## Data kept outside Git

No credential is ever committed. Run `mainworks paths [--install NAME]` to print an install's real config directory, credentials file, deploy env file, units, pinned CLI release, checkout and inbox (fresh installs use `~/.config/mainworks/<install>/` and `.mainworks/`, legacy installs keep `~/.config/mainworks/<install>/` and `.mainworks/`); each Master's coordinator credential lives under its config home's `masters/`, and shared tailnet facts under `machine/`.

## Moving an install by hand

Run `mainworks install move --to HOST --plan`, or move per install (run `mainworks paths [--install NAME]` first for the install's exact unit names and directories):

1. On the old host, stop the loop and deploy units (`systemctl --user stop mainworks-master-OWNER-NAME.service mainworks-deploy-OWNER-NAME.service`) and the containers (`docker stop mainworks-OWNER-NAME-server-1 mainworks-OWNER-NAME-db-1`).
2. Copy the repository checkout, `~/.config/mainworks/<install>/` and `~/.config/mainworks/masters/` to the new host (`rsync -a` keeps modes).
3. Re-copy the checkout's `.git/worktrees/` entries from the old host after the move — their files hold absolute paths — and run `git worktree repair` in the moved checkout to re-point them.
4. Re-point the checkout's `.mainworks/connection.json` (`cliPath`, `hostId`), re-stamp a copied CLI release with `mainworks upgrade --repair-identity`, then rerun `mainworks up` there; it starts the units and containers and serves the install on the tailnet again.

### Warm test images

A trial's shards start from a warm test image named by the trial image, the lockfile and a commit. A cached one is reused only when it is the base tip's own, or its short commit name resolves to exactly one object that git proves is an ancestor of the base tip; an image from unrelated history, one whose short name is missing or ambiguous, or one whose ancestry git cannot tell, is never reused. With none eligible, Mainworks builds a fresh image from the base tip when its lockfile matches, else from the trial's own commit under that commit's name, and the trial fails with the build's reason when that build fails.
