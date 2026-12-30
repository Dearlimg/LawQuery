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
    label: '法律图谱', heading: '查找法条原文',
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

const graph = byId('graph');
const graphToggle = byId('graph-toggle');

const topicNames = new Map(Object.entries({
  labor: '劳动用工', rental: '房屋租赁', injury: '人身损害', family: '婚姻家庭',
  contract: '合同', property: '物权', tort: '侵权责任', criminal: '刑事法律',
  personality: '人格权', inheritance: '继承', civil_general: '民法总则', general: '综合法规',
}));

function graphButton(label, action, style = 'text-button') {
  const button = element('button', style, label);
  button.type = 'button';
  button.addEventListener('click', action);
  return button;
}

let graphRequest = 0;
async function loadGraph() {
  const request = ++graphRequest;
  graph.textContent = '正在读取 Agent 法库…';
  const result = await api('/api/v1/corpus/graph').catch(() => null);
  if (request !== graphRequest) return;
  if (result?.code !== 'ok' || !result.data?.nodes?.length) {
    graph.replaceChildren(result?.code === 'ok' ? '当前快照暂无可浏览法条。' : '法库目录暂时不可用。', graphButton('重新加载', loadGraph));
    return;
  }
  const { nodes, snapshot, verified_on } = result.data;
  const topics = new Map();
  for (const node of nodes) {
    if (!topics.has(node.topic)) topics.set(node.topic, []);
    topics.get(node.topic).push(node);
  }
  const total = nodes.reduce((sum, n) => sum + n.articles.length, 0);
  const title = element('h1', '', '法律知识图谱');
  const info = element('p', '', 'Agent 可检索 · ' + new Set(nodes.map(n => n.title)).size + ' 部法规 · ' + total + ' 条 · 快照 ' + snapshot + '（' + verified_on + '）');
  const trail = element('nav', 'graph-nav');
  const map = element('div', 'graph-map');
  graph.replaceChildren(title, info, trail, map);

  function articleLabel(key) {
    const [number, extra] = key.split('-');
    return '第' + number + '条' + (extra ? '之' + extra : '');
  }

  function selectArticle(doc, key) {
    statute.value = doc.title;
    article.value = articleLabel(key);
    applicableDate.value = verified_on;
    for (const field of [statute, article, applicableDate]) syncField(field);
    showGraph(false);
    syncControls();
    if (!send.disabled && !send.hidden) form.requestSubmit();
    else focusInput();
  }

  function draw(topic, doc, range) {
    const name = key => topicNames.get(key) || key || '未分类';
    const docs = topics.get(topic);
    const keys = range || doc?.articles;
    const branches = [];
    const limit = map.clientWidth < 600 ? 6 : 12;
    if (!docs) {
      for (const [key, laws] of topics) {
        branches.push([name(key), laws.length + ' 部 · ' + laws.reduce((sum, law) => sum + law.articles.length, 0) + ' 条', () => draw(key), laws.length]);
      }
    } else if (!doc) {
      for (const law of docs) branches.push([law.title, law.articles.length + ' 条', () => draw(topic, law), law.articles.length]);
    } else if (keys.length > limit) {
      const size = Math.ceil(keys.length / limit);
      for (let i = 0; i < keys.length; i += size) {
        const part = keys.slice(i, i + size);
        branches.push([part[0] + ' 至 ' + part.at(-1) + ' 条', part.length + ' 条', () => draw(topic, doc, part), part.length]);
      }
    } else {
      for (const key of keys) branches.push([articleLabel(key), '查看原文', () => selectArticle(doc, key)]);
    }
    function page(index) {
      trail.replaceChildren(graphButton('全部领域', () => draw()));
      if (docs) trail.append(' / ', graphButton(name(topic), () => draw(topic)));
      if (doc) trail.append(' / ', graphButton(doc.title, () => draw(topic, doc)));
      if (doc) {
        const related = nodes.filter(other => other.title === doc.title && other.topic !== topic);
        if (related.length) trail.append('同法其他领域');
        for (const other of related) {
          trail.append(graphButton(name(other.topic), () => draw(other.topic, other)));
        }
      }
      if (branches.length > limit) {
        const pages = Math.ceil(branches.length / limit);
        if (index) trail.append(graphButton('上一页', () => page(index - 1)));
        trail.append((index + 1) + ' / ' + pages);
        if (index + 1 < pages) trail.append(graphButton('下一页', () => page(index + 1)));
      }
      const hub = element('strong', 'graph-hub', doc?.title || (docs ? name(topic) : 'Agent 法库'));
      const edges = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      edges.setAttribute('aria-hidden', 'true');
      const plane = element('div', 'graph-plane');
      plane.append(edges, hub);
      map.replaceChildren(plane);
      graphViewport(map, plane);
      for (const [label, detail, click, count] of branches.slice(index * limit, (index + 1) * limit)) {
        const node = graphButton('', click, 'graph-node');
        node.append(element('span', '', label));
        node.append(element('small', '', detail));
        node.dataset.count = count || 0;
        node.title = label + ' · ' + detail;
        plane.append(node);
      }
      if (graph.hidden) return;
      stage.scrollTop = 0;
      graph.focus({ preventScroll: true });
      connectGraph();
    }
    page(0);
  }
  draw();
}

function graphViewport(map, plane) {
  let x = 0, y = 0, zoom = 1, drag;
  function render() {
    plane.style.transform = 'translate(' + x + 'px,' + y + 'px) scale(' + zoom + ')';
  }
  function reset() {
    x = y = 0;
    zoom = 1;
    render();
  }
  function scale(factor, dx = 0, dy = 0) {
    const next = Math.min(3, Math.max(.6, zoom * factor));
    x = dx + (x - dx) * next / zoom;
    y = dy + (y - dy) * next / zoom;
    zoom = next;
    render();
  }
  const controls = element('div', 'graph-controls');
  for (const [label, title, action] of [
    ['−', '缩小', () => scale(.8)], ['＋', '放大', () => scale(1.25)], ['复位', '复位', reset],
  ]) {
    const button = graphButton(label, action, 'graph-control');
    button.title = title;
    button.setAttribute('aria-label', title);
    controls.append(button);
  }
  map.append(controls);
  map.onwheel = e => {
    if (e.ctrlKey) return;
    e.preventDefault();
    const rect = map.getBoundingClientRect();
    scale(Math.exp(-e.deltaY * .0015), e.clientX - rect.left - rect.width / 2, e.clientY - rect.top - rect.height / 2);
  };
  map.onpointerdown = e => {
    if (!e.isPrimary || e.button || e.target.closest('.graph-controls')) return;
    const node = e.target.closest('.graph-node');
    if (node) {
      node.setPointerCapture(e.pointerId);
      drag = { id: e.pointerId, node, x: e.clientX, y: e.clientY };
      return;
    }
    map.setPointerCapture(e.pointerId);
    drag = { id: e.pointerId, x: e.clientX - x, y: e.clientY - y };
  };
  map.onpointermove = e => {
    if (drag?.id !== e.pointerId) return;
    if (drag.node) {
      const dx = e.clientX - drag.x, dy = e.clientY - drag.y;
      if (!drag.active && Math.hypot(dx, dy) < 5) return;
      drag.active = true;
      plane.motion?.pull(drag.node, dx / zoom, dy / zoom);
      return;
    }
    x = e.clientX - drag.x;
    y = e.clientY - drag.y;
    render();
  };
  map.onlostpointercapture = e => {
    if (drag?.id !== e.pointerId) return;
    if (drag.active) {
      plane.motion?.release();
      // Suppress only the synthetic click following this drag.
      const cancel = event => event.stopImmediatePropagation();
      plane.addEventListener('click', cancel, { capture: true, once: true });
      setTimeout(() => plane.removeEventListener('click', cancel, true), 0);
    }
    drag = null;
  };
  plane.onfocusin = e => {
    if (e.target.matches(':focus-visible')) reset();
  };
}

function connectGraph() {
  const plane = graph.querySelector('.graph-plane');
  if (graph.hidden || !plane) return;
  const svg = plane.querySelector('svg');
  const nodes = [...plane.querySelectorAll('.graph-node')];
  const w = plane.clientWidth, h = plane.clientHeight;
  const narrow = w < 600;
  if (plane.motion?.width === w && plane.motion.height === h) return;
  const enter = !plane.motion;
  plane.motion?.stop();
  const bodies = [];
  svg.replaceChildren();
  nodes.forEach((node, i) => {
    const angle = 2 * Math.PI * i / nodes.length - Math.PI / 2;
    const radius = narrow ? 1 : [.96, .82, 1, .87, .94][i % 5];
    const x = w / 2 + Math.cos(angle) * (w / 2 - (narrow ? 50 : 98)) * radius;
    const y = h / 2 + Math.sin(angle) * (h / 2 - 94) * radius;
    node.style.left = x + 'px';
    node.style.top = y + 'px';
    const count = Number(node.dataset.count);
    node.style.setProperty('--dot', Math.min(22, 10 + Math.sqrt(count) * 2) + 'px');
    const group = document.createElementNS(svg.namespaceURI, 'g');
    const line = document.createElementNS(svg.namespaceURI, 'path');
    let d = '';
    // Limit child previews while showing exact totals on each branch.
    for (let j = 0; j < Math.min(count, 24); j++) {
      // Leave the sector below the node clear for its caption.
      const a = Math.PI + ((j * .618 + i * .13) % 1) * Math.PI;
      const r = (17 + Math.sqrt(j) * 8) * (narrow ? .55 : 1);
      const cx = x + Math.cos(a) * r, cy = y + Math.sin(a) * r;
      d += 'M' + x + ',' + y + 'L' + cx + ',' + cy;
      const dot = document.createElementNS(svg.namespaceURI, 'circle');
      dot.setAttribute('cx', cx);
      dot.setAttribute('cy', cy);
      dot.setAttribute('r', narrow ? 2 : 3);
      dot.style.animationDelay = (j % 6) * 35 + 'ms';
      group.append(dot);
    }
    bodies.push({ node, group, line, d, x, y });
    group.prepend(line);
    svg.append(group);
    node.onmouseenter = node.onfocus = () => group.classList.add('lit');
    node.onmouseleave = node.onblur = () => group.classList.remove('lit');
  });
  plane.motion = simulateGraph(plane, bodies, w, h, enter);
}

// Positions are offsets from the radial layout. Each branch has a spring
// to its resting position and repels nearby branches during a drag.
function simulateGraph(plane, bodies, width, height, enter) {
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  let held, frame, last, until;
  function paint(b) {
    const offset = 'translate(' + b.dx + 'px,' + b.dy + 'px)';
    b.node.style.transform = b.group.style.transform = offset;
    b.line.setAttribute('d', 'M' + (width / 2 - b.dx) + ',' + (height / 2 - b.dy) +
      'L' + b.x + ',' + b.y + b.d);
  }
  function step() {
    for (const b of bodies) {
      if (b === held) continue;
      let fx = -b.dx * .105, fy = -b.dy * .105;
      for (const other of bodies) {
        if (other === b) continue;
        const x = b.x + b.dx - other.x - other.dx;
        const y = b.y + b.dy - other.y - other.dy;
        const distance = Math.max(1, Math.hypot(x, y));
        const reach = Math.min(other === held ? 165 : 92, Math.hypot(b.x - other.x, b.y - other.y));
        const force = Math.max(0, reach - distance) * .13 / distance;
        fx += x * force;
        fy += y * force;
      }
      b.vx = b.vx * .58 + fx;
      b.vy = b.vy * .58 + fy;
    }
    for (const b of bodies) {
      if (b === held) continue;
      b.dx += b.vx;
      b.dy += b.vy;
    }
  }
  function tick(now) {
    frame = 0;
    if (!plane.isConnected || graph.hidden || reduced.matches || (!held && now >= until)) {
      for (const b of bodies) {
        if (b !== held) Object.assign(b, { dx: 0, dy: 0, vx: 0, vy: 0 });
        paint(b);
      }
      return;
    }
    // Fixed simulation steps keep damping consistent on high-refresh displays.
    last = Math.max(last, now - 64);
    while (last + 1000 / 60 <= now) {
      step();
      last += 1000 / 60;
    }
    bodies.forEach(paint);
    frame = requestAnimationFrame(tick);
  }
  function wake() {
    until = performance.now() + 600;
    if (!frame) {
      last = performance.now();
      frame = requestAnimationFrame(tick);
    }
  }
  for (const b of bodies) {
    const start = enter && !reduced.matches ? .64 : 0;
    b.dx = (width / 2 - b.x) * start;
    b.dy = (height / 2 - b.y) * start;
    b.vx = b.vy = 0;
    paint(b);
  }
  if (enter && !reduced.matches) wake();
  return {
    width, height,
    stop: () => cancelAnimationFrame(frame),
    pull(node, dx, dy) {
      held = bodies.find(b => b.node === node);
      held.dx = Math.min(width - held.x - 24, Math.max(24 - held.x, dx));
      held.dy = Math.min(height - held.y - 50, Math.max(24 - held.y, dy));
      held.vx = held.vy = 0;
      paint(held);
      wake();
    },
    release() {
      held = null;
      wake();
    },
  };
}
new ResizeObserver(connectGraph).observe(graph);

function showGraph(open) {
  graph.hidden = !open;
  if (!open && mode !== routes.source) graphRequest++;
  form.hidden = open;
  graphToggle.hidden = mode !== routes.source;
  graphToggle.textContent = open ? '按条号或日期查原文' : '返回法律图谱';
  renderVisibility();
  if (open) {
    expandOutline(false);
    connectGraph();
    jumpLatest.hidden = true;
    stage.scrollTop = 0;
  }
}

graphToggle.addEventListener('click', () => {
  showGraph(graph.hidden);
  focusInput();
});

function focusInput() {
  if (!graph.hidden) return graph.focus({ preventScroll: true });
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
  showGraph(source);
  if (source) loadGraph();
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
  conversation.hidden = empty || !graph.hidden;
  byId('welcome').hidden = !empty || !graph.hidden;
  outline.hidden = turns.length < 2 || !graph.hidden;
  message.placeholder = empty ? '描述你的问题，请隐去个人信息。' : '继续追问，请隐去个人信息。';
}

function scrollLatest() {
  if (!graph.hidden) return;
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
  if (!graph.hidden) return;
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
    if (!graph.hidden) setMode(routes.agent);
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
  const notices = new Set();
  for (const issue of issues) {
    if (issue.text && ['insufficient_evidence', 'needs_review'].includes(issue.status)) {
      const key = issue.status + '\n' + issue.text;
      if (notices.has(key)) continue;
      notices.add(key);
    }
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
    if (!this.answers.size) {
      renderProgress(this.turn, '正在生成答复', 'drafting');
      this.drafts.append(element('small', 'draft-label', '草稿 · 正在核对依据'));
    }
    for (const [index, delta] of this.pending) {
      let text = this.answers.get(index);
      if (!text) {
        const block = element('div', 'stream-answer');
        text = document.createTextNode('');
        const body = element('div', 'issue-text');
        body.append(text);
        block.append(body);
        this.drafts.append(block);
        this.answers.set(index, text);
      }
      text.appendData(delta);
    }
    this.pending.clear();
    maybeScroll();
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
    const saved = await accountRequest(conversationPath() + '/' + encodeURIComponent(item.id));
    if (!graph.hidden) setMode(routes.agent);
    restoreConversation(saved);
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
