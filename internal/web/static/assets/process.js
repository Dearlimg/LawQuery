'use strict';

const activityTypes = new Map(Object.entries({
  model: ['mark', '模型思考', '正在思考'],
  search_statutes: ['search', '检索法规库', '正在检索法规库'],
  get_evidence: ['book', '调取原文', '正在调取原文'],
  search_cases: ['search', '检索类案', '正在检索类案'],
  open_page: ['book', '阅读官网正文', '正在阅读官网正文'],
  web_search: ['globe', '联网搜索', '正在搜索官方网页'],
  calculate_values: ['calculate', '数值计算', '正在计算'],
  list_statutes: ['book', '查看法规目录', '正在查看法规目录'],
  lookup_statute: ['search', '精查法条', '正在精查法条'],
  signal_danger: ['info', '安全提示', '正在核对安全提示'],
  review_answer: ['book', '复核答复', '正在复核答复'],
  submit_answer: ['check', '提交答复', '正在校验答复'],
  tool: ['info', '调用工具', '正在调用工具'],
}));

function officialURL(value) {
  const href = validSourceURL(value);
  if (!href) return null;
  const url = new URL(href);
  return url.protocol === 'https:' && !url.port && url.hostname.endsWith('.gov.cn') ? url : null;
}

function officialLink(ref) {
  const url = officialURL(ref.url);
  if (!url) return null;
  const link = element('a', '', ref.title || url.hostname);
  Object.assign(link, { href: url.href, target: '_blank', rel: 'noopener noreferrer' });
  return link;
}

function elapsedTime(ms) {
  if (ms < 1000) return '不到 1 秒';
  const seconds = Math.floor(ms / 1000);
  return (seconds >= 60 ? Math.floor(seconds / 60) + ' 分 ' : '') + seconds % 60 + ' 秒';
}

function processStatus(result) {
  if (!result) return '结果未确认';
  if (isCancelled(result)) return '已停止';
  if (result.stop_reason === 'timeout') return '已超时';
  if (['terminal_rejected', 'model_budget', 'token_budget', 'tool_budget'].includes(result.stop_reason)) {
    if (result.issues?.some(issue => issue.status === 'answered')) return '部分已核实';
    if (result.issues?.some(issue => issue.status === 'guidance')) return '已提供建议，部分内容未核实';
  }
  if (result.status === 'service_unavailable' || (result.stop_reason && result.stop_reason !== 'completed')) {
    return '未完成';
  }
  return '';
}

function resultList(step, refs) {
  const list = element('ul', 'process-results');
  if (step.links?.length) {
    for (const ref of step.links || []) {
      const link = officialLink(ref);
      if (!link) continue;
      link.append(icon('external'));
      const row = element('li');
      row.append(link, element('small', '', link.hostname));
      list.append(row);
    }
  }
  for (const hit of step.hits || []) {
    const article = /^\d+$/.test(hit.article) ? '第' + hit.article + '条' : hit.article;
    const row = element('li', '', [hit.title, article].filter(Boolean).join(' · '));
    if (refs) {
      const cited = refs.cited.has(hit.id);
      row.append(element('small', '', cited ? '已引用' : '未引用'));
      if (cited) row.append(citationMarker(refs.cards.get(hit.id), refs.verifiedOn));
    }
    list.append(row);
  }
  return list;
}

function isStatuteSearch(step) {
  return step?.kind === 'search_statutes' || step?.kind === 'lookup_statute';
}

function activitySummary(step, count, refs) {
  if (step.state !== 'done') return step.summary || (step.state === 'running' ? '' : '未完成');
  if (step.kind === 'search_cases') return [(step.hits?.length || 0) + ' 条库内案例', step.links?.length && step.links.length + ' 条官网线索'].filter(Boolean).join(' · ');
  if (isStatuteSearch(step)) {
    const used = refs && step.hits?.filter(hit => refs.cited.has(hit.id)).length;
    return [step.summary, count ? count + ' 条候选' : '未找到候选', used && '引用 ' + used + ' 条'].filter(Boolean).join(' · ');
  }
  if (step.kind === 'get_evidence' && count) return '已获取 ' + count + ' 条';
  if (step.kind === 'web_search') return count ? count + ' 个官方网页' : step.summary || '未获得可核对的官方网页';
  return step.summary || '';
}

function activityRow(step, query, refs) {
  const [symbol, name, active] = activityTypes.get(step.kind) || activityTypes.get('tool');
  const running = step.state === 'running';
  const item = element('li', 'process-step');
  item.dataset.state = step.state;
  const list = resultList(step, refs);
  const count = list.childElementCount;
  const line = element(count ? 'summary' : 'div', 'process-line');
  const label = element('span', 'process-label', running ? active : name);
  if (query || step.scope) label.append(element('span', 'process-query', query || step.scope));
  const warning = ['failed', 'revision', 'unavailable', 'stopped'].includes(step.state);
  line.append(icon(warning ? 'info' : symbol), label);
  const summary = activitySummary(step, count, refs);
  if (summary) line.append(element('span', 'process-outcome', summary));
  if (count) line.append(icon('chevron'));
  if (!running && step.duration_ms >= 100) {
    const duration = step.duration_ms < 60000 ? (step.duration_ms / 1000).toFixed(1) + ' 秒' : elapsedTime(step.duration_ms);
    line.append(element('small', 'process-time', duration));
  }
  if (count) {
    const details = element('details');
    details.append(line, list);
    item.append(details);
  } else {
    item.append(line);
  }
  return item;
}

// A step's index is local to this turn. Updates replace only that row, so
// opening an earlier source list never interferes with later events.
class ProcessView {
  constructor() {
    this.root = element('details', 'process');
    this.root.hidden = true;
    this.root.open = true;
    this.label = element('span');
    const summary = element('summary');
    summary.append(this.label, icon('chevron'));
    this.list = element('ol', 'process-list');
    this.root.append(summary, this.list);
    this.steps = new Map();
    this.queries = new Map();
    this.started = performance.now();
  }

  update(step) {
    if (!Number.isSafeInteger(step?.index) || step.index < 0) return;
    this.latest = step;
    const row = activityRow(step, this.queries.get(step.index));
    if (this.steps.has(step.index)) this.steps.get(step.index).row.replaceWith(row);
    else this.list.append(row);
    this.steps.set(step.index, { row, step });
    if (this.root.hidden) {
      this.root.hidden = false;
      this.timer = setInterval(() => this.tick(), 1000);
    }
    this.tick();
    maybeScroll();
  }

  tick() {
    const measured = [...this.steps.values()].reduce((ms, entry) => ms + (entry.step.duration_ms || 0), 0);
    const elapsed = Math.max(measured, performance.now() - this.started);
    this.label.textContent = '处理过程 · 已用时 ' + elapsedTime(elapsed);
  }

  // Older streams carry only retrieval events. Keep these usable without
  // adding a second row when the server also sends the public activity.
  retrieval(part) {
    if (part.type === 'retrieval-start') {
      const last = this.latest;
      const current = isStatuteSearch(last) && last.state === 'running' ? last :
        { index: this.steps.size, kind: 'search_statutes', state: 'running' };
      this.queries.set(current.index, part.query);
      this.search = current;
      this.update(current);
    } else if (this.search && this.search === this.latest && !this.hasActivity) {
      this.update({ ...this.search, state: 'done', hits: part.hits, duration_ms: part.durationMs });
      this.search = null;
    }
  }

  finish(result, refs) {
    clearInterval(this.timer);
    const process = result?.process;
    const steps = process?.steps || [...this.steps.values()].map(entry => entry.step);
    if (!steps.length) return null;
    const elapsed = process?.duration_ms ?? performance.now() - this.started;
    const searches = steps.filter(step => isStatuteSearch(step) || step.kind === 'search_cases').length;
    const web = steps.filter(step => step.kind === 'web_search' && step.network !== false && step.state !== 'failed');
    const reads = steps.filter(step => step.kind === 'open_page' && step.network).length;
    const hasPages = web.some(step => step.links?.some(ref => officialURL(ref.url)));
    const webStatus = hasPages ? '联网 ' + web.length + ' 次' : '联网未获结果';
    this.label.textContent = ['处理过程', processStatus(result), '用时 ' + elapsedTime(elapsed),
      searches && '检索 ' + searches + ' 次', web.length && webStatus, reads && '打开网页 ' + reads + ' 次'].filter(Boolean).join(' · ');
    this.list.replaceChildren();
    for (const step of steps) {
      const final = step.state === 'running' ? { ...step, state: 'stopped', summary: '未收到结果' } : step;
      this.list.append(activityRow(final, this.queries.get(step.index), refs));
    }
    this.root.hidden = false;
    this.root.open = false;
    return this.root;
  }
}
