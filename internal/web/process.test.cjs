'use strict';

const assert = require('node:assert/strict');
const { createServer } = require('node:http');
const fs = require('node:fs');
const path = require('node:path');
const { test } = require('node:test');
const { chromium } = require(process.env.LAWQUERY_BROWSER_PACKAGE || 'playwright-core');

const message = '公司拖欠工资，我在西安，想了解可以向哪里反映？';
const query = '拖欠工资 劳动报酬';
const hits = [
  { id: 'a', title: '中华人民共和国劳动合同法', article: '30' },
  { id: 'b', title: '中华人民共和国劳动法', article: '50' },
];
const links = [
  { title: '西安市劳动保障维权机构（模拟页面）', url: 'https://example.gov.cn/contact' },
  { title: '无效链接', url: 'https://example.gov.cn.invalid/contact' },
];
const steps = [
  { kind: 'model', duration_ms: 1800 },
  { kind: 'search_statutes', hits, duration_ms: 260 },
  { kind: 'model', duration_ms: 1250 },
  { kind: 'get_evidence', hits: [hits[0]] },
  { kind: 'model', duration_ms: 1600 },
  { kind: 'web_search', scope: '西安 · 劳动监察投诉电话', links, duration_ms: 1100 },
  { kind: 'model', duration_ms: 2100 },
  { kind: 'submit_answer', summary: '2 段通过复核', duration_ms: 2800 },
].map((step, index) => ({ index, state: 'done', duration_ms: 0, ...step }));
const answer = {
  run_id: 'test', route: 'agent', status: 'answered', stop_reason: 'completed',
  process: { duration_ms: 11023, steps },
  issues: [
    { status: 'answered', text: '先整理每个月的应发工资和实际到账金额，保留工资条、银行流水和催款记录。', citation_ids: ['a'] },
    { status: 'needs_clarification', text: '你在西安哪个区工作？可以据此再核对当地的受理机构。' },
  ],
  citations: [{ ...hits[0], excerpt: '模拟原文' }],
  web_references: [{ ...links[0], checked_at: '2026-12-14T00:00:00Z' }],
};

test('live activities, results, interruption and historical replay', async t => {
  const browser = await chromium.launch({ channel: process.env.LAWQUERY_BROWSER_CHANNEL || 'msedge' });
  t.after(() => browser.close());
  let stream, turns;
  const envelope = data => JSON.stringify({ code: 'ok', data });
  const server = createServer((req, res) => {
    if (req.url === '/api/v1/auth/session') return res.end(envelope({ csrf_token: 'fixture' }));
    if (req.url === '/api/v1/conversations/current') return res.end(envelope({ turns }));
    if (req.url === '/api/v1/consultations') {
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      res.write('event: progress\ndata: {"stage":"accepted"}\n\n');
      stream = res;
      return;
    }
    const file = req.url === '/workspace' ? 'index.html' : req.url;
    if (file !== 'index.html' && !/^\/assets\/[\w.-]+$/.test(file)) return res.writeHead(404).end();
    const types = { '.html': 'text/html', '.css': 'text/css', '.js': 'text/javascript', '.svg': 'image/svg+xml' };
    res.setHeader('Content-Type', types[path.extname(file)] + '; charset=utf-8');
    res.end(fs.readFileSync(path.join(__dirname, 'static', file)));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => { server.closeAllConnections(); server.close(); });
  for (const width of [1280, 375]) {
    turns = [];
    const page = await browser.newPage({ viewport: { width, height: 900 }, reducedMotion: 'reduce' });
    const errors = [];
    page.on('pageerror', err => errors.push(err.message));
    page.setDefaultTimeout(5000);
    const capture = async name => {
      if (process.env.LAWQUERY_SCREENSHOTS) {
        await page.screenshot({ path: path.join(process.env.LAWQUERY_SCREENSHOTS, name + '-' + width + '.png') });
      }
    };
    await page.goto('http://127.0.0.1:' + server.address().port + '/workspace');
    const start = async () => {
      await page.locator('#message').fill(message);
      await page.locator('#send').click();
      await page.locator('#stop-run:enabled').waitFor();
    };
    await start();
    let seq = 0;
    const part = p => stream.write('id: ' + (++seq) + '\ndata: ' + JSON.stringify(p) + '\n\n');
    const activity = step => part({ type: 'activity', activity: step });
    const trace = page.locator('.process').last();
    const rows = trace.locator('.process-step');
    steps[1].kind = width === 375 ? "lookup_statute" : "search_statutes";
    for (const step of steps.slice(0, 6)) {
      activity({ index: step.index, kind: step.kind, state: 'running' });
      if (step.index === 1) {
        part({ type: 'retrieval-start', query, queryId: 'q' });
        part({ type: 'retrieval-summary', queryId: 'q', hits });
      }
      activity(step);
    }
    part({ type: 'reasoning-delta', delta: '内部推理' });
    activity({ index: 6, kind: 'model', state: 'running' });
    await trace.getByText('正在思考').waitFor();
    part({ type: 'start-step' });
    part({ type: 'text-delta', issueIndex: 0, delta: '首段待核实' });
    part({ type: 'text-delta', issueIndex: 1, delta: '次段待核实' });
    await page.getByText('次段待核实').waitFor();
    assert.equal(await page.locator('.draft-label').count(), 1);
    part({ type: 'finish-step' });
    part({ type: 'text-reset' });
    await page.getByText('首段待核实').waitFor({ state: 'detached' });
    assert.equal(await rows.count(), 7);
    assert.equal(await page.locator('.answer-body').count(), 0);
    assert.doesNotMatch(await trace.textContent(), /内部推理|无效链接/);
    await rows.nth(1).locator('summary').click();
    await rows.nth(5).locator('summary').click();
    assert.equal(await trace.locator('a').count(), 1);
    assert.equal(await trace.locator('.citation-marker').count(), 0);
    await capture('live');
    activity(steps[6]);
    activity({ index: 7, kind: 'submit_answer', state: 'running', summary: '正在复核 2 段答复与依据' });
    await trace.getByText('正在复核 2 段答复与依据').waitFor();
    activity(steps[7]);
    turns.push({ message, result: answer });
    stream.end('event: result\ndata: ' + envelope(answer) + '\n\n');
    for (const replay of [false, true]) {
      if (replay) await page.reload();
      await page.locator('.answer-body').waitFor();
      assert.equal(await trace.evaluate(node => node.open), false);
      assert.match(await trace.locator(':scope > summary').textContent(), /用时 11 秒 · 检索 1 次 · 联网 1 次/);
      if (!replay) await capture('answer');
      await trace.locator(':scope > summary').click();
      assert.equal(await rows.count(), steps.length);
      assert.equal((await trace.textContent()).includes(query), !replay);
      await rows.nth(1).locator('summary').click();
      assert.match(await rows.nth(1).innerText(), /已引用.*未引用/s);
      assert.equal(await trace.evaluate(node => node.scrollWidth <= node.clientWidth), true);
      if (!replay) await capture('expanded');
      await rows.nth(1).locator('.citation-marker').click();
      assert.match(await page.locator('dialog[open]').textContent(), /模拟原文/);
      await page.keyboard.press('Escape');
    }
    await start();
    const partial = { ...answer, stop_reason: 'terminal_rejected', issues: [
      answer.issues[0], { status: 'insufficient_evidence', text: '这部分尚未核实。' },
      { status: 'insufficient_evidence', text: '这部分尚未核实。' },
    ] };
    stream.end('event: result\ndata: ' + envelope(partial) + '\n\n');
    const gaps = page.getByText('这部分尚未核实。', { exact: true });
    await gaps.first().waitFor();
    assert.equal(await gaps.count(), 1);
    assert.match(await trace.locator(':scope > summary').textContent(), /部分已核实/);
    await start();
    const advice = { ...partial, status: 'guidance', citations: [], issues: [
      { status: 'guidance', text: '把每月应发和实发金额列成表。', citation_ids: [] },
      { status: 'insufficient_evidence', text: '另有 2 项判断未能核实，已省略。', citation_ids: [] },
    ] };
    stream.end('event: result\ndata: ' + envelope(advice) + '\n\ndata: [DONE]\n\n');
    await page.getByText('把每月应发和实发金额列成表。').waitFor();
    assert.match(await trace.locator(':scope > summary').textContent(), /已提供建议.*部分.*未核实/);
    await start();
    activity({ index: 0, kind: 'web_search', state: 'unavailable', summary: '未获得可核对的官方网页' });
    activity({ index: 1, kind: 'submit_answer', state: 'failed', summary: '单段答复超过 600 个字符' });
    await trace.getByText('单段答复超过 600 个字符').waitFor();
    activity({ index: 2, kind: 'model', state: 'running' });
    await trace.getByText('正在思考').waitFor();
    stream.end('event: result\ndata: ' + envelope({ run_id: 'cancel', route: 'agent', status: 'cancelled' }) + '\n\n');
    await page.getByText('已停止本次请求。', { exact: true }).first().waitFor({ state: 'attached' });
    assert.match(await trace.locator(':scope > summary').textContent(), /已停止.*联网未获结果/);
    await trace.locator(':scope > summary').click();
    assert.match(await trace.innerText(), /未获得可核对的官方网页/);
    assert.equal(await trace.locator('[data-state="running"]').count(), 0);
    assert.deepEqual(errors, []);
    await page.close();
  }
});
