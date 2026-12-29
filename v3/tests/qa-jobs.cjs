const os = require('node:os')

// MW_QA_SERIAL=1 runs one group at a time. Otherwise at most four run at once, bounded by cores and memory.
module.exports = function jobCount(count) {
  if (process.env.MW_QA_SERIAL === '1') return 1
  if (process.env.MW_QA_JOBS) {
    const requested = Number(process.env.MW_QA_JOBS)
    if (!Number.isInteger(requested) || requested < 1) throw Error('MW_QA_JOBS must be a positive integer')
    return Math.min(count, requested)
  }
  const cores = os.availableParallelism ? os.availableParallelism() : os.cpus().length
  const memory = Math.floor(os.totalmem() / 2 ** 30)
  return Math.max(1, Math.min(count, 4, cores < 2 ? 1 : Math.max(2, Math.floor(cores / 2)), memory))
}
