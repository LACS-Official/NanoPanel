/* 服务管理页回归
 * 1) 导航含「服务」项，视图容器与 viewMeta/switchView 接线完整；
 * 2) 操作按钮走 data-act 白名单，无内联事件处理器（CSP 严格模式）；
 * 3) loadServices 渲染状态/单元名/启停按钮，名称转义防注入；
 * 4) serviceAction 调用正确端点并二次确认。 */
const fs = require('fs');
const path = require('path');
const assert = require('assert');

const root = path.join(__dirname, '..', '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const js = read('web/app.js');
const html = read('web/index.html');
const results = [];
function check(name, fn) {
  try { fn(); results.push(true); console.log('  PASS  ' + name); }
  catch (e) { results.push(false); console.error('  FAIL  ' + name + ' -> ' + e.message); }
}
async function checkAsync(name, fn) {
  try { await fn(); results.push(true); console.log('  PASS  ' + name); }
  catch (e) { results.push(false); console.error('  FAIL  ' + name + ' -> ' + e.message); }
}

function extractFn(name) {
  const m = js.match(new RegExp('(?:async\\s+)?function\\s+' + name + '\\s*\\('));
  if (!m) throw new Error('未找到函数 ' + name);
  let i = js.indexOf('{', m.index + m[0].length - 1);
  let depth = 0, inStr = null, escaped = false;
  for (; i < js.length; i++) {
    const c = js[i];
    if (inStr) {
      if (escaped) { escaped = false; continue; }
      if (c === '\\') { escaped = true; continue; }
      if (c === inStr) inStr = null;
      continue;
    }
    if (c === '"' || c === "'" || c === '`') { inStr = c; continue; }
    if (c === '{') depth++;
    else if (c === '}') { depth--; if (depth === 0) return js.slice(m.index, i + 1); }
  }
  throw new Error('函数大括号未闭合: ' + name);
}

const escImpl = (v) => String(v == null ? '' : v)
  .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
  .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
function makeDom() {
  const nodes = {};
  const mk = () => ({
    textContent: '', innerHTML: '', style: {}, dataset: {},
    addEventListener() {},
    classList: { add() {}, remove() {}, contains() { return false; } }
  });
  return { nodes, document: { getElementById: (id) => (nodes[id] = nodes[id] || mk()) } };
}
function build(dom, callMock, toastMock, confirmMock) {
  const body = ['svcStateTag', 'loadServices', 'serviceAction'].map(extractFn).join('\n');
  return new Function('document', 'call', 'toast', 'confirm', 'esc',
    body + '\nreturn { loadServices, serviceAction };'
  )(dom.document, callMock, toastMock, confirmMock, escImpl);
}

const SERVICES = [
  { name: 'nginx', label: 'Nginx', state: 'active' },
  { name: 'ssh', label: 'SSH', state: 'inactive' },
  { name: 'frp', label: 'frp', state: 'unknown' },
];

console.log('\n=== 服务管理页 ===');

check('导航含「服务」项且视图容器存在', () => {
  assert(html.includes('data-view="services"'), '缺少导航按钮');
  assert(html.includes('id="view-services"'), '缺少视图容器');
  assert(html.includes('id="svcBody"'), '缺少表格 tbody');
  assert(html.includes('id="svcHint"'), '缺少提示区');
});

check('viewMeta 与 switchView 接线完整', () => {
  assert(js.includes("services:  { t:'服务'"), 'viewMeta 未注册服务页');
  assert(js.includes("if (v==='services') loadServices();"), 'switchView 未加载服务');
});

check('刷新按钮走 data-act 白名单，操作按钮无内联事件', () => {
  assert(html.includes('data-act="loadServices()"'), '缺少刷新按钮');
  assert(js.includes('"loadServices()":'), 'INLINE_ACTIONS 未注册 loadServices');
  const card = html.slice(html.indexOf('<h2 style="margin:0">系统服务</h2>'),
    html.indexOf('id="view-logs"'));
  assert(!/on(click|change)=/.test(card), '服务卡片不应含内联事件处理器');
});

check('后端接口路径正确', () => {
  assert(js.includes("call('GET','/services')"), '缺少列表请求');
  assert(js.includes("call('POST','/service/action?svc='"), '缺少操作请求');
  assert(js.includes('data-svcact='), '缺少操作事件委托标记');
});

(async () => {
  await checkAsync('运行时：渲染服务状态、单元名与操作按钮', async () => {
    const dom = makeDom();
    const calls = [];
    const callMock = async (m, p) => { calls.push({ m, p }); return SERVICES; };
    const api = build(dom, callMock, () => {}, () => true);
    await api.loadServices();
    const out = dom.nodes.svcBody.innerHTML;
    assert(out.includes('Nginx') && out.includes('SSH') && out.includes('frp'), '未渲染全部服务');
    assert(out.includes('运行中') && out.includes('已停止') && out.includes('未知'), '状态文案错误');
    assert(out.includes('data-svcact="restart"'), '缺少重启按钮');
    assert(out.includes('data-svcact="stop"'), '运行中服务应显示停止');
    assert(out.includes('data-svcact="start"'), '已停止服务应显示启动');
    assert.strictEqual(calls[0].p, '/services');
    assert.strictEqual(dom.nodes.svcHint.style.display, 'none', '有数据时应隐藏提示');
  });

  await checkAsync('运行时：服务名经过转义，防止 HTML 注入', async () => {
    const dom = makeDom();
    const callMock = async () => [{ name: '<img src=x onerror=alert(1)>', label: 'Bad', state: 'active' }];
    const api = build(dom, callMock, () => {}, () => true);
    await api.loadServices();
    const out = dom.nodes.svcBody.innerHTML;
    assert(!out.includes('<img src=x'), '服务名未转义');
    assert(out.includes('&lt;img'), '应转义为实体');
  });

  await checkAsync('运行时：操作请求参数正确且需二次确认', async () => {
    const dom = makeDom();
    const calls = [], toasts = [];
    let confirmed = 0;
    const callMock = async (m, p) => { calls.push({ m, p }); return SERVICES; };
    const api = build(dom, callMock, (s) => toasts.push(s), () => { confirmed++; return true; });
    await api.serviceAction('nginx', 'restart');
    assert.strictEqual(confirmed, 1, '应二次确认');
    const hit = calls.find(c => c.p.indexOf('/service/action') >= 0);
    assert(hit, '未发起操作请求');
    assert.strictEqual(hit.m, 'POST');
    assert(hit.p.includes('svc=nginx') && hit.p.includes('action=restart'), '参数错误: ' + hit.p);
    assert(toasts.some(t => t.includes('重启')), '缺少操作反馈');
  });

  await checkAsync('运行时：取消确认不发起请求', async () => {
    const dom = makeDom();
    const calls = [];
    const callMock = async (m, p) => { calls.push({ m, p }); return SERVICES; };
    const api = build(dom, callMock, () => {}, () => false);
    await api.serviceAction('nginx', 'stop');
    assert.strictEqual(calls.length, 0, '取消后不应发请求');
  });

  const passed = results.filter(Boolean).length;
  console.log('\n' + passed + '/' + results.length + ' passed');
  if (passed !== results.length) process.exit(1);
})();
