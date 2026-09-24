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
// jsStr：嵌入 onclick="fn('...')" 单引号 JS 字符串的值。
// esc() 会把 ' 转成 &#39;，但浏览器解析属性时会还原回 '，导致 JS 字符串提前闭合断句（分支名/标题含 ' 或 \ 时按钮失效）。
// 这里先做 JS 层转义（\ → \\，' → \x27 转义序列，不产生字面引号），再过 esc 做 HTML 属性转义。
const jsStr = (s) => esc(String(s ?? '').replace(/\\/g, '\\\\').replace(/'/g, '\\x27'));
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
function problemTypeTag(t) { // 白盒问题类型（中文展示，与导出 Excel 口径一致）
  const cls = { crash: 't-bad', malfunction: 't-warn', case_found: 't-purple' };
  const label = { crash: '崩溃', malfunction: '功能异常', case_found: '用例发现' };
  return t ? tag(cls[t] || 't-gray', label[t] || t) : '<span class="mono">—</span>';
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
// libTagOptions：全部库标签去重（筛选候选）
function libTagOptions(libs) {
  return [...new Set((libs || []).flatMap((l) => (l.tags || '').split(',').map((t) => t.trim()).filter(Boolean)))];
}
// libHasTag：某库是否含任一勾选标签
function libHasTag(lib, sel) {
  if (!sel || !sel.length) return true;
  const have = (lib.tags || '').split(',').map((t) => t.trim());
  return sel.some((t) => have.includes(t));
}

// 库 id → project_type 映射（各列表页客户端筛选用）
function libTypeMap(libs) { const m = {}; libs.forEach((l) => { m[l.id] = l.project_type || ''; }); return m; }
// typeLibs 按库类型过滤库列表（「库类型」筛选要联动「库」选择器的选项与已选值）
function typeLibs(libs, lt, t) { return t ? libs.filter((l) => (lt[l.id] || '') === t) : libs; }

// ==================== 通用列表组件（对齐姊妹工程：列定义驱动 + 列配置 + 多选下拉 + 表头排序 + 分页器） ====================
// 列定义：{key,label,render(row),sortable?,defVisible?,always?,cls?,thStyle?,title?(row)}；rows 为空自动渲染暂无数据。
// 列配置存 localStorage（仅当前浏览器），配置页见 #/listconf。
const COLCONF_KEY = 'sf_colconf_v1';
const loadColConf = () => { try { return JSON.parse(localStorage.getItem(COLCONF_KEY)) || {}; } catch { return {}; } };
const saveColConf = (c) => { try { localStorage.setItem(COLCONF_KEY, JSON.stringify(c)); } catch {} };
function colVisible(listKey, col) { // 用户配过以配置为准，否则取列默认（defVisible 缺省 true；always 固定显示）
  if (col.always) return true;
  const l = loadColConf()[listKey];
  if (l && l.vis && l.vis[col.key] !== undefined) return !!l.vis[col.key];
  return col.defVisible !== false;
}
function listConf(c, listKey) {
  if (!c[listKey]) c[listKey] = {};
  if (!c[listKey].vis) c[listKey].vis = {};
  if (!Array.isArray(c[listKey].order)) c[listKey].order = [];
  return c[listKey];
}
function setColVisible(listKey, colKey, on) { const c = loadColConf(); listConf(c, listKey).vis[colKey] = on; saveColConf(c); }
function setColOrder(listKey, keys) { const c = loadColConf(); listConf(c, listKey).order = keys; saveColConf(c); }
// orderableInOrder：可配置列按用户保存顺序排（新增列自动追加尾部）
function orderableInOrder(listKey, columns) {
  const order = (loadColConf()[listKey] || {}).order || [];
  const orderable = columns.filter((c) => !c.always);
  const byKey = new Map(orderable.map((c) => [c.key, c]));
  const seen = new Set(); const out = [];
  order.forEach((k) => { const c = byKey.get(k); if (c && !seen.has(k)) { out.push(c); seen.add(k); } });
  orderable.forEach((c) => { if (!seen.has(c.key)) out.push(c); });
  return out;
}
// tableHTML：列定义 + 显隐/顺序 + 排序状态渲染表格；rowAttrs(row) 给 <tr> 附加属性（整行点击等）
// arrangedCols：最终列序 = 前置固定列 + 可见可配列（按配置顺序） + 后置固定列
function arrangedCols(listKey, columns) {
  const firstIdx = columns.findIndex((c) => !c.always);
  if (firstIdx < 0) return columns;
  const lead = columns.filter((c, i) => i < firstIdx && c.always);
  const trail = columns.filter((c, i) => i > firstIdx && c.always);
  const mid = orderableInOrder(listKey, columns).filter((c) => colVisible(listKey, c));
  return [...lead, ...mid, ...trail];
}
function tableHTML(listKey, columns, rows, sortState, rowAttrs) {
  const cols = arrangedCols(listKey, columns);
  const th = (c) => {
    if (!c.sortable || !sortState) return `<th style="${c.thStyle || ''}">${esc(c.label)}</th>`;
    const arrow = sortState.sort === c.key ? (sortState.desc ? ' ▾' : ' ▴') : '';
    return `<th data-sort="${c.key}" style="${c.thStyle || ''}">${esc(c.label)}${arrow}</th>`;
  };
  const body = rows.map((r) => `<tr ${rowAttrs ? rowAttrs(r) : ''}>${cols.map((c) =>
    `<td class="${c.cls || ''}"${c.title ? ` title="${esc(c.title(r))}"` : ''}>${c.render(r)}</td>`).join('')}</tr>`).join('');
  const tcls = (LISTCOLS[listKey] && LISTCOLS[listKey].tableCls) || '';
  return `<div class="tbl-wrap"><table class="${tcls}"><tr>${cols.map(th).join('')}</tr>${body || `<tr><td colspan="${Math.max(1, cols.length)}" class="empty">暂无数据</td></tr>`}</table></div>`;
}
// bindSort：表头点击切换排序（同列切升降，换列默认升序；分页列表回第 1 页）
function bindSort(box, sortState, reload) {
  box.querySelectorAll('th[data-sort]').forEach((t) => t.onclick = () => {
    const k = t.dataset.sort;
    if (sortState.sort === k) sortState.desc = !sortState.desc;
    else { sortState.sort = k; sortState.desc = false; }
    if ('page' in sortState) sortState.page = 1;
    reload();
  });
}
// ---------- 分页器（含每页条数） ----------
const PAGE_SIZES = [20, 50, 100, 200];
function pagerHTML(q, total) {
  const ps = q.page_size || 50, maxPage = Math.max(1, Math.ceil(total / ps));
  return `<div class="pager">
    <button class="btn btn-sm" ${q.page <= 1 ? 'disabled' : ''} data-pg="prev">‹ 上一页</button>
    <span class="mono">第 ${q.page} / ${maxPage} 页 · 共 ${total} 条</span>
    <button class="btn btn-sm" ${q.page >= maxPage ? 'disabled' : ''} data-pg="next">下一页 ›</button>
    <label class="mono" style="margin-left:auto">每页 <select data-pg="size" style="width:auto">${PAGE_SIZES.map((n) => `<option ${n === ps ? 'selected' : ''}>${n}</option>`).join('')}</select> 条</label>
  </div>`;
}
function bindPager(box, q, total, reload) {
  const maxPage = Math.max(1, Math.ceil(total / (q.page_size || 50)));
  box.querySelectorAll('[data-pg]').forEach((el) => {
    if (el.dataset.pg === 'prev') el.onclick = () => { if (q.page > 1) { q.page--; reload(); } };
    else if (el.dataset.pg === 'next') el.onclick = () => { if (q.page < maxPage) { q.page++; reload(); } };
    else el.onchange = () => { q.page_size = Number(el.value); q.page = 1; reload(); };
  });
}
// ---------- 多选下拉（枚举筛选；勾选不刷新页面，统一由「筛选」按钮读取 msValue） ----------
// options 元素为字符串（值=文案）或 [value, label] 对。
function msHTML(name, options, selectedArr) {
  const sel = new Set(selectedArr || []);
  const opts = (options || []).map((o) => Array.isArray(o) ? o : [o, o]);
  const body = opts.length
    ? opts.map(([v, t]) => `<label><input type="checkbox" value="${esc(v)}" ${sel.has(v) ? 'checked' : ''}>${esc(t)}</label>`).join('')
    : '<div class="mono" style="padding:6px 8px">无可选值</div>';
  return `<div class="ms" data-ms="${name}"><button type="button" class="ms-toggle">${sel.size ? `已选 ${sel.size} 项` : '全部'}</button><div class="ms-pop" hidden>${body}</div></div>`;
}
function msValue(box, name) {
  const root = (box || document).querySelector(`.ms[data-ms="${name}"]`);
  if (!root) return [];
  return Array.from(root.querySelectorAll('input:checked')).map((c) => c.value);
}
function bindMS(box) {
  (box || document).querySelectorAll('.ms').forEach((ms) => {
    const toggle = ms.querySelector('.ms-toggle'), pop = ms.querySelector('.ms-pop');
    toggle.onclick = () => { pop.hidden = !pop.hidden; };
    pop.querySelectorAll('input').forEach((cb) => cb.onchange = () => {
      const n = pop.querySelectorAll('input:checked').length;
      toggle.textContent = n ? `已选 ${n} 项` : '全部';
    });
  });
}
// 点击下拉外部收起所有多选面板
// 全局点击收浮层：多选下拉 .ms-pop、chips 面板 .ms-panel、单选 .pick-pop
document.addEventListener('click', (e) => {
  document.querySelectorAll('.ms .ms-pop:not([hidden])').forEach((pop) => {
    if (!pop.parentElement.contains(e.target)) pop.hidden = true;
  });
  if (!e.target.closest('.ms')) document.querySelectorAll('.ms-panel.show').forEach((p) => p.classList.remove('show'));
  if (!e.target.closest('.pick')) document.querySelectorAll('.pick-pop').forEach((p) => { p.hidden = true; });
});
// ---------- 筛选项/单元格展示辅助 ----------
// fItem：带小标签的筛选项（对齐姊妹工程 filterbar：控件上方标注字段名）
const fItem = (label, controlHTML) => `<div class="f"><label>${esc(label)}</label>${controlHTML}</div>`;
// sel：枚举筛选下拉 options（首项「全部」为空值）
const sel = (cur, opts, all) => `<option value="">${all}</option>` +
  opts.map((o) => `<option ${o === cur ? 'selected' : ''}>${esc(o)}</option>`).join('');
// bindEnter：一组输入框回车触发应用筛选
function bindEnter(ids, apply) {
  ids.forEach((id) => {
    const el = document.getElementById(id);
    if (el) el.onkeydown = (e) => { if (e.key === 'Enter') apply(); };
  });
}
// fmtTimeBr：两行时间（MM-DD 折行 HH:mm），防列宽抖动
function fmtTimeBr(sec) { const t = fmtTime(sec); return t === '—' ? '<span class="mono">—</span>' : t.replace(' ', '<br>'); }
// ownerCell：责任人两行堆叠（开发/测试；全空显未指派）
function ownerCell(dev, test) {
  const parts = [];
  if (dev) parts.push(`<div class="own-row"><span class="own-l">开发</span>${esc(dev)}</div>`);
  if (test) parts.push(`<div class="own-row"><span class="own-l">测试</span>${esc(test)}</div>`);
  return parts.join('') || '<span class="mono">未指派</span>';
}
// openEditAlias 新增/编辑映射弹窗（admin；平台用户名候选 = 库负责人 + 已有映射 + 当前用户）
function openEditAlias(id) {
  const a = (PG.aliases || []).find((x) => x.id === id) || {};
  const cand = [...new Set([
    me.username,
    ...(PG.libs || []).flatMap((l) => [l.dev_owner, l.test_owner]).filter(Boolean),
    ...(PG.aliases || []).map((x) => x.platform_username),
  ])];
  openModal(`
    <div class="modal-h"><b>${id ? '编辑' : '新增'}账户映射</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label><b>*</b> 平台用户名（中文名）</label>
        <input type="text" id="al_user" list="aliasUsers" value="${esc(a.platform_username || '')}">
        <datalist id="aliasUsers">${cand.map((u) => `<option value="${esc(u)}">`).join('')}</datalist></div>
      <div class="f-row"><label>GitCode 登录名（PR 作者口径，如 SailF）</label><input type="text" id="al_login" value="${esc(a.gitcode_login || '')}"></div>
      <div class="f-row"><label>git author（name 或 email，可选）</label><input type="text" id="al_git" value="${esc(a.git_author || '')}"></div>
      <div class="f-row"><label>备注</label><input type="text" id="al_note" value="${esc(a.note || '')}"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAlias('${id}')">保存</button></div>`);
}
async function submitAlias(id) {
  const v = (x) => document.getElementById(x).value.trim();
  const body = { platform_username: v('al_user'), gitcode_login: v('al_login'), git_author: v('al_git'), note: v('al_note') };
  try {
    if (id) await apiPut(`/api/user-aliases/${id}`, body);
    else await apiPost('/api/user-aliases', body);
    closeModal(); await loadAliases(); pageAdmin();
  } catch (err) { alert(err.message); }
}
async function delAlias(id, name) {
  if (!confirm(`删除「${name}」的映射？（仅影响展示与统计口径，历史数据不动）`)) return;
  try { await apiDel(`/api/user-aliases/${id}`); await loadAliases(); pageAdmin(); } catch (err) { alert(err.message); }
}

// ---------- 人员别名（GitCode login / git author → 平台用户名；todo/20260909.md） ----------
// loadAliases：登录后/映射变更后刷新缓存（两请求并发，省一个往返）
async function loadAliases() {
  const [aliases, problemTypes] = await Promise.all([
    api('/api/user-aliases').catch(() => []),
    api('/api/meta/problem-types').catch(() => null),
  ]);
  PG.aliases = aliases; PG.problemTypes = problemTypes;
  PG.aliasByLogin = {}; PG.aliasByGit = {};
  (PG.aliases || []).forEach((a) => {
    if (a.gitcode_login) PG.aliasByLogin[a.gitcode_login.toLowerCase()] = a.platform_username;
    if (a.git_author) PG.aliasByGit[a.git_author.toLowerCase()] = a.platform_username;
  });
}
// ptypeOptions 问题类型枚举（admin 可配，app_settings；未配置读默认）。cur 不在枚举内时并入（存量值不丢）
function ptypeOptions(cur) {
  const types = (PG.problemTypes && PG.problemTypes.length ? PG.problemTypes : ['崩溃', '功能异常', '性能', '兼容性']);
  const all = cur && !types.includes(cur) ? [...types, cur] : types;
  return ['不指定', ...all];
}
// ptypeSelectHTML 问题类型下拉（确认面板共用）
function ptypeSelectHTML(id, cur) {
  return `<select id="${id}">${ptypeOptions(cur).map((o) => `<option value="${o === '不指定' ? '' : o}" ${o === cur || (!cur && o === '不指定') ? 'selected' : ''}>${o}</option>`).join('')}</select>`;
}

// aliasName：login/git author → 「平台名（原名）」；未映射原样返回
function aliasName(name) {
  if (!name) return '—';
  const k = name.toLowerCase();
  const hit = (PG.aliasByLogin && PG.aliasByLogin[k]) || (PG.aliasByGit && PG.aliasByGit[k]);
  return hit ? `${hit}（${name}）` : name;
}

// FW_VERSIONS 框架版本候选（按库类型；分支命名不统一，datalist 仅作候选可自由输入）
const FW_VERSIONS = {
  rn: ['0.61', '0.72', '0.77', '0.82', '0.84', 'master'],       // RNOH：0.72/0.77 LTS、0.82 Stable、0.84 Preview
  flutter: ['3.7', '3.22', '3.27', '3.32', '3.35', 'master'],   // Flutter-OH 版本系
  sdk: [],                                                      // 原生 SDK：填库自身版本号
};
// fwVerInput 框架版本输入（候选 chips 点击填充 + 自由输入；datalist 有值时会过滤候选，弃用）
function fwVerInput(id, libType, cur) {
  const opts = (FW_VERSIONS[libType] || []);
  const hint = { rn: 'RNOH 框架版本，如 0.72', flutter: 'Flutter SDK 版本，如 3.27', sdk: '库自身版本号，如 1.2.0' }[libType] || '框架版本';
  return `<input type="text" id="${id}" value="${esc(cur || '')}" placeholder="${hint}，可自由输入">
    ${opts.length ? `<div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:6px">${opts.map((v) =>
      `<span class="tag t-gray" style="cursor:pointer" onclick="document.getElementById('${id}').value='${v}'">${v}</span>`).join('')}</div>` : ''}`;
}

// tagsHTML：库标签（逗号分隔 → pill 组）
function tagsHTML(tags) {
  const arr = (tags || '').split(',').map((t) => t.trim()).filter(Boolean);
  return arr.length ? arr.map((t) => `<span class="tag t-pri">${esc(t)}</span>`).join(' ') : '<span class="mono">—</span>';
}

// confirmSub：确认格下方小字（确认人 · 时间）
function confirmSub(by, at) {
  return by ? `<div class="mono" style="font-size:11px;color:var(--sub)">${esc(by)}${at ? ' · ' + fmtTime(at) : ''}</div>` : '';
}
// refLinksHTML：相关资料（每行一条；http(s) 渲染为可点链接）
function refLinksHTML(s) {
  if (!s) return '';
  return s.split('\n').map((l) => l.trim()).filter(Boolean).map((l) =>
    safeUrl(l) ? `<a href="${esc(l)}" target="_blank" rel="noopener noreferrer">${esc(l)}</a>` : esc(l)).join('<br>');
}
// applyClientSort：客户端排序（列需带 sortVal(row)；sortState={sort,desc}）
function applyClientSort(rows, columns, st) {
  if (!st || !st.sort) return rows;
  const col = columns.find((c) => c.key === st.sort);
  if (!col || !col.sortVal) return rows;
  return [...rows].sort((a, b) => {
    const va = col.sortVal(a), vb = col.sortVal(b);
    if (va < vb) return st.desc ? 1 : -1;
    if (va > vb) return st.desc ? -1 : 1;
    return 0;
  });
}

// ==================== 列表配置页 #/listconf ====================
// LISTCOLS：各列表的列定义注册表（页面渲染时注册），配置页据此提供显隐勾选 + 顺序调整。
const LISTCOLS = {}; // listKey → {label, columns}
// pageListConf：列显隐/顺序配置（localStorage，仅当前浏览器生效）
function pageListConf() {
  setNav('listconf'); setCrumb('列表配置');
  const lists = Object.entries(LISTCOLS);
  renderInto(`
    <div class="card">
      <div class="card-h"><b>列表字段配置</b></div>
      <div class="card-b">
        <div class="muted" style="margin-bottom:14px">勾选每个列表页要展示的列，用 ↑↓ 调整列顺序。配置仅保存在<b>当前浏览器</b>，不影响他人。</div>
        <div class="cfg-lists">${lists.map(([key, L]) => {
          const cols = orderableInOrder(key, L.columns);
          return `<div class="cfg-list">
            <div style="display:flex;align-items:center;margin-bottom:6px"><b>${esc(L.label)}</b><div class="spacer"></div>
              <button class="btn btn-sm" data-reset="${key}">恢复默认</button></div>
            ${cols.map((c, i) => `<div class="cfg-row">
              <label><input type="checkbox" data-list="${key}" data-col="${c.key}" ${colVisible(key, c) ? 'checked' : ''}> ${esc(c.label)}</label>
              <button class="btn btn-sm" data-mv="up" data-list="${key}" data-col="${c.key}" ${i === 0 ? 'disabled' : ''}>↑</button>
              <button class="btn btn-sm" data-mv="down" data-list="${key}" data-col="${c.key}" ${i === cols.length - 1 ? 'disabled' : ''}>↓</button>
            </div>`).join('')}
          </div>`;
        }).join('') || '<div class="empty">无可配置列表</div>'}</div>
      </div>
    </div>`);
  document.querySelectorAll('input[type=checkbox][data-col]').forEach((cb) => cb.onchange = () =>
    setColVisible(cb.dataset.list, cb.dataset.col, cb.checked));
  document.querySelectorAll('button[data-mv]').forEach((b) => b.onclick = () => {
    const L = LISTCOLS[b.dataset.list];
    if (!L) return;
    const keys = orderableInOrder(b.dataset.list, L.columns).map((c) => c.key);
    const i = keys.indexOf(b.dataset.col);
    const j = b.dataset.mv === 'up' ? i - 1 : i + 1;
    if (i < 0 || j < 0 || j >= keys.length) return;
    [keys[i], keys[j]] = [keys[j], keys[i]];
    setColOrder(b.dataset.list, keys);
    pageListConf();
  });
  document.querySelectorAll('[data-reset]').forEach((b) => b.onclick = () => {
    const c = loadColConf(); delete c[b.dataset.reset]; saveColConf(c); pageListConf();
  });
}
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
  const m = { '评审中': 't-purple', '已合入': 't-ok', '已关闭': 't-gray' };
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
// toggleSide 侧栏收缩/展开（窄条显示首字 + title 悬浮全文；状态存 localStorage）
function toggleSide() {
  const side = document.querySelector('.side');
  const collapsed = side.classList.toggle('collapsed');
  localStorage.setItem('sideCollapsed', collapsed ? '1' : '');
  const tg = document.getElementById('sideToggle');
  tg.textContent = collapsed ? '▶' : '◀';
  tg.title = collapsed ? '展开导航' : '收起导航';
  document.querySelector('.logo').innerHTML = collapsed ? 's' : 'scan<span>fix</span>';
  document.querySelectorAll('.nav-item').forEach((el) => {
    if (!el.dataset.fullHtml) el.dataset.fullHtml = el.innerHTML; // 保留 badge 等内联元素
    if (collapsed) {
      el.textContent = [...el.textContent.trim()][0]; // 首字
      el.title = el.textContent.trim() !== '' ? el.dataset.fullHtml.replace(/<[^>]+>/g, '').trim() : '';
    } else {
      el.innerHTML = el.dataset.fullHtml;
      el.title = '';
    }
  });
}
// initSide：启动时恢复收缩状态
function initSide() {
  if (localStorage.getItem('sideCollapsed')) {
    document.querySelector('.side').classList.add('collapsed');
    const tg = document.getElementById('sideToggle');
    tg.textContent = '▶'; tg.title = '展开导航';
    document.querySelector('.logo').innerHTML = 's';
    document.querySelectorAll('.nav-item').forEach((el) => {
      if (!el.dataset.fullHtml) el.dataset.fullHtml = el.innerHTML;
      el.title = el.innerHTML.replace(/<[^>]+>/g, '').trim();
      el.textContent = [...el.title][0];
    });
  }
}
function showMain() {
  document.getElementById('loginBox').classList.add('hidden');
  document.getElementById('main').classList.remove('hidden');
  document.getElementById('whoami').textContent = `${me.username}（${roleName(me.role)}）`;
  // 头像取姓氏一个字（中文名首字符即姓；ASCII 用户名取首字母大写）
  document.getElementById('avatar').textContent = [...me.username][0].toUpperCase();
  document.getElementById('navAdmin').classList.toggle('hidden', !isAdmin());
  document.getElementById('navAdminGroup').classList.toggle('hidden', !isAdmin());
  document.getElementById('navAudit').classList.toggle('hidden', !isAdmin());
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
    // loadAliases 与首个页面的数据拉取并发（工作台渲染不依赖别名），省一轮串行往返
    const p = loadAliases();
    showMain();
    await p;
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
// getStats：/api/stats 5s 缓存 + 在途请求合并（工作台与导航角标同源，避免一进页面打两次）；
// force=true 用于确认/删组等变更操作后绕过缓存。
PG._statsCache = { at: 0, data: null, inflight: null };
async function getStats(force) {
  const c = PG._statsCache;
  if (!force && c.data && Date.now() - c.at < 5000) return c.data;
  if (!force && c.inflight) return c.inflight;
  c.inflight = api('/api/stats')
    .then((d) => { c.at = Date.now(); c.data = d; return d; })
    .finally(() => { c.inflight = null; });
  return c.inflight;
}
// 侧栏「修复组待确认」角标
async function refreshNavBadge(force) {
  try {
    const s = await getStats(force);
    const b = document.getElementById('navFgBadge');
    b.classList.toggle('hidden', !s.fix_groups_pending);
    b.textContent = `${s.fix_groups_pending} 待确认`;
  } catch {}
}

// ---------- 路由（hash 驱动，刷新保持） ----------
function go(hash) { location.hash = hash; }
// 未保存确认内容守卫（F1）：确认面板（data-confirm 卡片）内有输入即标脏，
// 上一条/下一条跳转前提示，避免填到一半被静默丢弃。路由重渲染时复位。
function navGuard(hash) {
  if (PG.confirmDirty && !confirm('确认面板有未保存的内容，离开将丢失。确定离开？')) return;
  PG.confirmDirty = false;
  go(hash);
}
document.addEventListener('input', (e) => {
  if (e.target.closest && e.target.closest('[data-confirm]')) PG.confirmDirty = true;
});
window.onhashchange = route;
function setCrumb(html) { document.getElementById('crumb').innerHTML = `<b>${html}</b>`; }
function setNav(name) {
  document.querySelectorAll('.nav-item').forEach((e) => e.classList.toggle('active', e.dataset.nav === name));
}
function renderInto(html, seq) {
  // seq 代次检查：慢页面的旧响应不覆盖新页面（路由竞态防护）
  if (seq !== undefined && seq !== PG._seq) return;
  document.getElementById('content').innerHTML = html;
  // _keepScroll 为 null 表示本次渲染不动滚动位置（页内重渲：展开/筛选/排序）；
  // route() 跳页时置 0 回顶、同页重载置当前位置
  if (PG._keepScroll != null) {
    window.scrollTo(0, PG._keepScroll);
    PG._keepScroll = null;
  }
}
// renderIntoS(seq, html) 代次守卫版
function renderIntoS(seq, html) { renderInto(html, seq); }
function pageError(err) { renderInto(errHint('加载失败：' + err.message)); }

function route() {
  if (!me) return;
  PG._seq = (PG._seq || 0) + 1; // 每次路由换代次令牌
  PG.confirmDirty = false; // 页面重渲染即丢弃旧面板的脏标记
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
    case 'listconf': return pageListConf();
    case 'admin':
      if (isAdmin()) return pageAdmin();
      renderInto(errHint('需要管理员权限'));
      return;
    case 'audit':
      if (isAdmin()) return pageAudit();
      renderInto(errHint('需要管理员权限'));
      return;
    default: return pageDash();
  }
}

// ==================== 1. 工作台 #/dash ====================
PG.dashFilter = PG.dashFilter || { type: '', owner: '', todo: [], q: '', branch: '', pusher: '', sort: '', desc: false };
// DASH_COLUMNS 工作台库列表列定义（客户端排序用 sortVal）
const DASH_COLUMNS = [
  { key: 'name', label: '库', sortable: true, sortVal: (r) => r.l.name, render: (r) => `<b>${esc(r.l.name)}</b> ${r.l.project_type ? tag('t-pri', r.l.project_type.toUpperCase()) : ''}<div class="mono" style="font-size:11px">${esc(r.path)}</div>` },
  { key: 'tags', label: '标签', render: (r) => tagsHTML(r.l.tags) },
  { key: 'owners', label: '责任人', sortable: true, sortVal: (r) => r.l.dev_owner || '', render: (r) => ownerCell(r.l.dev_owner, r.l.test_owner) },
  { key: 'batches', label: '扫描批次', thStyle: 'min-width:180px', render: (r) => r.batchTags },
  { key: 'pusher', label: '推送人', thStyle: 'white-space:nowrap', render: (r) => r.pushers || '<span class="mono">—</span>' },
  { key: 'findings', label: '白盒问题确认', sortable: true, sortVal: (r) => r.pct, render: (r) => `<span class="mono">${r.done}/${r.total}</span>` },
  { key: 'demo', label: '白盒用例(开/测)', sortable: true, sortVal: (r) => r.p.demo_total || 0, render: (r) => `<span class="mono">${r.p.demo_dev_pass || 0}/${r.p.demo_total || 0} · ${r.p.demo_test_pass || 0}/${r.p.demo_total || 0}</span>` },
  { key: 'bb', label: '黑盒用例(开/测)', sortable: true, sortVal: (r) => r.p.bb_total || 0, render: (r) => `<span class="mono">${r.p.bb_dev_pass || 0}/${r.p.bb_total || 0} · ${r.p.bb_test_pass || 0}/${r.p.bb_total || 0}</span>` },
  { key: 'gb', label: '灰盒用例(开/测)', sortable: true, sortVal: (r) => r.p.gb_total || 0, render: (r) => `<span class="mono">${r.p.gb_dev_pass || 0}/${r.p.gb_total || 0} · ${r.p.gb_test_pass || 0}/${r.p.gb_total || 0}</span>` },
  { key: 'groups', label: '修复组', sortable: true, sortVal: (r) => r.p.pending_groups || 0, render: (r) => r.p.pending_groups ? tag('t-warn', `${r.p.pending_groups} 待确认`) : '<span class="mono">无待确认</span>' },
  { key: 'pr', label: 'PR', render: (r) => {
    const c = [];
    if (r.p.pr_open) c.push(tag('t-purple', `${r.p.pr_open} 评审中`));
    if (r.p.pr_merged) c.push(tag('t-ok', `${r.p.pr_merged} 已合入`));
    if (r.p.pr_closed) c.push(tag('t-gray', `${r.p.pr_closed} 已关闭`));
    return c.join(' ') || '<span class="mono">—</span>';
  } },
];
LISTCOLS.dash = { label: '工作台 · 库列表', columns: DASH_COLUMNS };
// DASH_CHK 勾选列（仅 admin 拼入列首；批量指派/删除用）
const DASH_CHK = { key: '_chk', label: '', always: true, thStyle: 'width:30px',
  render: (r) => `<input type="checkbox" class="libchk" value="${r.l.id}" onclick="event.stopPropagation()">` };
// dashCheckedLibs：当前勾选库 id 列表
function dashCheckedLibs() { return [...document.querySelectorAll('.libchk:checked')].map((c) => c.value); }
// openAssignOwner：勾选后指派（弹窗只填人名，不在弹窗里挑库）
function openAssignOwner(role) {
  const ids = dashCheckedLibs();
  if (!ids.length) return alert('先勾选要指派的库');
  const names = (PG.libs || []).filter((l) => ids.includes(l.id)).map((l) => l.name);
  openModal(`
    <div class="modal-h"><b>指派${role === 'dev' ? '开发' : '测试'}责任人</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>已选 ${ids.length} 个库</label>
        <div class="mono" style="font-size:12px;max-height:120px;overflow:auto">${names.map(esc).join('<br>')}</div></div>
      <div class="f-row"><label>${role === 'dev' ? '开发' : '测试'}负责人（留空=取消指派）</label><input type="text" id="as_name"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAssignOwner('${role}')">指派</button></div>`);
  PG._assignIds = ids;
}
async function submitAssignOwner(role) {
  try {
    const body = { library_ids: PG._assignIds || [] };
    body[role === 'dev' ? 'dev_owner' : 'test_owner'] = document.getElementById('as_name').value.trim();
    const r = await apiPost('/api/libraries/assign-owners', body);
    closeModal(); alert(`已委派 ${r.assigned} 个库`); pageDash();
  } catch (err) { alert(err.message); }
}
// batchDelLibs：勾选批量删除库（二次确认列出明细；级联软删子表）
function batchDelLibs() {
  const ids = dashCheckedLibs();
  if (!ids.length) return alert('先勾选要删除的库');
  const names = (PG.libs || []).filter((l) => ids.includes(l.id)).map((l) => l.name);
  openModal(`
    <div class="modal-h"><b style="color:var(--bad)">批量删除 ${ids.length} 个库</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="hint">删除为软删级联（批次/问题/用例/修复组一并软删），不可在页面恢复，请确认：</div>
      <div class="mono" style="font-size:12px;max-height:200px;overflow:auto">${names.map(esc).join('<br>')}</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" style="background:var(--bad)" onclick="submitBatchDelLibs()">确认删除</button></div>`);
  PG._delIds = ids;
}
async function submitBatchDelLibs() {
  try {
    for (const id of (PG._delIds || [])) await apiDel(`/api/libraries/${id}`);
    closeModal(); alert(`已删除 ${(PG._delIds || []).length} 个库`); pageDash();
  } catch (err) { alert(err.message); }
}
async function pageDash() {
  const _s = PG._seq;
  setNav('dash'); setCrumb('工作台');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    // 四个请求互相独立，一轮并发全发（原先后台串两轮，高 RTT 网络下白白多等一个往返）
    const [stats, libs, progAll, batchArr] = await Promise.all([
      getStats(), api('/api/libraries'), api('/api/libraries-progress'), api('/api/batches'),
    ]);
    const batchesMap = {};
    batchArr.forEach((b) => (batchesMap[b.library_id] = batchesMap[b.library_id] || []).push(b));
    const exMap = Object.fromEntries(libs.map((l) => [l.id, { prog: progAll[l.id] || {}, batches: batchesMap[l.id] || [] }]));
    PG.libs = libs;
    // 待确认口径按角色：dev 看开发列、test 看测试列、admin 并列展示
    const pend = me.role === 'test' ? stats.findings - stats.findings_test_done : stats.findings - stats.findings_dev_done;
    const df = PG.dashFilter;
    if (!Array.isArray(df.todo)) df.todo = df.todo ? [df.todo] : []; // 兼容旧的单值状态
    if (!Array.isArray(df.tags)) df.tags = [];
    // 标签选项随库类型收敛；已选标签不在类型内时清掉（防选项与筛选自相矛盾）
    const dashTagOpts = libTagOptions(libs.filter((l) => !df.type || l.project_type === df.type));
    df.tags = df.tags.filter((t) => dashTagOpts.includes(t));
    const rows = libs
      .filter((l) => {
        if (df.type && l.project_type !== df.type) return false;
        if (df.owner) {
          const o = df.owner.toLowerCase();
          if (!((l.dev_owner || '').toLowerCase().includes(o) || (l.test_owner || '').toLowerCase().includes(o))) return false;
        }
        if (df.tags.length && !df.tags.some((t) => (l.tags || '').split(',').map((x) => x.trim()).includes(t))) return false;
        if (df.todo.includes('有待确认修复组') && !(exMap[l.id]?.prog?.pending_groups > 0)) return false;
        if (df.todo.includes('有待确认问题')) {
          const p = exMap[l.id]?.prog || {};
          if ((p.findings_total || 0) - (p.findings_confirmed || 0) <= 0) return false;
        }
        if (df.branch) {
          const br = df.branch.toLowerCase();
          if (!(exMap[l.id]?.batches || []).some((x) => (x.branch_name || '').toLowerCase().includes(br))) return false;
        }
        if (df.pusher) {
          // 推送人筛选：任一批次推送人匹配即保留（匹配原始 git 作者名和别名映射后的显示名）
          const pu = df.pusher.toLowerCase();
          if (!(exMap[l.id]?.batches || []).some((x) => (x.pushed_by || '').toLowerCase().includes(pu)
            || (x.pushed_by && aliasName(x.pushed_by).toLowerCase().includes(pu)))) return false;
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
        return {
          l, p, pct, done, total,
          path: (l.private_repo_url || '').replace(/^https?:\/\//, ''),
          batchTags: batches.length
            ? `<div class="btags">${batches.map((x) => `<span class="tag t-pri btag" title="${esc(x.branch_name)}" style="cursor:pointer" onclick="event.stopPropagation();go('#/batch/${x.id}')">${esc(x.branch_name)}</span>`).join('')}</div>`
            : '<span class="mono">—</span>',
          // 推送人：一库多批次时去重展示（套作者别名映射，与修复组作者口径一致）
          pushers: [...new Set(batches.map((x) => x.pushed_by).filter(Boolean))].map((n) => esc(aliasName(n))).join('、'),
        };
      });
    const sorted = applyClientSort(rows, DASH_COLUMNS, df);
    renderIntoS(_s, `
      <div class="stats">
        <div class="stat"><div class="num">${stats.libraries}</div><div class="lbl">在管库</div></div>
        <div class="stat warn"><div class="num">${pend}</div><div class="lbl">待确认问题（开发 ${stats.findings_dev_done}/${stats.findings} · 测试 ${stats.findings_test_done}/${stats.findings}）</div></div>
        <div class="stat bad"><div class="num">${stats.fix_groups_pending}</div><div class="lbl">待确认修复组</div></div>
        <div class="stat ok"><div class="num">${stats.batches}</div><div class="lbl">扫描批次</div></div>
      </div>
      <div class="filter-bar">
        ${fItem('库类型', `<select id="d_type" style="width:auto"><option value="">全部</option>${['rn', 'flutter', 'sdk'].map((t) => `<option value="${t}" ${df.type === t ? 'selected' : ''}>${t.toUpperCase()}</option>`).join('')}</select>`)}
        ${fItem('负责人', `<input type="text" id="d_owner" placeholder="开发/测试" style="width:120px" value="${esc(df.owner || '')}">`)}
        ${fItem('标签', msHTML('d_tags', dashTagOpts, df.tags || []))}
        ${fItem('待办', msHTML('d_todo', ['有待确认问题', '有待确认修复组'], df.todo))}
        ${fItem('批次分支', `<input type="text" id="d_branch" placeholder="如 0.72" style="width:110px" value="${esc(df.branch || '')}">`)}
        ${fItem('推送人', `<input type="text" id="d_pusher" placeholder="批次推送人" style="width:110px" value="${esc(df.pusher || '')}">`)}
        ${fItem('关键字', `<input type="text" id="d_q" placeholder="库名/地址/负责人" style="width:170px" value="${esc(df.q || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="dApply">筛选</button>
          <button class="btn btn-sm" id="dMine">只看我的</button>
          <button class="btn btn-sm" id="dClear">清空</button>
          ${isAdmin() ? '<button class="btn btn-sm" onclick="openAddLib()">+ 注册库</button>' : ''}
        </div>
      </div>
      ${isAdmin() ? `<div style="display:flex;gap:8px;margin-bottom:10px;align-items:center">
        <button class="btn btn-sm" id="assignDevBtn">指派开发责任人</button>
        <button class="btn btn-sm" id="assignTestBtn">指派测试责任人</button>
        <button class="btn btn-sm" id="batchDelLibs" style="color:var(--bad)">批量删除</button>
        <span class="muted" style="font-size:12px">勾选行后批量操作；批量删除为软删级联，需二次确认</span>
      </div>` : ''}
      <div class="card">
        <div class="card-h"><b>库列表</b><span class="mono" style="font-weight:400">${sorted.length} / ${libs.length} 库</span></div>
        <div class="card-b" style="padding:0" id="dashTableBox">
        ${tableHTML('dash', isAdmin() ? [DASH_CHK, ...DASH_COLUMNS] : DASH_COLUMNS, sorted, df)}
        </div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('dashTableBox'), df, pageDash);
    const apply = () => {
      df.type = document.getElementById('d_type').value;
      df.owner = document.getElementById('d_owner').value.trim();
      df.todo = msValue(null, 'd_todo'); df.tags = msValue(null, 'd_tags');
      df.branch = document.getElementById('d_branch').value.trim();
      df.pusher = document.getElementById('d_pusher').value.trim();
      df.q = document.getElementById('d_q').value.trim();
      pageDash();
    };
    document.getElementById('dApply').onclick = apply;
    document.getElementById('dMine').onclick = () => { df.owner = me.username; pageDash(); };
    if (isAdmin()) {
      document.getElementById('assignDevBtn').onclick = () => openAssignOwner('dev');
      document.getElementById('assignTestBtn').onclick = () => openAssignOwner('test');
      document.getElementById('batchDelLibs').onclick = batchDelLibs;
    }
    document.getElementById('dClear').onclick = () => { PG.dashFilter = { type: '', owner: '', todo: [], tags: [], q: '', branch: '', pusher: '', sort: df.sort, desc: df.desc }; pageDash(); };
    bindEnter(['d_owner', 'd_branch', 'd_pusher', 'd_q'], apply);
  } catch (err) { pageError(err); }
}

// 注册库弹窗（admin；工作台与 admin 页共用）
function openAddLib() {
  openModal(`
    <div class="modal-h"><b>注册库</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>库名（如 rntpc_react-native-modal / fluttertpc_record）</label><input type="text" id="al_name"></div>
      <div class="f-row"><label>私仓地址（备份仓 B，gitcode.com/example-scan/...）</label><input type="text" id="al_private"></div>
      <div class="f-row"><label>原仓地址（A，gitcode.com/EXAMPLE-RN/...）</label><input type="text" id="al_upstream"></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
        <div class="f-row"><label>类型</label><select id="al_type"><option value="rn">RN</option><option value="flutter">Flutter</option><option value="sdk">原生 SDK</option></select></div>
        <div class="f-row"><label>标签（逗号分隔，如 高优,第三批）</label><input type="text" id="al_tags"></div>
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
      project_type: v('al_type'), tags: v('al_tags'), dev_owner: v('al_dev'), test_owner: v('al_test'),
    });
    closeModal();
    route(); // 刷新当前页
  } catch (err) { alert(err.message); }
}

// ---------- 问题类型枚举管理（admin；addPtype/delPtype 直接改 PG.problemTypes 经 savePtypes 立即保存） ----------
function addPtype() {
  openModal(`
    <div class="modal-h"><b>新增问题类型</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b"><div class="f-row"><label>类型名（如 安全、文档）</label><input type="text" id="pt_name"></div></div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAddPtype()">添加</button></div>`);
}
async function submitAddPtype() {
  const v = document.getElementById('pt_name').value.trim();
  if (!v) return alert('类型名不能为空');
  if ((PG.problemTypes || []).includes(v)) return alert('已存在');
  PG.problemTypes = [...(PG.problemTypes || []), v];
  closeModal(); await savePtypes(true);
}
async function delPtype(i) {
  if (!confirm(`删除类型「${PG.problemTypes[i]}」？存量已填该值的问题仍照常显示。`)) return;
  PG.problemTypes.splice(i, 1);
  await savePtypes(true);
}
async function savePtypes(reload) {
  try {
    await apiPut('/api/admin/problem-types', { types: PG.problemTypes });
    await loadAliases(); // 顺带刷新 PG.problemTypes
    if (reload) pageAdmin();
  } catch (err) { alert(err.message); }
}

// ==================== 2. 批次详情 #/batch/{id} ====================
async function pageBatch(batchId) {
  const _s = PG._seq;
  setNav('dash');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const b = await api(`/api/batches/${batchId}`);
    // 库信息 + 批次切换器 + 四个标签页数据全部只依赖 batchId/b.library_id，一轮并发
    const [lib, libBatches, findings, demos, bbs, gbs] = await Promise.all([
      api(`/api/libraries/${b.library_id}`),
      api(`/api/libraries/${b.library_id}/batches`),
      api(`/api/batches/${batchId}/findings`),
      api(`/api/batches/${batchId}/cases?tab=demo`),
      api(`/api/batches/${batchId}/cases?tab=blackbox`),
      api(`/api/batches/${batchId}/cases?tab=graybox`),
    ]);
    PG.lib = lib;
    PG.batchId = batchId;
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
          ${isAdmin() ? `<button class="btn btn-sm" style="color:var(--bad)" onclick="delBatch('${b.id}','${jsStr(b.branch_name)}')">删除批次</button>` : ''}
        </div>
        <div class="kv" style="grid-template-columns:130px 1fr 130px 1fr">
          <div class="k">扫描仓（私仓）</div><div class="mono">${esc(lib.private_repo_url)}</div>
          <div class="k">目标仓</div><div class="mono">${esc(lib.upstream_repo_url)}</div>
          <div class="k">开发 / 测试</div><div>${esc(lib.dev_owner || '—')} / ${esc(lib.test_owner || '—')}</div>
          <div class="k">基础分支 / 产物路径</div><div class="mono">${esc(b.base_branch || '—')} / ${esc(b.product_path || '仓根')}</div>
          <div class="k">推送人</div><div>${b.pushed_by ? esc(aliasName(b.pushed_by)) : '—'}</div>
          <div class="k">基线 / 同步状态</div><div class="mono">${sha8(b.baseline_sha)} · ${{ok:'正常',failed:'失败',syncing:'同步中',pending:'待同步'}[b.sync_status] || esc(b.sync_status || '待同步')}</div>
        </div>
      </div></div>
      <div class="tabs">
        <div class="tab" data-btab="wb" onclick="switchBatchTab('wb')">白盒问题 <span class="badge">${findings.length}</span></div>
        <div class="tab" data-btab="demo" onclick="switchBatchTab('demo')">白盒 Demo <span class="badge">${demos.length}</span></div>
        <div class="tab" data-btab="bb" onclick="switchBatchTab('bb')">黑盒用例 <span class="badge">${bbs.length}</span></div>
        <div class="tab" data-btab="gb" onclick="switchBatchTab('gb')">灰盒用例 <span class="badge">${gbs.length}</span></div>
        <div class="tab" data-btab="report" onclick="switchBatchTab('report')">报告</div>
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
  if (tab === 'wb') { body.innerHTML = wbTabHTML(); bindSort(body, PG.wbFilter, () => switchBatchTab('wb')); }
  else if (tab === 'demo') { body.innerHTML = demoTabHTML(); bindSort(body, PG.demoFilter, () => switchBatchTab('demo')); }
  else if (tab === 'bb') { body.innerHTML = bbTabHTML(); bindSort(body, PG.bbFilter, () => switchBatchTab('bb')); }
  else if (tab === 'report') { body.innerHTML = reportTabHTML(); }
  else { body.innerHTML = gbTabHTML(); bindSort(body, PG.gbFilter, () => switchBatchTab('gb')); }
}

// ---------- 批次页：白盒问题 tab ----------
PG.wbFilter = { status: '', ptype: '', sev: '', q: '', sort: '', desc: false };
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
// WB_COLUMNS 批次白盒问题列定义
const WB_COLUMNS = [
  { key: 'finding_key', label: '编号', sortable: true, sortVal: (x) => x.finding_key, cls: 'mono', thStyle: 'white-space:nowrap;min-width:150px', render: (x) => `<span class="link mono" onclick="go('#/issue/${x.id}')">${esc(x.finding_key)}</span>` },
  { key: 'title', label: '标题', sortable: true, sortVal: (x) => x.title, cls: 'desc-cell', title: (x) => x.title, render: (x) => `<div class="clamp2"><b>${esc(x.title)}</b></div>${x.needs_review ? ' ' + tag('t-warn', '需复核') : ''}
    ${x.checklist_category ? `<div style="font-size:12px;color:var(--sub)">${esc(x.checklist_category)}</div>` : ''}
    ${x.family_title ? `<div style="font-size:12px;color:var(--purple)">${esc(x.family_title)}</div>` : ''}` },
  { key: 'problem_type', label: '类型', sortable: true, sortVal: (x) => x.problem_type, render: (x) => problemTypeTag(x.problem_type) },
  { key: 'severity', label: '等级', sortable: true, sortVal: (x) => x.dev_severity || '', render: (x) => x.dev_severity ? severityTag(x.dev_severity) : '' },
  { key: 'file', label: '位置', defVisible: false, cls: 'mono', title: (x) => (x.file || '') + (x.line ? ':' + x.line : ''), render: (x) => `${esc(x.file || '')}${x.line ? ':' + x.line : ''}` },
  { key: 'dev_verdict', label: '开发确认', thStyle: 'white-space:nowrap', render: (x) => ccFindCell(x, 'dev') + confirmSub(x.dev_confirmed_by, x.dev_confirmed_at) },
  { key: 'test_verdict', label: '测试确认', thStyle: 'white-space:nowrap', render: (x) => ccFindCell(x, 'test') + confirmSub(x.test_confirmed_by, x.test_confirmed_at) },
  { key: 'derived_status', label: '综合状态', render: (x) => statusTag(x.derived_status) },
];
LISTCOLS.batch_wb = { label: '批次 · 白盒问题', columns: WB_COLUMNS };
function wbTabHTML() {
  const view = PG.wbView || 'list';
  const toggle = `<div class="filter-bar" style="margin-bottom:8px">
    <button class="btn btn-sm ${view === 'list' ? 'btn-pri' : ''}" onclick="PG.wbView='list';switchBatchTab('wb')">问题列表</button>
    <button class="btn btn-sm ${view === 'ledger' ? 'btn-pri' : ''}" onclick="PG.wbView='ledger';switchBatchTab('wb')">复核台账</button>
  </div>`;
  if (view === 'ledger') return toggle + ledgerTabHTML();
  const f = PG.wbFilter;
  const statuses = [...new Set(PG.findings.map((x) => x.derived_status || '待确认'))];
  const ptypes = [...new Set(PG.findings.map((x) => x.problem_type).filter(Boolean))];
  const list = applyClientSort(filteredFindings(), WB_COLUMNS, f);
  return toggle + `
    <div class="filter-bar">
      ${fItem('综合状态', `<select style="width:auto" onchange="PG.wbFilter.status=this.value;switchBatchTab('wb')">${sel(f.status, statuses, '全部')}</select>`)}
      ${fItem('问题类型', `<select style="width:auto" onchange="PG.wbFilter.ptype=this.value;switchBatchTab('wb')">${sel(f.ptype, ptypes, '全部')}</select>`)}
      ${fItem('等级', `<select style="width:auto" onchange="PG.wbFilter.sev=this.value;switchBatchTab('wb')">${sel(f.sev, ['L0', 'L1', 'L2'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="wbSearch" placeholder="标题/文件/编号" style="width:200px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.wbFilter.q=this.value;switchBatchTab('wb')}">`)}
      <div class="f-actions"><button class="btn btn-sm" onclick="PG.wbFilter={status:'',ptype:'',sev:'',q:'',sort:'',desc:false};switchBatchTab('wb')">清空</button>
      <span class="mono">${list.length} / ${PG.findings.length} 条</span></div>
    </div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_wb', WB_COLUMNS, list, f)}
    </div></div>`;
}

// ---------- 批次页：复核台账视图（review-ledger.json 落库数据） ----------
// 懒加载 + 按批次缓存
async function loadLedger(batchId) {
  try {
    PG.ledger = await api(`/api/batches/${batchId}/review-ledger`);
    PG.ledgerBatch = batchId;
  } catch (err) { PG.ledger = []; PG.ledgerBatch = batchId; }
  if (PG.batchId === batchId && PG.wbView === 'ledger') switchBatchTab('wb');
}
// 台账结论标签：外部输入处置 > retain/drop（drop 再分 调用方不可观察/不成立丢弃）
function ledgerConclTag(r) {
  if (r.disposition === 'covered') return tag('t-gray', '已被覆盖');
  if (r.disposition === 'out_of_scope') return tag('t-gray', '不在修复范围');
  if (r.decision === 'retain') return tag('t-ok', '已确认');
  let ci = {};
  try { ci = JSON.parse(r.caller_impact || '{}'); } catch {}
  if (ci.status === 'weak') return tag('t-warn', '调用方不可观察');
  return tag('t-bad', '不成立丢弃');
}
function ledgerTabHTML() {
  if (PG.ledgerBatch !== PG.batchId) {
    loadLedger(PG.batchId);
    return '<div class="empty">复核台账加载中…</div>';
  }
  const rows = PG.ledger || [];
  if (!rows.length) return '<div class="empty">本批次无复核台账（复核未产出 review-ledger.json，或老批次未重扫）</div>';
  const cnt = { retain: 0, weak: 0, drop: 0, covered: 0, scope: 0, dup: 0 };
  rows.forEach((r) => {
    if (r.disposition === 'covered') cnt.covered++;
    else if (r.disposition === 'out_of_scope') cnt.scope++;
    else if (r.decision === 'retain') cnt.retain++;
    else {
      let ci = {};
      try { ci = JSON.parse(r.caller_impact || '{}'); } catch {}
      if (ci.status === 'weak') cnt.weak++; else cnt.drop++;
    }
    if ((r.dedup_text || '').startsWith('duplicate')) cnt.dup++;
  });
  const stat = (n, label) => `<span style="text-align:center"><b style="font-size:18px">${n}</b><div style="font-size:12px;color:var(--sub)">${label}</div></span>`;
  const impactLabel = { clear_error: '调用方明确报错', potential_crash: '调用方潜在崩溃', weak: '调用方不可观察的数据偏差', not_applicable: '问题不成立' };
  return `
    <div class="card"><div class="card-b" style="display:flex;gap:28px;flex-wrap:wrap">
      ${stat(rows.length, '复核总数')}${stat(cnt.retain, '已确认')}${stat(cnt.weak, '调用方不可观察')}${stat(cnt.drop, '不成立丢弃')}${stat(cnt.covered, '已被覆盖')}${stat(cnt.scope, '不在修复范围')}${stat(cnt.dup, '直接去重')}
    </div></div>
    ${rows.map((r, i) => {
      let ci = {};
      try { ci = JSON.parse(r.caller_impact || '{}'); } catch {}
      let paths = [];
      try { paths = JSON.parse(r.trigger_paths || '[]'); } catch {}
      return `<details class="card" style="margin-bottom:8px">
      <summary style="cursor:pointer;display:flex;gap:12px;align-items:center;padding:10px 14px;list-style:none">
        <span class="mono">${String(i + 1).padStart(2, '0')}</span>
        <span class="mono" style="white-space:nowrap">${esc(r.finding_ref)}</span>
        <span style="flex:1;min-width:0"><b>${esc(r.original_title || '')}</b>
          ${r.original_symptom ? `<div style="font-size:12px;color:var(--sub)" class="clamp2">${esc(r.original_symptom)}</div>` : ''}</span>
        ${ledgerConclTag(r)}${r.problem_type ? problemTypeTag(r.problem_type) : ''}
      </summary>
      <div style="padding:0 14px 12px">
        ${r.decision_reason ? `<div style="background:#fafbfc;border-radius:6px;padding:8px 12px;margin-bottom:8px"><b>复核结论：</b>${esc(r.decision_reason)}</div>` : ''}
        ${ci.caller ? `<div class="kv" style="margin-bottom:8px">
          <div class="k">调用方影响</div><div>${esc(impactLabel[ci.status] || ci.status || '')}</div>
          <div class="k">调用方</div><div>${esc(ci.caller)}</div>
          <div class="k">调用方现象</div><div>${esc(ci.symptom || '')}</div>
        </div>` : ''}
        ${paths.length ? `<div style="margin-bottom:4px"><b>触发路线（已闭合 ${paths.length} 条）</b></div>` + paths.map((p) => `
          <div style="margin:6px 0;padding:8px 12px;border-left:3px solid var(--pri);background:#fafbfc;border-radius:0 6px 6px 0">
            <div><b>${esc(p.path_id || '')}</b> ${p.status === 'established' ? tag('t-ok', '已闭合') : esc(p.status || '')}</div>
            ${p.summary ? `<div style="margin:4px 0">${esc(p.summary)}</div>` : ''}
            ${Array.isArray(p.route) && p.route.length ? `<ol style="margin:4px 0 4px 18px">${p.route.map((s) => `<li>${esc(String(s))}</li>`).join('')}</ol>` : ''}
            ${p.result ? `<div><b>结果：</b>${esc(p.result)}</div>` : ''}
          </div>`).join('') : ''}
        ${r.dedup_text ? `<div style="margin-top:6px">${tag('t-gray', '直接去重')} <span class="mono">${esc(r.dedup_text)}</span></div>` : ''}
      </div>
    </details>`;
    }).join('')}`;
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
    <tr id="se_${caseId}_${role}"><td colspan="${anchor.cells.length}" style="background:#fafbfc">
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
PG.demoFilter = PG.demoFilter || { compile: '', dev: '', test: '', q: '', sort: '', desc: false };
function filteredDemos() {
  const f = PG.demoFilter;
  return PG.demos.filter((c) => {
    if (f.compile && (c.compile_status || '') !== f.compile) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      if (!(`${c.case_key} ${c.title || ''} ${c.finding_key || ''}`.toLowerCase().includes(q))) return false;
    }
    return true;
  });
}
// DEMO_COLUMNS 白盒 Demo 列定义（HAP 路径是批次级产物、整列雷同，不单列；详情页 Demo 信息里看）
const DEMO_COLUMNS = [
  { key: 'case_key', label: '用例', sortable: true, sortVal: (c) => c.case_key, cls: 'mono', render: (c) => `<span class="link mono" onclick="go('#/case/demo/${c.id}')">${esc(c.case_key)}</span>${c.title ? `<div style="font-size:12px;color:var(--sub)">${esc(c.title)}</div>` : ''}` },
  { key: 'finding_key', label: '关联问题', cls: 'mono', render: (c) => c.finding_id
    ? `<span class="link mono" onclick="go('#/issue/${c.finding_id}')">${esc(c.finding_key)}</span>`
    : esc(c.finding_key || '—') },
  { key: 'compile', label: '编译', sortable: true, sortVal: (c) => c.compile_status || '', render: (c) => compileTag(c.compile_status) },
  { key: 'dev', label: '开发结果', render: (c) => ccCaseCell(c, 'dev', 'demo') + confirmSub(c.dev_by, c.dev_at) },
  { key: 'test', label: '测试结果', render: (c) => ccCaseCell(c, 'test', 'demo') + confirmSub(c.test_by, c.test_at) },
];
LISTCOLS.batch_demo = { label: '批次 · 白盒 Demo', columns: DEMO_COLUMNS };
function demoTabHTML() {
  const f = PG.demoFilter;
  const list = applyClientSort(filteredDemos(), DEMO_COLUMNS, f);
  const compiles = [...new Set(PG.demos.map((c) => c.compile_status).filter(Boolean))];
  return `
    <div class="hint blue">白盒 Bug Demo：针对白盒 Finding 生成的复现 Demo（编译产物 HAP 路径见列）。开发/测试分别点选执行结果。</div>
    <div class="filter-bar">
      ${fItem('编译', `<select style="width:auto" onchange="PG.demoFilter.compile=this.value;switchBatchTab('demo')">${sel(f.compile, compiles, '全部')}</select>`)}
      ${fItem('开发结果', `<select style="width:auto" onchange="PG.demoFilter.dev=this.value;switchBatchTab('demo')">${sel(f.dev, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('测试结果', `<select style="width:auto" onchange="PG.demoFilter.test=this.value;switchBatchTab('demo')">${sel(f.test, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="demoSearch" placeholder="用例/标题/关联问题" style="width:200px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.demoFilter.q=this.value;switchBatchTab('demo')}">`)}
      <div class="f-actions"><button class="btn btn-sm" onclick="PG.demoFilter={compile:'',dev:'',test:'',q:'',sort:'',desc:false};switchBatchTab('demo')">清空</button>
      <span class="mono">${list.length} / ${PG.demos.length} 条</span></div>
    </div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_demo', DEMO_COLUMNS, list, f)}
    </div></div>`;
}

// ---------- 批次页：报告 tab（batch_reports md 原文 + 极简渲染） ----------
PG.reportState = PG.reportState || { list: null, batch: '', kind: '', content: null, loading: false };
async function loadReports() {
  const bid = PG.batchId;
  if (PG.reportState.loading) return;
  PG.reportState.loading = true;
  let list = [];
  try { list = await api(`/api/batches/${bid}/reports`); } catch {}
  PG.reportState = { list, batch: bid, kind: '', content: null, loading: false };
  if (PG.batchId !== bid || PG.batchTab !== 'report') return;
  if (list.length) selectReport(list[0].kind);
  else switchBatchTab('report');
}
async function selectReport(kind) {
  const bid = PG.batchId;
  PG.reportState.kind = kind;
  PG.reportState.content = null;
  switchBatchTab('report');
  let content = '';
  try { content = (await api(`/api/batches/${bid}/reports/${kind}`)).content || ''; }
  catch (err) { content = '加载失败：' + err.message; }
  if (PG.batchId !== bid) return;
  PG.reportState.content = content;
  if (PG.batchTab === 'report') switchBatchTab('report');
}
function reportTabHTML() {
  const st = PG.reportState;
  if (!st.list || st.batch !== PG.batchId) { loadReports(); return '<div class="empty">报告加载中…</div>'; }
  if (!st.list.length) return '<div class="empty">本批次无报告产物（.ohos-scan/ 下无 test-analysis / case-review / demo-gen / graybox 报告）</div>';
  const nav = st.list.map((r) => `<button class="btn btn-sm ${st.kind === r.kind ? 'btn-pri' : ''}" style="white-space:nowrap" onclick="selectReport('${r.kind}')">${esc(r.title)} <span class="mono">${(r.size / 1024).toFixed(0)}K</span></button>`).join('');
  const body = st.content == null
    ? '<div class="empty">加载中…</div>'
    : `<div class="card"><div class="card-b" style="font-size:13px;line-height:1.7">${mdToHTML(st.content)}</div></div>`;
  return `<div class="filter-bar">${nav}</div>${body}`;
}
// 极简 markdown 渲染（批次报告展示）：标题/表格/列表/围栏代码块/粗体/行内代码/链接。先整体转义防注入。
function mdToHTML(src) {
  const lines = String(src || '').replace(/\r\n?/g, '\n').split('\n');
  const inline = (t) => esc(t)
    .replace(/`([^`\n]+)`/g, '<code>$1</code>')
    .replace(/\*\*([^*\n]+)\*\*/g, '<b>$1</b>')
    .replace(/\[([^\]\n]+)\]\((https?:[^)\s]+)\)/g, '<a class="link" href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
  const out = [];
  let i = 0, listTag = null;
  const closeList = () => { if (listTag) { out.push(`</${listTag}>`); listTag = null; } };
  while (i < lines.length) {
    const line = lines[i];
    if (/^```/.test(line)) { // 围栏代码块
      closeList();
      const buf = [];
      i++;
      while (i < lines.length && !/^```/.test(lines[i])) buf.push(lines[i++]);
      i++;
      out.push(`<pre class="raw">${esc(buf.join('\n'))}</pre>`);
      continue;
    }
    if (/^\s*\|/.test(line) && i + 1 < lines.length && /^\s*\|[\s:|-]+\|?\s*$/.test(lines[i + 1])) { // 表格
      closeList();
      const row = (l) => l.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());
      const head = row(line);
      i += 2;
      const rows = [];
      while (i < lines.length && /^\s*\|/.test(lines[i])) rows.push(row(lines[i++]));
      out.push(`<table><tr>${head.map((c) => `<th>${inline(c)}</th>`).join('')}</tr>` +
        rows.map((r) => `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join('')}</tr>`).join('') + '</table>');
      continue;
    }
    const h = line.match(/^(#{1,4})\s+(.*)$/); // 标题
    if (h) {
      closeList();
      const lv = h[1].length;
      out.push(`<div style="font-size:${lv === 1 ? 18 : lv === 2 ? 16 : 14}px;font-weight:600;margin:${lv <= 2 ? '14px' : '8px'} 0 6px">${inline(h[2])}</div>`);
      i++;
      continue;
    }
    const ulm = line.match(/^\s*[-*]\s+(.*)$/); // 无序列表
    const olm = line.match(/^\s*\d+[.、]\s+(.*)$/); // 有序列表
    if (ulm || olm) {
      const want = ulm ? 'ul' : 'ol';
      if (listTag !== want) { closeList(); out.push(`<${want} style="margin:4px 0 4px 18px">`); listTag = want; }
      out.push(`<li>${inline((ulm || olm)[1])}</li>`);
      i++;
      continue;
    }
    closeList();
    if (line.trim()) out.push(`<p style="margin:4px 0;white-space:pre-wrap">${inline(line)}</p>`);
    i++;
  }
  closeList();
  return out.join('');
}

// ---------- 批次页：黑盒用例 tab（按模块分组） ----------
PG.bbFilter = PG.bbFilter || { module: '', level: '', dev: '', test: '', q: '', sort: '', desc: false };
// 列表筛选（用例详情上一条/下一条沿用同口径）
function filteredBbs() {
  const f = PG.bbFilter;
  return PG.bbs.filter((c) => {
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
}
// BB_COLUMNS 黑盒用例列定义
const BB_COLUMNS = [
  { key: 'case_key', label: '用例', sortable: true, sortVal: (c) => c.case_key, cls: 'mono', thStyle: 'width:90px', render: (c) => `<span class="link mono" onclick="go('#/case/blackbox/${c.id}')">${esc(c.case_key)}</span>` },
  { key: 'title', label: '标题', sortable: true, sortVal: (c) => c.title, cls: 'desc-cell', title: (c) => c.title, render: (c) => `<div class="clamp2">${esc(c.title)}</div>` },
  { key: 'module', label: '模块', sortable: true, sortVal: (c) => c.module_code || '', thStyle: 'width:190px', title: (c) => c.module_name || '', render: (c) => `<div style="font-size:12px">${esc(c.module_name || '—')}</div>${c.module_code ? `<div class="mono">${esc(c.module_code)}</div>` : ''}` },
  { key: 'level', label: '等级', sortable: true, sortVal: (c) => c.level || '', thStyle: 'width:60px', render: (c) => severityTag(c.level) },
  { key: 'compile', label: 'Demo 编译', thStyle: 'width:90px', render: (c) => compileTag(c.compile_status) },
  { key: 'dev', label: '开发结果', thStyle: 'width:150px', render: (c) => ccCaseCell(c, 'dev', 'blackbox') + confirmSub(c.dev_by, c.dev_at) },
  { key: 'test', label: '测试结果', thStyle: 'width:150px', render: (c) => ccCaseCell(c, 'test', 'blackbox') + confirmSub(c.test_by, c.test_at) },
];
LISTCOLS.batch_bb = { label: '批次 · 黑盒用例', columns: BB_COLUMNS, tableCls: 'fixed-tbl' };
function bbTabHTML() {
  const f = PG.bbFilter;
  const list = applyClientSort(filteredBbs(), BB_COLUMNS, f);
  const modules = [...new Set(PG.bbs.map((c) => `${c.module_code || '未分组'} ${c.module_name || ''}`.trim()))];
  const levels = [...new Set(PG.bbs.map((c) => c.level).filter(Boolean))];
  const groups = {};
  list.forEach((c) => {
    const k = `${c.module_code || '未分组'} ${c.module_name || ''}`.trim();
    (groups[k] = groups[k] || []).push(c);
  });
  const blocks = Object.entries(groups).map(([g, gs]) => `
    <div class="subttl">${esc(g)} <span class="tag t-gray">${gs.length} 用例</span></div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_bb', BB_COLUMNS, gs, null)}
    </div></div>`).join('');
  return `
    <div class="filter-bar">
      ${fItem('模块', `<select style="width:auto" onchange="PG.bbFilter.module=this.value;switchBatchTab('bb')">${sel(f.module, modules, '全部')}</select>`)}
      ${fItem('等级', `<select style="width:auto" onchange="PG.bbFilter.level=this.value;switchBatchTab('bb')">${sel(f.level, levels, '全部')}</select>`)}
      ${fItem('开发结果', `<select style="width:auto" onchange="PG.bbFilter.dev=this.value;switchBatchTab('bb')">${sel(f.dev, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('测试结果', `<select style="width:auto" onchange="PG.bbFilter.test=this.value;switchBatchTab('bb')">${sel(f.test, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="bbSearch" placeholder="用例/标题" style="width:180px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.bbFilter.q=this.value;switchBatchTab('bb')}">`)}
      <div class="f-actions" style="align-self:flex-end"><button class="btn btn-sm" onclick="PG.bbFilter={module:'',level:'',dev:'',test:'',q:'',sort:'',desc:false};switchBatchTab('bb')">清空</button>
      <span class="mono">${list.length} / ${PG.bbs.length} 条</span></div>
    </div>
    ${blocks || '<div class="card"><div class="empty">暂无数据</div></div>'}`;
}

// ---------- 批次页：灰盒用例 tab（按类分组） ----------
PG.gbFilter = PG.gbFilter || { cls: '', dev: '', test: '', q: '', sort: '', desc: false };
// 列表筛选（用例详情上一条/下一条沿用同口径）
function filteredGbs() {
  const f = PG.gbFilter;
  return PG.gbs.filter((c) => {
    if (f.cls && (c.class_code || '未分组') !== f.cls) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      if (!(`${c.case_key} ${c.title || ''}`.toLowerCase().includes(q))) return false;
    }
    return true;
  });
}
// GB_COLUMNS 灰盒用例列定义
const GB_COLUMNS = [
  { key: 'case_key', label: '用例', sortable: true, sortVal: (c) => c.case_key, cls: 'mono', thStyle: 'width:130px', render: (c) => `<span class="link mono" onclick="go('#/case/graybox/${c.id}')">${esc(c.case_key)}</span>` },
  { key: 'title', label: '场景', sortable: true, sortVal: (c) => c.title, cls: 'desc-cell', title: (c) => c.title, render: (c) => `<div class="clamp2">${esc(c.title)}</div>` },
  { key: 'class', label: '归属类', cls: 'mono', thStyle: 'width:230px', title: (c) => { let n = ''; try { n = JSON.parse(c.raw || '{}').class_name || ''; } catch {} return n || c.class_code || ''; }, render: (c) => { let n = ''; try { n = JSON.parse(c.raw || '{}').class_name || ''; } catch {} return esc(n || c.class_code || '—'); } },
  { key: 'dev', label: '开发结果', thStyle: 'width:150px', render: (c) => ccCaseCell(c, 'dev', 'graybox') + confirmSub(c.dev_by, c.dev_at) },
  { key: 'test', label: '测试结果', thStyle: 'width:150px', render: (c) => ccCaseCell(c, 'test', 'graybox') + confirmSub(c.test_by, c.test_at) },
];
LISTCOLS.batch_gb = { label: '批次 · 灰盒用例', columns: GB_COLUMNS, tableCls: 'fixed-tbl' };
function gbTabHTML() {
  const f = PG.gbFilter;
  const list = applyClientSort(filteredGbs(), GB_COLUMNS, f);
  const classes = [...new Set(PG.gbs.map((c) => c.class_code || '未分组'))];
  const groups = {};
  list.forEach((c) => {
    const k = c.class_code || '未分组';
    (groups[k] = groups[k] || []).push(c);
  });
  const blocks = Object.entries(groups).map(([g, gs]) => `
    <div class="subttl">${esc(g)} <span class="tag t-gray">${gs.length} 用例</span></div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_gb', GB_COLUMNS, gs, null)}
    </div></div>`).join('');
  return `
    <div class="hint blue">灰盒集成测试：用例编号 GB-C&lt;类&gt;-NNN，按类分组。点用例编号查看详情。</div>
    <div class="filter-bar">
      ${fItem('类', `<select style="width:auto" onchange="PG.gbFilter.cls=this.value;switchBatchTab('gb')">${sel(f.cls, classes, '全部')}</select>`)}
      ${fItem('开发结果', `<select style="width:auto" onchange="PG.gbFilter.dev=this.value;switchBatchTab('gb')">${sel(f.dev, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('测试结果', `<select style="width:auto" onchange="PG.gbFilter.test=this.value;switchBatchTab('gb')">${sel(f.test, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="gbSearch" placeholder="用例/场景" style="width:180px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.gbFilter.q=this.value;switchBatchTab('gb')}">`)}
      <div class="f-actions" style="align-self:flex-end"><button class="btn btn-sm" onclick="PG.gbFilter={cls:'',dev:'',test:'',q:'',sort:'',desc:false};switchBatchTab('gb')">清空</button>
      <span class="mono">${list.length} / ${PG.gbs.length} 条</span></div>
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
        ${prev ? `<button class="btn btn-sm" onclick="navGuard('#/issue/${prev.id}')">‹ 上一条</button>` : '<button class="btn btn-sm" disabled>‹ 上一条</button>'}
        ${next ? `<button class="btn btn-sm" onclick="navGuard('#/issue/${next.id}')">下一条 ›</button>` : '<button class="btn btn-sm" disabled>下一条 ›</button>'}
        ${idx >= 0 ? `<span class="mono">${idx + 1} / ${nav.length}</span>` : ''}
        <b style="font-size:17px">${esc(x.finding_key)}</b>
        ${problemTypeTag(x.problem_type)}${x.dev_severity ? severityTag(x.dev_severity) : ''}${statusTag(x.derived_status)}
        ${x.needs_review ? `<span title="扫描产物已更新且此前已有确认，请重新复核（任一方重新确认后标记消失）">${tag('t-warn', '需复核')}</span>` : ''}
        ${x.family_title ? tag('t-purple', '问题族 · ' + x.family_title) : ''}
        ${canDev() ? `<button class="btn btn-sm" onclick="openFamilyModal()">${x.family_title ? '调整问题族' : '挂入问题族'}</button>` : ''}
      </div>
      <div class="card"><div class="card-b">
        <b style="font-size:15px">${esc(x.title)}</b>
        <div style="margin-top:6px;font-size:13px;color:var(--sub);display:flex;gap:8px;align-items:center;flex-wrap:wrap">
          归属：<span class="link" onclick="go('#/batch/${x.batch_id}')"><b>${esc(x.library_name || '')}</b></span>
          ${x.project_type ? tag('t-pri', x.project_type.toUpperCase()) : ''}
          ${tag('t-gray', { crash: '白盒·崩溃线', malfunction: '白盒·功能异常线', case_found: '用例转出' }[x.problem_type] || '白盒')}
          <span class="mono">${esc([x.framework_version, x.branch_name].filter(Boolean).join(' · '))}</span>
        </div>
        ${x.file ? `<div class="mono" style="margin-top:4px">${esc(x.file)}${x.line ? ':' + x.line : ''}${x.symbol ? ' · ' + esc(x.symbol) : ''}</div>` : ''}
        ${x.problem_type === 'case_found' ? `<div style="margin-top:6px;font-size:13px;color:var(--sub)">来源：${x.source_case_key
          ? `<span class="link" onclick="go('#/case/${x.source_case_type}/${x.source_case_id}')">用例 ${esc(x.source_case_key)}</span>` : '用例'}
          测试不通过转出${x.test_confirmed_by ? ' · ' + esc(x.test_confirmed_by) : ''}${x.test_confirmed_at ? ' · ' + fmtTime(x.test_confirmed_at) : ''}</div>` : ''}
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
// 折叠的原始 JSON 备查块（结构化渲染之后附在末尾）
function rawDetailsHTML(raw) {
  if (!raw || raw === '{}') return '';
  return `<details style="margin-top:4px"><summary style="cursor:pointer;color:var(--sub);font-size:13px">原始 JSON</summary>
    <div class="card"><div class="card-b">${rawToHTML(raw)}</div></div></details>`;
}
// Finding raw 结构化渲染：对齐 VOD-SCAN 白盒结果页的分区（中文标题 + 结构列表）。
// 识别不出 Finding v2 结构（兜底清单式产物）时回退原文平铺。
function findingSectionsHTML(raw) {
  let o = null;
  try { o = JSON.parse(raw || ''); } catch {}
  if (!o || typeof o !== 'object' || Array.isArray(o)) return rawToHTML(raw);
  const has = (v) => v != null && v !== '' && !(Array.isArray(v) && v.length === 0);
  const known = ['_review', 'description', 'feature', 'affected_api', 'affected_scope', 'user_scenario', 'user_symptom',
    'expected_behavior', 'actual_behavior', 'root_cause', 'call_chain', 'fix_plan', 'evidence',
    'external_validation', 'verification', 'static_boundary', 'open_questions'];
  if (!known.some((k) => has(o[k]))) return rawToHTML(raw);
  const p = (v) => `<p style="margin:0 0 6px;white-space:pre-wrap">${esc(String(v))}</p>`;
  const kv = (k, v) => `<div class="k">${k}</div><div>${v}</div>`;
  const locOf = (x) => (x && (x.file || x.symbol))
    ? `<div class="mono">${esc(x.file || '')}${x.line ? ':' + x.line : ''}${x.symbol ? ' · ' + esc(String(x.symbol)) : ''}</div>` : '';
  const strOf = (s) => esc(typeof s === 'object' && s !== null ? JSON.stringify(s) : String(s));
  const secs = [];
  const sec = (title, body) => { if (body) secs.push(`<div class="card"><div class="card-h"><b>${title}</b></div><div class="card-b">${body}</div></div>`); };
  // 1 独立复核路径（AI 复核结论 + 闭合触发路线）
  const rv = o._review;
  if (rv && typeof rv === 'object') {
    let h = '';
    let meta = '';
    if (has(rv.evidence_level)) meta += kv('证据等级', esc(String(rv.evidence_level)));
    if (rv.trigger_path_count != null) meta += kv('闭合触发路线', esc(String(rv.trigger_path_count)) + ' 条');
    if (meta) h += `<div class="kv">${meta}</div>`;
    if (has(rv.decision_reason)) h += p(rv.decision_reason);
    if (Array.isArray(rv.trigger_paths)) {
      h += rv.trigger_paths.map((tp) => `<div style="margin-top:8px;padding:8px 12px;border-left:3px solid var(--pri);background:#fafbfc;border-radius:0 6px 6px 0">
        <div><b>${esc(tp.path_id || '')}</b> ${tp.status === 'established' ? tag('t-ok', '已闭合') : esc(tp.status || '')}</div>
        ${has(tp.summary) ? `<div style="margin:4px 0">${esc(tp.summary)}</div>` : ''}
        ${Array.isArray(tp.route) && tp.route.length ? `<ol style="margin:4px 0 4px 18px">${tp.route.map((s) => `<li>${strOf(s)}</li>`).join('')}</ol>` : ''}
        ${has(tp.result) ? `<div><b>结果：</b>${esc(tp.result)}</div>` : ''}
      </div>`).join('');
    }
    sec('独立复核路径', h);
  }
  // 2 问题描述
  if (has(o.description)) sec('问题描述', p(o.description));
  // 3 功能、API 与影响范围
  if (has(o.feature) || has(o.affected_api) || has(o.affected_scope)) {
    const ft = o.feature || {}, ap = o.affected_api || {};
    let rows = '';
    if (has(ft.module_name)) rows += kv('模块', esc(ft.module_name) + (ft.module_id ? ` <span class="mono">${esc(ft.module_id)}</span>` : ''));
    if (has(ft.feature_name)) rows += kv('功能点', esc(ft.feature_name));
    if (has(ap.name)) rows += kv('受影响 API', `<span class="mono">${esc(ap.name)}</span>` + (ap.kind ? ` ${tag('t-gray', ap.kind)}` : ''));
    if (has(ap.signature)) rows += kv('API 签名', `<span class="mono">${esc(ap.signature)}</span>`);
    if (Array.isArray(o.affected_scope) && o.affected_scope.length) rows += kv('影响范围', esc(o.affected_scope.join('、')));
    sec('功能、API 与影响范围', `<div class="kv">${rows}</div>`);
  }
  // 4 用户场景
  if (has(o.user_scenario)) sec('用户场景', p(o.user_scenario));
  // 5 预期与实际（含用户现象）
  if (has(o.user_symptom) || has(o.expected_behavior) || has(o.actual_behavior)) {
    let rows = '';
    if (has(o.user_symptom)) rows += kv('用户现象', p(o.user_symptom));
    if (has(o.expected_behavior)) rows += kv('预期', p(o.expected_behavior));
    if (has(o.actual_behavior)) rows += kv('实际', p(o.actual_behavior));
    sec('预期与实际', `<div class="kv">${rows}</div>`);
  }
  // 6 根因
  if (has(o.root_cause)) sec('根因', p(o.root_cause));
  // 7 调用链（按 order 排序，[角色] symbol · file:line + 说明）
  if (Array.isArray(o.call_chain) && o.call_chain.length) {
    const items = [...o.call_chain].sort((a, b) => (a.order || 0) - (b.order || 0));
    sec('调用链', `<ol style="margin:0 0 0 18px">${items.map((s) => `<li style="margin-bottom:8px">
      <div>${s.role ? tag('t-gray', s.role) + ' ' : ''}<b>${esc(s.symbol || '')}</b></div>
      ${locOf(s)}
      ${has(s.description) ? `<div>${esc(s.description)}</div>` : ''}
    </li>`).join('')}</ol>`);
  }
  // 8 修复方案（主修复 + 补充修复 + 为何有效/副作用）
  const fp = o.fix_plan;
  if (fp && typeof fp === 'object') {
    const fixOne = (f) => `<div style="margin-bottom:10px">
      <div>${esc(f.change || '')}</div>
      ${locOf(f)}
      ${has(f.reason) ? `<div><b>理由：</b>${esc(f.reason)}</div>` : ''}
      ${has(f.scope_or_limitation) ? `<div><b>限制：</b>${esc(f.scope_or_limitation)}</div>` : ''}
    </div>`;
    let h = '';
    if (fp.primary_fix && has(fp.primary_fix.change)) h += '<div style="margin-bottom:4px"><b>主修复</b></div>' + fixOne(fp.primary_fix);
    if (Array.isArray(fp.additional_fixes) && fp.additional_fixes.length)
      h += '<div style="margin:6px 0 4px"><b>补充修复</b></div>' + fp.additional_fixes.map(fixOne).join('');
    if (has(fp.why_it_works)) h += `<div><b>为何有效：</b>${esc(fp.why_it_works)}</div>`;
    if (has(fp.side_effects_or_limitations)) h += `<div style="margin-top:4px"><b>副作用/限制：</b>${esc(fp.side_effects_or_limitations)}</div>`;
    sec('修复方案', h);
  }
  // 9 源码证据（facts + 推理）
  const ev = o.evidence;
  if (ev && typeof ev === 'object' && ((Array.isArray(ev.facts) && ev.facts.length) || has(ev.reasoning))) {
    let h = (ev.facts || []).map((f) => `<div style="margin-bottom:8px">
      <div>${f.role ? tag('t-gray', f.role) + ' ' : ''}<span class="mono">${esc(f.statement || '')}</span></div>
      ${locOf(f)}
      ${has(f.reasoning) ? `<div>${esc(f.reasoning)}</div>` : ''}
    </div>`).join('');
    if (has(ev.reasoning)) h += `<div><b>推理：</b>${esc(ev.reasoning)}</div>`;
    sec('源码证据', h);
  }
  // 10 功能异常外部验证条件
  if (has(o.external_validation)) {
    sec('功能异常外部验证条件', typeof o.external_validation === 'object'
      ? `<div class="kv">${Object.entries(o.external_validation).map(([k, v]) => kv(k, strOf(v))).join('')}</div>`
      : p(o.external_validation));
  }
  // 11 修复验证（是否需真机 + 步骤 + 断言）
  const vf = o.verification;
  if (vf && typeof vf === 'object') {
    let h = '';
    if (vf.runtime_required != null) h += `<div class="kv">${kv('验证方式', vf.runtime_required ? '需真机运行验证' : '静态验证即可')}</div>`;
    if (Array.isArray(vf.steps) && vf.steps.length) h += `<div style="margin:6px 0 2px"><b>步骤</b></div><ol style="margin:0 0 6px 18px">${vf.steps.map((s) => `<li>${strOf(s)}</li>`).join('')}</ol>`;
    if (Array.isArray(vf.expected_assertions) && vf.expected_assertions.length) h += `<div style="margin:6px 0 2px"><b>预期断言</b></div><ul style="margin:0 0 0 18px">${vf.expected_assertions.map((s) => `<li>${strOf(s)}</li>`).join('')}</ul>`;
    sec('修复验证', h);
  }
  // 12 静态结论边界
  if (has(o.static_boundary)) sec('静态结论边界', p(o.static_boundary));
  // 13 待确认问题
  if (Array.isArray(o.open_questions) && o.open_questions.length)
    sec('待确认问题', `<ul style="margin:0 0 0 18px">${o.open_questions.map((s) => `<li>${strOf(s)}</li>`).join('')}</ul>`);
  if (!secs.length) return rawToHTML(raw);
  return secs.join('') + rawDetailsHTML(raw);
}
// 白盒 Demo raw 结构化渲染：前置条件/操作步骤/预期结果等（对齐 VOD-SCAN 复现用例卡）。
// 兼容两种产物：① bug-demo-cases/items/*.json（affected_api/steps/expected_behavior/
// known_actual_behavior/demo_readiness/wiring.demo_files）；② testCases.ts（testSteps/
// expectedResult/normalExpected/reproObservation）。
function demoBodyHTML(c) {
  let o = null;
  try { o = JSON.parse(c.raw || ''); } catch {}
  const rawFallback = (c.raw && c.raw !== '{}')
    ? `<div class="card"><div class="card-h"><b>原始数据</b></div><div class="card-b">${rawToHTML(c.raw)}</div></div>` : '';
  if (!o || typeof o !== 'object' || Array.isArray(o)) return rawFallback;
  const has = (v) => v != null && v !== '' && !(Array.isArray(v) && v.length === 0);
  const steps = Array.isArray(o.testSteps) ? o.testSteps : (Array.isArray(o.steps) ? o.steps : []);
  const expected = o.expectedResult || o.expected_behavior;
  const known = o.reproObservation || o.known_actual_behavior;
  const readiness = o.demo_readiness && typeof o.demo_readiness === 'object' ? o.demo_readiness : null;
  const wiring = o.wiring && typeof o.wiring === 'object' ? o.wiring : null;
  if (!['preconditions', 'expectedResult', 'expected_behavior', 'normalExpected', 'reproObservation', 'known_actual_behavior', 'affected_api'].some((k) => has(o[k])) && !steps.length && !readiness) return rawFallback;
  const kv = (k, v) => `<div class="k">${k}</div><div>${v}</div>`;
  const text = (v) => Array.isArray(v)
    ? `<ul style="margin:0 0 0 18px">${v.map((s) => `<li>${esc(String(s))}</li>`).join('')}</ul>`
    : `<div style="white-space:pre-wrap">${esc(String(v))}</div>`;
  const readyMap = { runtime_pending: '待设备验证', blocked: '接线受阻', ready: '已生成' };
  let rows = '';
  if (readiness && (readiness.status || readiness.reason))
    rows += kv('用例状态', (readiness.status ? tag(readiness.status === 'ready' ? 't-ok' : readiness.status === 'blocked' ? 't-bad' : 't-warn', readyMap[readiness.status] || readiness.status) : '') + (readiness.reason ? ` ${esc(readiness.reason)}` : ''));
  if (has(o.moduleName)) rows += kv('模块', esc(o.moduleName) + (o.moduleCode ? ` <span class="mono">${esc(o.moduleCode)}</span>` : ''));
  if (has(o.affected_api)) rows += kv('公开 API', `<span class="mono">${esc(o.affected_api)}</span>`);
  if (has(o.preconditions)) rows += kv('前置条件', text(o.preconditions));
  if (steps.length) {
    rows += kv('操作步骤', `<table><tr><th>#</th><th>操作</th><th>检查点</th></tr>` +
      steps.map((s, i) => `<tr><td>${i + 1}</td><td>${esc(s.action || '')}</td><td>${esc(s.checkpoint || '')}</td></tr>`).join('') + `</table>`);
  }
  if (has(expected)) rows += kv('预期结果', text(expected));
  if (has(o.normalExpected)) rows += kv('正常预期', text(o.normalExpected));
  if (has(known)) rows += kv(has(o.reproObservation) ? '复现观察' : '扫描判断', text(known));
  if (has(o.postconditions)) rows += kv('后置条件', text(o.postconditions));
  if (wiring && Array.isArray(wiring.demo_files) && wiring.demo_files.length)
    rows += kv('Demo 文件', `<ul style="margin:0 0 0 18px">${wiring.demo_files.map((f) => `<li><span class="mono">${esc(String(f))}</span></li>`).join('')}</ul>`);
  return `<div class="card"><div class="card-h"><b>复现用例内容（VOD-SCAN bug_demo）</b></div><div class="card-b"><div class="kv" style="grid-template-columns:110px 1fr">${rows}</div></div></div>`
    + rawDetailsHTML(c.raw);
}
// 灰盒用例 raw 结构化渲染（graybox-cases.json 快照：归属类/风险类别/公开API/触发步骤/预期/失败表现/用例页面）；
// md 表格兜底产物（raw 是 markdown 行，非 JSON）回退原文。
function grayboxBodyHTML(c) {
  let o = null;
  try { o = JSON.parse(c.raw || ''); } catch {}
  const fallback = `<div class="card"><div class="card-h"><b>灰盒用例原文</b></div><div class="card-b">${rawToHTML(c.raw)}</div></div>`;
  if (!o || typeof o !== 'object' || Array.isArray(o)) return fallback;
  const has = (v) => v != null && v !== '';
  const kv = (k, v) => `<div class="k">${k}</div><div>${v}</div>`;
  let rows = '';
  if (has(o.class_name) || c.class_code) rows += kv('归属类', esc(o.class_name || '') + (c.class_code ? ` <span class="mono">${esc(c.class_code)}</span>` : ''));
  if (has(o.risk_category)) rows += kv('风险类别', esc(o.risk_category));
  if (has(o.public_api)) rows += kv('公开 API', `<span class="mono">${esc(o.public_api)}</span>`);
  if (has(o.trigger)) rows += kv('触发步骤', `<div style="white-space:pre-wrap">${esc(o.trigger)}</div>`);
  if (has(o.expected_result)) rows += kv('预期结果', `<div style="white-space:pre-wrap">${esc(o.expected_result)}</div>`);
  if (has(o.failure_result)) rows += kv('失败表现', `<div style="white-space:pre-wrap">${esc(o.failure_result)}</div>`);
  if (has(o.page_path)) rows += kv('用例页面', `<span class="mono">${esc(o.page_path)}</span>`);
  if (!rows) return fallback;
  return `<div class="card"><div class="card-h"><b>灰盒用例（VOD-SCAN graybox-cases.json）</b></div><div class="card-b"><div class="kv" style="grid-template-columns:110px 1fr">${rows}</div></div></div>`
    + rawDetailsHTML(c.raw);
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
        ${findingSectionsHTML(x.raw)}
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
          ${isDev ? kvRow('问题类型', esc(x.dev_problem_type)) + kvRow('问题类型分析', esc(x.dev_ptype_analysis))
            + kvRow('问题影响分析', esc(x.dev_impact_analysis)) + kvRow('问题等级', esc(x.dev_severity))
            + kvRow('根因分析', esc(x.dev_root_cause)) + kvRow('修复优先级分析', esc(x.dev_priority_analysis))
            + kvRow('修复方案', esc(x.dev_fix_plan)) + kvRow('相关资料', refLinksHTML(x.dev_ref_links)) : ''}
          ${kvRow(isDev ? '说明' : '备注', esc(note))}
        </div>`;
    }
    // 内联编辑（预填当前值；类型兼容英文产物值；「用例发现」是系统来源标记不可选——来源看标题行的来源线 tag）
    const tmap = { crash: '崩溃', malfunction: '功能异常' };
    const curType = tmap[x.dev_problem_type] || x.dev_problem_type || '';
    const sevs = ['', 'L0', 'L1', 'L2']
      .map((o) => `<option value="${o}" ${o === (x.dev_severity || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('');
    return `<div class="subttl">${title} ${done ? verdictTag(verdict) : tag('t-warn', '待确认')}
        ${by ? `<span class="mono" style="font-weight:400"> ${esc(by)} · ${fmtTime(at)}</span>` : ''}</div>
      <div class="f-row"><label>判定</label>
        <select id="ic_${role}_verdict">${['是问题', '非问题', '待确认'].map((o) => `<option ${o === (verdict || '待确认') ? 'selected' : ''}>${o}</option>`).join('')}</select></div>
      ${isDev ? `<div class="f-row"><label>问题类型</label>${ptypeSelectHTML('ic_dev_ptype', curType)}</div>
      <div class="f-row"><label>问题类型分析</label><textarea id="ic_dev_ptype_analysis" placeholder="为什么属于该类型（可选）">${esc(x.dev_ptype_analysis || '')}</textarea></div>
      <div class="f-row"><label>问题影响分析</label><textarea id="ic_dev_impact_analysis" placeholder="影响范围/表现（可选）">${esc(x.dev_impact_analysis || '')}</textarea></div>
      <div class="f-row"><label>问题等级</label><select id="ic_dev_sev">${sevs}</select></div>
      <div class="f-row"><label>根因分析</label><textarea id="ic_dev_cause" placeholder="问题根因（可选）">${esc(x.dev_root_cause || '')}</textarea></div>
      <div class="f-row"><label>修复优先级分析</label><textarea id="ic_dev_priority_analysis" placeholder="修复紧急度/依赖（可选）">${esc(x.dev_priority_analysis || '')}</textarea></div>
      <div class="f-row"><label>修复方案</label><textarea id="ic_dev_fix_plan" placeholder="拟采用的修复思路（可选）">${esc(x.dev_fix_plan || '')}</textarea></div>
      <div class="f-row"><label>相关资料</label><textarea id="ic_dev_links" placeholder="链接/资料，每行一条（可选）">${esc(x.dev_ref_links || '')}</textarea></div>` : ''}
      <div class="f-row"><label>${isDev ? '说明' : '备注'}</label><textarea id="ic_${role}_note">${esc(note || '')}</textarea></div>
      <button class="btn btn-pri btn-sm" onclick="issueConfirmSave('${role}')">${done ? '修改确认' : '保存确认'}</button>`;
  };
  // 白盒问题只保留开发确认（2026-09-23 用户定：白盒由开发单侧确认）
  return `<div class="card" data-confirm><div class="card-h"><b>问题确认</b></div><div class="card-b">
    ${sec('dev', '开发确认')}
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
    body.root_cause = document.getElementById('ic_dev_cause').value.trim();
    body.ref_links = document.getElementById('ic_dev_links').value.trim();
    body.ptype_analysis = document.getElementById('ic_dev_ptype_analysis').value.trim();
    body.impact_analysis = document.getElementById('ic_dev_impact_analysis').value.trim();
    body.priority_analysis = document.getElementById('ic_dev_priority_analysis').value.trim();
    body.fix_plan = document.getElementById('ic_dev_fix_plan').value.trim();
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
            <a class="mono" href="${esc(c.commit_url)}" target="_blank" rel="noopener noreferrer" title="查看 commit 详情">${sha8(c.sha)}</a><span>${esc(aliasName(c.author_name))} · ${fmtTime(c.committed_at)}</span>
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
    ${canDev() ? `<div style="margin-bottom:16px"><button class="btn btn-sm btn-pri" onclick="openLinkGroup('${x.id}','${jsStr(x.finding_key)}')">+ 关联修复组</button></div>` : ''}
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
    // 批次上下文与用例列表只依赖 c.batch_id，并发拉取（库信息依赖批次，最后补一轮）
    const batchP = api(`/api/batches/${c.batch_id}`).catch(() => null);
    // 上一条/下一条：同类型同批次用例列表内导航（缓存批次变了自动重取）
    const typeCache = { demo: 'demos', blackbox: 'bbs', graybox: 'gbs' }[typ];
    let listP = null;
    if (PG.caseListBatch !== c.batch_id || PG.caseListType !== typ || !PG.caseList) {
      if (PG.caseListBatch === c.batch_id && typeCache && PG[typeCache]) {
        PG.caseList = PG[typeCache]; // 复用批次页缓存
      } else {
        listP = api(`/api/batches/${c.batch_id}/cases?tab=${typ}`).catch(() => []);
      }
      PG.caseListBatch = c.batch_id; PG.caseListType = typ;
    }
    const caseBatch = await batchP;
    const caseLib = caseBatch ? await api(`/api/libraries/${caseBatch.library_id}`).catch(() => null) : null;
    if (listP) PG.caseList = await listP;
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
      let ro = {};
      try { ro = JSON.parse(c.raw || '{}'); } catch {}
      const has = (v) => v != null && v !== '' && !(Array.isArray(v) && v.length === 0);
      const arrText = (v) => Array.isArray(v) ? v.join('、') : String(v);
      main = `
        <div class="card"><div class="card-h"><b>用例内容（VOD-SCAN test-cases.json）</b></div><div class="card-b">
        <div class="kv" style="grid-template-columns:110px 1fr">
          ${c.module_name ? `<div class="k">模块</div><div>${esc(c.module_name)} <span class="mono">${esc(c.module_code || '')}</span></div>` : ''}
          ${has(ro.caseType) ? `<div class="k">用例类型</div><div>${esc(arrText(ro.caseType))}</div>` : ''}
          ${has(ro.assertionStrength) ? `<div class="k">断言强度</div><div>${esc(arrText(ro.assertionStrength))}</div>` : ''}
          ${has(ro.coveredApis) ? `<div class="k">覆盖 API</div><div class="mono">${esc(arrText(ro.coveredApis))}</div>` : ''}
          ${has(ro.defectClasses) ? `<div class="k">缺陷类别</div><div>${esc(arrText(ro.defectClasses))}</div>` : ''}
          ${has(ro.preconditions) ? `<div class="k">前置条件</div><div style="white-space:pre-wrap">${esc(arrText(ro.preconditions))}</div>` : ''}
        </div>
        <table><tr><th>#</th><th>操作</th><th>检查点</th></tr>
          ${steps.map((s, i) => `<tr><td>${i + 1}</td><td>${esc(s.action || '')}</td><td>${esc(s.checkpoint || '')}</td></tr>`).join('') || emptyRow(3)}
        </table>
        <div style="padding:12px 18px 4px;font-size:13px"><b>预期结果：</b>${esc(c.expected_result || '—')}</div>
        ${has(ro.postconditions) ? `<div style="padding:0 18px 12px;font-size:13px"><b>后置条件：</b>${esc(arrText(ro.postconditions))}</div>` : ''}
        </div></div>`;
    } else if (typ === 'demo') {
      main = `
        <div class="card"><div class="card-h"><b>Demo 信息</b></div><div class="card-b">
        <div class="kv">
          <div class="k">关联问题</div><div>${c.finding_id
            ? `<span class="link mono" onclick="go('#/issue/${c.finding_id}')">${esc(c.finding_key)}</span>`
            : `<span class="mono">${esc(c.finding_key || '—')}</span>`}</div>
          <div class="k">编译状态</div><div>${compileTag(c.compile_status)}</div>
          <div class="k">HAP 产物</div><div class="mono">${esc(c.hap_path || '—')}</div>
        </div></div></div>
        ${demoBodyHTML(c)}`;
    } else {
      main = grayboxBodyHTML(c);
    }
    const failed = c.dev_result === '不通过' || c.test_result === '不通过';
    renderIntoS(_s, `
      <div style="display:flex;gap:12px;align-items:center;margin-bottom:14px;flex-wrap:wrap">
        <button class="btn btn-sm" onclick="go('#/batch/${c.batch_id}')">← 返回</button>
        ${prev ? `<button class="btn btn-sm" onclick="navGuard('#/case/${typ}/${prev.id}')">‹ 上一条</button>` : '<button class="btn btn-sm" disabled>‹ 上一条</button>'}
        ${next ? `<button class="btn btn-sm" onclick="navGuard('#/case/${typ}/${next.id}')">下一条 ›</button>` : '<button class="btn btn-sm" disabled>下一条 ›</button>'}
        ${idx >= 0 ? `<span class="mono">${idx + 1} / ${nav.length}</span>` : ''}
        <b style="font-size:17px">${esc(c.case_key)}</b>
        ${tag('t-pri', caseTypeName[typ] || typ)}${severityTag(c.level)}${compileTag(c.compile_status)}
        ${failed ? tag('t-bad', '存在不通过') : ''}
      </div>
      <div class="card"><div class="card-b">
        <b style="font-size:15px">${esc(c.title || c.case_key)}</b>
        <div style="margin-top:6px;font-size:13px;color:var(--sub);display:flex;gap:8px;align-items:center;flex-wrap:wrap">
          归属：<span class="link" onclick="go('#/batch/${c.batch_id}')"><b>${esc(caseLib ? caseLib.name : '')}</b></span>
          ${caseLib && caseLib.project_type ? tag('t-pri', caseLib.project_type.toUpperCase()) : ''}
          ${tag('t-gray', { demo: '白盒 Demo', blackbox: '黑盒用例', graybox: '灰盒用例' }[typ] || typ)}
          <span class="mono">${esc(caseBatch ? [caseBatch.framework_version, caseBatch.branch_name].filter(Boolean).join(' · ') : '')}</span>
        </div>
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
// 用例吸顶确认面板：测试在上、开发在下（2026-09-23 用户定），两节均可折叠/展开（details，默认展开）
function caseConfirmPanel(c, typ) {
  const sec = (role, title) => {
    const isDev = role === 'dev';
    const can = isDev ? canDev() : canTest();
    const result = isDev ? c.dev_result : c.test_result;
    const done = result && result !== '待测试';
    const by = isDev ? c.dev_by : c.test_by;
    const at = isDev ? c.dev_at : c.test_at;
    const note = isDev ? c.dev_note : c.test_note;
    const head = `<summary style="cursor:pointer;padding:2px 0"><b>${title}</b> ${done ? resultTag(result) : tag('t-warn', '待测试')}
      ${by ? `<span class="mono" style="font-weight:400;font-size:12px;color:var(--sub)"> ${esc(by)} · ${fmtTime(at)}</span>` : ''}</summary>`;
    let body = '';
    if (!can) {
      const kvRow = (k, v) => `<div class="k">${k}</div><div>${v || '<span class="mono">—</span>'}</div>`;
      body = `<div class="kv" style="margin-top:8px">
          ${kvRow('操作人', by ? `${esc(by)} · ${fmtTime(at)}` : '')}
          ${isDev ? kvRow('问题类型', esc(c.dev_ptype)) + kvRow('问题类型分析', esc(c.dev_ptype_analysis))
            + kvRow('问题影响分析', esc(c.dev_impact_analysis)) + kvRow('问题等级', esc(c.dev_severity))
            + kvRow('根因分析', esc(c.dev_root_cause)) + kvRow('修复优先级分析', esc(c.dev_priority_analysis))
            + kvRow('修复方案', esc(c.dev_fix_plan)) + kvRow('相关资料', refLinksHTML(c.dev_ref_links)) : ''}
          ${kvRow('说明', esc(note))}
        </div>`;
    } else {
      const tmap = { crash: '崩溃', malfunction: '功能异常', case_found: '用例发现' };
      const curType = tmap[c.dev_ptype] || c.dev_ptype || '';
      const sevOpts = ['', 'L0', 'L1', 'L2']
        .map((o) => `<option value="${o}" ${o === (c.dev_severity || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('');
      body = `<div style="margin-top:8px">
      <div class="f-row"><label>执行结果</label>
        <select id="cc_${role}_result">${['通过', '不通过', '待测试'].map((o) => `<option ${o === (result || '待测试') ? 'selected' : ''}>${o}</option>`).join('')}</select></div>
      ${isDev ? `<div class="f-row"><label>问题类型</label>${ptypeSelectHTML('cc_dev_ptype', curType)}</div>
      <div class="f-row"><label>问题类型分析</label><textarea id="cc_dev_ptype_analysis" placeholder="为什么属于该类型（可选）">${esc(c.dev_ptype_analysis || '')}</textarea></div>
      <div class="f-row"><label>问题影响分析</label><textarea id="cc_dev_impact_analysis" placeholder="影响范围/表现（可选）">${esc(c.dev_impact_analysis || '')}</textarea></div>
      <div class="f-row"><label>问题等级</label><select id="cc_dev_sev">${sevOpts}</select></div>
      <div class="f-row"><label>根因分析</label><textarea id="cc_dev_cause" placeholder="问题根因（可选）">${esc(c.dev_root_cause || '')}</textarea></div>
      <div class="f-row"><label>修复优先级分析</label><textarea id="cc_dev_priority_analysis" placeholder="修复紧急度/依赖（可选）">${esc(c.dev_priority_analysis || '')}</textarea></div>
      <div class="f-row"><label>修复方案</label><textarea id="cc_dev_fix_plan" placeholder="拟采用的修复思路（可选）">${esc(c.dev_fix_plan || '')}</textarea></div>
      <div class="f-row"><label>相关资料</label><textarea id="cc_dev_links" placeholder="链接/资料，每行一条（可选）">${esc(c.dev_ref_links || '')}</textarea></div>` : ''}
      <div class="f-row"><label>${isDev ? '说明' : '备注'}</label><textarea id="cc_${role}_note">${esc(note || '')}</textarea></div>
      <button class="btn btn-pri btn-sm" onclick="caseConfirmSave('${typ}','${role}')">${done ? '修改结果' : '保存结果'}</button></div>`;
    }
    return `<details open style="border:1px solid var(--line);border-radius:8px;padding:8px 12px;margin-bottom:10px">${head}${body}</details>`;
  };
  return `<div class="card" data-confirm><div class="card-h"><b>执行确认</b></div><div class="card-b">
    ${sec('test', '测试执行')}
    ${sec('dev', '开发执行')}
  </div></div>`;
}
// 用例吸顶面板保存（内联，不开弹窗）
async function caseConfirmSave(typ, role) {
  const c = PG.caseDetail;
  try {
    const body = {
      result: document.getElementById(`cc_${role}_result`).value,
      note: document.getElementById(`cc_${role}_note`).value,
    };
    if (role === 'dev') {
      body.ptype = document.getElementById('cc_dev_ptype').value;
      body.severity = document.getElementById('cc_dev_sev').value;
      body.root_cause = document.getElementById('cc_dev_cause').value.trim();
      body.ref_links = document.getElementById('cc_dev_links').value.trim();
      body.ptype_analysis = document.getElementById('cc_dev_ptype_analysis').value.trim();
      body.impact_analysis = document.getElementById('cc_dev_impact_analysis').value.trim();
      body.priority_analysis = document.getElementById('cc_dev_priority_analysis').value.trim();
      body.fix_plan = document.getElementById('cc_dev_fix_plan').value.trim();
    }
    await apiPut(`/api/cases/${typ}/${c.id}/${role}-confirm`, body);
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
PG.fgFilter = PG.fgFilter || { library_id: '', lib_type: '', tags: [], status: [], ai: [], source: [], q: '', author: '', batch: '', sort: 'created_at', desc: true };
const FG_AI_OPTS = [['done', '已预审'], ['pending', '预审中'], ['failed', '预审失败'], ['none', '未预审']];
// FG_COLUMNS 修复组列定义
const FG_COLUMNS = [
  { key: 'title', label: '修复组', sortable: true, sortVal: (g) => g.title, cls: 'desc-cell', title: (g) => g.title, render: (g) => `<div class="clamp2"><span class="link" onclick="go('#/fixgroup/${g.id}')"><b>${esc(g.title)}</b></span></div><div class="mono" style="font-size:11px">${esc(g.id.slice(0, 8))}</div>` },
  { key: 'library', label: '库', sortable: true, sortVal: (g) => g.library_name, render: (g) => esc(g.library_name) },
  { key: 'source', label: '来源', sortable: true, sortVal: (g) => g.source || 'commit', render: (g) => g.source === 'pr'
    ? (safeUrl(g.pr_url) ? `<a href="${esc(g.pr_url)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()">${tag('t-purple', 'PR #' + g.pr_number)}</a>` : tag('t-purple', 'PR'))
    : tag('t-gray', '扫描') },
  { key: 'batches', label: '覆盖分支/批次', render: (g) => g.source === 'pr'
    ? (g.pr_base_branch ? `<span class="tag t-gray btag">${esc(g.pr_base_branch)}</span>` : '<span class="mono">—</span>')
    : ((g.batch_labels || []).length
      ? `<div class="btags">${(g.batch_labels || []).map((b) => `<span class="tag t-gray btag">${esc(b)}</span>`).join('')}</div>`
      : '<span class="mono">—</span>') },
  { key: 'authors', label: '作者', sortable: true, sortVal: (g) => (g.authors || []).join(','), render: (g) => (g.authors || []).map((a) => `<div class="own-row">${esc(aliasName(a))}</div>`).join('') || '<span class="mono">—</span>' },
  { key: 'commit_count', label: 'commit', sortable: true, sortVal: (g) => g.source === 'pr' ? g.pr_commit_count : g.commit_count, cls: 'mono', render: (g) => String(g.source === 'pr' ? g.pr_commit_count : g.commit_count) },
  { key: 'ai', label: 'AI 预审', sortable: true, sortVal: (g) => g.ai_precheck_status || '', render: (g) => aiPrecheckTag(g.ai_precheck_status) },
  { key: 'status', label: '修复状态', sortable: true, sortVal: (g) => g.status, render: (g) => statusTag(g.status) + confirmSub(g.dev_confirmed_by, g.dev_confirmed_at) },
  { key: 'created_at', label: '聚合时间', sortable: true, sortVal: (g) => g.created_at, cls: 'mono muted', render: (g) => fmtTimeBr(g.created_at) },
  { key: '_act', label: '', always: true, render: (g) => `<button class="btn btn-sm ${g.status === '待确认' ? 'btn-pri' : ''}" onclick="go('#/fixgroup/${g.id}')">${g.status === '待确认' ? '确认' : '查看'}</button>` },
];
LISTCOLS.fixgroups = { label: '修复组', columns: FG_COLUMNS.filter((c) => c.key !== '_act') };
async function pageFixGroups() {
  const _s = PG._seq;
  refreshNavBadge();
  setNav('fixgroups'); setCrumb('修复组');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [groups, libs] = await Promise.all([api('/api/fix-groups'), api('/api/libraries')]);
    const ff = PG.fgFilter;
    const lt = libTypeMap(libs);
    if (!Array.isArray(ff.source)) ff.source = [];
    if (!Array.isArray(ff.tags)) ff.tags = [];
    const libById = {}; libs.forEach((l) => { libById[l.id] = l; });
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉（否则选项与数据筛选自相矛盾）
    if (ff.library_id && ff.lib_type && lt[ff.library_id] !== ff.lib_type) ff.library_id = '';
    // 标签选项同样随库类型收敛 + 已选标签剪枝
    const fgTagOpts = libTagOptions(typeLibs(libs, lt, ff.lib_type));
    if (Array.isArray(ff.tags)) ff.tags = ff.tags.filter((t) => fgTagOpts.includes(t));
    const list = groups.filter((g) =>
      libHasTag(libById[g.library_id] || {}, ff.tags) &&
      (!ff.status.length || ff.status.includes(g.status)) &&
      (!ff.source.length || ff.source.includes(g.source || 'commit')) &&
      (!ff.ai.length || ff.ai.some((v) => v === 'none' ? !g.ai_precheck_status : g.ai_precheck_status === v)) &&
      (!ff.library_id || g.library_id === ff.library_id) &&
      (!ff.lib_type || lt[g.library_id] === ff.lib_type) &&
      (!ff.author || (g.authors || []).join(' ').toLowerCase().includes(ff.author.toLowerCase())) &&
      (!ff.batch || (g.batch_labels || []).join(' ').toLowerCase().includes(ff.batch.toLowerCase())) &&
      (!ff.q || g.title.toLowerCase().includes(ff.q.toLowerCase())));
    const sorted = applyClientSort(list, FG_COLUMNS, ff);
    renderIntoS(_s, `
      <div class="hint" style="display:flex;align-items:center">修复组两个来源：<b>PR 驱动</b>（目标仓白名单 PR 自动建组，同标题跨分支自动并组，merged 自动修复完成）；<b>扫描聚合</b>（存量，私仓 commit 同作者 + 72h 窗口 + 标题/文件相似）。组级一次确认，组内继承关联。
        <div class="spacer"></div>
        ${canDev() && groups.some((g) => g.ai_precheck_status === 'failed' || !g.ai_precheck_status) ? '<button class="btn btn-sm" onclick="retryAllPrecheck()">重试全部失败/未预审</button>' : ''}
        ${isAdmin() ? '<button class="btn btn-sm" onclick="regroupPRs()">重排 PR 组</button>' : ''}</div>
      <div class="filter-bar">
        ${fItem('库', `<input type="hidden" id="fg_lib">${pickHTML('fgLib', typeLibs(libs, lt, ff.lib_type).map((l) => ({ id: l.id, name: l.name })), ff.library_id, '全部', (id) => { document.getElementById('fg_lib').value = id; })}`)}
        ${fItem('库类型', `<select id="fg_type" style="width:auto">${libTypeOpts(ff.lib_type || '')}</select>`)}
        ${fItem('标签', msHTML('fg_tags', fgTagOpts, ff.tags))}
        ${fItem('修复状态', msHTML('fg_status', ['待确认', '修复中', '修复完成'], ff.status))}
        ${fItem('AI 预审', msHTML('fg_ai', FG_AI_OPTS, ff.ai))}
        ${fItem('来源', msHTML('fg_source', [['pr', 'PR 驱动'], ['commit', '扫描']], ff.source))}
        ${fItem('作者', `<input type="text" id="fg_author" style="width:110px" value="${esc(ff.author || '')}">`)}
        ${fItem('批次分支', `<input type="text" id="fg_batch" style="width:120px" value="${esc(ff.batch || '')}">`)}
        ${fItem('关键字', `<input type="text" id="fg_q" placeholder="组标题" style="width:150px" value="${esc(ff.q || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="fgApply">筛选</button>
          <button class="btn btn-sm" id="fgClear">清空</button>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>修复组 <span class="mono" style="font-weight:400">${list.length} / ${groups.length} 组</span></b></div>
        <div class="card-b" style="padding:0" id="fgTableBox">
        ${tableHTML('fixgroups', FG_COLUMNS, sorted, ff)}
        </div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('fgTableBox'), ff, pageFixGroups);
    const apply = () => {
      ff.library_id = document.getElementById('fg_lib').value;
      ff.lib_type = document.getElementById('fg_type').value;
      ff.tags = msValue(null, 'fg_tags');
      ff.status = msValue(null, 'fg_status'); ff.ai = msValue(null, 'fg_ai'); ff.source = msValue(null, 'fg_source');
      ff.author = document.getElementById('fg_author').value.trim();
      ff.batch = document.getElementById('fg_batch').value.trim();
      ff.q = document.getElementById('fg_q').value.trim();
      pageFixGroups();
    };
    document.getElementById('fgApply').onclick = apply;
    document.getElementById('fgClear').onclick = () => {
      PG.fgFilter = { library_id: '', lib_type: '', tags: [], status: [], ai: [], source: [], q: '', author: '', batch: '', sort: ff.sort, desc: ff.desc };
      pageFixGroups();
    };
    bindEnter(['fg_author', 'fg_batch', 'fg_q'], apply);
  } catch (err) { pageError(err); }
}

// regroupPRs 存量 PR 组按新相似度重排（admin）
async function regroupPRs() {
  if (!confirm('按标题相似度（含编辑距离）重排全部 PR 组？\n相似的组会并入先创建的组，链接与 PR 随迁、去重，人工确认保留在目标组，被并的组软删。')) return;
  try {
    const r = await apiPost('/api/admin/regroup-prs');
    alert(`重排完成：合并 ${r.merged} 个组`);
    pageFixGroups();
  } catch (err) { alert(err.message); }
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
    const [cand, libPrs, prCommits] = await Promise.all([
      api(`/api/libraries/${g.library_id}/link-candidates`),
      api(`/api/upstream-prs?library_id=${g.library_id}`).catch(() => []),
      // PR 组：commit 清单独走代理端点（fix_commits 无行）
      g.source === 'pr' ? api(`/api/fix-groups/${g.id}/pr-commits`).catch(() => []) : Promise.resolve(null),
    ]);
    PG.fgPrs = (libPrs || []).filter((p) => p.fix_group_id === g.id);
    // 已选关联：{target_type: [{target_id, target_key, source}]}
    PG.fgLinks = {};
    (g.links || []).filter((l) => l.owner_type === 'group').forEach((l) => {
      (PG.fgLinks[l.target_type] = PG.fgLinks[l.target_type] || []).push(l);
    });
    PG.fgStatus = g.status === '修复完成' ? '修复完成' : '修复中';
    PG.fgPrCommits = prCommits;
    // AI 理由：target_key → reason（chips tooltip 展示）
    PG.fgAiReasons = {};
    try {
      const rr = JSON.parse(g.ai_precheck_result || '{}');
      (rr.result?.links || rr.links || []).forEach((l) => { PG.fgAiReasons[l.target_type + ':' + l.target_key] = l.reason || ''; });
      PG.fgAiUnmatched = rr.unmatched || [];
    } catch { PG.fgAiUnmatched = []; }
    setCrumb(`修复组 · ${esc(g.title)}`);
    const isPRGroup = g.source === 'pr';
    const editable = canDev() && ((g.commits || []).length > 0 || isPRGroup);
    const commitCards = (g.commits || []).map((c) => {
      const ov = PG.fgOverrides[c.id] || [];
      return `
      <div class="commit">
        <div class="msg">${esc(c.message)}</div>
        <div class="meta"><span>分支 <b>${esc(c.branch_name)}</b>（批次 ${esc(c.batch_label)}）</span>
          <a class="mono" href="${esc(c.commit_url)}" target="_blank" rel="noopener noreferrer" title="查看 commit 详情">${sha8(c.sha)}</a><span>${esc(aliasName(c.author_name))} · ${fmtTime(c.committed_at)}</span>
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
        ${isPRGroup ? tag('t-purple', 'PR 驱动') : tag('t-gray', '扫描聚合')}${statusTag(g.status)}${aiPrecheckTag(g.ai_precheck_status)}
        ${isPRGroup && safeUrl(g.pr_url) ? `<a class="btn btn-sm" href="${esc(g.pr_url)}" target="_blank" rel="noopener noreferrer">PR #${g.pr_number} ↗</a>` : ''}
        <div class="spacer"></div>
        ${g.status === '修复完成' && canDev() ? `<button class="btn btn-sm" onclick="reopenGroup('${g.id}')">重开</button>` : ''}
        ${canDev() ? `<button class="btn btn-sm" onclick="delFixGroup('${g.id}')">删组</button>` : ''}
      </div>
      ${g.ai_precheck_status === 'failed' ? `<div class="hint" style="display:flex;align-items:center">⚠ AI 预审失败：后端登录态可能过期，已降级为手动全选确认。
        <div class="spacer"></div>${editable ? `<button class="btn btn-sm" onclick="retryPrecheck('${g.id}')">重试预审</button>` : ''}</div>` : ''}
      ${!g.ai_precheck_status && !g.dev_confirmed_by ? `<div class="hint blue" style="display:flex;align-items:center">本组尚未进行 AI 预审（新组会在同库合并窗口后自动预审）。
        <div class="spacer"></div>${editable ? `<button class="btn btn-sm" onclick="retryPrecheck('${g.id}')">立即预审</button>` : ''}</div>` : ''}
      ${(PG.fgAiUnmatched || []).length ? `<div class="hint" style="font-size:12px">AI 预审返回了平台未匹配的 key：${PG.fgAiUnmatched.map(esc).join('、')}（已忽略）</div>` : ''}
      ${g.ai_precheck_status === 'pending' ? `<div class="hint blue" style="display:flex;align-items:center">AI 预审进行中（长时间未完成可能是服务重启中断，可重试）。
        <div class="spacer"></div>${editable ? `<button class="btn btn-sm" onclick="retryPrecheck('${g.id}')">重试预审</button>` : ''}</div>` : ''}
      ${isPRGroup ? `<div class="card">
        <div class="card-h"><b>来源 PR</b><span class="mono">${g.library_name}</span></div>
        <div class="card-b">
          <div class="kv">
            <div class="k">PR</div><div>${safeUrl(g.pr_url) ? `<a href="${esc(g.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(g.pr_url.replace(/^https?:\/\//, ''))}</a>` : esc(g.pr_url)}</div>
            <div class="k">目标分支</div><div class="mono">${esc(g.pr_base_branch || '—')}</div>
            <div class="k">commit 数</div><div class="mono">${g.pr_commit_count}</div>
          </div>
        </div></div>` : ''}
      ${isPRGroup && PG.fgPrs.length ? `<div class="card">
        <div class="card-h"><b>组内 PR（按目标分支）</b><span class="mono">${PG.fgPrs.length} 个</span></div>
        <div class="card-b">
          ${PG.fgPrs.map((p) => `
            <div class="commit"><div class="msg">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(p.pr_title || p.pr_url)}</a>` : esc(p.pr_title || p.pr_url)}</div>
            <div class="meta"><span>目标分支 <b>${esc(p.target_branch || '—')}</b></span>${prStatusTag(p.status)}<span>作者 ${esc(aliasName(p.pr_author))}</span><span class="mono">${fmtTime(p.submitted_at)}</span></div></div>`).join('')}
        </div>
      </div>` : ''}
      <div class="card">
        <div class="card-h"><b>${isPRGroup ? 'PR commit 清单' : '组内 commit（跨分支自动聚合）'}</b><span class="mono">${g.library_name}</span></div>
        <div class="card-b">
          ${isPRGroup
            ? (PG.fgPrCommits === null ? '' : (PG.fgPrCommits.length ? PG.fgPrCommits.map((c) => `
              <div class="commit"><div class="msg">${esc(c.message)}</div>
              <div class="meta"><a class="mono" href="${esc(c.html_url)}" target="_blank" rel="noopener noreferrer">${esc((c.sha || '').slice(0, 8))}</a><span>${esc(c.author)} · ${esc((c.date || '').slice(0, 16).replace('T', ' '))}</span></div></div>`).join('') : '<div class="empty">PR commits 拉取失败或为空（点上方 PR 链接查看）</div>'))
            : (commitCards || '<div class="empty">组内暂无 commit（空组不可确认、不可预审；可由同步重聚或人工并入清理）</div>')}
          ${!isPRGroup && PG.fgPrs.length ? `<div class="subttl">关联 PR</div>` + PG.fgPrs.map((p) => `
            <div class="commit"><div class="msg">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(p.pr_title || p.pr_url)}</a>` : esc(p.pr_title || p.pr_url)}</div>
            <div class="meta"><span>目标分支 <b>${esc(p.target_branch || '—')}</b></span>${prStatusTag(p.status)}<span>原库测试 ${upstreamResultTag(p.upstream_test_result)}</span></div></div>`).join('') : ''}
          ${isPRGroup ? '<div style="font-size:12px;color:var(--sub)">本组由目标仓 PR 驱动生成；同标题跨分支 PR 自动并组。关联确认为组级。</div>'
            : '<div style="font-size:12px;color:var(--sub)">聚合依据：同作者 · 72h 窗口 · 标题/文件相似。个别分支差异可通过单 commit 覆盖关联。</div>'}
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>关联确认${g.ai_precheck_status === 'done' && !g.dev_confirmed_by ? '（AI 预审已填入预选值，可修正）' : ''}</b>
          ${g.ai_precheck_status === 'done' && !g.dev_confirmed_by ? tag('t-purple', 'AI 预审') : ''}</div>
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
    refreshNavBadge(true);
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
    refreshNavBadge(true);
    if (r.fix_group_id) go(`#/fixgroup/${r.fix_group_id}`); // 跳到目标组（新组或并入组）
    else route();
  } catch (err) { alert(err.message); }
}
async function delFixGroup(id) {
  if (!confirm('删除该修复组？（组内 commit 保留但不再展示；噪音组/空组清理由此处理）')) return;
  try {
    await apiDel(`/api/fix-groups/${id}`);
    refreshNavBadge(true);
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
// 筛选为应用制：控件改动只写暂存区，点「筛选」（或输入框回车）统一生效；枚举类为多选下拉。
PG.afFilter = PG.afFilter || { library_id: '', lib_type: '', tags: [], family: '', derived: [], severity: [], verdict: [], owner: '', q: '', confirmed_by: '', from: '', to: '', page: 1, page_size: 50, sort: 'updated_at', desc: true };
// AF_COLUMNS 列定义（key 与后端排序白名单 findingSorts 对应才标 sortable）
const AF_COLUMNS = [
  { key: 'finding_key', label: '编号', sortable: true, cls: 'mono', thStyle: 'white-space:nowrap;min-width:150px', render: (x) => `<span class="link mono" onclick="go('#/issue/${x.id}')"><b>${esc(x.finding_key)}</b></span>` },
  { key: 'title', label: '标题', sortable: true, cls: 'desc-cell', title: (x) => x.title, render: (x) => `<div class="clamp2"><b>${esc(x.title)}</b></div>${x.needs_review ? tag('t-warn', '需复核') : ''}${x.family_title ? `<div style="font-size:12px;color:var(--purple)">${esc(x.family_title)}</div>` : ''}` },
  { key: 'library', label: '库 / 分支', sortable: true, render: (x) => `<span style="font-size:12px;font-weight:600">${esc(x.library_name || '')}</span><div style="font-size:11px">${x.framework_version ? `<span class="tag t-gray" style="font-size:10px">${esc(x.framework_version)}</span> ` : ''}<span class="mono btag" style="color:var(--sub)" title="${esc(x.branch_name || '')}">${esc(x.branch_name || '')}</span></div>` },
  { key: 'problem_type', label: '类型', render: (x) => problemTypeTag(x.problem_type) },
  { key: 'severity', label: '等级', sortable: true, render: (x) => x.dev_severity ? severityTag(x.dev_severity) : '' },
  { key: 'owners', label: '负责人', render: (x) => ownerCell(x.dev_owner, x.test_owner) },
  { key: 'dev_verdict', label: '开发确认', sortable: true, render: (x) => verdictTag(x.dev_verdict) + confirmSub(x.dev_confirmed_by, x.dev_confirmed_at) },
  { key: 'test_verdict', label: '测试确认', sortable: true, render: (x) => verdictTag(x.test_verdict) + confirmSub(x.test_confirmed_by, x.test_confirmed_at) },
  { key: 'derived_status', label: '综合状态', render: (x) => statusTag(x.derived_status) },
  { key: 'updated_at', label: '更新时间', sortable: true, cls: 'mono muted', render: (x) => fmtTimeBr(x.updated_at) },
];
LISTCOLS.allfindings = { label: '问题总表', columns: AF_COLUMNS };
// afQS：筛选状态 → 查询串（枚举多值逗号拼接；from/to 为本地日期转 Unix 秒；导出复用同串）
function afQS(f) {
  const dayEpoch = (ds, end) => {
    if (!ds) return 0;
    const t = new Date(ds + (end ? 'T23:59:59' : 'T00:00:00')).getTime() / 1000;
    return isNaN(t) ? 0 : Math.floor(t);
  };
  const p = new URLSearchParams();
  p.set('library_id', f.library_id); p.set('lib_type', f.lib_type || ''); p.set('tags', (f.tags || []).join(',')); p.set('family', f.family || '');
  p.set('derived_status', (f.derived || []).join(',')); p.set('severity', (f.severity || []).join(','));
  p.set('verdict', (f.verdict || []).join(','));
  p.set('owner', f.owner || ''); p.set('q', f.q || ''); p.set('confirmed_by', f.confirmed_by || '');
  p.set('from', dayEpoch(f.from, false)); p.set('to', dayEpoch(f.to, true));
  p.set('sort', f.sort || 'updated_at'); p.set('desc', f.desc === false ? '0' : '1');
  p.set('page', f.page); p.set('page_size', f.page_size || 50);
  return p.toString();
}
async function pageAllFindings() {
  const _s = PG._seq;
  setNav('allfindings'); setCrumb('问题总表');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const f = PG.afFilter;
    const [d, libs, meta] = await Promise.all([
      api(`/api/findings?${afQS(f)}`), api('/api/libraries'), api('/api/meta/filters'),
    ]);
    const lt = libTypeMap(libs);
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉
    if (f.library_id && f.lib_type && lt[f.library_id] !== f.lib_type) f.library_id = '';
    // 标签选项同样随库类型收敛 + 已选标签剪枝
    const afTagOpts = libTagOptions(typeLibs(libs, lt, f.lib_type));
    f.tags = (f.tags || []).filter((t) => afTagOpts.includes(t));
    renderIntoS(_s, `
      <div class="filter-bar">
        ${fItem('库', `<input type="hidden" id="af_lib">${pickHTML('afLib', typeLibs(libs, lt, f.lib_type).map((l) => ({ id: l.id, name: l.name })), f.library_id, '全部', (id) => { document.getElementById('af_lib').value = id; })}`)}
        ${fItem('库类型', `<select id="af_type" style="width:auto">${libTypeOpts(f.lib_type || '')}</select>`)}
        ${fItem('标签', msHTML('af_tags', afTagOpts, f.tags || []))}
        ${fItem('问题族', `<select id="af_fam" style="width:auto"><option value="">全部</option>${[['none', '未挂族'], ['any', '已挂族'], ['cross', '跨版本共性族']].map(([v, t]) => `<option value="${v}" ${v === (f.family || '') ? 'selected' : ''}>${t}</option>`).join('')}</select>`)}
        ${fItem('综合状态', msHTML('af_derived', meta.derived_statuses || [], f.derived))}
        ${fItem('等级', msHTML('af_sev', meta.severities || [], f.severity))}
        ${fItem('判定', msHTML('af_verdict', meta.verdicts || [], f.verdict))}
        ${fItem('负责人', `<input type="text" id="af_owner" placeholder="开发/测试" style="width:110px" value="${esc(f.owner || '')}">`)}
        ${fItem('确认人', `<input type="text" id="af_cby" placeholder="开发/测试" style="width:110px" value="${esc(f.confirmed_by || '')}">`)}
        ${fItem('关键字', `<input type="text" id="af_q" placeholder="编号/标题/文件" style="width:160px" value="${esc(f.q)}">`)}
        ${fItem('更新时间起', `<input type="date" id="af_from" style="width:auto" value="${esc(f.from || '')}">`)}
        ${fItem('止', `<input type="date" id="af_to" style="width:auto" value="${esc(f.to || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="afApply">筛选</button>
          <button class="btn btn-sm" id="afClear">清空</button>
          <button class="btn btn-sm" id="afExport" title="导出当前筛选下全部问题（不分页）">⬇ 导出 Excel</button>
        </div>
      </div>
      <div class="card"><div class="card-b" style="padding:0" id="afTableBox">
        ${tableHTML('allfindings', AF_COLUMNS, d.items || [], f)}
        ${pagerHTML(f, d.total)}
      </div></div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    const tbox = document.getElementById('afTableBox');
    bindSort(tbox, f, pageAllFindings);
    bindPager(tbox, f, d.total, pageAllFindings);
    const apply = () => {
      f.library_id = document.getElementById('af_lib').value;
      f.lib_type = document.getElementById('af_type').value;
      f.tags = msValue(null, 'af_tags');
      f.family = document.getElementById('af_fam').value;
      f.derived = msValue(null, 'af_derived'); f.severity = msValue(null, 'af_sev'); f.verdict = msValue(null, 'af_verdict');
      f.owner = document.getElementById('af_owner').value.trim();
      f.confirmed_by = document.getElementById('af_cby').value.trim();
      f.q = document.getElementById('af_q').value.trim();
      f.from = document.getElementById('af_from').value; f.to = document.getElementById('af_to').value;
      f.page = 1; pageAllFindings();
    };
    document.getElementById('afApply').onclick = apply;
    document.getElementById('afClear').onclick = () => {
      PG.afFilter = { library_id: '', lib_type: '', tags: [], family: '', derived: [], severity: [], verdict: [], owner: '', q: '', confirmed_by: '', from: '', to: '', page: 1, page_size: f.page_size, sort: 'updated_at', desc: true };
      pageAllFindings();
    };
    document.getElementById('afExport').onclick = () => { location.href = '/api/export/whitebox.xlsx?' + afQS(f); };
    bindEnter(['af_owner', 'af_cby', 'af_q'], apply);
  } catch (err) { pageError(err); }
}

// ==================== 7.5 问题族 #/families ====================
// 族视图：跨版本共性优先（后端已按 is_cross_version DESC 排序），成员可跳问题详情。
// FAM_MEMBER_COLUMNS 问题族成员列定义（卡片内成员表）
const FAM_MEMBER_COLUMNS = [
  { key: 'finding_key', label: '编号', cls: 'mono', thStyle: 'width:150px;white-space:nowrap', render: (m) => `<span class="link mono" onclick="go('#/issue/${m.id}')">${esc(m.finding_key)}</span>` },
  { key: 'title', label: '标题', cls: 'desc-cell', title: (m) => m.title, render: (m) => `<div class="clamp2">${esc(m.title)}</div>` },
  { key: 'batch_label', label: '批次', cls: 'mono', thStyle: 'width:150px', render: (m) => esc(m.batch_label) },
  { key: 'derived_status', label: '综合状态', thStyle: 'width:110px', render: (m) => statusTag(m.derived_status) },
  { key: '_act', label: '', always: true, render: (m) => canDev() ? `<button class="btn btn-sm" onclick="event.stopPropagation();detachMember('${m._fid}','${m.id}','${jsStr(m.finding_key)}')">摘出</button>` : '' },
];
LISTCOLS.families = { label: '问题族 · 成员', columns: FAM_MEMBER_COLUMNS.filter((c) => c.key !== '_act'), tableCls: 'fixed-tbl' };
async function pageFamilies() {
  const _s = PG._seq;
  setNav('families'); setCrumb('问题族');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    PG.famLib = PG.famLib ?? '';
    PG.famType = PG.famType ?? '';
    PG.famCross = PG.famCross ?? '';
    // 默认全部库：服务端一次聚合（族带 library_name/library_type），库内共性优先；libs 与 fams 并发
    const famP = PG.famLib ? api(`/api/libraries/${PG.famLib}/families`) : api('/api/families');
    const [libs, fams0] = await Promise.all([api('/api/libraries'), famP]);
    let fams = fams0;
    if (!PG.famLib && PG.famType) fams = fams.filter((f) => f.library_type === PG.famType);
    const lt = libTypeMap(libs);
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉并重取（famLib 决定数据源）
    if (PG.famLib && PG.famType && lt[PG.famLib] !== PG.famType) { PG.famLib = ''; pageFamilies(); return; }
    if (PG.famCross === 'cross') fams = fams.filter((f) => f.is_cross_version);
    if (PG.famCross === 'single') fams = fams.filter((f) => !f.is_cross_version);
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
          <button class="btn btn-sm" onclick="editFamily('${f.id}','${jsStr(f.title)}','${jsStr(f.note || '')}')">改名</button>
          <button class="btn btn-sm" onclick="delFamily('${f.id}','${jsStr(f.title)}')">删族</button>` : ''}
        </div>
        ${(f.linked_groups || []).length ? `<div style="padding:8px 14px;border-bottom:1px solid var(--line);font-size:12px;color:var(--sub)">修复组：
          ${f.linked_groups.map((g2) => `<div style="margin:3px 0 0 1em"><span class="link" onclick="go('#/fixgroup/${g2.id}')">${esc(g2.title)}</span> ${g2.source === 'pr' ? tag('t-purple', 'PR') : ''} ${statusTag(g2.status)}</div>`).join('')}</div>` : ''}
        <div class="card-b" style="padding:0">
        ${tableHTML('families', FAM_MEMBER_COLUMNS, (f.members || []).map((m) => ({ ...m, _fid: f.id })), null)}
        </div>
      </div>`).join('');
    renderIntoS(_s, `
      <div class="hint blue">同一问题跨批次/跨版本再现归为一族，族内确认状态独立、共性上下文共享。<b>跨版本共性族优先修复</b>（按覆盖版本数排序）。成员确认在各批次内独立进行。</div>
      <div class="filter-bar">
        ${fItem('库', pickHTML('famLib', typeLibs(libs, lt, PG.famType).map((l) => ({ id: l.id, name: l.name })), PG.famLib, '全部', (id) => { PG.famLib = id; pageFamilies(); }))}
        ${fItem('库类型', `<select style="width:auto" onchange="PG.famType=this.value;pageFamilies()">${libTypeOpts(PG.famType)}</select>`)}
        ${fItem('版本共性', `<select style="width:auto" onchange="PG.famCross=this.value;pageFamilies()">
          <option value="">全部</option>
          <option value="cross" ${PG.famCross === 'cross' ? 'selected' : ''}>仅跨版本共性</option>
          <option value="single" ${PG.famCross === 'single' ? 'selected' : ''}>仅单版本</option></select>`)}
        ${fItem('关键字', `<input type="text" placeholder="族标题/编号" style="width:170px" value="${esc(PG.famQ || '')}"
          onkeydown="if(event.key==='Enter'){PG.famQ=this.value;pageFamilies()}">`)}
        <div class="f-actions">
          <button class="btn btn-sm" onclick="PG.famLib='';PG.famType='';PG.famCross='';PG.famQ='';pageFamilies()">清空</button>
          <span class="mono" style="align-self:center">${fams.length} 个族</span>
          ${canDev() && PG.famLib ? '<button class="btn btn-sm btn-pri" id="aiMergeBtn" onclick="aiMergeFamilies()">AI 归族（本库）</button>' : ''}
        </div>
      </div>
      ${cards || `<div class="card"><div class="empty">${PG.famLib ? '该库暂无问题族' : '暂无问题族'}</div></div>`}`);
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
  // 全部批次：服务端一次聚合返回（含 library_name/library_type）
  return await api('/api/batches');
}
// TS_COLUMNS 验证测试集用例列定义（行内编辑器 colspan 取可见列数）
const TS_COLUMNS = [
  { key: 'case_key', label: '用例', sortable: true, sortVal: (c) => c.case_key, cls: 'mono', render: (c) => esc(c.case_key) },
  { key: 'title', label: '标题', cls: 'desc-cell', render: (c) => {
      let steps = [], expected = '';
      try { const raw = JSON.parse(c.raw || '{}'); steps = raw.steps || []; expected = raw.expected_result || ''; } catch {}
      return `${esc(c.title)}
        ${steps.length ? `<div style="font-size:12px;color:var(--sub)">${steps.map((st, i) => `${i + 1}. ${esc(st.action || st.checkpoint || '')}`).join('<br>')}</div>` : ''}
        ${expected ? `<div style="font-size:12px;color:var(--sub)">预期：${esc(expected)}</div>` : ''}`;
    } },
  { key: 'related', label: '关联（开发声明）', cls: 'mono', render: (c) => {
      let rel = [], unmatched = [];
      try { rel = JSON.parse(c.related || '[]'); } catch {}
      try { unmatched = JSON.parse(c.raw || '{}').unmatched_related || []; } catch {}
      return `${rel.map((k) => `<span class="link" onclick="jumpRelated('${jsStr(k)}')">${esc(k)}</span>`).join(' · ') || '—'}
        ${unmatched.length ? `<div>${tag('t-warn', '未匹配: ' + unmatched.join(' · '))}</div>` : ''}`;
    } },
  { key: 'dev', label: '开发自验', render: (c) => ccSuiteCell(c, 'dev') + confirmSub(c.dev_by, c.dev_at) },
  { key: 'test', label: '测试验证', render: (c) => ccSuiteCell(c, 'test') + confirmSub(c.test_by, c.test_at) },
  { key: 'note', label: '备注', cls: 'mono', render: (c) => esc(c.test_note || c.dev_note || '—') },
];
LISTCOLS.tsuites = { label: '验证测试集', columns: TS_COLUMNS };
PG.tsFilter = PG.tsFilter || { result: [], q: '', sort: '', desc: false };
async function pageTestSuites() {
  const _s = PG._seq;
  setNav('testsuites'); setCrumb('验证测试集');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [batches, counts] = await Promise.all([
      allBatches(),
      api('/api/test-suites/counts').catch(() => ({})), // 各批次测试集条数（批量接口，一次请求）
    ]);
    PG.tsType = PG.tsType ?? '';
    const viewBatches = batches.filter((b) => !PG.tsType || b.library_type === PG.tsType);
    if (!PG.tsBatch || !viewBatches.some((b) => b.id === PG.tsBatch)) {
      const withData = viewBatches.find((b) => counts[b.id] > 0);
      PG.tsBatch = withData ? withData.id : (viewBatches[0] && viewBatches[0].id);
    }
    const [suites, tsBatchInfo] = await Promise.all([
      PG.tsBatch ? api(`/api/batches/${PG.tsBatch}/test-suites`) : Promise.resolve([]),
      PG.tsBatch ? api(`/api/batches/${PG.tsBatch}`).catch(() => null) : Promise.resolve(null),
    ]);
    PG.tsLib = tsBatchInfo ? tsBatchInfo.library_id : '';
    PG.suiteCases = suites.flatMap((s) => s.cases || []);
    const tf = PG.tsFilter;
    if (!Array.isArray(tf.result)) tf.result = tf.result ? [tf.result] : []; // 兼容旧单值
    const filtering = !!(tf.result.length || tf.q);
    const matchCase = (c) => {
      if (tf.result.length && !tf.result.includes(c.test_result || '待测试') && !tf.result.includes(c.dev_result || '待测试')) return false;
      if (tf.q) {
        const q = tf.q.toLowerCase();
        if (!(`${c.case_key} ${c.title || ''} ${c.path || ''}`.toLowerCase().includes(q))) return false;
      }
      return true;
    };
    const viewSuites = suites
      .map((s) => ({ ...s, cases: applyClientSort((s.cases || []).filter(matchCase), TS_COLUMNS, tf) }))
      .filter((s) => s.cases.length > 0 || !filtering);
    const cards = viewSuites.map((s) => `
      <div class="card">
        <div class="card-h"><b>${esc(s.path)}</b>
          <span class="mono">@ ${sha8(s.commit_sha)} · 解析于 ${fmtTime(s.parsed_at)}</span></div>
        <div class="card-b" style="padding:0">
        ${tableHTML('tsuites', TS_COLUMNS, s.cases || [], tf, (c) => `id="sc_${c.id}"`)}
        </div>
      </div>`).join('');
    renderIntoS(_s, `
      <div class="hint blue">开发在私仓扫描分支提交 <b>fix_verify/test-cases.json</b>（平台提供模板下载），平台拉取解析后在此逐条点验证结果。</div>
      <div class="filter-bar">
        ${fItem('批次', batches.length
          ? pickHTML('tsBatch', viewBatches.map((b) => ({ id: b.id, name: `${b.library_name} · ${b.branch_name}（${counts[b.id] || 0} 条）` })), PG.tsBatch, '', (id) => { PG.tsBatch = id; pageTestSuites(); })
          : '<span class="mono">暂无批次</span>')}
        ${fItem('库类型', `<select id="ts_type" style="width:auto">${libTypeOpts(PG.tsType)}</select>`)}
        ${fItem('验证结果', msHTML('ts_result', ['通过', '不通过', '待测试'], tf.result))}
        ${fItem('关键字', `<input type="text" id="tsSearch" placeholder="用例/标题" style="width:170px" value="${esc(tf.q || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="tsApply">筛选</button>
          <button class="btn btn-sm" id="tsClear">清空</button>
          <button class="btn btn-sm" onclick="location='/api/test-suites/template'">下载模板</button>
        </div>
      </div>
      ${cards || `<div class="card"><div class="empty">${filtering ? '无匹配用例（可清空筛选条件）' : '该批次暂无验证测试集'}</div></div>`}`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    document.querySelectorAll('#content .card-b').forEach((b2) => bindSort(b2, tf, pageTestSuites));
    const apply = () => {
      PG.tsType = document.getElementById('ts_type').value;
      tf.result = msValue(null, 'ts_result');
      tf.q = document.getElementById('tsSearch').value.trim();
      pageTestSuites();
    };
    document.getElementById('tsApply').onclick = apply;
    document.getElementById('tsClear').onclick = () => { PG.tsType = ''; PG.tsFilter = { result: [], q: '', sort: tf.sort, desc: tf.desc }; pageTestSuites(); };
    bindEnter(['tsSearch'], apply);
    document.getElementById('ts_type').onchange = apply;
  } catch (err) { pageError(err); }
}

// ==================== 9. 目标库 PR #/prs ====================
PG.prFilter = PG.prFilter || { library_id: '', lib_type: '', tags: [], status: [], result: [], branch: '', q: '', sort: 'submitted_at', desc: true };
// PR_COLUMNS 目标库 PR 列定义
const PR_COLUMNS = [
  { key: 'title', label: 'PR', sortable: true, sortVal: (p) => p.pr_title || p.pr_url, cls: 'desc-cell', title: (p) => p.pr_title || p.pr_url, render: (p) => `<div class="clamp2"><b>${esc(p.pr_title || p.pr_url)}</b></div><div class="mono" style="font-size:11px">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()">${esc(p.pr_url.replace(/^https?:\/\//, ''))}</a>` : esc(p.pr_url)}</div>` },
  { key: 'author', label: '作者', sortable: true, sortVal: (p) => p.pr_author || '', render: (p) => esc(aliasName(p.pr_author)) },
  { key: 'library', label: '库 / 目标分支', sortable: true, sortVal: (p) => p.library_name, render: (p) => `${esc(p.library_name)}<div class="mono" style="font-size:11px">${esc(p.target_branch || '')}</div>` },
  { key: 'group', label: '关联修复组', render: (p) => p.fix_group_id
    ? `<span class="link" onclick="event.stopPropagation();go('#/fixgroup/${p.fix_group_id}')">${esc(p.fix_group_title || p.fix_group_id.slice(0, 8))}</span>` : '<span class="mono">—</span>' },
  { key: 'status', label: '状态', sortable: true, sortVal: (p) => p.status, render: (p) => prStatusTag(p.status) },
  { key: 'upstream', label: '原库测试', render: (p) => upstreamResultTag(p.upstream_test_result) + (p.upstream_test_note ? `<div style="font-size:12px;color:var(--sub)" title="${esc(p.upstream_test_note)}">${esc(p.upstream_test_note.slice(0, 30))}</div>` : '') + confirmSub(p.updated_by, p.upstream_test_at) },
  { key: 'submitted_at', label: '录入', sortable: true, sortVal: (p) => p.submitted_at, cls: 'mono muted', render: (p) => fmtTimeBr(p.submitted_at) + (p.submitted_by ? `<div style="font-size:11px">${esc(p.submitted_by)}</div>` : '') },
  { key: '_act', label: '', always: true, render: (p) => `<button class="btn btn-sm" onclick="event.stopPropagation();openPRUpdate('${p.id}')">更新</button>
    ${canDev() ? `<button class="btn btn-sm" onclick="event.stopPropagation();delPR('${p.id}')">删</button>` : ''}` },
];
LISTCOLS.prs = { label: '目标库 PR', columns: PR_COLUMNS.filter((c) => c.key !== '_act') };
async function pagePRs() {
  const _s = PG._seq;
  setNav('prs'); setCrumb('目标库 PR');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [prs, libs] = await Promise.all([api('/api/upstream-prs'), api('/api/libraries')]);
    PG.prs = prs;
    const pf = PG.prFilter;
    if (!Array.isArray(pf.tags)) pf.tags = [];
    const lt = libTypeMap(libs);
    const libById = {}; libs.forEach((l) => { libById[l.id] = l; });
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉
    if (pf.library_id && pf.lib_type && lt[pf.library_id] !== pf.lib_type) pf.library_id = '';
    // 标签选项同样随库类型收敛 + 已选标签剪枝
    const prTagOpts = libTagOptions(typeLibs(libs, lt, pf.lib_type));
    if (Array.isArray(pf.tags)) pf.tags = pf.tags.filter((t) => prTagOpts.includes(t));
    const filtered = prs.filter((p) =>
      libHasTag(libById[p.library_id] || {}, pf.tags) &&
      (!pf.library_id || p.library_id === pf.library_id) &&
      (!pf.lib_type || lt[p.library_id] === pf.lib_type) &&
      (!pf.status.length || pf.status.includes(p.status)) &&
      (!pf.result.length || pf.result.includes(p.upstream_test_result || '待定')) &&
      (!pf.branch || (p.target_branch || '').toLowerCase().includes(pf.branch.toLowerCase())) &&
      (!pf.q || (p.pr_title + p.pr_url + (p.pr_author || '')).toLowerCase().includes(pf.q.toLowerCase())));
    const sorted = applyClientSort(filtered, PR_COLUMNS, pf);
    renderIntoS(_s, `
      <div class="filter-bar">
        ${fItem('库', `<input type="hidden" id="pr_lib_f">${pickHTML('prLib', typeLibs(libs, lt, pf.lib_type).map((l) => ({ id: l.id, name: l.name })), pf.library_id, '全部', (id) => { document.getElementById('pr_lib_f').value = id; })}`)}
        ${fItem('库类型', `<select id="pr_type" style="width:auto">${libTypeOpts(pf.lib_type || '')}</select>`)}
        ${fItem('标签', msHTML('pr_tags', prTagOpts, pf.tags))}
        ${fItem('状态', msHTML('pr_status', ['评审中', '已合入', '已关闭'], pf.status))}
        ${fItem('原库测试', msHTML('pr_result', ['待定', '通过', '不通过', '无结果'], pf.result))}
        ${fItem('目标分支', `<input type="text" id="pr_branch" style="width:110px" value="${esc(pf.branch || '')}">`)}
        ${fItem('关键字', `<input type="text" id="pr_q" placeholder="标题/链接/作者" style="width:170px" value="${esc(pf.q || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="prApply">筛选</button>
          <button class="btn btn-sm" id="prClear">清空</button>
          ${canDev() ? '<button class="btn btn-sm" onclick="openAddPR()">+ 录入 PR</button>' : ''}
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>目标库 PR（人工录入 + 白名单自动拉取）<span class="mono" style="font-weight:400"> ${filtered.length} / ${prs.length} 条</span></b></div>
        <div class="card-b" style="padding:0" id="prTableBox">
        ${tableHTML('prs', PR_COLUMNS, sorted, pf)}
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">原库测试「不通过」时关联修复组自动重开为修复中；PR 被原库拒绝（未合入关闭）时，请开发在修复组手动「重开」。</div>
        </div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('prTableBox'), pf, pagePRs);
    const apply = () => {
      pf.library_id = document.getElementById('pr_lib_f').value;
      pf.lib_type = document.getElementById('pr_type').value;
      pf.tags = msValue(null, 'pr_tags');
      pf.status = msValue(null, 'pr_status'); pf.result = msValue(null, 'pr_result');
      pf.branch = document.getElementById('pr_branch').value.trim();
      pf.q = document.getElementById('pr_q').value.trim();
      pagePRs();
    };
    document.getElementById('prApply').onclick = apply;
    document.getElementById('prClear').onclick = () => {
      PG.prFilter = { library_id: '', lib_type: '', tags: [], status: [], result: [], branch: '', q: '', sort: pf.sort, desc: pf.desc };
      pagePRs();
    };
    bindEnter(['pr_branch', 'pr_q'], apply);
  } catch (err) { pageError(err); }
}
async function openAddPR() {
  const libs = await api('/api/libraries');
  openModal(`
    <div class="modal-h"><b>录入目标库 PR</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label><b>*</b> PR 链接</label><input type="text" id="pr_url" placeholder="https://gitcode.com/EXAMPLE-RN/.../pulls/24"></div>
      <div class="f-row"><label>PR 标题</label><input type="text" id="pr_title"></div>
      <div class="f-row"><label>目标分支</label><input type="text" id="pr_branch" placeholder="如 br_rnoh0.72 / master / br_3.27-0909"></div>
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
        <select id="pu_status">${['评审中', '已合入', '已关闭'].map((s) => `<option ${s === p.status ? 'selected' : ''}>${s}</option>`).join('')}</select></div>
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
      .sort((a, b) => (b.findings_dev + b.findings_test + b.demo_dev + b.demo_test + b.bb_dev + b.bb_test + b.gb_dev + b.gb_test)
        - (a.findings_dev + a.findings_test + a.demo_dev + a.demo_test + a.bb_dev + a.bb_test + a.gb_dev + a.gb_test))
      .map((m) => `<tr>
        <td><b>${esc(m.username)}</b></td>
        <td>${m.findings_dev || '—'}</td><td>${m.findings_test || '—'}</td>
        <td>${m.demo_dev || '—'}</td><td>${m.demo_test || '—'}</td>
        <td>${m.bb_dev || '—'}</td><td>${m.bb_test || '—'}</td>
        <td>${m.gb_dev || '—'}</td><td>${m.gb_test || '—'}</td>
        <td>${m.suite_dev || '—'}</td><td>${m.suite_test || '—'}</td>
        <td>${m.groups_confirmed || '—'}</td><td>${m.prs_submitted || '—'}</td><td>${m.prs_authored || '—'}</td></tr>`).join('');
    el.innerHTML = `<table>
      <tr><th>成员</th><th>白盒问题(开)</th><th>白盒问题(测)</th><th>白盒用例(开)</th><th>白盒用例(测)</th><th>黑盒用例(开)</th><th>黑盒用例(测)</th><th>灰盒用例(开)</th><th>灰盒用例(测)</th><th>自验测试集</th><th>验证测试集</th><th>确认修复组</th><th>录入 PR</th><th>PR 作者</th></tr>
      ${rows || emptyRow(14)}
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
      <div class="hint blue" style="display:flex;align-items:center">过程漏斗：扫描 → 确认 → 修复 → 验证 → 合入，白盒问题 / 白盒用例 / 黑盒用例 / 灰盒用例 四线分列，纵览各阶段流转与流失。
        <div class="spacer"></div>
        <a class="btn btn-sm" href="/api/export/whitebox.xlsx">导出白盒全量</a>
        <a class="btn btn-sm" href="/api/export/blackbox.xlsx" style="margin-left:8px">导出黑盒全量</a></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:16px;align-items:start">
        <div class="card"><div class="card-h"><b>白盒问题漏斗</b><span class="mono">全部库合计</span></div><div class="card-b">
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
        <div class="card"><div class="card-h"><b>白盒用例漏斗</b><span class="mono">${f.demo.total} 用例</span></div><div class="card-b">
          ${funRow('生成用例', f.demo.total, f.demo.total)}
          ${funRow('编译成功', f.demo.compile_ok, f.demo.total)}
          ${funRow('开发通过', f.demo.dev_pass, f.demo.total)}
          ${funRow('测试通过', f.demo.test_pass, f.demo.total)}
          ${funRow('关联问题', f.demo.linked_issue, f.demo.total, red)}
          ${funRow('随修复闭环', f.demo.closed, f.demo.total, 'var(--ok)')}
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
PG.admExpand = PG.admExpand || {};
// ADM_COLUMNS 库管理合并表（库行可展开批次子表；原同步状态表/库管理表合并为一个）
const ADM_COLUMNS = [
  { key: '_exp', label: '', always: true, thStyle: 'width:28px', render: (l) => `<span style="cursor:pointer;color:var(--sub)">${PG.admExpand[l.id] ? '▾' : '▸'}</span>` },
  { key: 'name', label: '库', sortable: true, sortVal: (l) => l.name, render: (l) => `<b>${esc(l.name)}</b> ${l.auto_registered ? tag('t-warn', '自动发现·待确认') : ''}<div class="mono" style="font-size:11px">${esc((l.private_repo_url || '').replace(/^https?:\/\//, ''))}</div>` },
  { key: 'type', label: '类型', sortable: true, sortVal: (l) => l.project_type || '', render: (l) => l.project_type ? tag('t-pri', l.project_type.toUpperCase()) : '—' },
  { key: 'tags', label: '标签', render: (l) => tagsHTML(l.tags) },
  { key: 'owners', label: '负责人', sortable: true, sortVal: (l) => l.dev_owner || '', render: (l) => ownerCell(l.dev_owner, l.test_owner) },
  { key: 'batches', label: '批次（同步）', sortable: true, sortVal: (l) => l._bs.length, render: (l) => l._bs.length
    ? `<span class="mono">${l._bs.length} 批</span> ${syncStatusTag(l._sync)}${l._failed ? ' ' + tag('t-bad', l._failed + ' 失败') : ''}` : '<span class="mono">无批次</span>' },
  { key: 'last_sync', label: '上次同步', sortable: true, sortVal: (l) => l._lastSync || 0, cls: 'mono muted', render: (l) => fmtTimeBr(l._lastSync) },
  { key: '_act', label: '', always: true, render: (l) => `
    <button class="btn btn-sm" onclick="event.stopPropagation();openEditLib('${l.id}')">编辑</button>
    <button class="btn btn-sm" onclick="event.stopPropagation();delLib('${l.id}','${jsStr(l.name)}')">删除</button>` },
];
LISTCOLS.admin_libs = { label: 'admin · 库管理（含批次同步）', columns: ADM_COLUMNS.filter((c) => !c.always) };
// pageAdmin 取数缓存（PG.admSt/admLibs/admGroups）后渲染；展开/筛选/排序只走 renderAdmin() 纯重渲染，不重拉数据不跳滚动。
async function pageAdmin() {
  const _s = PG._seq;
  setNav('admin'); setCrumb('库与批次 · 同步');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [st, batches, groups, libs] = await Promise.all([api('/api/sync/status'), allBatches(), api('/api/fix-groups'), api('/api/libraries')]);
    PG.admSt = st; PG.admGroups = groups; PG.admLibs = libs; PG.admBatches = batches;
    renderAdmin(_s);
  } catch (err) { pageError(err); }
}
// renderAdmin 纯渲染（数据已在 PG；供展开/筛选/排序复用）
function renderAdmin(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY; // 页内重渲保持滚动位置
  try {
    const st = PG.admSt, libs = PG.admLibs, groups = PG.admGroups, batches = PG.admBatches;
    const precheckFailed = groups.filter((g) => g.ai_precheck_status === 'failed');
    // 自动发现待确认计数（库 + 批次）
    // 库维度聚合批次同步信息
    const bsByLib = {};
    batches.forEach((b) => (bsByLib[b.library_id] = bsByLib[b.library_id] || []).push(b));
    const worst = ['failed', 'syncing', 'pending', 'ok'];
    libs.forEach((l) => {
      l._bs = bsByLib[l.id] || [];
      l._lastSync = Math.max(0, ...l._bs.map((b) => b.last_synced_at || 0));
      l._sync = worst.find((w) => l._bs.some((b) => b.sync_status === w)) || (l._bs.length ? 'ok' : '');
      l._failed = l._bs.filter((b) => b.sync_status === 'failed').length;
    });
    const pendingAuto = libs.filter((l) => l.auto_registered).length + libs.reduce((n, l) => n + l._bs.filter((b) => b.auto_registered).length, 0);
    // 筛选（类型 + 同步状态 + 关键字）
    const alf = PG.admLibFilter || (PG.admLibFilter = { type: '', status: '', q: '', sort: '', desc: false });
    const viewLibs = libs.filter((l) =>
      (!alf.type || l.project_type === alf.type) &&
      (!alf.status || l._bs.some((b) => b.sync_status === alf.status)) &&
      (!alf.q || (l.name + ' ' + (l.private_repo_url || '') + ' ' + (l.dev_owner || '') + ' ' + (l.test_owner || '') +
        ' ' + l._bs.map((b) => b.branch_name).join(' ')).toLowerCase().includes(alf.q.toLowerCase())));
    // 库行渲染（含展开批次子行）
    const cols = arrangedCols('admin_libs', ADM_COLUMNS);
    const thRow = cols.map((c) => {
      if (!c.sortable) return `<th style="${c.thStyle || ''}">${esc(c.label)}</th>`;
      const arrow = alf.sort === c.key ? (alf.desc ? ' ▾' : ' ▴') : '';
      return `<th data-sort="${c.key}" style="${c.thStyle || ''}">${esc(c.label)}${arrow}</th>`;
    }).join('');
    const batchRow = (b) => `<tr style="background:var(--gray-bg)">
      <td class="mono" colspan="2" style="padding-left:34px"><span class="link btag" title="${esc(b.branch_name)}" onclick="go('#/batch/${b.id}')">${esc(b.branch_name)}</span>
        ${b.auto_registered ? ' ' + tag('t-warn', '自动发现·待确认') : ''}</td>
      <td class="mono" style="font-size:11px">${esc(b.framework_version || '—')} · ${esc(b.batch_date || '—')}${b.product_path ? ' · ' + esc(b.product_path) : ''}</td>
      <td style="font-size:12px;white-space:nowrap">${b.pushed_by ? esc(aliasName(b.pushed_by)) : '<span class="mono">—</span>'}</td>
      <td class="mono">${fmtTime(b.last_synced_at)}</td>
      <td>${syncStatusTag(b.sync_status)}</td>
      <td class="mono" style="font-size:11px;max-width:260px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="${esc(b.sync_error || '')}">${esc(b.sync_error || '—')}</td>
      <td style="white-space:nowrap">
        <button class="btn btn-sm" onclick="openEditBatch('${b.id}')">编辑</button>
        <button class="btn btn-sm" onclick="delBatch('${b.id}','${jsStr(b.branch_name)}')">删除</button>
        ${b.sync_status === 'failed' ? `<button class="btn btn-sm" onclick="resetBaseline('${b.id}')">重置基线</button>` : ''}</td>
    </tr>`;
    const rows = applyClientSort(viewLibs, ADM_COLUMNS, alf).map((l) => {
      let h = `<tr style="cursor:pointer" onclick="PG.admExpand['${l.id}']=!PG.admExpand['${l.id}'];renderAdmin()">${cols.map((c) =>
        `<td class="${c.cls || ''}">${c.render(l)}</td>`).join('')}</tr>`;
      if (PG.admExpand[l.id]) {
        const bRows = l._bs.filter((b) => !alf.status || b.sync_status === alf.status);
        h += `<tr><td colspan="${cols.length}" style="padding:0"><table style="width:100%">
          <tr style="background:var(--gray-bg)"><th colspan="2">分支</th><th>版本 · 日期 · 产物路径</th><th>推送人</th><th>上次同步</th><th>状态</th><th>错误</th><th></th></tr>
          ${bRows.map(batchRow).join('') || '<tr><td class="empty" colspan="8">无批次（可点下方登记）</td></tr>'}</table></td></tr>`;
      }
      return h;
    }).join('');
    renderIntoS(_s, `
      ${pendingAuto ? `<div class="hint">有 <b>${pendingAuto}</b> 条自动发现注册的库/批次待人工确认（行内黄色标记；编辑保存即确认，确认前数据照常同步解析）。</div>` : ''}
      ${st.last_error ? errHint('上次同步错误：' + st.last_error) : ''}
      ${precheckFailed.length ? `<div class="hint" style="display:flex;align-items:center">⚠ AI 预审 ${precheckFailed.length} 组失败（${precheckFailed.map((g) => esc(g.title)).join('、')}）：可批量重试或逐组在详情页重试。
        <div class="spacer"></div><button class="btn btn-sm btn-pri" onclick="retryAllPrecheck()">重试全部失败预审</button></div>` : ''}
      <div class="card">
        <div class="card-h"><b>库管理</b>
          <span class="mono" style="font-weight:400">${st.running ? '同步中…' : '空闲'} · 间隔 ${esc(st.interval || '')} · 上次 ${fmtTime(st.last_run_at)} · ${viewLibs.length} / ${libs.length} 库</span>
          <div class="spacer"></div>
          <button class="btn btn-sm" onclick="openAddLib()">+ 注册库</button>
          <button class="btn btn-sm btn-pri" onclick="runSync()">立即同步</button>
        </div>
        <div class="card-b" style="padding:0">
          <div style="padding:10px 12px 0">
            <div class="filter-bar">
              ${fItem('类型', `<select style="width:auto" onchange="PG.admLibFilter.type=this.value;renderAdmin()">${libTypeOpts(alf.type)}</select>`)}
              ${fItem('同步状态', `<select style="width:auto" onchange="PG.admLibFilter.status=this.value;renderAdmin()">
                <option value="">全部</option>${[['ok', '正常'], ['syncing', '同步中'], ['failed', '失败'], ['pending', '待同步']].map(([v, t]) => `<option value="${v}" ${v === alf.status ? 'selected' : ''}>${t}</option>`).join('')}</select>`)}
              ${fItem('关键字', `<input type="text" placeholder="库名/地址/负责人/分支" style="width:180px" value="${esc(alf.q)}" id="admLibQ">`)}
              <div class="f-actions"><button class="btn btn-sm" onclick="PG.admLibFilter={type:'',status:'',q:'',sort:'',desc:false};renderAdmin()">清空</button></div>
            </div>
          </div>
          <div id="admLibBox"><table><tr>${thRow}</tr>${rows || `<tr><td colspan="${cols.length}" class="empty">暂无数据</td></tr>`}</table></div>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>登记扫描批次</b></div>
        <div class="card-b">
          <div class="f-row"><label>所属库 <span id="nb_type"></span></label>
            <input type="hidden" id="nb_lib">
            ${pickHTML('nbLib', libs.map((l) => ({ id: l.id, name: l.name })), '', '', (id) => {
              document.getElementById('nb_lib').value = id;
              const l = libs.find((x) => x.id === id);
              const t = l ? (l.project_type || 'rn') : 'rn';
              document.getElementById('nb_type').innerHTML = l && l.project_type ? tag('t-pri', l.project_type.toUpperCase()) : '';
              document.getElementById('nb_ver_box').innerHTML = fwVerInput('nb_ver', t, '');
            })}</div>
          <div class="f-row"><label>私仓分支名</label><input type="text" id="nb_branch" placeholder="如 br_rnoh0.72_0829 / master_0908"></div>
          <div class="f-row"><label>基础分支（可选，原仓合入目标）</label><input type="text" id="nb_base" placeholder="如 br_rnoh0.72 / master"></div>
          <div class="f-row"><label>产物路径（可选，多包仓包目录）</label><input type="text" id="nb_pp" placeholder="如 packages/share_plus，空=仓根自动探测"></div>
          <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
            <div class="f-row"><label>框架版本（这次扫描针对的框架版本）</label><span id="nb_ver_box">${fwVerInput('nb_ver', 'rn', '')}</span></div>
            <div class="f-row"><label>批次日期（人工标注）</label><input type="text" id="nb_date" placeholder="0829"></div>
          </div>
          <button class="btn btn-pri" onclick="submitAddBatch()">登记并首次同步</button>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>问题类型枚举</b><span class="mono" style="font-weight:400">确认面板的「问题类型」下拉选项（全站生效）</span><div class="spacer"></div>
          <button class="btn btn-sm" onclick="addPtype()">+ 加类型</button></div>
        <div class="card-b">
          <div id="ptypeList">${(PG.problemTypes || []).map((t, i) => `<div style="display:flex;gap:8px;align-items:center;padding:4px 0">
            <span class="tag t-pri">${esc(t)}</span><div class="spacer"></div>
            <button class="btn btn-sm" onclick="delPtype(${i})" ${(PG.problemTypes || []).length <= 1 ? 'disabled' : ''}>删除</button></div>`).join('')}</div>
          <div style="display:flex;gap:8px;margin-top:10px">
            <button class="btn btn-pri btn-sm" onclick="savePtypes()">保存</button>
            <span class="mono" style="align-self:center">删除不影响存量已填值的展示</span>
          </div>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>账户映射</b><span class="mono" style="font-weight:400">GitCode login / git author → 平台用户名（作者列与统计按此显示）</span><div class="spacer"></div>
          <button class="btn btn-sm" onclick="openEditAlias('')">+ 新增映射</button></div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>平台用户名</th><th>GitCode 登录名</th><th>git author</th><th>备注</th><th></th></tr>
          ${(PG.aliases || []).map((a) => `<tr>
            <td><b>${esc(a.platform_username)}</b></td>
            <td class="mono">${esc(a.gitcode_login || '—')}</td>
            <td class="mono">${esc(a.git_author || '—')}</td>
            <td class="mono">${esc(a.note || '—')}</td>
            <td style="white-space:nowrap">
              <button class="btn btn-sm" onclick="openEditAlias('${a.id}')">编辑</button>
              <button class="btn btn-sm" onclick="delAlias('${a.id}','${jsStr(a.platform_username)}')">删除</button></td>
          </tr>`).join('') || emptyRow(5)}
        </table>
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">映射只影响展示与统计口径；PR 白名单仍在 config（sync.pr_author_whitelist），不在此配置。</div>
        </div>
      </div>`);
    if (_s !== PG._seq) return;
    bindSort(document.getElementById('admLibBox'), alf, renderAdmin);
    bindEnter(['admLibQ'], () => { PG.admLibFilter.q = document.getElementById('admLibQ').value; renderAdmin(); });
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
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
        <div class="f-row"><label>类型</label><select id="el_type">${['rn','flutter','sdk'].map((t) => `<option value="${t}" ${t === l.project_type ? 'selected' : ''}>${t}</option>`).join('')}</select></div>
        <div class="f-row"><label>标签（逗号分隔）</label><input type="text" id="el_tags" value="${esc(l.tags || '')}"></div>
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
      project_type: document.getElementById('el_type').value, tags: v('el_tags'), dev_owner: v('el_dev'), test_owner: v('el_test'),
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
  try { PG.editBatchLibType = (await api(`/api/libraries/${b.library_id}`)).project_type || 'rn'; } catch { PG.editBatchLibType = 'rn'; }
  openModal(`
    <div class="modal-h"><b>编辑批次 — ${esc(b.branch_name)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>扫描分支名</label><input type="text" id="eb_branch" value="${esc(b.branch_name)}"></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:12px">
        <div class="f-row"><label>框架版本（这次扫描针对的框架版本）</label>${fwVerInput('eb_ver', PG.editBatchLibType || 'rn', b.framework_version)}</div>
        <div class="f-row"><label>批次日期</label><input type="text" id="eb_date" value="${esc(b.batch_date || '')}"></div>
      </div>
      <div class="f-row"><label>基础分支（可选）</label><input type="text" id="eb_base" value="${esc(b.base_branch || '')}"></div>
      <div class="f-row"><label>推送人（可选；空时同步自动回填为产物基线 commit 作者）</label><input type="text" id="eb_pusher" value="${esc(b.pushed_by || '')}"></div>
      <div class="f-row"><label>产物路径（多包仓填包目录，如 packages/share_plus；空=仓根，同步时自动探测）</label><input type="text" id="eb_pp" value="${esc(b.product_path || '')}"></div>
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
      product_path: document.getElementById('eb_pp').value.trim(),
      pushed_by: document.getElementById('eb_pusher').value.trim(),
    });
    closeModal(); pageAdmin();
  } catch (err) { alert(err.message); }
}
async function delBatch(id, branch) {
  if (!confirm(`删除批次「${branch}」？将级联软删该批次的四类条目、测试集与修复 commit（不可恢复）。`)) return;
  try {
    await apiDel(`/api/batches/${id}`);
    // 从批次详情页删除回工作台；admin 页删除原地刷新
    if ((location.hash || '').startsWith('#/batch/')) go('#/dash'); else pageAdmin();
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
// 审计中文化：动作/实体英文枚举 → 中文；detail JSON → 键值摘要（常见键中文化）
const AUDIT_ACTION_CN = {
  create: '新建', update: '更新', delete: '删除', purge: '物理清理',
  dev_confirm: '开发确认', test_confirm: '测试确认', dev_verify: '开发自验', test_verify: '测试验证',
  confirm: '确认组', reopen: '重开组', precheck: 'AI 预审', precheck_retry_all: '批量重试预审',
  set_links: '设置关联', add_link: '关联条目', remove_link: '取消关联', move_commit: '移出/并入 commit',
  regroup_prs: '重排 PR 组', assign_owners: '指派负责人', sync_run: '手动同步', reaggregate: '重聚合', reset_baseline: '重置基线',
  to_issue: '用例转/关联问题', attach: '挂入族', detach: '摘出族', ai_merge: 'AI 归族',
  create_alias: '新增账户映射', update_alias: '更新账户映射', delete_alias: '删除账户映射', set_problem_types: '配置问题类型',
};
const AUDIT_ENTITY_CN = {
  library: '库', scan_batch: '批次', whitebox_finding: '白盒问题',
  case_demo: '白盒用例', case_blackbox: '黑盒用例', case_graybox: '灰盒用例',
  fix_group: '修复组', fix_commit: 'commit', issue_family: '问题族', upstream_pr: '目标库 PR',
  test_suite_case: '测试集用例', user_alias: '账户映射', app_settings: '平台设置', audit_log: '审计日志',
};
// detail 常见键中文化 + 值截断，输出「键=值 · 键=值」摘要
const AUDIT_KEY_CN = {
  status: '状态', verdict: '判定', note: '备注', title: '标题', branch_name: '分支', name: '名称',
  dev_owner: '开发负责人', test_owner: '测试负责人', result: '结果', root_cause: '根因', severity: '等级',
  problem_type: '问题类型', tags: '标签', before: '时间点', deleted: '删除条数', merged: '并入组数', count: '数量',
  family_id: '族', fix_group_id: '修复组', links: '关联', pr_url: 'PR', types: '类型枚举',
};
function fmtAuditDetail(detail) {
  if (!detail) return '—';
  try {
    const o = JSON.parse(detail);
    if (o === null || typeof o !== 'object') return String(o);
    const parts = Object.entries(o).filter(([, v]) => v !== null && v !== '' && v !== undefined).map(([k, v]) => {
      const key = AUDIT_KEY_CN[k] || k;
      let val = typeof v === 'object' ? (Array.isArray(v) ? `${v.length} 项` : '…') : String(v);
      if (val.length > 40) val = val.slice(0, 40) + '…';
      return `${key}=${val}`;
    });
    return parts.join(' · ') || '—';
  } catch { return detail.length > 80 ? detail.slice(0, 80) + '…' : detail; }
}
// AUDIT_COLUMNS 审计日志列定义（对齐姊妹工程：时间/操作人/动作/实体/ID/详情，全中文可读）
const AUDIT_COLUMNS = [
  { key: 'created_at', label: '时间', sortable: true, sortVal: (a) => a.created_at, cls: 'mono', render: (a) => fmtTimeBr(a.created_at) },
  { key: 'username', label: '操作人', sortable: true, sortVal: (a) => a.username, render: (a) => esc(a.username) },
  { key: 'action', label: '动作', sortable: true, sortVal: (a) => a.action, render: (a) => tag('t-pri', AUDIT_ACTION_CN[a.action] || a.action) },
  { key: 'entity_type', label: '对象', sortable: true, sortVal: (a) => a.entity_type, render: (a) => esc(AUDIT_ENTITY_CN[a.entity_type] || a.entity_type || '—') },
  { key: 'entity_id', label: 'ID', cls: 'mono', title: (a) => a.entity_id || '', render: (a) => esc((a.entity_id || '').slice(0, 8) || '—') },
  { key: 'detail', label: '内容', cls: 'desc-cell', title: (a) => a.detail || '', render: (a) => `<div class="clamp2" style="font-size:12px;color:var(--sub)">${esc(fmtAuditDetail(a.detail))}</div>` },
];
LISTCOLS.audit_log = { label: '审计日志', columns: AUDIT_COLUMNS };
PG.auditQ = PG.auditQ || { sort: 'created_at', desc: true };
// ---------- 审计与备份 #/audit（admin） ----------
async function pageAudit() {
  const _s = PG._seq;
  setNav('audit'); setCrumb('审计与备份');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [logs, bks] = await Promise.all([
      api(`/api/admin/audit-log?limit=200&sort=${PG.auditQ.sort}&desc=${PG.auditQ.desc ? 1 : 0}`),
      api('/api/admin/backups'),
    ]);
    renderIntoS(_s, `
      <div class="card">
        <div class="card-h"><b>审计日志（最近 200 条）</b><div class="spacer"></div>
          <button class="btn btn-sm" style="color:var(--bad)" onclick="purgeAuditPrompt()">清理旧日志…</button></div>
        <div class="card-b" style="padding:0" id="auditBox">${tableHTML('audit_log', AUDIT_COLUMNS, logs || [], PG.auditQ)}</div>
      </div>
      <div class="card">
        <div class="card-h"><b>备份</b><div class="spacer"></div>
          <button class="btn btn-sm" onclick="runBackupNow()">立即备份</button></div>
        <div class="card-b" style="padding:0"><table>
          <tr><th>文件</th><th>大小</th><th>时间</th><th></th></tr>
          ${(bks || []).slice(0, 10).map((k) => `<tr><td class="mono">${esc(k.name)}</td><td class="mono">${k.size ? (k.size / 1048576).toFixed(1) + ' MB' : '—'}</td>
            <td class="mono">${fmtTime(k.created_at || k.time)}</td>
            <td><a class="btn btn-sm" href="/api/admin/backups/${esc(k.name)}">下载</a></td></tr>`).join('') || emptyRow(4)}
        </table></div>
      </div>`);
    if (_s !== PG._seq) return;
    bindSort(document.getElementById('auditBox'), PG.auditQ, pageAudit);
  } catch (err) { pageError(err); }
}
// purgeAuditPrompt：弹窗输入日期，物理删除该日期之前的全部审计记录（不可恢复；清理动作本身也会写一条审计）
function purgeAuditPrompt() {
  openModal(`
    <div class="modal-h"><b style="color:var(--bad)">清理审计日志</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="hint red">物理删除指定日期<b>之前</b>的全部审计记录（不可恢复）。本次清理操作本身会写入一条审计记录。</div>
      <div class="f-row"><label>删除此日期之前的记录</label><input type="date" id="purgeBefore"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" style="background:var(--bad)" onclick="submitPurgeAudit()">删除</button></div>`);
}
async function submitPurgeAudit() {
  const v = document.getElementById('purgeBefore').value;
  if (!v) return alert('请选择日期');
  const before = Math.floor(new Date(v + 'T00:00:00').getTime() / 1000);
  try {
    const r = await apiDel(`/api/admin/audit-log?before=${before}`);
    closeModal();
    alert(`已删除 ${r.deleted} 条审计记录`);
    pageAudit();
  } catch (err) { alert(err.message); }
}
async function runBackupNow() {
  try {
    await apiPost('/api/admin/backups');
    pageAudit();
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
      base_branch: v('nb_base'), product_path: v('nb_pp'),
    });
    go(`#/batch/${b.id}`);
  } catch (err) { alert(err.message); }
}

// ---------- 初始化：已登录则直接进主界面 ----------
initSide(); // 恢复侧栏收缩状态
(async () => {
  try {
    me = await api('/api/auth/me');
    const p = loadAliases(); // 与首屏数据拉取并发
    showMain();
    await p;
  } catch {
    showLogin();
  }
})();
