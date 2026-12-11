'use strict';

const paths = {
  conversation: '/api/v1/conversations/current',
  consultations: '/api/v1/consultations',
  cancel: '/api/v1/consultations/cancel',
};

const routes = { agent: 'agent', source: 'source_lookup' };
const idempotencyKey = 'Idempotency-Key';
const entropyWords = 4;
const hexadecimalRadix = 16;
const hexDigitsPerWord = 8;
const compositionKeyCode = 229;
const inputLimits = { message: 2000, statute: 150, article: 48 };
const accepted = 202;
const svgNamespace = 'http://www.w3.org/2000/svg';

const codes = {
  ok: 'ok',
  created: 'created',
  badRequest: 'bad_request',
  tooLarge: 'payload_too_large',
  notFound: 'not_found',
  keyConflict: 'idempotency_conflict',
  rateLimited: 'rate_limited',
  quotaExhausted: 'quota_exhausted',
  cancelled: 'cancelled',
  userCancelled: 'user_cancelled',
};

const modes = {
  [routes.agent]: {
    label: '咨询助手', heading: '从你的问题开始。',
    description: '描述劳动争议或民事合同问题，逐条核对答复引用的法律依据。',
    action: '发送', hint: 'Enter 发送 · Shift + Enter 换行',
  },
  [routes.source]: {
    label: '法条原文', heading: '查找法条原文',
    description: '按法规名称和条文编号检索。查询历史版本时，可填写适用日期。',
    action: '查询原文', hint: '适用日期可选',
  },
};

const examples = {
  labor: '公司拖欠工资，我可以怎么处理？',
  contract: '对方签了合同却未履约，我该怎么办？',
};

const issueLabels = new Map(Object.entries({
  answered: '解答',
  source_lookup: '法条原文',
  needs_clarification: '需要补充信息',
  out_of_scope: '超出咨询范围',
  insufficient_evidence: '依据不足',
  needs_review: '需要进一步核对',
  retrieval_only: '已找到参考资料',
  service_unavailable: '服务暂不可用',
  [codes.cancelled]: '已停止',
}));

const referenceLabels = { case: '参考案例', faq: '官方问答' };
const progressLabels = {
  accepted: '已接收请求',
  searching: '正在检索审核资料',
  checking: '正在查阅引用原文',
  drafting: '正在整理答复',
};

const errorMessages = new Map(Object.entries({
  [codes.badRequest]: '请检查输入内容后重新提交。',
  [codes.tooLarge]: '输入太长，请缩短后重新提交。',
  forbidden: '请求未获允许，请刷新页面后重试。',
  [codes.notFound]: '匿名会话已过期，请重新连接。',
  run_in_progress: '当前会话还有一条请求在处理，请稍后重试。',
  [codes.keyConflict]: '本次请求发生冲突，请重试。',
  [codes.quotaExhausted]: '今日模型额度已用尽。仍可查询法规条文原文。',
  [codes.rateLimited]: '请求次数已达上限，请稍后重试。',
  model_unavailable: '模型暂不可用，可以使用法条原文查询。',
  corpus_unavailable: '证据库暂不可用，请稍后重试。',
  consultation_timeout: '本次请求超时，请重试。',
}));

const byId = (id) => document.getElementById(id);
const sidebar = byId('navigation');
const workspace = byId('workspace');
const openNav = byId('open-navigation');
const closeNav = byId('close-navigation');
const overlay = byId('navigation-overlay');
const mobile = window.matchMedia('(max-width: 48rem)');
const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
const modeButtons = document.querySelectorAll('[data-mode]');
const form = byId('composer');
const message = byId('message');
const statute = byId('statute');
const article = byId('article');
const applicableDate = byId('applicable-date');
const send = byId('send');
const stop = byId('stop-run');
const stage = byId('stage');
const conversation = byId('conversation');
const history = byId('history-list');
const clearButton = byId('clear-conversation');
const clearDialog = byId('clear-dialog');
const privacyDialog = byId('privacy-dialog');

let mode = routes.agent;
let ready = false;
let syncing = false;
let drawerOpen = false;
let turns = [];
let active = null;

function element(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

function icon(name) {
  const image = document.createElementNS(svgNamespace, 'svg');
  image.classList.add('icon');
  image.setAttribute('aria-hidden', 'true');
  const use = document.createElementNS(svgNamespace, 'use');
  use.setAttribute('href', `#icon-${name}`);
  image.append(use);
  return image;
}

function announce(text) {
  byId('announcer').textContent = text;
}

function showNotice(text = '', reconnect = false) {
  byId('notice-text').textContent = text;
  byId('notice').hidden = !text;
  byId('reload-session').hidden = !reconnect;
}

function focusInput() {
  (mode === routes.source ? statute : message).focus({ preventScroll: true });
}

function setDrawer(open, restoreFocus = false) {
  drawerOpen = mobile.matches && open;
  sidebar.classList.toggle('is-open', drawerOpen);
  sidebar.inert = mobile.matches && !drawerOpen;
  workspace.inert = drawerOpen;
  overlay.hidden = !drawerOpen;
  openNav.setAttribute('aria-expanded', String(drawerOpen));
  if (drawerOpen) closeNav.focus();
  if (!drawerOpen && restoreFocus && mobile.matches) openNav.focus();
}

function setMode(nextMode, focus = false) {
  mode = nextMode;
  const current = modes[mode];
  const source = mode === routes.source;
  for (const button of modeButtons) {
    button.setAttribute('aria-pressed', String(button.dataset.mode === mode));
  }
  byId('workspace-mode').textContent = current.label;
  byId('welcome-title').textContent = current.heading;
  byId('welcome-description').textContent = current.description;
  byId('examples').hidden = source;
  byId('agent-fields').hidden = source;
  byId('source-fields').hidden = !source;
  byId('send-label').textContent = current.action;
  byId('compose-hint').textContent = current.hint;
  message.disabled = source;
  for (const field of [statute, article, applicableDate]) field.disabled = !source;
  syncControls();
  if (focus) {
    setDrawer(false);
    focusInput();
  }
}

function readInput() {
  if (mode === routes.agent) return { message: message.value.trim() };
  const input = {
    mode: routes.source,
    statute_name: statute.value.trim(),
    article: article.value.trim(),
  };
  if (applicableDate.value) input.applicable_date = applicableDate.value;
  return input;
}

function displayInput(input) {
  if (input.mode !== routes.source) return input.message;
  const label = `查原文 · ${input.statute_name} ${input.article}`;
  return input.applicable_date ? `${label} · ${input.applicable_date}` : label;
}

function syncControls() {
  const input = readInput();
  const filled = mode === routes.source ? input.statute_name && input.article : input.message;
  const waiting = Boolean(active) || syncing || accountBusy;
  send.hidden = Boolean(active);
  send.disabled = !filled || !ready || waiting;
  stop.hidden = !active;
  stop.disabled = Boolean(active && (!active.admitted || active.cancelling));
  byId('stop-label').textContent = active?.cancelling ? '正在停止' : '停止';
  clearButton.disabled = !ready || waiting || (turns.length === 0 && !(accountMode && selectedID));
  byId('new-conversation').disabled = !ready || waiting;
  for (const button of accountHistory.querySelectorAll('button')) button.disabled = waiting;
  for (const button of accountForm.querySelectorAll('button')) button.disabled = waiting;
  logout.disabled = waiting;
  for (const turn of turns) {
    if (turn.retryButton) turn.retryButton.disabled = !ready || waiting;
  }
}

function syncField(field) {
  const limit = inputLimits[field.id];
  if (!limit) return;
  const exceeded = Array.from(field.value.trim()).length > limit;
  field.setCustomValidity(exceeded ? `请将输入缩短到 ${limit} 字以内。` : '');
}

function renderVisibility() {
  const empty = turns.length === 0;
  conversation.hidden = empty;
  byId('welcome').hidden = !empty;
  byId('empty-history').hidden = !empty;
}

function scrollLatest() {
  stage.scrollTo({ top: stage.scrollHeight, behavior: reducedMotion.matches ? 'instant' : 'smooth' });
}

function addTurn(text, newTurn = false) {
  const turn = { text };
  const node = element('article', newTurn ? 'turn turn-new' : 'turn');
  node.tabIndex = -1;
  node.append(element('p', 'user-message', text));
  turn.node = node;

  const response = element('div', 'response');
  const avatar = element('div', 'brand-mark response-avatar');
  avatar.append(icon('mark'));
  turn.content = element('div', 'response-content');
  response.append(avatar, turn.content);
  node.append(response);
  conversation.append(node);

  const historyButton = element('button', 'history-button', text);
  historyButton.type = 'button';
  historyButton.title = text;
  historyButton.addEventListener('click', () => {
    setDrawer(false);
    node.focus({ preventScroll: true });
    node.scrollIntoView({ block: 'start', behavior: reducedMotion.matches ? 'instant' : 'smooth' });
  });
  const historyItem = element('li');
  historyItem.append(historyButton);
  history.prepend(historyItem);

  turns.push(turn);
  renderVisibility();
  return turn;
}

function renderHeader(turn, statusText = '', loading = false) {
  const header = element('h2', 'response-header');
  header.append(element('span', '', 'LawQuery'));
  if (statusText) {
    const state = element('span', 'response-state');
    if (loading) state.append(element('span', 'loading-orb'));
    state.append(document.createTextNode(statusText));
    header.append(state);
  }
  turn.retryButton = null;
  turn.content.replaceChildren(header);
  turn.header = header;
}

function renderProgress(turn, text) {
  const state = turn.header.querySelector('.response-state');
  if (state) state.lastChild.textContent = text;
}

function validSourceURL(value) {
  try {
    const url = new URL(value);
    const webProtocol = url.protocol === 'https:' || url.protocol === 'http:';
    if (webProtocol && !url.username && !url.password) return url.href;
  } catch {
    // The source can still be read when the publisher URL is unavailable.
  }
  return '';
}

function citationCard(citation, number) {
  const card = element('details', 'citation');
  const summary = element('summary');
  const title = [referenceLabels[citation.document_type], citation.title, citation.article].filter(Boolean).join(' · ');
  const chevron = icon('chevron');
  chevron.classList.add('citation-chevron');
  summary.append(element('span', 'citation-index', number), element('span', 'citation-title', title || '引用原文'), chevron);
  card.append(summary);

  const body = element('div', 'citation-body');
  if (citation.excerpt) body.append(element('blockquote', '', citation.excerpt));
  if (citation.version_id) body.append(element('p', '', `版本 ${citation.version_id}`));
  const url = validSourceURL(citation.source_url);
  if (url) {
    const link = element('a', 'citation-link', '打开原始出处');
    link.href = url;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.append(icon('external'));
    body.append(link);
  }
  card.append(body);
  return { card, summary, number };
}

function appendInlineText(node, text) {
  for (const [index, part] of text.split(/(\*\*[^*\n]+\*\*)/).entries()) {
    node.append(index % 2 ? element('strong', '', part.slice(2, -2)) : document.createTextNode(part));
  }
}

function issueBody(text) {
  const body = element('div', 'issue-text');
  let block;
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line) {
      block = null;
      continue;
    }
    const heading = /^#{1,6}\s+(.+)$/.exec(line);
    const ordered = /^(\d{1,3})(?:[.)]\s+|、\s*)(.+)$/.exec(line);
    const bullet = /^[-*•]\s+(.+)$/.exec(line);
    if (heading) {
      const title = element('h4');
      appendInlineText(title, heading[1]);
      body.append(title);
      block = null;
    } else if (ordered || bullet) {
      const tag = ordered ? 'ol' : 'ul';
      if (block?.localName !== tag) {
        block = element(tag);
        if (ordered) block.start = Number(ordered[1]);
        body.append(block);
      }
      const item = element('li');
      appendInlineText(item, ordered ? ordered[2] : bullet[1]);
      block.append(item);
    } else {
      if (block?.localName === 'p') {
        block.append(document.createElement('br'));
      } else {
        block = element('p');
        body.append(block);
      }
      appendInlineText(block, line);
    }
  }
  return body;
}

function renderIssue(issue, cards) {
  const item = element('section', 'issue');
  item.dataset.status = issue.status || '';
  if (issue.status) item.append(element('h3', 'issue-title', issueLabels.get(issue.status) || '处理结果'));
  if (issue.text) item.append(issueBody(issue.text));
  const refs = element('div', 'inline-citations');
  for (const id of new Set(issue.citation_ids || [])) {
    const reference = cards.get(id);
    if (!reference) continue;
    const jump = element('button', 'citation-jump', reference.number);
    jump.type = 'button';
    jump.setAttribute('aria-label', `查看引用 ${reference.number}`);
    jump.addEventListener('click', () => {
      reference.card.open = true;
      reference.summary.focus({ preventScroll: true });
      reference.card.scrollIntoView({ block: 'nearest', behavior: reducedMotion.matches ? 'instant' : 'smooth' });
    });
    refs.append(jump);
  }
  if (refs.childElementCount) item.append(refs);
  return item;
}

function isCancelled(result) {
  return result.status === codes.cancelled || result.stop_reason === codes.userCancelled;
}

function renderResult(turn, result) {
  renderHeader(turn, result.route === routes.source ? '法条原文' : '');
  const stopped = isCancelled(result);
  if (stopped) turn.content.append(element('p', 'response-text', '已停止本次请求。'));

  const cards = new Map();
  for (const citation of result.citations || []) {
    if (citation.id && !cards.has(citation.id)) cards.set(citation.id, citationCard(citation, cards.size + 1));
  }
  for (const issue of result.issues || []) {
    if (stopped && issue.status === codes.cancelled) continue;
    turn.content.append(renderIssue(issue, cards));
  }

  if (cards.size) {
    const citations = element('div', 'citations');
    citations.append(element('h3', '', '引用依据'));
    for (const { card } of cards.values()) citations.append(card);
    if (result.verified_on) citations.append(element('small', '', `资料核验日期 ${result.verified_on}`));
    turn.content.append(citations);
  }
  if (!stopped && turn.content.childElementCount === 1) {
    turn.content.append(element('p', 'response-text', issueLabels.get(result.status) || '本次请求未返回可显示的结果。'));
  }
}

// 帧解析同时支持两种通道：
//   - 旧协议：`event: progress|issue|result` + `data: {json}`
//   - 新协议：`id: <seq>` + `data: {"type":...}` typed part，末尾 `data: [DONE]`
// id 交给 StreamView 做去重与断线续流游标；[DONE] 只是结束哨兵，
// 真正的终态由 finish part 给出，result 帧仍作为 api() 的响应信封返回。
async function readConsultationStream(body, onEvent, onPart) {
  const reader = body.pipeThrough(new TextDecoderStream()).getReader();
  let pending = '';
  let envelope = null;
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) {
        if (envelope) return envelope;
        throw new Error('Consultation stream ended before the result');
      }
      pending += value;
      const frames = pending.split(/\r?\n\r?\n/);
      pending = frames.pop();
      for (const frame of frames) {
        let event = '', id = '';
        const data = [];
        for (const line of frame.split(/\r?\n/)) {
          if (line.startsWith('event:')) event = line.slice(6).trimStart();
          if (line.startsWith('id:')) id = line.slice(3).trim();
          if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
        }
        if (!data.length) continue;
        const payload = data.join('\n');
        if (payload === '[DONE]') {
          if (envelope) return envelope;
          continue;
        }
        if (event === 'result') {
          envelope = JSON.parse(payload);
          continue;
        }
        if (id && onPart) {
          let part;
          try { part = JSON.parse(payload); } catch { continue; }
          onPart(Number(id), part);
          continue;
        }
        if (event === 'progress' || event === 'issue') onEvent(event, JSON.parse(payload));
      }
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

const toolLabels = {
  search_statutes: '检索审核资料',
  get_evidence: '查阅引用原文',
  calculate_values: '计算期限与金额',
  submit_answer: '整理最终答复',
};
const streamModes = { live: 'live', degraded: 'degraded', replay: 'replay' };
const typingDelay = 18;
const typingBurst = 4;

function nearLatest() {
  return stage.scrollHeight - stage.scrollTop - stage.clientHeight < 140;
}

function maybeScroll() {
  if (nearLatest()) scrollLatest();
}

// StreamView 是事件驱动的流式渲染状态机：
// 按 typed part 的类型分区渲染，答案 delta 进打字机队列逐片段显示，
// 用单调 id 去重并记录续流游标，finish 是唯一完成态。
class StreamView {
  constructor(turn) {
    this.turn = turn;
    this.content = turn.content;
    this.lastID = 0;
    this.gaps = 0;
    this.seen = new Set();
    this.usedParts = false;
    this.mode = streamModes.live;
    this.finished = false;
    this.failed = false;
    this.tools = new Map();
    this.retrievals = new Map();
    this.answers = new Map();
    this.steps = new Map();
    this.statusRows = [];
    this.cards = new Map();
    this.citations = [];
    this.sources = [];
    this.queue = [];
    this.typing = false;
    this.reasoningNode = null;
    this.reasoningBody = null;
    // 必须在 renderHeader 之后挂载：renderHeader 会 replaceChildren 清空内容。
    this.timeline = element('div', 'stream-timeline');
    this.content.append(this.timeline);
  }

  accept(id, part) {
    if (!part || typeof part.type !== 'string' || !Number.isFinite(id)) return;
    if (this.seen.has(id) || id <= this.lastID) return;
    if (id > this.lastID + 1) this.gaps++;
    this.seen.add(id);
    this.lastID = id;
    this.usedParts = true;
    switch (part.type) {
      case 'start': this.onStart(part); break;
      case 'status': this.onStatus(part); break;
      case 'reasoning-start': this.onReasoningStart(); break;
      case 'reasoning-delta': this.onReasoningDelta(part); break;
      case 'reasoning-end': this.onReasoningEnd(); break;
      case 'start-step': this.onStep(part, false); break;
      case 'finish-step': this.onStep(part, true); break;
      case 'tool-input-start': this.onToolStart(part); break;
      case 'tool-input-delta': this.onToolDelta(part); break;
      case 'tool-input-available': this.onToolAvailable(part); break;
      case 'tool-output-available': this.onToolResult(part); break;
      case 'retrieval-start': this.onRetrievalStart(part); break;
      case 'source-document': this.onSource(part); break;
      case 'retrieval-summary': this.onRetrievalSummary(part); break;
      case 'text-start': this.onTextStart(part); break;
      case 'text-delta': this.onTextDelta(part); break;
      case 'text-end': this.onTextEnd(part); break;
      case 'text-reset': this.onTextReset(); break;
      case 'issue-meta': this.onIssueMeta(part); break;
      case 'citation': this.onCitation(part); break;
      case 'error': this.onError(part); break;
      case 'finish': this.onFinish(); break;
      default: break;
    }
  }

  onStart(part) {
    if (part.mode) this.mode = part.mode;
    if (part.replay) this.mode = streamModes.replay;
    if (part.label) renderProgress(this.turn, part.label);
  }

  onStatus(part) {
    if (!part.label) return;
    renderProgress(this.turn, part.label);
    const row = element('div', 'stream-status');
    row.append(element('span', 'stream-status-dot'), element('span', '', part.label));
    this.timeline.append(row);
    if (this.statusRows.length) this.statusRows[this.statusRows.length - 1].classList.add('is-done');
    this.statusRows.push(row);
    maybeScroll();
  }

  onReasoningStart() {
    if (this.reasoningNode) return;
    const details = element('details', 'stream-reasoning');
    const summary = element('summary');
    summary.append(icon('info'), element('span', '', '思考摘要'), element('span', 'stream-hint', '可展开'));
    const body = element('div', 'stream-reasoning-body');
    details.append(summary, body);
    this.timeline.append(details);
    this.reasoningNode = details;
    this.reasoningBody = body;
  }

  onReasoningDelta(part) {
    this.onReasoningStart();
    if (part.delta) this.reasoningBody.append(document.createTextNode(part.delta));
  }

  onReasoningEnd() {
    if (this.reasoningNode) this.reasoningNode.classList.add('is-done');
  }

  onStep(part, done) {
    const id = part.stepId || 'step';
    let node = this.steps.get(id);
    if (!node) {
      node = element('div', 'stream-step');
      node.append(element('span', 'stream-step-dot'), element('span', '', part.label || '推理中'));
      this.timeline.append(node);
      this.steps.set(id, node);
    }
    if (done) {
      node.classList.add('is-done');
      if (part.state === 'failed') node.append(element('span', 'stream-hint', '调用失败'));
    }
  }

  onToolStart(part) {
    const id = part.toolCallId || 'tool';
    const card = element('div', 'stream-tool');
    const head = element('div', 'stream-tool-head');
    head.append(icon('chevron'),
      element('span', 'stream-tool-name', toolLabels[part.toolName] || part.toolName || '工具调用'),
      element('span', 'stream-tool-state', '执行中'));
    const args = element('div', 'stream-tool-args');
    card.append(head, args);
    this.timeline.append(card);
    this.tools.set(id, { card, head, args, chunks: '', toolName: part.toolName });
    maybeScroll();
  }

  ensureTool(part) {
    let tool = this.tools.get(part.toolCallId);
    if (!tool) {
      this.onToolStart({ toolCallId: part.toolCallId, toolName: part.toolName });
      tool = this.tools.get(part.toolCallId);
    }
    return tool;
  }

  onToolDelta(part) {
    const tool = this.tools.get(part.toolCallId);
    if (!tool || !part.delta) return;
    // submit_answer 的参数里就是答案正文，交给回答区逐字显示，不在工具区回显。
    if (tool.toolName === 'submit_answer') return;
    tool.chunks += part.delta;
    tool.args.textContent = tool.chunks.length > 48 ? tool.chunks.slice(0, 48) + '…' : tool.chunks;
  }

  onToolAvailable(part) {
    const tool = this.tools.get(part.toolCallId);
    if (!tool) return;
    tool.head.querySelector('.stream-tool-state').textContent = '参数已就绪';
  }

  onToolResult(part) {
    const tool = this.ensureTool(part);
    if (!tool) return;
    const failed = part.state === 'failed';
    tool.head.querySelector('.stream-tool-state').textContent = failed
      ? `失败${part.code ? ` · ${part.code}` : ''}` : '完成';
    tool.card.classList.toggle('is-failed', failed);
    tool.card.classList.add('is-done');
    maybeScroll();
  }

  onRetrievalStart(part) {
    const id = part.queryId || 'query';
    const card = element('div', 'stream-retrieval');
    card.append(element('div', 'stream-block-title', '检索审核资料'));
    if (part.query) card.append(element('p', 'stream-query', part.query));
    const hits = element('div', 'stream-hits');
    card.append(hits);
    this.timeline.append(card);
    this.retrievals.set(id, { card, hits });
    maybeScroll();
  }

  onSource(part) {
    let entry = null;
    for (const value of this.retrievals.values()) {
      if (!value.card.classList.contains('is-done')) entry = value;
    }
    const target = entry ? entry.hits : this.timeline;
    const chip = element('span', 'stream-source');
    chip.append(element('span', 'stream-source-index', String(this.sources.length)),
      element('span', '', [part.title, part.article].filter(Boolean).join(' · ') || part.sourceId || ''));
    target.append(chip);
    this.sources.push(part);
    maybeScroll();
  }

  onRetrievalSummary(part) {
    const entry = this.retrievals.get(part.queryId);
    if (!entry) return;
    entry.card.classList.add('is-done');
    entry.card.append(element('p', 'stream-summary',
      `命中 ${part.hits ? part.hits.length : 0} 条依据 · ${part.durationMs || 0}ms`));
  }

  onTextStart(part) {
    const index = Number.isInteger(part.issueIndex) ? part.issueIndex : 0;
    if (this.answers.has(index)) return;
    const block = element('div', 'stream-answer');
    const body = element('div', 'issue-text');
    const draft = element('small', 'stream-hint', '正在核验答复');
    block.append(draft, body);
    this.timeline.append(block);
    this.answers.set(index, { block, body, draft, text: '', citationIds: [] });
    maybeScroll();
  }

  onTextDelta(part) {
    const index = Number.isInteger(part.issueIndex) ? part.issueIndex : 0;
    this.onTextStart(part);
    const answer = this.answers.get(index);
    if (!answer || !part.delta) return;
    this.queue.push({ answer, delta: part.delta });
    this.schedule();
  }

  onTextEnd(part) {
    const answer = this.answers.get(Number.isInteger(part.issueIndex) ? part.issueIndex : 0);
    if (answer) answer.block.classList.add('is-done');
  }

  onTextReset() {
    this.queue.length = 0;
    for (const answer of this.answers.values()) answer.block.remove();
    this.answers.clear();
  }

  onIssueMeta(part) {
    const answer = this.answers.get(Number.isInteger(part.issueIndex) ? part.issueIndex : 0);
    if (!answer) return;
    answer.draft.remove();
    answer.citationIds = part.citationIds || [];
    const label = issueLabels.get(part.code);
    if (label && !answer.block.querySelector('.issue-title')) {
      answer.block.prepend(element('h3', 'issue-title', label));
    }
  }

  onCitation(part) {
    this.citations = part.citations || [];
    this.cards = new Map();
    for (const citation of this.citations) {
      if (citation.id && !this.cards.has(citation.id)) {
        this.cards.set(citation.id, citationCard(citation, this.cards.size + 1));
      }
    }
    const box = element('div', 'citations');
    box.append(element('h3', '', '引用依据'));
    for (const { card } of this.cards.values()) box.append(card);
    if (part.verifiedOn) box.append(element('small', '', `资料核验日期 ${part.verifiedOn}`));
    this.timeline.append(box);
    for (const answer of this.answers.values()) {
      const refs = element('div', 'inline-citations');
      for (const id of new Set(answer.citationIds)) {
        const reference = this.cards.get(id);
        if (!reference) continue;
        const jump = element('button', 'citation-jump', reference.number);
        jump.type = 'button';
        jump.setAttribute('aria-label', `查看引用 ${reference.number}`);
        jump.addEventListener('click', () => {
          reference.card.open = true;
          reference.summary.focus({ preventScroll: true });
          reference.card.scrollIntoView({ block: 'nearest', behavior: reducedMotion.matches ? 'instant' : 'smooth' });
        });
        refs.append(jump);
      }
      if (refs.childElementCount) answer.block.append(refs);
    }
    maybeScroll();
  }

  onError(part) {
    const bar = element('div', 'stream-error', part.message || part.code || '本轮出现错误');
    this.timeline.append(bar);
    if (part.fatal) this.failed = true;
    maybeScroll();
  }

  onFinish() {
    if (this.finished) return;
    this.flush();
    this.finished = true;
    for (const answer of this.answers.values()) {
      const formatted = issueBody(answer.text);
      answer.body.replaceChildren(...Array.from(formatted.childNodes));
      answer.block.classList.add('is-done');
    }
    const orb = this.turn.header?.querySelector('.loading-orb');
    if (orb) orb.remove();
    renderProgress(this.turn, this.failed ? '已中断' : '已完成');
    maybeScroll();
  }

  appendText(answer, delta) {
    answer.text += delta;
    answer.body.append(document.createTextNode(delta));
  }

  flush() {
    while (this.queue.length) {
      const item = this.queue.shift();
      this.appendText(item.answer, item.delta);
    }
  }

  schedule() {
    if (this.typing) return;
    this.typing = true;
    const instant = reducedMotion.matches || this.mode !== streamModes.live;
    const step = () => {
      if (!this.queue.length) {
        this.typing = false;
        return;
      }
      const burst = instant ? this.queue.length : (this.queue.length > 12 ? typingBurst : 1);
      for (let i = 0; i < burst && this.queue.length; i++) {
        const item = this.queue.shift();
        this.appendText(item.answer, item.delta);
      }
      maybeScroll();
      setTimeout(step, instant ? 0 : typingDelay);
    };
    step();
  }

  // 返回是否走了新协议；false 时 submit 回退到旧的 renderResult 整块渲染。
  finalize(result) {
    this.flush();
    if (!this.usedParts) return false;
    const issues = result.issues || [];
    // The persisted result takes precedence after cancellation or reconnect.
    if (issues.length !== this.answers.size ||
        issues.some((issue, index) => this.answers.get(index)?.text !== issue.text)) {
      this.onTextReset();
      return false;
    }
    if (!this.citations.length && result && result.citations && result.citations.length) {
      this.onCitation({ citations: result.citations, verifiedOn: result.verified_on });
    }
    if (!this.finished) this.onFinish();
    return true;
  }
}

const auth = '/api/v1/auth';
const accounts = '/api/v1/conversations';
const memories = '/api/v1/memories';
const accountForm = byId('account-form');
const accountDialog = byId('account-dialog');
const logout = byId('logout');
const accountFeedback = byId('account-feedback');
const accountHistory = byId('account-history');
const memoryDialog = byId('memory-dialog');
const memoryFeedback = byId('memory-feedback');
const memoryList = byId('memory-list');
const memoryProposal = byId('memory-proposal');
let accountMode = false;
let accountBusy = false;
let selectedID = '';
let memoryView = null;

async function accountAction(action) {
  if (active || syncing || accountBusy) return;
  accountBusy = true;
  syncControls();
  accountFeedback.textContent = '';
  accountFeedback.removeAttribute('data-success');
  try {
    await action();
  } catch (error) {
    const feedback = errorMessages.get(error.message) || '账户操作失败，请重新登录或稍后重试。';
    if (accountDialog.open) accountFeedback.textContent = feedback;
    else showNotice(feedback);
  } finally {
    accountBusy = false;
    syncControls();
  }
}

async function accountRequest(path, method, input) {
  const response = await api(path, method, input);
  if (response.code !== codes.ok) throw new Error(response.code);
  return response.data;
}

function updateIdentity(mode) {
  accountMode = mode === 'account';
  accountForm.hidden = accountMode;
  logout.hidden = !accountMode;
  byId('account-section').hidden = !accountMode;
  byId('account-title').textContent = accountMode ? '我的账户' : '登录或注册';
  byId('identity-label').textContent = accountMode ? '我的账户' : '登录';
  byId('open-memories').hidden = !accountMode || !selectedID;
  if (!accountMode) accountHistory.replaceChildren();
}

async function loadHistory(before = '') {
  const page = await accountRequest(accounts + (before ? '?before=' + encodeURIComponent(before) : ''));
  if (before) accountHistory.lastElementChild?.remove();
  else accountHistory.replaceChildren();
  function addAction(label, action, id = '') {
    const row = element('li');
    const button = element('button', 'history-button', label);
    button.type = 'button';
    button.disabled = Boolean(active) || syncing || accountBusy;
    if (id) {
      button.dataset.conversationId = id;
      if (selectedID === id) button.setAttribute('aria-current', 'true');
    }
    button.addEventListener('click', () => void accountAction(action));
    row.append(button);
    accountHistory.append(row);
  }
  for (const item of page.items || []) addAction(item.title || '未命名咨询', async () => {
    restoreConversation(await accountRequest(accounts + '/' + encodeURIComponent(item.id)));
    setDrawer(false);
    focusInput();
  }, item.id);
  if (page.next_before) addAction('加载更多', () => loadHistory(page.next_before));
}

byId('open-account').addEventListener('click', () => {
  if (!accountDialog.open) accountDialog.showModal();
});
byId('new-conversation').addEventListener('click', () => void accountAction(async () => {
  restoreConversation(await accountRequest(accounts, 'POST'));
  setMode(routes.agent, true);
  message.value = '';
  syncField(message);
  syncControls();
  await loadHistory();
}));
accountForm.addEventListener('submit', (event) => {
  event.preventDefault();
  void accountAction(async () => {
    const credentials = Object.fromEntries(new FormData(accountForm));
    if (event.submitter?.value === 'register') {
      const response = await api(auth + '/register', 'POST', credentials);
      if (response.code === codes.badRequest) {
        accountFeedback.textContent = '注册失败。请检查用户名是否已使用、密码是否符合长度要求。';
        return;
      }
      if (response.code !== codes.created) throw new Error(response.code);
      accountFeedback.setAttribute('data-success', '');
      accountFeedback.textContent = '注册成功。请点击登录。';
      return;
    }
    const response = await api(auth + '/login', 'POST', credentials);
    if (response.code === 'forbidden') {
      accountFeedback.textContent = '用户名或密码有误，请重试。';
      return;
    }
    if (response.code !== codes.ok) throw new Error(response.code);
    accountForm.reset();
    restoreConversation({ turns: [] });
    const synced = await syncSession();
    accountDialog.close();
    if (synced) focusInput();
  });
});
logout.addEventListener('click', () => void accountAction(async () => {
  await accountRequest(auth + '/logout', 'POST');
  updateIdentity('visitor');
  restoreConversation({ turns: [] });
  await syncSession();
  accountDialog.close();
}));

async function api(path, method = 'GET', input, key, onEvent, onPart, extraHeaders = {}) {
  const headers = { Accept: onEvent ? 'text/event-stream' : 'application/json', ...extraHeaders };
  if (method !== 'GET') {
    const session = await api(auth + '/session');
    if (accountMode && session.data?.mode === 'visitor') {
      updateIdentity('visitor');
      restoreConversation({ turns: [] });
      ready = false;
      showNotice('登录已过期。请重新登录，或重新连接后以访客身份继续。', true);
      if (!accountDialog.open) {
        if (memoryDialog.open) memoryDialog.close();
        accountDialog.showModal();
      }
      return { code: 'auth_required', status: 401 };
    }
    if (session.code === 'ok' && session.data?.csrf_token) {
      headers['X-CSRF-Token'] = session.data.csrf_token;
    } else if (session.status !== 404) {
      return session;
    }
  }
  if (key) headers[idempotencyKey] = key;
  if (input) headers['Content-Type'] = 'application/json';
  const response = await fetch(path, {
    method, headers, credentials: 'same-origin', cache: 'no-store',
    body: input ? JSON.stringify(input) : undefined,
  });
  const contentType = response.headers.get('Content-Type')?.split(';')[0];
  const envelope = onEvent && contentType === 'text/event-stream'
    ? await readConsultationStream(response.body, onEvent, onPart)
    : await response.json();
  if (typeof envelope?.code !== 'string') throw new Error('Unexpected API response');
  return { code: envelope.code, data: envelope.data, status: response.status };
}

function createKey() {
  const entropy = crypto.getRandomValues(new Uint32Array(entropyWords));
  return Array.from(entropy, (word) => word.toString(hexadecimalRadix).padStart(hexDigitsPerWord, '0')).join('');
}

function resultAvailable(value) {
  return typeof value?.run_id === 'string' && value.run_id.length > 0;
}

function restoreConversation(data) {
  selectedID = data.id || '';
  byId('open-memories').hidden = !accountMode || !selectedID;
  for (const button of accountHistory.querySelectorAll('[data-conversation-id]')) {
    if (button.dataset.conversationId === selectedID) button.setAttribute('aria-current', 'true');
    else button.removeAttribute('aria-current');
  }
  turns = [];
  conversation.replaceChildren();
  history.replaceChildren();
  for (const stored of data.turns) {
    if (typeof stored.message !== 'string' || !resultAvailable(stored.result)) continue;
    const turn = addTurn(stored.message);
    renderResult(turn, stored.result);
    addMemoryAction(turn, stored);
  }
  renderVisibility();
  syncControls();
  if (turns.length) scrollLatest();
}

function memoryButton(label, action, style = 'secondary-button') {
  const button = element('button', style, label);
  button.type = 'button';
  button.addEventListener('click', async () => {
    const view = memoryView;
    const controls = Array.from(memoryDialog.querySelectorAll('button, textarea'));
    for (const control of controls) control.disabled = true;
    memoryFeedback.textContent = '';
    try {
      await action(view);
    } catch (error) {
      if (isCurrentMemoryView(view)) {
        memoryFeedback.textContent = error.message === 'idempotency_conflict'
          ? '其他操作已更新这条记忆。关闭后重新打开即可查看。'
          : '暂时无法更新记忆。请重新打开窗口后重试。';
      }
    } finally {
      for (const control of controls) control.disabled = false;
    }
  });
  return button;
}

function isCurrentMemoryView(view) {
  return memoryDialog.open && view === memoryView && view.conversationID === selectedID;
}

async function loadMemories(view) {
  const page = await accountRequest(memories + '?conversation_id=' + encodeURIComponent(view.conversationID));
  if (!isCurrentMemoryView(view)) return;
  const items = page.items || [];
  memoryList.replaceChildren();
  for (const item of items) {
    const row = element('li');
    const field = element('textarea');
    field.setAttribute('aria-label', '记忆内容');
    field.value = item.text;
    const path = memories + '/' + encodeURIComponent(item.id);
    const actions = element('div', 'memory-actions');
    actions.append(memoryButton('保存修改', async (current) => {
      const text = field.value.trim();
      if (!text || Array.from(text).length > 1000) {
        memoryFeedback.textContent = '请输入 1 至 1000 字的记忆内容。';
        return;
      }
      await accountRequest(path, 'PATCH', { revision: item.revision, text });
      await loadMemories(current);
      if (isCurrentMemoryView(current)) memoryFeedback.textContent = '已更新记忆。';
    }), memoryButton('删除记忆', async (current) => {
      await accountRequest(path, 'DELETE', { revision: item.revision });
      await loadMemories(current);
      if (isCurrentMemoryView(current)) memoryFeedback.textContent = '已删除记忆。';
    }));
    row.append(field, actions);
    memoryList.append(row);
  }
  if (!items.length) memoryList.append(element('li', 'empty-history', '这个事项还没有已确认的记忆。'));
}

async function openMemory(messageID = '') {
  if (!accountMode || !selectedID || syncing || memoryDialog.open) return;
  memoryList.replaceChildren();
  memoryProposal.replaceChildren();
  memoryProposal.hidden = true;
  memoryFeedback.textContent = '正在读取事项记忆…';
  setDrawer(false);
  memoryDialog.showModal();
  const view = { conversationID: selectedID };
  memoryView = view;
  try {
    await loadMemories(view);
    if (messageID && isCurrentMemoryView(view)) {
      const proposal = await accountRequest('/api/v1/memory-proposals', 'POST', {
        conversation_id: view.conversationID, message_id: messageID,
      });
      if (!isCurrentMemoryView(view)) return;
      const actions = element('div', 'memory-actions');
      actions.append(memoryButton('确认记忆', async (current) => {
        await accountRequest(memories, 'POST', { proposal_id: proposal.id });
        if (isCurrentMemoryView(current)) memoryProposal.hidden = true;
        await loadMemories(current);
        if (isCurrentMemoryView(current)) memoryFeedback.textContent = '已保存到当前事项。';
      }, 'submit-button'));
      memoryProposal.append(
        element('strong', '', '确认后保存到当前事项'),
        element('p', '', proposal.text),
        actions,
      );
      memoryProposal.hidden = false;
    }
    if (isCurrentMemoryView(view)) memoryFeedback.textContent = '';
  } catch {
    if (isCurrentMemoryView(view)) memoryFeedback.textContent = '暂时无法读取事项记忆，请重新打开窗口。';
  }
}

function addMemoryAction(turn, stored) {
  if (!accountMode || !stored?.message_id || stored.result?.route !== routes.agent) return;
  const button = element('button', 'text-button memory-entry', '加入事项记忆');
  button.type = 'button';
  button.addEventListener('click', () => void openMemory(stored.message_id));
  turn.node.querySelector('.user-message').after(button);
}

byId('open-memories').addEventListener('click', () => void openMemory());

async function syncSession(method = 'GET') {
  if (syncing) return false;
  const clearing = method === 'DELETE';
  syncing = true;
  syncControls();
  showNotice(clearing ? '正在清空当前会话…' : '正在连接咨询工作区…');
  try {
    if (!clearing) {
      const session = await api(auth + '/session');
      updateIdentity(session.data?.mode);
    }
    const deleteAccountConversation = clearing && accountMode && selectedID;
    if (deleteAccountConversation) {
      await accountRequest(accounts + '/' + encodeURIComponent(selectedID), 'DELETE');
    }
    const { code, data } = await api(paths.conversation, deleteAccountConversation ? 'GET' : method);
    if (code !== codes.ok || !Array.isArray(data?.turns)) throw new Error(errorMessages.get(code));
    restoreConversation(data);
    if (accountMode) await loadHistory();
    ready = true;
    showNotice();
    if (clearing) {
      setMode(routes.agent);
      message.value = '';
      statute.value = '';
      article.value = '';
      applicableDate.value = '';
      for (const field of [message, statute, article]) syncField(field);
      setDrawer(false);
      focusInput();
      announce('已清空会话。');
    }
    return true;
  } catch (error) {
    if (!clearing) ready = false;
    const fallback = clearing ? '暂时无法清空会话，请重试。' : '暂时无法连接咨询工作区，请重试。';
    showNotice(error.message === errorMessages.get(codes.rateLimited) ? error.message : fallback, !clearing);
    return false;
  } finally {
    syncing = false;
    syncControls();
  }
}

function appendRetry(request, { replay = false, reconnect = false } = {}) {
  const button = element('button', 'secondary-button retry-button', '重试');
  button.type = 'button';
  button.setAttribute('aria-label', '重试这条请求');
  button.prepend(icon('repeat'));
  button.addEventListener('click', async () => {
    if (!ready || active || syncing) return;
    if (reconnect && !await syncSession()) return;
    await submit(request.input, replay ? request.key : createKey(), replay && !reconnect ? request.turn : null);
  });
  request.turn.retryButton = button;
  request.turn.content.append(button);
}

async function finishRequest(request, view, code, data) {
  const { turn, input } = request;
  if (code === 'auth_required') {
    if (input.message) message.value = input.message;
    return;
  }
  if (resultAvailable(data)) {
    // 走了 typed part 协议时不能调用 renderResult：它的 replaceChildren
    // 会把逐字渲染出来的时间线一把清掉，正是「一次性刷新」的最后一刀。
    if (!view.finalize(data)) renderResult(turn, data);
    if (accountMode && data.conversation_id) {
      selectedID = data.conversation_id;
      byId('open-memories').hidden = false;
      const refresh = [loadHistory()];
      if (input.mode !== routes.source) {
        refresh.push(accountRequest(accounts + '/' + encodeURIComponent(selectedID)).then((stored) => {
          addMemoryAction(turn, stored.turns.find(({ result }) => result?.run_id === data.run_id));
        }));
      }
      const settled = await Promise.allSettled(refresh);
      if (settled.some((result) => result.status === 'rejected')) showNotice('暂时无法刷新账户记录。');
    }
    if (code !== codes.ok || isCancelled(data)) appendRetry(request);
    announce(isCancelled(data) ? '已停止本次请求。' : '本次结果已返回。');
    return;
  }

  renderHeader(turn);
  const feedback = errorMessages.get(code) || '暂时无法获取结果，请重试。';
  turn.content.append(element('p', 'response-text', feedback));
  if (code !== codes.badRequest && code !== codes.tooLarge) {
    appendRetry(request, { replay: code !== codes.keyConflict, reconnect: code === codes.notFound });
  }
  announce(feedback);
}

async function submit(input, key = createKey(), previousTurn = null) {
  if (active || syncing || accountBusy || !ready) return;
  if (accountMode && selectedID && !input.conversation_id) input = { ...input, conversation_id: selectedID };
  const turn = previousTurn || addTurn(displayInput(input), true);
  const action = input.mode === routes.source ? '正在查找原文' : '正在查找依据';
  const request = { input, key, turn, action, admitted: false, cancelling: false };
  active = request;
  renderHeader(turn, action, true);
  const view = new StreamView(turn);
  const onEvent = (event, payload) => {
    if (request.cancelling) return;
    if (event === 'progress' && Object.hasOwn(progressLabels, payload.stage)) {
      request.admitted = true;
      syncControls();
      request.action = input.mode === routes.source && payload.stage === 'searching'
        ? '正在查找原文'
        : progressLabels[payload.stage];
      renderProgress(turn, request.action);
    }
    // 新协议下 issue 帧是冗余的：答案已由 text-delta 逐字渲染。
    if (event === 'issue' && !view.usedParts && payload.status !== codes.cancelled) {
      turn.content.append(renderIssue(payload, new Map()));
      maybeScroll();
    }
  };
  const onPart = (id, part) => {
    if (!request.cancelling) view.accept(id, part);
  };
  announce(`${action}。`);
  showNotice();
  syncControls();
  scrollLatest();

  try {
    let outcome;
    try {
      outcome = await api(paths.consultations, 'POST', input, key, onEvent, onPart);
    } catch (error) {
      // 断线续流：同一幂等键 + Last-Event-ID 增量补发，只尝试一次，不重跑咨询。
      if (view.lastID > 0) {
        outcome = await api(paths.consultations, 'POST', input, key, onEvent, onPart,
          { 'Last-Event-ID': String(view.lastID) });
      } else {
        throw error;
      }
    }
    await finishRequest(request, view, outcome.code, outcome.data);
  } catch {
    const feedback = '连接中断，暂时无法确认结果。请重试这条请求。';
    renderHeader(turn);
    turn.content.append(element('p', 'response-text', feedback));
    appendRetry(request, { replay: true });
    announce(feedback);
  } finally {
    active = null;
    syncControls();
  }
}

async function cancel() {
  if (!active?.admitted || active.cancelling) return;
  const request = active;
  const restoreFocus = document.activeElement === stop;
  request.cancelling = true;
  renderProgress(request.turn, '正在停止');
  syncControls();
  if (restoreFocus) focusInput();
  try {
    const response = await api(paths.cancel, 'POST', undefined, request.key);
    if (response.status === accepted || resultAvailable(response.data)) return;
  } catch {
    // The consultation request still owns its terminal result.
  }
  if (active !== request) return;
  request.cancelling = false;
  renderProgress(request.turn, request.action);
  showNotice('暂时无法停止，可再次点击停止。');
  syncControls();
}

for (const button of modeButtons) {
  button.addEventListener('click', () => setMode(button.dataset.mode, true));
}
for (const button of document.querySelectorAll('[data-example]')) {
  button.addEventListener('click', () => {
    message.value = examples[button.dataset.example];
    syncField(message);
    syncControls();
    focusInput();
  });
}
for (const field of [message, statute, article, applicableDate]) {
  field.addEventListener('input', () => {
    syncField(field);
    syncControls();
  });
}

message.addEventListener('keydown', (event) => {
  if (event.key !== 'Enter' || event.shiftKey || event.ctrlKey || event.altKey || event.metaKey ||
      event.isComposing || event.keyCode === compositionKeyCode) return;
  event.preventDefault();
  if (!send.disabled && !send.hidden) form.requestSubmit();
});

form.addEventListener('submit', (event) => {
  event.preventDefault();
  if (send.disabled || send.hidden || accountBusy) return;
  const input = readInput();
  if (input.mode !== routes.source) message.value = '';
  if (document.activeElement === send) focusInput();
  void submit(input);
});

stop.addEventListener('click', cancel);
byId('reload-session').addEventListener('click', () => void syncSession());
clearButton.addEventListener('click', () => {
  clearDialog.returnValue = '';
  clearDialog.showModal();
});
clearDialog.addEventListener('close', () => {
  if (clearDialog.returnValue === 'confirm') void syncSession('DELETE');
});
for (const button of document.querySelectorAll('[data-open-privacy]')) {
  button.addEventListener('click', () => privacyDialog.showModal());
}

openNav.addEventListener('click', () => setDrawer(true));
closeNav.addEventListener('click', () => setDrawer(false, true));
overlay.addEventListener('click', () => setDrawer(false, true));
mobile.addEventListener('change', () => setDrawer(false));
document.addEventListener('keydown', (event) => {
  if (event.key === 'Escape' && drawerOpen && !privacyDialog.open && !clearDialog.open) setDrawer(false, true);
});

setDrawer(false);
const entry = new URLSearchParams(location.search);
if (entry.get('mode') === 'source') setMode(routes.source);
const example = entry.get('example');
if (mode === routes.agent && Object.hasOwn(examples, example)) {
  message.value = examples[example];
  syncField(message);
}
if (entry.get('account') === '1') accountDialog.showModal();
if (entry.get('privacy') === '1' && !accountDialog.open) privacyDialog.showModal();
void syncSession();
