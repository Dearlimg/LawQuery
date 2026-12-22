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
  guidance: '行动建议',
  source_lookup: '法条原文',
  needs_clarification: '需要补充信息',
  out_of_scope: '超出咨询范围',
  retrieval_only: '已找到参考资料',
  service_unavailable: '服务暂不可用',
  [codes.cancelled]: '已停止',
}));

const referenceLabels = { web: '官网参考', case: '参考案例', faq: '官方问答' };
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
const jumpLatest = byId('jump-latest');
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
let followLatest = true;
let scrollFrame = 0;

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
  byId('open-memories').disabled = !ready || waiting;
  byId('new-conversation').disabled = !ready || waiting || (!turns.length && Boolean(selectedID));
  for (const button of accountHistory.querySelectorAll('button')) button.disabled = waiting;
  for (const button of accountForm.querySelectorAll('button')) button.disabled = waiting;
  logout.disabled = waiting;
  for (const turn of turns) {
    const memoryEntry = turn.node.querySelector('.memory-entry');
    if (memoryEntry) memoryEntry.disabled = !ready || waiting;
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
  outline.hidden = turns.length < 2;
  message.placeholder = empty ? '描述你的问题，请隐去个人信息。' : '继续追问，请隐去个人信息。';
}

function scrollLatest() {
  followLatest = true;
  stage.scrollTop = stage.scrollHeight;
  jumpLatest.hidden = true;
}

const outline = byId('outline');
const outlineToggle = byId('outline-toggle');
function expandOutline(open) {
  outline.classList.toggle('expanded', open);
  outlineToggle.setAttribute('aria-expanded', String(open));
}
outlineToggle.addEventListener('click', () => {
  expandOutline(!outline.classList.contains('expanded'));
  const current = history.querySelector('[aria-current]');
  if (current) history.scrollTop = current.offsetTop - history.clientHeight / 2;
});
document.addEventListener('pointerdown', event => {
  if (!outline.contains(event.target)) expandOutline(false);
});
outline.addEventListener('keydown', event => {
  if (event.key === 'Escape') {
    expandOutline(false);
    outlineToggle.focus();
  }
});

function markQuestion() {
  if (outline.hidden) return;
  const anchor = stage.getBoundingClientRect().top + stage.clientHeight * .25;
  const atEnd = stage.scrollHeight > stage.clientHeight && stage.scrollHeight - stage.scrollTop - stage.clientHeight < 2;
  const index = atEnd ? turns.length - 1 : Math.max(0, turns.findLastIndex(t => t.node.getBoundingClientRect().top <= anchor));
  const button = turns[index].marker;
  if (button.hasAttribute('aria-current')) return;
  history.querySelector('[aria-current]')?.removeAttribute('aria-current');
  button.setAttribute('aria-current', 'true');
  history.scrollTop = button.offsetTop - history.clientHeight / 2;
}
new ResizeObserver(markQuestion).observe(conversation);

stage.addEventListener('scroll', () => {
  markQuestion();
  followLatest = stage.scrollHeight - stage.scrollTop - stage.clientHeight < 80;
  jumpLatest.hidden = !turns.length || followLatest;
}, { passive: true });

jumpLatest.addEventListener('click', () => {
  turns.at(-1)?.node.focus({ preventScroll: true });
  scrollLatest();
});

function scrollToItem(node, block) {
  followLatest = false;
  node.focus({ preventScroll: true });
  node.scrollIntoView({ block, behavior: reducedMotion.matches ? 'instant' : 'smooth' });
}

function addTurn(text, newTurn = false) {
  const turn = { text };
  const node = element('article', newTurn ? 'turn turn-new' : 'turn');
  node.tabIndex = -1;
  node.append(element('p', 'user-message', text));
  turn.node = node;

  turn.content = element('div', 'response-content');
  node.append(turn.content);
  conversation.append(node);

  const historyButton = element('button', 'history-button', text);
  historyButton.type = 'button';
  historyButton.title = text;
  historyButton.addEventListener('click', () => {
    expandOutline(false);
    scrollToItem(node, 'start');
  });
  const historyItem = element('li');
  historyItem.append(historyButton);
  history.append(historyItem);
  turn.marker = historyButton;

  turns.push(turn);
  renderVisibility();
  return turn;
}

function renderHeader(turn, statusText = '', showFlow = false) {
  const header = element('h2', 'response-header');
  header.append(icon('mark'), element('span', '', 'LawQuery'));
  turn.stateLabel = null;
  if (statusText) {
    const state = element('span', 'response-state');
    if (showFlow) state.append(byId('consultation-flow').content.cloneNode(true));
    turn.stateLabel = element('span', '', statusText);
    state.append(turn.stateLabel);
    header.append(state);
  }
  turn.retryButton = null;
  turn.content.replaceChildren(header);
}

function renderProgress(turn, text, phase) {
  if (!turn.stateLabel) return;
  if (turn.stateLabel.textContent !== text) turn.stateLabel.textContent = text;
  const state = turn.stateLabel.parentElement;
  if (phase && state.dataset.phase !== phase) state.dataset.phase = phase;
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

function citationCard(citation, number, numbered) {
  const card = element('details', 'citation');
  const summary = element('summary');
  const title = citation.title || '引用原文';
  const kind = referenceLabels[citation.document_type];
  const article = citation.article;
  const meta = [kind, /^\d+$/.test(article) ? `第${article}条` : article].filter(Boolean).join(' · ');
  const chevron = icon('chevron');
  chevron.classList.add('citation-chevron');
  const heading = element('span', 'citation-heading');
  if (numbered) heading.append(element('span', 'citation-index', String(number).padStart(2, '0')));
  heading.append(element('span', 'citation-title', title));
  if (meta) heading.append(element('span', 'citation-meta', meta));
  summary.append(heading, chevron);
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
  return { card, number, kind, title: [title, meta].filter(Boolean).join(' · ') };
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

function renderIssue(issue) {
  const item = element('section', 'issue');
  item.dataset.status = issue.status || '';
  if (issue.status && !['answered', 'guidance', 'source_lookup', 'needs_clarification'].includes(issue.status)) {
    const label = issueLabels.get(issue.status) || '处理结果';
    item.append(element('h3', 'issue-title', label));
  }
  if (issue.text) item.append(issueBody(issue.text));
  return item;
}

function citationMarker(ref, verifiedOn) {
  const button = element('button', 'citation-marker', String(ref.number));
  button.title = ref.title;
  button.setAttribute('aria-label', '依据 ' + ref.number + '，' + ref.title);
  button.type = 'button';
  button.setAttribute('aria-haspopup', 'dialog');
  button.addEventListener('click', () => {
    const dialog = element('dialog', 'dialog evidence-dialog');
    dialog.setAttribute('aria-label', ref.kind || '法律依据');
    const close = element('button', 'evidence-button', '关闭');
    close.type = 'button';
    close.addEventListener('click', () => dialog.close());
    dialog.addEventListener('close', () => dialog.remove(), { once: true });
    dialog.addEventListener('click', event => {
      if (event.target !== dialog) return;
      const r = dialog.getBoundingClientRect();
      if (event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom) dialog.close();
    });
    const citations = element('section', 'citations');
    const heading = element('div', 'citations-heading');
    heading.append(element('h3', '', ref.kind || '引用依据'));
    if (verifiedOn) heading.append(element('small', '', '资料核验于 ' + verifiedOn));
    ref.card.open = true;
    citations.append(heading, ref.card);
    dialog.append(close, citations);
    document.body.append(dialog);
    dialog.showModal();
  });
  return button;
}

function isCancelled(result) {
  return result.status === codes.cancelled || result.stop_reason === codes.userCancelled;
}

function renderResult(turn, result, process) {
  const source = result.route === routes.source;
  const stopped = isCancelled(result);
  renderHeader(turn, source ? '法条查询' : stopped ? '已停止' : '');
  const body = element('div', 'answer-body');
  if (!stopped && result.safety_notice) {
    body.append(element('aside', 'response-text', result.safety_notice));
  }
  if (stopped) body.append(element('p', 'response-text', '已停止本次请求。'));

  const issues = (result.issues || []).filter((issue) => !stopped || issue.status !== codes.cancelled);
  const numbered = !source;
  const cards = new Map();
  for (const citation of result.citations || []) {
    if (citation.id && !cards.has(citation.id)) cards.set(citation.id, citationCard(citation, cards.size + 1, numbered));
  }
  for (const ref of result.web_references || []) {
    if (!ref.id || cards.has(ref.id) || !officialURL(ref.url)) continue;
    cards.set(ref.id, citationCard({ ...ref, document_type: 'web', source_url: ref.url }, cards.size + 1, numbered));
  }
  // Live completion and replay share the Agent's paragraph and citation order.
  const cited = new Set();
  for (const issue of issues) {
    if (!issue.text || !['answered', 'guidance', 'needs_clarification', 'out_of_scope', 'insufficient_evidence', 'needs_review'].includes(issue.status)) {
      body.append(renderIssue(issue));
      continue;
    }
    const paragraph = issueBody(issue.text);
    if (issue.status === 'answered' || issue.status === 'guidance') {
      const end = paragraph.querySelectorAll('p, li, h4');
      const tail = end[end.length - 1];
      for (const id of new Set([...(issue.citation_ids || []), ...(issue.web_ids || [])])) {
        const ref = cards.get(id);
        if (!tail || !ref) continue;
        tail.append(citationMarker(ref, ref.kind === '官网参考' ? null : result.verified_on));
        cited.add(id);
      }
    }
    body.append(paragraph);
  }
  if (!body.childElementCount) {
    body.append(element('p', 'response-text', issueLabels.get(result.status) || '本次请求未返回可显示的结果。'));
  }
  if (process || result.process) {
    const trace = (process || new ProcessView()).finish(result, { cited, cards, verifiedOn: result.verified_on });
    if (trace) turn.content.append(trace);
  }
  turn.content.append(body);

  if (result.web_references?.length && !stopped) {
    const section = element('details', 'research-details web-references');
    section.append(element('summary', '', '联网参考 · 官方网页'));
    const listed = new Set();
    for (const ref of result.web_references) {
      const link = officialLink(ref);
      if (!link || listed.has(ref.url)) continue;
      listed.add(ref.url);
      const card = element('div', 'response-text');
      card.append(link, element('small', '', ' · ' + link.hostname + ' · 检索于 ' +
        new Date(ref.checked_at).toLocaleString('zh-CN')));
      if (ref.excerpt && !ref.id) card.append(element('p', '', ref.excerpt));
      section.append(card);
    }
    section.append(element('small', '', '网页信息可能更新，请打开原文核实适用条件。'));
    if (section.childElementCount > 2) turn.content.append(section);
  }

  if (cards.size && (source || !cited.size)) {
    const citations = element('section', 'citations');
    const label = source ? '匹配原文' : '检索资料（未作为结论依据）';
    const heading = element('div', 'citations-heading');
    heading.append(element('h3', '', label));
    if (result.verified_on) heading.append(element('small', '', `核验于 ${result.verified_on}`));
    citations.append(heading);
    citations.setAttribute('aria-label', label);
    for (const { card } of cards.values()) {
      card.open = source && cards.size === 1;
      citations.append(card);
    }
    turn.content.append(citations);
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

function maybeScroll() {
  if (!followLatest || scrollFrame) return;
  scrollFrame = requestAnimationFrame(() => {
    scrollFrame = 0;
    if (followLatest) scrollLatest();
  });
}

class StreamView {
  constructor(turn) {
    this.turn = turn;
    this.lastID = 0;
    this.usedParts = false;
    this.process = new ProcessView();
    this.answers = new Map();
    this.liveStep = false;
    this.draftHistory = [];
    this.pending = new Map();
    this.frame = 0;

    this.drafts = element('div', 'stream-drafts');
    turn.content.append(this.process.root, this.drafts);
  }

  accept(id, part) {
    if (!part || !Number.isSafeInteger(id) || id <= this.lastID) return;
    this.lastID = id;
    this.usedParts = true;
    switch (part.type) {
      case 'activity': {
        const step = part.activity;
        this.process.hasActivity = true;
        this.process.update(step);
        if (step?.state === 'running') {
          const action = activityTypes.get(step.kind)?.[2] || '正在调用工具';
          const phase = ['search_statutes', 'lookup_statute', 'list_statutes', 'search_cases', 'web_search'].includes(step.kind) ? 'searching' : 'checking';
          renderProgress(this.turn, step.summary || action, phase);
        }
        break;
      }
      case 'start-step':
        this.liveStep = true;
        break;
      case 'finish-step':
        this.saveDraft();
        this.liveStep = false;
        break;
      case 'status':
        if (part.stage === 'safety' && part.label) {
          if (!this.safety) {
            this.safety = element('aside', 'response-text', part.label);
            this.process.root.before(this.safety);
          }
          break;
        }
        if (part.label && !this.process.hasActivity) renderProgress(this.turn, part.label, part.stage);
        break;
      case 'retrieval-start':
      case 'retrieval-summary':
        this.process.retrieval(part);
        break;
      case 'text-delta':
        if (this.process.latest?.kind === 'model' && this.process.latest.state === 'running' && !this.process.latest.summary) {
          this.process.update({ ...this.process.latest, summary: '正在起草答复' });
        }
        this.queueText(part);
        break;
      case 'text-reset':
        this.resetDrafts();
        renderProgress(this.turn, '正在核对答复', 'checking');
        break;
      case 'finish':
        this.flush();
        this.turn.stateLabel?.parentElement.classList.add('is-paused');
        break;
      default:
        break;
    }
  }

  showInterrupted() {
    renderHeader(this.turn);
    if (this.safety) this.turn.content.append(this.safety);
    const trace = this.process.finish();
    if (trace) this.turn.content.append(trace);
  }

  queueText(part) {
    if (typeof part.delta !== 'string' || !part.delta) return;
    const index = Number.isInteger(part.issueIndex) ? part.issueIndex : 0;
    this.pending.set(index, (this.pending.get(index) || '') + part.delta);
    if (!this.frame) this.frame = requestAnimationFrame(() => this.flush());
  }

  flush() {
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    if (!this.pending.size) return;
    if (!this.answers.size) renderProgress(this.turn, '正在生成答复', 'drafting');
    for (const [index, delta] of this.pending) {
      let text = this.answers.get(index);
      if (!text) {
        const block = element('div', 'stream-answer');
        text = document.createTextNode('');
        const body = element('div', 'issue-text');
        body.append(text);
        block.append(element('small', 'draft-label', '草稿 · 正在核对依据'), body);
        this.drafts.append(block);
        this.answers.set(index, text);
      }
      text.appendData(delta);
    }
    this.pending.clear();
    maybeScroll();
  }

  saveDraft() {
    if (!this.liveStep) return;
    this.flush();
    const text = [...this.answers].sort(([a], [b]) => a - b)
      .map(([, node]) => node.data.trim()).filter(Boolean).join('\n\n');
    if (text && this.draftHistory.at(-1) !== text) this.draftHistory.push(text);
  }

  showDraftHistory() {
    if (!this.draftHistory.length) return;
    const details = element('details', 'research-details draft-history');
    const summary = element('summary');
    summary.append(icon('chevron'), document.createTextNode('生成草稿 · ' + this.draftHistory.length + ' 版'));
    details.append(summary, element('p', 'draft-warning', '草稿可能包含错误或已删除的推断，仅供对照。请以最终答复和引用原文为准。'));
    for (const [index, text] of this.draftHistory.entries()) {
      const draft = element('div', 'draft-version');
      if (this.draftHistory.length > 1) draft.append(element('small', '', '草稿 ' + (index + 1)));
      draft.append(element('p', 'response-text', text));
      details.append(draft);
    }
    this.turn.content.append(details);
  }

  resetDrafts() {
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    this.pending.clear();
    this.answers.clear();
    this.drafts.replaceChildren();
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
let workspaceSession = false;
function conversationPath() {
  return accountMode ? accounts : '/api/v1/visitor/conversations';
}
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
  workspaceSession = mode === 'account' || mode === 'visitor';
  accountMode = mode === 'account';
  accountForm.hidden = accountMode;
  logout.hidden = !accountMode;
  byId('account-section').hidden = false;
  byId('new-conversation').hidden = !workspaceSession;
  byId('account-history-title').textContent = accountMode ? '历史咨询' : '临时咨询';
  byId('account-title').textContent = accountMode ? '我的账户' : '登录或注册';
  byId('identity-label').textContent = accountMode ? '我的账户' : '登录';
  byId('open-memories').hidden = !accountMode;
  if (!accountMode) accountHistory.replaceChildren();
}

async function loadHistory(before = '') {
  const page = await accountRequest(conversationPath() + (before ? '?before=' + encodeURIComponent(before) : ''));
  if (before) accountHistory.lastElementChild?.remove();
  else accountHistory.replaceChildren();
  function addAction(label, action, id = '') {
    const row = element('li');
    const button = element('button', 'history-button', label);
    button.type = 'button';
    button.disabled = Boolean(active) || syncing || accountBusy;
    if (id) {
      button.title = label;
      button.dataset.conversationId = id;
      if (selectedID === id) button.setAttribute('aria-current', 'true');
    }
    button.addEventListener('click', () => void accountAction(action));
    row.append(button);
    accountHistory.append(row);
  }
  byId('empty-history').hidden = Boolean(page.items?.length);
  for (const item of page.items || []) addAction(item.title || '未命名咨询', async () => {
    restoreConversation(await accountRequest(conversationPath() + '/' + encodeURIComponent(item.id)));
    setDrawer(false);
    focusInput();
  }, item.id);
  if (page.next_before) addAction('加载更多', () => loadHistory(page.next_before));
}

byId('open-account').addEventListener('click', () => {
  if (!accountDialog.open) accountDialog.showModal();
});
byId('new-conversation').addEventListener('click', () => void accountAction(async () => {
  restoreConversation(await accountRequest(conversationPath(), 'POST'));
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
  expandOutline(false);
  if (selectedID !== data.id) {
    for (const field of [message, statute, article, applicableDate]) {
      field.value = '';
      if (field !== applicableDate) syncField(field);
    }
  }
  selectedID = data.id || '';
  byId('open-memories').hidden = !accountMode;
  for (const button of accountHistory.querySelectorAll('[data-conversation-id]')) {
    if (button.dataset.conversationId === selectedID) button.setAttribute('aria-current', 'true');
    else button.removeAttribute('aria-current');
  }
  turns = [];
  jumpLatest.hidden = true;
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
  if (turns.length) {
    scrollLatest();
    markQuestion();
  }
}

function memoryButton(label, action, style = 'secondary-button') {
  const button = element('button', style, label);
  button.type = 'button';
  button.addEventListener('click', async () => {
    const view = memoryView;
    const controls = Array.from(memoryDialog.querySelectorAll('button, textarea, select'));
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
  return accountMode && memoryDialog.open && view === memoryView && view.conversationID === selectedID;
}

const memoryLabels = { fact: '当前事项', language: '语言', tone: '语气', detail: '详略', structure: '结构' };
const preferenceLimit = 120;

async function loadMemories(view) {
  const [profile, matter] = await Promise.all([
    accountRequest(memories + '?scope=account'),
    view.conversationID ? accountRequest(memories + '?conversation_id=' + encodeURIComponent(view.conversationID)) : null,
  ]);
  if (!isCurrentMemoryView(view)) return;
  renderMemories(byId('preference-list'), profile.items, '暂无偏好。可以在提问时说「以后请先给结论，再列步骤」。');
  if (matter) renderMemories(memoryList, matter.items, '还没有保存事项记忆。');
}

function renderMemories(list, items, empty) {
  list.replaceChildren();
  for (const item of items) {
    const row = element('li');
    const field = element('textarea');
    const account = item.scope === 'account';
    const limit = account ? preferenceLimit : 1000;
    const label = memoryLabels[item.kind] || '当前事项';
    if (account) row.append(element('strong', '', label));
    field.setAttribute('aria-label', label + '记忆内容');
    field.value = item.text;
    const path = memories + '/' + encodeURIComponent(item.id);
    const actions = element('div', 'memory-actions');
    actions.append(memoryButton('保存修改', async (current) => {
      const text = field.value.trim();
      if (!text || Array.from(text).length > limit) {
        memoryFeedback.textContent = `请输入 1 至 ${limit} 字的记忆内容。`;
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
    list.append(row);
  }
  if (!items.length) list.append(element('li', 'empty-history', empty));
}

function prepareMemory(stored) {
  const suggestion = stored.result.memory_suggestion;
  const select = element('select');
  select.setAttribute('aria-label', '记忆用途');
  for (const [kind, label] of Object.entries(memoryLabels)) {
    select.add(new Option(kind === 'fact' ? '仅当前事项' : '账号偏好 · ' + label, kind));
  }
  select.value = suggestion?.kind || 'fact';
  const field = element('textarea');
  field.setAttribute('aria-label', '要记住的原话');
  field.value = suggestion?.quote || stored.message;
  const hint = element('p');
  const explain = () => {
    hint.textContent = select.value === 'fact'
      ? '仅在当前事项中使用。可以删去首尾无关内容，保留连续原话。'
      : '将用于所有咨询。只保留表达偏好的连续原话，最多 120 字。';
  };
  select.addEventListener('change', explain);
  explain();
  const actions = element('div', 'memory-actions');
  actions.append(memoryButton('预览记忆', async (view) => {
    const text = field.value.trim();
    const account = select.value !== 'fact';
    if (!text || !stored.message.includes(text) || (account && Array.from(text).length > preferenceLimit)) {
      memoryFeedback.textContent = '请保留提问中的连续原话，账号偏好限 120 字。';
      return;
    }
    const proposal = await accountRequest('/api/v1/memory-proposals', 'POST', {
      conversation_id: view.conversationID, message_id: stored.message_id,
      scope: account ? 'account' : 'conversation', kind: select.value, text,
    });
    if (!isCurrentMemoryView(view)) return;
    const confirm = element('div', 'memory-actions');
    confirm.append(memoryButton('返回修改', async () => showEditor()), memoryButton('确认保存', async (current) => {
      await accountRequest(memories, 'POST', { proposal_id: proposal.id });
      if (!isCurrentMemoryView(current)) return;
      memoryProposal.hidden = true;
      await loadMemories(current);
      if (isCurrentMemoryView(current)) memoryFeedback.textContent = account ? '已保存账号偏好，下次咨询生效。' : '已保存到当前事项。';
    }, 'submit-button'));
    memoryProposal.replaceChildren(
      element('strong', '', account ? '所有咨询 · ' + memoryLabels[proposal.kind] : '仅当前事项'),
      element('p', '', proposal.text),
    );
    if (proposal.previous) memoryProposal.append(element('p', '', '将替换原偏好「' + proposal.previous.text + '」'));
    memoryProposal.append(confirm);
  }, 'submit-button'));
  function showEditor() {
    memoryProposal.replaceChildren(element('p', '', suggestion ? '助手建议记住以下原话。确认后将按所选用途保存。' : '选择这段原话的用途。'), select, field, hint, actions);
  }
  showEditor();
  memoryProposal.hidden = false;
}

async function openMemory(stored = null) {
  if (!accountMode || syncing || active || memoryDialog.open) return;
  memoryList.replaceChildren();
  byId('preference-list').replaceChildren();
  byId('matter-memories').hidden = !selectedID;
  memoryProposal.replaceChildren();
  memoryProposal.hidden = true;
  memoryFeedback.textContent = '正在读取记忆…';
  setDrawer(false);
  memoryDialog.showModal();
  const view = { conversationID: selectedID };
  memoryView = view;
  try {
    await loadMemories(view);
    if (!isCurrentMemoryView(view)) return;
    if (stored) prepareMemory(stored);
    memoryFeedback.textContent = '';
  } catch {
    if (isCurrentMemoryView(view)) memoryFeedback.textContent = '暂时无法读取记忆，请重新打开窗口。';
  }
}

function addMemoryAction(turn, stored) {
  if (!accountMode || !stored?.message_id || stored.result?.route !== routes.agent) return;
  if (isCancelled(stored.result) || stored.result.status === 'service_unavailable') return;
  const label = stored.result.memory_suggestion ? '查看记忆建议' : '加入记忆';
  const button = element('button', 'text-button memory-entry', label);
  button.type = 'button';
  button.addEventListener('click', () => void openMemory(stored));
  turn.node.querySelector('.user-message').after(button);
}

memoryDialog.addEventListener('close', () => {
  memoryView = null;
  memoryProposal.replaceChildren();
  memoryList.replaceChildren();
  byId('preference-list').replaceChildren();
});
byId('open-memories').addEventListener('click', () => void openMemory());

async function syncSession(method = 'GET') {
  if (syncing) return false;
  const clearing = method === 'DELETE';
  syncing = true;
  syncControls();
  showNotice(clearing ? '正在删除当前会话…' : '正在连接咨询工作区…');
  try {
    if (!clearing) {
      const session = await api(auth + '/session');
      if (session.code !== codes.ok && session.status !== 404) throw new Error(session.code);
      updateIdentity(session.data?.mode);
    }
    const deleting = clearing && workspaceSession && selectedID;
    if (deleting) {
      await accountRequest(conversationPath() + '/' + encodeURIComponent(selectedID), 'DELETE');
      ready = false;
      restoreConversation({ turns: [] });
    }
    const { code, data } = await api(paths.conversation, deleting ? 'GET' : method);
    if (code !== codes.ok || !Array.isArray(data?.turns)) throw new Error(errorMessages.get(code));
    restoreConversation(data);
    if (workspaceSession) await loadHistory();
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
      announce('已删除会话。');
    }
    return true;
  } catch (error) {
    if (!clearing) ready = false;
    const fallback = clearing ? '暂时无法删除会话，请重试。' : '暂时无法连接咨询工作区，请重试。';
    showNotice(error.message === errorMessages.get(codes.rateLimited) ? error.message : fallback, !ready);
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
  view.resetDrafts();
  if (code === 'auth_required') {
    if (input.message) message.value = input.message;
    return;
  }
  if (resultAvailable(data)) {
    const processFocus = view.process.root.contains(document.activeElement);
    renderResult(turn, data, view.process);
    if (!isCancelled(data) && !request.cancelling) view.showDraftHistory();
    if (processFocus) view.process.root.querySelector('summary').focus({ preventScroll: true });
    maybeScroll();
    if (workspaceSession && !accountMode) {
      await loadHistory().catch(() => showNotice('暂时无法刷新临时咨询列表。'));
    }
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
    if (code !== codes.ok || isCancelled(data) || ['retrieval_only', 'service_unavailable'].includes(data.status)) appendRetry(request);
    announce(isCancelled(data) ? '已停止本次请求。' : '本次结果已返回。');
    return;
  }

  view.showInterrupted();
  const feedback = errorMessages.get(code) || '暂时无法获取结果，请重试。';
  turn.content.append(element('p', 'response-text', feedback));
  if (code !== codes.badRequest && code !== codes.tooLarge) {
    appendRetry(request, { replay: code !== codes.keyConflict, reconnect: code === codes.notFound });
  }
  announce(feedback);
}

async function submit(input, key = createKey(), previousTurn = null) {
  if (active || syncing || accountBusy || !ready) return;
  if (workspaceSession && selectedID && !input.conversation_id) input = { ...input, conversation_id: selectedID };
  const turn = previousTurn || addTurn(displayInput(input), true);
  const action = input.mode === routes.source ? '正在查找原文' : '正在查找依据';
  const request = { input, key, turn, action, admitted: false, cancelling: false };
  active = request;
  renderHeader(turn, action, input.mode !== routes.source);
  const view = new StreamView(turn);
  const onEvent = (event, payload) => {
    if (request.cancelling) return;
    if (event === 'progress' && Object.hasOwn(progressLabels, payload.stage)) {
      request.admitted = true;
      syncControls();
      request.action = input.mode === routes.source && payload.stage === 'searching'
        ? '正在查找原文'
        : progressLabels[payload.stage];
      if (!view.process.hasActivity) renderProgress(turn, request.action, payload.stage);
    }
    // 新协议下 issue 帧是冗余的：答案已由 text-delta 逐字渲染。
    if (event === 'issue' && !view.usedParts && payload.status !== codes.cancelled) {
      turn.content.append(renderIssue(payload));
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
    view.resetDrafts();
    const feedback = '连接中断，暂时无法确认结果。请重试这条请求。';
    view.showInterrupted();
    turn.content.append(element('p', 'response-text', feedback));
    appendRetry(request, { replay: true });
    announce(feedback);
  } finally {
    clearInterval(view.process.timer);
    active = null;
    syncControls();
  }
}

async function cancel() {
  if (!active?.admitted || active.cancelling) return;
  const request = active;
  const restoreFocus = document.activeElement === stop;
  const state = request.turn.stateLabel?.parentElement;
  const previousLabel = request.turn.stateLabel?.textContent;
  request.cancelling = true;
  state?.classList.add('is-paused');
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
  state?.classList.remove('is-paused');
  renderProgress(request.turn, previousLabel || request.action);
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
