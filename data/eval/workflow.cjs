// node data/eval/workflow.cjs tmp/baseline-workflow.log tmp/after-workflow.log
// Optional --domains=deposit,consumer selects matching rows in full and filtered logs.
// Input: go test -v (not -json), repeat_live_test.go suites.
// Don't print model arguments, draft text, prompts or raw provider errors.
const fs = require("node:fs")
const assert = require("node:assert/strict")

const domains = ["contract", "deposit", "traffic", "consumer"]
const count = (items, test) => items.filter(test).length
const sum = (items, value) => items.reduce((n, x) => n + value(x), 0)

// Replay ordinary search results only. This intentionally excludes exact
// lookups from the seen set so the same metric works with older logs.
function searchYield(steps) {
  const seen = new Set()
  let empty = 0, overlap = 0, exactMiss = 0, exact = 0
  for (const step of steps) {
    const hits = step.hits || []
    if (step.kind === "lookup_statute") {
      exact++
      if (!hits.length) exactMiss++
    }
    if (step.kind !== "search_statutes") continue
    const before = seen.size
    for (const hit of hits) seen.add(hit.id)
    const gain = seen.size - before
    if (!gain) empty++
    if (hits.length && gain * 4 <= hits.length) overlap++
  }
  return { empty, overlap, exactMiss, exact }
}

function read(file) {
  const samples = new Map()
  const events = new Map()
  let suite
  for (const line of fs.readFileSync(file, "utf8").split(/\r?\n/)) {
    const start = line.match(/=== RUN\s+Test(Wage|CrossDomain)RepeatLive/)
    if (start) suite = start[1]
    const result = line.match(/RESULT (\d+) (\w+) (\{.+\})/)
    if (result) {
      assert(suite, "missing suite header")
      const [, index, code, raw] = result
      const key = suite + index
      assert(!samples.has(key), "duplicate sample")
      const domain = suite === "Wage" ? "wage" : domains[index % domains.length]
      const r = JSON.parse(raw)
      samples.set(key, {
        ...searchYield(r.process?.steps || []),
        domain, code, id: r.run_id, status: r.status, stop: r.stop_reason,
        release: r.corpus_release_id, ms: r.process?.duration_ms,
      })
    }
    // Concurrent samples may finish between the two t.Logf calls.
    const summary = line.match(/sample=(\d+) release=(\S*) code=(\S+) status=(\S+) stop=(\S+) tokens=(\d+)/)
    if (summary) {
      const [, index, release, code, status, stop, tokens] = summary
      const row = samples.get(suite + index)
      assert(row && row.tokens === undefined && row.release === release &&
        row.code === code && row.status === status && row.stop === stop, "inconsistent sample")
      row.tokens = Number(tokens)
    }
    if (line.trimStart().startsWith('{"time"')) {
      const e = JSON.parse(line)
      if (!events.has(e.run_id)) events.set(e.run_id, [])
      events.get(e.run_id).push(e)
    }
  }
  const rows = [...samples.values()].filter(r => selected.includes(r.domain))
  assert.equal(new Set(rows.map(r => r.id)).size, expected, "expected ten distinct runs per selected domain")
  assert.equal(rows.length, expected)
  for (const r of rows) {
    const e = events.get(r.id)
    assert(e && Number.isFinite(r.tokens) && Number.isFinite(r.ms), "incomplete metrics")
    const tools = e.filter(v => v.stage === "tool")
    const finds = tools.filter(v => ["search_statutes", "lookup_statute"].includes(v.tool))
    r.mixed = count(e, v => v.validation_rule === "mixed")
    r.located = count(e, v => v.msg === "consultation mixed claim" && v.located > 0)
    r.searches = finds.length
    r.searchMS = sum(finds, v => v.duration_ms)
    r.calls = count(e, v => v.stage === "model")
    r.errors = count(tools, v => v.tool === "review_issues" && v.code === "invalid_arguments")
    r.revision = tools.some(v => v.code === "needs_review")
    r.completed = r.code === "ok" && r.stop === "completed" && r.status === "answered"
    r.whole = e.filter(v => v.msg === "consultation review coverage").at(-1)?.whole
  }
  return rows
}

function summarize(rows, domain) {
  const a = rows.filter(r => domain === "all" || domain === r.domain)
  assert.equal(a.length, domain === "all" ? expected : 10)
  const mean = (key, divisor = 1) => +(sum(a, r => r[key]) / a.length / divisor).toFixed(2)
  return {
    domain, runs: a.length, completed: count(a, r => r.completed),
    wholePassed: count(a, r => r.completed && r.whole === "passed"),
    timeout: count(a, r => r.stop === "timeout"),
    rejected: count(a, r => r.stop === "terminal_rejected"),
    modelError: count(a, r => r.stop === "model_error"),
    revised: count(a, r => r.revision), recovered: count(a, r => r.revision && r.completed),
    reviewErrors: sum(a, r => r.errors), calls: mean("calls"), searches: mean("searches"),
    tokens: mean("tokens"), seconds: mean("ms", 1000), searchSeconds: mean("searchMS", 1000),
  }
}

const files = process.argv.slice(2)
assert(files.length, "pass at least one verbose repeat log")
const names = ["wage", ...domains]
const selected = files[0].startsWith("--domains=") ? files.shift().slice("--domains=".length).split(",") : names
assert(files.length && selected.every(d => names.includes(d)) && new Set(selected).size === selected.length,
  "supply unique known domains and at least one log")
const expected = selected.length * 10
const groups = files.map(read)
const releases = new Set(groups.flat().map(r => r.release))
assert(releases.size === 1 && [...releases][0], "missing or inconsistent corpus release")
groups.forEach((rows, i) => {
  console.log(files[i], "release", rows[0].release)
  console.table([...selected, "all"].map(d => summarize(rows, d)))
  console.table(selected.map(domain => {
    const a = rows.filter(r => r.domain === domain)
    return { domain, regular: sum(a, r => r.searches - r.exact), noNew: sum(a, r => r.empty),
      overlap: sum(a, r => r.overlap), exact: sum(a, r => r.exact), exactMiss: sum(a, r => r.exactMiss),
      mixed: sum(a, r => r.mixed), located: sum(a, r => r.located) }
  }))
})
