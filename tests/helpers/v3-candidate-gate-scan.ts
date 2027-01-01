// GY-6104: a synthetic, offline #6104 reproduction for the V3 candidate gate. A stand-in for the pinned scanner reports one
// generic-api-key finding in v3/tests/review-bridge.py, the real merge trial (runMergeTrial and its scan step) fails the
// candidate's build on it, and the real gate reports it. Run it as a protected scenario producer
// (`node --import tsx tests/helpers/v3-candidate-gate-scan.ts MODE`) or call scanFixtureGate from a test.
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { defaultChildRun } from '../../src/child-runner.js';
import { candidateGate } from '../../src/daemon/v3-candidate-gate.js';
import { runMergeTrial } from '../../src/merge-writer/executor.js';
import { runSecretScan, secretScanCacheDirectory } from '../../src/merge-writer/secret-scan.js';

/** Built at run time, so no literal here looks like a credential. */
export const scanFixtureValue = 'mwsyn' + 'Zq4'.repeat(8);
/** finding: the current trial with its JSON report; unsafe: a finding outside the repository; upgraded: an older trial without the report; unavailable: no scanner. */
type ScanFixtureMode = 'finding' | 'unsafe' | 'upgraded' | 'unavailable';

const key = 'api' + '_key';
const stub = (file: string) => {
  const report = [{ RuleID: 'generic-api-key', Description: 'synthetic ' + scanFixtureValue, StartLine: 1844, EndLine: 1844, Line: `${key} = ${scanFixtureValue}`,
    Match: `${key} = ${scanFixtureValue}`, Secret: scanFixtureValue, File: file, Fingerprint: `${'0'.repeat(40)}:${file}:generic-api-key:1844`, Tags: [scanFixtureValue] }];
  return `#!/bin/sh
report=
while [ $# -gt 0 ]; do
  if [ "$1" = --report-path ]; then report=$2; shift; fi
  shift
done
if [ -n "$report" ]; then
  cat > "$report" <<'EOF'
${JSON.stringify(report)}
EOF
fi
echo "Finding:     ${key} = ${scanFixtureValue}"
echo "Secret:      ${scanFixtureValue}"
echo "WRN leaks found: 1"
exit 1
`;
};

/** The real candidate gate's exit code for a candidate whose trial build stops at the secret scan, on synthetic offline data. */
export async function scanFixtureGate(mode: ScanFixtureMode): Promise<number> {
  const scratch = mkdtempSync(join(tmpdir(), 'mw-scan-fixture-'));
  try {
    const root = join(scratch, 'repo');
    mkdirSync(join(root, 'e2e/cases'), { recursive: true });
    const git = (...args: string[]) => execFileSync('git', ['-c', 'user.name=Test', '-c', 'user.email=test@example.invalid', ...args], { cwd: root, encoding: 'utf8' }).trim();
    const write = (name: string, value: unknown) => writeFileSync(join(root, name), JSON.stringify(value));
    git('init', '-q');
    for (const id of ['smoke', 'checkout', 'refund'])
      write(`e2e/cases/${id}.json`, { id, title: id, target: 'any', steps: [{ kind: 'command', name: 'Verify', run: 'node --version' }] });
    write('mainworks.json', { gate: { core: ['smoke', 'checkout'] } });
    git('add', '.');
    git('commit', '-qm', 'verified');
    const base = git('rev-parse', 'HEAD');
    mkdirSync(join(root, 'v3/tests'), { recursive: true });
    writeFileSync(join(root, 'v3/tests/review-bridge.py'), '# synthetic offline fixture\n');
    git('add', '.');
    git('commit', '-qm', 'proposal');
    const env = { MW_SCENARIO_TREE: root, MW_REVISION: git('rev-parse', 'HEAD'), MW_ENVIRONMENT: 'candidate', MW_PROOFS: JSON.stringify(['e2e:refund']) };
    const cacheDirectory = secretScanCacheDirectory(join(scratch, 'managed'));
    if (mode !== 'unavailable') {
      mkdirSync(cacheDirectory, { recursive: true });
      writeFileSync(join(cacheDirectory, 'gitleaks'), stub(mode === 'unsafe' ? '/home/alice/review-bridge.py' : 'v3/tests/review-bridge.py'), { mode: 0o700 });
    }
    // The real merge trial runs here (GY-6104): runMergeTrial places the attempt, its scan step runs the real runSecretScan
    // against the stand-in scanner, and the verdict or runner failure reaches the gate as the trial reports it — nothing here
    // fabricates a TrialRun. `upgraded` stands for an older installed trial whose scan wrote no private JSON report.
    return await candidateGate(base, env, input => runMergeTrial({
      ...input, retries: 0,
      secretScan: scanInput => runSecretScan({
        ...scanInput, cacheDirectory, run: defaultChildRun,
        download: async () => { throw new Error('offline fixture: nothing is downloaded'); },
        ...(mode === 'upgraded' ? { report: false } : {}),
      }),
    }));
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    process.exitCode = await scanFixtureGate((process.argv[2] ?? 'finding') as ScanFixtureMode);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 75;
  }
}
