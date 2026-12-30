'use strict';

// Offline browser regression. Use playwright-core with an installed Chromium.
const assert = require('node:assert/strict');
const path = require('node:path');
const { test } = require('node:test');
const { chromium } = require(process.env.LAWQUERY_BROWSER_PACKAGE || 'playwright-core');

test('Browse indexed topics, law and appended article', async t => {
  const browser = await chromium.launch({ channel: process.env.LAWQUERY_BROWSER_CHANNEL || 'msedge' });
  t.after(() => browser.close());
  for (const width of [1280, 375]) {
    const page = await browser.newPage({ viewport: { width, height: 820 } });
    page.setDefaultTimeout(5000);
    let input;
    const turns = [{ message: '已有问题', result: { run_id: 'old', route: 'agent', status: 'answered', issues: [] } }];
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

      if (file === '/api/v1/corpus/graph') return route.fulfill({ json: envelope({
        snapshot: '7', verified_on: '2026-12-01',
        nodes: [{ topic: 'labor', title: '示例法', articles: ['47-1'] }],
      }) });
      if (file !== '/api/v1/consultations') return route.abort();
      input = route.request().postDataJSON();
      return route.fulfill({ json: envelope({ route: 'source_lookup', status: 'answered', issues: [] }) });
    });
    await page.goto('https://lawquery.test/workspace?mode=source');
    const plane = page.locator('.graph-plane');
    await page.getByRole('button', { name: '放大', exact: true }).click();
    assert.match(await plane.getAttribute('style'), /scale\(1\.25\)/);
    await page.locator('.graph-controls').getByText('复位').click();
    assert.match(await plane.getAttribute('style'), /scale\(1\)/);
    for (const label of ['劳动用工', '示例法', '第47条之1']) {
      await page.locator('.graph-node').filter({ hasText: label }).waitFor();
      assert.equal(await page.locator('#composer').isVisible(), false);
      assert.equal(await page.locator('.graph-map path').count(), 1);
      assert.ok(await page.evaluate(() => stage.scrollWidth <= stage.clientWidth));
      await page.locator('.graph-node').click();
    }
    await page.locator('#graph-toggle').click();
    assert.equal(await page.locator('#conversation').isVisible(), false);
    assert.equal(input.statute_name, '示例法');
    assert.equal(input.applicable_date, '2026-12-01');
    assert.equal(input.article, '第47条之1');
    assert.equal(await page.locator('.graph-node').isVisible(), true);
  }
});
