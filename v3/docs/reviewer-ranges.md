# Independent reviewer source ranges

Use the existing `read` reply with the exact assigned revision. A string
still requests a whole file. An explicit excerpt has this form.

```json
{"revision":"0123456789abcdef0123456789abcdef01234567","read":[{"path":"src/reader.py","offset":1024,"length":512,"excerpt":true},{"path":"src/writer.py","offset":0,"length":256,"excerpt":true}]}
```

Offsets count UTF-8 bytes from zero. Each
record identifies its revision, path, start, exclusive end, total bytes and
omitted bytes on both sides. EOF can shorten a request. The `encoding`
field is `utf-8` for text and `hex` for exact bytes that cannot be decoded
independently, including a split character. Request a wider interval to
see that character as text. Request further
intervals of the same file or other tracked files, including callers and
related flows outside the diff, before deciding. A previous whole-file
request still requires full coverage. Legacy remote range continuations
retain that obligation. A failed read or an oversized required briefing
ends the review without a verdict.

The limits remain four read turns, eight entries per turn, 65536 bytes per
entry, 262144 bytes per turn and 550000 serialized context characters.
The existing time, retry and spending limits apply throughout.
The shared launcher can omit previously delivered whole-file batches
when the next request would overflow. It names those paths in the prompt
and retains excerpts, the current batch and the full briefing. The gateway
requires a corrected excerpt read after a serving-bound refusal. It uses
the existing two repair turns. Unsafe paths and stale revisions fail closed.
Supply both full commit IDs through `MW_BASE` and `MW_REVISION`. Identical
IDs have an explicitly empty diff. The local launcher requires lowercase
IDs matching the checkout's storage format, 40 digits for SHA-1 or 64 for
SHA-256. The remote wrapper retains its 40-digit SHA-1 binding and requires
UTF-8 source blobs. If the local Git diff contains invalid UTF-8, the
launcher labels the entire diff as escaped UTF-8. Read `\\` as one literal
backslash and `\xHH` as one raw byte. All remaining text encodes as UTF-8.
The complete encoded diff, runner summaries and raw test evidence must fit
the same serialized context bound or the launch ends without a verdict.

After shared gates pass, the application operator can stage the matching
`review-launcher`, `review_reply.py` and optional `mw-launcher-context`
outside checkouts. Stage `review-source` on the checkout holder first,
then `entry.py` with `review_reply.py` on the gateway. Legacy frames keep
their original shape. Explicit excerpts use `excerpt:true` on the wire
and return the exact slice as hex. An older wrapper refuses this extension.
Roll back the gateway before the wrapper. Keep the existing private
configuration, retained refs, job binding, identities and ledger. Run the
offline launcher, context and bridge suites before pointing new reviews at
the staged versions. Roll back by restoring the previous versioned paths
for new jobs together. Leave active jobs and their reservations untouched.
