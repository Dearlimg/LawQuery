'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const { test } = require('node:test');
const { chromium } = require(process.env.LAWQUERY_BROWSER_PACKAGE || 'playwright-core');

test('preview an account preference, replace, edit and forget it', async t => {
  const browser = await chromium.launch({ channel: process.env.LAWQUERY_BROWSER_CHANNEL || 'msedge' });
  t.after(() => browser.close());
  for (const width of [1280, 375]) {
    const page = await browser.newPage({ viewport: { width, height: 820 }, reducedMotion: 'reduce' });
    page.setDefaultTimeout(5000);
    const errors = [];
    page.on('pageerror', error => errors.push(error));
    const quote = '以后请先说结论';
    const suggestion = { kind: 'structure', scope: 'account', quote };
    const turn = {
      message_id: '9', message: quote + '。本案押金八百元。',
      result: {
        route: 'agent', run_id: 'simulated', status: 'needs_clarification', memory_suggestion: suggestion,
        issues: [{ text: '是哪一种押金？', status: 'needs_clarification', citation_ids: [] }], citations: [],
      },
    };
    let profile = [{ id: '7', scope: 'account', kind: 'structure', text: '先列步骤', revision: 1 }];
    let preview;
    await page.route('http://localhost/**', async route => {
      const request = route.request();
      const url = new URL(request.url());
      const ok = data => route.fulfill({ json: { code: 'ok', data } });
      if (url.pathname === '/workspace' || url.pathname.startsWith('/assets/')) {
        const file = url.pathname === '/workspace' ? 'index.html' : url.pathname;
        return route.fulfill({ path: path.join(__dirname, 'static', file) });
      }
      switch (url.pathname) {
        case '/api/v1/auth/session': return ok({ mode: 'account', csrf_token: 'test' });
        case '/api/v1/conversations/current': return ok({ id: '5', turns: [turn] });
        case '/api/v1/conversations': return ok({ items: [{ id: '5', title: '测试' }] });
        case '/api/v1/memory-proposals':
          preview = request.postDataJSON();
          return ok({ ...preview, id: 'test', previous: profile[0] });
        case '/api/v1/memories':
          if (request.method() === 'POST') {
            profile = [{ ...preview, id: '8', revision: 1 }];
            return ok(profile[0]);
          }
          return ok({ items: url.searchParams.get('scope') === 'account' ? profile : [] });
        case '/api/v1/memories/8':
          if (request.method() === 'DELETE') profile = [];
          else profile[0].text = request.postDataJSON().text;
          return ok(null);
        default: return route.abort();
      }
    });
    await page.goto('http://localhost/workspace');
    const click = name => page.getByRole('button', { name, exact: true }).click();
    await click('查看记忆建议');
    await click('预览记忆');
    await page.getByText('将替换原偏好「先列步骤」').waitFor();
    assert.equal(profile[0].text, '先列步骤');
    assert.deepEqual(preview, { scope: 'account', kind: 'structure', conversation_id: '5', message_id: '9', text: quote });
    const dialog = page.locator('#memory-dialog');
    assert.equal(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth), true);
    await click('确认保存');
    await page.getByText('已保存账号偏好，下次咨询生效。').waitFor();
    const field = page.getByLabel('结构记忆内容');
    assert.equal(await field.inputValue(), quote);
    await field.fill('请分点说明');
    await click('保存修改');
    await page.getByText('已更新记忆。').waitFor();
    assert.equal(await field.inputValue(), '请分点说明');
    await click('删除记忆');
    await page.getByText('已删除记忆。').waitFor();
    assert.equal(await field.count(), 0);
    await click('关闭长期记忆');
    assert.deepEqual(errors, []);
    await page.close();
  }
});
