const assert = require('node:assert/strict');
const {chromium} = require(process.env.LAWQUERY_BROWSER_PACKAGE);
(async () => {
  const executablePath = process.env.LAWQUERY_BROWSER_EXECUTABLE;
  const browser = await chromium.launch(executablePath ? {executablePath} : {channel:'msedge'});
  try {
    const page = await browser.newPage({viewport:{width:1360,height:860}});
    await page.goto(process.argv[2]);
    await page.locator('#notice').waitFor({state:'hidden'});
    await page.locator('[data-mode="source_lookup"]').click();
    await page.getByLabel('法规名称').fill('住房租赁条例');
    await page.getByLabel('条文编号').fill('第十条');
    await page.getByRole('button',{name:'查询原文'}).click();
    await page.getByRole('button',{name:'查看引用 1'}).click();
    const source = page.locator('details[open] blockquote').first();
    await source.waitFor();
    const exactText = await source.textContent();
    assert.match(exactText, /押金/);
    await page.locator('[data-mode="agent"]').click();
    await page.getByLabel('咨询问题').fill('房东不归还押金怎么办');
    await page.getByRole('button',{name:'发送'}).click();
    await page.getByRole('button',{name:'查看引用 1'}).nth(1).click();
    const second = page.locator('details[open] blockquote').nth(1);
    await second.waitFor();
    assert.equal(await second.textContent(),exactText);
    const url = await page.getByRole('link',{name:'打开原始出处'}).last().getAttribute('href');
    assert.equal(new URL(url).host,'xzfg.moj.gov.cn');

    await page.locator('[data-mode="source_lookup"]').click();
    for (const [index, expected] of JSON.parse(process.argv[3]).entries()) {
      await page.getByLabel('法规名称').fill(expected.title);
      await page.getByLabel('条文编号').fill('第二条');
      await page.getByLabel('适用日期').fill(expected.date);
      await page.getByRole('button',{name:'查询原文'}).click();
      await page.getByRole('button',{name:'查看引用 1'}).nth(index + 2).click();
      const card = page.locator('details[open]').last();
      assert.ok((await card.locator('summary').textContent()).includes(expected.title));
      assert.equal(await card.locator('blockquote').textContent(), expected.excerpt);
      assert.equal(await card.getByText(`版本 ${expected.version_id}`,{exact:true}).count(), 1);
      assert.equal(await card.getByRole('link',{name:'打开原始出处'}).getAttribute('href'), expected.source_url);
    }
    console.log('Browser passed: official deposit citation and all three historical date checks.');
  } finally { await browser.close(); }
})().catch(error => { console.error(error); process.exitCode = 1; });
