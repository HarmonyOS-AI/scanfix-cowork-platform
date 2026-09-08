// scanfix 前端单页应用 — 视觉/交互基准 docs/scanfix-prototype.html。
// 原生 JS 无构建链；hash 路由（#/xxx）刷新保持；数据全部来自后端真实 API。

// ---------- 基础 ----------
let me = null;                 // 当前登录人 {username, role}
const PG = {};                 // 当前页面缓存数据（批次/列表等，供弹窗回调引用）

async function api(path, opts = {}) {
  const r = await fetch(path, {
    headers: { 'Content-Type': 'application/json' },
    credentials: 'same-origin',
    ...opts,
  });
  if (r.status === 401 && me) { me = null; showLogin(); throw new Error('未登录'); }
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || r.statusText);
  return data;
}
const apiPut = (p, body) => api(p, { method: 'PUT', body: JSON.stringify(body) });
const apiPost = (p, body) => api(p, { method: 'POST', body: JSON.stringify(body || {}) });
const apiDel = (p) => api(p, { method: 'DELETE' });

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}
// 时间列统一：Unix 秒 → 'MM-DD HH:mm'，0 显示 —
function fmtTime(sec) {
  if (!sec) return '—';
  const d = new Date(sec * 1000);
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}
const canDev = () => me && (me.role === 'admin' || me.role === 'dev');
const canTest = () => me && (me.role === 'admin' || me.role === 'test');
const isAdmin = () => me && me.role === 'admin';
function roleName(r) { return r === 'admin' ? '管理员' : r === 'dev' ? '开发' : r === 'test' ? '测试' : r; }

// ---------- tag 渲染 ----------
const tag = (cls, text) => `<span class="tag ${cls}">${esc(text)}</span>`;
function problemTypeTag(t) { // 白盒问题类型
  const m = { crash: 't-bad', malfunction: 't-warn', case_found: 't-purple' };
  return t ? tag(m[t] || 't-gray', t) : '<span class="mono">—</span>';
}
function severityTag(s) { // L0/L1/L2 等级
  const m = { L0: 't-bad', L1: 't-warn', L2: 't-gray' };
  return s ? tag(m[s] || 't-gray', s) : '<span class="mono">—</span>';
}
// 库类型下拉选项（rn/flutter/sdk），onchange 由调用方内联拼接
function libTypeOpts(cur) {
  return `<option value="">库类型：全部</option>` +
    [['rn', 'RN'], ['flutter', 'Flutter'], ['sdk', '原生 SDK']].map(([v, t]) => `<option value="${v}" ${v === cur ? 'selected' : ''}>${t}</option>`).join('');
}
// 库 id → project_type 映射（各列表页客户端筛选用）
function libTypeMap(libs) { const m = {}; libs.forEach((l) => { m[l.id] = l.project_type || ''; }); return m; }
function verdictTag(v) { // 白盒确认结论
  if (v === '是问题') return tag('t-ok', v);
  if (v === '非问题') return tag('t-gray', v);
  return tag('t-warn', '待确认');
}
function resultTag(r) { // 用例执行结果
  if (r === '通过') return tag('t-ok', r);
  if (r === '不通过') return tag('t-bad', r);
  return tag('t-gray', '待测试');
}
// 综合状态配色：待确认=黄；有效/修复中=蓝；修复完成/验证通过=紫；非问题关闭=灰；原库测试通过=绿
function statusTag(s) {
  const m = {
    '待确认': 't-warn', '待修复': 't-pri', '修复中': 't-pri', 'PR已提交': 't-purple',
    '修复完成': 't-purple', '验证通过': 't-purple', '非问题关闭': 't-gray', '原库测试通过': 't-ok',
  };
  return tag(m[s] || 't-gray', s || '待确认');
}
function compileTag(s) { // 编译状态
  if (s === 'success') return tag('t-ok', '成功');
  if (s === 'failed') return tag('t-bad', '失败');
  return tag('t-gray', s || '—');
}
function prStatusTag(s) {
  const m = { '评审中': 't-purple', '已合入': 't-ok', '被拒': 't-bad', '已关闭': 't-gray' };
  return s ? tag(m[s] || 't-gray', s) : tag('t-gray', '未提交');
}
function upstreamResultTag(s) {
  const m = { '通过': 't-ok', '不通过': 't-bad' };
  return tag(m[s] || 't-gray', s || '无结果');
}
function aiPrecheckTag(s) {
  if (s === 'done') return tag('t-purple', '已预审');
  if (s === 'failed') return tag('t-bad', '预审失败');
  if (s === 'pending') return tag('t-gray', '预审中');
  return tag('t-gray', '未预审');
}
const sha8 = (s) => (s ? esc(String(s).slice(0, 8)) : '—');
// 仅放行 http(s) 链接，防 javascript: scheme XSS
const safeUrl = (u) => (/^https?:\/\//i.test(u || '') ? u : '');
const emptyRow = (cols) => `<tr><td colspan="${cols}" class="empty">暂无数据</td></tr>`;

// ---------- 弹窗（结构照原型 confirmMask） ----------
function openModal(html) {
  document.getElementById('modalBox').innerHTML = html;
  document.getElementById('mask').classList.add('show');
  document.body.style.overflow = 'hidden'; // 锁定背景滚动（防穿透）
}
function closeModal() {
  document.getElementById('mask').classList.remove('show');
  document.body.style.overflow = ''; // 恢复背景滚动
}
// ESC 关闭弹窗
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && document.getElementById('mask').classList.contains('show')) closeModal();
});
// 点击多选面板外部时收起面板（防遮挡保存按钮后无法操作）
document.addEventListener('click', (e) => {
  if (!e.target.closest('.ms')) document.querySelectorAll('.ms-panel.show').forEach((p) => p.classList.remove('show'));
  if (!e.target.closest('.pick')) document.querySelectorAll('.pick-pop').forEach((p) => { p.hidden = true; });
});
// ---------- 可搜索单选下拉（借鉴姊妹工程 ms 组件思路：按钮+浮层；库/批次/修复组等长列表输入过滤，替代原生 select） ----------
// 用法：pickHTML(pid, items[{id,name}], curId, allLabel, cb) 渲染；选中后 cb(id)；allLabel 为空串则不给「全部」选项。
// 动态改选项：pickSetItems(pid, items, curId)（如先选库再加载修复组）。
PG._picks = {};
function pickHTML(pid, items, curId, allLabel, cb) {
  PG._picks[pid] = { items, allLabel, cb, cur: curId || '' };
  const sel = items.find((x) => x.id === curId);
  return `<span class="pick">
    <button type="button" class="pick-toggle" id="pickbtn_${pid}" title="点击展开，可输入关键字过滤" onclick="pickToggle(event,'${pid}')">${esc(sel ? sel.name : (allLabel || '请选择'))} ▾</button>
    <div class="pick-pop" id="pickpop_${pid}" hidden>
      <input type="text" placeholder="搜索…" oninput="pickRender('${pid}',this.value)">
      <div class="pick-list" id="picklist_${pid}"></div>
    </div></span>`;
}
function pickToggle(e, pid) {
  e.stopPropagation();
  const pop = document.getElementById('pickpop_' + pid);
  if (!pop) return;
  const show = pop.hidden;
  document.querySelectorAll('.pick-pop').forEach((p) => { p.hidden = true; });
  if (show) {
    pop.hidden = false;
    const q = pop.querySelector('input');
    q.value = '';
    pickRender(pid, '');
    q.focus();
  }
}
function pickRender(pid, q) {
  const P = PG._picks[pid];
  const list = document.getElementById('picklist_' + pid);
  if (!P || !list) return;
  const qq = (q || '').trim().toLowerCase();
  const its = P.items.filter((i) => !qq || i.name.toLowerCase().includes(qq));
  list.innerHTML =
    (P.allLabel ? `<div class="pick-it${P.cur === '' ? ' on' : ''}" onclick="pickChoose('${pid}','')">${esc(P.allLabel)}</div>` : '') +
    (its.map((i) => `<div class="pick-it${i.id === P.cur ? ' on' : ''}" onclick="pickChoose('${pid}','${i.id}')">${esc(i.name)}</div>`).join('') ||
      '<div class="pick-it mono">无匹配</div>');
}
function pickChoose(pid, id) {
  const P = PG._picks[pid];
  document.querySelectorAll('.pick-pop').forEach((p) => { p.hidden = true; });
  if (!P) return;
  P.cur = id;
  P.cb(id);
}
function pickSetItems(pid, items, curId) {
  const P = PG._picks[pid];
  if (!P) return;
  P.items = items;
  P.cur = curId || '';
  const sel = items.find((x) => x.id === P.cur);
  const btn = document.getElementById('pickbtn_' + pid);
  if (btn) btn.textContent = (sel ? sel.name : (P.allLabel || '请选择')) + ' ▾';
}
// 弹窗长表格行过滤（挂族/关联修复组弹窗）
function filterModalRows(input, tbodyId) {
  const q = input.value.trim().toLowerCase();
  document.querySelectorAll('#' + tbodyId + ' tr').forEach((tr) => {
    tr.style.display = !q || tr.textContent.toLowerCase().includes(q) ? '' : 'none';
  });
}
function segPick(el) {
  el.parentElement.querySelectorAll('.opt').forEach((o) => o.classList.remove('on'));
  el.classList.add('on');
}
function segHTML(opts, cur) {
  return `<div class="seg">${opts.map((o) => `<div class="opt${o === cur ? ' on' : ''}" onclick="segPick(this)">${esc(o)}</div>`).join('')}</div>`;
}
const segVal = (id) => document.querySelector(`#${id} .opt.on`)?.textContent || '';
function errHint(msg) { return `<div class="hint red">${esc(msg)}</div>`; }

// ---------- 登录 / 会话 ----------
function showLogin() {
  document.getElementById('loginBox').classList.remove('hidden');
  document.getElementById('main').classList.add('hidden');
}
function showMain() {
  document.getElementById('loginBox').classList.add('hidden');
  document.getElementById('main').classList.remove('hidden');
  document.getElementById('whoami').textContent = `${me.username}（${roleName(me.role)}）`;
  // 头像取姓氏一个字（中文名首字符即姓；ASCII 用户名取首字母大写）
  document.getElementById('avatar').textContent = [...me.username][0].toUpperCase();
  document.getElementById('navAdmin').classList.toggle('hidden', !isAdmin());
  document.getElementById('navAdminGroup').classList.toggle('hidden', !isAdmin());
  refreshNavBadge();
  route();
}
async function login(e) {
  e.preventDefault();
  document.getElementById('loginErr').textContent = '';
  try {
    me = await apiPost('/api/auth/login', {
      username: document.getElementById('username').value,
      password: document.getElementById('password').value,
    });
    showMain();
  } catch (err) {
    document.getElementById('loginErr').textContent = err.message;
  }
  return false;
}
async function logout() {
  try { await apiPost('/api/auth/logout'); } catch {}
  me = null;
  location.hash = '';
  showLogin();
}
// 侧栏「修复组待确认」角标
async function refreshNavBadge() {
  try {
    const s = await api('/api/stats');
    const b = document.getElementById('navFgBadge');
    b.classList.toggle('hidden', !s.fix_groups_pending);
    b.textContent = `${s.fix_groups_pending} 待确认`;
  } catch {}
}

// ---------- 路由（hash 驱动，刷新保持） ----------
function go(hash) { location.hash = hash; }
window.onhashchange = route;
function setCrumb(html) { document.getElementById('crumb').innerHTML = `<b>${html}</b>`; }
function setNav(name) {
  document.querySelectorAll('.nav-item').forEach((e) => e.classList.toggle('active', e.dataset.nav === name));
}
function renderInto(html, seq) {
  // seq 代次检查：慢页面的旧响应不覆盖新页面（路由竞态防护）
  if (seq !== undefined && seq !== PG._seq) return;
  document.getElementById('content').innerHTML = html;
  window.scrollTo(0, PG._keepScroll || 0);
  PG._keepScroll = 0;
}
// renderIntoS(seq, html) 代次守卫版
function renderIntoS(seq, html) { renderInto(html, seq); }
function pageError(err) { renderInto(errHint('加载失败：' + err.message)); }

function route() {
  if (!me) return;
  PG._seq = (PG._seq || 0) + 1; // 每次路由换代次令牌
  closeModal(); // 关掉悬挂弹窗
  // 同页重载（确认保存等）保持滚动位置；真正跳页回顶部
  const h0 = location.hash || '#/dash';
  if (h0 === PG._lastHash) PG._keepScroll = window.scrollY;
  else PG._keepScroll = 0;
  PG._lastHash = h0;
  const h = h0;
  const parts = h.slice(2).split('/');
  window.scrollTo(0, 0);
  switch (parts[0]) {
    case 'batch': return pageBatch(parts[1]);
    case 'issue': return pageIssue(parts[1]);
    case 'case': return pageCase(parts[1], parts[2]);
    case 'fixgroups': return pageFixGroups();
    case 'fixgroup': return pageFixGroup(parts[1]);
    case 'allfindings': return pageAllFindings();
    case 'families': return pageFamilies();
    case 'testsuites': return pageTestSuites();
    case 'prs': return pagePRs();
    case 'stats': return pageStats();
    case 'admin':
      if (isAdmin()) return pageAdmin();
      renderInto(errHint('需要管理员权限'));
      return;
    default: return pageDash();
  }
}

// ==================== 1. 工作台 #/dash ====================
let dashOnlyMine = false;
async function pageDash() {
  const _s = PG._seq;
  setNav('dash'); setCrumb('工作台');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [stats, libs] = await Promise.all([api('/api/stats'), api('/api/libraries')]);
    // 每库并发拉进度 + 批次列表（「进入批次」需要批次 id）
    // 一次拉全库进度（消灭每库两请求的 N+1）
    const [progAll, batchArr] = await Promise.all([
      api('/api/libraries-progress'),
      Promise.all(libs.map((l) => api(`/api/libraries/${l.id}/batches`))),
    ]);
    const batchesMap = Object.fromEntries(libs.map((l, i) => [l.id, batchArr[i]]));
    const exMap = Object.fromEntries(libs.map((l) => [l.id, { prog: progAll[l.id] || {}, batches: batchesMap[l.id] || [] }]));
    PG.libs = libs; PG.prog = exMap;
    // 待确认口径按角色：dev 看开发列、test 看测试列、admin 并列展示
    const pend = me.role === 'test' ? stats.findings - stats.findings_test_done : stats.findings - stats.findings_dev_done;
    const df = PG.dashFilter || (PG.dashFilter = { type: '', owner: '', todo: '', q: '', branch: '' });
    const rows = libs
      .filter((l) => !dashOnlyMine || l.dev_owner === me.username || l.test_owner === me.username)
      .filter((l) => {
        if (df.type && l.project_type !== df.type) return false;
        if (df.owner) {
          const o = df.owner.toLowerCase();
          if (!((l.dev_owner || '').toLowerCase().includes(o) || (l.test_owner || '').toLowerCase().includes(o))) return false;
        }
        if (df.todo === 'groups' && !(exMap[l.id]?.prog?.pending_groups > 0)) return false;
        if (df.todo === 'findings') {
          const p = exMap[l.id]?.prog || {};
          if ((p.findings_total || 0) - (p.findings_confirmed || 0) <= 0) return false;
        }
        if (df.branch) {
          const br = df.branch.toLowerCase();
          if (!(exMap[l.id]?.batches || []).some((x) => (x.branch_name || '').toLowerCase().includes(br))) return false;
        }
        if (df.q) {
          const q = df.q.toLowerCase();
          if (!((l.name || '') + (l.private_repo_url || '') + (l.dev_owner || '') + (l.test_owner || '')).toLowerCase().includes(q)) return false;
        }
        return true;
      })
      .map((l) => {
        const p = exMap[l.id]?.prog || {};
        const batches = exMap[l.id]?.batches || [];
        const total = p.findings_total || 0, done = p.findings_confirmed || 0;
        const pct = total ? Math.round((done / total) * 100) : 0;
        const batchTags = batches.length
          ? batches.map((x) => `<span class="tag t-gray" style="cursor:pointer" onclick="go('#/batch/${x.id}')">${esc(x.branch_name)}</span>`).join(' ')
          : '<span class="mono">—</span>';
        const groups = p.pending_groups ? tag('t-warn', `${p.pending_groups} 待确认`) : '<span class="mono">无待确认</span>';
        const latestBatch = batches[0];
        const enterBtn = latestBatch
          ? `<button class="btn btn-sm btn-pri" onclick="go('#/batch/${latestBatch.id}')">进入批次</button>` : '';
        const path = (l.private_repo_url || '').replace(/^https?:\/\//, '');
        return `<tr>
          <td><b>${esc(l.name)}</b><div class="mono">${esc(path)}</div></td>
          <td>${l.project_type ? tag('t-pri', l.project_type.toUpperCase()) : '<span class="mono">—</span>'}</td>
          <td>${batchTags}</td>
          <td><div class="progress"><i style="width:${pct}%"></i></div><span class="mono">${done}/${total}</span></td>
          <td><span class="mono">${p.case_dev_pass || 0}/${p.case_total || 0} · ${p.case_test_pass || 0}/${p.case_total || 0}</span></td>
          <td>${groups}</td>
          <td>${prStatusTag(p.latest_pr_status)}</td>
          <td>${enterBtn}</td>
        </tr>`;
      }).join('');
    renderIntoS(_s, `
      <div class="stats">
        <div class="stat"><div class="num">${stats.libraries}</div><div class="lbl">在管库</div></div>
        <div class="stat warn"><div class="num">${pend}</div><div class="lbl">待确认问题（开发 ${stats.findings_dev_done}/${stats.findings} · 测试 ${stats.findings_test_done}/${stats.findings}）</div></div>
        <div class="stat bad"><div class="num">${stats.fix_groups_pending}</div><div class="lbl">待确认修复组</div></div>
        <div class="stat ok"><div class="num">${stats.batches}</div><div class="lbl">扫描批次</div></div>
      </div>
      <div class="card">
        <div class="card-h"><b>库列表</b>
          <label style="font-size:13px;color:var(--sub);margin-left:12px">
            <input type="checkbox" ${dashOnlyMine ? 'checked' : ''} onchange="dashOnlyMine=this.checked;pageDash()"> 只看我的</label>
          <select style="width:auto" onchange="PG.dashFilter.type=this.value;pageDash()">
            <option value="">类型：全部</option>
            ${['rn', 'flutter', 'sdk'].map((t) => `<option value="${t}" ${PG.dashFilter?.type === t ? 'selected' : ''}>${t.toUpperCase()}</option>`).join('')}
          </select>
          <input type="text" id="dashOwner" placeholder="负责人（开发/测试，模糊）" style="width:170px" value="${esc(PG.dashFilter?.owner || '')}"
            oninput="PG.dashFilter.owner=this.value;pageDash();const n=document.getElementById('dashOwner');if(n){n.focus();n.setSelectionRange(n.value.length,n.value.length)}">
          <select style="width:auto" onchange="PG.dashFilter.todo=this.value;pageDash()">
            <option value="">待办：全部</option>
            <option value="findings" ${PG.dashFilter?.todo === 'findings' ? 'selected' : ''}>有待确认问题</option>
            <option value="groups" ${PG.dashFilter?.todo === 'groups' ? 'selected' : ''}>有待确认修复组</option>
          </select>
          <input type="text" placeholder="批次分支" style="width:120px" value="${esc(PG.dashFilter?.branch || '')}"
            oninput="PG.dashFilter.branch=this.value;pageDash();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
          <input type="text" placeholder="搜索库名/地址/负责人" style="width:200px" value="${esc(PG.dashFilter?.q || '')}"
            oninput="PG.dashFilter.q=this.value;pageDash();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
          <button class="btn btn-sm" onclick="PG.dashFilter={type:'',owner:'',todo:'',q:'',branch:''};pageDash()">清空</button>
          ${isAdmin() ? '<button class="btn btn-sm" onclick="openBulkAssign()">统一委派</button>' : ''}
          <div class="spacer"></div>
          ${isAdmin() ? '<button class="btn btn-sm" onclick="openAddLib()">+ 注册库</button>' : ''}
        </div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>库</th><th>类型</th><th>扫描批次</th><th>白盒问题确认</th><th>用例通过(开/测)</th><th>修复组</th><th>PR</th><th></th></tr>
          ${rows || emptyRow(8)}
        </table>
        </div>
      </div>`);
  } catch (err) { pageError(err); }
}

// 注册库弹窗（admin；工作台与 admin 页共用）
function openAddLib() {
  openModal(`
    <div class="modal-h"><b>注册库</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>库名（如 rntpc_react-native-modal）</label><input type="text" id="al_name"></div>
      <div class="f-row"><label>私仓地址（备份仓 B，gitcode.com/example-scan/...）</label><input type="text" id="al_private"></div>
      <div class="f-row"><label>原仓地址（A，gitcode.com/EXAMPLE-RN/...）</label><input type="text" id="al_upstream"></div>
      <div style="display:grid;grid-template-columns:1fr 1fr 1fr;gap:12px">
        <div class="f-row"><label>类型</label><select id="al_type"><option value="rn">RN</option><option value="flutter">Flutter</option><option value="sdk">原生 SDK</option></select></div>
        <div class="f-row"><label>开发负责人</label><input type="text" id="al_dev" placeholder="dev1"></div>
        <div class="f-row"><label>测试负责人</label><input type="text" id="al_test" placeholder="test1"></div>
      </div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button><button class="btn btn-pri" onclick="submitAddLib()">保存</button></div>`);
}
async function submitAddLib() {
  const v = (id) => document.getElementById(id).value.trim();
  try {
    await apiPost('/api/libraries', {
      name: v('al_name'), private_repo_url: v('al_private'), upstream_repo_url: v('al_upstream'),
      project_type: v('al_type'), dev_owner: v('al_dev'), test_owner: v('al_test'),
    });
    closeModal();
    route(); // 刷新当前页
  } catch (err) { alert(err.message); }
}

// 统一委派弹窗：多选库 + 开发/测试负责人（留空不改）
function openBulkAssign() {
  openModal(`
    <div class="modal-h"><b>统一委派负责人</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>选择库（多选）</label>
        <div style="display:flex;gap:8px;margin-bottom:6px;align-items:center">
          <input type="text" placeholder="搜索库名…" style="flex:1" oninput="filterBaLibs(this.value)">
          <button class="btn btn-sm" onclick="baAll(true)">全选</button>
          <button class="btn btn-sm" onclick="baAll(false)">清空</button>
        </div>
        <div style="max-height:220px;overflow:auto;border:1px solid var(--line);border-radius:6px;padding:8px">
          ${(PG.libs || []).map((l) => `<label class="ms-item"><input type="checkbox" class="ba-lib" value="${l.id}"><span class="t">${esc(l.name)}</span></label>`).join('')}
        </div></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
        <div class="f-row"><label>开发负责人（留空不改）</label><input type="text" id="ba_dev" placeholder="如 李咸柯"></div>
        <div class="f-row"><label>测试负责人（留空不改）</label><input type="text" id="ba_test" placeholder="如 王昕"></div>
      </div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitBulkAssign()">委派</button></div>`);
}
// 统一委派弹窗：库名过滤 + 全选/清空（作用于当前可见项）
function filterBaLibs(q) {
  q = q.trim().toLowerCase();
  document.querySelectorAll('.ba-lib').forEach((c) => {
    c.parentElement.style.display = !q || c.parentElement.textContent.toLowerCase().includes(q) ? '' : 'none';
  });
}
function baAll(on) {
  document.querySelectorAll('.ba-lib').forEach((c) => {
    if (c.parentElement.style.display !== 'none') c.checked = on;
  });
}
async function submitBulkAssign() {
  const ids = [...document.querySelectorAll('.ba-lib:checked')].map((c) => c.value);
  if (!ids.length) return alert('请选择至少一个库');
  try {
    const r = await apiPost('/api/libraries/assign-owners', {
      library_ids: ids,
      dev_owner: document.getElementById('ba_dev').value.trim(),
      test_owner: document.getElementById('ba_test').value.trim(),
    });
    closeModal();
    alert(`已委派 ${r.assigned} 个库`);
    pageDash();
  } catch (err) { alert(err.message); }
}

// ==================== 2. 批次详情 #/batch/{id} ====================
async function pageBatch(batchId) {
  const _s = PG._seq;
  setNav('dash');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const b = await api(`/api/batches/${batchId}`);
    const lib = await api(`/api/libraries/${b.library_id}`);
    const libBatches = await api(`/api/libraries/${b.library_id}/batches`);
    // 四个标签页数据并发拉取（badge 需要计数）
    const [findings, demos, bbs, gbs] = await Promise.all([
      api(`/api/batches/${batchId}/findings`),
      api(`/api/batches/${batchId}/cases?tab=demo`),
      api(`/api/batches/${batchId}/cases?tab=blackbox`),
      api(`/api/batches/${batchId}/cases?tab=graybox`),
    ]);
    PG.batch = b; PG.lib = lib;
    PG.findings = findings; PG.findingsBatch = batchId;
    PG.demos = demos; PG.bbs = bbs; PG.gbs = gbs;
    PG.caseListBatch = batchId;
    PG.batchTab = PG.batchTab || 'wb';
    setCrumb(`${esc(lib.name)} · 批次 ${esc(b.branch_name)}`);
    renderIntoS(_s, `
      <div class="card"><div class="card-b">
        <div style="display:flex;align-items:center;gap:12px;margin-bottom:12px;flex-wrap:wrap">
          <button class="btn btn-sm" onclick="go('#/dash')">← 返回</button>
          <b style="font-size:17px">${esc(lib.name)}</b>
          ${lib.project_type ? tag('t-pri', lib.project_type.toUpperCase()) : ''}
          <span>批次</span>${pickHTML('batchSw', libBatches.map((x) => ({ id: x.id, name: x.branch_name })), b.id, '', (id) => go('#/batch/' + id))}
          <span class="mono">${esc(b.branch_name)} @ <a class="mono" href="${esc(lib.private_repo_url.replace(/\/$/, ''))}/commit/${esc(b.head_sha)}" target="_blank" rel="noopener noreferrer" title="查看 head commit">${sha8(b.head_sha)}</a></span>
          <div class="spacer"></div>
          <span class="mono">上次同步 ${fmtTime(b.last_synced_at)}</span>
          ${b.sync_status === 'failed' ? tag('t-bad', '同步失败') : ''}
          ${b.sync_status === 'failed' && b.sync_error ? `<span class="mono" style="color:var(--bad)">${esc(b.sync_error)}</span>` : ''}
          <a class="btn btn-sm" href="/api/export/whitebox.xlsx?batch_id=${b.id}">导出白盒</a>
          <a class="btn btn-sm" href="/api/export/blackbox.xlsx?batch_id=${b.id}">导出黑盒</a>
        </div>
        <div class="kv" style="grid-template-columns:130px 1fr 130px 1fr">
          <div class="k">扫描仓（私仓）</div><div class="mono">${esc(lib.private_repo_url)}</div>
          <div class="k">目标仓</div><div class="mono">${esc(lib.upstream_repo_url)}</div>
          <div class="k">开发 / 测试</div><div>${esc(lib.dev_owner || '—')} / ${esc(lib.test_owner || '—')}</div>
          <div class="k">基线 / 同步状态</div><div class="mono">${sha8(b.baseline_sha)} · ${{ok:'正常',failed:'失败',syncing:'同步中',pending:'待同步'}[b.sync_status] || esc(b.sync_status || '待同步')}</div>
        </div>
      </div></div>
      <div class="tabs">
        <div class="tab" data-btab="wb" onclick="switchBatchTab('wb')">白盒问题 <span class="badge">${findings.length}</span></div>
        <div class="tab" data-btab="demo" onclick="switchBatchTab('demo')">白盒 Demo <span class="badge">${demos.length}</span></div>
        <div class="tab" data-btab="bb" onclick="switchBatchTab('bb')">黑盒用例 <span class="badge">${bbs.length}</span></div>
        <div class="tab" data-btab="gb" onclick="switchBatchTab('gb')">灰盒用例 <span class="badge">${gbs.length}</span></div>
      </div>
      ${b.sync_status === 'failed' ? `<div class="hint">⚠ 本批次同步失败（${esc(b.sync_error || '未知原因')}），四类条目可能无数据或停留在旧数据。修复后可在 admin 页重新同步；force push 导致的基线失效可用重置基线接口。</div>` : ''}
      <div id="batchTabBody"></div>`);
    switchBatchTab(PG.batchTab);
  } catch (err) { pageError(err); }
}
function switchBatchTab(tab) {
  PG.batchTab = tab;
  document.querySelectorAll('[data-btab]').forEach((e) => e.classList.toggle('on', e.dataset.btab === tab));
  const body = document.getElementById('batchTabBody');
  if (!body) return;
  if (tab === 'wb') body.innerHTML = wbTabHTML();
  else if (tab === 'demo') body.innerHTML = demoTabHTML();
  else if (tab === 'bb') body.innerHTML = bbTabHTML();
  else body.innerHTML = gbTabHTML();
}

// ---------- 批次页：白盒问题 tab ----------
PG.wbFilter = { status: '', ptype: '', sev: '', q: '' };
// 列表筛选（详情页上一条/下一条沿用同口径）
function filteredFindings() {
  const f = PG.wbFilter || { status: '', ptype: '', sev: '', q: '' };
  return (PG.findings || []).filter((x) => {
    if (f.status && (x.derived_status || '待确认') !== f.status) return false;
    if (f.ptype && x.problem_type !== f.ptype) return false;
    if (f.sev && x.dev_severity !== f.sev) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      const hay = `${x.finding_key} ${x.title} ${x.file}`.toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
}
function wbTabHTML() {
  const f = PG.wbFilter;
  const statuses = [...new Set(PG.findings.map((x) => x.derived_status || '待确认'))];
  const ptypes = [...new Set(PG.findings.map((x) => x.problem_type).filter(Boolean))];
  const rows = filteredFindings().map((x) => `<tr class="link" style="cursor:pointer" onclick="go('#/issue/${x.id}')">
    <td class="mono" style="white-space:nowrap">${esc(x.finding_key)}</td>
    <td><b>${esc(x.title)}</b>${x.needs_review ? ' ' + tag('t-warn', '需复核') : ''}
      ${x.checklist_category ? `<div style="font-size:12px;color:var(--sub)">${esc(x.checklist_category)}</div>` : ''}
      ${x.family_title ? `<div style="font-size:12px;color:var(--purple)">${esc(x.family_title)}</div>` : ''}</td>
    <td>${problemTypeTag(x.problem_type)}</td>
    <td>${severityTag(x.dev_severity)}</td>
    <td class="mono">${esc(x.file || '')}${x.line ? ':' + x.line : ''}</td>
    <td style="white-space:nowrap">${ccFindCell(x, 'dev')}</td>
    <td style="white-space:nowrap">${ccFindCell(x, 'test')}</td>
    <td>${statusTag(x.derived_status)}</td>
  </tr>`).join('');
  const sel = (cur, opts, all) => `<option value="">${all}</option>` +
    opts.map((o) => `<option ${o === cur ? 'selected' : ''}>${esc(o)}</option>`).join('');
  return `
    <div class="filter-bar">
      <select onchange="PG.wbFilter.status=this.value;switchBatchTab('wb')">${sel(f.status, statuses, '综合状态：全部')}</select>
      <select onchange="PG.wbFilter.ptype=this.value;switchBatchTab('wb')">${sel(f.ptype, ptypes, '问题类型：全部')}</select>
      <select onchange="PG.wbFilter.sev=this.value;switchBatchTab('wb')">${sel(f.sev, ['L0', 'L1', 'L2'], '等级：全部')}</select>
      <input type="text" id="wbSearch" placeholder="搜索标题 / 文件 / 编号" style="width:220px" value="${esc(f.q)}"
        oninput="PG.wbFilter.q=this.value;switchBatchTab('wb');const n=document.getElementById('wbSearch');n.focus();n.setSelectionRange(n.value.length,n.value.length)">
      <button class="btn btn-sm" onclick="PG.wbFilter={status:'',ptype:'',sev:'',q:''};switchBatchTab('wb')">清空</button>
    </div>
    <div class="card"><div class="card-b" style="padding:0">
    <table>
      <tr><th style="white-space:nowrap">编号</th><th>标题</th><th>类型</th><th>等级</th><th>位置</th><th style="white-space:nowrap">开发确认</th><th style="white-space:nowrap">测试确认</th><th>综合状态</th></tr>
      ${rows || emptyRow(8)}
    </table>
    </div></div>`;
}
// 双角色确认单元格：已确认=彩色 tag；未确认=虚线按钮；有权限可点击弹确认，无权限纯文本
function ccFindCell(x, role) {
  const val = role === 'dev' ? x.dev_verdict : x.test_verdict;
  const can = role === 'dev' ? canDev() : canTest();
  const pending = !val || val === '待确认';
  if (!can) return pending ? tag('t-gray', '待确认') : verdictTag(val);
  if (pending) return `<button class="cc-btn" title="进入详情页确认" onclick="go('#/issue/${x.id}')">待确认</button>`;
  return `<span class="cc-val" title="进入详情页确认" onclick="go('#/issue/${x.id}')">${verdictTag(val)}</span>`;
}
function ccCaseCell(c, role, typ) {
  const val = role === 'dev' ? c.dev_result : c.test_result;
  const can = role === 'dev' ? canDev() : canTest();
  const pending = !val || val === '待测试';
  if (!can) return pending ? tag('t-gray', '待测试') : resultTag(val);
  if (pending) return `<button class="cc-btn" title="进入详情页确认" onclick="go('#/case/${typ}/${c.id}')">待测试</button>`;
  return `<span class="cc-val" title="进入详情页确认" onclick="go('#/case/${typ}/${c.id}')">${resultTag(val)}</span>`;
}
function ccSuiteCell(c, role) {
  const val = role === 'dev' ? c.dev_result : c.test_result;
  const can = role === 'dev' ? canDev() : canTest();
  const pending = !val || val === '待测试';
  if (!can) return pending ? tag('t-gray', '待测试') : resultTag(val);
  // 行内展开编辑器（页面内联，与详情页吸顶面板同字段）
  if (pending) return `<button class="cc-btn" onclick="toggleSuiteEditor('${c.id}','${role}')">待测试</button>`;
  return `<span class="cc-val" onclick="toggleSuiteEditor('${c.id}','${role}')">${resultTag(val)}</span>`;
}
// 测试集行内编辑器：点击结果格在下方展开一行编辑（结果+备注+保存）
function toggleSuiteEditor(caseId, role) {
  const row = document.getElementById(`se_${caseId}_${role}`);
  if (row) { row.remove(); return; }
  const c = (PG.suiteCases || []).find((x) => x.id === caseId);
  if (!c) return;
  const isDev = role === 'dev';
  const result = isDev ? c.dev_result : c.test_result;
  const note = isDev ? c.dev_note : c.test_note;
  const anchor = document.getElementById(`sc_${caseId}`);
  if (!anchor) return;
  anchor.insertAdjacentHTML('afterend', `
    <tr id="se_${caseId}_${role}"><td colspan="6" style="background:#fafbfc">
      <div style="display:flex;gap:12px;align-items:flex-start;flex-wrap:wrap;padding:4px 0">
        <span class="mono" style="padding-top:7px">${esc(c.case_key)} · ${role === 'dev' ? '开发自验' : '测试验证'}</span>
        <select id="se_r_${caseId}_${role}" style="width:auto">${['通过', '不通过', '待测试'].map((o) => `<option ${o === (result || '待测试') ? 'selected' : ''}>${o}</option>`).join('')}</select>
        <textarea id="se_n_${caseId}_${role}" placeholder="说明 / 现象备注" style="flex:1;min-width:220px">${esc(note || '')}</textarea>
        <button class="btn btn-pri btn-sm" onclick="saveSuiteEditor('${caseId}','${role}')">保存</button>
        <button class="btn btn-sm" onclick="document.getElementById('se_${caseId}_${role}').remove()">收起</button>
      </div>
    </td></tr>`);
}
async function saveSuiteEditor(caseId, role) {
  try {
    await apiPut(`/api/test-suite-cases/${caseId}/${role === 'dev' ? 'dev-verify' : 'verify'}`, {
      result: document.getElementById(`se_r_${caseId}_${role}`).value,
      note: document.getElementById(`se_n_${caseId}_${role}`).value,
    });
    pageTestSuites();
  } catch (err) { alert(err.message); }
}

// ---------- 批次页：白盒 Demo tab ----------
function demoTabHTML() {
  const f = PG.demoFilter || (PG.demoFilter = { compile: '', dev: '', test: '', q: '' });
  const list = PG.demos.filter((c) => {
    if (f.compile && (c.compile_status || '') !== f.compile) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      if (!(`${c.case_key} ${c.title || ''} ${c.finding_key || ''}`.toLowerCase().includes(q))) return false;
    }
    return true;
  });
  const compiles = [...new Set(PG.demos.map((c) => c.compile_status).filter(Boolean))];
  const sel = (cur, opts, all) => `<option value="">${all}</option>` +
    opts.map((o) => `<option ${o === cur ? 'selected' : ''}>${esc(o)}</option>`).join('');
  const rows = list.map((c) => `<tr>
    <td class="mono link" onclick="go('#/case/demo/${c.id}')">${esc(c.case_key)}
      ${c.title ? `<div style="font-size:12px;color:var(--sub)">${esc(c.title)}</div>` : ''}</td>
    <td class="mono">${esc(c.finding_key || '—')}</td>
    <td>${compileTag(c.compile_status)}</td>
    <td class="mono">${esc(c.hap_path || '—')}</td>
    <td>${ccCaseCell(c, 'dev', 'demo')}</td>
    <td>${ccCaseCell(c, 'test', 'demo')}</td>
  </tr>`).join('');
  return `
    <div class="hint blue">白盒 Bug Demo：针对白盒 Finding 生成的复现 Demo（编译产物 HAP 路径见列）。开发/测试分别点选执行结果。</div>
    <div class="filter-bar">
      <select onchange="PG.demoFilter.compile=this.value;switchBatchTab('demo')">${sel(f.compile, compiles, '编译：全部')}</select>
      <select onchange="PG.demoFilter.dev=this.value;switchBatchTab('demo')">${sel(f.dev, ['通过', '不通过', '待测试'], '开发结果：全部')}</select>
      <select onchange="PG.demoFilter.test=this.value;switchBatchTab('demo')">${sel(f.test, ['通过', '不通过', '待测试'], '测试结果：全部')}</select>
      <input type="text" id="demoSearch" placeholder="搜索用例 / 标题 / 关联问题" style="width:220px" value="${esc(f.q)}"
        oninput="PG.demoFilter.q=this.value;switchBatchTab('demo');const n=document.getElementById('demoSearch');n.focus();n.setSelectionRange(n.value.length,n.value.length)">
      <button class="btn btn-sm" onclick="PG.demoFilter={compile:'',dev:'',test:'',q:''};switchBatchTab('demo')">清空</button>
      <span class="mono">${list.length} / ${PG.demos.length} 条</span>
    </div>
    <div class="card"><div class="card-b" style="padding:0">
    <table>
      <tr><th>用例</th><th>关联问题</th><th>编译</th><th>HAP</th><th>开发结果</th><th>测试结果</th></tr>
      ${rows || emptyRow(6)}
    </table>
    </div></div>`;
}

// ---------- 批次页：黑盒用例 tab（按模块分组） ----------
function bbTabHTML() {
  const f = PG.bbFilter || (PG.bbFilter = { module: '', level: '', dev: '', test: '', q: '' });
  const list = PG.bbs.filter((c) => {
    const mod = `${c.module_code || '未分组'} ${c.module_name || ''}`.trim();
    if (f.module && mod !== f.module) return false;
    if (f.level && (c.level || '') !== f.level) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      if (!(`${c.case_key} ${c.title || ''}`.toLowerCase().includes(q))) return false;
    }
    return true;
  });
  const modules = [...new Set(PG.bbs.map((c) => `${c.module_code || '未分组'} ${c.module_name || ''}`.trim()))];
  const levels = [...new Set(PG.bbs.map((c) => c.level).filter(Boolean))];
  const sel = (cur, opts, all) => `<option value="">${all}</option>` +
    opts.map((o) => `<option ${o === cur ? 'selected' : ''}>${esc(o)}</option>`).join('');
  const groups = {};
  list.forEach((c) => {
    const k = `${c.module_code || '未分组'} ${c.module_name || ''}`.trim();
    (groups[k] = groups[k] || []).push(c);
  });
  const blocks = Object.entries(groups).map(([g, gs]) => `
    <div class="subttl">${esc(g)} <span class="tag t-gray">${gs.length} 用例</span></div>
    <div class="card"><div class="card-b" style="padding:0">
    <table>
      <tr><th>用例</th><th>标题</th><th>等级</th><th>Demo 编译</th><th>开发结果</th><th>测试结果</th></tr>
      ${gs.map((c) => `<tr>
        <td class="mono link" onclick="go('#/case/blackbox/${c.id}')">${esc(c.case_key)}</td>
        <td>${esc(c.title)}</td>
        <td>${severityTag(c.level)}</td>
        <td>${compileTag(c.compile_status)}</td>
        <td>${ccCaseCell(c, 'dev', 'blackbox')}</td>
        <td>${ccCaseCell(c, 'test', 'blackbox')}</td>
      </tr>`).join('')}
    </table>
    </div></div>`).join('');
  return `
    <div class="filter-bar">
      <select onchange="PG.bbFilter.module=this.value;switchBatchTab('bb')">${sel(f.module, modules, '模块：全部')}</select>
      <select onchange="PG.bbFilter.level=this.value;switchBatchTab('bb')">${sel(f.level, levels, '等级：全部')}</select>
      <select onchange="PG.bbFilter.dev=this.value;switchBatchTab('bb')">${sel(f.dev, ['通过', '不通过', '待测试'], '开发结果：全部')}</select>
      <select onchange="PG.bbFilter.test=this.value;switchBatchTab('bb')">${sel(f.test, ['通过', '不通过', '待测试'], '测试结果：全部')}</select>
      <input type="text" id="bbSearch" placeholder="搜索用例 / 标题" style="width:200px" value="${esc(f.q)}"
        oninput="PG.bbFilter.q=this.value;switchBatchTab('bb');const n=document.getElementById('bbSearch');n.focus();n.setSelectionRange(n.value.length,n.value.length)">
      <button class="btn btn-sm" onclick="PG.bbFilter={module:'',level:'',dev:'',test:'',q:''};switchBatchTab('bb')">清空</button>
      <span class="mono">${list.length} / ${PG.bbs.length} 条</span>
    </div>
    ${blocks || '<div class="card"><div class="empty">暂无数据</div></div>'}`;
}

// ---------- 批次页：灰盒用例 tab（按类分组） ----------
function gbTabHTML() {
  const f = PG.gbFilter || (PG.gbFilter = { cls: '', dev: '', test: '', q: '' });
  const list = PG.gbs.filter((c) => {
    if (f.cls && (c.class_code || '未分组') !== f.cls) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      if (!(`${c.case_key} ${c.title || ''}`.toLowerCase().includes(q))) return false;
    }
    return true;
  });
  const classes = [...new Set(PG.gbs.map((c) => c.class_code || '未分组'))];
  const sel = (cur, opts, all) => `<option value="">${all}</option>` +
    opts.map((o) => `<option ${o === cur ? 'selected' : ''}>${esc(o)}</option>`).join('');
  const groups = {};
  list.forEach((c) => {
    const k = c.class_code || '未分组';
    (groups[k] = groups[k] || []).push(c);
  });
  const blocks = Object.entries(groups).map(([g, gs]) => `
    <div class="subttl">${esc(g)} <span class="tag t-gray">${gs.length} 用例</span></div>
    <div class="card"><div class="card-b" style="padding:0">
    <table>
      <tr><th>用例</th><th>场景</th><th>开发结果</th><th>测试结果</th></tr>
      ${gs.map((c) => `<tr>
        <td class="mono link" onclick="go('#/case/graybox/${c.id}')">${esc(c.case_key)}</td>
        <td>${esc(c.title)}</td>
        <td>${ccCaseCell(c, 'dev', 'graybox')}</td>
        <td>${ccCaseCell(c, 'test', 'graybox')}</td>
      </tr>`).join('')}
    </table>
    </div></div>`).join('');
  return `
    <div class="hint blue">灰盒集成测试：用例编号 GB-C&lt;类&gt;-NNN，按类分组。点用例编号查看详情。</div>
    <div class="filter-bar">
      <select onchange="PG.gbFilter.cls=this.value;switchBatchTab('gb')">${sel(f.cls, classes, '类：全部')}</select>
      <select onchange="PG.gbFilter.dev=this.value;switchBatchTab('gb')">${sel(f.dev, ['通过', '不通过', '待测试'], '开发结果：全部')}</select>
      <select onchange="PG.gbFilter.test=this.value;switchBatchTab('gb')">${sel(f.test, ['通过', '不通过', '待测试'], '测试结果：全部')}</select>
      <input type="text" id="gbSearch" placeholder="搜索用例 / 场景" style="width:200px" value="${esc(f.q)}"
        oninput="PG.gbFilter.q=this.value;switchBatchTab('gb');const n=document.getElementById('gbSearch');n.focus();n.setSelectionRange(n.value.length,n.value.length)">
      <button class="btn btn-sm" onclick="PG.gbFilter={cls:'',dev:'',test:'',q:''};switchBatchTab('gb')">清空</button>
      <span class="mono">${list.length} / ${PG.gbs.length} 条</span>
    </div>
    ${blocks || '<div class="card"><div class="empty">暂无数据</div></div>'}`;
}

// ==================== 4. 问题详情 #/issue/{id} ====================
async function pageIssue(id) {
  const _s = PG._seq;
  setNav('dash');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const x = await api(`/api/issues/${id}`);
    PG.issue = x; PG.issueTab = PG.issueTab || 'analysis';
    // 上一条/下一条：沿用列表页筛选口径；直接打开详情（无列表缓存）时按批次全量
    if (!PG.findingsBatch || PG.findingsBatch !== x.batch_id) {
      try { PG.findings = await api(`/api/batches/${x.batch_id}/findings`); PG.findingsBatch = x.batch_id; } catch {}
    }
    const nav = filteredFindings();
    const idx = nav.findIndex((f) => f.id === id);
    const prev = idx > 0 ? nav[idx - 1] : null;
    const next = idx >= 0 && idx < nav.length - 1 ? nav[idx + 1] : null;
    setCrumb(`问题详情 · ${esc(x.finding_key)}`);
    renderIntoS(_s, `
      <div style="display:flex;gap:12px;align-items:center;margin-bottom:14px;flex-wrap:wrap">
        <button class="btn btn-sm" onclick="go('#/batch/${x.batch_id}')">← 返回</button>
        ${prev ? `<button class="btn btn-sm" onclick="go('#/issue/${prev.id}')">‹ 上一条</button>` : '<button class="btn btn-sm" disabled>‹ 上一条</button>'}
        ${next ? `<button class="btn btn-sm" onclick="go('#/issue/${next.id}')">下一条 ›</button>` : '<button class="btn btn-sm" disabled>下一条 ›</button>'}
        ${idx >= 0 ? `<span class="mono">${idx + 1} / ${nav.length}</span>` : ''}
        <b style="font-size:17px">${esc(x.finding_key)}</b>
        ${problemTypeTag(x.problem_type)}${severityTag(x.dev_severity)}${statusTag(x.derived_status)}
        ${x.needs_review ? `<span title="扫描产物已更新且此前已有确认，请重新复核（任一方重新确认后标记消失）">${tag('t-warn', '需复核')}</span>` : ''}
        ${x.family_title ? tag('t-purple', '问题族 · ' + x.family_title) : ''}
        ${canDev() ? `<button class="btn btn-sm" onclick="openFamilyModal()">${x.family_title ? '调整问题族' : '挂入问题族'}</button>` : ''}
      </div>
      <div class="card"><div class="card-b">
        <b style="font-size:15px">${esc(x.title)}</b>
        <div class="mono" style="margin-top:4px">${esc(x.file || '')}${x.line ? ':' + x.line : ''}${x.symbol ? ' · ' + esc(x.symbol) : ''}</div>
      </div></div>
      <div class="tabs">
        <div class="tab" data-dtab="analysis" onclick="switchIssueTab('analysis')">AI 扫描分析与确认</div>
        <div class="tab" data-dtab="fix" onclick="switchIssueTab('fix')">修复与验证</div>
        <div class="tab" data-dtab="timeline" onclick="switchIssueTab('timeline')">时间线</div>
      </div>
      <div id="issueTabBody"></div>`);
    switchIssueTab(PG.issueTab);
  } catch (err) { pageError(err); }
}
function switchIssueTab(tab) {
  PG.issueTab = tab;
  document.querySelectorAll('[data-dtab]').forEach((e) => e.classList.toggle('on', e.dataset.dtab === tab));
  const body = document.getElementById('issueTabBody');
  if (!body) return;
  const x = PG.issue;
  if (tab === 'analysis') body.innerHTML = issueAnalysisHTML(x);
  else if (tab === 'fix') body.innerHTML = issueFixHTML(x);
  else body.innerHTML = issueTimelineHTML(x);
}
// ---------- 问题族管理（dev/admin：建族/挂族/摘族；版本共性由后端自动重算） ----------
async function openFamilyModal() {
  const x = PG.issue;
  try {
    const b = await api(`/api/batches/${x.batch_id}`);
    const fams = await api(`/api/libraries/${b.library_id}/families`);
    PG.familyLib = b.library_id;
    const rows = fams.map((f) => `
      <tr>
        <td><b>${esc(f.title)}</b>
          ${f.is_cross_version ? tag('t-purple', '跨版本共性 ' + f.cross_versions.join('/')) : ''}
          <div class="mono" style="font-size:12px">${f.finding_keys.map(esc).join(' · ') || '（空族）'}</div></td>
        <td style="white-space:nowrap">
          ${x.family_id === f.id ? '<span class="tag t-ok">当前族</span>'
            : `<button class="btn btn-sm" onclick="attachFamily('${f.id}')">挂到此族</button>`}
        </td>
      </tr>`).join('');
    openModal(`
      <div class="modal-h"><b>问题族管理 — ${esc(x.finding_key)}</b>
        <div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
      <div class="modal-b">
        ${x.family_id ? `<div class="hint blue" style="display:flex;align-items:center">当前已挂族：${esc(x.family_title)}
          <div class="spacer"></div><button class="btn btn-sm" onclick="detachFamily()">摘族</button></div>` : ''}
        <div class="subttl">库内问题族（按跨版本覆盖排序）</div>
        ${fams.length > 5 ? '<div class="f-row"><input type="text" placeholder="搜索族标题 / 成员编号…" oninput="filterModalRows(this,\'famPickTbl\')"></div>' : ''}
        <table id="famPickTbl">${rows || emptyRow(2)}</table>
        <div class="subttl">新建族并挂入</div>
        <div class="f-row"><input type="text" id="fam_title" placeholder="族标题（如 边缘手势除零崩溃）"></div>
        <div class="f-row"><input type="text" id="fam_note" placeholder="备注（可选）"></div>
      </div>
      <div class="modal-f">
        <button class="btn" onclick="closeModal()">取消</button>
        <button class="btn btn-pri" onclick="createAndAttachFamily()">创建并挂入</button>
      </div>`);
  } catch (err) { alert(err.message); }
}
async function attachFamily(famId) {
  try {
    await apiPut(`/api/families/${famId}/findings`, { finding_id: PG.issue.id });
    closeModal(); pageIssue(PG.issue.id);
  } catch (err) { alert(err.message); }
}
async function detachFamily() {
  try {
    await apiDel(`/api/families/${PG.issue.family_id}/findings/${PG.issue.id}`);
    closeModal(); pageIssue(PG.issue.id);
  } catch (err) { alert(err.message); }
}
async function createAndAttachFamily() {
  const title = document.getElementById('fam_title').value.trim();
  if (!title) return alert('族标题不能为空');
  try {
    const fam = await apiPost(`/api/libraries/${PG.familyLib}/families`, {
      title, note: document.getElementById('fam_note').value.trim(),
    });
    await apiPut(`/api/families/${fam.id}/findings`, { finding_id: PG.issue.id });
    closeModal(); pageIssue(PG.issue.id);
  } catch (err) { alert(err.message); }
}

// raw JSON 解析：对象则按 kv 展示关键字段，失败则 <pre> 原文
function rawToHTML(raw) {
  if (!raw) return '<div class="empty">无原始数据</div>';
  try {
    const obj = JSON.parse(raw);
    if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
      const rows = Object.entries(obj).map(([k, v]) =>
        `<div class="k">${esc(k)}</div><div>${esc(typeof v === 'object' ? JSON.stringify(v, null, 1) : String(v))}</div>`).join('');
      return rows ? `<div class="kv" style="grid-template-columns:140px 1fr">${rows}</div>` : '<div class="empty">空对象</div>';
    }
    return `<pre class="raw">${esc(JSON.stringify(obj, null, 2))}</pre>`;
  } catch {
    return `<pre class="raw">${esc(raw)}</pre>`;
  }
}
function issueAnalysisHTML(x) {
  return `
    <div style="display:grid;grid-template-columns:2fr 1fr;gap:16px;align-items:start">
      <div>
        <div class="card"><div class="card-h"><b>问题分析（VOD-SCAN Finding）</b></div><div class="card-b">
          <div class="kv">
            <div class="k">描述</div><div>${esc(x.description || '—')}</div>
            <div class="k">Checklist</div><div>${esc(x.checklist_category || '—')}</div>
            <div class="k">位置</div><div class="mono">${esc(x.file || '—')}${x.line ? ':' + x.line : ''}${x.symbol ? ' · ' + esc(x.symbol) : ''}</div>
          </div>
        </div></div>
        <div class="card"><div class="card-h"><b>原始数据（raw）</b></div><div class="card-b">${rawToHTML(x.raw)}</div></div>
      </div>
      <div style="position:sticky;top:16px">${issueConfirmPanel(x)}</div>
    </div>`;
}

// 右侧吸顶确认面板：开发/测试两节纵列，有权限则内联编辑（不用弹窗，方便对照左侧内容）
function issueConfirmPanel(x) {
  const sec = (role, title) => {
    const isDev = role === 'dev';
    const can = isDev ? canDev() : canTest();
    const verdict = isDev ? x.dev_verdict : x.test_verdict;
    const done = verdict && verdict !== '待确认';
    const by = isDev ? x.dev_confirmed_by : x.test_confirmed_by;
    const at = isDev ? x.dev_confirmed_at : x.test_confirmed_at;
    const note = isDev ? x.dev_note : x.test_note;
    if (!can) {
      // 只读视图
      const kvRow = (k, v) => `<div class="k">${k}</div><div>${v || '<span class="mono">—</span>'}</div>`;
      return `<div class="subttl">${title} ${done ? verdictTag(verdict) : tag('t-warn', '待确认')}</div>
        <div class="kv">
          ${kvRow('确认人', by ? `${esc(by)} · ${fmtTime(at)}` : '')}
          ${isDev ? kvRow('问题类型', esc(x.dev_problem_type)) + kvRow('问题等级', esc(x.dev_severity)) : ''}
          ${kvRow(isDev ? '说明' : '备注', esc(note))}
        </div>`;
    }
    // 内联编辑（预填当前值；类型兼容英文产物值）
    const tmap = { crash: '崩溃', malfunction: '功能异常', case_found: '用例发现' };
    const curType = tmap[x.dev_problem_type] || x.dev_problem_type || '';
    const opts = ['不指定', '崩溃', '功能异常', '性能', '兼容性', '用例发现']
      .map((o) => `<option value="${o === '不指定' ? '' : o}" ${o === curType || (!curType && o === '不指定') ? 'selected' : ''}>${o}</option>`).join('');
    const sevs = ['', 'L0', 'L1', 'L2']
      .map((o) => `<option value="${o}" ${o === (x.dev_severity || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('');
    return `<div class="subttl">${title} ${done ? verdictTag(verdict) : tag('t-warn', '待确认')}
        ${by ? `<span class="mono" style="font-weight:400"> ${esc(by)} · ${fmtTime(at)}</span>` : ''}</div>
      <div class="f-row"><label>判定</label>
        <select id="ic_${role}_verdict">${['是问题', '非问题', '待确认'].map((o) => `<option ${o === (verdict || '待确认') ? 'selected' : ''}>${o}</option>`).join('')}</select></div>
      ${isDev ? `<div class="f-row"><label>问题类型</label><select id="ic_dev_ptype">${opts}</select></div>
      <div class="f-row"><label>问题等级</label><select id="ic_dev_sev">${sevs}</select></div>` : ''}
      <div class="f-row"><label>${isDev ? '说明' : '备注'}</label><textarea id="ic_${role}_note">${esc(note || '')}</textarea></div>
      <button class="btn btn-pri btn-sm" onclick="issueConfirmSave('${role}')">${done ? '修改确认' : '保存确认'}</button>`;
  };
  return `<div class="card"><div class="card-h"><b>问题确认</b></div><div class="card-b">
    ${sec('dev', '开发确认')}
    <div style="border-top:1px solid var(--line);margin:14px 0"></div>
    ${sec('test', '测试确认')}
  </div></div>`;
}

// 吸顶面板的确认保存（内联，不开弹窗）
async function issueConfirmSave(role) {
  const x = PG.issue;
  const body = {
    verdict: document.getElementById(`ic_${role}_verdict`).value,
    note: document.getElementById(`ic_${role}_note`).value,
  };
  if (role === 'dev') {
    body.problem_type = document.getElementById('ic_dev_ptype').value;
    body.severity = document.getElementById('ic_dev_sev').value;
  }
  try {
    await apiPut(`/api/findings/${x.id}/${role}-confirm`, body);
    pageIssue(x.id); // 重载（PG.issueTab 保留当前 tab，滚动位置保持）
  } catch (err) { alert(err.message); }
}
function issueFixHTML(x) {
  const groups = (x.fix_groups || []).map((g) => `
    <div class="card"><div class="card-h"><b>关联修复组</b><span class="link" onclick="go('#/fixgroup/${g.id}')">${esc(g.title)}</span>
      ${statusTag(g.status)}
      <div class="spacer"></div>
      ${canDev() ? `<button class="btn btn-sm" onclick="unlinkIssueGroup('${g.id}','${x.id}')">解除关联</button>` : ''}</div><div class="card-b">
      ${(g.commits || []).map((c) => `
        <div class="commit">
          <div class="msg">${esc(c.message)}</div>
          <div class="meta"><span>分支 <b>${esc(c.branch_name)}</b>（批次 ${esc(c.batch_label)}）</span>
            <a class="mono" href="${esc(c.commit_url)}" target="_blank" rel="noopener noreferrer" title="查看 commit 详情">${sha8(c.sha)}</a><span>${esc(c.author_name)} · ${fmtTime(c.committed_at)}</span>
            <span class="mono">${esc(c.diff_stat || '')}</span></div>
        </div>`).join('') || '<div class="empty">组内暂无 commit</div>'}
      <div style="display:flex;justify-content:flex-end"><button class="btn btn-sm" onclick="go('#/fixgroup/${g.id}')">查看修复组 →</button></div>
    </div></div>`).join('');
  const linkRow = (env, key, title, dev, tst, link) => `<tr><td>${env}</td>
    <td class="mono ${link ? 'link' : ''}" ${link ? `onclick="go('${link}')"` : ''}>${esc(key)}${title ? ' ' + esc(title) : ''}</td>
    <td>${dev}</td><td>${tst}</td></tr>`;
  const chain = [
    ...(x.demos || []).map((c) => linkRow('白盒 Bug Demo', c.case_key, c.title, resultTag(c.dev_result), resultTag(c.test_result), `#/case/demo/${c.id}`)),
    ...(x.cases || []).map((c) => linkRow('用例', c.case_key, c.title, resultTag(c.dev_result), resultTag(c.test_result),
      `#/case/${c.case_key.startsWith('GB-') ? 'graybox' : 'blackbox'}/${c.id}`)),
    ...(x.suite_cases || []).map((c) => linkRow('验证测试集', c.case_key, c.title, resultTag(c.dev_result), resultTag(c.test_result), '')),
    ...(x.prs || []).map((p) => `<tr><td>目标库 PR</td><td class="mono">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(p.pr_title || p.pr_url)}</a>` : esc(p.pr_title || p.pr_url)}</td>
      <td colspan="2">${prStatusTag(p.status)} · 原库测试 ${upstreamResultTag(p.upstream_test_result)}</td></tr>`),
  ].join('');
  return `
    ${groups || '<div class="card"><div class="empty">尚未关联修复组</div></div>'}
    ${canDev() ? `<div style="margin-bottom:16px"><button class="btn btn-sm btn-pri" onclick="openLinkGroup('${x.id}','${esc(x.finding_key)}')">+ 关联修复组</button></div>` : ''}
    <div class="card"><div class="card-h"><b>验证链</b></div><div class="card-b" style="padding:0">
    <table><tr><th>环节</th><th>条目</th><th>开发结果</th><th>测试结果</th></tr>${chain || emptyRow(4)}</table>
    </div></div>`;
}
function issueTimelineHTML(x) {
  const kindCls = { verify: 'ok', confirm: 'warn' };
  const items = (x.timeline || []).map((t) =>
    `<div class="tl-item ${kindCls[t.kind] || ''}"><div class="dt">${fmtTime(t.at)}</div><div class="tx">${esc(t.text)}</div></div>`).join('');
  return `<div class="card"><div class="card-b"><div class="tl">${items || '<div class="empty">暂无数据</div>'}</div></div></div>`;
}

// ==================== 5. 用例详情 #/case/{type}/{id} ====================
const caseTypeName = { demo: '白盒 Demo', blackbox: '黑盒用例', graybox: '灰盒用例' };
async function pageCase(typ, id) {
  const _s = PG._seq;
  setNav('dash');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const c = await api(`/api/cases/${typ}/${id}`);
    PG.caseDetail = c; PG.caseType = typ;
    // 上一条/下一条：同类型同批次用例列表内导航（缓存批次变了自动重取）
    const typeCache = { demo: 'demos', blackbox: 'bbs', graybox: 'gbs' }[typ];
    if (PG.caseListBatch !== c.batch_id || PG.caseListType !== typ || !PG.caseList) {
      if (PG.caseListBatch === c.batch_id && typeCache && PG[typeCache]) {
        PG.caseList = PG[typeCache]; // 复用批次页缓存
      } else {
        try {
          PG.caseList = await api(`/api/batches/${c.batch_id}/cases?tab=${typ}`);
        } catch { PG.caseList = []; }
      }
      PG.caseListBatch = c.batch_id; PG.caseListType = typ;
    }
    const nav = PG.caseList || [];
    const idx = nav.findIndex((x) => x.id === id);
    const prev = idx > 0 ? nav[idx - 1] : null;
    const next = idx >= 0 && idx < nav.length - 1 ? nav[idx + 1] : null;
    setCrumb(`用例详情 · ${esc(c.case_key)}`);
    // 主体按类型：黑盒=步骤表；demo=关联问题+编译+HAP；灰盒=raw
    let main = '';
    if (typ === 'blackbox') {
      let steps = [];
      try { steps = JSON.parse(c.test_steps || '[]'); } catch {}
      main = `
        <div class="card"><div class="card-h"><b>用例步骤（VOD-SCAN test-cases.json）</b></div><div class="card-b" style="padding:0">
        <table><tr><th>#</th><th>操作</th><th>检查点</th></tr>
          ${steps.map((s, i) => `<tr><td>${i + 1}</td><td>${esc(s.action || '')}</td><td>${esc(s.checkpoint || '')}</td></tr>`).join('') || emptyRow(3)}
        </table>
        <div style="padding:12px 18px;font-size:13px"><b>预期结果：</b>${esc(c.expected_result || '—')}</div>
        </div></div>`;
    } else if (typ === 'demo') {
      main = `
        <div class="card"><div class="card-h"><b>Demo 信息</b></div><div class="card-b">
        <div class="kv">
          <div class="k">关联问题</div><div class="mono">${esc(c.finding_key || '—')}</div>
          <div class="k">编译状态</div><div>${compileTag(c.compile_status)}</div>
          <div class="k">HAP 产物</div><div class="mono">${esc(c.hap_path || '—')}</div>
        </div></div></div>
        ${c.raw && c.raw !== '{}' ? `<div class="card"><div class="card-h"><b>原始数据</b></div><div class="card-b">${rawToHTML(c.raw)}</div></div>` : ''}`;
    } else {
      main = `<div class="card"><div class="card-h"><b>灰盒用例原文</b></div><div class="card-b">${rawToHTML(c.raw)}</div></div>`;
    }
    const failed = c.dev_result === '不通过' || c.test_result === '不通过';
    renderIntoS(_s, `
      <div style="display:flex;gap:12px;align-items:center;margin-bottom:14px;flex-wrap:wrap">
        <button class="btn btn-sm" onclick="go('#/batch/${c.batch_id}')">← 返回</button>
        ${prev ? `<button class="btn btn-sm" onclick="go('#/case/${typ}/${prev.id}')">‹ 上一条</button>` : '<button class="btn btn-sm" disabled>‹ 上一条</button>'}
        ${next ? `<button class="btn btn-sm" onclick="go('#/case/${typ}/${next.id}')">下一条 ›</button>` : '<button class="btn btn-sm" disabled>下一条 ›</button>'}
        ${idx >= 0 ? `<span class="mono">${idx + 1} / ${nav.length}</span>` : ''}
        <b style="font-size:17px">${esc(c.case_key)}</b>
        ${tag('t-pri', caseTypeName[typ] || typ)}${severityTag(c.level)}${compileTag(c.compile_status)}
        ${failed ? tag('t-bad', '存在不通过') : ''}
      </div>
      <div class="card"><div class="card-b">
        <b style="font-size:15px">${esc(c.title || c.case_key)}</b>
        <div class="mono" style="margin-top:4px">${c.module_code ? `模块 ${esc(c.module_code)} ${esc(c.module_name)}` : ''}${c.class_code ? '类 ' + esc(c.class_code) : ''}</div>
      </div></div>
      <div style="display:grid;grid-template-columns:2fr 1fr;gap:16px;align-items:start">
        <div>
          ${main}
          <div class="card"><div class="card-h"><b>执行记录</b></div><div class="card-b" style="padding:0">
          <table><tr><th>环节</th><th>结果</th><th>说明</th><th>操作人</th><th>时间</th></tr>
            <tr><td>开发执行</td><td>${resultTag(c.dev_result)}</td><td>${esc(c.dev_note || '—')}</td><td>${esc(c.dev_by || '—')}</td><td class="mono">${fmtTime(c.dev_at)}</td></tr>
            <tr><td>测试执行</td><td>${resultTag(c.test_result)}</td><td>${esc(c.test_note || '—')}</td><td>${esc(c.test_by || '—')}</td><td class="mono">${fmtTime(c.test_at)}</td></tr>
          </table>
          </div></div>
        </div>
        <div style="position:sticky;top:16px">${caseConfirmPanel(c, typ)}</div>
      </div>
      <div class="card"><div class="card-h"><b>关联</b>
        <div class="spacer"></div>
        ${failed ? `<button class="btn btn-sm btn-pri" onclick="openToIssue()">转问题 / 关联问题</button>` : `<button class="btn btn-sm" onclick="openToIssue()">转问题 / 关联问题</button>`}
      </div><div class="card-b">
        <div class="kv">
          <div class="k">关联问题</div><div>${c.related_finding_id
            ? `<span class="link mono" onclick="go('#/issue/${c.related_finding_id}')">${esc(c.related_finding_key)}</span>` : '<span class="mono">—</span>'}</div>
          <div class="k">转出问题</div><div>${c.derived_finding_id
            ? `<span class="link mono" onclick="go('#/issue/${c.derived_finding_id}')">${esc(c.derived_finding_key)}（case_found）</span>` : '<span class="mono">—</span>'}</div>
        </div>
      </div></div>`);
  } catch (err) { pageError(err); }
}
// 用例吸顶确认面板：开发/测试两节纵列，有权限内联编辑（result 通过/不通过/待测试）
function caseConfirmPanel(c, typ) {
  const sec = (role, title) => {
    const isDev = role === 'dev';
    const can = isDev ? canDev() : canTest();
    const result = isDev ? c.dev_result : c.test_result;
    const done = result && result !== '待测试';
    const by = isDev ? c.dev_by : c.test_by;
    const at = isDev ? c.dev_at : c.test_at;
    const note = isDev ? c.dev_note : c.test_note;
    if (!can) {
      const kvRow = (k, v) => `<div class="k">${k}</div><div>${v || '<span class="mono">—</span>'}</div>`;
      return `<div class="subttl">${title} ${done ? resultTag(result) : tag('t-warn', '待测试')}</div>
        <div class="kv">
          ${kvRow('操作人', by ? `${esc(by)} · ${fmtTime(at)}` : '')}
          ${kvRow('说明', esc(note))}
        </div>`;
    }
    return `<div class="subttl">${title} ${done ? resultTag(result) : tag('t-warn', '待测试')}
        ${by ? `<span class="mono" style="font-weight:400"> ${esc(by)} · ${fmtTime(at)}</span>` : ''}</div>
      <div class="f-row"><label>执行结果</label>
        <select id="cc_${role}_result">${['通过', '不通过', '待测试'].map((o) => `<option ${o === (result || '待测试') ? 'selected' : ''}>${o}</option>`).join('')}</select></div>
      <div class="f-row"><label>说明 / 现象备注</label><textarea id="cc_${role}_note">${esc(note || '')}</textarea></div>
      <button class="btn btn-pri btn-sm" onclick="caseConfirmSave('${typ}','${role}')">${done ? '修改结果' : '保存结果'}</button>`;
  };
  return `<div class="card"><div class="card-h"><b>执行确认</b></div><div class="card-b">
    ${sec('dev', '开发执行')}
    <div style="border-top:1px solid var(--line);margin:14px 0"></div>
    ${sec('test', '测试执行')}
  </div></div>`;
}
// 用例吸顶面板保存（内联，不开弹窗）
async function caseConfirmSave(typ, role) {
  const c = PG.caseDetail;
  try {
    await apiPut(`/api/cases/${typ}/${c.id}/${role}-confirm`, {
      result: document.getElementById(`cc_${role}_result`).value,
      note: document.getElementById(`cc_${role}_note`).value,
    });
    pageCase(typ, c.id); // 重载（滚动位置保持）
  } catch (err) { alert(err.message); }
}

// 转问题/关联问题弹窗：二选一（关联既有问题 / 转出新问题）
async function openToIssue() {
  const c = PG.caseDetail;
  openModal(`
    <div class="modal-h"><b>转问题 / 关联问题 — ${esc(c.case_key)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label><b>*</b> 方式</label>
        ${segHTML(['关联既有问题', '转出新问题'], '关联既有问题').replace('class="seg"', 'class="seg" id="tiSeg"')}
      </div>
      <div class="f-row" id="tiFindRow"><label>选择既有问题（本批次）</label>
        <input type="hidden" id="tiFinding">
        ${pickHTML('tiFindPick', [], '', '', (id) => { document.getElementById('tiFinding').value = id; })}</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitToIssue()">提交</button></div>`);
  document.getElementById('tiSeg').addEventListener('click', () => {
    setTimeout(() => {
      document.getElementById('tiFindRow').style.display = segVal('tiSeg') === '关联既有问题' ? 'block' : 'none';
    }, 0);
  });
  try {
    const findings = await api(`/api/batches/${c.batch_id}/findings`);
    const items = findings.map((f) => ({ id: f.id, name: `${f.finding_key} · ${f.title}` }));
    pickSetItems('tiFindPick', items, items[0] ? items[0].id : '');
    document.getElementById('tiFinding').value = items[0] ? items[0].id : '';
  } catch (err) {
    pickSetItems('tiFindPick', [{ id: '', name: `加载失败：${err.message}` }], '');
  }
}
async function submitToIssue() {
  const c = PG.caseDetail;
  const mode = segVal('tiSeg');
  const body = mode === '关联既有问题' ? { finding_id: document.getElementById('tiFinding').value } : {};
  if (mode === '关联既有问题' && !body.finding_id) return alert('请选择要关联的问题');
  try {
    const r = await apiPost(`/api/cases/${PG.caseType}/${c.id}/to-issue`, body);
    closeModal();
    if (r.finding_id) go(`#/issue/${r.finding_id}`); else route();
  } catch (err) { alert(err.message); }
}

// ==================== 6. 修复组列表 #/fixgroups ====================
PG.fgStatusFilter = PG.fgStatusFilter || '';
async function pageFixGroups() {
  const _s = PG._seq;
  refreshNavBadge();
  setNav('fixgroups'); setCrumb('修复组');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [groups, libs] = await Promise.all([api('/api/fix-groups'), api('/api/libraries')]);
    PG.fixGroups = groups;
    const lt = libTypeMap(libs);
    const list = groups.filter((g) =>
      (!PG.fgStatusFilter || g.status === PG.fgStatusFilter) &&
      (!PG.fgAiFilter || (PG.fgAiFilter === 'none' ? !g.ai_precheck_status : g.ai_precheck_status === PG.fgAiFilter)) &&
      (!PG.fgLibFilter || g.library_id === PG.fgLibFilter) &&
      (!PG.fgType || lt[g.library_id] === PG.fgType) &&
      (!PG.fgAuthor || (g.authors || []).join(' ').toLowerCase().includes(PG.fgAuthor.toLowerCase())) &&
      (!PG.fgBatch || (g.batch_labels || []).join(' ').toLowerCase().includes(PG.fgBatch.toLowerCase())) &&
      (!PG.fgQ || g.title.toLowerCase().includes(PG.fgQ.toLowerCase())));
    const rows = list.map((g) => `<tr>
      <td><b>${esc(g.title)}</b><div class="mono" style="font-size:11px">${esc(g.id.slice(0, 8))}</div></td>
      <td>${esc(g.library_name)}</td>
      <td>${(g.batch_labels || []).map((b) => tag('t-gray', b)).join(' ') || '<span class="mono">—</span>'}</td>
      <td class="mono">${g.commit_count}</td>
      <td>${aiPrecheckTag(g.ai_precheck_status)}</td>
      <td>${statusTag(g.status)}</td>
      <td><button class="btn btn-sm ${g.status === '待确认' ? 'btn-pri' : ''}" onclick="go('#/fixgroup/${g.id}')">${g.status === '待确认' ? '确认' : '查看'}</button></td>
    </tr>`).join('');
    renderIntoS(_s, `
      <div class="hint" style="display:flex;align-items:center">跨版本分支（0.61 / 0.72 / 0.77 / 0.82 / master 等）的修复 commit 已自动聚合为组：同作者 + 72h 内 + 标题/文件相似。组级一次确认，组内各分支 commit 继承关联。
        <div class="spacer"></div>
        ${canDev() && groups.some((g) => g.ai_precheck_status === 'failed' || !g.ai_precheck_status) ? '<button class="btn btn-sm" onclick="retryAllPrecheck()">重试全部失败/未预审</button>' : ''}</div>
      <div class="filter-bar">
        ${pickHTML('fgLib', libs.map((l) => ({ id: l.id, name: l.name })), PG.fgLibFilter, '库：全部', (id) => { PG.fgLibFilter = id; pageFixGroups(); })}
        <select style="width:auto" onchange="PG.fgType=this.value;pageFixGroups()">${libTypeOpts(PG.fgType || '')}</select>
        <select onchange="PG.fgStatusFilter=this.value;pageFixGroups()">
          <option value="">状态：全部</option>
          ${['待确认', '修复中', '修复完成'].map((s) => `<option ${s === PG.fgStatusFilter ? 'selected' : ''}>${s}</option>`).join('')}
        </select>
        <select onchange="PG.fgAiFilter=this.value;pageFixGroups()">
          <option value="">AI 预审：全部</option>
          ${[['done', '已预审'], ['pending', '预审中'], ['failed', '预审失败'], ['none', '未预审']].map(([v, t]) => `<option value="${v}" ${v === (PG.fgAiFilter || '') ? 'selected' : ''}>${t}</option>`).join('')}
        </select>
        <input type="text" placeholder="搜索标题" style="width:180px" value="${esc(PG.fgQ || '')}"
          oninput="PG.fgQ=this.value;pageFixGroups();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
        <input type="text" placeholder="作者" style="width:110px" value="${esc(PG.fgAuthor || '')}"
          oninput="PG.fgAuthor=this.value;pageFixGroups();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
        <input type="text" placeholder="批次分支" style="width:130px" value="${esc(PG.fgBatch || '')}"
          oninput="PG.fgBatch=this.value;pageFixGroups();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
        <button class="btn btn-sm" onclick="PG.fgStatusFilter='';PG.fgAiFilter='';PG.fgLibFilter='';PG.fgType='';PG.fgQ='';PG.fgAuthor='';PG.fgBatch='';pageFixGroups()">清空</button>
      </div>
      <div class="card">
        <div class="card-h"><b>修复组 <span class="mono" style="font-weight:400">${list.length} 组</span></b></div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>修复组</th><th>库</th><th>覆盖批次</th><th>commit</th><th>AI 预审</th><th>修复状态</th><th></th></tr>
          ${rows || emptyRow(7)}
        </table>
        </div>
      </div>`);
  } catch (err) { pageError(err); }
}

// ==================== 7. 修复组详情 #/fixgroup/{id} ====================
const linkTypes = [
  ['whitebox_finding', '关联白盒问题（多选）'],
  ['whitebox_demo', '关联白盒 Demo（多选）'],
  ['blackbox_case', '关联黑盒用例（多选）'],
  ['graybox_case', '关联灰盒用例（多选）'],
];
async function pageFixGroup(id) {
  const _s = PG._seq;
  setNav('fixgroups');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const d = await api(`/api/fix-groups/${id}`);
    const g = d.group;
    PG.fg = g; PG.fgOverrides = d.commit_overrides || {};
    const [cand, libPrs] = await Promise.all([
      api(`/api/libraries/${g.library_id}/link-candidates`),
      api(`/api/upstream-prs?library_id=${g.library_id}`).catch(() => []),
    ]);
    PG.fgCand = cand;
    PG.fgPrs = (libPrs || []).filter((p) => p.fix_group_id === g.id);
    // 已选关联：{target_type: [{target_id, target_key, source}]}
    PG.fgLinks = {};
    (g.links || []).filter((l) => l.owner_type === 'group').forEach((l) => {
      (PG.fgLinks[l.target_type] = PG.fgLinks[l.target_type] || []).push(l);
    });
    PG.fgStatus = g.status === '修复完成' ? '修复完成' : '修复中';
    // AI 理由：target_key → reason（chips tooltip 展示）
    PG.fgAiReasons = {};
    try {
      const rr = JSON.parse(g.ai_precheck_result || '{}');
      (rr.result?.links || rr.links || []).forEach((l) => { PG.fgAiReasons[l.target_type + ':' + l.target_key] = l.reason || ''; });
      PG.fgAiUnmatched = rr.unmatched || [];
    } catch { PG.fgAiUnmatched = []; }
    setCrumb(`修复组 · ${esc(g.title)}`);
    const editable = canDev() && (g.commits || []).length > 0;
    const commitCards = (g.commits || []).map((c) => {
      const ov = PG.fgOverrides[c.id] || [];
      return `
      <div class="commit">
        <div class="msg">${esc(c.message)}</div>
        <div class="meta"><span>分支 <b>${esc(c.branch_name)}</b>（批次 ${esc(c.batch_label)}）</span>
          <a class="mono" href="${esc(c.commit_url)}" target="_blank" rel="noopener noreferrer" title="查看 commit 详情">${sha8(c.sha)}</a><span>${esc(c.author_name)} · ${fmtTime(c.committed_at)}</span>
          <span class="mono">${(c.files_changed || []).length} 文件 · ${esc(c.diff_stat || '')}</span>
          <div class="spacer"></div>
          ${editable ? `<button class="btn btn-sm" onclick="moveCommitOut('${c.id}')">移出</button>` : ''}</div>
        ${ov.length ? `<div style="font-size:12px;color:var(--purple);margin-top:4px">单 commit 覆盖关联：${ov.map((l) => esc(l.target_key)).join(' · ')}</div>` : ''}
      </div>`;
    }).join('');
    renderIntoS(_s, `
      <div style="display:flex;gap:12px;align-items:center;margin-bottom:14px;flex-wrap:wrap">
        <button class="btn btn-sm" onclick="go('#/fixgroups')">← 返回</button>
        <b style="font-size:17px">${esc(g.title)}</b>
        ${statusTag(g.status)}${aiPrecheckTag(g.ai_precheck_status)}
        <div class="spacer"></div>
        ${g.status === '修复完成' && canDev() ? `<button class="btn btn-sm" onclick="reopenGroup('${g.id}')">重开</button>` : ''}
        ${canDev() ? `<button class="btn btn-sm" onclick="delFixGroup('${g.id}')">删组</button>` : ''}
      </div>
      ${g.ai_precheck_status === 'failed' ? `<div class="hint" style="display:flex;align-items:center">⚠ opencode 预审失败：登录态可能过期，AI 预审已降级为手动全选确认。
        <div class="spacer"></div>${editable ? `<button class="btn btn-sm" onclick="retryPrecheck('${g.id}')">重试预审</button>` : ''}</div>` : ''}
      ${!g.ai_precheck_status && !g.dev_confirmed_by ? `<div class="hint blue" style="display:flex;align-items:center">本组尚未进行 AI 预审（新组会在同库合并窗口后自动预审）。
        <div class="spacer"></div>${editable ? `<button class="btn btn-sm" onclick="retryPrecheck('${g.id}')">立即预审</button>` : ''}</div>` : ''}
      ${(PG.fgAiUnmatched || []).length ? `<div class="hint" style="font-size:12px">AI 预审返回了平台未匹配的 key：${PG.fgAiUnmatched.map(esc).join('、')}（已忽略）</div>` : ''}
      ${g.ai_precheck_status === 'pending' ? `<div class="hint blue" style="display:flex;align-items:center">AI 预审进行中（长时间未完成可能是服务重启中断，可重试）。
        <div class="spacer"></div>${editable ? `<button class="btn btn-sm" onclick="retryPrecheck('${g.id}')">重试预审</button>` : ''}</div>` : ''}
      <div class="card">
        <div class="card-h"><b>组内 commit（跨分支自动聚合）</b><span class="mono">${g.library_name}</span></div>
        <div class="card-b">
          ${commitCards || '<div class="empty">组内暂无 commit（空组不可确认、不可预审；可由同步重聚或人工并入清理）</div>'}
          ${PG.fgPrs.length ? `<div class="subttl">关联 PR</div>` + PG.fgPrs.map((p) => `
            <div class="commit"><div class="msg">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(p.pr_title || p.pr_url)}</a>` : esc(p.pr_title || p.pr_url)}</div>
            <div class="meta"><span>目标分支 <b>${esc(p.target_branch || '—')}</b></span>${prStatusTag(p.status)}<span>原库测试 ${upstreamResultTag(p.upstream_test_result)}</span></div></div>`).join('') : ''}
          <div style="font-size:12px;color:var(--sub)">聚合依据：同作者 · 72h 窗口 · 标题/文件相似。个别分支差异可通过单 commit 覆盖关联。</div>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>关联确认${g.ai_precheck_status === 'done' && !g.dev_confirmed_by ? '（AI 预审已填入预选值，可修正）' : ''}</b>
          ${g.ai_precheck_status === 'done' && !g.dev_confirmed_by ? tag('t-purple', 'opencode 预审') : ''}</div>
        <div class="card-b">
          ${linkTypes.map(([t, label]) => `
            <div class="f-row"><label>${label}</label>
              <div class="ms">
                <div class="ms-chips" id="ms-${t}">
                  ${(PG.fgLinks[t] || []).map((l) => `<span class="chip ${l.source === 'ai' ? 'ai' : ''}"${l.source === 'ai' ? ` title="AI 置信度 ${l.confidence || '—'}${PG.fgAiReasons[l.target_type + ':' + l.target_key] ? '：' + esc(PG.fgAiReasons[l.target_type + ':' + l.target_key]) : ''}"` : ''}>${esc(l.target_key)}${l.source === 'ai' && l.confidence ? `<span style="opacity:.75;font-size:11px"> ${l.confidence}</span>` : ''}
                    ${editable ? `<span class="x" onclick="rmLink('${t}','${l.target_id}')">×</span>` : ''}</span>`).join('')}
                  ${editable ? `<span class="chip add" onclick="toggleMsPanel('${t}')">+ 添加关联</span>` : ''}
                </div>
                ${editable ? `<div class="ms-panel" id="msp-${t}">
                  ${(cand[t] || []).map((cd) => `<label class="ms-item"><input type="checkbox" data-t="${t}" value="${cd.id}"
                      ${(PG.fgLinks[t] || []).some((l) => l.target_id === cd.id) ? 'checked' : ''} data-key="${esc(cd.key)}" onchange="toggleLinkEl(this)">
                    <span class="k">${esc(cd.key)}</span><span class="t">${esc(cd.title || '')}</span></label>`).join('') || '<div class="empty">无候选</div>'}
                </div>` : ''}
              </div>
            </div>`).join('')}
          <div class="f-row"><label>修复状态</label>
            ${editable
              ? `<div class="seg" id="fgSeg">${['修复中', '修复完成'].map((s) => `<div class="opt${s === PG.fgStatus ? ' on' : ''}" onclick="segPick(this)">${s}</div>`).join('')}</div>`
              : statusTag(g.status)}
          </div>
          ${editable ? `<div style="display:flex;gap:10px;justify-content:flex-end">
            <button class="btn" onclick="go('#/fixgroups')">取消</button>
            <button class="btn btn-pri" onclick="saveFixGroup('${g.id}')">保存确认</button>
          </div>` : ''}
        </div>
      </div>`);
  } catch (err) { pageError(err); }
}
function toggleMsPanel(t) {
  const p = document.getElementById('msp-' + t);
  if (p) p.classList.toggle('show');
}
// 勾选候选 → 更新已选集合并重绘 chips
async function jumpRelated(key) {
  // related key → 问题/用例详情（经 link-candidates 反查 id；找不到提示）
  try {
    const libId = PG.lib?.id || PG.tsLib;
    if (!libId) return alert('无法确定所属库');
    const cand = await api(`/api/libraries/${libId}/link-candidates`);
    for (const [typ, list] of Object.entries(cand)) {
      const hit = (list || []).find((c) => c.key === key);
      if (hit) {
        if (typ === 'whitebox_finding') return go(`#/issue/${hit.id}`);
        return go(`#/case/${typ.replace('whitebox_demo', 'demo').replace('_case', '')}/${hit.id}`);
      }
    }
    alert(`未找到 ${key}（可能跨库或已删除）`);
  } catch (err) { alert(err.message); }
}
// 问题侧关联修复组：列出本库修复组，点选关联（state=dev 组级 fix_link）
async function openLinkGroup(findingId, findingKey) {
  try {
    const x = PG.issue;
    const b = await api(`/api/batches/${x.batch_id}`);
    const groups = await api(`/api/fix-groups?library_id=${b.library_id}`);
    const linked = new Set((x.fix_groups || []).map((g) => g.id));
    const rows = groups.filter((g) => !linked.has(g.id)).map((g) => `
      <tr><td><b>${esc(g.title)}</b><div class="mono" style="font-size:11px">${(g.batch_labels || []).join(' · ')}</div></td>
        <td>${statusTag(g.status)}</td><td class="mono">${g.commit_count}</td>
        <td><button class="btn btn-sm btn-pri" onclick="linkIssueGroup('${findingId}','${g.id}')">关联</button></td></tr>`).join('');
    openModal(`
      <div class="modal-h"><b>关联修复组 — ${esc(findingKey)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
      <div class="modal-b">
        ${rows ? `<div class="f-row"><input type="text" placeholder="搜索组标题 / 批次…" oninput="filterModalRows(this,'grpPickTbl')"></div>` : ''}
        <table id="grpPickTbl">${rows || '<tr><td class="empty">本库没有可关联的修复组（全部已关联或无组）</td></tr>'}</table>
        <div style="font-size:12px;color:var(--sub);margin-top:8px">关联后问题综合状态会推进为「修复中」，组内 commit 与本问题建立修复关系。</div>
      </div>`);
  } catch (err) { alert(err.message); }
}
async function linkIssueGroup(findingId, groupId) {
  try {
    await apiPost(`/api/fix-groups/${groupId}/links`, { target_type: 'whitebox_finding', target_id: findingId });
    closeModal();
    pageIssue(findingId);
  } catch (err) { alert(err.message); }
}
async function unlinkIssueGroup(groupId, findingId) {
  if (!confirm('解除该修复组与本问题的关联？（组与 commit 保留，仅移除关联；问题状态可能回退）')) return;
  try {
    await api(`/api/fix-groups/${groupId}/links`, {
      method: 'DELETE',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ target_type: 'whitebox_finding', target_id: findingId }),
    });
    pageIssue(findingId);
  } catch (err) { alert(err.message); }
}
async function retryPrecheck(id) {
  try {
    await apiPost(`/api/fix-groups/${id}/precheck`);
    alert('已触发预审，约 1 分钟后刷新查看结果');
    setTimeout(() => pageFixGroup(id), 5000);
  } catch (err) { alert(err.message); }
}
function toggleLinkEl(el) {
  toggleLink(el.dataset.t, el.value, el.dataset.key || '', el.checked);
}
function toggleLink(t, id, key, on) {
  PG.fgLinks[t] = PG.fgLinks[t] || [];
  if (on) PG.fgLinks[t].push({ target_id: id, target_key: key, source: 'dev' });
  else PG.fgLinks[t] = PG.fgLinks[t].filter((l) => l.target_id !== id);
  redrawChips(t);
}
function rmLink(t, id) {
  PG.fgLinks[t] = (PG.fgLinks[t] || []).filter((l) => l.target_id !== id);
  const cb = document.querySelector(`#msp-${t} input[value="${id}"]`);
  if (cb) cb.checked = false;
  redrawChips(t);
}
function redrawChips(t) {
  const wrap = document.getElementById('ms-' + t);
  if (!wrap) return;
  wrap.querySelectorAll('.chip:not(.add)').forEach((e) => e.remove());
  const add = wrap.querySelector('.chip.add');
  (PG.fgLinks[t] || []).forEach((l) => {
    const s = document.createElement('span');
    s.className = 'chip' + (l.source === 'ai' ? ' ai' : '');
    s.innerHTML = `${esc(l.target_key)} <span class="x">×</span>`;
    s.querySelector('.x').onclick = () => rmLink(t, l.target_id);
    wrap.insertBefore(s, add);
  });
}
async function saveFixGroup(id) {
  const links = Object.entries(PG.fgLinks).flatMap(([t, arr]) => arr.map((l) => ({ target_type: t, target_id: l.target_id })));
  try {
    await apiPut(`/api/fix-groups/${id}`, { status: segVal('fgSeg') || PG.fgStatus, links });
    refreshNavBadge();
    go('#/fixgroups');
  } catch (err) { alert(err.message); }
}
async function moveCommitOut(commitId) {
  try {
    // 人工并组/移出（设计 8.1）：移出为新组，或并入同库其他未完成组
    const groups = await api(`/api/fix-groups?library_id=${PG.fg.library_id}`);
    const others = groups.filter((g) => g.id !== PG.fg.id && g.status !== '修复完成');
    openModal(`
      <div class="modal-h"><b>调整 commit 归组</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
      <div class="modal-b">
        <div class="f-row"><label>方式</label>
          <div class="seg" id="mvSeg">
            <div class="opt on" onclick="segPick(this);document.getElementById('mvGrpRow').style.display='none'">移出为独立新组</div>
            <div class="opt" onclick="segPick(this);document.getElementById('mvGrpRow').style.display=''">并入既有组</div>
          </div></div>
        <div class="f-row" id="mvGrpRow" style="display:none"><label>目标组（不含已完成组）</label>
          <input type="hidden" id="mvGrp" value="${esc(others[0] ? others[0].id : '')}">
          ${pickHTML('mvGrpPick', others.map((g) => ({ id: g.id, name: `${g.title}（${g.status}）` })), others[0] ? others[0].id : '', '', (gid) => { document.getElementById('mvGrp').value = gid; })}</div>
        <div class="hint blue" style="font-size:12px">移出/并入后新组不带当前组的关联，需要重新确认。</div>
      </div>
      <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
        <button class="btn btn-pri" onclick="doMoveCommit('${commitId}')">确定</button></div>`);
  } catch (err) { alert(err.message); }
}
async function doMoveCommit(commitId) {
  const merge = document.querySelector('#mvSeg .opt.on').textContent.includes('并入');
  const body = { commit_id: commitId };
  if (merge) body.target_group_id = document.getElementById('mvGrp').value;
  try {
    const r = await apiPut(`/api/fix-groups/${PG.fg.id}/commits`, body);
    closeModal();
    refreshNavBadge();
    if (r.fix_group_id) go(`#/fixgroup/${r.fix_group_id}`); // 跳到目标组（新组或并入组）
    else route();
  } catch (err) { alert(err.message); }
}
async function delFixGroup(id) {
  if (!confirm('删除该修复组？（组内 commit 保留但不再展示；噪音组/空组清理由此处理）')) return;
  try {
    await apiDel(`/api/fix-groups/${id}`);
    refreshNavBadge();
    go('#/fixgroups');
  } catch (err) { alert(err.message); }
}
async function reopenGroup(id) {
  if (!confirm('重开该修复组（修复完成 → 修复中）？')) return;
  try {
    await apiPut(`/api/fix-groups/${id}`, { action: 'reopen' });
    route();
  } catch (err) { alert(err.message); }
}

// ==================== 7.2 问题总表 #/allfindings（跨库检索，姊妹工程 viewTotal 对应物） ====================
PG.afFilter = PG.afFilter || { library_id: '', lib_type: '', framework: '', derived_status: '', severity: '', verdict: '', q: '', confirmed_by: '', from: '', to: '', page: 1 };
async function pageAllFindings() {
  const _s = PG._seq;
  setNav('allfindings'); setCrumb('问题总表');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const f = PG.afFilter;
    const dayEpoch = (ds, end) => { // YYYY-MM-DD → Unix 秒（本地；end=true 取当天 23:59:59）
      if (!ds) return 0;
      const t = new Date(ds + (end ? 'T23:59:59' : 'T00:00:00')).getTime() / 1000;
      return isNaN(t) ? 0 : Math.floor(t);
    };
    const qs = `library_id=${f.library_id}&lib_type=${f.lib_type || ''}&framework=${encodeURIComponent(f.framework)}&derived_status=${encodeURIComponent(f.derived_status)}&severity=${f.severity}&verdict=${encodeURIComponent(f.verdict)}&q=${encodeURIComponent(f.q)}&confirmed_by=${encodeURIComponent(f.confirmed_by || '')}&from=${dayEpoch(f.from, false)}&to=${dayEpoch(f.to, true)}&page=${f.page}&page_size=50`;
    const [d, libs, meta] = await Promise.all([
      api(`/api/findings?${qs}`), api('/api/libraries'), api('/api/meta/filters'),
    ]);
    const rows = (d.items || []).map((x) => `<tr class="link" style="cursor:pointer" onclick="go('#/issue/${x.id}')">
      <td class="mono" style="white-space:nowrap">${esc(x.finding_key)}</td>
      <td><b>${esc(x.title)}</b>${x.needs_review ? tag('t-warn', '需复核') : ''}${x.family_title ? `<div style="font-size:12px;color:var(--purple)">${esc(x.family_title)}</div>` : ''}</td>
      <td class="mono" style="font-size:12px">${esc(x.library_name || '')}</td>
      <td>${problemTypeTag(x.problem_type)}</td>
      <td>${severityTag(x.dev_severity)}</td>
      <td class="mono">${esc(x.file || '')}${x.line ? ':' + x.line : ''}</td>
      <td>${verdictTag(x.dev_verdict)}</td><td>${verdictTag(x.test_verdict)}</td>
      <td>${statusTag(x.derived_status)}</td></tr>`).join('');
    const pages = Math.max(1, Math.ceil(d.total / 50));
    renderIntoS(_s, `
      <div class="filter-bar">
        ${pickHTML('afLib', libs.map((l) => ({ id: l.id, name: l.name })), f.library_id, '库：全部', (id) => { PG.afFilter.library_id = id; PG.afFilter.page = 1; pageAllFindings(); })}
        <select style="width:auto" onchange="PG.afFilter.lib_type=this.value;PG.afFilter.page=1;pageAllFindings()">${libTypeOpts(f.lib_type || '')}</select>
        <select onchange="PG.afFilter.framework=this.value;PG.afFilter.page=1;pageAllFindings()">
          <option value="">框架版本：全部</option>
          ${(meta.framework_versions || []).map((v) => `<option ${v === f.framework ? 'selected' : ''}>${esc(v)}</option>`).join('')}
        </select>
        <select onchange="PG.afFilter.derived_status=this.value;PG.afFilter.page=1;pageAllFindings()">
          <option value="">综合状态：全部</option>
          ${(meta.derived_statuses || []).map((v) => `<option ${v === f.derived_status ? 'selected' : ''}>${esc(v)}</option>`).join('')}
        </select>
        <select onchange="PG.afFilter.severity=this.value;PG.afFilter.page=1;pageAllFindings()">
          <option value="">等级：全部</option>
          ${(meta.severities || []).map((v) => `<option ${v === f.severity ? 'selected' : ''}>${esc(v)}</option>`).join('')}
        </select>
        <select onchange="PG.afFilter.verdict=this.value;PG.afFilter.page=1;pageAllFindings()">
          <option value="">判定：全部</option>
          ${(meta.verdicts || []).map((v) => `<option ${v === f.verdict ? 'selected' : ''}>${esc(v)}</option>`).join('')}
        </select>
        <input type="text" placeholder="搜索编号/标题/文件" style="width:200px" value="${esc(f.q)}"
          onkeydown="if(event.key==='Enter'){PG.afFilter.q=this.value;PG.afFilter.page=1;pageAllFindings()}">
        <input type="text" placeholder="确认人（开发/测试）" style="width:140px" value="${esc(f.confirmed_by || '')}"
          onkeydown="if(event.key==='Enter'){PG.afFilter.confirmed_by=this.value;PG.afFilter.page=1;pageAllFindings()}">
        <span class="mono">更新</span>
        <input type="date" style="width:auto" value="${esc(f.from || '')}" onchange="PG.afFilter.from=this.value;PG.afFilter.page=1;pageAllFindings()">
        <span class="mono">至</span>
        <input type="date" style="width:auto" value="${esc(f.to || '')}" onchange="PG.afFilter.to=this.value;PG.afFilter.page=1;pageAllFindings()">
        <button class="btn btn-sm" onclick="PG.afFilter={library_id:'',lib_type:'',framework:'',derived_status:'',severity:'',verdict:'',q:'',confirmed_by:'',from:'',to:'',page:1};pageAllFindings()">清空</button>
        <span class="mono">共 ${d.total} 条</span>
      </div>
      <div class="card"><div class="card-b" style="padding:0">
      <table>
        <tr><th>编号</th><th>标题</th><th>库</th><th>类型</th><th>等级</th><th>位置</th><th>开发确认</th><th>测试确认</th><th>综合状态</th></tr>
        ${rows || emptyRow(9)}
      </table>
      </div></div>
      <div style="display:flex;gap:10px;align-items:center;justify-content:flex-end">
        <button class="btn btn-sm" ${f.page <= 1 ? 'disabled' : ''} onclick="PG.afFilter.page--;pageAllFindings()">‹ 上一页</button>
        <span class="mono">${f.page} / ${pages}</span>
        <button class="btn btn-sm" ${f.page >= pages ? 'disabled' : ''} onclick="PG.afFilter.page++;pageAllFindings()">下一页 ›</button>
      </div>`);
  } catch (err) { pageError(err); }
}

// ==================== 7.5 问题族 #/families ====================
// 族视图：跨版本共性优先（后端已按 is_cross_version DESC 排序），成员可跳问题详情。
async function pageFamilies() {
  const _s = PG._seq;
  setNav('families'); setCrumb('问题族');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const libs = await api('/api/libraries');
    PG.famLib = PG.famLib ?? '';
    PG.famType = PG.famType ?? '';
    // 默认全部库：并发拉取各库族列表，按库分组展示（库内共性优先；全部视图按库名排序）
    let fams = [];
    if (PG.famLib) {
      fams = await api(`/api/libraries/${PG.famLib}/families`);
    } else {
      const per = await Promise.all(libs.filter((l) => !PG.famType || l.project_type === PG.famType).map(async (l) => {
        try { return (await api(`/api/libraries/${l.id}/families`)).map((f) => ({ ...f, library_name: l.name })); }
        catch { return []; }
      }));
      fams = per.flat();
    }
    if (PG.famQ) {
      const q = PG.famQ.trim().toLowerCase();
      fams = fams.filter((f) =>
        (f.title + (f.library_name || '') + (f.note || '') + (f.finding_keys || []).join(' ')).toLowerCase().includes(q));
    }
    const cards = fams.map((f) => `
      <div class="card">
        <div class="card-h"><b>${esc(f.title)}</b>
          ${f.library_name ? `<span class="mono" style="font-weight:400">${esc(f.library_name)}</span>` : ''}
          ${f.is_cross_version ? tag('t-purple', '跨版本共性 ' + (f.cross_versions || []).join('/')) : tag('t-gray', '单版本')}
          <span class="mono">${f.finding_count} 条</span>
          ${f.note ? `<span class="mono" style="font-weight:400">${esc(f.note)}</span>` : ''}
          <div class="spacer"></div>
          ${canDev() ? `<button class="btn btn-sm" onclick="openAddMember('${f.id}','${f.library_id}')">添加成员</button>
          <button class="btn btn-sm" onclick="editFamily('${f.id}','${esc(f.title)}','${esc(f.note || '')}')">改名</button>
          <button class="btn btn-sm" onclick="delFamily('${f.id}','${esc(f.title)}')">删族</button>` : ''}
        </div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>编号</th><th>标题</th><th>批次</th><th>综合状态</th><th></th></tr>
          ${(f.members || []).map((m) => `<tr>
            <td class="mono link" style="white-space:nowrap" onclick="go('#/issue/${m.id}')">${esc(m.finding_key)}</td>
            <td>${esc(m.title)}</td>
            <td class="mono">${esc(m.batch_label)}</td>
            <td>${statusTag(m.derived_status)}</td>
            <td>${canDev() ? `<button class="btn btn-sm" onclick="detachMember('${f.id}','${m.id}','${esc(m.finding_key)}')">摘出</button>` : ''}</td>
          </tr>`).join('') || emptyRow(5)}
        </table>
        </div>
      </div>`).join('');
    renderIntoS(_s, `
      <div class="hint blue">同一问题跨批次/跨版本再现归为一族，族内确认状态独立、共性上下文共享。<b>跨版本共性族优先修复</b>（按覆盖版本数排序）。成员确认在各批次内独立进行。</div>
      <div class="filter-bar">
        ${pickHTML('famLib', libs.map((l) => ({ id: l.id, name: l.name })), PG.famLib, '库：全部', (id) => { PG.famLib = id; pageFamilies(); })}
        <select style="width:auto" onchange="PG.famType=this.value;pageFamilies()">${libTypeOpts(PG.famType)}</select>
        <input type="text" placeholder="搜索族标题 / 编号" style="width:200px" value="${esc(PG.famQ || '')}"
          oninput="PG.famQ=this.value;pageFamilies();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
        <button class="btn btn-sm" onclick="PG.famLib='';PG.famType='';PG.famQ='';pageFamilies()">清空</button>
        <span class="mono">${fams.length} 个族</span>
        <div class="spacer"></div>
        ${canDev() && PG.famLib ? '<button class="btn btn-sm btn-pri" id="aiMergeBtn" onclick="aiMergeFamilies()">AI 归族（本库）</button>' : ''}
      </div>
      ${cards || '<div class="card"><div class="empty">该库暂无问题族（可在问题详情页「挂入问题族」创建，或等规则自动归族）</div></div>'}`);
  } catch (err) { pageError(err); }
}
function editFamily(id, title, note) {
  openModal(`
    <div class="modal-h"><b>修改问题族</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>族标题</label><input type="text" id="ef_title" value="${title}"></div>
      <div class="f-row"><label>备注</label><input type="text" id="ef_note" value="${note}"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitEditFamily('${id}')">保存</button></div>`);
}
async function submitEditFamily(id) {
  try {
    await apiPut(`/api/families/${id}`, {
      title: document.getElementById('ef_title').value.trim(),
      note: document.getElementById('ef_note').value.trim(),
    });
    closeModal(); pageFamilies();
  } catch (err) { alert(err.message); }
}
// 摘出成员（族内移除，不删问题）
async function detachMember(famId, findingId, key) {
  if (!confirm(`把 ${key} 摘出该族？（问题本身保留，仅解除族归属）`)) return;
  try {
    await apiDel(`/api/families/${famId}/findings/${findingId}`);
    pageFamilies();
  } catch (err) { alert(err.message); }
}
// 添加成员：本库未挂族问题列表（可搜索）
async function openAddMember(famId, libraryId) {
  try {
    const libId = libraryId || PG.famLib;
    const fams = await api(`/api/libraries/${libId}/families`);
    const assigned = new Set(fams.flatMap((f) => (f.members || []).map((m) => m.id)));
    // 库内全部批次的问题（经 link-candidates 的白盒清单即是未闭环全集）
    const cand = await api(`/api/libraries/${libId}/link-candidates`);
    const list = (cand.whitebox_finding || []).filter((c) => !assigned.has(c.id));
    PG.addMemberFam = famId;
    openModal(`
      <div class="modal-h"><b>添加成员到族</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
      <div class="modal-b">
        <div class="f-row"><input type="text" id="am_q" placeholder="搜索编号/标题" oninput="renderAddMember(this.value)"></div>
        <div id="am_list"></div>
      </div>`);
    PG.amList = list;
    renderAddMember('');
  } catch (err) { alert(err.message); }
}
function renderAddMember(q) {
  const list = (PG.amList || []).filter((c) => !q || (c.key + c.title).toLowerCase().includes(q.toLowerCase()));
  document.getElementById('am_list').innerHTML = list.length
    ? list.slice(0, 50).map((c) => `<label class="ms-item" style="display:flex">
        <span class="k">${esc(c.key)}</span><span class="t" style="flex:1">${esc(c.title)}</span>
        <button class="btn btn-sm" onclick="attachMember('${c.id}',this)">挂入</button></label>`).join('')
    : '<div class="empty">本库没有可挂入的未挂族问题</div>';
}
async function attachMember(findingId, btn) {
  try {
    btn.disabled = true;
    await apiPut(`/api/families/${PG.addMemberFam}/findings`, { finding_id: findingId });
    closeModal(); pageFamilies();
  } catch (err) { btn.disabled = false; alert(err.message); }
}
// AI 归族（当前筛选库）：AI 分析未挂族问题并自动挂/建族
async function aiMergeFamilies() {
  const btn = document.getElementById('aiMergeBtn');
  const setBtn = (t, d) => { if (btn) { btn.textContent = t; btn.disabled = !!d; } };
  try {
    setBtn('AI 归族中（约 1-2 分钟）…', true);
    const r = await apiPost(`/api/libraries/${PG.famLib}/families/ai-merge`);
    alert(`AI 归族完成：挂入 ${r.attached} 条，新建 ${r.created} 个族${(r.skipped || []).length ? '；跳过 ' + r.skipped.length + ' 条' : ''}`);
    pageFamilies();
  } catch (err) {
    setBtn('AI 归族（本库）', false);
    alert(err.message);
  }
}
async function delFamily(id, title) {
  if (!confirm(`删除问题族「${title}」？族内问题会自动摘除（问题本身不删）。`)) return;
  try {
    await apiDel(`/api/families/${id}`);
    pageFamilies();
  } catch (err) { alert(err.message); }
}

// ==================== 8. 验证测试集 #/testsuites ====================
PG.tsBatch = PG.tsBatch || '';
async function allBatches() {
  // 全部批次：库列表 → 每库批次汇总
  const libs = await api('/api/libraries');
  const per = await Promise.all(libs.map((l) => api(`/api/libraries/${l.id}/batches`)));
  const out = [];
  libs.forEach((l, i) => per[i].forEach((b) => out.push({ ...b, library_name: l.name, library_type: l.project_type })));
  return out;
}
async function pageTestSuites() {
  const _s = PG._seq;
  setNav('testsuites'); setCrumb('验证测试集');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const batches = await allBatches();
    // 各批次测试集条数（批量接口，一次请求）
    const counts = await api('/api/test-suites/counts').catch(() => ({}));
    PG.tsType = PG.tsType ?? '';
    const viewBatches = batches.filter((b) => !PG.tsType || b.library_type === PG.tsType);
    if (!PG.tsBatch || !viewBatches.some((b) => b.id === PG.tsBatch)) {
      const withData = viewBatches.find((b) => counts[b.id] > 0);
      PG.tsBatch = withData ? withData.id : (viewBatches[0] && viewBatches[0].id);
    }
    const suites = PG.tsBatch ? await api(`/api/batches/${PG.tsBatch}/test-suites`) : [];
    try { PG.tsLib = (await api(`/api/batches/${PG.tsBatch}`)).library_id; } catch {}
    PG.suiteCases = suites.flatMap((s) => s.cases || []);
    const tf = PG.tsFilter || (PG.tsFilter = { result: '', q: '' });
    const filtering = !!(tf.result || tf.q);
    const matchCase = (c) => {
      if (tf.result && (c.test_result || '待测试') !== tf.result && (c.dev_result || '待测试') !== tf.result) return false;
      if (tf.q) {
        const q = tf.q.toLowerCase();
        if (!(`${c.case_key} ${c.title || ''} ${c.path || ''}`.toLowerCase().includes(q))) return false;
      }
      return true;
    };
    const viewSuites = suites
      .map((s) => ({ ...s, cases: (s.cases || []).filter(matchCase) }))
      .filter((s) => s.cases.length > 0 || !filtering);
    const cards = viewSuites.map((s) => `
      <div class="card">
        <div class="card-h"><b>${esc(s.path)}</b>
          <span class="mono">@ ${sha8(s.commit_sha)} · 解析于 ${fmtTime(s.parsed_at)}</span></div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>用例</th><th>标题</th><th>关联（开发声明）</th><th>开发自验</th><th>测试验证</th><th>备注</th></tr>
          ${(s.cases || []).map((c) => {
            let rel = [], unmatched = [], steps = [], expected = '';
            try { rel = JSON.parse(c.related || '[]'); } catch {}
            try {
              const raw = JSON.parse(c.raw || '{}');
              unmatched = raw.unmatched_related || [];
              steps = raw.steps || [];
              expected = raw.expected_result || '';
            } catch {}
            return `<tr id="sc_${c.id}">
              <td class="mono">${esc(c.case_key)}</td>
              <td>${esc(c.title)}
                ${steps.length ? `<div style="font-size:12px;color:var(--sub)">${steps.map((st, i) => `${i + 1}. ${esc(st.action || st.checkpoint || '')}`).join('<br>')}</div>` : ''}
                ${expected ? `<div style="font-size:12px;color:var(--sub)">预期：${esc(expected)}</div>` : ''}</td>
              <td class="mono">${rel.map((k) => `<span class="link" onclick="jumpRelated('${esc(k)}')">${esc(k)}</span>`).join(' · ') || '—'}
                ${unmatched.length ? `<div>${tag('t-warn', '未匹配: ' + unmatched.join(' · '))}</div>` : ''}</td>
              <td>${ccSuiteCell(c, 'dev')}</td>
              <td>${ccSuiteCell(c, 'test')}</td>
              <td class="mono">${esc(c.test_note || c.dev_note || '—')}</td>
            </tr>`;
          }).join('') || emptyRow(6)}
        </table>
        </div>
      </div>`).join('');
    renderIntoS(_s, `
      <div class="hint blue">开发在私仓扫描分支提交 <b>fix_verify/test-cases.json</b>（平台提供模板下载），平台拉取解析后在此逐条点验证结果。</div>
      <div class="filter-bar">
        ${batches.length
          ? pickHTML('tsBatch', viewBatches.map((b) => ({ id: b.id, name: `${b.library_name} · ${b.branch_name}（${counts[b.id] || 0} 条）` })), PG.tsBatch, '', (id) => { PG.tsBatch = id; pageTestSuites(); })
          : '<span class="mono">暂无批次</span>'}
        <select style="width:auto" onchange="PG.tsType=this.value;pageTestSuites()">${libTypeOpts(PG.tsType)}</select>
        <select onchange="PG.tsFilter.result=this.value;pageTestSuites()">
          <option value="">验证结果：全部</option>
          ${['通过', '不通过', '待测试'].map((o) => `<option ${o === (PG.tsFilter?.result || '') ? 'selected' : ''}>${o}</option>`).join('')}
        </select>
        <input type="text" id="tsSearch" placeholder="搜索用例 / 标题" style="width:200px" value="${esc(PG.tsFilter?.q || '')}"
          oninput="PG.tsFilter.q=this.value;pageTestSuites();const n=document.getElementById('tsSearch');if(n){n.focus();n.setSelectionRange(n.value.length,n.value.length)}">
        <button class="btn btn-sm" onclick="PG.tsType='';PG.tsFilter={result:'',q:''};pageTestSuites()">清空</button>
        <div class="spacer"></div>
        <button class="btn btn-sm" onclick="location='/api/test-suites/template'">下载模板</button>
      </div>
      ${cards || `<div class="card"><div class="empty">${filtering ? '无匹配用例（可清空筛选条件）' : '该批次暂无验证测试集'}</div></div>`}`);
  } catch (err) { pageError(err); }
}

// ==================== 9. 目标库 PR #/prs ====================
async function pagePRs() {
  const _s = PG._seq;
  setNav('prs'); setCrumb('目标库 PR');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [prs, libs] = await Promise.all([api('/api/upstream-prs'), api('/api/libraries')]);
    PG.prs = prs;
    const lt = libTypeMap(libs);
    const filtered = prs.filter((p) =>
      (!PG.prLib || p.library_id === PG.prLib) &&
      (!PG.prType || lt[p.library_id] === PG.prType) &&
      (!PG.prStatus || p.status === PG.prStatus) &&
      (!PG.prResult || (p.upstream_test_result || '待定') === PG.prResult) &&
      (!PG.prBranch || (p.target_branch || '').toLowerCase().includes(PG.prBranch.toLowerCase())) &&
      (!PG.prQ || (p.pr_title + p.pr_url + (p.pr_author || '')).toLowerCase().includes(PG.prQ.toLowerCase())));
    const rows = filtered.map((p) => `<tr>
      <td><b>${esc(p.pr_title || p.pr_url)}</b><div class="mono">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(p.pr_url.replace(/^https?:\/\//, ''))}</a>` : esc(p.pr_url)}</div></td>
      <td>${esc(p.pr_author || '—')}</td>
      <td>${esc(p.library_name)}<div class="mono">${esc(p.target_branch || '')}</div></td>
      <td class="mono">${p.fix_group_id
        ? `<span class="link" onclick="go('#/fixgroup/${p.fix_group_id}')">${esc(p.fix_group_title || p.fix_group_id.slice(0, 8))}</span>` : '—'}</td>
      <td>${prStatusTag(p.status)}</td>
      <td>${upstreamResultTag(p.upstream_test_result)}${p.upstream_test_note ? `<div style="font-size:12px;color:var(--sub)" title="${esc(p.upstream_test_note)}">${esc(p.upstream_test_note.slice(0, 30))}</div>` : ''}</td>
      <td style="white-space:nowrap"><button class="btn btn-sm" onclick="openPRUpdate('${p.id}')">更新</button>
        ${canDev() ? `<button class="btn btn-sm" onclick="delPR('${p.id}')">删</button>` : ''}</td>
    </tr>`).join('');
    renderIntoS(_s, `
      <div class="filter-bar">
        ${pickHTML('prLib', libs.map((l) => ({ id: l.id, name: l.name })), PG.prLib, '库：全部', (id) => { PG.prLib = id; pagePRs(); })}
        <select style="width:auto" onchange="PG.prType=this.value;pagePRs()">${libTypeOpts(PG.prType || '')}</select>
        <select onchange="PG.prStatus=this.value;pagePRs()">
          <option value="">状态：全部</option>
          ${['评审中', '已合入', '被拒', '已关闭'].map((x) => `<option ${x === PG.prStatus ? 'selected' : ''}>${x}</option>`).join('')}
        </select>
        <select onchange="PG.prResult=this.value;pagePRs()">
          <option value="">原库测试：全部</option>
          ${['待定', '通过', '不通过', '无结果'].map((x) => `<option ${x === PG.prResult ? 'selected' : ''}>${x}</option>`).join('')}
        </select>
        <input type="text" placeholder="目标分支" style="width:130px" value="${esc(PG.prBranch || '')}"
          oninput="PG.prBranch=this.value;pagePRs();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
        <input type="text" placeholder="搜索标题 / 链接 / 作者" style="width:200px" value="${esc(PG.prQ || '')}"
          oninput="PG.prQ=this.value;pagePRs();const n=this;n.focus();n.setSelectionRange(n.value.length,n.value.length)">
        <button class="btn btn-sm" onclick="PG.prLib='';PG.prType='';PG.prStatus='';PG.prResult='';PG.prBranch='';PG.prQ='';pagePRs()">清空</button>
      </div>
      <div class="card">
        <div class="card-h"><b>目标库 PR（人工录入 + 白名单自动拉取）<span class="mono" style="font-weight:400"> ${filtered.length} 条</span></b><div class="spacer"></div>
          ${canDev() ? '<button class="btn btn-sm btn-pri" onclick="openAddPR()">+ 录入 PR</button>' : ''}
        </div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>PR</th><th>作者</th><th>库 / 目标分支</th><th>关联修复组</th><th>状态</th><th>原库测试结果</th><th></th></tr>
          ${rows || emptyRow(7)}
        </table>
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">状态改为「被拒」或原库测试「不通过」时，关联修复组自动重开为修复中。</div>
        </div>
      </div>`);
  } catch (err) { pageError(err); }
}
async function openAddPR() {
  const libs = await api('/api/libraries');
  openModal(`
    <div class="modal-h"><b>录入目标库 PR</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label><b>*</b> PR 链接</label><input type="text" id="pr_url" placeholder="https://gitcode.com/EXAMPLE-RN/.../pulls/24"></div>
      <div class="f-row"><label>PR 标题</label><input type="text" id="pr_title"></div>
      <div class="f-row"><label>目标分支</label><input type="text" id="pr_branch" placeholder="br_rnoh0.72"></div>
      <div class="f-row"><label><b>*</b> 所属库</label>
        <input type="hidden" id="pr_lib">
        ${pickHTML('prLibPick', libs.map((l) => ({ id: l.id, name: l.name })), '', '', (id) => { document.getElementById('pr_lib').value = id; loadPRGroups(); })}</div>
      <div class="f-row"><label>关联修复组</label>
        <input type="hidden" id="pr_group">
        ${pickHTML('prGrpPick', [], '', '不关联', (id) => { document.getElementById('pr_group').value = id; })}</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAddPR()">保存</button></div>`);
}
async function loadPRGroups() {
  const libId = document.getElementById('pr_lib').value;
  if (!libId) { pickSetItems('prGrpPick', [], ''); return; }
  const groups = await api(`/api/fix-groups?library_id=${libId}`);
  pickSetItems('prGrpPick', groups.map((g) => ({ id: g.id, name: `${g.title}（${g.status}）` })), '');
}
async function submitAddPR() {
  const v = (id) => document.getElementById(id).value.trim();
  try {
    await apiPost('/api/upstream-prs', {
      pr_url: v('pr_url'), pr_title: v('pr_title'), target_branch: v('pr_branch'),
      library_id: v('pr_lib'), fix_group_id: v('pr_group'),
    });
    closeModal();
    pagePRs();
  } catch (err) { alert(err.message); }
}
// 更新 PR：状态（dev/admin）+ 原库测试结果与说明（三角色）+ 关联修复组（dev/admin，可补挂/改挂）
async function openPRUpdate(id) {
  const p = PG.prs.find((x) => x.id === id);
  if (!p) return;
  let groupItems = null;
  if (canDev()) {
    try {
      const groups = await api(`/api/fix-groups?library_id=${p.library_id}`);
      groupItems = groups.map((g) => ({ id: g.id, name: `${g.title}（${g.status}）` }));
    } catch { groupItems = []; }
  }
  openModal(`
    <div class="modal-h"><b>更新 PR — ${esc(p.pr_title || p.pr_url)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      ${canDev() ? `<div class="f-row"><label>状态（dev/admin）</label>
        <select id="pu_status">${['评审中', '已合入', '被拒', '已关闭'].map((s) => `<option ${s === p.status ? 'selected' : ''}>${s}</option>`).join('')}</select></div>
      <div class="f-row"><label>关联修复组（可补挂/改挂）</label>
        <input type="hidden" id="pu_group" value="${esc(p.fix_group_id || '')}">
        ${pickHTML('puGrpPick', groupItems || [], p.fix_group_id || '', '不关联', (gid) => { document.getElementById('pu_group').value = gid; })}</div>` : ''}
      <div class="f-row"><label>原库测试结果</label>
        <select id="pu_result">${['待定', '通过', '不通过', '无结果'].map((s) => `<option ${s === (p.upstream_test_result || '待定') ? 'selected' : ''}>${s}</option>`).join('')}</select></div>
      <div class="f-row"><label>说明</label><textarea id="pu_note">${esc(p.upstream_test_note || '')}</textarea></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitPRUpdate('${p.id}')">保存</button></div>`);
}
async function delPR(id) {
  if (!confirm('删除这条 PR 记录？（仅删平台记录，不影响 GitCode 上的 PR）')) return;
  try {
    await apiDel(`/api/upstream-prs/${id}`);
    pagePRs();
  } catch (err) { alert(err.message); }
}
async function submitPRUpdate(id) {
  const body = {
    upstream_test_result: document.getElementById('pu_result').value,
    upstream_test_note: document.getElementById('pu_note').value,
  };
  if (canDev()) {
    body.status = document.getElementById('pu_status').value;
    body.fix_group_id = document.getElementById('pu_group').value;
  }
  try {
    await apiPut(`/api/upstream-prs/${id}`, body);
    closeModal();
    pagePRs();
  } catch (err) { alert(err.message); }
}

// ==================== 10. 数据统计 #/stats ====================
// 成员产出卡（按人聚合归因列）
async function loadMemberStats() {
  try {
    const d = await api('/api/stats/members');
    const el = document.getElementById('memberStats');
    if (!el) return;
    const rows = Object.values(d)
      .sort((a, b) => (b.findings_dev + b.findings_test + b.cases_dev + b.cases_test) - (a.findings_dev + a.findings_test + a.cases_dev + a.cases_test))
      .map((m) => `<tr>
        <td><b>${esc(m.username)}</b></td>
        <td>${m.findings_dev || '—'}</td><td>${m.findings_test || '—'}</td>
        <td>${m.cases_dev || '—'}</td><td>${m.cases_test || '—'}</td>
        <td>${m.suite_dev || '—'}</td><td>${m.suite_test || '—'}</td>
        <td>${m.groups_confirmed || '—'}</td><td>${m.prs_submitted || '—'}</td></tr>`).join('');
    el.innerHTML = `<table>
      <tr><th>成员</th><th>确认问题(开)</th><th>确认问题(测)</th><th>执行用例(开)</th><th>执行用例(测)</th><th>自验测试集</th><th>验证测试集</th><th>确认修复组</th><th>录入 PR</th></tr>
      ${rows || emptyRow(9)}
    </table>`;
  } catch {}
}
function funRow(lbl, n, total, color) {
  const pct = total ? Math.round((n / total) * 100) : 0;
  return `<div class="fun-row"><span class="fun-lbl">${lbl}</span>
    <div class="fun-bar" style="width:${Math.max(pct, 4)}%${color ? ';background:' + color : ''}">${n}</div>
    <span class="fun-pct">${pct}%</span></div>`;
}
async function pageStats() {
  const _s = PG._seq;
  setNav('stats'); setCrumb('数据统计');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const f = await api('/api/stats/funnel');
    loadMemberStats();
    const w = f.whitebox, bb = f.blackbox, gb = f.graybox;
    const green = 'linear-gradient(90deg,var(--ok),#4ade80)';
    const purple = 'linear-gradient(90deg,var(--purple),#a78bfa)';
    const red = 'linear-gradient(90deg,var(--bad),#f87171)';
    const matrixRows = (f.matrix || []).map((m) => `<tr>
      <td>${esc(m.library)}</td><td class="mono">${esc(m.batch_label)}</td>
      <td>${m.found}</td><td>${m.valid}</td><td>${m.fix_done}</td><td>${m.verified}</td>
      <td>${m.pr_submitted} / ${m.merged}</td><td>${m.upstream_passed}</td>
      <td class="mono">${m.case_dev_pass}/${m.case_total} · ${m.case_test_pass}/${m.case_total}</td>
    </tr>`).join('');
    renderIntoS(_s, `
      <div class="hint blue" style="display:flex;align-items:center">过程漏斗：扫描 → 确认 → 修复 → 验证 → 合入，白盒 / 黑盒 / 灰盒三线分列，纵览各阶段流转与流失。
        <div class="spacer"></div>
        <a class="btn btn-sm" href="/api/export/whitebox.xlsx">导出白盒全量</a>
        <a class="btn btn-sm" href="/api/export/blackbox.xlsx" style="margin-left:8px">导出黑盒全量</a></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:16px;align-items:start">
        <div class="card" style="grid-column:1/3"><div class="card-h"><b>白盒问题漏斗</b><span class="mono">全部库合计</span></div><div class="card-b">
          ${funRow('扫描发现', w.total, w.total)}
          ${funRow('开发确认有效', w.dev_valid, w.total)}
          ${funRow('测试确认有效', w.test_valid, w.total)}
          ${funRow('任一方有效', w.any_valid, w.total)}
          ${funRow('挂修复组', w.linked, w.total)}
          ${funRow('修复完成', w.fix_done, w.total)}
          ${funRow('验证通过', w.verified, w.total, green)}
          ${funRow('PR 已提交', w.pr_submitted, w.total, purple)}
          ${funRow('已合入', w.merged, w.total, purple)}
          ${funRow('原库测试通过', w.upstream_passed, w.total, 'var(--ok)')}
        </div></div>
        <div class="card"><div class="card-h"><b>黑盒用例漏斗</b><span class="mono">${bb.total} 用例</span></div><div class="card-b">
          ${funRow('生成用例', bb.total, bb.total)}
          ${funRow('编译成功', bb.compile_ok, bb.total)}
          ${funRow('开发通过', bb.dev_pass, bb.total)}
          ${funRow('测试通过', bb.test_pass, bb.total)}
          ${funRow('关联问题', bb.linked_issue, bb.total, red)}
          ${funRow('随修复闭环', bb.closed, bb.total, 'var(--ok)')}
        </div></div>
        <div class="card"><div class="card-h"><b>灰盒用例漏斗</b><span class="mono">${gb.total} 用例</span></div><div class="card-b">
          ${funRow('生成用例', gb.total, gb.total)}
          ${funRow('编译通过', gb.compile_ok, gb.total)}
          ${funRow('开发通过', gb.dev_pass, gb.total)}
          ${funRow('测试通过', gb.test_pass, gb.total)}
          ${funRow('关联问题', gb.linked_issue, gb.total, red)}
          ${funRow('随修复闭环', gb.closed, gb.total, 'var(--ok)')}
        </div></div>
      </div>
      <div class="card" style="grid-column:1/3"><div class="card-h"><b>成员产出</b><span class="mono">双角色确认/执行/验证/录入归因</span></div><div class="card-b" style="padding:0" id="memberStats"><div class="empty">加载中…</div></div></div>
      <div class="card"><div class="card-h"><b>按库过程矩阵</b><span class="mono">发现 → 确认 → 修复 → 验证 → 合入 → 原库通过</span></div><div class="card-b" style="padding:0">
      <table>
        <tr><th>库</th><th>批次</th><th>发现</th><th>任一方有效</th><th>修复完成</th><th>验证通过</th><th>PR/合入</th><th>原库通过</th><th>用例通过(开/测)</th></tr>
        ${matrixRows || emptyRow(9)}
      </table>
      </div></div>`);
  } catch (err) { pageError(err); }
}

// ==================== 11. admin #/admin（同步 + 登记批次 + 注册库） ====================
function syncStatusTag(s, err) {
  if (s === 'ok') return tag('t-ok', '正常');
  if (s === 'failed') return tag('t-bad', '失败');
  if (s === 'running' || s === 'syncing') return tag('t-pri', '同步中');
  return tag('t-gray', s || '待同步');
}
async function pageAdmin() {
  const _s = PG._seq;
  setNav('admin'); setCrumb('库与批次 · 同步');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const st = await api('/api/sync/status');
    const [batches, groups, libs] = await Promise.all([allBatches(), api('/api/fix-groups'), api('/api/libraries')]);
    const precheckFailed = groups.filter((g) => g.ai_precheck_status === 'failed');
    PG.adminBatches = batches;
    // 库管理表格筛选（类型 + 关键字）
    const alf = PG.admLibFilter || (PG.admLibFilter = { type: '', q: '' });
    const viewLibs = libs.filter((l) =>
      (!alf.type || l.project_type === alf.type) &&
      (!alf.q || (l.name + ' ' + (l.private_repo_url || '') + ' ' + (l.dev_owner || '') + ' ' + (l.test_owner || '')).toLowerCase().includes(alf.q.toLowerCase())));
    const rows = batches.map((b) => `<tr>
      <td class="link" onclick="go('#/batch/${b.id}')">${esc(b.library_name)}</td>
      <td class="mono">${esc(b.branch_name)}</td>
      <td class="mono">${fmtTime(b.last_synced_at)}</td>
      <td>${syncStatusTag(b.sync_status)}</td>
      <td class="mono" style="max-width:300px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(b.sync_error || '')}">${esc(b.sync_error || '—')}</td>
      <td style="white-space:nowrap">
        <button class="btn btn-sm" onclick="openEditBatch('${b.id}')">编辑</button>
        <button class="btn btn-sm" onclick="delBatch('${b.id}','${esc(b.branch_name)}')">删除</button>
        ${b.sync_status === 'failed' ? `<button class="btn btn-sm" onclick="resetBaseline('${b.id}')">重置基线</button>` : ''}</td>
    </tr>`).join('');
    renderIntoS(_s, `
      <div class="card">
        <div class="card-h"><b>同步状态</b>
          <span class="mono">${st.running ? '同步中…' : '空闲'} · 间隔 ${esc(st.interval || '')} · 上次 ${fmtTime(st.last_run_at)}</span>
          <div class="spacer"></div>
          <button class="btn btn-sm btn-pri" onclick="runSync()">立即同步</button>
        </div>
        <div class="card-b">
          ${st.last_error ? errHint('上次同步错误：' + st.last_error) : ''}
          ${precheckFailed.length ? `<div class="hint" style="display:flex;align-items:center">⚠ AI 预审 ${precheckFailed.length} 组失败（${precheckFailed.map((g) => esc(g.title)).join('、')}）：可批量重试或逐组在详情页重试。
            <div class="spacer"></div><button class="btn btn-sm btn-pri" onclick="retryAllPrecheck()">重试全部失败预审</button></div>` : ''}
          <table>
            <tr><th>库 / 批次</th><th>分支</th><th>上次同步</th><th>状态</th><th>错误</th><th></th></tr>
            ${rows || emptyRow(6)}
          </table>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>库管理</b>
          <select style="width:auto" onchange="PG.admLibFilter.type=this.value;pageAdmin()">${libTypeOpts(alf.type)}</select>
          <input type="text" id="admLibQ" placeholder="搜索库名/地址/负责人" style="width:180px" value="${esc(alf.q)}"
            oninput="PG.admLibFilter.q=this.value;pageAdmin();const n=document.getElementById('admLibQ');if(n){n.focus();n.setSelectionRange(n.value.length,n.value.length)}">
          <button class="btn btn-sm" onclick="PG.admLibFilter={type:'',q:''};pageAdmin()">清空</button>
          <div class="spacer"></div>
          <button class="btn btn-sm" onclick="openAddLib()">+ 注册库</button></div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>库</th><th>类型</th><th>开发/测试</th><th>批次</th><th></th></tr>
          ${viewLibs.map((l) => `<tr>
            <td><b>${esc(l.name)}</b><div class="mono" style="font-size:11px">${esc((l.private_repo_url || '').replace(/^https?:\/\//, ''))}</div></td>
            <td>${l.project_type ? tag('t-pri', l.project_type.toUpperCase()) : '—'}</td>
            <td>${esc(l.dev_owner || '—')} / ${esc(l.test_owner || '—')}</td>
            <td class="mono">${l.batch_count}</td>
            <td style="white-space:nowrap">
              <button class="btn btn-sm" onclick="openEditLib('${l.id}')">编辑</button>
              <button class="btn btn-sm" onclick="delLib('${l.id}','${esc(l.name)}')">删除</button></td>
          </tr>`).join('') || emptyRow(5)}
        </table>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>登记扫描批次</b></div>
        <div class="card-b">
          <div class="f-row"><label>所属库</label>
            <input type="hidden" id="nb_lib">
            ${pickHTML('nbLib', libs.map((l) => ({ id: l.id, name: l.name })), '', '', (id) => { document.getElementById('nb_lib').value = id; })}</div>
          <div class="f-row"><label>私仓分支名（如 br_rnoh0.72_0829）</label><input type="text" id="nb_branch" placeholder="br_rnoh0.72_0829"></div>
          <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
            <div class="f-row"><label>框架版本（人工标注）</label><select id="nb_ver"><option>0.72</option><option>0.77</option><option>0.82</option></select></div>
            <div class="f-row"><label>批次日期（人工标注）</label><input type="text" id="nb_date" placeholder="0829"></div>
          </div>
          <button class="btn btn-pri" onclick="submitAddBatch()">登记并首次同步</button>
        </div>
      </div>
      <div id="adminExtras"></div>`);
    adminExtras();
  } catch (err) { pageError(err); }
}
// 库编辑弹窗（复用注册表单字段，预填）
async function openEditLib(id) {
  const l = await api(`/api/libraries/${id}`);
  openModal(`
    <div class="modal-h"><b>编辑库 — ${esc(l.name)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>库名</label><input type="text" id="el_name" value="${esc(l.name)}"></div>
      <div class="f-row"><label>扫描仓（私仓）地址</label><input type="text" id="el_private" value="${esc(l.private_repo_url)}"></div>
      <div class="f-row"><label>目标仓地址</label><input type="text" id="el_upstream" value="${esc(l.upstream_repo_url)}"></div>
      <div style="display:grid;grid-template-columns:1fr 1fr 1fr;gap:12px">
        <div class="f-row"><label>类型</label><select id="el_type">${['rn','flutter','sdk'].map((t) => `<option value="${t}" ${t === l.project_type ? 'selected' : ''}>${t}</option>`).join('')}</select></div>
        <div class="f-row"><label>开发负责人</label><input type="text" id="el_dev" value="${esc(l.dev_owner || '')}"></div>
        <div class="f-row"><label>测试负责人</label><input type="text" id="el_test" value="${esc(l.test_owner || '')}"></div>
      </div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitEditLib('${id}')">保存</button></div>`);
}
async function submitEditLib(id) {
  const v = (x) => document.getElementById(x).value.trim();
  try {
    await apiPut(`/api/libraries/${id}`, {
      name: v('el_name'), private_repo_url: v('el_private'), upstream_repo_url: v('el_upstream'),
      project_type: document.getElementById('el_type').value, dev_owner: v('el_dev'), test_owner: v('el_test'),
    });
    closeModal(); pageAdmin();
  } catch (err) { alert(err.message); }
}
async function delLib(id, name) {
  if (!confirm(`删除库「${name}」？将级联软删其全部批次、四类条目、测试集、修复组、问题族与 PR（mirror 目录同步删除）。此操作不可恢复！`)) return;
  try {
    await apiDel(`/api/libraries/${id}`);
    pageAdmin();
  } catch (err) { alert(err.message); }
}
// 批次编辑弹窗（改分支名/版本/日期/基础分支）
async function openEditBatch(id) {
  const b = await api(`/api/batches/${id}`);
  openModal(`
    <div class="modal-h"><b>编辑批次 — ${esc(b.branch_name)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>扫描分支名</label><input type="text" id="eb_branch" value="${esc(b.branch_name)}"></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
        <div class="f-row"><label>框架版本</label><select id="eb_ver">${['0.72','0.77','0.82'].map((v) => `<option ${v === b.framework_version ? 'selected' : ''}>${v}</option>`).join('')}</select></div>
        <div class="f-row"><label>批次日期</label><input type="text" id="eb_date" value="${esc(b.batch_date || '')}"></div>
      </div>
      <div class="f-row"><label>基础分支（可选）</label><input type="text" id="eb_base" value="${esc(b.base_branch || '')}"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitEditBatch('${id}')">保存</button></div>`);
}
async function submitEditBatch(id) {
  try {
    await apiPut(`/api/batches/${id}`, {
      branch_name: document.getElementById('eb_branch').value.trim(),
      framework_version: document.getElementById('eb_ver').value,
      batch_date: document.getElementById('eb_date').value.trim(),
      base_branch: document.getElementById('eb_base').value.trim(),
    });
    closeModal(); pageAdmin();
  } catch (err) { alert(err.message); }
}
async function delBatch(id, branch) {
  if (!confirm(`删除批次「${branch}」？将级联软删该批次的四类条目、测试集与修复 commit（不可恢复）。`)) return;
  try {
    await apiDel(`/api/batches/${id}`);
    pageAdmin();
  } catch (err) { alert(err.message); }
}
async function resetBaseline(bid) {
  if (!confirm('清空该批次的产物基线与 head，下次同步重新定位？（force push 后修复）')) return;
  try {
    await apiPost(`/api/batches/${bid}/reset-baseline`);
    await apiPost('/api/sync/run');
    pageAdmin();
  } catch (err) { alert(err.message); }
}
// 审计/备份卡数据加载（admin 页底部两块）
async function adminExtras() {
  try {
    const [logs, bks] = await Promise.all([api('/api/admin/audit-log?limit=50'), api('/api/admin/backups')]);
    const el = document.getElementById('adminExtras');
    if (!el) return;
    el.innerHTML = `
      <div class="card">
        <div class="card-h"><b>备份</b><div class="spacer"></div>
          <button class="btn btn-sm" onclick="runBackupNow()">立即备份</button></div>
        <div class="card-b" style="padding:0"><table>
          <tr><th>文件</th><th>大小</th><th>时间</th><th></th></tr>
          ${(bks || []).slice(0, 10).map((k) => `<tr><td class="mono">${esc(k.name)}</td><td class="mono">${k.size ? (k.size / 1048576).toFixed(1) + ' MB' : '—'}</td>
            <td class="mono">${fmtTime(k.created_at || k.time)}</td>
            <td><a class="btn btn-sm" href="/api/admin/backups/${esc(k.name)}">下载</a></td></tr>`).join('') || emptyRow(4)}
        </table></div>
      </div>
      <div class="card">
        <div class="card-h"><b>审计日志（近 50 条）</b></div>
        <div class="card-b" style="padding:0"><table>
          <tr><th>时间</th><th>账号</th><th>动作</th><th>对象</th></tr>
          ${(logs || []).map((a) => `<tr><td class="mono">${fmtTime(a.created_at)}</td><td>${esc(a.username)}</td>
            <td class="mono">${esc(a.action)}</td><td class="mono">${esc(a.entity_type)} ${esc((a.entity_id || '').slice(0, 8))}</td></tr>`).join('') || emptyRow(4)}
        </table></div>
      </div>`;
  } catch {}
}
async function runBackupNow() {
  try {
    await apiPost('/api/admin/backups');
    adminExtras();
  } catch (err) { alert(err.message); }
}
async function retryAllPrecheck() {
  const btn = document.querySelector('button[onclick="retryAllPrecheck()"]');
  const setBtn = (t, disabled) => { if (btn) { btn.textContent = t; btn.disabled = !!disabled; } };
  try {
    setBtn('触发中…', true);
    const r = await apiPost('/api/admin/precheck-retry-failed');
    if (!r.count) { setBtn('没有需要重试的组', true); return; }
    route(); // 先刷新一次，让 pending 组的「预审中」tag 显示出来
    // 轮询直到没有 pending 组，期间按钮显示剩余数；完成后自动刷新页面呈现结果
    const t = setInterval(async () => {
      try {
        const groups = await api('/api/fix-groups');
        const pending = groups.filter((g) => g.ai_precheck_status === 'pending').length;
        if (pending === 0) {
          clearInterval(t);
          route(); // 全部跑完，刷新呈现 done/failed 结果
        } else {
          setBtn(`预审中（剩 ${pending} 组）…`, true);
        }
      } catch { clearInterval(t); }
    }, 5000);
    setBtn(`预审中（共 ${r.count} 组）…`, true);
  } catch (err) {
    setBtn('重试失败，点击再试', false);
    alert(err.message);
  }
}
async function runSync() {
  try {
    await apiPost('/api/sync/run');
    pageAdmin();
    // 轮询直到同步结束再刷新一次（不再停在「同步中…」）
    const t = setInterval(async () => {
      try {
        const st = await api('/api/sync/status');
        if (!st.running) {
          clearInterval(t);
          if (location.hash === '#/admin') pageAdmin(); // 已离开 admin 页不强行拉回
        }
      } catch { clearInterval(t); }
    }, 5000);
  } catch (err) {
    alert(err.message); // 409 = 同步正在进行中
  }
}
async function submitAddBatch() {
  const v = (id) => document.getElementById(id).value.trim();
  const libId = document.getElementById('nb_lib').value;
  if (!libId) return alert('请选择库');
  try {
    const b = await apiPost(`/api/libraries/${libId}/batches`, {
      branch_name: v('nb_branch'), framework_version: document.getElementById('nb_ver').value, batch_date: v('nb_date'),
    });
    go(`#/batch/${b.id}`);
  } catch (err) { alert(err.message); }
}

// ---------- 初始化：已登录则直接进主界面 ----------
(async () => {
  try {
    me = await api('/api/auth/me');
    showMain();
  } catch {
    showLogin();
  }
})();
