'use strict';

// Offline browser regression. Use playwright-core with an installed Chromium.
const assert = require('node:assert/strict');
const path = require('node:path');
const { test } = require('node:test');
const { chromium } = require(process.env.LAWQUERY_BROWSER_PACKAGE || 'playwright-core');

const answer = {
  run_id: 'example', route: 'agent', status: 'answered', stop_reason: 'completed',
  issues: [
    { status: 'guidance', text: '先整理材料。' },
    { status: 'needs_clarification', text: '先确认。' },
    { topic: 'labor', status: 'answered', text: '甲。', citation_ids: ['a'] },
    { status: 'insufficient_evidence', text: '地址未核实。' },
    { topic: 'contract', status: 'answered', text: '乙。', citation_ids: ['b'] },
    { status: 'needs_review', text: '期限待查。' },
    { topic: 'labor', status: 'answered', text: '丙。', citation_ids: ['a'] },
  ],
  citations: [{ id: 'a', title: '证据甲', excerpt: '原文甲' }, { id: 'b', title: '证据乙' }],
};

test('Agent order, gaps and inline sources survive stream completion and replay', async t => {
  const browser = await chromium.launch({ channel: process.env.LAWQUERY_BROWSER_CHANNEL || 'msedge' });
  t.after(() => browser.close());
  for (const width of [1280, 375]) {
    const page = await browser.newPage({ viewport: { width, height: 820 } });
    page.setDefaultTimeout(5000);
    const turns = [];
    const envelope = data => ({ code: 'ok', data });
    await page.route('**/*', route => {
      const url = new URL(route.request().url());
      if (url.origin !== 'https://lawquery.test') return route.abort();
      const file = url.pathname;
      if (file === '/workspace' || /^\/assets\/[\w.-]+$/.test(file)) {
        return route.fulfill({ path: path.join(__dirname, 'static', file === '/workspace' ? 'index.html' : file) });
      }
      if (file === '/api/v1/auth/session') return route.fulfill({ json: envelope({ csrf_token: 'fixture' }) });
      if (file === '/api/v1/conversations/current') return route.fulfill({ json: envelope({ turns }) });
      if (file !== '/api/v1/consultations') return route.abort();
      turns.push({ message: '测试问题', result: answer });
      const parts = [
        { type: 'start-step' }, { type: 'text-delta', delta: '被退回的草稿' },
        { type: 'finish-step' }, { type: 'text-reset' },
        { type: 'start-step' }, { type: 'text-delta', delta: '修订稿' }, { type: 'finish-step' }, { type: 'finish' },
      ];
      const frames = parts.map((part, i) => 'id: ' + (i + 1) + '\ndata: ' + JSON.stringify(part) + '\n\n');
      const body = frames.join('') + 'event: result\ndata: ' + JSON.stringify(envelope(answer)) + '\n\ndata: [DONE]\n\n';
      return route.fulfill({ contentType: 'text/event-stream', body });
    });
    await page.goto('https://lawquery.test/workspace');
    await page.locator('#message').fill('测试问题');
    await page.locator('#send').click();
    for (const replay of [false, true]) {
      if (replay) await page.reload();
      const body = page.locator('.answer-body');
      assert.equal(await body.textContent(), '先整理材料。先确认。甲。1地址未核实。乙。2期限待查。丙。1');
      assert.equal(await page.locator('.draft-history').count(), 0);
      assert.doesNotMatch(await page.locator('body').textContent(), /被退回的草稿|修订稿|生成草稿/);
      await body.locator('.citation-marker').last().click();
      assert.match(await page.locator('dialog[open]').textContent(), /原文甲/);
      await page.keyboard.press('Escape');
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    }
    await page.close();
  }
});
