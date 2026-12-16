// Run with the restored V2 project's dependencies and read-only database.
import {checkedWork,caseRepository} from './archive-source.mjs'
import {readFileSync,realpathSync} from 'node:fs'
import {pathToFileURL} from 'node:url'
const {trackedCases}=await import(pathToFileURL(process.cwd()+'/src/scenarios.ts'))
const release=await import(pathToFileURL(process.cwd()+'/src/release.ts'))
const {default:pg}=await import(pathToFileURL(process.cwd()+'/node_modules/pg/lib/index.js'))
const {Repo:configuredRepo}=JSON.parse(readFileSync(process.env.MW_PROJECT,'utf8'))
if(!configuredRepo)throw Error('Set MW_PROJECT to the destination V3 project file')
const projectRepo=realpathSync.native(configuredRepo)
const [repository,takenAt]=process.argv.slice(2)
if(!repository||!process.env.DATABASE_URL||!Number.isFinite(Date.parse(takenAt)))throw Error('Supply DATABASE_URL, repository and backup timestamp')
const db=new pg.Client({connectionString:process.env.DATABASE_URL,options:'-c default_transaction_read_only=on'})
try{
 await db.connect()
 await db.query('BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY')
 const read=path=>JSON.parse(readFileSync(path,'utf8'))
 const work=process.argv.includes('--work')?await checkedWork(db,repository,takenAt,
  read(process.env.MW_SOURCE_IDENTITY),read(process.env.MW_SOURCE_RECEIPT)):undefined
 const {cases,window}=await trackedCases(db,caseRepository(repository,work,release,process.argv.includes('--include-seeded')))
 const rows=cases.map(({id,title,category,e2e,runs,flaky,passRate,latest,staleRevision,lastFailure})=>({
  id,title,category,target:e2e?.target,required:e2e?.required,runs,flaky,passRate,
  result:latest?.result,at:latest?.at,sha:latest?.sha,environment:latest?.environment,
  stale:!!staleRevision,lastFailure:lastFailure?.at
 }))
 console.log(JSON.stringify({projectRepo,repository,takenAt,window,cases:rows,work}))
}finally{await db.end()}
