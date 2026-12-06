// GY-5004: accounts that name no home read their runtime's one default login home, and host-level
// account records are keyed by login home, so two test files with such accounts would share one
// record under the suite's host-accounts directory. Each test file process keeps its own; a process
// it starts inherits that directory, as the real host's sessions share theirs.
if (process.env.NODE_TEST_CONTEXT && process.env.MAINWORKS_HOST_ACCOUNTS && !process.env.MAINWORKS_HOST_ACCOUNTS_FILE) {
  process.env.MAINWORKS_HOST_ACCOUNTS_FILE = String(process.pid);
  process.env.MAINWORKS_HOST_ACCOUNTS = require('node:path').join(process.env.MAINWORKS_HOST_ACCOUNTS, `file-${process.pid}`);
}
