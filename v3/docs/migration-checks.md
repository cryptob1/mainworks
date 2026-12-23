# Run legacy checks offline

Each source check and the Test Runner get separate network and mount namespaces, a read-only candidate at `/work`, and a fresh 512 MiB temporary filesystem at `/tmp`. Projects that need offline packages can set `MigrationSandbox` alongside `RehearsalChecks` or `MigrationChecks`.

```json
{
  "MigrationSandbox": {
    "Dependencies": "/private/mainworks/deps.tgz",
    "SHA256": "<64 lowercase hex digits from sha256sum>",
    "ScratchRoot": "/private/mainworks/scratch",
    "TempMiB": 2048
  }
}
```

The operator prepares a dependency bundle from the approved lockfile. Include only files the candidate is allowed to read. Exclude credentials, private caches and host configuration. For a Node project, build the bundle in a clean directory containing the approved package manifests and an available offline npm cache.

```sh
npm ci --offline --ignore-scripts --no-audit --no-fund
sha256sum package-lock.json > lock.sha256
tar -czf deps.tgz node_modules package-lock.json lock.sha256
sha256sum deps.tgz
```

Before running checks, the runner copies the bundle into the private job directory and verifies its SHA256. Missing or changed bytes stop the job before any check runs. Every check gets that same copy mounted read-only at `/dependencies`. A project that needs only more temporary space may omit both bundle fields. The upper limit is 8192 MiB per check. The bundle path, digest and size setting are part of the project policy hash.

Some installer tests require a checkout on disk. Set the optional `ScratchRoot` to an existing private directory on a dedicated filesystem with a disk quota. The runner mounts a new empty subdirectory at `/scratch` and removes it after each check. The size setting above limits only `/tmp`. When the bundle is present, the runner provides a local user entry for embedded PostgreSQL without sharing the host account list.

For a check that writes build output, start its command with the following setup. Run it again in each separate check.

```sh
mkdir /scratch/repo
cp -a /work/. /scratch/repo/
cd /scratch/repo
tar -xzf /dependencies node_modules lock.sha256
sha256sum -c lock.sha256 || exit 75
npm run typecheck
```

The example covers type checking only. Preserve the original test suite, required scenarios and release checks separately. Run the complete policy in rehearsal before handoff. Update the bundle and policy together whenever dependencies change.

Extract only `node_modules` and `lock.sha256`. The bundle also carries the approved `package-lock.json` for the trusted check below. Extracting it would overwrite the candidate's lockfile, and `sha256sum -c` would then always pass. Keeping the candidate's bytes keeps the digest gate meaningful.

## Trusted npm integrity check

Any lockfile change makes `sha256sum -c` exit 75, an infrastructure retry. That is right for a dependency update, but Mainworks #5989 only removed the integrity field of the unchanged `node_modules/zod` 4.4.3, and the four-item batch kept retrying instead of returning the item to its Builder. Projects that follow this npm offline pattern can run a trusted check that tells the two apart. The installed `mw` binary compares the candidate's `package-lock.json` with the approved lockfile inside the pinned bundle. It reads both files as data and never executes candidate code.

Run it at the start of the native `TestRunner`. That is the step adaptive batching shares, so a failure splits the batch and normal isolation reruns each member alone. Do not add it to `RehearsalChecks`: rehearsal projects always run individually and tag rehearsal releases. Replace `npm test` with the project's existing Test Runner command:

```json
{
  "ReleaseStrategy": "adaptive",
  "TestRunner": "/usr/local/bin/mw npm-integrity-check <64 lowercase hex digits from sha256sum deps.tgz> package-lock.json /private/mainworks/deps.tgz\nnpm test"
}
```

The native Test Runner does not receive the `MigrationSandbox` copy, so the check verifies the bundle SHA256 from its own arguments on every run, then the bundled `lock.sha256` against every byte of the bundled `package-lock.json`. Nothing is extracted or rebuilt. The Test Runner command, with the pinned digest, is part of the project policy hash: apply it like any other policy change. Projects that do not configure the command are unchanged.

- Exit 0: every package path in the approved lockfile keeps its version, resolved artifact and integrity checksum. The rest of the Test Runner continues.
- Exit 1, a test failure: the candidate removed or changed the integrity checksum of a package path whose version and resolved artifact still match the approved lockfile. The output names each package path, version and approved checksum and tells the Builder to restore them.
- Exit 75, an infrastructure problem: the bundle is missing, differs from the pinned SHA256, is not a readable archive, lacks `package-lock.json` or `lock.sha256`, or its `lock.sha256` does not match. A genuine dependency update, meaning a package path added, removed or moved to another version or resolved artifact, also exits 75 because the bundle is stale for that change. The job retries without blame and the output lists the affected paths with repair guidance: rebuild `deps.tgz` from the approved lockfile on main with the recipe above and update the digest in the policy. Never build a bundle from candidate input.

When a candidate both removes a verified checksum and changes dependencies, the removal is reported so the Builder can fix it first. Findings print package paths, versions and checksums, never resolved URLs. Any URL-like value appears as `[url]`, because the output reaches the ledger and the Builder reason.

Verify the installed runner in an approved checkout of main before changing the policy:

```sh
SHA=$(sha256sum /private/mainworks/deps.tgz | cut -d' ' -f1)
/usr/local/bin/mw npm-integrity-check "$SHA" package-lock.json /private/mainworks/deps.tgz; echo "exit $?"
/usr/local/bin/mw npm-integrity-check; echo "exit $?"
```

The first command prints a `clean` summary and `exit 0`. The second prints usage and `exit 75`. In a source checkout, `go test ./internal/runner -run NpmIntegrity` from `v3/` covers clean, removed checksum, dependency update, invalid bundle and mixed batch outcomes with offline fixtures. The mixed batch test needs the test database like the other batch tests.
