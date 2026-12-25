// scanfix 前端单页应用 — 视觉/交互基准 docs/scanfix-prototype.html。
// 原生 JS 无构建链；hash 路由（#/xxx）刷新保持；数据全部来自后端真实 API。

// ---------- 基础 ----------
let me = null;                 // 当前登录人 {username, role}
const PG = {};                 // 当前页面缓存数据（批次/列表等，供弹窗回调引用）

// 待办读请求短期复用：连续开关铃铛/进入待办页不重复请求；业务写成功后立即清空。
const TODO_CACHE_MS = 5000;
const _todoRespCache = new Map();
function invalidateTodoCache() { _todoRespCache.clear(); }
function apiTodo(path, force = false) {
  const now = Date.now(), hit = _todoRespCache.get(path);
  if (!force && hit && now - hit.at < TODO_CACHE_MS) return hit.promise;
  const promise = api(path).catch((err) => { _todoRespCache.delete(path); throw err; });
  _todoRespCache.set(path, { at: now, promise });
  return promise;
}

// ---------- 升级过渡态：请求遇连接失败 / 502 / 503 / 504 时保留当前页与未提交表单，自动探测恢复 ----------
// 最长自动等待 3 分钟（覆盖常规重启与短时迁移）
const UPGRADE_MAX_WAIT_MS = 180000;
// 单飞：并发请求共用同一次恢复等待，避免遮罩叠罗汉与探测风暴
let _upgWaitPromise = null;
let _upgTimer = null;

function showUpgradeOverlay() {
  let el = document.getElementById('upgradeMask');
  if (!el) {
    el = document.createElement('div');
    el.id = 'upgradeMask';
    el.className = 'upgrade-mask';
    el.innerHTML = `<div class="upgrade-card" role="status" aria-live="polite">
      <div class="upgrade-spin"></div>
      <div class="upgrade-title">平台正在升级或重启</div>
      <div class="upgrade-desc">服务暂时未响应，正在自动等待恢复，请稍候…</div>
      <div class="upgrade-sub">当前页面和已填写未提交的内容已为您保留，请勿重复提交。</div>
      <div class="upgrade-foot">已等待 <span id="upgradeElapsed">0</span> 秒
        <button class="btn btn-sm" style="margin-left:12px" onclick="dismissUpgradeOverlay()">收起提示</button></div>
    </div>`;
    document.body.appendChild(el);
  }
  const prev = document.getElementById('upgradeElapsed');
  if (prev) prev.textContent = '0'; // 复用旧 DOM 时先归零秒数，避免闪出上次的累计秒数
  el.classList.add('show');
  const t0 = Date.now();
  if (_upgTimer) clearInterval(_upgTimer);
  _upgTimer = setInterval(() => {
    const s = document.getElementById('upgradeElapsed');
    if (s) s.textContent = String(Math.floor((Date.now() - t0) / 1000));
  }, 1000);
}

function hideUpgradeOverlay() {
  if (_upgTimer) { clearInterval(_upgTimer); _upgTimer = null; }
  const el = document.getElementById('upgradeMask');
  if (el) el.classList.remove('show');
}

// dismissUpgradeOverlay 只收起当前遮罩显示，后台仍继续等待恢复；恢复后 api 内部自动处理后续重试
function dismissUpgradeOverlay() { hideUpgradeOverlay(); }

async function probeHealthOnce() {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 4000);
  try {
    const r = await fetch('/api/health?ts=' + Date.now(), { cache: 'no-store', credentials: 'same-origin', signal: ctrl.signal });
    if (!r || !r.ok) return false;
    const d = await r.json().catch(() => null);
    return !!(d && d.status === 'ok');
  } catch { return false; } finally { clearTimeout(timer); }
}

// waitForServiceReady 显示非破坏性升级遮罩并轮询免登录 /api/health，服务恢复返回 true、超时返回 false。
// 直接 fetch 而非 api()，避免探测请求自身再递归触发过渡等待。
function waitForServiceReady(maxWaitMs = UPGRADE_MAX_WAIT_MS) {
  if (_upgWaitPromise) return _upgWaitPromise;
  _upgWaitPromise = (async () => {
    showUpgradeOverlay();
    const t0 = Date.now();
    let delay = 500;
    let ok = false;
    try {
      while (Date.now() - t0 < maxWaitMs) {
        await new Promise((r) => setTimeout(r, delay));
        delay = Math.min(2000, delay + 500);
        if (await probeHealthOnce()) { ok = true; break; }
      }
    } finally {
      hideUpgradeOverlay();
      _upgWaitPromise = null;
    }
    return ok;
  })();
  return _upgWaitPromise;
}

async function api(path, opts = {}) {
  const isGet = (opts.method || 'GET').toUpperCase() === 'GET';
  for (let attempt = 0; ; attempt++) {
    let r = null;
    let netErr = false;
    try {
      r = await fetch(path, {
        headers: { 'Content-Type': 'application/json' },
        credentials: 'same-origin',
        ...opts,
      });
    } catch {
      netErr = true; // 进程替换瞬间连接拒绝/重置，浏览器 fetch 直接抛异常
    }
    const data = netErr ? null : await r.json().catch(() => null);
    // 业务自身的 writeErr 统一返回 JSON {error: "..."}（如 SQLITE_BUSY 的 503「数据库正忙」、上游失败的 502 等），
    // 这些绝不能当成升级遮罩重试（否则会吞掉真实原因并对已锁库放大重试）；只有连不上或「无业务 error 体的 502/503/504」
    // （典型反向代理网关错误页/空响应）才按升级/重启过渡处理。
    const appErrBody = !!(data && typeof data === 'object' && typeof data.error === 'string');
    const transient = netErr || ((r.status === 502 || r.status === 503 || r.status === 504) && !appErrBody);
    if (!transient) {
      if (r.status === 401 && me) { const err = new Error('未登录'); err.status = 401; me = null; showLogin(); throw err; }
      const body = (data && typeof data === 'object') ? data : {};
      // 首登强制改密：任何业务接口被 403 must_change_pw 拦截时跳改密卡
      if (r.status === 403 && body.code === 'must_change_pw' && me) { showChpw(); }
      if (!r.ok) { const err = new Error(body.error || r.statusText); err.status = r.status; throw err; }
      if (!isGet) invalidateTodoCache();
      return body;
    }
    // 进入升级过渡等待：恢复后 GET 幂等可自动重试；写请求绝不自动重放（防重复写入），提示用户手动再点一次
    const ready = await waitForServiceReady();
    if (isGet && ready && attempt < 5) continue;
    const msg = isGet
      ? '平台升级或重启尚未完成，请稍后刷新页面重试'
      : '平台升级或网络中断期间本次操作未确认送达，为避免重复提交未自动重发；您填写的内容已保留，恢复后请重新点击保存';
    const err = new Error(msg);
    err.status = netErr ? 0 : r.status;
    err.transient = true;
    throw err;
  }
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
// jsStr 转义链：先 JS 层（\ → \\，换行 → \n——字面换行进字符串字面量是 SyntaxError，多行备注点不开气泡，2026-10-27 评审发现；' → \x27）再 esc 属性转义
const jsStr = (s) => esc(String(s ?? '').replace(/\\/g, '\\\\').replace(/\r\n|\r|\n/g, '\\n').replace(/'/g, '\\x27'));
// 时间列统一：Unix 秒 → 'MM-DD HH:mm'，0 显示 —
function fmtTime(sec) {
  if (!sec) return '—';
  const d = new Date(sec * 1000);
  const p = (n) => String(n).padStart(2, '0');
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}
const canDev = () => me && (me.role === 'admin' || me.role === 'dev' || me.role === 'vendor_admin');
const canTest = () => me && (me.role === 'admin' || me.role === 'test' || me.role === 'vendor_admin');
// 库级双责任人豁免（docs/permissions-design.md）：me.dual_libs 命中的库，当前用户双列角色门放开。
// 行级判断一律用 canDevRow/canTestRow（带库上下文）；全局配置入口仍用 canDev()/canTest()。
const dualLib = (libID) => !!libID && (me && me.dual_libs || []).includes(libID);
const canDevRow = (libID) => canDev() || dualLib(libID);
const canTestRow = (libID) => canTest() || dualLib(libID);
const isAdmin = () => me && me.role === 'admin';
const isViewer = () => me && me.role === 'viewer';
const isVendorAdmin = () => me && me.role === 'vendor_admin';
const isVendor = () => me && me.org === 'vendor';
// 项目验收编辑门（2026-11-04 拍板）：admin 或我方 test；供应商全阵营、dev/viewer 只读。
// 不能复用 canTest()——它含 vendor_admin；后端同口径（canManageAcceptance）。
const canAccEdit = () => me && (me.role === 'admin' || (me.role === 'test' && !isVendor()));
function roleName(r) {
  return { admin: '管理员', dev: '开发', test: '测试', viewer: '只读', vendor_admin: '供应商管理员' }[r] || r;
}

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
    if (c.thRaw !== undefined) return `<th style="${c.thStyle || ''}">${c.thRaw}</th>`;
    if (!c.sortable || !sortState) return `<th style="${c.thStyle || ''}">${esc(c.label)}</th>`;
    const arrow = sortState.sort === c.key ? (sortState.desc ? ' ▾' : ' ▴') : '';
    return `<th data-sort="${c.key}" style="${c.thStyle || ''}">${esc(c.label)}${arrow}</th>`;
  };
  const body = rows.map((r) => r.__grp
    ? `<tr class="grp-row" data-grp="${esc(r.__grp)}" title="点击折叠/展开" style="cursor:pointer"><td colspan="${Math.max(1, cols.length)}">${
      r.__grpFull
        ? `<div style="display:flex;align-items:center;gap:10px"><span class="mono">${r.__collapsed ? '▸' : '▾'}</span><div style="flex:1;min-width:0">${r.__grpHTML || esc(r.__grp)}</div><span class="mono">${r.__n} 条</span></div>`
        : `<span class="mono">${r.__collapsed ? '▸' : '▾'}</span> ${r.__grpHTML || esc(r.__grp)} <span class="mono">${r.__n} 条</span>`
    }</td></tr>`
    : `<tr ${rowAttrs ? rowAttrs(r) : ''}>${cols.map((c) =>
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
// pageSlice：客户端分页切片（页码越界自动收敛到 [1, maxPage]）。
// 注意只切渲染层——全量数组仍在 PG.findings/demos/bbs/gbs，详情页「上一条/下一条」依赖全量。
function pageSlice(list, q) {
  const ps = q.page_size || 50;
  const maxPage = Math.max(1, Math.ceil(list.length / ps));
  if (!q.page || q.page < 1) q.page = 1;
  if (q.page > maxPage) q.page = maxPage;
  return list.slice((q.page - 1) * ps, q.page * ps);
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
    toggle.onclick = () => { pop.hidden = !pop.hidden; openFloats[pop.hidden ? 'delete' : 'add'](pop); };
    pop.querySelectorAll('input').forEach((cb) => cb.onchange = () => {
      const n = pop.querySelectorAll('input:checked').length;
      toggle.textContent = n ? `已选 ${n} 项` : '全部';
    });
  });
}
// openFloats：当前展开中的浮层登记（多选下拉 .ms-pop / chips 面板 .ms-panel / 单选 .pick-pop）。
// 展开/收起时增删；元素随 innerHTML 重渲移除后遍历时按 isConnected 清理。
const openFloats = new Set();
// closePickPops 收起全部单选浮层（pickToggle/pickChoose 共用，走登记表不做全文档扫描）
function closePickPops() {
  openFloats.forEach((el) => {
    if (!el.isConnected || el.classList.contains('pick-pop')) { el.hidden = true; openFloats.delete(el); }
  });
}
// 点击下拉外部收起所有多选面板
// 全局点击收浮层：先沿祖先链 closest 判断落点（不命中组件的点击占绝大多数），
// 再只遍历 openFloats 登记表（通常为空或极短），不再每次点击做三次全文档 querySelectorAll；
// 关闭规则与原实现逐条一致（.ms-pop 按父容器包含判断、.ms-panel/.pick-pop 按组件外点击收起）。
// 注意必须是捕获阶段：表格里的链接 onclick 普遍带 stopPropagation，冒泡阶段监听收不到——
// 「点链接不关浮层」的实测缺陷（2026-10-27）。
document.addEventListener('click', (e) => {
  if (!openFloats.size) return;
  const inMs = e.target.closest('.ms');
  const inPick = e.target.closest('.pick');
  openFloats.forEach((el) => {
    if (!el.isConnected) { openFloats.delete(el); return; }
    if (el.classList.contains('ms-pop')) {
      if (!el.parentElement.contains(e.target)) { el.hidden = true; openFloats.delete(el); }
    } else if (el.classList.contains('ms-panel')) {
      if (!inMs) { el.classList.remove('show'); openFloats.delete(el); }
    } else if (!inPick) { el.hidden = true; openFloats.delete(el); }
  });
}, true);
// ---------- 筛选项/单元格展示辅助 ----------
// showNoteBubble 备注气泡：点缩略备注弹全文（fixed 定位在单元格下方）。关闭时机：
// 点气泡外任意处 / 点气泡内（除非正在选中文字）/ 跳页或重渲（renderInto/route 走 closeNoteBubble）。
// 自管理捕获监听，不走 openFloats（气泡会遮盖邻近单元格，点错了不能给人「关不掉」的错觉）。
// closeNoteBubble 全局唯一清理点：摘监听 + 删元素（显式清理，不依赖事件顺序自愈）。
function closeNoteBubble() {
  const b = document.getElementById('noteBubble');
  if (b && b._close) b._close();
}
function showNoteBubble(el, text) {
  closeNoteBubble();
  const b = document.createElement('div');
  b.id = 'noteBubble';
  b.style.cssText = 'position:fixed;z-index:60;max-width:420px;padding:10px 12px;font-size:12px;line-height:1.6;white-space:pre-wrap;word-break:break-word;background:var(--card,#fff);color:var(--text);border:1px solid var(--line);border-radius:8px;box-shadow:0 8px 24px rgba(0,0,0,.12)';
  b.textContent = text;
  const close = () => { b.remove(); document.removeEventListener('click', onDoc, true); };
  b._close = close;
  const onDoc = (e) => { if (!b.contains(e.target)) close(); };
  document.addEventListener('click', onDoc, true); // 捕获阶段：链接的 stopPropagation 不影响关闭
  b.addEventListener('click', () => {
    if (window.getSelection().toString()) return; // 拖选复制时不关
    close();
  });
  document.body.appendChild(b);
  const r = el.getBoundingClientRect();
  b.style.left = Math.max(8, Math.min(r.left, window.innerWidth - b.offsetWidth - 12)) + 'px';
  b.style.top = Math.min(r.bottom + 6, window.innerHeight - b.offsetHeight - 8) + 'px';
}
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
// ownerCell：责任人两行堆叠（开发/测试；全空显未指派）
function ownerCell(dev, test) {
  const parts = [];
  if (test) parts.push(`<div class="own-row"><span class="own-l">测试</span>${esc(test)}</div>`);
  if (dev) parts.push(`<div class="own-row"><span class="own-l">开发</span>${esc(dev)}</div>`);
  return parts.join('') || '<span class="mono">未指派</span>';
}
// hasOwnAlias 本人是否已有映射（用户名或姓名命中；申请制账号可能用户名≠姓名）
function hasOwnAlias() {
  return (PG.aliases || []).some((a) => a.platform_username === me.username || (me.name && a.platform_username === me.name));
}
// openMyAlias 我的 GitCode 映射（dev/test 自助入口，顶栏）：已有映射行可编辑/再增，没有则新建；
// 平台用户名固定为本人（后端同样强校验：非本人 403），只能填自己的不能填别人的。
function openMyAlias() {
  const own = (PG.aliases || []).filter((x) => x.platform_username === me.username || (me.name && x.platform_username === me.name));
  const rows = own.map((a) => `<tr>
    <td class="mono">${esc(a.gitcode_login || '—')}</td>
    <td class="mono">${esc(a.git_author || '—')}</td>
    <td class="desc-cell">${esc(a.note || '—')}</td>
    <td><button class="btn btn-sm" onclick="closeModal();openEditAlias('${a.id}',true)">编辑</button></td>
  </tr>`).join('');
  openModal(`
    <div class="modal-h"><b>我的 GitCode 映射</b><span class="mono" style="font-weight:400">GitCode 登录名 / git author ↔ ${esc(me.username)}（PR 与修复 commit 归属识别用）</span><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <table style="margin-bottom:10px"><tr><th>GitCode 登录名</th><th>git author</th><th>备注</th><th></th></tr>
      ${rows || '<tr><td colspan="4" style="text-align:center;color:var(--sub)">还没有映射，点下方「+ 新增」填写</td></tr>'}</table>
      <button class="btn btn-sm btn-pri" onclick="closeModal();openEditAlias('',true)">+ 新增</button>
    </div>`);
}
// openEditAlias 新增/编辑映射弹窗（admin/vendor_admin 管理入口 + self=本人自助）。
// self 模式下平台用户名锁定为当前用户（后端同步强校验）。
function openEditAlias(id, self) {
  const a = (PG.aliases || []).find((x) => x.id === id) || {};
  const cand = [...new Set([
    me.username,
    ...(PG.libs || []).flatMap((l) => [l.dev_owner, l.test_owner]).filter(Boolean),
    ...(PG.aliases || []).map((x) => x.platform_username),
  ])];
  const userField = self
    ? `<input type="text" value="${esc(me.username)}" disabled><input type="hidden" id="al_user" value="${esc(me.username)}">`
    : `<input type="text" id="al_user" list="aliasUsers" value="${esc(a.platform_username || '')}">
        <datalist id="aliasUsers">${cand.map((u) => `<option value="${esc(u)}">`).join('')}</datalist>`;
  openModal(`
    <div class="modal-h"><b>${id ? '编辑' : '新增'}账户映射</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label><b>*</b> 平台用户名（中文名）</label>${userField}</div>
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
    closeModal(); await loadAliases();
    // 本人已有映射则摘掉顶部提醒条（否则本会话一直挂着，下次登录才消失）
    const bar = document.getElementById('aliasHintBar');
    if (bar && hasOwnAlias()) bar.remove();
    if (PG._aliasRefresh) PG._aliasRefresh(); // 仅当前页设置的回调；勿 fallback pageAccounts（会把 dev 当前页劫持成账户管理页）
  } catch (err) { alert(err.message); }
}
async function delAlias(id, name) {
  if (!confirm(`删除「${name}」的映射？（仅影响展示与统计口径，历史数据不动）`)) return;
  try { await apiDel(`/api/user-aliases/${id}`); await loadAliases(); if (PG._aliasRefresh) PG._aliasRefresh(); } catch (err) { alert(err.message); }
}

// ---------- 人员别名（GitCode login / git author → 平台用户名；todo/20260909.md） ----------
// loadAliases：登录后/映射变更后刷新缓存（两请求并发，省一个往返）
async function loadAliases() {
  const [aliases, problemTypes] = await Promise.all([
    api('/api/user-aliases').catch(() => []),
    api('/api/meta/problem-types').catch(() => null),
  ]);
  PG.aliases = aliases; PG.problemTypes = problemTypes;
  PG.aliasByLogin = {}; PG.aliasByGit = {}; PG.aliasByUser = {};
  (PG.aliases || []).forEach((a) => {
    if (a.gitcode_login) PG.aliasByLogin[a.gitcode_login.toLowerCase()] = a.platform_username;
    if (a.git_author) PG.aliasByGit[a.git_author.toLowerCase()] = a.platform_username;
    if (a.gitcode_login) PG.aliasByUser[a.platform_username.toLowerCase()] = a.gitcode_login;
  });
}
// aliasVendorName 映射行的归属供应商名（账号管理页账户映射表「归属」列；PG.admVendors 由该页加载）
function aliasVendorName(vendorID) {
  const v = (PG.admVendors || []).find((x) => x.id === vendorID);
  return v ? v.name : '供应商';
}
// PRESET_PTYPES 内置预置问题类型：仅作参考，展示时带「（预置）」标注，值本身不变（2026-10-19 用户定）
const PRESET_PTYPES = ['崩溃', '功能异常', '性能', '兼容性'];
// ptypeOptions 问题类型枚举（admin 可配，app_settings；未配置读默认）。cur 不在枚举内时并入（存量值不丢）
function ptypeOptions(cur) {
  const types = (PG.problemTypes && PG.problemTypes.length ? PG.problemTypes : PRESET_PTYPES);
  const all = cur && !types.includes(cur) ? [...types, cur] : types;
  return ['不指定', ...all];
}
// ptypeLabel 下拉展示文案：预置类型加「（预置）」标注（仅显示，提交值仍是原类型名）
function ptypeLabel(o) { return PRESET_PTYPES.includes(o) ? o + '（预置）' : o; }
// ptypeSelectHTML 问题类型下拉（确认面板共用；dev/admin 旁带「+」快捷新增入口，2026-09-29 用户定）
function ptypeSelectHTML(id, cur) {
  const opts = ptypeOptions(cur).map((o) => `<option value="${o === '不指定' ? '' : esc(o)}" ${o === cur || (!cur && o === '不指定') ? 'selected' : ''}>${esc(ptypeLabel(o))}</option>`).join('');
  const sel = `<select id="${id}" style="flex:1">${opts}</select>`;
  // 预置类型仅作参考的说明（随字段展示，编辑/只读均可见）
  const note = '<div class="muted" style="font-size:12px;margin-top:4px">预置类型仅作参考，请按实际情况归纳</div>';
  if (!canDev()) return `<span style="flex:1">${sel}${note}</span>`;
  // 「不指定」加引导文案（选项里写明新增入口），配合右侧 + 按钮
  const guided = sel.replace('>不指定</option>', '>不指定（新增点右侧 +）</option>');
  return `<span style="flex:1"><span style="display:flex;gap:6px;align-items:center">${guided}
    <button type="button" class="btn btn-sm" style="padding:2px 8px;flex-shrink:0" title="快捷新增问题类型（全局生效，所有库共用）" onclick="addPtypeQuick('${id}')">+</button></span>${note}</span>`;
}
// addPtypeQuick 确认面板快捷新增问题类型：输入→追加→下拉选中新值
async function addPtypeQuick(selId) {
  const v = prompt('新增问题类型名称（全局生效，所有库共用）：');
  if (!v || !v.trim()) return;
  try {
    const r = await apiPost('/api/meta/problem-types', { type: v.trim() });
    PG.problemTypes = r.types;
    const sel = document.getElementById(selId);
    if (sel) {
      const nv = v.trim();
      sel.innerHTML = ptypeOptions(nv).map((o) => `<option value="${o === '不指定' ? '' : esc(o)}" ${o === nv ? 'selected' : ''}>${esc(ptypeLabel(o))}</option>`).join('');
      sel.value = nv;
    }
  } catch (err) { alert(err.message); }
}

// aliasName：login/git author/平台用户名 → 「平台名（原名）」；未映射原样返回
// 供应商视角不套映射（权限设计 §10 拍板：供应商全站只显示原始 git id/登录名）
function aliasName(name) {
  if (!name) return '—';
  if (isVendor()) return name;
  const k = name.toLowerCase();
  const hit = (PG.aliasByLogin && PG.aliasByLogin[k]) || (PG.aliasByGit && PG.aliasByGit[k]);
  if (hit) return `${hit}（${name}）`;
  // 反方向：gitcode login 本身是中文名时，原始值=平台用户名，括号补 login（如 张示例（demo_gitcode））
  const lg = PG.aliasByUser && PG.aliasByUser[k];
  return lg ? `${name}（${lg}）` : name;
}
// accDevOwnerName：项目验收的开发责任人只显示平台姓名，不附带 GitCode 账户名。
function accDevOwnerName(name) {
  if (!name) return '—';
  if (isVendor()) return name;
  const k = name.toLowerCase();
  return (PG.aliasByLogin && PG.aliasByLogin[k]) || (PG.aliasByGit && PG.aliasByGit[k]) || name;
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
// libTypeTag 库类型角标：按线分色（RN=青/Flutter=紫/SDK=灰），与蓝色链接/其他标签区分（2026-10-23 颜色语义化）
function libTypeTag(t) {
  const cls = { rn: 't-teal', flutter: 't-purple', sdk: 't-indigo' }[t] || 't-gray';
  return tag(cls, (t || '').toUpperCase());
}
// TAG_PALETTE 非语义标签配色盘（2026-12-01 标签多样化）：按标签名哈希稳定取色，同名标签全站同色。
// 选色避开：蓝色（链接/t-pri）、框架类型色（RN=t-teal 青 / Flutter=t-purple 紫 / SDK=t-indigo 靛蓝）、
// 既有语义色（高=t-warn 橙 / 第一批=t-ok 绿 / 第二批=t-slate 蓝灰）与错误红（t-bad）。
const TAG_PALETTE = ['t-rose', 't-pink', 't-lime', 't-sand'];
// tagColorCls 字符串哈希（×31 累加，>>>0 保无符号）→ 配色盘取模；纯函数，供前端测试抽取。
function tagColorCls(t) {
  let h = 0;
  for (let i = 0; i < t.length; i++) h = (h * 31 + t.charCodeAt(i)) >>> 0;
  return TAG_PALETTE[h % TAG_PALETTE.length];
}
function tagsHTML(tags) {
  const arr = (tags || '').split(',').map((t) => t.trim()).filter(Boolean);
  // 语义色（2026-10-23 颜色区分）：优先级（含「高」）=橙、第一批=绿、第二批=蓝灰；其余按哈希取配色盘色（2026-12-01）；窄容器长组合自动换行
  const cls = (t) => t.includes('高') ? 't-warn' : t.includes('一批') ? 't-ok' : t.includes('二批') ? 't-slate' : tagColorCls(t);
  return arr.length ? `<div class="btags" style="max-width:110px">${arr.map((t) => `<span class="tag ${cls(t)}">${esc(t)}</span>`).join('')}</div>` : '<span class="mono">—</span>';
}
// ---- 归属方（库的供应商归属；一等属性：所有按库展示的列表统一有「归属方」列 + 筛选） ----
// vendorTag 归属方单元格：供应商=紫标公司名；未分配=灰标平台方
function vendorTag(vendorName) { return vendorName ? tag('t-purple', vendorName) : tag('t-gray', '平台方'); }
// vendorFilterHTML 归属方筛选下拉（值为供应商公司名；'_ours'=平台方；供应商角色不渲染——他们只有本方库）
function vendorFilterHTML(id, libs, cur) {
  if (isVendor()) return '';
  const opts = [...new Set(libs.map((l) => l.vendor_name).filter(Boolean))];
  return fItem('归属方', `<select id="${id}" style="width:auto"><option value="">全部</option><option value="_ours" ${cur === '_ours' ? 'selected' : ''}>平台方</option>${opts.map((v) => `<option value="${esc(v)}" ${cur === v ? 'selected' : ''}>${esc(v)}</option>`).join('')}</select>`);
}
// matchVendor 归属方筛选谓词（''=全部；'_ours'=平台方；其余按公司名精确匹配）
function matchVendor(lib, v) {
  if (!v) return true;
  return v === '_ours' ? !lib.vendor_name : (lib.vendor_name || '') === v;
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
// repoBranchLink：仓地址 + 批次分支 + 包路径拼成可点链接（批次详情扫描仓/目标仓用）；
// 链接落到 /tree/<branch>[/<product_path>]，文本同步展示完整路径，空仓地址降级纯文本。
function repoBranchLink(repo, branch, pkg) {
  if (!repo) return '—';
  const base = repo.replace(/\/+$/, '');
  let p = base;
  if (branch) p += '/tree/' + branch;
  if (pkg) p += '/' + pkg.replace(/^\/+|\/+$/g, '');
  const text = p.replace(/^https?:\/\//, '');
  return `<a href="${esc(p)}" target="_blank" rel="noopener noreferrer" title="${esc(p)}">${esc(text)}</a>`;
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

// ==================== 平台配置页 #/listconf ====================
// LISTCOLS：各列表的列定义注册表（页面渲染时注册），配置页据此提供显隐勾选 + 顺序调整。
const LISTCOLS = {}; // listKey → {label, columns}
// pageListConf：全局配置（问题类型枚举，全站生效，仅 admin 可改）+ 列表列显隐/顺序（localStorage，仅当前浏览器生效）
function pageListConf() {
  setNav('listconf'); setCrumb('平台配置');
  const ro = !isAdmin(); // 问题类型枚举仅 admin 可编辑（PUT 为 adminOnly）；其余角色只读查看
  const lists = Object.entries(LISTCOLS);
  renderInto(`
    <div class="card">
      <div class="card-h"><b>问题类型枚举</b><span class="mono" style="font-weight:400">确认面板的「问题类型」下拉选项（全局配置，全站生效；预置类型仅作参考，请按实际情况归纳）</span><div class="spacer"></div>
        ${ro ? '' : `<button class="btn btn-sm" onclick="addPtype()">+ 加类型</button>`}</div>
      <div class="card-b">
        <div id="ptypeList">${(PG.problemTypes || []).map((t, i) => `<div style="display:flex;gap:8px;align-items:center;padding:4px 0">
          <span class="tag t-pri">${esc(ptypeLabel(t))}</span><div class="spacer"></div>
          ${ro ? '' : `<button class="btn btn-sm" onclick="delPtype(${i})" ${(PG.problemTypes || []).length <= 1 ? 'disabled' : ''}>删除</button>`}</div>`).join('')}</div>
        ${ro ? '' : `<div style="display:flex;gap:8px;margin-top:10px">
          <button class="btn btn-pri btn-sm" onclick="savePtypes()">保存</button>
          <span class="mono" style="align-self:center">删除不影响存量已填值的展示</span>
        </div>`}
        ${ro && canDev() ? `<div style="display:flex;gap:8px;margin-top:10px">
          <input type="text" id="pt_append" placeholder="追加新类型（全局生效；只可追加，删除请联系管理员）" style="flex:1">
          <button class="btn btn-pri btn-sm" onclick="appendPtype()">追加</button></div>` : ''}
      </div>
    </div>
    <div class="card">
      <div class="card-h"><b>列表字段配置</b><span class="mono" style="font-weight:400">个人配置，仅当前浏览器生效</span></div>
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
function openModal(html, cls) {
  const box = document.getElementById('modalBox');
  box.className = 'modal' + (cls ? ' ' + cls : '');
  box.innerHTML = html;
  document.getElementById('mask').classList.add('show');
  document.body.style.overflow = 'hidden'; // 锁定背景滚动（防穿透）
}
function closeModal() {
  document.getElementById('mask').classList.remove('show');
  document.body.style.overflow = ''; // 恢复背景滚动
}
// showTempPassword 临时密码展示弹窗：alert 的文本无法选中复制，改用弹窗 + 只读输入框（默认全选）+ 复制按钮
function showTempPassword(title, pw) {
  openModal(`
    <div class="modal-h"><b>${esc(title)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>临时密码（仅此一次展示，请转达使用人）</label>
        <input type="text" id="tp_pw" readonly value="${esc(pw)}" style="font-family:monospace;font-size:16px;letter-spacing:1px;text-align:center"></div>
      <div class="hint">使用人首次登录会被要求修改密码。</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">关闭</button>
      <button class="btn btn-pri" id="tp_copy" onclick="copyTempPw()">复制密码</button></div>`);
  const inp = document.getElementById('tp_pw');
  inp.focus(); inp.select();
}
async function copyTempPw() {
  const inp = document.getElementById('tp_pw');
  try { await navigator.clipboard.writeText(inp.value); }
  catch { inp.focus(); inp.select(); document.execCommand('copy'); } // 非安全上下文降级
  const btn = document.getElementById('tp_copy');
  if (btn) btn.textContent = '已复制 ✓';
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
  closePickPops();
  if (show) {
    pop.hidden = false;
    openFloats.add(pop);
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
  closePickPops();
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
// 弹窗长表格行过滤（关联修复组弹窗等）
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
// showLoginView 登录区卡片切换：login 登录 / apply 申请账号 / status 查询状态 / chpw 首登改密
function showLoginView(name) {
  document.getElementById('loginBox').classList.remove('hidden');
  document.getElementById('main').classList.add('hidden');
  const map = { login: 'loginCard', apply: 'applyCard', status: 'statusCard', chpw: 'chpwCard' };
  Object.entries(map).forEach(([k, id]) => document.getElementById(id).classList.toggle('hidden', k !== name));
}
function showLogin() { showLoginView('login'); }
// showChpw 首登/重置后强制改密（已登录但 must_change_pw）；副标题带出当前账号，避免不知道在给谁改密
function showChpw() {
  const disp = me && me.name && me.name !== me.username ? `${me.name}（${me.username}）` : (me ? me.username : '');
  document.getElementById('chpw_sub').textContent = `当前账号：${disp}　·　首次登录需先修改密码`;
  showLoginView('chpw');
}
// applySubmit 提交账号申请（免登录；成功展示查询码一次）
async function applySubmit(e) {
  e.preventDefault();
  const err = document.getElementById('ap_err');
  err.textContent = '';
  const v = (x) => document.getElementById(x).value.trim();
  try {
    const r = await apiPost('/api/auth/apply', {
      username: v('ap_user'), org_id: v('ap_org'), // 用户名即姓名（2026-10-16 起不再单列姓名字段）
      role: document.getElementById('ap_role').value, reason: v('ap_reason'), password: document.getElementById('ap_pw').value,
    });
    const box = document.getElementById('ap_result');
    box.classList.remove('hidden');
    box.innerHTML = `<div class="hint" style="margin-top:10px">申请已提交，等待管理员审批。<br>查询码（仅此一次展示，请保存）：<b class="mono">${esc(r.query_code)}</b><br>可凭「用户名+查询码」在「查询申请状态」查看进度。</div>`;
    document.getElementById('ap_pw').value = '';
  } catch (e2) { err.textContent = e2.message; }
  return false;
}
// applyStatusSubmit 凭 用户名+查询码 查申请状态（免登录）
async function applyStatusSubmit(e) {
  e.preventDefault();
  const err = document.getElementById('qs_err');
  err.textContent = '';
  try {
    const u = encodeURIComponent(document.getElementById('qs_user').value.trim());
    const c = encodeURIComponent(document.getElementById('qs_code').value.trim());
    const r = await api(`/api/auth/apply/status?username=${u}&code=${c}`);
    const stMap = { pending: ['审批中', 't-warn'], approved: ['已通过（可直接登录）', 't-ok'], rejected: ['已驳回', 't-bad'] };
    const [txt, cls] = stMap[r.status] || [r.status, 't-gray'];
    const box = document.getElementById('qs_result');
    box.classList.remove('hidden');
    box.innerHTML = `<div style="margin-top:10px">状态：${tag(cls, txt)}${r.reject_reason ? `<div class="hint red" style="margin-top:6px">驳回原因：${esc(r.reject_reason)}</div>` : ''}</div>`;
  } catch (e2) { document.getElementById('qs_result').classList.add('hidden'); err.textContent = e2.message; }
  return false;
}
// changePwSubmit 首登/日常改密（登录态；成功后进入主界面）
async function changePwSubmit(e) {
  e.preventDefault();
  const err = document.getElementById('cp_err');
  err.textContent = '';
  const nw = document.getElementById('cp_new').value;
  if (nw !== document.getElementById('cp_new2').value) { err.textContent = '两次输入的新密码不一致'; return false; }
  try {
    await apiPost('/api/auth/change-password', { old_password: document.getElementById('cp_old').value, new_password: nw });
    me.must_change_pw = false;
    const p = loadAliases();
    showMain();
    await p;
    maybeAliasHint();
  } catch (e2) { err.textContent = e2.message; }
  return false;
}
// maybeAliasHint 开发角色未建 GitCode 映射时的顶部提醒（登录/改密/刷新后各评估一次；
// 会话内可关，下次登录再提醒——直到建映射为止；supplier 侧名册由 vendor_admin 管，dev 也可自助）
function maybeAliasHint() {
  if (!me || me.role !== 'dev') return;
  if (sessionStorage.getItem('aliasHintOff')) return;
  if ((PG.aliases || []).some((a) => a.platform_username === me.username || (me.name && a.platform_username === me.name))) return;
  if (document.getElementById('aliasHintBar')) return;
  const bar = document.createElement('div');
  bar.id = 'aliasHintBar';
  bar.className = 'hint blue';
  bar.style.cssText = 'border-radius:0;margin:0;display:flex;align-items:center;gap:8px';
  bar.innerHTML = '<span>你还没有维护 GitCode 映射（修复 commit / PR 无法归到你名下）。点右上角「GitCode 映射」创建；<b>GitCode 登录名填你个人主页 @ 后面的名称</b>。</span><div class="spacer"></div><button class="btn btn-sm">知道了</button>';
  const topbar = document.querySelector('.topbar');
  topbar.parentNode.insertBefore(bar, topbar.nextSibling);
  bar.querySelector('button').onclick = () => { sessionStorage.setItem('aliasHintOff', '1'); bar.remove(); };
}
// toggleSide 侧栏收缩/展开（收缩后只留图标，label 由 CSS 隐藏；nav-item title 悬浮全文；状态存 localStorage）
function toggleSide() {
  const collapsed = document.querySelector('.side').classList.toggle('collapsed');
  localStorage.setItem('sideCollapsed', collapsed ? '1' : '');
  const tg = document.getElementById('sideToggle');
  tg.textContent = collapsed ? '▶' : '◀';
  tg.title = collapsed ? '展开导航' : '收起导航';
}
// initSide：启动时恢复收缩状态（图标/label 显隐全走 CSS，无需改 DOM）
function initSide() {
  if (localStorage.getItem('sideCollapsed')) {
    document.querySelector('.side').classList.add('collapsed');
    const tg = document.getElementById('sideToggle');
    tg.textContent = '▶'; tg.title = '展开导航';
  }
}
function showMain() {
  document.getElementById('loginBox').classList.add('hidden');
  document.getElementById('main').classList.remove('hidden');
  // 展示名：申请时登记过姓名且与用户名不同 → 姓名（用户名）；否则用户名（新约定用户名即姓名）
  const disp = me.name && me.name !== me.username ? `${me.name}（${me.username}）` : me.username;
  document.getElementById('whoami').textContent = `${disp}（${roleName(me.role)}）`;
  // 头像取姓氏一个字（展示名首字符即姓；ASCII 取首字母大写）
  document.getElementById('avatar').textContent = [...(me.name || me.username)][0].toUpperCase();
  // 临时密码「建议改密」提示条（非强制；关闭后本次会话不再出现——sessionStorage）
  const oldBar = document.getElementById('pwHintBar');
  if (oldBar) oldBar.remove();
  if (me.suggest_change_pw && !sessionStorage.getItem('pwHintOff')) {
    const bar = document.createElement('div');
    bar.id = 'pwHintBar';
    bar.className = 'hint';
    bar.style.cssText = 'border-radius:0;margin:0;display:flex;align-items:center;gap:8px';
    bar.innerHTML = '<span>当前使用的是管理员下发的临时密码，建议尽快在右上角「修改密码」更换。</span><div class="spacer"></div><button class="btn btn-sm">知道了</button>';
    const topbar = document.querySelector('.topbar');
    topbar.parentNode.insertBefore(bar, topbar.nextSibling);
    bar.querySelector('button').onclick = () => { sessionStorage.setItem('pwHintOff', '1'); bar.remove(); };
  }
  // admin/审计导航：admin 与我方 viewer（全局只读）可见；供应商不可见（权限设计 §9）
  const canSeeAdmin = isAdmin() || isViewer();
  document.getElementById('navAdmin').classList.toggle('hidden', !canSeeAdmin);
  document.getElementById('navAccounts').classList.toggle('hidden', !canSeeAdmin);
  document.getElementById('navAdminGroup').classList.toggle('hidden', !canSeeAdmin);
  document.getElementById('navAudit').classList.toggle('hidden', !canSeeAdmin);
  document.getElementById('navVacct').classList.toggle('hidden', !isVendorAdmin());
  // 项目验收导航：全员可见（拍板 #19：供应商 dev/test 只读放开，原整页 403 废弃；后端同口径）
  document.getElementById('navAcc').classList.remove('hidden');
  refreshNavBadge();
  startTodoPoll();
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
    // 首登强制改密：先进改密卡，改完再进主界面
    if (me.must_change_pw) { showChpw(); return false; }
    // loadAliases 与首个页面的数据拉取并发（工作台渲染不依赖别名），省一轮串行往返
    const p = loadAliases();
    showMain();
    await p;
    maybeAliasHint();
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
// 侧栏「修复确认 / PR 评审」红色数字气泡（样式与待办一致）
async function refreshNavBadge(force) {
  try {
    const s = await getStats(force);
    const b = document.getElementById('navFgBadge');
    b.classList.toggle('hidden', !s.fix_groups_pending);
    b.textContent = fmtTodoCount(s.fix_groups_pending);
    const pb = document.getElementById('navPrBadge');
    pb.classList.toggle('hidden', !s.prs_reviewing);
    pb.textContent = fmtTodoCount(s.prs_reviewing);
  } catch {}
  refreshTodoBadge(); // 待办气泡（侧栏 + 顶栏铃铛）
}
// 待办气泡 5 分钟轮询（登录后启动一次）
let _todoPollStarted = false;
function startTodoPoll() {
  if (_todoPollStarted) return;
  _todoPollStarted = true;
  setInterval(refreshTodoBadge, 300000);
}

// ---------- 待办中心（todo/20261027-todo-center.md）：气泡 / 铃铛下拉 / 待办页 ----------

// fmtTodoCount 气泡数字（业界惯例 99+ 封顶）
function fmtTodoCount(n) { return n > 99 ? '99+' : String(n || 0); }
// todoAge 欠账时长人性化（<1h 刚刚；<24h N 小时；否则 N 天）
function todoAge(ts) {
  const d = Date.now() / 1000 - ts;
  if (d < 3600) return '刚刚';
  if (d < 86400) return Math.floor(d / 3600) + ' 小时';
  return Math.floor(d / 86400) + ' 天';
}
// todoRoleOf 类型 → 角色色点（D=开发蓝 T=测试绿 R=评审紫；F1=验收测试、F2=供应商反馈）
function todoRoleOf(t) {
  if (t === 'F1') return 'test';
  if (t === 'F2') return 'dev';
  return (t || '')[0] === 'D' ? 'dev' : (t || '')[0] === 'T' ? 'test' : 'review';
}

// updateExportBadge 用已知的可下载任务数刷新导出角标（导出任务页复用已拉取的 d.ready，免二次请求）
function updateExportBadge(ready) {
  const eb = document.getElementById('navExportBadge');
  if (!eb) return;
  const n = typeof ready === 'number' ? ready : 0;
  eb.classList.toggle('hidden', !n);
  eb.textContent = fmtTodoCount(n);
}
// refreshTodoBadge（待办已下线）：不再请求 /api/todos/count、不触发任何待办重算；仅保留导出任务完成角标刷新。
async function refreshTodoBadge() {
  try {
    const d = await api('/api/export-tasks');
    updateExportBadge(d && d.ready);
  } catch {}
}

// toggleTodoPanel 铃铛下拉：前 5 条最该处理的 + 查看全部；点外部/Esc 关闭
async function toggleTodoPanel(ev) {
  if (ev) ev.stopPropagation();
  const old = document.getElementById('todoPanel');
  if (old) { closeTodoPanel(); return; }
  closeNoteBubble(); closeModal();
  const p = document.createElement('div');
  p.className = 'todo-panel'; p.id = 'todoPanel';
  p.innerHTML = '<div class="tp-h">待办通知</div><div class="tp-list"><div class="empty">加载中…</div></div>';
  p.addEventListener('click', (e) => e.stopPropagation());
  document.body.appendChild(p);
  document.addEventListener('click', closeTodoPanel);
  document.addEventListener('keydown', todoPanelEsc);
  try {
    const d = await apiTodo('/api/todos?page_size=5');
    const rows = (d.items || []).map((it) => `
      <div class="tp-item" onclick="closeTodoPanel();go('${it.link}')">
        <span class="todo-dot ${todoRoleOf(it.type)}"></span>
        <div class="t">${esc(it.title)}<div class="m">${esc(it.library_name || '平台')} · ${esc(it.type)}</div></div>
        <span class="todo-age ${['D5','D6'].includes(it.type) ? 'hot' : ''}">${todoAge(it.first_seen_at)}</span>
      </div>`).join('');
    p.querySelector('.tp-list').innerHTML = rows || '<div class="empty">没有待办，都处理完了</div>';
    p.querySelector('.tp-h').innerHTML = `待办通知 <span class="mono" style="margin-left:8px;color:var(--bad)">${d.total || 0}</span>`;
    const all = document.createElement('a');
    all.className = 'tp-all'; all.textContent = `查看全部 ${d.total || 0} 条 →`;
    all.onclick = () => { closeTodoPanel(); go('#/todos'); };
    p.appendChild(all);
  } catch (e) {
    p.querySelector('.tp-list').innerHTML = `<div class="empty">加载失败：${esc(e.message)}</div>`;
  }
}
function closeTodoPanel() {
  const p = document.getElementById('todoPanel');
  if (p) p.remove();
  document.removeEventListener('click', closeTodoPanel);
  document.removeEventListener('keydown', todoPanelEsc);
}
function todoPanelEsc(e) { if (e.key === 'Escape') closeTodoPanel(); }

// pageTodos 待办页：统计条 + 按类型/按库/按时间分组（分组卡可折叠，PG.todoCollapsed 会话记忆） + 近 7 天已消除留痕
// todoGroupCollapsed 分组默认折叠态：无记忆时第一组展开、其余收起（防长页面一直下拉）
function todoGroupCollapsed(stored, gi) { return stored !== undefined ? stored : gi > 0; }
function toggleTodoGroup(key, def) {
  PG.todoCollapsed = PG.todoCollapsed || {};
  PG.todoCollapsed[key] = !todoGroupCollapsed(PG.todoCollapsed[key], def);
  applyTodoGroupDOM(); // 纯 DOM 切换，不重拉数据（原来 pageTodos() 会整页刷新）
}
function toggleAllTodoGroups(collapse) {
  PG.todoCollapsed = PG.todoCollapsed || {};
  document.querySelectorAll('[data-tg]').forEach((el) => { PG.todoCollapsed[el.dataset.tg] = collapse; });
  applyTodoGroupDOM();
}
// applyTodoGroupDOM 按 PG.todoCollapsed 同步各分组卡的显隐与箭头（不触发任何请求）
function applyTodoGroupDOM() {
  document.querySelectorAll('[data-tg]').forEach((card) => {
    const collapsed = !!(PG.todoCollapsed || {})[card.dataset.tg];
    const body = card.querySelector('.card-b');
    if (body) body.style.display = collapsed ? 'none' : '';
    const b = card.querySelector('.card-h b');
    if (b) b.textContent = (collapsed ? '▸ ' : '▾ ') + b.textContent.replace(/^[▸▾] /, '');
  });
}
async function pageTodos(force = false) {
  const _s = PG._seq;
  setNav('todos'); setCrumb('待办事项');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const dayStart = Math.floor(new Date().setHours(0, 0, 0, 0) / 1000); // 浏览器本地零点（与今日统计/日期分组同口径）
    const ft = PG.todoType || '', fl = PG.todoLib || '';
    const filtered = !!(ft || fl);
    const page = PG.todoPage || 1;
    const qs = filtered
      ? `&type=${encodeURIComponent(ft)}&library_id=${encodeURIComponent(fl)}&page=${page}&page_size=200`
      : '&page_size=500';
    const [smD, listD, doneD, libs] = await Promise.all([
      apiTodo('/api/todos/summary?day_start=' + dayStart, force),
      apiTodo('/api/todos?x=1' + qs, force),
      apiTodo('/api/todos?status=resolved&page_size=500', force),
      api('/api/libraries').catch(() => []),
      refreshTodoBadge(force), // 页面实时重算后同步侧栏/铃铛，避免验收等待办已出现但角标仍是旧值
    ]);
    const sm = smD.summary, typeNames = smD.type_names || {};
    PG.todoGroup = PG.todoGroup || 'type';
    const group = PG.todoGroup;
    const libName = {}; (libs || []).forEach((l) => { libName[l.id] = l.name; });
    const items = listD.items || [];
    const rowHTML = (it) => `
      <div class="todo-row">
        <span class="todo-dot ${todoRoleOf(it.type)}"></span>
        <div class="t"><a class="link" href="${it.link}">${esc(it.title)}</a>
          <div class="m">${esc(it.library_name || '平台')} · ${esc(typeNames[it.type] || it.type)} · 首次 ${fmtTime(it.first_seen_at)}</div></div>
        <span class="todo-age ${['D5','D6'].includes(it.type) ? 'hot' : ''}">${todoAge(it.first_seen_at)}</span>
        <a class="btn btn-sm" href="${it.link}">去处理</a>
      </div>`;
    // 分组：type=按类型（D5/D6 回退置顶）；lib=按库；day=按首次欠账日期（前端本地时区，与 by_day 服务端时区脱钩）
    let groups = [];
    if (group === 'type') {
      const order = ['D5','D6','D2','D4','D3','T2','T1','R1','R2','F1','F2'];
      groups = order.filter((t) => (sm.by_type || {})[t]).map((t) => [
        typeNames[t] || t, items.filter((it) => it.type === t)]);
    } else if (group === 'lib') {
      const byLib = {};
      items.forEach((it) => { (byLib[it.library_id] = byLib[it.library_id] || []).push(it); });
      groups = Object.entries(byLib).map(([lid, arr]) => [
        lid ? (libName[lid] || arr[0].library_name || lid) : '平台事务', arr]);
    } else {
      const days = [...new Set(items.map((it) => new Date(it.first_seen_at * 1000).toLocaleDateString('sv')))].sort().reverse();
      const today = new Date().toLocaleDateString('sv');
      const yesterday = new Date(Date.now() - 86400000).toLocaleDateString('sv');
      groups = days.map((d) => [
        `${d === today ? '今天' : d === yesterday ? '昨天' : d} 欠下`,
        items.filter((it) => new Date(it.first_seen_at * 1000).toLocaleDateString('sv') === d)]);
    }
    const doneRows = (doneD.items || []).filter((it) => it.resolved_at * 1000 >= Date.now() - 7 * 86400000)
      .map((it) => `<div class="todo-row"><span class="todo-dot ${todoRoleOf(it.type)}" style="opacity:.35"></span>
        <div class="t" style="color:var(--sub)">${esc(it.title)}<div class="m">已自动消除 · ${fmtTime(it.resolved_at)}</div></div></div>`).join('');
    renderIntoS(_s, `
      <div class="hint blue" style="display:flex;align-items:center">完成对应操作后，待办会自动消除；已消除的记录在此保留 7 天。
        <div class="spacer"></div>
        <button class="btn btn-sm" onclick="pageTodos(true);refreshTodoBadge(true)">刷新</button>
        ${isAdmin() ? `<button class="btn btn-sm" style="margin-left:8px" onclick="runTodoCompute()">全量补算</button>` : ''}</div>
      <div style="display:flex;gap:12px;margin-bottom:10px;flex-wrap:wrap;align-items:center">
        <span class="mono">待处理 <b style="color:var(--bad)">${sm.open_total}</b></span>
        <span class="mono">今日新增 ${sm.today_new}</span>
        <span class="mono">今日已消除 ${sm.today_done}</span>
        <div class="spacer"></div>
        ${!filtered ? `<div class="todo-seg">${[['type','按类型'],['lib','按库'],['day','按时间']].map(([v, l]) =>
          `<div class="opt${group === v ? ' on' : ''}" onclick="PG.todoGroup='${v}';pageTodos()">${l}</div>`).join('')}</div>
        <a class="link" style="font-size:12px" href="javascript:void(0)" onclick="toggleAllTodoGroups(false)">全部展开</a>
        <a class="link" style="font-size:12px" href="javascript:void(0)" onclick="toggleAllTodoGroups(true)">全部收起</a>` : ''}
      </div>
      <div style="display:flex;gap:10px;margin-bottom:14px;flex-wrap:wrap;align-items:center">
        ${fItem('类型', `<select id="todo_ft" style="width:auto"><option value="">全部</option>${Object.entries(typeNames).map(([t, n]) => `<option value="${t}" ${ft === t ? 'selected' : ''}>${esc(n)}</option>`).join('')}</select>`)}
        ${fItem('库', `<select id="todo_fl" style="width:auto;max-width:260px"><option value="">全部</option>${(libs || []).map((l) => `<option value="${l.id}" ${fl === l.id ? 'selected' : ''}>${esc(l.name)}</option>`).join('')}</select>`)}
        <button class="btn btn-pri btn-sm" onclick="applyTodoFilter()">筛选</button>
        ${filtered ? '<button class="btn btn-sm" onclick="clearTodoFilter()">清空</button>' : ''}
      </div>
      ${filtered ? `
        <div class="card"><div class="card-h"><b>筛选结果</b><span class="mono">${listD.total} 条</span></div>
          <div class="card-b">${items.map(rowHTML).join('') || '<div class="empty">该条件下没有待办</div>'}</div></div>
        <div style="display:flex;gap:10px;align-items:center;justify-content:center;margin:12px 0">
          <button class="btn btn-sm" ${page <= 1 ? 'disabled' : ''} onclick="PG.todoPage=${page - 1};pageTodos()">上一页</button>
          <span class="mono">第 ${page} 页 · 共 ${listD.total} 条（每页 200）</span>
          <button class="btn btn-sm" ${page * 200 >= (listD.total || 0) ? 'disabled' : ''} onclick="PG.todoPage=${page + 1};pageTodos()">下一页</button>
        </div>`
      : items.length === 0 ? '<div class="card"><div class="card-b"><div class="empty">没有待办，都处理完了</div></div></div>'
        : groups.filter(([, arr]) => arr.length > 0).map(([title, arr], gi) => {
          const gkey = group + ':' + title;
          const collapsed = todoGroupCollapsed((PG.todoCollapsed || {})[gkey], gi);
          // 默认态落进记忆（纯 DOM 折叠 applyTodoGroupDOM 依赖完整映射，否则首次点击会把未点组全展开）
          PG.todoCollapsed = PG.todoCollapsed || {};
          if (PG.todoCollapsed[gkey] === undefined) PG.todoCollapsed[gkey] = collapsed;
          return `
        <div class="card" data-tg="${esc(gkey)}"><div class="card-h" style="cursor:pointer" title="点击折叠/展开" onclick="toggleTodoGroup('${jsStr(gkey)}', ${gi > 0})"><b>${collapsed ? '▸' : '▾'} ${esc(title)}</b><span class="mono">${arr.length} 条</span></div>
          <div class="card-b"${collapsed ? ' style="display:none"' : ''}>${arr.map(rowHTML).join('')}</div></div>`;
        }).join('')}
      ${!filtered && (listD.total || 0) > items.length ? `<div class="hint">条目较多，仅显示前 ${items.length} 条（共 ${listD.total} 条）；可用上方类型/库筛选后分页处理。</div>` : ''}
      ${doneRows ? `<div class="card"><div class="card-h"><b>近 7 天已消除</b><span class="mono">处理完成自动留痕</span></div>
        <div class="card-b">${doneRows}</div></div>` : ''}`);
  } catch (err) { pageError(err); }
}
// applyTodoFilter / clearTodoFilter 类型+库筛选（服务端过滤+分页，解决 500 条截断后条目不可达）
function applyTodoFilter() {
  PG.todoType = document.getElementById('todo_ft').value;
  PG.todoLib = document.getElementById('todo_fl').value;
  PG.todoPage = 1;
  pageTodos();
}
function clearTodoFilter() {
  PG.todoType = ''; PG.todoLib = ''; PG.todoPage = 1;
  pageTodos();
}
// runTodoCompute admin 手动补算一轮（补算后刷新列表与气泡）
async function runTodoCompute() {
  try {
    await apiPost('/api/admin/todos/run');
    await pageTodos(); refreshTodoBadge();
  } catch (err) { alert(err.message); }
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
  // 任何重渲（跳页/组折叠/翻页/筛选）都关掉备注气泡——它挂 body 上不随内容区消失，
  // 源单元格已不存在，留着就是悬浮孤儿（2026-10-27 实测：点组头折叠不关）
  closeNoteBubble();
  const el = document.getElementById('content');
  // 滚动策略：route() 跳页显式置 _keepScroll=0 回顶；其余（同页重载/页内重渲/保存后刷新）默认保持当前位置。
  // 必须在替换内容前读取——「加载中…」短页会压塌文档高度，事后再读 scrollY 已是 0。
  const y = PG._keepScroll != null ? PG._keepScroll : window.scrollY;
  PG._keepScroll = null;
  const isLoading = html === '<div class="empty">加载中…</div>';
  // 原地重载的加载占位：撑住原内容高度，文档不塌、滚动不被浏览器挤回顶部（最终渲染时清除）
  if (isLoading && el.offsetHeight > 0) el.style.minHeight = el.offsetHeight + 'px';
  el.innerHTML = html;
  if (!isLoading && el.style.minHeight) el.style.minHeight = '';
  window.scrollTo(0, y);
}
// renderIntoS(seq, html) 代次守卫版
function renderIntoS(seq, html) { renderInto(html, seq); }
// reloadKeepScroll 原地重载并保持滚动位置（保存确认/解除关联等场景：
// 避免重载开头的「加载中…」短页把文档高度压塌、浏览器滚动被挤回顶部——等最终渲染完再恢复）。
// 注意必须传函数（() => pageXxx()）：直接传 promise 会先执行 pageXxx 渲染加载中、滚动已塌了才读 scrollY。
async function reloadKeepScroll(fn) {
  const y = window.scrollY;
  await fn();
  window.scrollTo(0, y);
}
function pageError(err) { renderInto(errHint('加载失败：' + err.message)); }

// scrollRestore 路由滚动位置：同页重载保持不动；跨页返回（详情↔来源页往返）恢复该页上次的位置，
// 首次进入回顶部。离开时把旧页 scrollY 记进 PG._scrollPos（会话级，随刷新清空）。
function scrollRestore(PG, h0, y) {
  PG._scrollPos = PG._scrollPos || {};
  if (PG._lastHash && PG._lastHash !== h0) PG._scrollPos[PG._lastHash] = y;
  if (h0 === PG._lastHash) return y;
  return PG._scrollPos[h0] || 0;
}

// goBack 详情页「← 返回」：来源是不同类页面（列表/修复组等）时走 history.back() 回来源；
// 同家族详情间连续翻页（上一条/下一条连续确认）后直接回兜底页，避免 N 条详情逐条倒退才能出去；
// 直接打开详情（无来源 hash）时同样回退到兜底页。
function goBack(fallback) {
  const p = PG._prevHash, cur = location.hash;
  const sec = (h) => (h || '').split('/')[1];
  const sameDetail = ['issue', 'case'].includes(sec(cur)) && sec(p) === sec(cur);
  if (p && p !== cur && !sameDetail) history.back();
  else go(fallback);
}

function route() {
  if (!me) return;
  PG._seq = (PG._seq || 0) + 1; // 每次路由换代次令牌
  PG.confirmDirty = false; // 页面重渲染即丢弃旧面板的脏标记
  PG._aliasRefresh = null; // 映射保存后的页面刷新回调随路由失效，由各页面自行重设
  closeModal(); // 关掉悬挂弹窗
  closeTodoPanel(); // 跳页顺带关铃铛下拉
  closeNoteBubble(); // 跳页顺带关备注气泡（挂 body 上，renderInto 也清，双保险）
  const h0 = location.hash || '#/dash';
  PG._keepScroll = scrollRestore(PG, h0, window.scrollY);
  if (PG._lastHash && PG._lastHash !== h0) PG._prevHash = PG._lastHash; // 记录来源页（goBack 返回用）
  PG._lastHash = h0;
  const h = h0;
  const qIdx = h.indexOf('?'); // hash 查询串（如 #/prs?lib=x&rev=me&st=评审中，待办带筛选跳转）
  const hPath = qIdx >= 0 ? h.slice(0, qIdx) : h;
  const hQuery = qIdx >= 0 ? h.slice(qIdx + 1) : '';
  const parts = hPath.slice(2).split('/');
  window.scrollTo(0, 0);
  switch (parts[0]) {
    case 'batch': return pageBatch(parts[1]);
    case 'issue': if (parts[2]) PG.issueTab = parts[2]; return pageIssue(parts[1]); // 支持 #/issue/{id}/fix 直达 tab（待办跳转）
    case 'case': if (parts[3]) PG.caseTab = parts[3]; return pageCase(parts[1], parts[2]); // 支持 #/case/{typ}/{id}/fix
    case 'fixgroups': return pageFixGroups();
    case 'fixgroup': return pageFixGroup(parts[1]);
    case 'allfindings': return pageAllFindings();
    case 'testsuites': return pageTestSuites();
    case 'prs': PG.prQuery = hQuery; return pagePRs();
    case 'acceptance': return parts[1] ? (parts[3] ? pageAccIssueDetail(parts[1], parts[3]) : pageAccDetail(parts[1])) : pageAcceptance();
    case 'stats': return pageStats();
    case 'todos': location.replace('#/dash'); return; // 待办页已下线：替换当前历史项回工作台（防后退死循环），hashchange 再触发工作台渲染
    case 'exports': return pageExportTasks();
    case 'listconf': return pageListConf();
    case 'guide': return pageGuide();
    case 'admin':
      if (isAdmin() || isViewer()) return pageAdmin();
      renderInto(errHint('需要管理员权限'));
      return;
    case 'accounts':
      if (isAdmin() || isViewer()) return pageAccounts();
      renderInto(errHint('需要管理员权限'));
      return;
    case 'vacct':
      if (isVendorAdmin()) return pageVendorAcct();
      renderInto(errHint('需要供应商管理员权限'));
      return;
    case 'audit':
      if (isAdmin() || isViewer()) return pageAudit();
      renderInto(errHint('需要管理员权限'));
      return;
    default: return pageDash();
  }
}

// ==================== 1. 工作台 #/dash ====================
PG.dashFilter = PG.dashFilter || { type: '', vendor: '', owner: '', todo: [], q: '', branch: '', pusher: '', sort: '', desc: false };
// DASH_COLUMNS 工作台库列表列定义（客户端排序用 sortVal）
// caseNumColor 不通过/库问题计数色（>0 红）；caseFullColor 已执行=总数绿、未满橙、全零灰
function caseNumColor(n, done, total) {
  if ((n || 0) > 0) return 'var(--bad)';
  return (total || 0) > 0 && done === total ? 'var(--ok)' : 'var(--sub)'; // 全通过也绿（0/0 无数据保持灰）
}
function caseFullColor(done, total) { return (total || 0) > 0 && done === total ? 'var(--ok)' : (done || 0) > 0 ? 'var(--warn)' : 'var(--sub)'; }
const DASH_COLUMNS = [
  { key: 'name', label: '库', sortable: true, sortVal: (r) => r.l.name, thStyle: 'min-width:290px', render: (r) => `<div class="lib-flex"><b style="white-space:nowrap"><a href="${esc(r.href)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()">${esc(r.l.name)}</a></b>${r.l.project_type ? libTypeTag(r.l.project_type) : ''}</div><a class="mono" href="${esc(r.href)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()" style="font-size:11px;display:block;max-width:300px;white-space:normal;word-break:break-all">${esc(r.path)}</a>` },
  { key: 'vendor', label: '归属方', sortable: true, defVisible: false, sortVal: (r) => r.l.vendor_name || '', render: (r) => r.l.vendor_name ? tag('t-purple', r.l.vendor_name) : tag('t-gray', '平台方') },
  { key: 'tags', label: '标签', render: (r) => tagsHTML(r.l.tags) },
  { key: 'owners', label: '责任人', sortable: true, sortVal: (r) => r.l.dev_owner || '', render: (r) => ownerCell(r.l.dev_owner, r.l.test_owner) },
  { key: 'reviewer', label: '评审人', sortable: true, sortVal: (r) => r.l.reviewer || '', render: (r) => r.l.reviewer ? esc(r.l.reviewer) : '<span class="mono">—</span>' },
  { key: 'batches', label: '扫描批次', thStyle: 'min-width:180px', render: (r) => r.batchTags },
  { key: 'pusher', label: '推送人', defVisible: false, thStyle: 'white-space:nowrap', render: (r) => r.pushers || '<span class="mono">—</span>' },
  { key: 'bb', label: '黑盒用例(测/开)', sortable: true, cls: 'cell-c', sortVal: (r) => r.p.bb_total || 0, render: (r) => `<span class="mono" title="测=不通过/已执行/总数；开=库问题/已确认/总数">测 <span style="color:${caseNumColor(r.p.bb_test_fail, r.p.bb_tested, r.p.bb_total)}">${r.p.bb_test_fail || 0}</span>/<span style="color:${caseFullColor(r.p.bb_tested, r.p.bb_total)}">${r.p.bb_tested || 0}/${r.p.bb_total || 0}</span><br>开 <span style="color:${caseNumColor(r.p.bb_lib_issue, r.p.bb_deved, r.p.bb_total)}">${r.p.bb_lib_issue || 0}</span>/<span style="color:${caseFullColor(r.p.bb_deved, r.p.bb_total)}">${r.p.bb_deved || 0}/${r.p.bb_total || 0}</span></span>` },
  { key: 'gb', label: '灰盒用例(测/开)', sortable: true, cls: 'cell-c', sortVal: (r) => r.p.gb_total || 0, render: (r) => `<span class="mono" title="测=不通过/已执行/总数；开=库问题/已确认/总数">测 <span style="color:${caseNumColor(r.p.gb_test_fail, r.p.gb_tested, r.p.gb_total)}">${r.p.gb_test_fail || 0}</span>/<span style="color:${caseFullColor(r.p.gb_tested, r.p.gb_total)}">${r.p.gb_tested || 0}/${r.p.gb_total || 0}</span><br>开 <span style="color:${caseNumColor(r.p.gb_lib_issue, r.p.gb_deved, r.p.gb_total)}">${r.p.gb_lib_issue || 0}</span>/<span style="color:${caseFullColor(r.p.gb_deved, r.p.gb_total)}">${r.p.gb_deved || 0}/${r.p.gb_total || 0}</span></span>` },
  { key: 'demo', label: '白盒用例(测/开)', sortable: true, cls: 'cell-c', sortVal: (r) => r.p.demo_total || 0, render: (r) => `<span class="mono" title="测=不通过/已执行/总数；开=库问题/已确认/总数">测 <span style="color:${caseNumColor(r.p.demo_test_fail, r.p.demo_tested, r.p.demo_total)}">${r.p.demo_test_fail || 0}</span>/<span style="color:${caseFullColor(r.p.demo_tested, r.p.demo_total)}">${r.p.demo_tested || 0}/${r.p.demo_total || 0}</span><br>开 <span style="color:${caseNumColor(r.p.demo_lib_issue, r.p.demo_deved, r.p.demo_total)}">${r.p.demo_lib_issue || 0}</span>/<span style="color:${caseFullColor(r.p.demo_deved, r.p.demo_total)}">${r.p.demo_deved || 0}/${r.p.demo_total || 0}</span></span>` },
  { key: 'findings', label: '白盒问题确认', sortable: true, cls: 'cell-c', sortVal: (r) => r.pct, render: (r) => `<span class="mono" title="有效问题(开发判是问题)/已确认(含非问题)/总数"><span style="color:${caseNumColor(r.p.findings_valid, r.p.findings_confirmed, r.p.findings_total)}">${r.p.findings_valid || 0}</span>/<span style="color:${caseFullColor(r.p.findings_confirmed, r.p.findings_total)}">${r.p.findings_confirmed || 0}/${r.p.findings_total || 0}</span></span>` },
  { key: 'groups', label: '修复组', sortable: true, sortVal: (r) => r.p.pending_groups || 0, render: (r) => r.p.pending_groups ? tag('t-warn', `${r.p.pending_groups} 待确认`) : '<span class="mono" style="white-space:nowrap">无待确认</span>' },
  { key: 'pr', label: 'PR', render: (r) => {
    const c = [];
    if (r.p.pr_open) c.push(tag('t-purple', `${r.p.pr_open} 评审中`));
    if (r.p.pr_merged) c.push(tag('t-ok', `${r.p.pr_merged} 已合入`));
    if (r.p.pr_closed) c.push(tag('t-gray', `${r.p.pr_closed} 已关闭`));
    return c.join(' ') || '<span class="mono">—</span>';
  } },
];
LISTCOLS.dash = { label: '工作台 · 库列表', columns: DASH_COLUMNS };
// DASH_CHK 勾选列（仅 admin 拼入列首；批量指派/删除用；表头全选框=勾选当前筛选结果全部行）
const DASH_CHK = { key: '_chk', label: '', always: true, thStyle: 'width:30px',
  thRaw: '<input type="checkbox" id="libchkAll" title="全选当前筛选结果">',
  render: (r) => `<input type="checkbox" class="libchk" value="${r.l.id}" onclick="event.stopPropagation()">` };
// dashCheckedLibs：当前勾选库 id 列表
function dashCheckedLibs() { return [...document.querySelectorAll('.libchk:checked')].map((c) => c.value); }
// syncDashChk：刷新表头全选框状态（含半选）与「已选 N / M」计数
function syncDashChk() {
  const boxes = [...document.querySelectorAll('.libchk')];
  const n = boxes.filter((b) => b.checked).length;
  const cnt = document.getElementById('dashSelCnt');
  if (cnt) cnt.textContent = `已选 ${n} / ${boxes.length}`;
  const all = document.getElementById('libchkAll');
  if (all) { all.checked = n > 0 && n === boxes.length; all.indeterminate = n > 0 && n < boxes.length; }
}
// openAssignOwner：勾选后指派（弹窗只填人名，不在弹窗里挑库）；role=dev/test/reviewer（评审人仅 admin）
function openAssignOwner(role) {
  const ids = dashCheckedLibs();
  if (!ids.length) return alert('先勾选要指派的库');
  const roleName = role === 'dev' ? '开发' : role === 'test' ? '测试' : '评审人';
  const names = (PG.libs || []).filter((l) => ids.includes(l.id)).map((l) => l.name);
  openModal(`
    <div class="modal-h"><b>指派${roleName}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>已选 ${ids.length} 个库</label>
        <div class="mono" style="font-size:12px;max-height:120px;overflow:auto">${names.map(esc).join('<br>')}</div></div>
      <div class="f-row"><label>${roleName}（留空=不动）</label><input type="text" id="as_name" placeholder="姓名（登录用户名）"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAssignOwner('${role}')">指派</button></div>`);
  PG._assignIds = ids;
}
async function submitAssignOwner(role) {
  try {
    const body = { library_ids: PG._assignIds || [] };
    body[role === 'dev' ? 'dev_owner' : role === 'test' ? 'test_owner' : 'reviewer'] = document.getElementById('as_name').value.trim();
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
// openAssignVendor：勾选库批量分配/改派给供应商（admin，权限 G2；一库一家，历史数据跟着库走）
async function openAssignVendor() {
  const ids = dashCheckedLibs();
  if (!ids.length) return alert('先勾选要分配的库');
  const names = (PG.libs || []).filter((l) => ids.includes(l.id)).map((l) => l.name);
  let vendors = [];
  try { vendors = await api('/api/vendors'); } catch (err) { return alert(err.message); }
  if (!vendors.length) return alert('还没有供应商公司，请先在 admin 页「账号管理」卡新建');
  openModal(`
    <div class="modal-h"><b>分配库给供应商</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>已选 ${ids.length} 个库</label>
        <div class="mono" style="font-size:12px;max-height:120px;overflow:auto">${names.map(esc).join('<br>')}</div></div>
      <div class="f-row"><label>供应商公司</label><select id="av_vendor">
        ${vendors.map((v) => `<option value="${v.id}">${esc(v.name)}（组织 ID ${v.seq}）</option>`).join('')}</select></div>
      <div class="hint">一库一家：分配后该供应商可见并可确认这些库的全部数据（含历史）；改派/收回即时生效。</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAssignVendor()">分配</button></div>`);
  PG._avIds = ids;
}
async function submitAssignVendor() {
  try {
    const r = await apiPut('/api/libraries/assign-vendor', { library_ids: PG._avIds || [], vendor_id: document.getElementById('av_vendor').value });
    closeModal(); alert(`已分配 ${r.assigned} 个库`); pageDash();
  } catch (err) { alert(err.message); }
}
// revokeVendor：勾选库收回分配（vendor_id 置空=我方直管；供应商立即不可见，数据保留）
async function revokeVendor() {
  const ids = dashCheckedLibs();
  if (!ids.length) return alert('先勾选要收回的库');
  const names = (PG.libs || []).filter((l) => ids.includes(l.id)).filter((l) => l.vendor_name).map((l) => `${l.name}（${l.vendor_name}）`);
  if (!confirm(`收回 ${ids.length} 个库的供应商分配？${names.length ? '\n当前归属：\n' + names.join('\n') : ''}\n收回后供应商立即不可见，数据保留。`)) return;
  try {
    const r = await apiPut('/api/libraries/assign-vendor', { library_ids: ids, vendor_id: '' });
    alert(`已收回 ${r.assigned} 个库`); pageDash();
  } catch (err) { alert(err.message); }
}
// dashAgg 工作台顶部统计卡聚合：对「筛选后的库行」求和（libraries-progress 每库明细），统计随筛选刷新。
// rows 元素需带 p（该库 LibraryProgress）与 batches（该库批次数组）。
function dashAgg(rows) {
  const a = {
    libs: rows.length, batches: 0,
    bbPend: 0, bbTot: 0, gbPend: 0, gbTot: 0, dmPend: 0, dmTot: 0,
    fTot: 0, fDone: 0, fValid: 0, prTot: 0, prRev: 0, fgPend: 0,
  };
  rows.forEach(({ p, batches }) => {
    a.batches += (batches || []).length;
    a.bbPend += p.bb_pending || 0; a.bbTot += p.bb_total || 0;
    a.gbPend += p.gb_pending || 0; a.gbTot += p.gb_total || 0;
    a.dmPend += p.demo_pending || 0; a.dmTot += p.demo_total || 0;
    a.fTot += p.findings_total || 0; a.fDone += p.findings_confirmed || 0; a.fValid += p.findings_valid || 0;
    a.prTot += (p.pr_open || 0) + (p.pr_merged || 0) + (p.pr_closed || 0); a.prRev += p.pr_open || 0;
    a.fgPend += p.pending_groups || 0;
  });
  return a;
}
async function pageDash() {
  const _s = PG._seq;
  setNav('dash'); setCrumb('工作台');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    // 三个请求互相独立，一轮并发全发（统计卡改为对筛选结果前端聚合，不再拉全局 /api/stats）
    const [libs, progAll, batchArr] = await Promise.all([
      api('/api/libraries'), api('/api/libraries-progress'), api('/api/batches'),
    ]);
    const batchesMap = {};
    batchArr.forEach((b) => (batchesMap[b.library_id] = batchesMap[b.library_id] || []).push(b));
    PG.libs = libs;
    PG.dashEx = Object.fromEntries(libs.map((l) => [l.id, { prog: progAll[l.id] || {}, batches: batchesMap[l.id] || [] }])); // 库 id → 进度+批次
    renderDash(_s);
  } catch (err) { pageError(err); }
}
// renderDash 纯渲染（数据在 PG.libs/PG.dashEx，renderAdmin 同模式）：
// 表头排序只重渲不 refetch；筛选应用/清空/只看我的仍走 pageDash 重拉（口径未变）。
function renderDash(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY; // 页内重渲保持滚动位置
  try {
    const libs = PG.libs, exMap = PG.dashEx;
    const df = PG.dashFilter;
    if (!Array.isArray(df.todo)) df.todo = df.todo ? [df.todo] : []; // 兼容旧的单值状态
    if (!Array.isArray(df.tags)) df.tags = [];
    // 标签选项随库类型收敛；已选标签不在类型内时清掉（防选项与筛选自相矛盾）
    const dashTagOpts = libTagOptions(libs.filter((l) => !df.type || l.project_type === df.type));
    df.tags = df.tags.filter((t) => dashTagOpts.includes(t));
    const rows = libs
      .filter((l) => {
        if (df.type && l.project_type !== df.type) return false;
        if (!matchVendor(l, df.vendor)) return false;
        if (df.owner) {
          const o = df.owner.toLowerCase();
          // 兼容匹配：原值（用户名）/别名映射后的中文名/反向展开（筛 login 命中中文名责任人）任一即可
          const hit = (v) => {
            if (!v) return false;
            if (v.toLowerCase().includes(o) || aliasName(v).toLowerCase().includes(o)) return true;
            const a = (PG.aliases || []).find((x) => x.platform_username === v);
            return !!a && ((a.gitcode_login || '').toLowerCase().includes(o) || (a.git_author || '').toLowerCase().includes(o));
          };
          if (!hit(l.dev_owner) && !hit(l.test_owner) && !hit(l.reviewer)) return false;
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
          if (!((l.name || '') + (l.private_repo_url || '') + (l.dev_owner || '') + (l.test_owner || '') + (l.reviewer || '')).toLowerCase().includes(q)) return false;
        }
        return true;
      })
      .map((l) => {
        const p = exMap[l.id]?.prog || {};
        const batches = exMap[l.id]?.batches || [];
        const total = p.findings_total || 0, done = p.findings_confirmed || 0;
        const pct = total ? Math.round((done / total) * 100) : 0;
        return {
          l, p, pct, done, total, batches,
          // 链接行：example-scan/<repo>[/<子包路径>]；库名点击跳 gitcode（多包到子包 tree 页）
          href: (() => {
            const u = l.private_repo_url || '';
            const pb = batches.find((x) => x.product_path);
            return pb ? `${u}/tree/${pb.branch_name}/${pb.product_path}` : u;
          })(),
          path: '../' + (l.private_repo_url || '').replace(/^https?:\/\/gitcode\.com\/[^/]+\//, '') +
            ((batches.find((x) => x.product_path) || {}).product_path ? '/' + batches.find((x) => x.product_path).product_path : ''),
          batchTags: batches.length
            ? `<div class="btags">${batches.map((x) => `<span class="tag t-pri btag" title="${esc(x.branch_name)}" style="cursor:pointer" onclick="event.stopPropagation();go('#/batch/${x.id}')">${esc(x.branch_name)}</span>`).join('')}</div>`
            : '<span class="mono">—</span>',
          // 推送人：一库多批次时去重展示（套作者别名映射，与修复组作者口径一致）
          pushers: [...new Set(batches.map((x) => x.pushed_by).filter(Boolean))].map((n) => esc(aliasName(n))).join('、'),
        };
      });
    const sorted = applyClientSort(rows, DASH_COLUMNS, df);
    const agg = dashAgg(rows); // 统计卡口径=当前筛选结果
    renderIntoS(_s, `
      <div class="stats" title="统计口径 = 当前筛选结果（随筛选刷新）">
        <div class="stat"><div class="num">${agg.libs}</div><div class="lbl">在管库 · 扫描批次 ${agg.batches}</div></div>
        <div class="stat teal"><div class="num">${agg.bbPend}</div><div class="lbl">黑盒用例待测试（已测 ${agg.bbTot - agg.bbPend}/${agg.bbTot}）</div></div>
        <div class="stat purple"><div class="num">${agg.gbPend}</div><div class="lbl">灰盒用例待测试（已测 ${agg.gbTot - agg.gbPend}/${agg.gbTot}）</div></div>
        <div class="stat pri"><div class="num">${agg.dmPend}</div><div class="lbl">白盒用例待测试（已测 ${agg.dmTot - agg.dmPend}/${agg.dmTot}）</div></div>
        <div class="stat warn"><div class="num">${agg.fTot - agg.fDone}</div><div class="lbl">白盒问题待确认（开发 ${agg.fDone}/${agg.fTot}）</div></div>
        <div class="stat ok"><div class="num">${agg.fValid}</div><div class="lbl">确认问题 · 候选 ${agg.fTot - agg.fValid}</div></div>
        <div class="stat pink"><div class="num">${agg.prTot}</div><div class="lbl">目标库 PR · 评审中 ${agg.prRev}</div></div>
        <div class="stat bad"><div class="num">${agg.fgPend}</div><div class="lbl">待确认修复组</div></div>
      </div>
      <div class="filter-bar">
        ${fItem('库类型', `<select id="d_type" style="width:auto"><option value="">全部</option>${['rn', 'flutter', 'sdk'].map((t) => `<option value="${t}" ${df.type === t ? 'selected' : ''}>${t.toUpperCase()}</option>`).join('')}</select>`)}
        ${vendorFilterHTML('d_vendor', libs, df.vendor)}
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
          <button class="btn btn-sm" id="dExport">导出</button>
          ${isAdmin() ? '<button class="btn btn-sm" onclick="openAddLib()">+ 注册库</button>' : ''}
        </div>
      </div>
      ${isAdmin() || isVendorAdmin() ? `<div style="display:flex;gap:8px;margin-bottom:10px;align-items:center">
        <button class="btn btn-sm" id="assignDevBtn">指派开发责任人</button>
        <button class="btn btn-sm" id="assignTestBtn">指派测试责任人</button>
        ${isAdmin() ? `<button class="btn btn-sm" id="assignReviewerBtn">指派评审人</button>
        <button class="btn btn-sm" id="assignVendorBtn">分配给供应商…</button>
        <button class="btn btn-sm" id="revokeVendorBtn">收回分配</button>
        <button class="btn btn-sm" id="batchDelLibs" style="color:var(--bad)">批量删除</button>` : ''}
        <span class="muted" style="font-size:12px">勾选行后批量操作（表头复选框=全选筛选结果）${isAdmin() ? '；批量删除为软删级联，需二次确认' : '（仅本方库）'}</span>
        <span class="mono" style="font-size:12px" id="dashSelCnt"></span>
      </div>` : ''}
      <div class="card">
        <div class="card-h"><b>库列表</b><span class="mono" style="font-weight:400">${sorted.length} / ${libs.length} 库</span></div>
        <div class="card-b" style="padding:0" id="dashTableBox">
        ${tableHTML('dash', ((isAdmin() || isVendorAdmin()) ? [DASH_CHK, ...DASH_COLUMNS] : DASH_COLUMNS).filter((c) => c.key !== 'vendor' || !isVendor()), sorted, df)}
        </div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('dashTableBox'), df, renderDash);
    // 全选/计数：表头框勾选当前筛选结果全部行；行框变化联动表头半选态与计数
    const libchkAll = document.getElementById('libchkAll');
    if (libchkAll) libchkAll.onchange = () => {
      document.querySelectorAll('.libchk').forEach((b) => { b.checked = libchkAll.checked; });
      syncDashChk();
    };
    document.querySelectorAll('.libchk').forEach((b) => { b.onchange = syncDashChk; });
    syncDashChk();
    const apply = () => {
      df.type = document.getElementById('d_type').value;
      df.vendor = (document.getElementById('d_vendor') || {}).value || '';
      df.owner = document.getElementById('d_owner').value.trim();
      df.todo = msValue(null, 'd_todo'); df.tags = msValue(null, 'd_tags');
      df.branch = document.getElementById('d_branch').value.trim();
      df.pusher = document.getElementById('d_pusher').value.trim();
      df.q = document.getElementById('d_q').value.trim();
      pageDash();
    };
    document.getElementById('dApply').onclick = apply;
    document.getElementById('dMine').onclick = () => { df.owner = me.username; pageDash(); };
    if (isAdmin() || isVendorAdmin()) {
      document.getElementById('assignDevBtn').onclick = () => openAssignOwner('dev');
      document.getElementById('assignTestBtn').onclick = () => openAssignOwner('test');
      if (isAdmin()) {
        document.getElementById('assignReviewerBtn').onclick = () => openAssignOwner('reviewer');
        document.getElementById('assignVendorBtn').onclick = openAssignVendor;
        document.getElementById('revokeVendorBtn').onclick = revokeVendor;
        document.getElementById('batchDelLibs').onclick = batchDelLibs;
      }
    }
    document.getElementById('dClear').onclick = () => { PG.dashFilter = { type: '', vendor: '', owner: '', todo: [], tags: [], q: '', branch: '', pusher: '', sort: df.sort, desc: df.desc }; pageDash(); };
    // 导出：跟随当前已应用的筛选（dashFilter；后端同口径，注意「只看我的/待办」不在导出参数内）
    document.getElementById('dExport').onclick = () => {
      const p = new URLSearchParams();
      if (df.type) p.set('type', df.type);
      if (df.owner) p.set('owner', df.owner);
      if ((df.tags || []).length) p.set('tags', df.tags.join(','));
      if (df.branch) p.set('branch', df.branch);
      if (df.pusher) p.set('pusher', df.pusher);
      if (df.q) p.set('q', df.q);
      window.open('/api/export/libraries.xlsx?' + p.toString());
    };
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
        <div class="f-row"><label>评审人</label><input type="text" id="al_reviewer" placeholder="PR/修复评审责任人"></div>
      </div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button><button class="btn btn-pri" onclick="submitAddLib()">保存</button></div>`);
}
async function submitAddLib() {
  const v = (id) => document.getElementById(id).value.trim();
  try {
    await apiPost('/api/libraries', {
      name: v('al_name'), private_repo_url: v('al_private'), upstream_repo_url: v('al_upstream'),
      project_type: v('al_type'), tags: v('al_tags'), dev_owner: v('al_dev'), test_owner: v('al_test'), reviewer: v('al_reviewer'),
    });
    closeModal();
    route(); // 刷新当前页
  } catch (err) { alert(err.message); }
}

// ---------- 问题类型枚举管理（admin；addPtype/delPtype 直接改 PG.problemTypes 经 savePtypes 立即保存） ----------
// appendPtype 平台配置页的追加入口（非 admin 的开发角色；与确认面板「+」同走 POST 追加通道，只能加不能删）
async function appendPtype() {
  const v = document.getElementById('pt_append').value.trim();
  if (!v) return alert('类型名不能为空');
  try {
    const r = await apiPost('/api/meta/problem-types', { type: v });
    PG.problemTypes = r.types;
    pageListConf();
  } catch (err) { alert(err.message); }
}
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
    if (reload) pageListConf();
  } catch (err) { alert(err.message); }
}

// ==================== 2. 批次详情 #/batch/{id} ====================
// 性能：四类条目列表按 tab 懒加载（首屏只拉当前 tab；黑盒单批次可达 3000 行），
// tab 内客户端分页（每页默认 50）。数据仍全量缓存在 PG.findings/demos/bbs/gbs，
// 详情页「上一条/下一条」与导出依赖全量数组，分页只是渲染切片，勿改成服务端分页。
async function pageBatch(batchId) {
  const _s = PG._seq;
  setNav('dash');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const b = await api(`/api/batches/${batchId}`);
    // 库信息 + 批次切换器只依赖 batchId/b.library_id；四类条目列表改由 switchBatchTab 懒加载
    const [lib, libBatches] = await Promise.all([
      api(`/api/libraries/${b.library_id}`),
      api(`/api/libraries/${b.library_id}/batches`),
    ]);
    PG.lib = lib;
    if (PG.batchId !== batchId) {
      // 换批次：清掉上一批次的列表缓存（否则用例详情会复用到错批次的缓存）
      PG.findings = null; PG.findingsBatch = null;
      PG.demos = null; PG.bbs = null; PG.gbs = null;
      PG.caseList = null; PG.caseListBatch = null; PG.caseListType = null;
      PG._batchLoading = {}; PG._batchErr = {};
    }
    PG.batchId = batchId;
    PG.caseListBatch = batchId;
    PG.batchTab = PG.batchTab || 'bb';
    setCrumb(`${esc(lib.name)} · 批次 ${esc(b.branch_name)}`);
    renderIntoS(_s, `
      <div class="card"><div class="card-b">
        <div style="display:flex;align-items:center;gap:12px;margin-bottom:12px;flex-wrap:wrap">
          <button class="btn btn-sm" onclick="goBack('#/dash')">← 返回</button>
          <b style="font-size:17px">${esc(lib.name)}</b>
          ${lib.project_type ? libTypeTag(lib.project_type) : ''}
          <span>批次</span>${pickHTML('batchSw', libBatches.map((x) => ({ id: x.id, name: x.branch_name })), b.id, '', (id) => go('#/batch/' + id))}
          <span class="mono">${esc(b.branch_name)} @ <a class="mono" href="${esc(lib.private_repo_url.replace(/\/$/, ''))}/commit/${esc(b.head_sha)}" target="_blank" rel="noopener noreferrer" title="查看 head commit">${sha8(b.head_sha)}</a></span>
          <div class="spacer"></div>
          <span class="mono">上次同步 ${fmtTime(b.last_synced_at)}</span>
          ${b.sync_status === 'failed' ? tag('t-bad', '同步失败') : ''}
          ${b.sync_status === 'failed' && b.sync_error ? `<span class="mono" style="color:var(--bad)">${esc(b.sync_error)}</span>` : ''}
          <button class="btn btn-sm" onclick="startAttachmentExport('batch',{batch_id:'${b.id}'})">导出全量</button>
          ${isAdmin() ? `<button class="btn btn-sm" style="color:var(--bad)" onclick="delBatch('${b.id}','${jsStr(b.branch_name)}')">删除批次</button>` : ''}
        </div>
        <div class="kv" style="grid-template-columns:130px 1fr 130px 1fr">
          <div class="k">扫描仓（私仓）</div><div class="mono">${repoBranchLink(lib.private_repo_url, b.branch_name, b.product_path)}</div>
          <div class="k">目标仓</div><div class="mono">${repoBranchLink(lib.upstream_repo_url, b.branch_name, b.product_path)}</div>
          <div class="k">开发 / 测试</div><div>${esc(lib.dev_owner || '—')} / ${esc(lib.test_owner || '—')}</div>
          <div class="k">基础分支 / 产物路径</div><div class="mono">${esc(b.base_branch || '—')} / ${esc(b.product_path || '仓根')}</div>
          <div class="k">评审人</div><div>${lib.reviewer ? esc(lib.reviewer) : '—'}</div>
          <div class="k">基线 / 同步状态</div><div class="mono">${sha8(b.baseline_sha)} · ${{ok:'正常',failed:'失败',syncing:'同步中',pending:'待同步'}[b.sync_status] || esc(b.sync_status || '待同步')}</div>
        </div>
      </div></div>
      <div class="tabs">
        <div class="tab" data-btab="bb" onclick="switchBatchTab('bb')">黑盒用例 <span class="badge" id="btabN-bb">${batchTabCount('bb')}</span></div>
        <div class="tab" data-btab="gb" onclick="switchBatchTab('gb')">灰盒用例 <span class="badge" id="btabN-gb">${batchTabCount('gb')}</span></div>
        <div class="tab" data-btab="demo" onclick="switchBatchTab('demo')">白盒 Demo <span class="badge" id="btabN-demo">${batchTabCount('demo')}</span></div>
        <div class="tab" data-btab="wb" onclick="switchBatchTab('wb')">白盒问题 <span class="badge" id="btabN-wb">${batchTabCount('wb')}</span></div>
        <div class="tab" data-btab="report" onclick="switchBatchTab('report')">报告</div>
        <div class="tab" data-btab="confirm" onclick="switchBatchTab('confirm')">确认问题 <span class="badge" id="btabN-confirm">${batchTabCount('confirm')}</span></div>
      </div>
      ${b.sync_status === 'failed' ? `<div class="hint">⚠ 本批次同步失败（${esc(b.sync_error || '未知原因')}），四类条目可能无数据或停留在旧数据。修复后可在 admin 页重新同步；force push 导致的基线失效可用重置基线接口。</div>` : ''}
      <div id="batchTabBody"></div>`);
    switchBatchTab(PG.batchTab);
  } catch (err) { pageError(err); }
}
// tabDataKey 批次页 tab → 列表缓存键（report 自管理懒加载返回 null；confirm 复用 findings）
function tabDataKey(tab) {
  if (tab === 'wb' || tab === 'confirm') return 'findings';
  if (tab === 'demo') return 'demos';
  if (tab === 'bb') return 'bbs';
  if (tab === 'gb') return 'gbs';
  return null;
}
// batchTabCount 批次页 tab 徽标计数（数据未加载返回空串，加载后由 updateBatchBadges 回填）
function batchTabCount(tab) {
  if (tab === 'bb') return PG.bbs ? PG.bbs.length : '';
  if (tab === 'gb') return PG.gbs ? PG.gbs.length : '';
  if (tab === 'demo') return PG.demos ? PG.demos.length : '';
  if (tab === 'wb') return PG.findings ? PG.findings.filter((x) => x.problem_type !== 'case_found').length : '';
  if (tab === 'confirm') return PG.findings ? PG.findings.filter((x) => x.dev_verdict === '是问题').length : '';
  return '';
}
// updateBatchBadges 懒加载完成后回填各 tab 计数徽标（页面已跳走时元素不存在，静默跳过）
function updateBatchBadges() {
  ['bb', 'gb', 'demo', 'wb', 'confirm'].forEach((t) => {
    const el = document.getElementById('btabN-' + t);
    if (el) el.textContent = batchTabCount(t);
  });
}
// ensureBatchTabData 按 tab 懒加载列表数据（在途去重；完成后当前 tab 依赖该数据则重渲）
function ensureBatchTabData(tab) {
  const key = tabDataKey(tab);
  if (!key || PG[key]) return true;
  const bid = PG.batchId;
  PG._batchLoading = PG._batchLoading || {};
  if (PG._batchLoading[key]) return false;
  PG._batchLoading[key] = true;
  const url = key === 'findings' ? `/api/batches/${bid}/findings`
    : `/api/batches/${bid}/cases?tab=${{ demos: 'demo', bbs: 'blackbox', gbs: 'graybox' }[key]}`;
  api(url).then((list) => {
    if (PG.batchId !== bid) return; // 跨批次竞态：慢响应返回时页面已换批次，旧批次数据落缓存会串到列表/徽标/详情导航（2026-10-26 再审发现）
    PG[key] = list || [];
    if (key === 'findings') PG.findingsBatch = bid;
    (PG._batchErr = PG._batchErr || {})[key] = '';
  }).catch((err) => {
    (PG._batchErr = PG._batchErr || {})[key] = err.message || '加载失败';
  }).finally(() => {
    PG._batchLoading[key] = false;
    updateBatchBadges();
    if (PG.batchId === bid && tabDataKey(PG.batchTab) === key && document.getElementById('batchTabBody')) switchBatchTab(PG.batchTab);
  });
  return false;
}
// retryBatchTabData 当前 tab 数据加载失败后重试（清错误标记重走懒加载）
function retryBatchTabData() {
  const key = tabDataKey(PG.batchTab);
  if (key && PG._batchErr) PG._batchErr[key] = '';
  switchBatchTab(PG.batchTab);
}
function switchBatchTab(tab) {
  PG.batchTab = tab;
  document.querySelectorAll('[data-btab]').forEach((e) => e.classList.toggle('on', e.dataset.btab === tab));
  const body = document.getElementById('batchTabBody');
  if (!body) return;
  // wb 的复核台账视图自带懒加载（loadLedger），不要求 findings 就绪
  const key = (tab === 'wb' && PG.wbView === 'ledger') ? null : tabDataKey(tab);
  if (key && !PG[key]) {
    const err = (PG._batchErr || {})[key];
    if (err) { body.innerHTML = `<div class="empty">加载失败：${esc(err)}　<button class="btn btn-sm" onclick="retryBatchTabData()">重试</button></div>`; return; }
    body.innerHTML = '<div class="empty">加载中…</div>';
    ensureBatchTabData(tab);
    return;
  }
  if (tab === 'wb') { body.innerHTML = wbTabHTML(); bindSort(body, PG.wbFilter, () => switchBatchTab('wb')); bindPager(body, PG.wbFilter, PG._tabPagerTotal || 0, () => switchBatchTab('wb')); }
  else if (tab === 'demo') { body.innerHTML = demoTabHTML(); bindSort(body, PG.demoFilter, () => switchBatchTab('demo')); bindPager(body, PG.demoFilter, PG._tabPagerTotal || 0, () => switchBatchTab('demo')); }
  else if (tab === 'bb') { body.innerHTML = bbTabHTML(); bindSort(body, PG.bbFilter, () => switchBatchTab('bb')); bindPager(body, PG.bbFilter, PG._tabPagerTotal || 0, () => switchBatchTab('bb')); }
  else if (tab === 'report') { body.innerHTML = reportTabHTML(); }
  else if (tab === 'confirm') { body.innerHTML = confirmTabHTML(); bindSort(body, PG.wbFilter, () => switchBatchTab('confirm')); bindPager(body, PG.wbFilter, PG._tabPagerTotal || 0, () => switchBatchTab('confirm')); }
  else { body.innerHTML = gbTabHTML(); bindSort(body, PG.gbFilter, () => switchBatchTab('gb')); bindPager(body, PG.gbFilter, PG._tabPagerTotal || 0, () => switchBatchTab('gb')); }
}

// ---------- 批次页：白盒问题 tab ----------
PG.wbFilter = { status: '', ptype: '', sev: '', verdict: '', cby: '', q: '', sort: '', desc: false, page: 1, page_size: 50 };
// 列表筛选（详情页上一条/下一条沿用同口径）
function filteredFindings() {
  const f = PG.wbFilter || { status: '', ptype: '', sev: '', verdict: '', cby: '', q: '' };
  return (PG.findings || []).filter((x) => {
    // 「需复核」为虚拟综合状态：匹配 needs_review 标记（与问题总表口径一致）
    if (f.status === '需复核') { if (!x.needs_review) return false; }
    else if (f.status && (x.derived_status || '待确认') !== f.status) return false;
    if (f.ptype && x.problem_type !== f.ptype) return false;
    if (f.sev && x.dev_severity !== f.sev) return false;
    if (f.verdict && (x.dev_verdict || '待确认') !== f.verdict) return false;
    if (f.cby && !(x.dev_confirmed_by || '').toLowerCase().includes(f.cby.toLowerCase())) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      const hay = `${x.finding_key} ${x.title} ${x.file}`.toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
}
// WB_COLUMNS 批次白盒问题列定义（fixed-tbl：各列显式宽度，多卡片对齐）
const WB_COLUMNS = [
  { key: 'finding_key', label: '编号', sortable: true, sortVal: (x) => x.finding_key, cls: 'mono', thStyle: 'white-space:nowrap;width:150px', render: (x) => `<span class="link mono" onclick="go('#/issue/${x.id}')">${esc(x.finding_key)}</span>` },
  { key: 'title', label: '标题', sortable: true, sortVal: (x) => x.title, cls: 'desc-cell', title: (x) => x.title, render: (x) => `<div class="clamp2"><b>${esc(x.title)}</b></div>
    ${x.checklist_category ? `<div style="font-size:12px;color:var(--sub)">${esc(x.checklist_category)}</div>` : ''}` },
  { key: 'problem_type', label: '扫描类型', sortable: true, sortVal: (x) => x.problem_type, thStyle: 'width:90px', render: (x) => problemTypeTag(x.problem_type) },
  { key: 'severity', label: '等级', sortable: true, sortVal: (x) => x.dev_severity || '', thStyle: 'width:60px', render: (x) => x.dev_severity ? severityTag(x.dev_severity) : '' },
  { key: 'file', label: '位置', defVisible: false, cls: 'mono mono-cell', title: (x) => (x.file || '') + (x.line ? ':' + x.line : ''), render: (x) => `${esc(x.file || '')}${x.line ? ':' + x.line : ''}` },
  { key: 'dev_verdict', label: '开发确认', thStyle: 'white-space:nowrap;width:110px', render: (x) => ccFindCell(x) },
  { key: 'dev_ptype', label: '判定类型', sortable: true, sortVal: (x) => x.dev_problem_type || '', thStyle: 'width:90px', render: (x) => devTypeText(x) },
  { key: 'dev_by', label: '确认人', sortable: true, sortVal: (x) => x.dev_confirmed_by || '', thStyle: 'width:100px', render: (x) => confirmerText(x.dev_confirmed_by) },
  { key: 'dev_at', label: '确认时间', sortable: true, sortVal: (x) => x.dev_confirmed_at || 0, thStyle: 'width:90px', render: (x) => timeCell(x.dev_confirmed_at) },
  { key: 'derived_status', label: '综合状态', thStyle: 'width:110px', render: (x) => statusTag(x.derived_status) + (x.needs_review ? ' ' + tag('t-warn', '需复核') : '') },
];
LISTCOLS.batch_wb = { label: '批次 · 白盒问题', columns: WB_COLUMNS, tableCls: 'fixed-tbl' };
// confirmedFindings 确认问题口径（终版单一规则：dev_verdict='是问题'）。
// 独立函数，不写进 filteredFindings——详情页上一条/下一条复用它做导航口径。
function confirmedFindings() {
  return filteredFindings().filter((x) => x.dev_verdict === '是问题');
}
// wbCandidates 白盒问题 tab 口径：仅扫描发现（crash/malfunction）。
// 用例转出（case_found）的问题单不归白盒渠道，统一在确认问题 tab 看（2026-09-28 用户定）。
function wbCandidates() {
  return filteredFindings().filter((x) => x.problem_type !== 'case_found');
}
// wbListHTML 白盒列表主体（筛选栏+表格，白盒问题 tab 与确认问题 tab 共用）。
// tabName 决定筛选变更后重渲哪个 tab；hint 为口径提示（确认问题 tab 用）；total 为各 tab 口径的总数（分母）。
function wbListHTML(base, tabName, hint, total) {
  const f = PG.wbFilter;
  const statuses = [...new Set(PG.findings.map((x) => x.derived_status || '待确认')), '需复核'];
  const ptypes = [...new Set(PG.findings.map((x) => x.problem_type).filter(Boolean))];
  const list = applyClientSort(base, WB_COLUMNS, f);
  PG._tabPagerTotal = list.length; // switchBatchTab 据此 bindPager
  const pageRows = pageSlice(list, f);
  // 筛选变更回第 1 页（翻页/排序走 bindPager/bindSort，不经此串）
  const rerender = `PG.wbFilter.page=1;switchBatchTab('${tabName}')`;
  return `
    <div class="filter-bar">
      ${fItem('综合状态', `<select style="width:auto" onchange="PG.wbFilter.status=this.value;${rerender}">${sel(f.status, statuses, '全部')}</select>`)}
      ${fItem('扫描类型', `<select style="width:auto" onchange="PG.wbFilter.ptype=this.value;${rerender}">${sel(f.ptype, ptypes, '全部')}</select>`)}
      ${fItem('等级', `<select style="width:auto" onchange="PG.wbFilter.sev=this.value;${rerender}">${sel(f.sev, ['L0', 'L1', 'L2'], '全部')}</select>`)}
      ${fItem('开发判定', `<select style="width:auto" onchange="PG.wbFilter.verdict=this.value;${rerender}">${sel(f.verdict, ['是问题', '非问题', '待确认'], '全部')}</select>`)}
      ${fItem('确认人', `<input type="text" placeholder="开发确认人" style="width:100px" value="${esc(f.cby || '')}"
        onkeydown="if(event.key==='Enter'){PG.wbFilter.cby=this.value;${rerender}}">`)}
      ${fItem('关键字', `<input type="text" id="wbSearch" placeholder="标题/文件/编号" style="width:200px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.wbFilter.q=this.value;${rerender}}">`)}
      <div class="f-actions"><button class="btn btn-sm" onclick="PG.wbFilter={status:'',ptype:'',sev:'',verdict:'',cby:'',q:'',sort:'',desc:false,page:1,page_size:50};switchBatchTab('${tabName}')">清空</button>
      ${hint || ''}
      <span class="mono">${list.length} / ${total} 条</span></div>
    </div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_wb', WB_COLUMNS, pageRows, f)}
    ${pagerHTML(f, list.length)}
    </div></div>`;
}
function wbTabHTML() {
  const view = PG.wbView || 'list';
  const toggle = `<div class="filter-bar" style="margin-bottom:8px">
    <button class="btn btn-sm ${view === 'list' ? 'btn-pri' : ''}" onclick="PG.wbView='list';switchBatchTab('wb')">问题列表</button>
    <button class="btn btn-sm ${view === 'ledger' ? 'btn-pri' : ''}" onclick="PG.wbView='ledger';switchBatchTab('wb')">复核台账</button>
  </div>`;
  if (view === 'ledger') return toggle + ledgerTabHTML();
  return toggle + wbListHTML(wbCandidates(), 'wb',
    '<span class="mono" style="font-size:12px;color:var(--sub)">口径：仅扫描发现；用例转出的问题单见「确认问题」tab</span>',
    PG.findings.filter((x) => x.problem_type !== 'case_found').length);
}
// 确认问题顶级 tab（2026-09-28 用户定：四渠道 tab 平级不变，确认问题独立成 tab 排报告后）。
// 口径切换：确认问题（默认，开发判「是问题」，全部来源）/ 候选（待确认+非问题，含测试转出待确认）/ 全部。
PG.confirmScope = PG.confirmScope || 'yes';
function confirmTabHTML() {
  const scope = PG.confirmScope;
  const base = scope === 'yes' ? confirmedFindings()
    : scope === 'candidate' ? filteredFindings().filter((x) => (x.dev_verdict || '待确认') !== '是问题')
    : filteredFindings();
  const scopeSel = `<select style="width:auto" onchange="PG.confirmScope=this.value;PG.wbFilter.page=1;switchBatchTab('confirm')">${[['yes', '确认问题'], ['candidate', '候选'], ['', '全部']].map(([v, t]) => `<option value="${v}" ${scope === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`;
  return wbListHTML(base, 'confirm', fItem('口径', scopeSel), PG.findings.length);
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
// 开发确认单元格：已确认=彩色 tag；未确认=虚线按钮；有权限可点击进详情确认，无权限纯文本
// 权限 G4：row.writable 后端按「角色×库归属」算好下发，无该字段的老行按现状角色门兜底
function ccFindCell(x) {
  const val = x.dev_verdict;
  const pending = !val || val === '待确认';
  if (!canDevRow(x.library_id) || x.writable === false) return pending ? tag('t-gray', '待确认') : verdictTag(val);
  if (pending) return `<button class="cc-btn" title="进入详情页确认" onclick="go('#/issue/${x.id}')">待确认</button>`;
  return `<span class="cc-val" title="进入详情页确认" onclick="go('#/issue/${x.id}')">${verdictTag(val)}</span>`;
}
// devTypeText 开发判定的问题类型（dev_problem_type 人工判定枚举）的展示文本；
// 与「扫描类型」列区分——扫描类型是产物分类，这里是开发确认时的判定。独立列展示，不堆进确认列。
function devTypeText(x) {
  const t = { crash: '崩溃', malfunction: '功能异常' }[x.dev_problem_type] || x.dev_problem_type;
  return t ? esc(t) : '<span class="mono">—</span>';
}
// confirmerText 确认人/操作人单元格（独立列）
function confirmerText(by) {
  return by ? esc(aliasName(by)) : '<span class="mono">—</span>';
}
// timeCell 确认/操作时间单元格（独立列，MM-DD HH:MM；2026-09-28 用户定：时间单列不堆叠）
function timeCell(at) {
  return at ? `<span class="mono">${fmtTime(at)}</span>` : '<span class="mono">—</span>';
}
// 测试执行结果单元格：默认文案「待测试」（M11：测试=主判，列序前移）
function ccCaseCell(c, typ) {
  const val = c.test_result;
  const pending = !val || val === '待测试';
  if (!canTestRow(c.library_id) || c.writable === false) return pending ? tag('t-gray', '待测试') : resultTag(val);
  if (pending) return `<button class="cc-btn" title="进入详情页确认" onclick="go('#/case/${typ}/${c.id}')">待测试</button>`;
  return `<span class="cc-val" title="进入详情页确认" onclick="go('#/case/${typ}/${c.id}')">${resultTag(val)}</span>`;
}
// 开发确认列单元格（M11）：默认文案「待确认」（区别于测试执行「待测试」），第二行显示确认类型
function ccDevCaseCell(c, typ) {
  const pending = !c.dev_result || c.dev_result === '待测试';
  if (!canDevRow(c.library_id) || c.writable === false) return pending ? tag('t-gray', '待确认') : resultTag(c.dev_result);
  if (pending) return `<button class="cc-btn" title="进入详情页确认" onclick="go('#/case/${typ}/${c.id}')">待确认</button>`;
  return `<span class="cc-val" title="进入详情页确认" onclick="go('#/case/${typ}/${c.id}')">${resultTag(c.dev_result)}</span>`;
}
// ccConfirmTypeCell 开发确认类型单元格（独立列；M11 字段：库问题/用例问题/非问题，NULL=待确认）
function ccConfirmTypeCell(c) {
  return c.dev_confirm_type ? esc(c.dev_confirm_type) : '<span class="mono">—</span>';
}
function ccSuiteCell(c, role) {
  const val = role === 'dev' ? c.dev_result : c.test_result;
  const can = (role === 'dev' ? canDevRow(c.library_id) : canTestRow(c.library_id)) && c.writable !== false;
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
    reloadKeepScroll(() => pageTestSuites());
  } catch (err) { alert(err.message); }
}

// ---------- 批次页：白盒 Demo tab ----------
PG.demoFilter = PG.demoFilter || { dev: '', test: '', link: '', q: '', sort: '', desc: false, page: 1, page_size: 50 };
// caseLinkState 用例关联状态（中文值直通 sel 下拉）：已转出问题 / 已关联问题 / 未关联（demo 产物直关联不算操作关联）
function caseLinkState(c) {
  const ls = c.linked_issues || [];
  if (ls.some((l) => l.role === 'source')) return '已转出问题';
  if (ls.length) return '已关联问题';
  return '未关联';
}
function filteredDemos() {
  const f = PG.demoFilter;
  return PG.demos.filter((c) => {
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.link && caseLinkState(c) !== f.link) return false;
    if (f.q) {
      const q = f.q.toLowerCase();
      if (!(`${c.case_key} ${c.title || ''} ${c.finding_key || ''}`.toLowerCase().includes(q))) return false;
    }
    return true;
  });
}
// DEMO_COLUMNS 白盒 Demo 列定义（HAP 路径是批次级产物、整列雷同，不单列；详情页 Demo 信息里看）
// fixed-tbl：各列显式宽度，多卡片对齐
const DEMO_COLUMNS = [
  { key: 'case_key', label: '用例', sortable: true, sortVal: (c) => c.case_key, cls: 'mono', thStyle: 'width:200px', render: (c) => `<span class="link mono" onclick="go('#/case/demo/${c.id}')">${esc(c.case_key)}</span>${c.title ? `<div style="font-size:12px;color:var(--sub)">${esc(c.title)}</div>` : ''}` },
  { key: 'finding_key', label: '关联问题', cls: 'mono', thStyle: 'width:150px', render: (c) => c.finding_id
    ? `<span class="link mono" onclick="go('#/issue/${c.finding_id}')">${esc(c.finding_key)}</span>`
    : esc(c.finding_key || '—') },
  { key: 'test', label: '测试结果', thStyle: 'width:110px', render: (c) => ccCaseCell(c, 'demo') },
  { key: 'test_by', label: '测试操作人', thStyle: 'width:100px', render: (c) => confirmerText(c.test_by) },
  { key: 'test_at', label: '测试时间', thStyle: 'width:90px', render: (c) => timeCell(c.test_at) },
  { key: 'dev', label: '开发确认', thStyle: 'width:110px', render: (c) => ccDevCaseCell(c, 'demo') },
  { key: 'confirm_type', label: '确认类型', thStyle: 'width:90px', render: (c) => ccConfirmTypeCell(c) },
  { key: 'dev_by', label: '开发操作人', thStyle: 'width:100px', render: (c) => confirmerText(c.dev_by) },
  { key: 'dev_at', label: '开发时间', thStyle: 'width:90px', render: (c) => timeCell(c.dev_at) },
];
LISTCOLS.batch_demo = { label: '批次 · 白盒 Demo', columns: DEMO_COLUMNS, tableCls: 'fixed-tbl' };
function demoTabHTML() {
  const f = PG.demoFilter;
  const list = applyClientSort(filteredDemos(), DEMO_COLUMNS, f);
  PG._tabPagerTotal = list.length; // switchBatchTab 据此 bindPager
  const pageRows = pageSlice(list, f);
  return `
    <div class="hint blue">白盒 Bug Demo：针对白盒 Finding 生成的复现 Demo（编译产物 HAP 路径见列）。开发/测试分别点选执行结果。</div>
    <div class="filter-bar">
      ${fItem('开发结果', `<select style="width:auto" onchange="PG.demoFilter.dev=this.value;PG.demoFilter.page=1;switchBatchTab('demo')">${sel(f.dev, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('测试结果', `<select style="width:auto" onchange="PG.demoFilter.test=this.value;PG.demoFilter.page=1;switchBatchTab('demo')">${sel(f.test, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('关联状态', `<select style="width:auto" onchange="PG.demoFilter.link=this.value;PG.demoFilter.page=1;switchBatchTab('demo')">${sel(f.link, ['已转出问题', '已关联问题', '未关联'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="demoSearch" placeholder="用例/标题/关联问题" style="width:200px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.demoFilter.q=this.value;PG.demoFilter.page=1;switchBatchTab('demo')}">`)}
      <div class="f-actions"><button class="btn btn-sm" onclick="PG.demoFilter={dev:'',test:'',link:'',q:'',sort:'',desc:false,page:1,page_size:50};switchBatchTab('demo')">清空</button>
      <span class="mono">${list.length} / ${PG.demos.length} 条</span></div>
    </div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_demo', DEMO_COLUMNS, pageRows, f)}
    ${pagerHTML(f, list.length)}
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
PG.bbFilter = PG.bbFilter || { module: '', level: '', dev: '', test: '', link: '', q: '', sort: '', desc: false, page: 1, page_size: 50 };
// 列表筛选（用例详情上一条/下一条沿用同口径）
function filteredBbs() {
  const f = PG.bbFilter;
  return PG.bbs.filter((c) => {
    const mod = `${c.module_code || '未分组'} ${c.module_name || ''}`.trim();
    if (f.module && mod !== f.module) return false;
    if (f.level && (c.level || '') !== f.level) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.link && caseLinkState(c) !== f.link) return false;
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
  { key: 'test', label: '测试结果', thStyle: 'width:110px', render: (c) => ccCaseCell(c, 'blackbox') },
  { key: 'test_by', label: '测试操作人', thStyle: 'width:100px', render: (c) => confirmerText(c.test_by) },
  { key: 'test_at', label: '测试时间', thStyle: 'width:90px', render: (c) => timeCell(c.test_at) },
  { key: 'dev', label: '开发确认', thStyle: 'width:110px', render: (c) => ccDevCaseCell(c, 'blackbox') },
  { key: 'confirm_type', label: '确认类型', thStyle: 'width:90px', render: (c) => ccConfirmTypeCell(c) },
  { key: 'dev_by', label: '开发操作人', thStyle: 'width:100px', render: (c) => confirmerText(c.dev_by) },
  { key: 'dev_at', label: '开发时间', thStyle: 'width:90px', render: (c) => timeCell(c.dev_at) },
];
LISTCOLS.batch_bb = { label: '批次 · 黑盒用例', columns: BB_COLUMNS, tableCls: 'fixed-tbl' };
function bbTabHTML() {
  const f = PG.bbFilter;
  const list = applyClientSort(filteredBbs(), BB_COLUMNS, f);
  PG._tabPagerTotal = list.length; // switchBatchTab 据此 bindPager
  const modules = [...new Set(PG.bbs.map((c) => `${c.module_code || '未分组'} ${c.module_name || ''}`.trim()))];
  const levels = [...new Set(PG.bbs.map((c) => c.level).filter(Boolean))];
  // 分页在分组前（切片仅影响渲染，PG.bbs 全量保留）；组头计数按筛选后全量，避免被当成本页条数
  const grpTotals = {};
  list.forEach((c) => { const k = `${c.module_code || '未分组'} ${c.module_name || ''}`.trim(); grpTotals[k] = (grpTotals[k] || 0) + 1; });
  const groups = {};
  pageSlice(list, f).forEach((c) => {
    const k = `${c.module_code || '未分组'} ${c.module_name || ''}`.trim();
    (groups[k] = groups[k] || []).push(c);
  });
  const blocks = Object.entries(groups).map(([g, gs]) => `
    <div class="subttl">${esc(g)} <span class="tag t-gray">${grpTotals[g]} 用例</span></div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_bb', BB_COLUMNS, gs, null)}
    </div></div>`).join('');
  return `
    <div class="filter-bar">
      ${fItem('模块', `<select style="width:auto" onchange="PG.bbFilter.module=this.value;PG.bbFilter.page=1;switchBatchTab('bb')">${sel(f.module, modules, '全部')}</select>`)}
      ${fItem('等级', `<select style="width:auto" onchange="PG.bbFilter.level=this.value;PG.bbFilter.page=1;switchBatchTab('bb')">${sel(f.level, levels, '全部')}</select>`)}
      ${fItem('开发结果', `<select style="width:auto" onchange="PG.bbFilter.dev=this.value;PG.bbFilter.page=1;switchBatchTab('bb')">${sel(f.dev, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('测试结果', `<select style="width:auto" onchange="PG.bbFilter.test=this.value;PG.bbFilter.page=1;switchBatchTab('bb')">${sel(f.test, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('关联状态', `<select style="width:auto" onchange="PG.bbFilter.link=this.value;PG.bbFilter.page=1;switchBatchTab('bb')">${sel(f.link, ['已转出问题', '已关联问题', '未关联'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="bbSearch" placeholder="用例/标题" style="width:180px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.bbFilter.q=this.value;PG.bbFilter.page=1;switchBatchTab('bb')}">`)}
      <div class="f-actions" style="align-self:flex-end"><button class="btn btn-sm" onclick="PG.bbFilter={module:'',level:'',dev:'',test:'',link:'',q:'',sort:'',desc:false,page:1,page_size:50};switchBatchTab('bb')">清空</button>
      <span class="mono">${list.length} / ${PG.bbs.length} 条</span></div>
    </div>
    ${blocks || '<div class="card"><div class="empty">暂无数据</div></div>'}
    <div class="card"><div class="card-b" style="padding:0">${pagerHTML(f, list.length)}</div></div>`;
}

// ---------- 批次页：灰盒用例 tab（按类分组） ----------
PG.gbFilter = PG.gbFilter || { cls: '', dev: '', test: '', link: '', q: '', sort: '', desc: false, page: 1, page_size: 50 };
// 列表筛选（用例详情上一条/下一条沿用同口径）
function filteredGbs() {
  const f = PG.gbFilter;
  return PG.gbs.filter((c) => {
    if (f.cls && (c.class_code || '未分组') !== f.cls) return false;
    if (f.dev && (c.dev_result || '待测试') !== f.dev) return false;
    if (f.test && (c.test_result || '待测试') !== f.test) return false;
    if (f.link && caseLinkState(c) !== f.link) return false;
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
  { key: 'class', label: '归属类', cls: 'mono', thStyle: 'width:230px', title: (c) => c.class_name || c.class_code || '', render: (c) => esc(c.class_name || c.class_code || '—') },
  { key: 'test', label: '测试结果', thStyle: 'width:110px', render: (c) => ccCaseCell(c, 'graybox') },
  { key: 'test_by', label: '测试操作人', thStyle: 'width:100px', render: (c) => confirmerText(c.test_by) },
  { key: 'test_at', label: '测试时间', thStyle: 'width:90px', render: (c) => timeCell(c.test_at) },
  { key: 'dev', label: '开发确认', thStyle: 'width:110px', render: (c) => ccDevCaseCell(c, 'graybox') },
  { key: 'confirm_type', label: '确认类型', thStyle: 'width:90px', render: (c) => ccConfirmTypeCell(c) },
  { key: 'dev_by', label: '开发操作人', thStyle: 'width:100px', render: (c) => confirmerText(c.dev_by) },
  { key: 'dev_at', label: '开发时间', thStyle: 'width:90px', render: (c) => timeCell(c.dev_at) },
];
LISTCOLS.batch_gb = { label: '批次 · 灰盒用例', columns: GB_COLUMNS, tableCls: 'fixed-tbl' };
function gbTabHTML() {
  const f = PG.gbFilter;
  const list = applyClientSort(filteredGbs(), GB_COLUMNS, f);
  PG._tabPagerTotal = list.length; // switchBatchTab 据此 bindPager
  const classes = [...new Set(PG.gbs.map((c) => c.class_code || '未分组'))];
  // 分页在分组前（同 bb tab）；组头计数按筛选后全量，避免被当成本页条数
  const grpTotals = {};
  list.forEach((c) => { const k = c.class_code || '未分组'; grpTotals[k] = (grpTotals[k] || 0) + 1; });
  const groups = {};
  pageSlice(list, f).forEach((c) => {
    const k = c.class_code || '未分组';
    (groups[k] = groups[k] || []).push(c);
  });
  const blocks = Object.entries(groups).map(([g, gs]) => `
    <div class="subttl">${esc(g)} <span class="tag t-gray">${grpTotals[g]} 用例</span></div>
    <div class="card"><div class="card-b" style="padding:0">
    ${tableHTML('batch_gb', GB_COLUMNS, gs, null)}
    </div></div>`).join('');
  return `
    <div class="hint blue">灰盒集成测试：用例编号 GB-C&lt;类&gt;-NNN，按类分组。点用例编号查看详情。</div>
    <div class="filter-bar">
      ${fItem('类', `<select style="width:auto" onchange="PG.gbFilter.cls=this.value;PG.gbFilter.page=1;switchBatchTab('gb')">${sel(f.cls, classes, '全部')}</select>`)}
      ${fItem('开发结果', `<select style="width:auto" onchange="PG.gbFilter.dev=this.value;PG.gbFilter.page=1;switchBatchTab('gb')">${sel(f.dev, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('测试结果', `<select style="width:auto" onchange="PG.gbFilter.test=this.value;PG.gbFilter.page=1;switchBatchTab('gb')">${sel(f.test, ['通过', '不通过', '待测试'], '全部')}</select>`)}
      ${fItem('关联状态', `<select style="width:auto" onchange="PG.gbFilter.link=this.value;PG.gbFilter.page=1;switchBatchTab('gb')">${sel(f.link, ['已转出问题', '已关联问题', '未关联'], '全部')}</select>`)}
      ${fItem('关键字', `<input type="text" id="gbSearch" placeholder="用例/场景" style="width:180px" value="${esc(f.q)}"
        onkeydown="if(event.key==='Enter'){PG.gbFilter.q=this.value;PG.gbFilter.page=1;switchBatchTab('gb')}">`)}
      <div class="f-actions" style="align-self:flex-end"><button class="btn btn-sm" onclick="PG.gbFilter={cls:'',dev:'',test:'',link:'',q:'',sort:'',desc:false,page:1,page_size:50};switchBatchTab('gb')">清空</button>
      <span class="mono">${list.length} / ${PG.gbs.length} 条</span></div>
    </div>
    ${blocks || '<div class="card"><div class="empty">暂无数据</div></div>'}
    <div class="card"><div class="card-b" style="padding:0">${pagerHTML(f, list.length)}</div></div>`;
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
        <button class="btn btn-sm" onclick="goBack('#/batch/${x.batch_id}')">← 返回</button>
        ${prev ? `<button class="btn btn-sm" onclick="navGuard('#/issue/${prev.id}')">‹ 上一条</button>` : '<button class="btn btn-sm" disabled>‹ 上一条</button>'}
        ${next ? `<button class="btn btn-sm" onclick="navGuard('#/issue/${next.id}')">下一条 ›</button>` : '<button class="btn btn-sm" disabled>下一条 ›</button>'}
        ${idx >= 0 ? `<span class="mono">${idx + 1} / ${nav.length}</span>` : ''}
        <b style="font-size:17px">${esc(x.finding_key)}</b>
        ${problemTypeTag(x.problem_type)}${x.dev_severity ? severityTag(x.dev_severity) : ''}${statusTag(x.derived_status)}
        ${x.needs_review ? `<span title="扫描产物已更新且此前已有确认，请重新复核（重新确认后标记消失）">${tag('t-warn', '需复核')}</span>` : ''}
        <div class="spacer"></div>
        ${x.problem_type === 'case_found' && x.writable !== false ? `<button class="btn btn-sm" style="color:var(--bad)" onclick="deleteCaseFoundIssue('${x.id}','${jsStr(x.finding_key)}')">删除问题</button>` : ''}
      </div>
      <div class="card"><div class="card-b">
        <b style="font-size:15px">${esc(x.title)}</b>
        <div style="margin-top:6px;font-size:13px;color:var(--sub);display:flex;gap:8px;align-items:center;flex-wrap:wrap">
          归属：<span class="link" onclick="go('#/batch/${x.batch_id}')"><b>${esc(x.library_name || '')}</b></span>
          ${x.project_type ? libTypeTag(x.project_type) : ''}
          ${tag('t-gray', { crash: '白盒·崩溃线', malfunction: '白盒·功能异常线', case_found: '用例转出' }[x.problem_type] || '白盒')}
          <span class="mono">${esc([x.framework_version, x.branch_name].filter(Boolean).join(' · '))}</span>
        </div>
        ${x.file ? `<div class="mono" style="margin-top:4px">${esc(x.file)}${x.line ? ':' + x.line : ''}${x.symbol ? ' · ' + esc(x.symbol) : ''}</div>` : ''}
        ${x.problem_type === 'case_found' ? `<div style="margin-top:6px;font-size:13px;color:var(--sub)">关联用例：${issueLinkedCasesHTML(x)}
          ${x.source_case_by ? `<span style="margin-left:8px">转出 ${esc(x.source_case_by)}${x.source_case_at ? ' · ' + fmtTime(x.source_case_at) : ''}</span>` : ''}</div>` : ''}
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
// issueLinkedCasesHTML 问题详情头部「关联用例」：列出全部 links 用例（对称 M:N 可多条），
// 按 role 标注 来源（转出）/关联；demo 产物直关联标「产物」。可跳转用例详情。
function issueLinkedCasesHTML(x) {
  const all = [
    ...(x.demos || []).map((c) => ({ c, typ: 'demo' })),
    ...(x.cases || []).map((c) => ({ c, typ: c.case_key.startsWith('GB-') ? 'graybox' : 'blackbox' })),
  ];
  if (!all.length) return '<span class="mono">—</span>';
  return all.map(({ c, typ }, i) => {
    const l = (c.linked_issues || []).find((l) => l.finding_id === x.id);
    const roleTag = l ? (l.role === 'source' ? tag('t-pri', '来源') : tag('t-gray', '关联')) : tag('t-gray', '产物');
    const delTag = c.deleted_at ? ' ' + tag('t-warn', '已下架') : '';
    return `<span class="mono" style="color:var(--sub)">${i + 1}.</span> <span class="link mono" onclick="go('#/case/${typ}/${c.id}')">${esc(c.case_key)}</span> ${roleTag}${delTag}`;
  }).join('　');
}
function switchIssueTab(tab) {
  PG.issueTab = tab;
  document.querySelectorAll('[data-dtab]').forEach((e) => e.classList.toggle('on', e.dataset.dtab === tab));
  const body = document.getElementById('issueTabBody');  if (!body) return;
  const x = PG.issue;
  if (tab === 'analysis') body.innerHTML = issueAnalysisHTML(x);
  else if (tab === 'fix') { body.innerHTML = issueFixHTML(x); loadRounds(); }
  else body.innerHTML = issueTimelineHTML(x);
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
  // case_found 转出问题无扫描产物：左栏放全部关联用例的内容（对称 M:N 可多来源），各标 来源/关联/产物
  const left = x.problem_type === 'case_found' ? issueCaseBodiesHTML(x) : `
        <div class="card"><div class="card-h"><b>问题分析（VOD-SCAN Finding）</b></div><div class="card-b">
          <div class="kv">
            <div class="k">描述</div><div>${esc(x.description || '—')}</div>
            <div class="k">Checklist</div><div>${esc(x.checklist_category || '—')}</div>
            <div class="k">位置</div><div class="mono">${esc(x.file || '—')}${x.line ? ':' + x.line : ''}${x.symbol ? ' · ' + esc(x.symbol) : ''}</div>
          </div>
        </div></div>
        ${findingSectionsHTML(x.raw)}`;
  return `
    <div style="display:grid;grid-template-columns:2fr 1fr;gap:16px;align-items:start">
      <div>${left}</div>
      <div style="position:sticky;top:16px">${issueConfirmPanel(x)}</div>
    </div>`;
}
// issueCaseBodiesHTML case_found 问题左栏：全部关联用例内容各一张卡（对称 M:N 多来源），
// 复用用例详情的渲染（blackboxBodyHTML/demoBodyHTML/grayboxBodyHTML），卡头标角色 + 可跳转。
function issueCaseBodiesHTML(x) {
  const all = [
    ...(x.demos || []).map((c) => ({ c, typ: 'demo', name: '白盒 Bug Demo' })),
    ...(x.cases || []).map((c) => ({ c, typ: c.case_key.startsWith('GB-') ? 'graybox' : 'blackbox' })),
  ].map((o) => ({ ...o, name: o.name || (o.typ === 'graybox' ? '灰盒用例' : '黑盒用例') }));
  if (!all.length) return '<div class="card"><div class="card-b"><div class="empty">暂无关联用例</div></div></div>';
  return all.map(({ c, typ, name }, i) => {
    const l = (c.linked_issues || []).find((l) => l.finding_id === x.id);
    const roleTag = l ? (l.role === 'source' ? tag('t-pri', '来源') : tag('t-gray', '关联')) : tag('t-gray', '产物');
    return `<div class="card" style="margin-bottom:0">
      <div class="card-h"><span class="mono" style="color:var(--sub)">${i + 1}.</span> <span class="link mono" onclick="go('#/case/${typ}/${c.id}')"><b>${esc(c.case_key)}</b></span> ${esc(c.title || '')}
        ${tag('t-gray', name)} ${roleTag}<div class="spacer"></div>
        <button class="btn btn-sm" onclick="go('#/case/${typ}/${c.id}')">用例详情 →</button></div>
    </div>
    ${caseBodyByType(c, typ)}`;
  }).join('');
}

// 开发确认各分析输入框的灰色模板（placeholder 多行结构化引导，支撑后续故障模式提炼）
const PH = {
  ptype: '判定依据（为什么属于该类型）：\n1. 命中特征：症状/代码模式/缺陷类别\n2. 与易混淆类型的区别\n3. 类型存疑时的备选判断',
  impact: '影响面拆解：\n1. 受影响 API/组件/页面/场景\n2. 用户可感知表现（崩溃/卡死/显示异常/功能失效）\n3. 触发条件与概率（必现/偶现）\n4. 涉及版本/设备/系统范围',
  cause: '故障模式提炼结构：\n1. 故障模式归类：空引用/生命周期时序/并发竞态/资源泄漏/内存异常/API误用/参数边界/版本兼容/状态同步/异常处理缺失/其他\n2. 触发条件：操作路径 + 前置状态 + 数据特征\n3. 故障点：文件:行/函数，错误码或现象\n4. 根因链：直接原因 → 根本原因（设计/契约/时序/分支遗漏）\n5. 调用链：入口 → 关键节点 → 故障点\n6. 同类预防：约束/评审点/静态检查建议',
  priority: '优先级判定依据：\n1. 阻塞面：是否阻塞测试/发布/用户主流程\n2. 影响面与严重度的对应\n3. 修复依赖（前置问题/外部依赖）\n4. 建议修复时点/版本',
  fixplan: '修复方案要点：\n1. 改动点：文件/函数/关键代码\n2. 思路与取舍（为何选此方案）\n3. 兼容性影响（API/行为变化）\n4. 回归风险与验证方式\n5. 同类问题排查建议',
  links: '支撑上述分析结论的参考证据，每行一条：\n1. 鸿蒙官方文档链接（API 行为约束/生命周期/版本差异说明）\n2. 规范条款、源码出处、同类问题分析等其他支撑材料\n（issue/PR 链接请填到「修复轮次」；日志写在「补充说明」）',
  // 说明/备注：与上方结构化字段的分工说明（2026-10-14 用户反馈意图不清）
  devNote: '补充说明：判定理由的补充、与上方字段不便归类的信息。\n（类型/影响/根因/优先级/修复方案请写在对应字段，别堆在这里）',
  testNote: '测试现象：真机上实际看到的现象、复现路径、与预期的差异。\n判「不通过」时请写清实际现象（供开发定位与复核）',
};

// 右侧吸顶确认面板：白盒问题仅开发单侧确认（终版单一口径 dev_verdict），内联编辑（不用弹窗，方便对照左侧内容）
function issueConfirmPanel(x) {
  const can = canDevRow(x.library_id) && x.writable !== false; // G4：writable=false（别家库/只读视角）出只读视图
  const verdict = x.dev_verdict;
  const done = verdict && verdict !== '待确认';
  const by = x.dev_confirmed_by;
  const at = x.dev_confirmed_at;
  const head = `<div class="subttl">开发确认 ${done ? verdictTag(verdict) : tag('t-warn', '待确认')}
      ${by ? `<span class="mono" style="font-weight:400"> ${esc(by)} · ${fmtTime(at)}</span>` : ''}</div>`;
  if (!can) {
    // 只读视图
    const kvRow = (k, v) => `<div class="k">${k}</div><div>${v || '<span class="mono">—</span>'}</div>`;
    return `<div class="card" data-confirm><div class="card-h"><b>问题确认</b></div><div class="card-b">
      ${head}
      <div class="kv">
        ${kvRow('确认人', by ? `${esc(by)} · ${fmtTime(at)}` : '')}
        ${kvRow('问题类型', esc(x.dev_problem_type)) + kvRow('问题类型分析', esc(x.dev_ptype_analysis))
          + kvRow('问题影响分析', esc(x.dev_impact_analysis)) + kvRow('问题等级', esc(x.dev_severity))
          + kvRow('根因分析', esc(x.dev_root_cause)) + kvRow('修复优先级分析', esc(x.dev_priority_analysis))
          + kvRow('修复方案', esc(x.dev_fix_plan)) + kvRow('相关资料', refLinksHTML(x.dev_ref_links))}
        ${kvRow('补充说明', esc(x.dev_note))}
      </div></div></div>`;
  }
  // 内联编辑（预填当前值；类型兼容英文产物值；「用例发现」是系统来源标记不可选——来源看标题行的来源线 tag）
  const tmap = { crash: '崩溃', malfunction: '功能异常' };
  const curType = tmap[x.dev_problem_type] || x.dev_problem_type || '';
  const sevs = ['', 'L0', 'L1', 'L2']
    .map((o) => `<option value="${o}" ${o === (x.dev_severity || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('');
  return `<div class="card" data-confirm><div class="card-h"><b>问题确认</b></div><div class="card-b">
    ${head}
    <div class="f-row"><label>判定</label>
      <select id="ic_dev_verdict">${['是问题', '非问题', '待确认'].map((o) => `<option ${o === (verdict || '待确认') ? 'selected' : ''}>${o}</option>`).join('')}</select></div>
    <div class="f-row"><label>问题类型</label>${ptypeSelectHTML('ic_dev_ptype', curType)}</div>
    <div class="f-row"><label>问题类型分析</label><textarea rows="3" id="ic_dev_ptype_analysis" placeholder="${PH.ptype}">${esc(x.dev_ptype_analysis || '')}</textarea></div>
    <div class="f-row"><label>问题影响分析</label><textarea rows="3" id="ic_dev_impact_analysis" placeholder="${PH.impact}">${esc(x.dev_impact_analysis || '')}</textarea></div>
    <div class="f-row"><label>问题等级</label><select id="ic_dev_sev">${sevs}</select></div>
    <div class="f-row"><label>根因分析</label><textarea rows="5" id="ic_dev_cause" placeholder="${PH.cause}">${esc(x.dev_root_cause || '')}</textarea></div>
    <div class="f-row"><label>修复优先级分析</label><textarea rows="3" id="ic_dev_priority_analysis" placeholder="${PH.priority}">${esc(x.dev_priority_analysis || '')}</textarea></div>
    <div class="f-row"><label>修复方案</label><textarea rows="3" id="ic_dev_fix_plan" placeholder="${PH.fixplan}">${esc(x.dev_fix_plan || '')}</textarea></div>
    <div class="f-row"><label>相关资料</label><textarea id="ic_dev_links" placeholder="${PH.links}">${esc(x.dev_ref_links || '')}</textarea></div>
    <div class="f-row"><label>补充说明</label><textarea id="ic_dev_note" rows="3" placeholder="${PH.devNote}">${esc(x.dev_note || '')}</textarea></div>
    <button class="btn btn-pri btn-sm" onclick="issueConfirmSave()">${done ? '保存修改' : '保存确认'}</button>
    <div style="font-size:12px;margin-top:8px;color:var(--sub)">${PG.issueSavedNotice ? '✓ 已保存。' : ''}下一步：<span class="link" onclick="switchIssueTab('fix')">到「修复与验证」登记修复轮次 →</span></div>
  </div></div>`;
}

// 吸顶面板的确认保存（内联，不开弹窗；仅 dev-confirm 一路）
async function issueConfirmSave() {
  const x = PG.issue;
  const body = {
    verdict: document.getElementById('ic_dev_verdict').value,
    note: document.getElementById('ic_dev_note').value,
    problem_type: document.getElementById('ic_dev_ptype').value,
    severity: document.getElementById('ic_dev_sev').value,
    root_cause: document.getElementById('ic_dev_cause').value.trim(),
    ref_links: document.getElementById('ic_dev_links').value.trim(),
    ptype_analysis: document.getElementById('ic_dev_ptype_analysis').value.trim(),
    impact_analysis: document.getElementById('ic_dev_impact_analysis').value.trim(),
    priority_analysis: document.getElementById('ic_dev_priority_analysis').value.trim(),
    fix_plan: document.getElementById('ic_dev_fix_plan').value.trim(),
  };
  try {
    await apiPut(`/api/findings/${x.id}/dev-confirm`, body);
    PG.issueSavedNotice = true; // 确认面板下方出现「已保存 → 修复与验证」引导
    reloadKeepScroll(() => pageIssue(x.id)); // 重载（PG.issueTab 保留当前 tab，滚动位置保持）
  } catch (err) { alert(err.message); }
}
// issueGroupBodyHTML 关联修复组卡主体（纯函数，可测）：commit 驱动组列 commit 清单；
// PR 驱动组无 fix_commits（设计如此），展示 PR 卡——链接 + 目标分支 + commit 数（清单在修复组详情）。
function issueGroupBodyHTML(g) {
  if (g.source === 'pr') {
    return `<div class="commit">
          <div class="msg">${safeUrl(g.pr_url) ? `<a href="${esc(g.pr_url)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()">${esc(g.pr_url)}</a>` : esc(g.pr_url || '')}</div>
          <div class="meta"><span>目标分支 <b>${esc(g.pr_base_branch || '—')}</b></span><span>${g.pr_commit_count || 0} 个 commit（逐个清单见修复组详情）</span></div>
        </div>`;
  }
  return (g.commits || []).map((c) => `
        <div class="commit">
          <div class="msg">${esc(c.message)}</div>
          <div class="meta"><span>分支 <b>${esc(c.branch_name)}</b>（批次 ${esc(c.batch_label)}）</span>
            <a class="mono" href="${esc(c.commit_url)}" target="_blank" rel="noopener noreferrer" title="查看 commit 详情">${sha8(c.sha)}</a><span>${esc(aliasName(c.author_name))} · ${fmtTime(c.committed_at)}</span>
            <span class="mono">${esc(c.diff_stat || '')}</span></div>
        </div>`).join('') || '<div class="empty">组内暂无 commit</div>';
}
function issueFixHTML(x) {
  const groups = (x.fix_groups || []).map((g) => {
    return `
    <div class="card"><div class="card-h"><b>关联修复组</b><span class="link" onclick="go('#/fixgroup/${g.id}')">${esc(g.title)}</span>
      ${statusTag(g.status)}
      <div class="spacer"></div>
      ${canDevRow(x.library_id) && x.writable !== false ? `<button class="btn btn-sm" onclick="unlinkIssueGroup('${g.id}','${x.id}')">解除关联</button>` : ''}</div><div class="card-b">
      ${issueGroupBodyHTML(g)}
      <div style="display:flex;justify-content:flex-end"><button class="btn btn-sm" onclick="go('#/fixgroup/${g.id}')">查看修复组 →</button></div>
    </div></div>`;
  }).join('');
  const linkRow = (env, key, title, dev, tst, link, roleTag) => `<tr><td>${env}${roleTag ? ' ' + roleTag : ''}</td>
    <td class="mono ${link ? 'link' : ''}" ${link ? `onclick="go('${link}')"` : ''}>${esc(key)}${title ? ' ' + esc(title) : ''}</td>
    <td>${dev}</td><td>${tst}</td></tr>`;
  // 关联用例平权展示：按 case_issue_links role 标注 来源（转出）/关联；demo 产物直关联标「产物」
  const caseRoleTag = (c) => {
    const l = (c.linked_issues || []).find((l) => l.finding_id === x.id);
    if (l) return l.role === 'source' ? tag('t-pri', '来源用例') : tag('t-gray', '关联');
    return tag('t-gray', '产物');
  };
  const chain = [
    ...(x.demos || []).map((c) => linkRow('白盒 Bug Demo', c.case_key, c.title, resultTag(c.dev_result), resultTag(c.test_result), `#/case/demo/${c.id}`, caseRoleTag(c))),
    ...(x.cases || []).map((c) => linkRow('用例', c.case_key, c.title, resultTag(c.dev_result), resultTag(c.test_result),
      `#/case/${c.case_key.startsWith('GB-') ? 'graybox' : 'blackbox'}/${c.id}`, caseRoleTag(c))),
    ...(x.suite_cases || []).map((c) => linkRow('验证测试集', c.case_key, c.title, resultTag(c.dev_result), resultTag(c.test_result), '')),
    ...(x.prs || []).map((p) => `<tr><td>目标库 PR</td><td class="mono">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer">${esc(p.pr_title || p.pr_url)}</a>` : esc(p.pr_title || p.pr_url)}</td>
      <td colspan="2">${prStatusTag(p.status)} · 原库测试 ${upstreamResultTag(p.upstream_test_result)}</td></tr>`),
  ].join('');
  return `
    ${roundsCardHTML('whitebox_finding', x.id, x.batch_id, x.writable, x.library_id)}
    ${groups || '<div class="card"><div class="empty">尚未关联修复组</div></div>'}
    ${canDevRow(x.library_id) && x.writable !== false ? `<div style="margin-bottom:16px"><button class="btn btn-sm btn-pri" onclick="openLinkGroup('${x.id}','${jsStr(x.finding_key)}')">+ 关联修复组</button></div>` : ''}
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

// ---------- 修复轮次（4+1 详情页共用组件；模仿姊妹工程 fix_rounds） ----------
// ownerType: whitebox_finding/whitebox_demo/blackbox_case/graybox_case；卡片骨架先行，数据异步填 #roundsBody。
// 权限：开发新增/编辑/删除（行级 writable 门禁），测试复核最新一轮（失败必填意见）。
function roundsCardHTML(ownerType, ownerId, batchID, writable, libID) {
  PG.roundCtx = { ownerType, ownerId, batchID, writable, libID };
  return `<div class="card"><div class="card-h"><b>修复轮次</b>
    <span class="mono" style="font-size:12px;color:var(--sub)">每轮 = 一次修复尝试；问题侧最新一轮「修复成功」计入修复状态</span>
    <div class="spacer"></div>
    ${canDevRow(libID) && writable !== false ? `<button class="btn btn-sm btn-pri" onclick="openRoundForm('')">+ 新增一轮</button>` : ''}
    </div><div class="card-b" id="roundsBody"><div class="empty" style="padding:8px 0">加载中…</div></div></div>`;
}
const roundStatusTag = (s) => tag({ '待测试复核': 't-warn', '修复成功': 't-ok', '修复失败': 't-bad' }[s] || 't-gray', s || '—');
async function loadRounds() {
  const el = document.getElementById('roundsBody');
  const ctx = PG.roundCtx;
  if (!el || !ctx) return;
  let rounds = [];
  try { rounds = await api(`/api/rounds?owner_type=${ctx.ownerType}&owner_id=${ctx.ownerId}`); }
  catch (e) { el.innerHTML = errHint(e.message || '加载失败'); return; }
  PG.rounds = rounds;
  if (!rounds.length) { el.innerHTML = '<div class="empty" style="padding:8px 0">还没有修复轮次</div>'; return; }
  // 各轮复核附图（轮次少，逐轮拉取开销可忽略）
  const attsList = await Promise.all(rounds.map((r) => api(`/api/attachments?owner_type=fix_round&owner_id=${r.id}`).catch(() => [])));
  const lastId = rounds[rounds.length - 1].id;
  const ln = (u) => u && safeUrl(u) ? `<a class="mono" href="${esc(u)}" target="_blank" rel="noopener noreferrer">${esc(u)}</a>` : esc(u || '');
  const kv = (k, v) => v ? `<div class="k">${k}</div><div>${v}</div>` : '';
  el.innerHTML = rounds.map((r, ri) => `
    <div style="border:1px solid var(--line);border-radius:8px;padding:10px 12px;margin-bottom:10px">
      <div style="display:flex;gap:8px;align-items:center;margin-bottom:6px;flex-wrap:wrap">
        <b>第 ${r.round_no} 轮</b>${roundStatusTag(r.status)}${r.fix_type ? tag('t-gray', r.fix_type) : ''}
        <span class="mono" style="font-size:12px;color:var(--sub)">${esc(r.created_by || '')} · ${fmtTime(r.updated_at)}</span>
        <div class="spacer"></div>
        ${r.id === lastId && canTestRow(ctx.libID) && ctx.writable !== false && r.status === '待测试复核'
          ? `<button class="btn btn-sm btn-pri" onclick="openRoundReview('${r.id}','修复成功')">✓ 修复成功</button>
             <button class="btn btn-sm" style="color:var(--bad)" onclick="openRoundReview('${r.id}','修复失败')">✗ 修复失败</button>` : ''}
        ${canDevRow(ctx.libID) && ctx.writable !== false
          ? `<button class="btn btn-sm" onclick="openRoundForm('${r.id}')">编辑</button>
             <button class="btn btn-sm" style="color:var(--bad)" onclick="delRound('${r.id}',${r.round_no})">删除</button>` : ''}
      </div>
      <div class="kv" style="grid-template-columns:110px 1fr">
        ${kv('修复方案', `<div style="white-space:pre-wrap">${esc(r.fix_plan)}</div>`)}
        ${kv('修复结果', `<div style="white-space:pre-wrap">${esc(r.fix_result)}</div>`)}
        ${kv('关联 issue', ln(r.issue_url))}
        ${kv('关联 PR', ln(r.pr_url))}
        ${kv('复核意见', `<div style="white-space:pre-wrap">${esc(r.review_note)}</div>`)}
        ${kv('复核', r.reviewed_by ? `${esc(r.reviewed_by)} · ${fmtTime(r.reviewed_at)}` : '')}
        ${kv('复核图片', attachThumbsHTML(attsList[ri], false, 'fix_round', r.id, ''))}
      </div></div>`).join('');
}
// roundsRefresh 轮次变更后原地刷新当前详情页（保滚动；tab/面板状态由 PG 保持）
function roundsRefresh() {
  const h = location.hash;
  let m = h.match(/^#\/issue\/([\w-]+)/);
  if (m) { reloadKeepScroll(() => pageIssue(m[1])); return; }
  m = h.match(/^#\/case\/(\w+)\/([\w-]+)/);
  if (m) { reloadKeepScroll(() => pageCase(m[1], m[2])); return; }
  route();
}
// openRoundForm 新增/编辑轮次弹窗（rid 空=新增）。关联 PR 用 datalist：下拉选本库 PR 或手填 URL 兜底。
async function openRoundForm(rid) {
  const ctx = PG.roundCtx; if (!ctx) return;
  const r = rid ? (PG.rounds || []).find((x) => x.id === rid) : null;
  // 本库 PR 候选（懒解析：ctx 只带 batch_id，先取批次拿 library_id）
  let prs = [];
  try {
    const b = await api(`/api/batches/${ctx.batchID}`);
    if (b && b.library_id) prs = await api(`/api/upstream-prs?library_id=${b.library_id}`);
  } catch {}
  const dlId = 'rfPrList';
  openModal(`
    <div class="modal-h"><b>${r ? `编辑第 ${r.round_no} 轮` : '新增修复轮次（轮次号由后台自动 +1）'}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>修复类别</label>
        <select id="rf_type">${['', 'lib', '用例', '无需修复', '未修复'].map((o) => `<option value="${o}" ${o === (r?.fix_type || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('')}</select></div>
      <div class="f-row"><label>修复方案</label><textarea id="rf_plan" rows="4" placeholder="${PH.fixplan}">${esc(r?.fix_plan || '')}</textarea></div>
      <div class="f-row"><label>修复结果</label><textarea id="rf_result" rows="3" placeholder="本轮修复的实际结果（改了什么、自测情况）">${esc(r?.fix_result || '')}</textarea></div>
      <div class="f-row"><label>关联 issue 链接</label><input type="text" id="rf_issue" class="mono" placeholder="https://…（手填）" value="${esc(r?.issue_url || '')}"></div>
      <div class="f-row"><label>关联 PR</label><input type="text" id="rf_pr" class="mono" list="${dlId}" placeholder="下拉选本库 PR，或手填 URL" value="${esc(r?.pr_url || '')}">
        <datalist id="${dlId}">${prs.map((p) => `<option value="${esc(p.pr_url)}">${esc((p.pr_title || '').slice(0, 80))}</option>`).join('')}</datalist></div>
      ${r ? '<div class="hint">保存后本轮回到「待测试复核」，需测试重新复核。</div>' : ''}
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitRound('${rid}')">保存</button></div>`, 'modal-lg');
}
async function submitRound(rid) {
  const ctx = PG.roundCtx; if (!ctx) return;
  const body = {
    fix_type: document.getElementById('rf_type').value,
    fix_plan: document.getElementById('rf_plan').value.trim(),
    fix_result: document.getElementById('rf_result').value.trim(),
    issue_url: document.getElementById('rf_issue').value.trim(),
    pr_url: document.getElementById('rf_pr').value.trim(),
  };
  try {
    if (rid) await apiPut(`/api/rounds/${rid}`, body);
    else await apiPost('/api/rounds', { owner_type: ctx.ownerType, owner_id: ctx.ownerId, ...body });
    closeModal(); roundsRefresh();
  } catch (err) { alert(err.message); }
}
async function delRound(rid, no) {
  if (!confirm(`确定删除第 ${no} 轮？（软删，可由管理员恢复）`)) return;
  try { await api(`/api/rounds/${rid}`, { method: 'DELETE' }); roundsRefresh(); }
  catch (err) { alert(err.message); }
}
// openRoundReview 测试复核弹窗（成功/失败统一）：复核意见（失败必填）+ 复核图片（即时上传可多张）。
// 复核结果即该轮最终修复验证状态：成功计入问题修复状态，失败压回修复中并留现象供下轮重修。
function openRoundReview(rid, st) {
  const fail = st === '修复失败';
  openModal(`
    <div class="modal-h"><b>复核 — 标记${st}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>${fail ? '<b>*</b> ' : ''}复核意见</label>
        <textarea id="rv_note" rows="4" placeholder="${fail
          ? '请写清本轮失败现象：执行什么操作 → 预期什么 → 实际看到什么（供下一轮重修参考）'
          : '通过情况说明（真机验证范围/结论）'}"></textarea></div>
      <div class="f-row"><label>复核图片</label>
        <div style="flex:1">
          <div id="rvAtts" style="margin-bottom:8px"><span class="mono" style="font-size:12px;color:var(--sub)">暂无图片</span></div>
          <button class="btn btn-sm" onclick="pickAttachFiles('fix_round','${rid}','rvAtts',true)">+ 上传图片</button>
          <span class="mono" style="font-size:12px;color:var(--sub)"> 真机现象截图，支持多张</span>
        </div></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitRoundReview('${rid}','${st}')">确认${st}</button></div>`);
  reloadGallery('rvAtts', 'fix_round', rid, true);
}
async function submitRoundReview(rid, st) {
  const note = document.getElementById('rv_note').value.trim();
  if (st === '修复失败' && !note) { alert('请填写本轮失败现象（复核意见）'); return; }
  try { await apiPost(`/api/rounds/${rid}/review`, { status: st, note }); closeModal(); roundsRefresh(); }
  catch (err) { alert(err.message); }
}

// ---------- 图片附件（4+1 详情 + 修复轮次复核共用；模仿姊妹工程） ----------
// attachThumbsHTML 缩略图组：点击进灯箱（带左右翻页）；canDel 时角标删除（删完重载对应容器）。
function attachThumbsHTML(atts, canDel, ownerType, ownerId, containerId) {
  if (!atts || !atts.length) return '';
  const ids = atts.map((a) => a.id);
  return `<span style="display:inline-flex;gap:8px;flex-wrap:wrap">` + atts.map((a, i) => `
    <span style="position:relative;display:inline-block">
      <img src="/api/attachments/${a.id}/file" title="${esc(a.original_name)}（${esc(a.created_by || '')}）" loading="lazy"
        style="width:72px;height:72px;object-fit:cover;border-radius:6px;border:1px solid var(--line);cursor:zoom-in;vertical-align:top"
        onclick='openLightbox(${JSON.stringify(ids)},${i})'>
      ${canDel ? `<span title="删除图片" onclick="delAttach('${a.id}','${ownerType}','${ownerId}','${containerId}',event)"
        style="position:absolute;top:-6px;right:-6px;background:var(--bad);color:#fff;border-radius:50%;width:18px;height:18px;font-size:12px;line-height:18px;text-align:center;cursor:pointer">×</span>` : ''}
    </span>`).join('') + `</span>`;
}
// reloadGallery 重载某个附件容器（上传/删除后）
async function reloadGallery(containerId, ownerType, ownerId, canDel) {
  const el = document.getElementById(containerId);
  if (!el) return;
  let atts = [];
  try { atts = await api(`/api/attachments?owner_type=${ownerType}&owner_id=${ownerId}`); } catch {}
  el.innerHTML = attachThumbsHTML(atts, canDel, ownerType, ownerId, containerId)
    || '<span class="mono" style="font-size:12px;color:var(--sub)">暂无图片</span>';
}
// pickAttachFiles 选图并立即上传（多张），完成后重载容器
function pickAttachFiles(ownerType, ownerId, containerId, canDel) {
  const inp = document.createElement('input');
  inp.type = 'file';
  inp.accept = 'image/jpeg,image/png,image/gif,image/webp';
  inp.multiple = true;
  inp.onchange = async () => {
    for (const f of inp.files) {
      const fd = new FormData();
      fd.append('file', f);
      try {
        const resp = await fetch(`/api/attachments?owner_type=${ownerType}&owner_id=${ownerId}`, { method: 'POST', body: fd, credentials: 'same-origin' });
        if (!resp.ok) { const e = await resp.json().catch(() => ({})); alert(e.error || `「${f.name}」上传失败`); }
      } catch { alert(`「${f.name}」上传失败`); }
    }
    reloadGallery(containerId, ownerType, ownerId, canDel);
  };
  inp.click();
}
async function delAttach(attId, ownerType, ownerId, containerId, ev) {
  ev.stopPropagation();
  if (!confirm('删除这张图片？')) return;
  try { await api(`/api/attachments/${attId}`, { method: 'DELETE' }); reloadGallery(containerId, ownerType, ownerId, true); }
  catch (err) { alert(err.message); }
}
// 灯箱：全屏查看，左右翻页，Esc/点击背景关闭
function openLightbox(ids, idx) {
  PG._lb = { ids, idx };
  renderLightbox();
}
function renderLightbox() {
  document.getElementById('lightbox')?.remove();
  const lb = PG._lb; if (!lb) return;
  const div = document.createElement('div');
  div.id = 'lightbox';
  div.style.cssText = 'position:fixed;inset:0;background:rgba(0,0,0,.82);z-index:999;display:flex;align-items:center;justify-content:center';
  div.innerHTML = `
    <img src="/api/attachments/${lb.ids[lb.idx]}/file" style="max-width:92vw;max-height:88vh;border-radius:8px;box-shadow:0 8px 40px rgba(0,0,0,.5)">
    <span style="position:absolute;top:18px;right:26px;color:#fff;font-size:30px;cursor:pointer;line-height:1" onclick="closeLightbox()">×</span>
    <span class="mono" style="position:absolute;bottom:18px;left:50%;transform:translateX(-50%);color:#fff;font-size:13px">${lb.idx + 1} / ${lb.ids.length}</span>
    ${lb.ids.length > 1 ? `
      <span style="position:absolute;left:22px;top:50%;transform:translateY(-50%);color:#fff;font-size:38px;cursor:pointer;user-select:none" onclick="lbNav(-1,event)">‹</span>
      <span style="position:absolute;right:22px;top:50%;transform:translateY(-50%);color:#fff;font-size:38px;cursor:pointer;user-select:none" onclick="lbNav(1,event)">›</span>` : ''}`;
  div.onclick = (e) => { if (e.target === div) closeLightbox(); };
  document.body.appendChild(div);
}
function lbNav(d, ev) {
  ev.stopPropagation();
  const lb = PG._lb; if (!lb) return;
  lb.idx = (lb.idx + d + lb.ids.length) % lb.ids.length;
  renderLightbox();
}
function closeLightbox() {
  document.getElementById('lightbox')?.remove();
  PG._lb = null;
}
document.addEventListener('keydown', (e) => {
  if (!PG._lb) return;
  if (e.key === 'Escape') closeLightbox();
  else if (e.key === 'ArrowLeft') lbNav(-1, e);
  else if (e.key === 'ArrowRight') lbNav(1, e);
});

// ==================== 5. 用例详情 #/case/{type}/{id} ====================
const caseTypeName = { demo: '白盒 Demo', blackbox: '黑盒用例', graybox: '灰盒用例' };
// blackboxBodyHTML 黑盒用例主体（步骤表+预期；case_found 问题详情左栏复用）
function blackboxBodyHTML(c) {
  let steps = [];
  try { steps = JSON.parse(c.test_steps || '[]'); } catch {}
  let ro = {};
  try { ro = JSON.parse(c.raw || '{}'); } catch {}
  const has = (v) => v != null && v !== '' && !(Array.isArray(v) && v.length === 0);
  const arrText = (v) => Array.isArray(v) ? v.join('、') : String(v);
  return `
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
}
// caseBodyByType 按用例类型出主体 HTML（问题详情左栏复用用例详情的渲染）
function caseBodyByType(c, typ) {
  if (typ === 'blackbox') return blackboxBodyHTML(c);
  if (typ === 'demo') return demoBodyHTML(c);
  return grayboxBodyHTML(c);
}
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
    PG._caseBatch = caseBatch; PG._caseLib = caseLib;
    if (listP) PG.caseList = await listP;
    const nav = PG.caseList || [];
    const idx = nav.findIndex((x) => x.id === id);
    const prev = idx > 0 ? nav[idx - 1] : null;
    const next = idx >= 0 && idx < nav.length - 1 ? nav[idx + 1] : null;
    setCrumb(`用例详情 · ${esc(c.case_key)}`);
    const failed = c.dev_result === '不通过' || c.test_result === '不通过';
    renderIntoS(_s, `
      <div style="display:flex;gap:12px;align-items:center;margin-bottom:14px;flex-wrap:wrap">
        <button class="btn btn-sm" onclick="goBack('#/batch/${c.batch_id}')">← 返回</button>
        ${prev ? `<button class="btn btn-sm" onclick="navGuard('#/case/${typ}/${prev.id}')">‹ 上一条</button>` : '<button class="btn btn-sm" disabled>‹ 上一条</button>'}
        ${next ? `<button class="btn btn-sm" onclick="navGuard('#/case/${typ}/${next.id}')">下一条 ›</button>` : '<button class="btn btn-sm" disabled>下一条 ›</button>'}
        ${idx >= 0 ? `<span class="mono">${idx + 1} / ${nav.length}</span>` : ''}
        <b style="font-size:17px">${esc(c.case_key)}</b>
        ${tag('t-pri', caseTypeName[typ] || typ)}${severityTag(c.level)}
        ${failed ? tag('t-bad', '存在不通过') : ''}
      </div>
      <div class="tabs">
        <div class="tab" data-ctab="content" onclick="switchCaseTab('content')">用例内容与确认</div>
        <div class="tab" data-ctab="fix" onclick="switchCaseTab('fix')">修复与验证</div>
        <div class="tab" data-ctab="timeline" onclick="switchCaseTab('timeline')">时间线</div>
      </div>
      <div id="caseTabBody"></div>`);
    switchCaseTab(PG.caseTab || 'content');
  } catch (err) { pageError(err); }
}
// switchCaseTab：用例详情三 tab（与白盒问题详情结构对齐）
function switchCaseTab(tab) {
  PG.caseTab = tab;
  document.querySelectorAll('[data-ctab]').forEach((e) => e.classList.toggle('on', e.dataset.ctab === tab));
  const body = document.getElementById('caseTabBody'); if (!body) return;
  const c = PG.caseDetail, typ = PG.caseType;
  if (tab === 'content') {
    body.innerHTML = caseContentHTML(c, typ);
    reloadGallery('caseTestAtts', { demo: 'whitebox_demo', blackbox: 'blackbox_case', graybox: 'graybox_case' }[typ], c.id, canTestRow(c.library_id) && c.writable !== false);
  } else if (tab === 'fix') {
    body.innerHTML = caseFixHTML(c, typ);
    loadRounds();
  } else {
    PG.rounds = []; // 防串到上一个用例的轮次
    body.innerHTML = caseTimelineHTML(c, typ);
    // 时间线独立补拉轮次事件（不经过 fix tab 的 loadRounds）
    const rt = { demo: 'whitebox_demo', blackbox: 'blackbox_case', graybox: 'graybox_case' }[typ];
    api(`/api/rounds?owner_type=${rt}&owner_id=${c.id}`).then((rs) => {
      // 慢网络竞态守卫：响应回来时用户可能已切到别的用例，身份不符则丢弃，避免 A 的结果覆盖 B 的时间线
      if (!PG.caseDetail || PG.caseDetail.id !== c.id) return;
      PG.rounds = rs;
      const b2 = document.getElementById('caseTabBody');
      if (b2 && PG.caseTab === 'timeline') b2.innerHTML = caseTimelineHTML(c, typ);
    }).catch(() => {});
  }
}
// caseContentHTML：tab1 用例内容与确认（标题/归属 + 左侧内容/执行记录 + 右侧吸顶确认 + 关联 + 底部引导）
function caseContentHTML(c, typ) {
  const b = PG._caseBatch, lib = PG._caseLib;
  const main = caseBodyByType(c, typ);
  const failed = c.dev_result === '不通过' || c.test_result === '不通过';
  const demoHead = typ === 'demo' ? `
    <div class="card"><div class="card-h"><b>Demo 信息</b></div><div class="card-b">
      <div class="kv">
        <div class="k">关联问题</div><div>${c.finding_id
          ? `<span class="link mono" onclick="go('#/issue/${c.finding_id}')">${esc(c.finding_key)}</span>`
          : `<span class="mono">${esc(c.finding_key || '—')}</span>`}</div>
        <div class="k">HAP 产物</div><div class="mono">${esc(c.hap_path || '—')}</div>
      </div></div></div>` : '';
  return `
    <div class="card"><div class="card-b">
      <b style="font-size:15px">${esc(c.title || c.case_key)}</b>
      <div style="margin-top:6px;font-size:13px;color:var(--sub);display:flex;gap:8px;align-items:center;flex-wrap:wrap">
        归属：<span class="link" onclick="go('#/batch/${c.batch_id}')"><b>${esc(lib ? lib.name : '')}</b></span>
        ${lib && lib.project_type ? libTypeTag(lib.project_type) : ''}
        ${tag('t-gray', { demo: '白盒 Demo', blackbox: '黑盒用例', graybox: '灰盒用例' }[typ] || typ)}
        <span class="mono">${esc(b ? [b.framework_version, b.branch_name].filter(Boolean).join(' · ') : '')}</span>
      </div>
      <div class="mono" style="margin-top:4px">${c.module_code ? `模块 ${esc(c.module_code)} ${esc(c.module_name)}` : ''}${c.class_code ? '类 ' + esc(c.class_code) : ''}</div>
    </div></div>
    <div style="display:grid;grid-template-columns:2fr 1fr;gap:16px;align-items:start">
      <div>
        ${demoHead}${main}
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
      ${c.writable === false ? '' : (typ === 'demo'
        // M6：demo 天然关联问题（finding_id），转出/关联只是兜底场景，按钮弱化不加 btn-pri
        ? `<button class="btn btn-sm" onclick="openToIssue()">转问题 / 关联问题</button>`
        : (failed ? `<button class="btn btn-sm btn-pri" onclick="openToIssue()">转问题 / 关联问题</button>` : `<button class="btn btn-sm" onclick="openToIssue()">转问题 / 关联问题</button>`))}
    </div><div class="card-b">
      ${typ === 'demo' ? `<div class="hint" style="margin-bottom:8px">Demo 复现的问题通常已由开发在白盒问题侧确认；仅当暴露出关联问题之外的新缺陷时才转出。</div>` : ''}
      ${(c.linked_issues || []).length ? `<div class="kv">
        ${(c.linked_issues || []).map((l) => `
        <div class="k">${l.role === 'source' ? '转出问题' : '关联问题'}</div><div>
          <span class="link mono" onclick="go('#/issue/${l.finding_id}')">${esc(l.finding_key)}</span>
          ${l.role === 'source' ? tag('t-pri', '转出') : tag('t-gray', '关联')}${l.finding_deleted ? ' ' + tag('t-warn', '已下架') : ''}
          <span class="mono" style="font-size:12px;color:var(--sub)"> ${esc(l.created_by || '')} · ${fmtTime(l.created_at)}</span>
          ${c.writable === false ? '' : `<button class="btn btn-sm" style="margin-left:8px" onclick="unlinkCaseIssue('${l.finding_id}','${jsStr(l.finding_key)}')">解除</button>`}</div>`).join('')}
      </div>` : '<div class="empty" style="padding:8px 0">尚未关联问题</div>'}
    </div></div>
    <div class="hint blue" style="display:flex;align-items:center;margin-top:14px">
      <span>${PG.caseSavedNotice ? '✓ 确认已保存。' : ''}下一步：到「修复与验证」登记修复轮次，测试复核最新一轮。</span>
      <div class="spacer"></div>
      <button class="btn btn-sm btn-pri" onclick="switchCaseTab('fix')">前往修复与验证 →</button>
    </div>`;
}
// caseFixHTML：tab2 修复与验证（修复轮次；位置与白盒问题详情对齐）
function caseFixHTML(c, typ) {
  return `<div class="hint blue">每轮修复登记「方案/结果/关联 issue、PR 链接」；测试复核最新一轮，失败必填意见，结果反哺综合状态。</div>
    ${roundsCardHTML({ demo: 'whitebox_demo', blackbox: 'blackbox_case', graybox: 'graybox_case' }[typ], c.id, c.batch_id, c.writable, c.library_id)}`;
}
// caseTimelineHTML：tab3 时间线（执行/转出关联/轮次复核事件，客户端按时间倒序合成）
function caseTimelineHTML(c, typ) {
  const ev = [];
  if (c.test_at) ev.push({ at: c.test_at, text: `测试执行：${c.test_result || ''}（${c.test_by || '—'}）${c.test_note ? ' — ' + c.test_note : ''}` });
  if (c.dev_at) ev.push({ at: c.dev_at, text: `开发执行：${c.dev_result || ''}（${c.dev_by || '—'}）${c.dev_note ? ' — ' + c.dev_note : ''}` });
  (c.linked_issues || []).forEach((l) => ev.push({ at: l.created_at, text: `${l.role === 'source' ? '转出问题' : '关联问题'}：${l.finding_key}（${l.created_by || '—'}）` }));
  (PG.rounds || []).forEach((r) => {
    if (r.created_at) ev.push({ at: r.created_at, text: `修复轮次 #${r.round_no}：${r.fix_type || '修复'}（${r.created_by || '—'}）` });
    if (r.reviewed_at) ev.push({ at: r.reviewed_at, text: `轮次 #${r.round_no} 复核：${r.review_status || ''}（${r.reviewed_by || '—'}）${r.review_note ? ' — ' + r.review_note : ''}` });
  });
  ev.sort((a, b) => (b.at || 0) - (a.at || 0));
  const items = ev.map((t) => `<div class="tl-item"><div class="dt">${fmtTime(t.at)}</div><div class="tx">${esc(t.text)}</div></div>`).join('');
  return `<div class="card"><div class="card-b"><div class="tl">${items || '<div class="empty">暂无操作记录</div>'}</div></div></div>`;
}
// 用例吸顶确认面板：测试在上、开发在下（2026-09-23 用户定），两节均可折叠/展开（details）
// 默认展开当前角色的区块、折叠另一角色区块（2026-10-14 用户定：避免干扰；admin/vendor_admin/viewer 全开）
function caseConfirmPanel(c, typ) {
  const sec = (role, title) => {
    const isDev = role === 'dev';
    const can = (isDev ? canDevRow(c.library_id) : canTestRow(c.library_id)) && c.writable !== false; // G4 行级可写
    const result = isDev ? c.dev_result : c.test_result;
    const done = result && result !== '待测试';
    const by = isDev ? c.dev_by : c.test_by;
    const at = isDev ? c.dev_at : c.test_at;
    const note = isDev ? c.dev_note : c.test_note;
    const pendText = isDev ? '待确认' : '待测试'; // M11：开发节默认文案「待确认」（存储值仍 待测试），测试节保持「待测试」
    // 默认展开：本节属于当前登录角色（dev→开发节、test→测试节），其余角色身份两节全开
    const open = (me && me.role === 'dev') === isDev || !me || (me.role !== 'dev' && me.role !== 'test');
    const head = `<summary style="cursor:pointer;padding:2px 0"><b>${title}</b> ${done ? resultTag(result) : tag('t-warn', pendText)}
      ${by ? `<span class="mono" style="font-weight:400;font-size:12px;color:var(--sub)"> ${esc(by)} · ${fmtTime(at)}</span>` : ''}</summary>`;
    let body = '';
    // 测试图片附件的 owner_type（三类用例表名映射）
    const ot = { demo: 'whitebox_demo', blackbox: 'blackbox_case', graybox: 'graybox_case' }[typ];
    const canTestW = canTestRow(c.library_id) && c.writable !== false;
    if (!can) {
      const kvRow = (k, v) => `<div class="k">${k}</div><div>${v || '<span class="mono">—</span>'}</div>`;
      body = `<div class="kv" style="margin-top:8px">
          ${kvRow('操作人', by ? `${esc(by)} · ${fmtTime(at)}` : '')}
          ${isDev ? kvRow('问题类型', esc(c.dev_ptype)) + kvRow('问题类型分析', esc(c.dev_ptype_analysis))
            + kvRow('问题影响分析', esc(c.dev_impact_analysis)) + kvRow('问题等级', esc(c.dev_severity))
            + kvRow('根因分析', esc(c.dev_root_cause)) + kvRow('修复优先级分析', esc(c.dev_priority_analysis))
            + kvRow('修复方案', esc(c.dev_fix_plan)) + kvRow('相关资料', refLinksHTML(c.dev_ref_links))
            + kvRow('确认类型', esc(c.dev_confirm_type)) : ''}
          ${kvRow(isDev ? '补充说明' : '测试现象', esc(note))}
          ${!isDev ? kvRow('测试图片', '<span id="caseTestAtts"></span>') : ''}
        </div>`;
    } else {
      const tmap = { crash: '崩溃', malfunction: '功能异常', case_found: '用例发现' };
      const curType = tmap[c.dev_ptype] || c.dev_ptype || '';
      const sevOpts = ['', 'L0', 'L1', 'L2']
        .map((o) => `<option value="${o}" ${o === (c.dev_severity || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('');
      body = `<div style="margin-top:8px">
      <div class="f-row"><label>执行结果</label>
        <select id="cc_${role}_result">${['通过', '不通过', '待测试'].map((o) => `<option value="${o}" ${o === (result || '待测试') ? 'selected' : ''}>${isDev && o === '待测试' ? '待确认' : o}</option>`).join('')}</select></div>
      ${isDev ? `<div class="f-row"><label>确认类型</label>
        <select id="cc_dev_confirm_type">${['', '库问题', '用例问题', '非问题'].map((o) => `<option value="${o}" ${o === (c.dev_confirm_type || '') ? 'selected' : ''}>${o || '待确认'}</option>`).join('')}</select></div>
      <div class="f-row"><label>问题类型</label>${ptypeSelectHTML('cc_dev_ptype', curType)}</div>
      <div class="f-row"><label>问题类型分析</label><textarea rows="3" id="cc_dev_ptype_analysis" placeholder="${PH.ptype}">${esc(c.dev_ptype_analysis || '')}</textarea></div>
      <div class="f-row"><label>问题影响分析</label><textarea rows="3" id="cc_dev_impact_analysis" placeholder="${PH.impact}">${esc(c.dev_impact_analysis || '')}</textarea></div>
      <div class="f-row"><label>问题等级</label><select id="cc_dev_sev">${sevOpts}</select></div>
      <div class="f-row"><label>根因分析</label><textarea rows="5" id="cc_dev_cause" placeholder="${PH.cause}">${esc(c.dev_root_cause || '')}</textarea></div>
      <div class="f-row"><label>修复优先级分析</label><textarea rows="3" id="cc_dev_priority_analysis" placeholder="${PH.priority}">${esc(c.dev_priority_analysis || '')}</textarea></div>
      <div class="f-row"><label>修复方案</label><textarea rows="3" id="cc_dev_fix_plan" placeholder="${PH.fixplan}">${esc(c.dev_fix_plan || '')}</textarea></div>
      <div class="f-row"><label>相关资料</label><textarea id="cc_dev_links" placeholder="${PH.links}">${esc(c.dev_ref_links || '')}</textarea></div>` : ''}
      <div class="f-row"><label>${isDev ? '补充说明' : '测试现象'}</label><textarea id="cc_${role}_note" rows="3" placeholder="${isDev ? PH.devNote : PH.testNote}">${esc(note || '')}</textarea></div>
      ${!isDev ? `<div class="f-row"><label>测试图片</label><div style="flex:1">
        <div id="caseTestAtts" style="margin-bottom:6px"><span class="mono" style="font-size:12px;color:var(--sub)">加载中…</span></div>
        ${canTestW ? `<button type="button" class="btn btn-sm" onclick="pickAttachFiles('${ot}','${c.id}','caseTestAtts',true)">+ 上传图片</button>
        <span class="mono" style="font-size:12px;color:var(--sub)"> 真机现象截图，支持多张</span>` : ''}
      </div></div>` : ''}
      <button class="btn btn-pri btn-sm" onclick="caseConfirmSave('${typ}','${role}')">${done ? '保存修改' : '保存结果'}</button></div>`;
    }
    return `<details ${open ? 'open' : ''} style="border:1px solid var(--line);border-radius:8px;padding:8px 12px;margin-bottom:10px">${head}${body}</details>`;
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
      body.confirm_type = document.getElementById('cc_dev_confirm_type').value;
    }
    await apiPut(`/api/cases/${typ}/${c.id}/${role}-confirm`, body);
    PG.caseSavedNotice = true; // 底部引导条变为「已保存 → 前往修复与验证」
    reloadKeepScroll(() => pageCase(typ, c.id)); // 重载（滚动位置保持，保存后接着转问题不用回滚）
  } catch (err) { alert(err.message); }
}

// 转问题/关联问题弹窗：二选一（关联既有问题 / 转出新问题）。
// M12：宽弹窗（modal-lg）；关联选择器限高内滚 + 关键字过滤 + 排除已关闭/非问题候选。
// M9：转出路径展开问题表单，当场编辑后一次创建（标题/描述/判定/类型/等级/根因/资料/4 分析字段/确认类型），不再先建后改。
async function openToIssue() {
  const c = PG.caseDetail;
  const tmap = { crash: '崩溃', malfunction: '功能异常', case_found: '用例发现' };
  const curType = tmap[c.dev_ptype] || c.dev_ptype || '';
  const sevOpts = ['', 'L0', 'L1', 'L2']
    .map((o) => `<option value="${o}" ${o === (c.dev_severity || '') ? 'selected' : ''}>${o || '不指定'}</option>`).join('');
  const defVerdict = canDevRow(c.library_id) ? '是问题' : '待确认';
  // M11 联动提示：开发已判「库问题」且存在不通过时，转出/关联是强信号
  const hint = (c.dev_confirm_type === '库问题' && (c.dev_result === '不通过' || c.test_result === '不通过'))
    ? `<div class="hint blue">开发已确认该用例为「库问题」且执行不通过，建议转出或关联问题。</div>` : '';
  openModal(`
    <div class="modal-h"><b>转问题 / 关联问题 — ${esc(c.case_key)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      ${hint}
      ${(c.linked_issues || []).length ? `<div class="f-row"><label>当前关联</label><div style="flex:1">
        ${(c.linked_issues || []).map((l) => `<div style="display:flex;gap:8px;align-items:center;padding:2px 0">
          <span class="link mono" onclick="closeModal();go('#/issue/${l.finding_id}')">${esc(l.finding_key)}</span>
          ${l.role === 'source' ? tag('t-pri', '转出') : tag('t-gray', '关联')}
          <button class="btn btn-sm" onclick="unlinkCaseIssueModal('${l.finding_id}','${jsStr(l.finding_key)}')">解除</button></div>`).join('')}
        <div class="mono" style="font-size:12px;color:var(--sub)">最小关联原则：一条用例的失败通常只归因一个问题，继续关联/转出前请确认确有必要；不合适的关联可点「解除」（解除后零关联的转出问题会提示可删除）</div></div></div>` : ''}
      <div class="f-row"><label><b>*</b> 方式</label>
        ${segHTML(['转出新问题', '关联既有问题'], '转出新问题').replace('class="seg"', 'class="seg" id="tiSeg"')}
      </div>
      <div class="f-row" id="tiFindRow" style="display:none"><label>选择既有问题（本批次）</label>
        <input type="hidden" id="tiFinding">
        ${pickHTML('tiFindPick', [], '', '', (id) => { document.getElementById('tiFinding').value = id; })}
        <div class="mono" style="font-size:12px;color:var(--sub);margin-top:4px">已排除「非问题/已关闭」候选；可输入编号或标题关键字过滤</div></div>
      <div id="tiNewBox">
        <div class="f-row"><label><b>*</b> 标题</label><input type="text" id="ti_title" value="${esc(c.title || c.case_key)}"></div>
        <div class="f-row"><label>描述</label><textarea id="ti_desc" rows="2">${esc(`用例 ${c.case_key} 测试不通过转出的问题。`)}</textarea></div>
        <div class="f-row"><label>判定</label>
          <select id="ti_verdict" ${canDevRow(c.library_id) ? '' : 'disabled'}>${['是问题', '非问题', '待确认'].map((o) => `<option ${o === defVerdict ? 'selected' : ''}>${o}</option>`).join('')}</select>
          ${canDevRow(c.library_id) ? '' : '<div class="mono" style="font-size:12px;color:var(--sub)">测试角色转出默认「待确认」，流入候选等开发确认</div>'}</div>
        <div class="f-row"><label>问题类型</label>${ptypeSelectHTML('ti_ptype', curType)}</div>
        <div class="f-row"><label>问题等级</label><select id="ti_sev">${sevOpts}</select></div>
        <div class="f-row"><label>根因分析</label><textarea id="ti_cause" rows="5" placeholder="${PH.cause}">${esc(c.dev_root_cause || '')}</textarea></div>
        <div class="f-row"><label>相关资料</label><textarea id="ti_links" rows="2" placeholder="${PH.links}">${esc(c.dev_ref_links || '')}</textarea></div>
        <div class="f-row"><label>类型分析</label><textarea id="ti_ptype_analysis" rows="3" placeholder="${PH.ptype}">${esc(c.dev_ptype_analysis || '')}</textarea></div>
        <div class="f-row"><label>影响分析</label><textarea id="ti_impact_analysis" rows="3" placeholder="${PH.impact}">${esc(c.dev_impact_analysis || '')}</textarea></div>
        <div class="f-row"><label>优先级分析</label><textarea id="ti_priority_analysis" rows="3" placeholder="${PH.priority}">${esc(c.dev_priority_analysis || '')}</textarea></div>
        <div class="f-row"><label>修复方案</label><textarea id="ti_fix_plan" rows="3" placeholder="${PH.fixplan}">${esc(c.dev_fix_plan || '')}</textarea></div>
        <div class="f-row"><label>确认类型</label>
          <select id="ti_confirm_type" ${canDevRow(c.library_id) ? '' : 'disabled'}>${['库问题', '用例问题', '非问题'].map((o) => `<option ${o === (c.dev_confirm_type || '库问题') ? 'selected' : ''}>${o}</option>`).join('')}</select>
          <div class="mono" style="font-size:12px;color:var(--sub)">写回用例的开发确认类型（默认「库问题」）</div></div>
      </div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitToIssue()">提交</button></div>`, 'modal-lg');
  document.getElementById('tiSeg').addEventListener('click', () => {
    setTimeout(() => {
      const relate = segVal('tiSeg') === '关联既有问题';
      document.getElementById('tiFindRow').style.display = relate ? 'block' : 'none';
      document.getElementById('tiNewBox').style.display = relate ? 'none' : 'block';
    }, 0);
  });
  try {
    const findings = await api(`/api/batches/${c.batch_id}/findings`);
    // 候选收窄：排除已关闭/非问题（dev 判非问题即关闭，终版单一口径）
    const items = findings
      .filter((f) => f.dev_verdict !== '非问题')
      .map((f) => ({ id: f.id, name: `${f.finding_key} · ${f.title}` }));
    pickSetItems('tiFindPick', items, items[0] ? items[0].id : '');
    document.getElementById('tiFinding').value = items[0] ? items[0].id : '';
  } catch (err) {
    pickSetItems('tiFindPick', [{ id: '', name: `加载失败：${err.message}` }], '');
  }
}
async function submitToIssue() {
  const c = PG.caseDetail;
  const mode = segVal('tiSeg');
  let body;
  if (mode === '关联既有问题') {
    body = { finding_id: document.getElementById('tiFinding').value };
    if (!body.finding_id) return alert('请选择要关联的问题');
    // 最小关联原则软提醒：已有关联/转出时再关联需确认（硬限制已取消，仅引导）
    const cur = c.linked_issues || [];
    if (cur.length && !confirm(`本用例已有 ${cur.length} 条关联/转出（${cur.map((l) => l.finding_key).join('、')}）。按最小关联原则，一条用例的失败通常只归因一个问题，确定还要再关联？`)) return;
  } else {
    const title = document.getElementById('ti_title').value.trim();
    if (!title) return alert('标题必填');
    // 二次转出软提示（对称 M:N 允许一转多，防手滑重复建单）
    const srcs = (c.linked_issues || []).filter((l) => l.role === 'source');
    if (srcs.length && !confirm(`本用例已转出过 ${srcs.map((l) => l.finding_key).join('、')}，确定要再转出一个新问题？`)) return;
    body = {
      title,
      description: document.getElementById('ti_desc').value.trim(),
      verdict: document.getElementById('ti_verdict').value,
      problem_type: document.getElementById('ti_ptype').value,
      severity: document.getElementById('ti_sev').value,
      root_cause: document.getElementById('ti_cause').value.trim(),
      ref_links: document.getElementById('ti_links').value.trim(),
      ptype_analysis: document.getElementById('ti_ptype_analysis').value.trim(),
      impact_analysis: document.getElementById('ti_impact_analysis').value.trim(),
      priority_analysis: document.getElementById('ti_priority_analysis').value.trim(),
      fix_plan: document.getElementById('ti_fix_plan').value.trim(),
      confirm_type: document.getElementById('ti_confirm_type').value,
    };
  }
  try {
    const r = await apiPost(`/api/cases/${PG.caseType}/${c.id}/to-issue`, body);
    closeModal();
    if (mode === '关联既有问题') {
      // 关联后留在用例页（关联卡即时更新，可继续关联/转出——对称 M:N 支持多关联，挂一个不该被拽走）
      reloadKeepScroll(() => pageCase(PG.caseType, c.id));
    } else if (r.finding_id) go(`#/issue/${r.finding_id}`); // 转出后跳到新问题详情
    else route();
  } catch (err) { alert(err.message); }
}

// unlinkCaseIssue 解除用例与问题的关联（关联卡入口）。
// 解除后该问题剩余关联为零且是转出问题（case_found）→ 当场确认是否删除该问题（2026-09-28 用户定）。
async function unlinkCaseIssue(findingId, findingKey) {
  const c = PG.caseDetail;
  if (!confirm(`解除本用例与问题 ${findingKey} 的关联？`)) return;
  try {
    const r = await apiDel(`/api/cases/${PG.caseType}/${c.id}/links/${findingId}`);
    if (r.case_found && r.remaining === 0
      && confirm(`问题 ${findingKey} 已无任何用例关联，是否删除该问题？`)) {
      await apiDel(`/api/findings/${findingId}`);
    }
    reloadKeepScroll(() => pageCase(PG.caseType, c.id));
  } catch (err) { alert(err.message); }
}
// unlinkCaseIssueModal 弹窗内解除（换绑场景：解除老问题后留在弹窗继续关联/转出）
async function unlinkCaseIssueModal(findingId, findingKey) {
  const c = PG.caseDetail;
  if (!confirm(`解除本用例与问题 ${findingKey} 的关联？`)) return;
  try {
    const r = await apiDel(`/api/cases/${PG.caseType}/${c.id}/links/${findingId}`);
    if (r.case_found && r.remaining === 0
      && confirm(`问题 ${findingKey} 已无任何用例关联，是否删除该问题？`)) {
      await apiDel(`/api/findings/${findingId}`);
    }
    PG.caseDetail = await api(`/api/cases/${PG.caseType}/${c.id}`); // 刷新关联列表后重开弹窗
    openToIssue();
  } catch (err) { alert(err.message); }
}
// deleteCaseFoundIssue 删除转出问题（问题详情入口，仅 case_found 显示；须已解除全部用例关联，否则后端拒绝）
async function deleteCaseFoundIssue(id, key) {
  if (!confirm(`删除问题 ${key}？（仅用例转出的问题可删除；须已解除全部用例关联；软删后页面不可恢复）`)) return;
  try {
    await apiDel(`/api/findings/${id}`);
    history.back();
  } catch (err) { alert(err.message); }
}

// ==================== 6. 修复组列表 #/fixgroups ====================
PG.fgFilter = PG.fgFilter || { library_id: '', lib_type: '', vendor: '', tags: [], status: [], ai: [], source: [], prst: [], q: '', author: '', batch: '', reviewer: '', sort: 'created_at', desc: true, page: 1, page_size: 50 };
// groupByLibRows 纯函数：把当页切片行按库分组拼入组头行（__n 用该库在全部筛选结果中的总数；collapsedMap 记录折叠态）。
// 输入须已调用 pageSlice，保证渲染 DOM 行数随每页条数有上界（原一次渲染全部 2282 组导致点「修复确认」卡顿）。
function groupByLibRows(items, totals, collapsedMap) {
  const byLib = new Map();
  (items || []).forEach((g) => {
    const k = g.library_name || '(未知库)';
    if (!byLib.has(k)) byLib.set(k, []);
    byLib.get(k).push(g);
  });
  const out = [];
  [...byLib.entries()].forEach(([k, arr]) => {
    const has = (o, key) => o && Object.prototype.hasOwnProperty.call(o, key);
    const collapsed = !!(has(collapsedMap, k) && collapsedMap[k]);
    const n = has(totals, k) ? totals[k] : arr.length;
    out.push({ __grp: k, __n: n, __collapsed: collapsed });
    if (!collapsed) out.push(...arr);
  });
  return out;
}
const FG_AI_OPTS = [['done', '已预审'], ['pending', '预审中'], ['failed', '预审失败'], ['none', '未预审']];
// FG_COLUMNS 修复组列定义
const FG_COLUMNS = [
  { key: 'title', label: '修复组', sortable: true, sortVal: (g) => g.title, cls: 'desc-cell', title: (g) => g.title, render: (g) => `<div class="clamp2"><span class="link" onclick="go('#/fixgroup/${g.id}')"><b>${esc(g.title)}</b></span></div><div class="mono" style="font-size:11px">${esc(g.id.slice(0, 8))}</div>` },
  { key: 'library', label: '库', sortable: true, sortVal: (g) => g.library_name, cls: 'lib-col', thStyle: 'min-width:130px', render: (g) => esc(g.library_name) },
  { key: 'vendor', label: '归属方', sortable: true, defVisible: false, sortVal: (g) => g._vendor || '', render: (g) => vendorTag(g._vendor) },
  { key: 'reviewer', label: '评审人', sortable: true, sortVal: (g) => g._reviewer || '', render: (g) => g._reviewer ? esc(g._reviewer) : '<span class="mono">—</span>' },
  { key: 'source', label: '来源', sortable: true, sortVal: (g) => g.source || 'commit', render: (g) => g.source === 'pr'
    ? (safeUrl(g.pr_url) ? `<a href="${esc(g.pr_url)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()">${tag('t-purple', 'PR #' + g.pr_number)}</a>` : tag('t-purple', 'PR'))
    : tag('t-gray', '扫描') },
  { key: 'batches', label: '覆盖分支/批次', render: (g) => g.source === 'pr'
    ? (g.pr_base_branch ? `<div class="btags tight"><span class="mono" style="word-break:break-all" title="${esc(g.pr_base_branch)}">${esc(g.pr_base_branch)}</span></div>` : '<span class="mono">—</span>')
    : ((g.batch_labels || []).length
      ? `<div class="btags tight">${(g.batch_labels || []).map((b) => `<span class="tag t-gray btag">${esc(b)}</span>`).join('')}</div>`
      : '<span class="mono">—</span>') },
  { key: 'authors', label: '作者', sortable: true, sortVal: (g) => (g.authors || []).join(','), render: (g) => (g.authors || []).map((a) => `<div class="own-row">${esc(aliasName(a))}</div>`).join('') || '<span class="mono">—</span>' },
  { key: 'commit_count', label: 'commit', sortable: true, cls: 'mono num-col', sortVal: (g) => g.source === 'pr' ? g.pr_commit_count : g.commit_count, render: (g) => String(g.source === 'pr' ? g.pr_commit_count : g.commit_count) },
  { key: 'ai', label: 'AI 预审', sortable: true, sortVal: (g) => g.ai_precheck_status || '', render: (g) => aiPrecheckTag(g.ai_precheck_status) },
  { key: 'status', label: '修复状态', sortable: true, sortVal: (g) => g.status, render: (g) => statusTag(g.status) + confirmSub(g.dev_confirmed_by, g.dev_confirmed_at) },
  { key: 'created_at', label: '聚合时间', sortable: true, sortVal: (g) => g.created_at, cls: 'mono muted', render: (g) => fmtTime(g.created_at) },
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
    PG.fgGroups = groups; PG.fgLibs = libs;
    renderFixGroups(_s);
  } catch (err) { pageError(err); }
}
// renderFixGroups 纯渲染（数据在 PG.fgGroups/PG.fgLibs，renderAdmin 同模式）：
// 表头排序/分页/筛选应用/清空都只本地重渲不 refetch；AI 并组/重排 PR 组等业务变更后仍走 pageFixGroups 重拉。
function renderFixGroups(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY; // 页内重渲保持滚动位置
  try {
    const groups = PG.fgGroups, libs = PG.fgLibs;
    const ff = PG.fgFilter;
    const lt = libTypeMap(libs);
    if (!Array.isArray(ff.source)) ff.source = [];
    if (!Array.isArray(ff.tags)) ff.tags = [];
    const libById = {}; libs.forEach((l) => { libById[l.id] = l; });
    groups.forEach((g) => { g._vendor = (libById[g.library_id] || {}).vendor_name || ''; g._reviewer = (libById[g.library_id] || {}).reviewer || ''; }); // 归属方/评审人列数据
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉（否则选项与数据筛选自相矛盾）
    if (ff.library_id && ff.lib_type && lt[ff.library_id] !== ff.lib_type) ff.library_id = '';
    // 标签选项同样随库类型收敛 + 已选标签剪枝
    const fgTagOpts = libTagOptions(typeLibs(libs, lt, ff.lib_type));
    if (Array.isArray(ff.tags)) ff.tags = ff.tags.filter((t) => fgTagOpts.includes(t));
    const list = groups.filter((g) =>
      matchVendor(libById[g.library_id] || {}, ff.vendor) &&
      libHasTag(libById[g.library_id] || {}, ff.tags) &&
      (!ff.reviewer || g._reviewer === ff.reviewer) &&
      (!ff.status.length || ff.status.includes(g.status)) &&
      (!ff.source.length || ff.source.includes(g.source || 'commit')) &&
      (!ff.prst || !ff.prst.length || ff.prst.includes(g.pr_status || '')) &&
      (!ff.ai.length || ff.ai.some((v) => v === 'none' ? !g.ai_precheck_status : g.ai_precheck_status === v)) &&
      (!ff.library_id || g.library_id === ff.library_id) &&
      (!ff.lib_type || lt[g.library_id] === ff.lib_type) &&
      (!ff.author || (g.authors || []).map((a) => a + ' ' + aliasName(a)).join(' ').toLowerCase().includes(ff.author.toLowerCase())) &&
      (!ff.batch || (g.batch_labels || []).join(' ').toLowerCase().includes(ff.batch.toLowerCase())) &&
      (!ff.q || g.title.toLowerCase().includes(ff.q.toLowerCase())));
    const sorted = applyClientSort(list, FG_COLUMNS, ff);
    // 客户端分页：只对当页切片按库分组拼组头（原把全部 2000+ 组一次渲染成数千 <tr>，DOM 布局阻塞主线程导致点「修复确认」卡）
    const libTotals = Object.create(null);
    list.forEach((g) => { const k = g.library_name || '(未知库)'; libTotals[k] = (libTotals[k] || 0) + 1; });
    PG.fgGrpCollapsed = PG.fgGrpCollapsed || {};
    const pageItems = pageSlice(sorted, ff);
    const groupedRows = groupByLibRows(pageItems, libTotals, PG.fgGrpCollapsed);
    renderIntoS(_s, `
      <div class="hint" style="display:flex;align-items:center">修复组两个来源：<b>PR 驱动</b>（目标仓白名单 PR 自动建组，同标题跨分支自动并组，merged 自动修复完成）；<b>扫描聚合</b>（存量，私仓 commit 同作者 + 72h 窗口 + 标题/文件相似）。组级一次确认，组内继承关联。
        <div class="spacer"></div>
        ${isAdmin() && groups.some((g) => g.ai_precheck_status === 'failed' || !g.ai_precheck_status) ? '<button class="btn btn-sm" onclick="retryAllPrecheck()">重试全部失败/未预审</button>' : ''}
        ${isAdmin() ? '<button class="btn btn-sm" onclick="regroupPRs()">重排 PR 组</button>' : ''}</div>
      <div class="filter-bar">
        ${fItem('库', `<input type="hidden" id="fg_lib">${pickHTML('fgLib', typeLibs(libs, lt, ff.lib_type).map((l) => ({ id: l.id, name: l.name })), ff.library_id, '全部', (id) => { document.getElementById('fg_lib').value = id; })}`)}
        ${fItem('库类型', `<select id="fg_type" style="width:auto">${libTypeOpts(ff.lib_type || '')}</select>`)}
        ${vendorFilterHTML('fg_vendor', libs, ff.vendor)}
        ${fItem('评审人', `<select id="fg_rev" style="width:auto"><option value="">全部</option>${[...new Set(libs.map((l) => l.reviewer).filter(Boolean))].sort().map((r) => `<option ${ff.reviewer === r ? 'selected' : ''}>${esc(r)}</option>`).join('')}</select>`)}
        ${fItem('标签', msHTML('fg_tags', fgTagOpts, ff.tags))}
        ${fItem('修复状态', msHTML('fg_status', ['待确认', '修复中', '修复完成'], ff.status))}
        ${fItem('AI 预审', msHTML('fg_ai', FG_AI_OPTS, ff.ai))}
        ${fItem('来源', msHTML('fg_source', [['pr', 'PR 驱动'], ['commit', '扫描']], ff.source))}
        ${fItem('PR 状态', msHTML('fg_prst', ['评审中', '已合入', '已关闭'], ff.prst || []))}
        ${fItem('作者', `<input type="text" id="fg_author" style="width:110px" value="${esc(ff.author || '')}">`)}
        ${fItem('批次分支', `<input type="text" id="fg_batch" style="width:120px" value="${esc(ff.batch || '')}">`)}
        ${fItem('关键字', `<input type="text" id="fg_q" placeholder="组标题" style="width:150px" value="${esc(ff.q || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="fgApply">筛选</button>
          <button class="btn btn-sm" id="fgClear">清空</button>
          ${isAdmin() ? '<button class="btn btn-sm" id="fgAiMerge" title="对全部未完成的 PR 组跑一轮 AI 同修复判定，判同自动并组">AI 并组</button>' : ''}
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>修复组 <span class="mono" style="font-weight:400">${list.length} / ${groups.length} 组</span></b></div>
        <div class="card-b" style="padding:0" id="fgTableBox">
        ${tableHTML('fixgroups', FG_COLUMNS, groupedRows, ff)}
        </div>
        <div id="fgPager" style="padding:4px 12px 8px">${pagerHTML(ff, sorted.length)}</div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('fgTableBox'), ff, renderFixGroups);
    bindPager(document.getElementById('fgPager'), ff, sorted.length, renderFixGroups);
    // 组头点击折叠/展开（纯重渲，不 refetch）
    document.querySelectorAll('#fgTableBox .grp-row').forEach((tr) => {
      tr.onclick = () => { const k = tr.dataset.grp; PG.fgGrpCollapsed[k] = !PG.fgGrpCollapsed[k]; renderFixGroups(); };
    });
    const apply = () => {
      ff.library_id = document.getElementById('fg_lib').value;
      ff.lib_type = document.getElementById('fg_type').value;
      ff.vendor = (document.getElementById('fg_vendor') || {}).value || '';
      ff.reviewer = (document.getElementById('fg_rev') || {}).value || '';
      ff.tags = msValue(null, 'fg_tags');
      ff.status = msValue(null, 'fg_status'); ff.ai = msValue(null, 'fg_ai'); ff.source = msValue(null, 'fg_source');
      ff.prst = msValue(null, 'fg_prst');
      ff.author = document.getElementById('fg_author').value.trim();
      ff.batch = document.getElementById('fg_batch').value.trim();
      ff.q = document.getElementById('fg_q').value.trim();
      ff.page = 1;
      renderFixGroups(); // 筛选只本地重渲，不重拉列表
    };
    document.getElementById('fgApply').onclick = apply;
    const aiMergeBtn = document.getElementById('fgAiMerge');
    if (aiMergeBtn) aiMergeBtn.onclick = async () => {
      if (!confirm('对全部未完成 PR 组跑一轮 AI 同修复判定？判同的组会自动合并（审计可查），过程约几分钟。')) return;
      try {
        await apiPost('/api/admin/ai-merge-groups');
        alert('已开始后台 AI 并组，稍后刷新查看');
      } catch (err) { alert(err.message); }
    };
    document.getElementById('fgClear').onclick = () => {
      PG.fgFilter = { library_id: '', lib_type: '', vendor: '', tags: [], status: [], ai: [], source: [], prst: [], q: '', author: '', batch: '', reviewer: '', sort: ff.sort, desc: ff.desc, page: 1, page_size: ff.page_size || 50 };
      renderFixGroups();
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
// linkTargetRoute 关联条目 → 详情页路由（修复组关联确认 chips 跳转用）。
// 用真实 <a href="#/...">：hash 进浏览器历史，详情页返回（goBack / 浏览器后退）可回到本组关联确认页。
function linkTargetRoute(targetType, targetId) {
  if (targetType === 'whitebox_finding') return '#/issue/' + targetId;
  const m = { whitebox_demo: 'demo', blackbox_case: 'blackbox', graybox_case: 'graybox' };
  return m[targetType] ? '#/case/' + m[targetType] + '/' + targetId : '#/fixgroups';
}
// fgLinkTip 关联 chip 的悬浮气泡：AI 项带置信度+理由，末尾统一带跳转提示。
// chip 与其内链接共用同一文案——链接自身 title 会遮住 chip 的 title，分开写会把 AI 气泡盖掉。
function fgLinkTip(l, aiReasons) {
  let t = '';
  if (l.source === 'ai') {
    const r = (aiReasons || {})[l.target_type + ':' + l.target_key] || '';
    t = `AI 置信度 ${l.confidence || '—'}${r ? '：' + r : ''}；`;
  }
  return t + '点击打开详情（返回可回到本页）';
}
async function pageFixGroup(id) {
  const _s = PG._seq;
  setNav('fixgroups');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const d = await api(`/api/fix-groups/${id}`);
    if (_s !== PG._seq) return; // 竞态守卫：慢响应返回时已跳到别的组，旧数据不得写 PG（候选面板会拿错库的候选）
    const g = d.group;
    PG.fg = g; PG.fgOverrides = d.commit_overrides || {};
    const [cand, libPrs, prCommits, fgLibs] = await Promise.all([
      api(`/api/libraries/${g.library_id}/link-candidates`),
      api(`/api/upstream-prs?library_id=${g.library_id}`).catch(() => []),
      // PR 组：commit 清单独走代理端点（fix_commits 无行）
      g.source === 'pr' ? api(`/api/fix-groups/${g.id}/pr-commits`).catch(() => []) : Promise.resolve(null),
      api('/api/libraries').catch(() => []),
    ]);
    if (_s !== PG._seq) return; // 同上：四路并发返回后再守一次
    // 评审人展示（列表页同源：libraries.reviewer）
    const fgReviewer = ((fgLibs || []).find((l) => l.id === g.library_id) || {}).reviewer || '';
    PG.fgPrs = (libPrs || []).filter((p) => p.fix_group_id === g.id);
    PG.fgCand = cand || {}; // 关联候选（懒渲染：首次展开面板才进 DOM）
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
    const editable = canDevRow(g.library_id) && g.writable !== false && ((g.commits || []).length > 0 || isPRGroup); // G4 行级可写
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
        <button class="btn btn-sm" onclick="goBack('#/fixgroups')">← 返回</button>
        <b style="font-size:17px">${esc(g.title)}</b>
        ${isPRGroup ? tag('t-purple', 'PR 驱动') : tag('t-gray', '扫描聚合')}${statusTag(g.status)}${aiPrecheckTag(g.ai_precheck_status)}
        <span class="mono" style="font-size:12px;color:var(--sub)">${esc(g.library_name)} · 评审人 ${fgReviewer ? esc(fgReviewer) : '—'}</span>
        ${isPRGroup && safeUrl(g.pr_url) ? `<a class="btn btn-sm" href="${esc(g.pr_url)}" target="_blank" rel="noopener noreferrer">PR #${g.pr_number} ↗</a>` : ''}
        <div class="spacer"></div>
        ${g.status === '修复完成' && canDevRow(g.library_id) && g.writable !== false ? `<button class="btn btn-sm" onclick="reopenGroup('${g.id}')">重开</button>` : ''}
        ${canDevRow(g.library_id) && g.writable !== false ? `<button class="btn btn-sm" onclick="delFixGroup('${g.id}')">删组</button>` : ''}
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
                  ${(PG.fgLinks[t] || []).map((l) => `<span class="chip ${l.source === 'ai' ? 'ai' : ''}" title="${esc(fgLinkTip(l, PG.fgAiReasons))}"><a class="link mono" style="color:inherit" href="${linkTargetRoute(l.target_type, l.target_id)}" title="${esc(fgLinkTip(l, PG.fgAiReasons))}">${esc(l.target_key)}</a>${l.target_deleted ? ' ' + tag('t-warn', '已下架') : ''}${l.source === 'ai' && l.confidence ? `<span style="opacity:.75;font-size:11px"> ${l.confidence}</span>` : ''}
                    ${editable ? `<span class="x" onclick="rmLink('${t}','${l.target_id}')">×</span>` : ''}</span>`).join('')}
                  ${editable ? `<span class="chip add" onclick="toggleMsPanel('${t}')">+ 添加关联</span>` : ''}
                </div>
                ${editable ? `<div class="ms-panel" id="msp-${t}">
                  <input class="ms-search" type="text" placeholder="搜索编号/标题" oninput="filterCand(this,'${t}')">
                  <div id="msc-${t}"></div>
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
  if (!p) return;
  // 懒渲染：首次展开时才渲候选条目（大库四类候选数千个 label 不随页面首渲进 DOM）
  if (!p.dataset.loaded) { renderCandItems(t); p.dataset.loaded = '1'; }
  p.classList.toggle('show');
  openFloats[p.classList.contains('show') ? 'add' : 'delete'](p);
}
// renderCandItems 候选面板条目填充（勾选态与 PG.fgLinks 已选集合同步）
function renderCandItems(t) {
  const box = document.getElementById('msc-' + t);
  if (box) box.innerHTML = fgCandItemsHTML(t);
}
// fgCandItemsHTML 候选条目 HTML（独立于 DOM，便于测试；checked 口径=已选集合含该 id）
function fgCandItemsHTML(t) {
  const links = PG.fgLinks[t] || [];
  return (((PG.fgCand || {})[t]) || []).map((cd) => `<label class="ms-item"><input type="checkbox" data-t="${t}" value="${cd.id}"
      ${links.some((l) => l.target_id === cd.id) ? 'checked' : ''} data-key="${esc(cd.key)}" onchange="toggleLinkEl(this)">
    <span class="k">${esc(cd.key)}</span><span class="t">${esc(cd.title || '')}</span></label>`).join('') || '<div class="empty">无候选</div>';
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
// batchLabelsText 修复组批次标签纯文本渲染（逐项 esc 后拼接，防分支名 XSS）。
function batchLabelsText(labels) {
  return (labels || []).map(esc).join(' · ');
}
// 问题侧关联修复组：列出本库修复组，点选关联（state=dev 组级 fix_link）
async function openLinkGroup(findingId, findingKey) {
  try {
    const x = PG.issue;
    const b = await api(`/api/batches/${x.batch_id}`);
    const groups = await api(`/api/fix-groups?library_id=${b.library_id}`);
    const linked = new Set((x.fix_groups || []).map((g) => g.id));
    const rows = groups.filter((g) => !linked.has(g.id)).map((g) => `
      <tr><td><b>${esc(g.title)}</b><div class="mono" style="font-size:11px">${batchLabelsText(g.batch_labels)}</div></td>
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
    reloadKeepScroll(() => pageIssue(findingId));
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
    reloadKeepScroll(() => pageIssue(findingId));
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
    // 与初始渲染同口径：AI 置信度/理由 tooltip、已下架标记，重绘不丢信息
    if (l.source === 'ai') {
      const reason = PG.fgAiReasons[l.target_type + ':' + l.target_key];
      s.title = `AI 置信度 ${l.confidence || '—'}${reason ? '：' + reason : ''}`;
    }
    s.innerHTML = `${esc(l.target_key)}${l.target_deleted ? ' ' + tag('t-warn', '已下架') : ''}${l.source === 'ai' && l.confidence ? `<span style="opacity:.75;font-size:11px"> ${l.confidence}</span>` : ''} <span class="x">×</span>`;
    s.querySelector('.x').onclick = () => rmLink(t, l.target_id);
    wrap.insertBefore(s, add);
  });
}
// filterCand：添加关联面板的文字过滤（编号/标题模糊匹配）；150ms 防抖，避免大面板每键全量翻 display
let _filterCandTimer = null;
function filterCand(input, t) {
  clearTimeout(_filterCandTimer);
  _filterCandTimer = setTimeout(() => filterCandNow(input, t), 150);
}
function filterCandNow(input, t) {
  if (!input.isConnected) return; // 面板已随重渲销毁，丢弃过期回调
  const q = input.value.trim().toLowerCase();
  const panel = document.getElementById('msp-' + t);
  if (!panel) return;
  panel.querySelectorAll('.ms-item').forEach((el) => {
    el.style.display = !q || el.textContent.toLowerCase().includes(q) ? '' : 'none';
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
PG.afFilter = PG.afFilter || { library_id: '', lib_type: '', vendor: '', tags: [], derived: [], severity: [], verdict: [], ptype: [], source: '', owner: '', q: '', confirmed_by: '', confirmed: 'yes', from: '', to: '', page: 1, page_size: 50, sort: 'updated_at', desc: true };
// AF_COLUMNS 列定义（key 与后端排序白名单 findingSorts 对应才标 sortable）
const AF_COLUMNS = [
  { key: 'finding_key', label: '编号', sortable: true, cls: 'mono', thStyle: 'white-space:nowrap;min-width:150px', render: (x) => `<span class="link mono" onclick="go('#/issue/${x.id}')"><b>${esc(x.finding_key)}</b></span>` },
  { key: 'title', label: '标题', sortable: true, cls: 'desc-cell', title: (x) => x.title, render: (x) => `<div class="clamp2"><b>${esc(x.title)}</b></div>` },
  { key: 'library', label: '库 / 分支', sortable: true, thStyle: 'min-width:210px', render: (x) => `<span style="font-size:12px;font-weight:600;white-space:nowrap">${esc(x.library_name || '')}</span><div style="font-size:11px">${x.framework_version ? `<span class="tag t-gray" style="font-size:10px">${esc(x.framework_version)}</span> ` : ''}<span class="mono btag" style="color:var(--sub)" title="${esc(x.branch_name || '')}">${esc(x.branch_name || '')}</span></div>` },
  { key: 'vendor', label: '归属方', defVisible: false, render: (x) => vendorTag((PG._afVendor || {})[x.library_id]) },
  { key: 'problem_type', label: '扫描类型', render: (x) => problemTypeTag(x.problem_type) },
  { key: 'severity', label: '等级', sortable: true, render: (x) => x.dev_severity ? severityTag(x.dev_severity) : '' },
  { key: 'owners', label: '负责人', render: (x) => ownerCell(x.dev_owner, x.test_owner) },
  { key: 'dev_verdict', label: '开发确认', sortable: true, render: (x) => verdictTag(x.dev_verdict) },
  { key: 'dev_ptype', label: '判定类型', render: (x) => devTypeText(x) },
  { key: 'dev_by', label: '确认人', render: (x) => confirmerText(x.dev_confirmed_by) },
  { key: 'dev_at', label: '确认时间', render: (x) => timeCell(x.dev_confirmed_at) },
  { key: 'derived_status', label: '综合状态', render: (x) => statusTag(x.derived_status) + (x.needs_review ? ' ' + tag('t-warn', '需复核') : '') },
  { key: 'updated_at', label: '更新时间', sortable: true, cls: 'mono muted', render: (x) => fmtTime(x.updated_at) },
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
  p.set('library_id', f.library_id); p.set('lib_type', f.lib_type || ''); p.set('tags', (f.tags || []).join(','));
  p.set('vendor', f.vendor || ''); // 归属方：'' / '_ours' / 供应商 ID
  p.set('derived_status', (f.derived || []).join(',')); p.set('severity', (f.severity || []).join(','));
  p.set('verdict', (f.verdict || []).join(','));
  p.set('problem_type', (f.ptype || []).join(',')); p.set('source', f.source || '');
  p.set('owner', f.owner || ''); p.set('q', f.q || ''); p.set('confirmed_by', f.confirmed_by || '');
  p.set('confirmed', f.confirmed || '');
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
    const [d, libs, meta, ptypes] = await Promise.all([
      api(`/api/findings?${afQS(f)}`), api('/api/libraries'), api('/api/meta/filters'), api('/api/meta/problem-types'),
    ]);
    const lt = libTypeMap(libs);
    PG._afVendor = {}; libs.forEach((l) => { PG._afVendor[l.id] = l.vendor_name || ''; }); // 归属方列数据
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉
    if (f.library_id && f.lib_type && lt[f.library_id] !== f.lib_type) f.library_id = '';
    // 标签选项同样随库类型收敛 + 已选标签剪枝
    const afTagOpts = libTagOptions(typeLibs(libs, lt, f.lib_type));
    f.tags = (f.tags || []).filter((t) => afTagOpts.includes(t));
    renderIntoS(_s, `
      <div class="filter-bar">
        ${fItem('口径', `<select id="af_confirmed" style="width:auto">${[['yes', '确认问题'], ['candidate', '候选'], ['', '全部']].map(([v, t]) => `<option value="${v}" ${(f.confirmed || '') === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`)}
        ${fItem('库', `<input type="hidden" id="af_lib">${pickHTML('afLib', typeLibs(libs, lt, f.lib_type).map((l) => ({ id: l.id, name: l.name })), f.library_id, '全部', (id) => { document.getElementById('af_lib').value = id; })}`)}
        ${fItem('库类型', `<select id="af_type" style="width:auto">${libTypeOpts(f.lib_type || '')}</select>`)}
        ${!isVendor() ? fItem('归属方', `<select id="af_vendor" style="width:auto"><option value="">全部</option><option value="_ours" ${f.vendor === '_ours' ? 'selected' : ''}>平台方</option>${[...new Map(libs.filter((l) => l.vendor_id).map((l) => [l.vendor_id, l.vendor_name]))].map(([id, nm]) => `<option value="${id}" ${f.vendor === id ? 'selected' : ''}>${esc(nm)}</option>`).join('')}</select>`) : ''}
        ${fItem('标签', msHTML('af_tags', afTagOpts, f.tags || []))}
        ${fItem('综合状态', msHTML('af_derived', [...(meta.derived_statuses || []), '需复核'], f.derived))}
        ${fItem('等级', msHTML('af_sev', meta.severities || [], f.severity))}
        ${fItem('问题类型', msHTML('af_ptype', ptypes || [], f.ptype || []))}
        ${fItem('来源', `<select id="af_source" style="width:auto">${[['', '全部'], ['scan', '扫描发现'], ['case_found', '用例转出']].map(([v, t]) => `<option value="${v}" ${(f.source || '') === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`)}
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
          <span class="mono" style="font-size:12px;color:var(--sub);align-self:center">口径默认只显示确认问题，候选/全部走「口径」下拉</span>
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
      f.confirmed = document.getElementById('af_confirmed').value;
      f.library_id = document.getElementById('af_lib').value;
      f.lib_type = document.getElementById('af_type').value;
      f.vendor = (document.getElementById('af_vendor') || {}).value || '';
      f.tags = msValue(null, 'af_tags');
      f.derived = msValue(null, 'af_derived'); f.severity = msValue(null, 'af_sev'); f.verdict = msValue(null, 'af_verdict');
      f.ptype = msValue(null, 'af_ptype'); f.source = document.getElementById('af_source').value;
      f.owner = document.getElementById('af_owner').value.trim();
      f.confirmed_by = document.getElementById('af_cby').value.trim();
      f.q = document.getElementById('af_q').value.trim();
      f.from = document.getElementById('af_from').value; f.to = document.getElementById('af_to').value;
      f.page = 1; pageAllFindings();
    };
    document.getElementById('afApply').onclick = apply;
    document.getElementById('afClear').onclick = () => {
      PG.afFilter = { library_id: '', lib_type: '', vendor: '', tags: [], derived: [], severity: [], verdict: [], ptype: [], source: '', owner: '', q: '', confirmed_by: '', confirmed: 'yes', from: '', to: '', page: 1, page_size: f.page_size, sort: 'updated_at', desc: true };
      pageAllFindings();
    };
    document.getElementById('afExport').onclick = () => { location.href = '/api/export/whitebox.xlsx?' + afQS(f); };
    bindEnter(['af_owner', 'af_cby', 'af_q'], apply);
  } catch (err) { pageError(err); }
}

// ==================== 8. 验证测试集 #/testsuites ====================
PG.tsBatch = PG.tsBatch || '';
async function allBatches(libID) {
  // 默认取全部批次；单库同步轮询只取当前库，避免反复传输全量批次。
  return await api(libID ? '/api/libraries/' + encodeURIComponent(libID) + '/batches' : '/api/batches');
}
// TS_COLUMNS 验证测试集用例列定义（行内编辑器 colspan 取可见列数）
const TS_COLUMNS = [
  { key: 'case_key', label: '用例', sortable: true, sortVal: (c) => c.case_key, cls: 'mono', render: (c) => esc(c.case_key) },
  { key: 'title', label: '标题', cls: 'desc-cell', render: (c) => {
      let steps = [], expected = '';
      try { const raw = JSON.parse(c.raw || '{}'); steps = raw.steps || []; expected = raw.expected_result || ''; } catch {}
      return `<div class="clamp2">${esc(c.title)}</div>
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
  { key: 'dev', label: '开发自验', render: (c) => ccSuiteCell(c, 'dev') },
  { key: 'dev_by', label: '自验操作人', render: (c) => confirmerText(c.dev_by) },
  { key: 'dev_at', label: '自验时间', render: (c) => timeCell(c.dev_at) },
  { key: 'test', label: '测试验证', render: (c) => ccSuiteCell(c, 'test') },
  { key: 'test_by', label: '验证操作人', render: (c) => confirmerText(c.test_by) },
  { key: 'test_at', label: '验证时间', render: (c) => timeCell(c.test_at) },
  { key: 'note', label: '备注', cls: 'mono', render: (c) => esc(c.test_note || c.dev_note || '—') },
];
LISTCOLS.tsuites = { label: '验证测试集', columns: TS_COLUMNS };
PG.tsFilter = PG.tsFilter || { result: [], q: '', sort: '', desc: false };
async function pageTestSuites() {
  const _s = PG._seq;
  setNav('testsuites'); setCrumb('验证测试集');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [batches, counts, tsLibs] = await Promise.all([
      allBatches(),
      api('/api/test-suites/counts').catch(() => ({})), // 各批次测试集条数（批量接口，一次请求）
      api('/api/libraries'), // 归属方筛选用（库 id → 归属）
    ]);
    PG.tsBatches = batches; PG.tsCounts = counts; PG.tsLibs = tsLibs;
    const tsLibById = {}; tsLibs.forEach((l) => { tsLibById[l.id] = l; });
    PG.tsType = PG.tsType ?? '';
    PG.tsVendor = PG.tsVendor ?? '';
    const viewBatches = batches.filter((b) => (!PG.tsType || b.library_type === PG.tsType) && (!PG.tsLibId || b.library_id === PG.tsLibId) && matchVendor(tsLibById[b.library_id] || {}, PG.tsVendor));
    PG.tsViewBatches = viewBatches;
    if (!PG.tsBatch || !viewBatches.some((b) => b.id === PG.tsBatch)) {
      const withData = viewBatches.find((b) => counts[b.id] > 0);
      PG.tsBatch = withData ? withData.id : (viewBatches[0] && viewBatches[0].id);
    }
    const [suites, tsBatchInfo] = await Promise.all([
      PG.tsBatch ? api(`/api/batches/${PG.tsBatch}/test-suites`) : Promise.resolve([]),
      PG.tsBatch ? api(`/api/batches/${PG.tsBatch}`).catch(() => null) : Promise.resolve(null),
    ]);
    PG.tsLib = tsBatchInfo ? tsBatchInfo.library_id : '';
    PG.tsSuites = suites;
    PG.suiteCases = suites.flatMap((s) => s.cases || []);
    renderTestSuites(_s);
  } catch (err) { pageError(err); }
}
// renderTestSuites 纯渲染（数据在 PG.tsBatches/tsSuites 等，renderAdmin 同模式）：
// 表头排序只重渲不 refetch；筛选应用/清空/批次与库切换仍走 pageTestSuites 重拉（口径未变）。
function renderTestSuites(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY; // 页内重渲保持滚动位置
  try {
    const batches = PG.tsBatches, counts = PG.tsCounts, tsLibs = PG.tsLibs;
    const viewBatches = PG.tsViewBatches, suites = PG.tsSuites;
    const tf = PG.tsFilter;
    if (!Array.isArray(tf.result)) tf.result = tf.result ? [tf.result] : []; // 兼容旧单值
    if (!Array.isArray(tf.devResult)) tf.devResult = tf.devResult ? [tf.devResult] : [];
    const filtering = !!(tf.result.length || tf.devResult.length || tf.q);
    const matchCase = (c) => {
      if (tf.result.length && !tf.result.includes(c.test_result || '待测试') && !tf.result.includes(c.dev_result || '待测试')) return false;
      if (tf.devResult.length && !tf.devResult.includes(c.dev_result || '待测试')) return false; // 开发验证单列（与验证结果 AND）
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
        ${fItem('库', pickHTML('tsLib', [...new Map(batches.map((b) => [b.library_id, b.library_name])).entries()]
          .filter(([, nm]) => nm).map(([id, nm]) => ({ id, name: nm })), PG.tsLibId || '', '全部', (id) => { PG.tsLibId = id; PG.tsBatch = ''; pageTestSuites(); }))}
        ${fItem('库类型', `<select id="ts_type" style="width:auto">${libTypeOpts(PG.tsType)}</select>`)}
        ${vendorFilterHTML('ts_vendor', tsLibs, PG.tsVendor)}
        ${fItem('验证结果', msHTML('ts_result', ['通过', '不通过', '待测试'], tf.result))}
        ${fItem('开发验证', msHTML('ts_devresult', ['通过', '不通过', '待测试'], tf.devResult))}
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
    document.querySelectorAll('#content .card-b').forEach((b2) => bindSort(b2, tf, renderTestSuites));
    const apply = () => {
      PG.tsType = document.getElementById('ts_type').value;
      PG.tsVendor = (document.getElementById('ts_vendor') || {}).value || '';
      tf.result = msValue(null, 'ts_result');
      tf.devResult = msValue(null, 'ts_devresult');
      tf.q = document.getElementById('tsSearch').value.trim();
      pageTestSuites();
    };
    document.getElementById('tsApply').onclick = apply;
    document.getElementById('tsClear').onclick = () => { PG.tsType = ''; PG.tsVendor = ''; PG.tsLibId = ''; PG.tsFilter = { result: [], devResult: [], q: '', sort: tf.sort, desc: tf.desc }; pageTestSuites(); };
    bindEnter(['tsSearch'], apply);
    document.getElementById('ts_type').onchange = apply;
  } catch (err) { pageError(err); }
}

// ==================== 9. 目标库 PR #/prs ====================
PG.prFilter = PG.prFilter || { library_id: '', lib_type: '', vendor: '', tags: [], status: ['评审中'], result: [], branch: '', q: '', reviewer: '', sort: 'submitted_at', desc: true };
// PR_COLUMNS 目标库 PR 列定义
const PR_COLUMNS = [
  { key: 'title', label: 'PR', sortable: true, thStyle: 'min-width:306px', sortVal: (p) => p.pr_title || p.pr_url, cls: 'desc-cell', title: (p) => p.pr_title || p.pr_url, render: (p) => `<div class="clamp2"><b>${esc(p.pr_title || p.pr_url)}</b></div><div class="mono" style="font-size:11px;word-break:break-all">${safeUrl(p.pr_url) ? `<a href="${esc(p.pr_url)}" target="_blank" rel="noopener noreferrer" onclick="event.stopPropagation()">${esc(p.pr_url.replace(/^https?:\/\//, ''))}</a>` : esc(p.pr_url)}</div>` },
  { key: 'author', label: '作者', sortable: true, sortVal: (p) => p.pr_author || '', render: (p) => prAuthorCell(p.pr_author) },
  { key: 'library', label: '库 / 目标分支', sortable: true, thStyle: 'width:155px', sortVal: (p) => p.library_name, cls: 'lib-col', render: (p) => `<span class="lib-flt" onclick="event.stopPropagation();prFilterLib('${p.library_id}')">${esc(p.library_name)}</span><div class="mono" style="font-size:11px">${esc(p.target_branch || '')}</div>` },
  { key: 'vendor', label: '归属方', sortable: true, defVisible: false, sortVal: (p) => p._vendor || '', render: (p) => vendorTag(p._vendor) },
  { key: 'reviewer', label: '评审人', sortable: true, sortVal: (p) => p._reviewer || '', render: (p) => p._reviewer ? esc(p._reviewer) : '<span class="mono">—</span>' },
  { key: 'group', label: '关联修复组', cls: 'desc-cell', thStyle: 'min-width:220px', render: (p) => p.fix_group_id
    ? `<div style="max-width:280px;word-break:break-all;overflow-wrap:anywhere"><span class="link" onclick="event.stopPropagation();go('#/fixgroup/${p.fix_group_id}')">${esc(p.fix_group_title || p.fix_group_id.slice(0, 8))}</span></div>` : '<span class="mono">—</span>' },
  { key: 'status', label: '状态', sortable: true, sortVal: (p) => p.status, render: (p) => prStatusTag(p.status) },
  { key: 'upstream', label: '原库测试', render: (p) => upstreamResultTag(p.upstream_test_result) + (p.upstream_test_note ? `<div class="mono" style="font-size:12px;color:var(--sub);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:84px;cursor:pointer" title="点击查看完整备注" onclick="event.stopPropagation();showNoteBubble(this,'${jsStr(p.upstream_test_note)}')">${esc(p.upstream_test_note)}</div>` : '') + confirmSub(p.updated_by, p.upstream_test_at) },
  { key: 'submitted_at', label: '录入', sortable: true, sortVal: (p) => p.submitted_at, cls: 'mono muted', render: (p) => fmtTime(p.submitted_at) + (p.submitted_by ? `<div style="font-size:11px">${esc(p.submitted_by)}</div>` : '') },
  { key: '_act', label: '', always: true, render: (p) => `${p.writable !== false ? `<button class="btn btn-sm" onclick="event.stopPropagation();openPRUpdate('${p.id}')">更新</button>` : ''}
    ${canDevRow(p.library_id) && p.writable !== false ? `<button class="btn btn-sm" onclick="event.stopPropagation();delPR('${p.id}')">删</button>` : ''}` },
];
LISTCOLS.prs = { label: '目标库 PR', columns: PR_COLUMNS.filter((c) => c.key !== '_act') };
// prAuthorCell 作者格：别名「姓名（login）」拆两行（长 login 不断溢出），无括号单行+断词
function prAuthorCell(author) {
  const a = aliasName(author);
  const m = a.match(/^(.*)（(.*)）$/);
  return m ? `<div>${esc(m[1])}</div><div class="mono" style="font-size:11px;color:var(--sub);word-break:break-all">（${esc(m[2])}）</div>` : `<div style="word-break:break-all">${esc(a)}</div>`;
}
// prFilterLib 点库名一键按此库筛选（列表页库列悬停有气泡提示）
function prFilterLib(id) {
  PG.prFilter.library_id = id;
  pagePRs();
}
// prQueryFilter hash 查询 → PR 筛选（待办 R1 跳转：库+评审人=我+状态评审中）。
// 待办跳转是完整口径：先清掉旧筛选（保留 sort/desc），避免残留的评审人/关键字等把目标 PR 滤没。
function prQueryFilter(qs, pf, username) {
  const qp = new URLSearchParams(qs || '');
  Object.assign(pf, { library_id: '', lib_type: '', vendor: '', tags: [], status: [], result: [], branch: '', q: '', reviewer: '' });
  if (qp.get('lib')) pf.library_id = qp.get('lib');
  if (qp.get('rev') === 'me') pf.reviewer = username;
  if (qp.get('st')) pf.status = [qp.get('st')];
  return pf;
}
async function pagePRs() {
  const _s = PG._seq;
  setNav('prs'); setCrumb('目标库 PR');
  if (PG.prQuery) { prQueryFilter(PG.prQuery, PG.prFilter, me.username); PG.prQuery = ''; } // 一次性应用（待办跳转）
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [prs, libs] = await Promise.all([api('/api/upstream-prs'), api('/api/libraries')]);
    PG.prs = prs; PG.prLibs = libs;
    renderPRs(_s);
  } catch (err) { pageError(err); }
}
// renderPRs 纯渲染（数据在 PG.prs/PG.prLibs，renderAdmin 同模式）：
// 表头排序与组折叠只重渲不 refetch；筛选应用/清空/待我评审/库名快捷筛选仍走 pagePRs 重拉（口径未变）。
function renderPRs(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY; // 页内重渲保持滚动位置
  try {
    const prs = PG.prs, libs = PG.prLibs;
    const pf = PG.prFilter;
    if (!Array.isArray(pf.tags)) pf.tags = [];
    const lt = libTypeMap(libs);
    const libById = {}; libs.forEach((l) => { libById[l.id] = l; });
    prs.forEach((p) => { p._vendor = (libById[p.library_id] || {}).vendor_name || ''; p._reviewer = (libById[p.library_id] || {}).reviewer || ''; }); // 归属方/评审人列数据
    // 「库」选择器随库类型收敛；已选库不在类型内时清掉
    if (pf.library_id && pf.lib_type && lt[pf.library_id] !== pf.lib_type) pf.library_id = '';
    // 标签选项同样随库类型收敛 + 已选标签剪枝
    const prTagOpts = libTagOptions(typeLibs(libs, lt, pf.lib_type));
    if (Array.isArray(pf.tags)) pf.tags = pf.tags.filter((t) => prTagOpts.includes(t));
    const filtered = prs.filter((p) =>
      matchVendor(libById[p.library_id] || {}, pf.vendor) &&
      libHasTag(libById[p.library_id] || {}, pf.tags) &&
      (!pf.reviewer || p._reviewer === pf.reviewer) &&
      (!pf.library_id || p.library_id === pf.library_id) &&
      (!pf.lib_type || lt[p.library_id] === pf.lib_type) &&
      (!pf.status.length || pf.status.includes(p.status)) &&
      (!pf.result.length || pf.result.includes(p.upstream_test_result || '待定')) &&
      (!pf.branch || (p.target_branch || '').toLowerCase().includes(pf.branch.toLowerCase())) &&
      (!pf.q || (p.pr_title + p.pr_url + (p.pr_author || '') + ' ' + aliasName(p.pr_author)).toLowerCase().includes(pf.q.toLowerCase())));
    const sorted = applyClientSort(filtered, PR_COLUMNS, pf);
    // 按库分组排列：组间按「组内最新 PR 录入时间」降序（新提 PR 的库在上，活动最早的库沉底），组内沿用当前排序；
    // 组头可点击折叠（折叠态存 PG.prGrpCollapsed，会话内有效）；组间插分隔行（tableHTML 识别 __grp 渲染分组头）
    PG.prGrpCollapsed = PG.prGrpCollapsed || {};
    const byLib = new Map();
    sorted.forEach((p) => {
      const k = p.library_name || '(未知库)';
      if (!byLib.has(k)) byLib.set(k, []);
      byLib.get(k).push(p);
    });
    const groups = [...byLib.entries()].map(([k, g]) => ({
      k, g, latest: Math.max(0, ...g.map((p) => p.submitted_at || 0)),
    }));
    groups.sort((a, b) => b.latest - a.latest || a.k.localeCompare(b.k, 'zh'));
    const groupedRows = [];
    groups.forEach(({ k, g }) => {
      const collapsed = !!PG.prGrpCollapsed[k];
      groupedRows.push({ __grp: k, __n: g.length, __collapsed: collapsed });
      if (!collapsed) groupedRows.push(...g);
    });
    // 待我评审：评审人=我 且 状态=评审中（按钮一键进入该口径）
    const myPending = prs.filter((p) => p._reviewer === me.username && p.status === '评审中').length;
    const myActive = pf.reviewer === me.username && pf.status.length === 1 && pf.status[0] === '评审中';
    renderIntoS(_s, `
      <div class="filter-bar">
        ${fItem('库', `<input type="hidden" id="pr_lib_f">${pickHTML('prLib', typeLibs(libs, lt, pf.lib_type).map((l) => ({ id: l.id, name: l.name })), pf.library_id, '全部', (id) => { document.getElementById('pr_lib_f').value = id; })}`)}
        ${fItem('库类型', `<select id="pr_type" style="width:auto">${libTypeOpts(pf.lib_type || '')}</select>`)}
        ${vendorFilterHTML('pr_vendor', libs, pf.vendor)}
        ${fItem('评审人', `<select id="pr_rev" style="width:auto"><option value="">全部</option>${[...new Set(libs.map((l) => l.reviewer).filter(Boolean))].sort().map((r) => `<option ${pf.reviewer === r ? 'selected' : ''}>${esc(r)}</option>`).join('')}</select>`)}
        ${fItem('标签', msHTML('pr_tags', prTagOpts, pf.tags))}
        ${fItem('状态', msHTML('pr_status', ['评审中', '已合入', '已关闭'], pf.status))}
        ${fItem('原库测试', msHTML('pr_result', ['待定', '通过', '不通过', '无结果'], pf.result))}
        ${fItem('目标分支', `<input type="text" id="pr_branch" style="width:110px" value="${esc(pf.branch || '')}">`)}
        ${fItem('关键字', `<input type="text" id="pr_q" placeholder="标题/链接/作者" style="width:170px" value="${esc(pf.q || '')}">`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="prApply">筛选</button>
          <button class="btn btn-sm" id="prClear">清空</button>
          <button class="btn btn-sm ${myActive ? 'btn-pri' : ''}" id="prMyReview" title="一键筛选：评审人=我 + 状态=评审中">待我评审 <b>${myPending}</b></button>
          ${canDev() ? '<button class="btn btn-sm" onclick="openAddPR()">+ 录入 PR</button>' : ''}
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>目标库 PR（人工录入 + 白名单自动拉取）<span class="mono" style="font-weight:400"> ${filtered.length} / ${prs.length} 条</span></b></div>
        <div class="card-b" style="padding:0" id="prTableBox">
        ${tableHTML('prs', PR_COLUMNS, groupedRows, pf)}
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">原库测试「不通过」时关联修复组自动重开为修复中；PR 被原库拒绝（未合入关闭）时，请开发在修复组手动「重开」。</div>
        </div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('prTableBox'), pf, renderPRs);
    // 组头点击折叠/展开（纯重渲，不重拉数据不跳滚动）
    document.querySelectorAll('#prTableBox .grp-row').forEach((tr) => {
      tr.onclick = () => { const k = tr.dataset.grp; PG.prGrpCollapsed[k] = !PG.prGrpCollapsed[k]; renderPRs(); };
    });
    const apply = () => {
      pf.library_id = document.getElementById('pr_lib_f').value;
      pf.lib_type = document.getElementById('pr_type').value;
      pf.vendor = (document.getElementById('pr_vendor') || {}).value || '';
      pf.reviewer = (document.getElementById('pr_rev') || {}).value || '';
      pf.tags = msValue(null, 'pr_tags');
      pf.status = msValue(null, 'pr_status'); pf.result = msValue(null, 'pr_result');
      pf.branch = document.getElementById('pr_branch').value.trim();
      pf.q = document.getElementById('pr_q').value.trim();
      pagePRs();
    };
    document.getElementById('prApply').onclick = apply;
    document.getElementById('prMyReview').onclick = () => {
      pf.reviewer = me.username; pf.status = ['评审中'];
      pagePRs();
    };
    document.getElementById('prClear').onclick = () => {
      PG.prFilter = { library_id: '', lib_type: '', vendor: '', tags: [], status: [], result: [], branch: '', q: '', reviewer: '', sort: pf.sort, desc: pf.desc };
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
      <div class="f-row"><label><b>*</b> PR 链接</label><input type="text" id="pr_url" placeholder="https://gitcode.com/example-scan/.../pulls/24"></div>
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
    refreshNavBadge(true);
    reloadKeepScroll(() => pagePRs());
  } catch (err) { alert(err.message); }
}
// 更新 PR：状态（dev/admin）+ 原库测试结果与说明（三角色）+ 关联修复组（dev/admin，可补挂/改挂）
// G4 行级可写：writable=false 的行进不来（列表不给出更新按钮）；dev 字段再叠加 canDev
async function openPRUpdate(id) {
  const p = PG.prs.find((x) => x.id === id);
  if (!p || p.writable === false) return;
  const canDevFields = canDevRow(p.library_id) && p.writable !== false;
  let groupItems = null;
  if (canDevFields) {
    try {
      const groups = await api(`/api/fix-groups?library_id=${p.library_id}`);
      groupItems = groups.map((g) => ({ id: g.id, name: `${g.title}（${g.status}）` }));
    } catch { groupItems = []; }
  }
  openModal(`
    <div class="modal-h"><b>更新 PR — ${esc(p.pr_title || p.pr_url)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      ${canDevFields ? `<div class="f-row"><label>状态（dev/admin）</label>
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
  if (!confirm('删除这条 PR 记录？（仅删平台记录，不影响 GitCode 上的 PR；若所属修复组无其他 PR：未确认的组会一并删除、已确认的组回退修复中）')) return;
  try {
    const r = await apiDel(`/api/upstream-prs/${id}`);
    refreshNavBadge(true);
    if (r.group_action) alert(`已删除。联动：${r.group_action}`);
    reloadKeepScroll(() => pagePRs());
  } catch (err) { alert(err.message); }
}
async function submitPRUpdate(id) {
  const body = {
    upstream_test_result: document.getElementById('pu_result').value,
    upstream_test_note: document.getElementById('pu_note').value,
  };
  // pu_status 仅 canDevFields（含双责任人豁免）时渲染，元素存在即按开发口径提交
  if (document.getElementById('pu_status')) {
    body.status = document.getElementById('pu_status').value;
    body.fix_group_id = document.getElementById('pu_group').value;
  }
  try {
    await apiPut(`/api/upstream-prs/${id}`, body);
    closeModal();
    refreshNavBadge(true);
    reloadKeepScroll(() => pagePRs());
  } catch (err) { alert(err.message); }
}

// ==================== 9c. 项目验收 #/acceptance 与 #/acceptance/{libId} ====================
// 库验收（todo/20261104-acceptance.md，2026-11-05 改版）：
// 主列表=库为行（问题聚合为 计数/未闭环 列，渐进披露），库名 .link 钻取库验收详情管理问题；
// 详情页=左侧问题表 + 右侧吸顶库信息/操作面板（同问题详情页两栏模式）。
// 编辑门 canAccEdit()（admin/我方 test）；供应商 dev/test 只读可见（拍板 #19：无编辑/指派按钮，写仍后端 403）。
// accLibActive 库是否有验收活动（纯函数）：有验收状态记录（≠未验收）或已有验收问题；
// 用于「默认批次未确认」提示只对动过的库显示（不再作主列表显示门，拍板 #16 废弃）。
function accLibActive(l) {
  return (l.acc_status && l.acc_status !== '未验收') || (l.issues || []).length > 0;
}
// accDefaultFilter 验收页默认筛选（纯函数，node:test 覆盖，拍板 #16）：首次进入默认勾选标签「第一批」，
// 相当于带着该筛选进来；用户改筛选/清空即看全量。主列表直接按筛选展示库清单，无额外显示门。
function accDefaultFilter() {
  return { lib_type: '', tags: ['第一批'], dev: '', accby: '', status: [], closed: '', verdict: '', q: '', sort: '', desc: false, page: 1 };
}
// accLibFilterMatch 库行筛选（纯函数，node:test 覆盖）：与导出后端同口径；测试验收人使用 acc_by 统一口径。
function accLibFilterMatch(l, pf) {
  const q = (pf.q || '').toLowerCase();
  const closedWant = pf.closed === 'open' ? 0 : pf.closed === 'closed' ? 1 : -1;
  if (pf.lib_type && (l.project_type || '') !== pf.lib_type) return false;
  if (pf.tags.length) {
    const own = (l.tags || '').split(',').map((t) => t.trim());
    if (!pf.tags.some((t) => own.includes(t))) return false;
  }
  if (pf.dev && (l.dev_owner || '').trim() !== pf.dev) return false;
  if (pf.accby && (l.acc_by || '').trim() !== pf.accby) return false;
  if (pf.status.length && !pf.status.includes(l.acc_status || '未验收')) return false;
  if (closedWant >= 0 && !(l.issues || []).some((i) => (i.closed ? 1 : 0) === closedWant)) return false;
  if (pf.verdict && !(l.issues || []).some((i) => (i.verdict || '是问题') === pf.verdict)) return false;
  if (q && !(l.name || '').toLowerCase().includes(q) && !(l.issues || []).some((i) => (i.description || '').toLowerCase().includes(q))) return false;
  return true;
}
const ACC_STATUSES = ['未验收', '通过', '不通过'];
// accStatusTag 验收状态角标（通过=绿/不通过=红/未验收=灰）。
function accStatusTag(s) {
  return tag({ '通过': 't-ok', '不通过': 't-bad' }[s] || 't-gray', s || '未验收');
}
// accLibIssueStat 库问题聚合（纯函数，node:test 覆盖）：只统计“是问题”，非问题不计入总数/未闭环。
function accLibIssueStat(l) {
  const iss = (l.issues || []).filter((i) => (i.verdict || '是问题') === '是问题');
  let open = 0;
  iss.forEach((i) => { if (!i.closed) open++; });
  return { total: iss.length, open };
}
// accLibLatestAt 库行统一「更新时间」（纯函数，node:test 覆盖）：库字段修改 ∨ 验收状态修改 ∨ 问题增删改，取最新；无变化返回 0。
function accLibLatestAt(l) {
  let at = Math.max(l.updated_at || 0, l.acc_updated_at || 0);
  (l.issues || []).forEach((i) => { if ((i.updated_at || 0) > at) at = i.updated_at || 0; });
  return at;
}
// accOwnerOptions 验收页人员下拉选项（纯函数，node:test 覆盖）：按字段聚合库行去重排序，dev_owner/accepted_by 共用。
function accOwnerOptions(libs, field) {
  return [...new Set(libs.map((l) => (l[field] || '').trim()).filter(Boolean))].sort();
}
// accIssueTypeTag 问题类型角标（用例问题=indigo、交付件问题=灰，纯函数 node:test 覆盖，拍板 #17）。
function accIssueTypeTag(t) {
  return tag(t === '用例问题' ? 't-indigo' : 't-gray', t || '交付件问题');
}
// accCaseLine 用例问题附加信息行（纯函数 node:test 覆盖）：分支 · demo · 用例编号 小字；交付件问题返回空。
function accCaseLine(i) {
  if ((i.issue_type || '交付件问题') !== '用例问题') return '';
  const parts = [i.branch, i.demo, i.case_no].map((s) => (s || '').trim()).filter(Boolean);
  return parts.length ? `<div class="mono" style="font-size:11px;color:var(--sub);margin-top:2px">用例：${esc(parts.join(' · '))}</div>` : '';
}
// accDemoTab demo 类型 → ListCases tab（纯函数 node:test 覆盖）：白盒=demo（whitebox_demos）、黑盒=blackbox、灰盒=graybox。
function accDemoTab(d) {
  return { '黑盒': 'blackbox', '白盒': 'demo', '灰盒': 'graybox' }[d] || '';
}
// accAccByCell 测试验收人单元格（纯函数 node:test 覆盖）：acc_by 统一口径（指派优先，回退实际验收人）；
// 指派与实际验收人不一致时 title 说明（拍板 #18）。
function accAccByCell(l) {
  const eff = (l.acc_by || '').trim();
  if (!eff) return '<span class="mono">—</span>';
  const tip = l.acc_assignee && l.accepted_by && l.acc_assignee !== l.accepted_by
    ? ` title="指派 ${esc(aliasName(l.acc_assignee))}；实际验收 ${esc(aliasName(l.accepted_by))}"` : '';
  return `<span${tip}>${esc(aliasName(eff))}</span>`;
}
// accBatchCell 主列表「默认批次」列：只展示批次名（库属性优先，未设置按规则挑显示候选）。
function accBatchCell(l) {
  const set = (l.batches || []).find((b) => b.id === l.default_batch_id);
  const picked = set || pickAccBatch(l);
  const txt = picked ? esc(picked.branch_name) : '<span class="mono">—</span>';
  return `<div class="btag" style="min-width:0;width:max-content;max-width:256px;font-size:12px;white-space:normal">${txt}</div>`;
}
// accBatchPanelCell 库验收详情右栏「默认批次」（拍板 #21）：批次名可点击直达该库批次工作台 #/batch/{id}
// （默认未设置时点击跳自动挑选的显示候选）；下方「切换批次」可搜索下拉列出该库全部批次，选中即跳转。
function accBatchPanelCell(l) {
  const bs = l.batches || [];
  const set = bs.find((b) => b.id === l.default_batch_id);
  const picked = set || pickAccBatch(l);
  const txt = picked
    ? `<a class="link" style="font-size:12px" title="打开批次工作台" href="javascript:void(0)" onclick="go('#/batch/${picked.id}')">${esc(picked.branch_name)}</a>`
    : '<span class="mono">—</span>';
  const sw = bs.length ? `<div style="margin-top:6px">${pickHTML('accBatchSw', bs.map((x) => ({ id: x.id, name: x.branch_name })), '', '切换批次…', (id) => { if (id) go('#/batch/' + id); })}</div>` : '';
  return `<div style="min-width:0;font-size:12px">${txt}${sw}</div>`;
}
// pickAccBatch 默认批次挑选（纯函数，node:test 覆盖）：库属性 default_batch_id 优先；
// 未设置时按「确认信息多 > 批次日期新 > 四类数据完整 > 创建时间新」挑显示候选（不落库，组头提示未确认）。
function pickAccBatch(lib) {
  const bs = lib.batches || [];
  if (!bs.length) return null;
  const set = bs.find((b) => b.id === lib.default_batch_id);
  if (set) return set;
  const dateNum = (b) => Number(String(b.batch_date || '').replace(/\D/g, '')) || 0;
  return [...bs].sort((a, b) =>
    (b.confirmed - a.confirmed) || (dateNum(b) - dateNum(a)) || ((b.complete ? 1 : 0) - (a.complete ? 1 : 0)) || (b.created_at - a.created_at))[0] || null;
}
// ACC_COLUMNS 库验收详情页问题表列定义（操作列 canAccEdit 控制；默认后端 updated_at DESC，支持表头排序）。
const ACC_COLUMNS = [
  { key: 'desc', label: '问题描述', sortable: true, thStyle: 'min-width:320px', cls: 'desc-cell', sortVal: (i) => i.description, title: (i) => i.description, render: (i) => `<a class="link" href="javascript:void(0)" onclick="go('#/acceptance/${i.library_id}/issues/${i.id}')"><div class="clamp2">${esc(i.description)}</div></a>${accCaseLine(i)}` },
  { key: 'type', label: '问题类型', sortable: true, sortVal: (i) => i.issue_type || '', thStyle: 'width:92px', render: (i) => accIssueTypeTag(i.issue_type) },
  { key: 'verdict', label: '验收判定', sortable: true, sortVal: (i) => i.verdict || '是问题', thStyle: 'width:92px', render: (i) => verdictTag(i.verdict || '是问题') },
  { key: 'closed', label: '闭环', sortable: true, sortVal: (i) => (i.closed ? 1 : 0), render: (i) => i.closed ? tag('t-ok', '已闭环') : tag('t-gray', '未闭环') },
  { key: 'updated_at', label: '更新时间', sortable: true, sortVal: (i) => i.updated_at, thStyle: 'width:110px', cls: 'mono muted', render: (i) => i.updated_at ? fmtTime(i.updated_at) : '<span class="mono">—</span>' },
  { key: 'updated_by', label: '更新人', sortable: true, sortVal: (i) => i.updated_by || '', thStyle: 'width:90px', render: (i) => i.updated_by ? esc(aliasName(i.updated_by)) : '<span class="mono">—</span>' },
  { key: '_act', label: '', always: true, render: (i) => canAccEdit() ? `${i.verdict === '非问题' ? '' : `<button class="btn btn-sm" onclick="event.stopPropagation();accToggleClosed('${i.id}')">${i.closed ? '重开' : '闭环'}</button>`}
    <button class="btn btn-sm" onclick="event.stopPropagation();openAccEditIssue('${i.id}')">编辑</button>
    <button class="btn btn-sm" onclick="event.stopPropagation();delAccIssue('${i.id}')">删</button>` : '' },
];
LISTCOLS.acc = { label: '项目验收·问题', columns: ACC_COLUMNS.filter((c) => c.key !== '_act') };
// ACC_LIB_COLUMNS 主列表列定义（库为行，问题聚合为计数列渐进披露；库名 .link 钻取详情——表格行本身不可点）。
const ACC_LIB_COLUMNS = [
  { key: 'name', label: '库名', sortable: true, sortVal: (l) => l.name, cls: 'lib-col', thStyle: 'width:1%', render: (l) => `<a class="link" style="white-space:nowrap" href="javascript:void(0)" onclick="navGuard('#/acceptance/${l.id}')">${esc(l.name)}</a>` },
  { key: 'ptype', label: '类型', sortable: true, sortVal: (l) => l.project_type || '', thStyle: 'width:70px', render: (l) => libTypeTag(l.project_type) },
  { key: 'tags', label: '标签', thStyle: 'width:130px', render: (l) => tagsHTML(l.tags) },
  { key: 'batch', label: '默认批次', thStyle: 'width:1%', render: (l) => accBatchCell(l) },
  { key: 'dev', label: '开发责任人', sortable: true, sortVal: (l) => l.dev_owner || '', thStyle: 'width:100px', render: (l) => l.dev_owner ? esc(accDevOwnerName(l.dev_owner)) : '<span class="mono">—</span>' },
  { key: 'status', label: '验收状态', sortable: true, sortVal: (l) => ACC_STATUSES.indexOf(l.acc_status || '未验收'), thStyle: 'width:90px', render: (l) => accStatusTag(l.acc_status) },
  { key: 'accby', label: '测试验收人', sortable: true, sortVal: (l) => l.acc_by || '', thStyle: 'width:110px', render: (l) => accAccByCell(l) },
  { key: 'issues', label: '问题(未闭环/总)', sortable: true, sortVal: (l) => accLibIssueStat(l).total, thStyle: 'width:110px', render: (l) => { const s = accLibIssueStat(l); return s.total ? `<span ${s.open ? 'style="color:var(--bad);font-weight:600"' : 'class="mono"'}>${s.open}</span><span class="mono">/${s.total}</span>` : '<span class="mono">—</span>'; } },
  { key: 'updated', label: '更新时间', sortable: true, sortVal: (l) => accLibLatestAt(l), thStyle: 'width:120px', cls: 'mono muted', render: (l) => { const at = accLibLatestAt(l); return at ? fmtTime(at) : '<span class="mono">—</span>'; } },
  { key: '_act', label: '', always: true, render: (l) => canAccEdit() ? `<button class="btn btn-sm" onclick="openAccStatus('${l.id}')">更新</button>` : '' },
];
LISTCOLS.accLib = { label: '项目验收·库', columns: ACC_LIB_COLUMNS.filter((c) => c.key !== '_act') };
// ACC_CHK 勾选列（仅 admin 拼入列首；批量指派测试验收人用，拍板 #18；表头全选框=勾选当前筛选结果全部行，同工作台 DASH_CHK）。
const ACC_CHK = { key: '_chk', label: '', always: true, thStyle: 'width:30px',
  thRaw: '<input type="checkbox" id="libchkAll" title="全选当前筛选结果">',
  render: (l) => `<input type="checkbox" class="libchk" value="${l.id}" onclick="event.stopPropagation()">` };
// accIssueById 从已加载数据取问题行（弹窗预填用，避免额外请求）。
function accIssueById(id) {
  for (const l of (PG.accLibs || [])) {
    const hit = (l.issues || []).find((i) => i.id === id);
    if (hit) return hit;
  }
  const d = PG.accIssueDetail;
  return d && d.issue && d.issue.id === id ? d.issue : null;
}
async function pageAcceptance() {
  const _s = PG._seq;
  setNav('acceptance'); setCrumb('项目验收');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    PG.accFilter = PG.accFilter || accDefaultFilter();
    const libs = await api('/api/acceptance');
    if (_s !== PG._seq) return; // 请求在飞时用户已跳页/进详情，旧响应不得覆盖 PG.accLibs（详情页同守卫）
    PG.accLibs = libs;
    renderAcceptance(_s);
  } catch (err) { pageError(err); }
}
// renderAcceptance 主列表纯渲染（数据在 PG.accLibs）：库为行，问题聚合为计数列；
// 表头排序/翻页只重渲不 refetch；筛选应用/清空仍走 pageAcceptance 重拉。
function renderAcceptance(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY;
  try {
    const libs = PG.accLibs || [];
    const pf = PG.accFilter;
    pf.page = pf.page || 1;
    if (!Array.isArray(pf.tags)) pf.tags = [];
    const tagOpts = libTagOptions(libs);
    if (Array.isArray(pf.tags)) pf.tags = pf.tags.filter((t) => tagOpts.includes(t));
    const devOwners = accOwnerOptions(libs, 'dev_owner');
    const accByOwners = accOwnerOptions(libs, 'acc_by');
    // 无额外显示门（拍板 #16）：默认筛选标签「第一批」自然收窄首屏，清空筛选即看全量。
    const filtered = libs.filter((l) => accLibFilterMatch(l, pf));
    const sorted = applyClientSort(filtered, ACC_LIB_COLUMNS, pf);
    const pageRows = pageSlice(sorted, pf);
    renderIntoS(_s, `
      <div class="filter-bar">
        ${fItem('库类型', `<select id="acc_type" style="width:auto">${libTypeOpts(pf.lib_type || '')}</select>`)}
        ${fItem('标签', msHTML('acc_tags', tagOpts, pf.tags))}
        ${fItem('开发责任人', `<select id="acc_dev" style="width:auto"><option value="">全部</option>${devOwners.map((d) => `<option ${pf.dev === d ? 'selected' : ''}>${esc(d)}</option>`).join('')}</select>`)}
        ${fItem('测试验收人', `<select id="acc_accby" style="width:auto"><option value="">全部</option>${accByOwners.map((d) => `<option ${pf.accby === d ? 'selected' : ''}>${esc(d)}</option>`).join('')}</select>`)}
        ${fItem('验收状态', msHTML('acc_status', ACC_STATUSES, pf.status))}
        ${fItem('闭环', `<select id="acc_closed" style="width:auto"><option value="">全部</option><option value="open" ${pf.closed === 'open' ? 'selected' : ''}>未闭环</option><option value="closed" ${pf.closed === 'closed' ? 'selected' : ''}>已闭环</option></select>`)}
        ${fItem('验收判定', `<select id="acc_verdict" style="width:auto"><option value="" ${!pf.verdict ? 'selected' : ''}>全部</option><option value="是问题" ${pf.verdict === '是问题' ? 'selected' : ''}>是问题</option><option value="非问题" ${pf.verdict === '非问题' ? 'selected' : ''}>非问题</option></select>`)}
        ${fItem('关键字', `<input type="text" id="acc_q" placeholder="库名/问题描述" style="width:170px" value="${esc(pf.q || '')}">`)}
        <div class="f-actions">
          ${isAdmin() ? '<button class="btn btn-sm" onclick="openAccAssign()">指派测试验收人</button>' : ''}
          <button class="btn btn-pri btn-sm" id="accApply">筛选</button>
          <button class="btn btn-sm" id="accClear">清空</button>
          <button class="btn btn-sm" onclick="exportAcc()">导出 Excel</button>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>项目验收<span class="mono" style="font-weight:400"> ${filtered.length} 库</span></b>
          <span class="mono" style="font-size:12px;color:var(--sub)" id="dashSelCnt"></span>
          <div class="spacer"></div>
          <span class="mono" style="font-weight:400;font-size:12px;color:var(--sub)">默认筛选标签「第一批」，改筛选或清空可看全量</span></div>
        <div class="card-b" style="padding:0" id="accTableBox">
        ${tableHTML('accLib', isAdmin() ? [ACC_CHK, ...ACC_LIB_COLUMNS] : ACC_LIB_COLUMNS, pageRows, pf)}
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">验收由平台方测试/管理员维护：点击库名进入库验收详情，可新建/编辑/闭环验收问题；详情页「更新」维护库验收状态。默认批次在「库与批次」页的库编辑里确认。</div>
        </div>
        <div style="padding:2px 12px 10px" id="accPager">${pagerHTML(pf, sorted.length)}</div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('accTableBox'), pf, renderAcceptance);
    bindPager(document.getElementById('accPager'), pf, sorted.length, renderAcceptance);
    // 勾选列（仅 admin 渲染）：全选/半选与「已选 N / M」计数，同工作台
    const libchkAll = document.getElementById('libchkAll');
    if (libchkAll) libchkAll.onchange = () => {
      document.querySelectorAll('.libchk').forEach((b) => { b.checked = libchkAll.checked; });
      syncDashChk();
    };
    document.querySelectorAll('.libchk').forEach((b) => { b.onchange = syncDashChk; });
    syncDashChk();
    const apply = () => {
      pf.lib_type = document.getElementById('acc_type').value;
      pf.tags = msValue(null, 'acc_tags');
      pf.dev = document.getElementById('acc_dev').value;
      pf.accby = document.getElementById('acc_accby').value;
      pf.status = msValue(null, 'acc_status');
      pf.closed = document.getElementById('acc_closed').value;
      pf.verdict = document.getElementById('acc_verdict').value;
      pf.q = document.getElementById('acc_q').value.trim();
      pf.page = 1;
      pageAcceptance();
    };
    document.getElementById('accApply').onclick = apply;
    document.getElementById('accClear').onclick = () => {
      PG.accFilter = { lib_type: '', tags: [], dev: '', accby: '', status: [], closed: '', verdict: '', q: '', sort: pf.sort, desc: pf.desc, page: 1 };
      pageAcceptance();
    };
    bindEnter(['acc_q'], apply);
  } catch (err) { pageError(err); }
}
// pageAccDetail 库验收详情 #/acceptance/{libId}：左侧问题表 + 右侧吸顶库信息/操作面板（两栏同问题详情页模式）。
// 每次进入都重拉聚合（与主列表同口径）：操作后 accRefresh 重渲必须拿到最新问题状态，不能复用操作前的缓存。
async function pageAccDetail(libId) {
  const _s = PG._seq;
  setNav('acceptance');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [libs, feedback] = await Promise.all([api('/api/acceptance'), api(`/api/libraries/${libId}/feedback`)]);
    if (_s !== PG._seq) return;
    PG.accLibs = libs; PG.accFeedback = feedback || [];
    const l = libs.find((x) => x.id === libId);
    if (!l) { renderInto(errHint('验收库不存在或已删除')); return; }
    setCrumb('项目验收 / ' + l.name);
    renderAccDetail(_s, l);
  } catch (err) { pageError(err); }
}
// renderAccDetail 详情页纯渲染（l 从 PG.accLibs 定位）：问题表复用 ACC_COLUMNS，默认后端 updated_at DESC，支持客户端排序。
function renderAccDetail(_s, l) {
  PG._keepScroll = window.scrollY;
  try {
    const stat = accLibIssueStat(l);
    const sort = PG.accIssueSort = PG.accIssueSort || { sort: '', desc: false };
    const issues = applyClientSort(l.issues || [], ACC_COLUMNS, sort);
    renderIntoS(_s, `
      <div style="margin-bottom:10px"><button class="btn btn-sm" onclick="goBack('#/acceptance')">‹ 返回列表</button></div>
      <div style="display:grid;grid-template-columns:2fr 1fr;gap:16px;align-items:start">
        <div class="card">
          <div class="card-h"><b>验收问题<span class="mono" style="font-weight:400"> ${stat.total} 条 / 未闭环 ${stat.open}</span></b>
            <div class="spacer"></div>${canAccEdit() ? `<button class="btn btn-pri btn-sm" onclick="openAccNewIssue('${l.id}')">+ 新建验收问题</button>` : ''}</div>
          <div class="card-b" style="padding:0" id="accIssueBox">
          ${tableHTML('acc', ACC_COLUMNS, issues, sort)}
          <div style="padding:8px 12px;font-size:12px;color:var(--sub)">列表展示全部验收记录；问题统计仅计算「是问题」。闭环由验收人核对后操作，误录可删除（软删，仅删平台记录）。</div>
          </div>
        </div>
        <div style="position:sticky;top:16px">${accDetailPanel(l)}${feedbackCardHTML(l, PG.accFeedback || [], true, '')}</div>
      </div>`);
    if (_s !== PG._seq) return;
    bindMS(document.getElementById('content'));
    bindSort(document.getElementById('accIssueBox'), sort, () => renderAccDetail(PG._seq, l));
    feedbackLoadAttachments(PG.accFeedback);
  } catch (err) { pageError(err); }
}
// accDetailPanel 详情右侧吸顶面板：库维度信息 + 操作入口（编辑角色）；验收问题的新建/编辑走弹窗（表单类操作）。
function accDetailPanel(l) {
  const stat = accLibIssueStat(l);
  const latestAt = accLibLatestAt(l);
  const kvRow = (k, v) => `<div class="k">${k}</div><div>${v}</div>`;
  return `<div class="card">
    <div class="card-h"><b>库信息</b></div>
    <div class="card-b"><div class="kv" style="grid-template-columns:96px 1fr">
      ${kvRow('库名', `<b>${esc(l.name)}</b>`)}
      ${kvRow('类型', libTypeTag(l.project_type))}
      ${kvRow('标签', tagsHTML(l.tags))}
      ${kvRow('开发责任人', l.dev_owner ? esc(accDevOwnerName(l.dev_owner)) : '<span class="mono">—</span>')}
      ${kvRow('测试责任人', l.test_owner ? esc(aliasName(l.test_owner)) : '<span class="mono">—</span>')}
      ${kvRow('默认批次', accBatchPanelCell(l))}
      ${kvRow('验收状态', accStatusTag(l.acc_status))}
      ${kvRow('测试验收人', accAccByCell(l))}
      ${kvRow('更新时间', latestAt ? fmtTime(latestAt) : '<span class="mono">—</span>')}
      ${kvRow('验收问题', `${stat.total} 条 / 未闭环 ${stat.open}`)}
    </div>
    ${canAccEdit()
      ? `<div style="margin-top:12px;display:flex;gap:8px">
          <button class="btn btn-pri btn-sm" onclick="openAccStatus('${l.id}')">更新</button>
          <button class="btn btn-sm" onclick="openAccNewIssue('${l.id}')">+ 新建验收问题</button></div>`
      : `<div class="hint" style="margin-top:12px">验收由平台方测试/管理员维护，当前账号只读。</div>`}
    </div></div>`;
}
// ---------- 反馈与复核（库 / 验收问题共用） ----------
// canAccFeedback 前端展示门；后端仍按库归属 + 责任人/vendor_admin/平台 test/admin 强制校验。
function canAccFeedback(l) {
  if (canAccEdit() || isVendorAdmin()) return true;
  if (!me || !isVendor() || !l) return false;
  const owner = (me.role === 'dev' ? l.dev_owner : me.role === 'test' ? l.test_owner : '') || '';
  return !!owner.trim() && (owner.trim() === me.username || !!(me.name && owner.trim() === me.name.trim()));
}
function feedbackStatusTag(s) {
  return tag(s === '已复核' ? 't-ok' : s === '待供应商反馈' ? 't-warn' : 't-bad', s || '待复核');
}
function feedbackReplyLabel(t) {
  return !t.can_review && t.status === '已复核' ? '再次反馈' : '回复';
}
function feedbackMessageHTML(m, t) {
  return `<div style="padding:8px 0;border-top:1px solid var(--line)">
    <div style="font-size:12px;color:var(--sub)"><b>${esc(aliasName(m.author))}</b> · ${esc(roleName(m.author_role))} · ${fmtTime(m.created_at)}</div>
    <div style="white-space:pre-wrap;overflow-wrap:anywhere;margin-top:4px">${esc(m.body)}</div>
    <div id="fbAtts_${m.id}" style="margin-top:4px"></div>
    ${t.can_reply ? `<div style="margin-top:4px"><button class="btn btn-sm" onclick="pickAttachFiles('feedback_message','${m.id}','fbAtts_${m.id}',true)">+ 图片</button></div>` : ''}
  </div>`;
}
function feedbackThreadHTML(t, lib) {
  const linked = t.acceptance_issue_id ? accIssueById(t.acceptance_issue_id) : null;
  const link = t.acceptance_issue_id ? `<div style="margin:4px 0;font-size:12px">关联问题：<a class="link" href="javascript:void(0)" onclick="go('#/acceptance/${lib.id}/issues/${t.acceptance_issue_id}')">${esc((linked && linked.description) || '查看验收问题详情')}</a></div>` : '';
  const replyLabel = feedbackReplyLabel(t);
  return `<div class="card" style="margin-bottom:10px;box-shadow:none">
    <div class="card-b">
      <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap"><b style="font-size:12px">反馈 #${t.feedback_no}</b>${feedbackStatusTag(t.status)}
        <span class="mono" style="font-size:11px;color:var(--sub)">${esc(aliasName(t.created_by))} 发起 · ${fmtTime(t.created_at)}</span></div>
      ${link}
      <div>${(t.messages || []).map((m) => feedbackMessageHTML(m, t)).join('')}</div>
      ${t.can_reply ? `<div style="margin-top:8px"><textarea id="fb_reply_${t.id}" rows="2" style="width:100%;box-sizing:border-box;resize:vertical" placeholder="继续反馈或回复，内容提交后不可修改"></textarea>
        <div style="display:flex;gap:8px;margin-top:6px;flex-wrap:wrap">
          <button class="btn btn-sm" onclick="submitFeedbackReply('${t.id}',false)">${replyLabel}</button>
          ${t.can_review ? `<button class="btn btn-sm" onclick="submitFeedbackReply('${t.id}',true)">回复并要求补充</button>
            <button class="btn btn-pri btn-sm" onclick="openFeedbackReview('${t.id}')">完成复核</button>` : ''}
        </div></div>` : ''}
    </div></div>`;
}
// feedbackCardHTML 库右栏 compact=true 时卡内滚动，避免多轮内容撑高整页。
function feedbackCardHTML(lib, threads, compact, issueID) {
  const canCreate = canAccFeedback(lib);
  return `<div class="card${compact ? '" style="margin-top:12px' : ''}">
    <div class="card-h"><b>反馈与复核<span class="mono" style="font-weight:400"> ${(threads || []).length}</span></b>
      <div class="spacer"></div>${canCreate ? `<button class="btn btn-pri btn-sm" onclick="openFeedbackCreate('${lib.id}','${issueID || ''}')">+ 提交反馈</button>` : ''}</div>
    <div class="card-b" style="${compact ? 'max-height:460px;overflow:auto' : ''}">
      ${(threads || []).length ? threads.map((t) => feedbackThreadHTML(t, lib)).join('') : '<div class="empty" style="padding:12px 0">还没有反馈</div>'}
      ${!canCreate ? '<div class="hint">当前账号仅可查看反馈。</div>' : ''}
    </div></div>`;
}
function feedbackRefresh() {
  const h = location.hash || '';
  const m = h.match(/^#\/acceptance\/([\w-]+)\/issues\/([\w-]+)/);
  if (m) return reloadKeepScroll(() => pageAccIssueDetail(m[1], m[2]));
  const l = h.match(/^#\/acceptance\/([\w-]+)/);
  if (l) return reloadKeepScroll(() => pageAccDetail(l[1]));
}
function openFeedbackCreate(libID, issueID) {
  openModal(`<div class="modal-h"><b>提交反馈</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b"><div class="f-row"><label><b>*</b> 反馈内容</label>
      <textarea id="fb_create_body" rows="5" placeholder="描述验收疑问、补充证据或需要平台复核的事项"></textarea></div>
      <div class="hint">提交后进入待复核；内容只追加，不支持事后编辑或删除。</div></div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitFeedbackCreate('${libID}','${issueID || ''}')">提交</button></div>`);
}
async function submitFeedbackCreate(libID, issueID) {
  const body = document.getElementById('fb_create_body').value.trim();
  if (!body) return alert('反馈内容不能为空');
  try {
    await apiPost(`/api/libraries/${libID}/feedback`, { body, acceptance_issue_id: issueID || '' });
    closeModal(); feedbackRefresh();
  } catch (err) { alert(err.message); }
}
async function submitFeedbackReply(id, needMore) {
  const el = document.getElementById('fb_reply_' + id);
  const body = el ? el.value.trim() : '';
  if (!body) return alert('回复内容不能为空');
  try {
    await apiPost(`/api/feedback/${id}/replies`, { body, need_more: !!needMore });
    feedbackRefresh();
  } catch (err) { alert(err.message); }
}
function openFeedbackReview(id) {
  openModal(`<div class="modal-h"><b>完成复核</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b"><div class="f-row"><label><b>*</b> 复核意见</label>
      <textarea id="fb_review_body" rows="4" placeholder="说明复核结论和依据"></textarea></div></div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitFeedbackReview('${id}')">确认完成复核</button></div>`);
}
async function submitFeedbackReview(id) {
  const body = document.getElementById('fb_review_body').value.trim();
  if (!body) return alert('复核意见不能为空');
  try {
    await apiPost(`/api/feedback/${id}/review`, { body });
    closeModal(); feedbackRefresh();
  } catch (err) { alert(err.message); }
}
// feedbackLoadAttachments 多轮消息图片逐条懒加载；无图不占额外提示行。
function feedbackLoadAttachments(threads) {
  (threads || []).forEach((t) => (t.messages || []).forEach((m) => {
    const el = document.getElementById('fbAtts_' + m.id);
    if (!el) return;
    api(`/api/attachments?owner_type=feedback_message&owner_id=${m.id}`).then((atts) => {
      if (el.isConnected) el.innerHTML = attachThumbsHTML(atts, false, 'feedback_message', m.id, el.id);
    }).catch(() => {});
  }));
}
// pageAccIssueDetail 验收问题详情：左问题+反馈，右库/问题摘要与平台操作。
async function pageAccIssueDetail(libID, issueID) {
  const _s = PG._seq;
  setNav('acceptance');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [d, threads] = await Promise.all([
      api(`/api/acceptance/issues/${issueID}`), api(`/api/acceptance/issues/${issueID}/feedback`),
    ]);
    if (_s !== PG._seq) return;
    if (!d.library || d.library.id !== libID) { renderInto(errHint('验收问题与库不匹配')); return; }
    PG.accIssueDetail = d; PG.accFeedback = threads || [];
    setCrumb('项目验收 / ' + d.library.name + ' / 验收问题');
    renderAccIssueDetail(_s, d, PG.accFeedback);
  } catch (err) { pageError(err); }
}
function renderAccIssueDetail(_s, d, threads) {
  const i = d.issue, l = d.library;
  const kv = (k, v) => `<div class="k">${k}</div><div>${v}</div>`;
  renderIntoS(_s, `<div style="margin-bottom:10px"><button class="btn btn-sm" onclick="goBack('#/acceptance/${l.id}')">‹ 返回库验收</button></div>
    <div style="display:grid;grid-template-columns:2fr 1fr;gap:16px;align-items:start">
      <div><div class="card"><div class="card-h"><b>验收问题</b><div class="spacer"></div>${accIssueTypeTag(i.issue_type)}${i.closed ? tag('t-ok', '已闭环') : tag('t-gray', '未闭环')}</div>
        <div class="card-b"><div style="white-space:pre-wrap;overflow-wrap:anywhere;font-size:14px">${esc(i.description)}</div>${accCaseLine(i)}</div></div>
        ${feedbackCardHTML(l, threads, false, i.id)}</div>
      <div style="position:sticky;top:16px"><div class="card"><div class="card-h"><b>问题信息</b></div>
        <div class="card-b"><div class="kv" style="grid-template-columns:96px 1fr">
          ${kv('所属库', `<b>${esc(l.name)}</b>`)}${kv('库类型', libTypeTag(l.project_type))}
          ${kv('问题类型', accIssueTypeTag(i.issue_type))}${kv('验收判定', verdictTag(i.verdict || '是问题'))}${kv('闭环状态', i.closed ? tag('t-ok', '已闭环') : tag('t-gray', '未闭环'))}
          ${i.verdict_note ? kv('判定理由', `<div style="white-space:pre-wrap;overflow-wrap:anywhere">${esc(i.verdict_note)}</div>`) : ''}
          ${kv('创建', `${esc(aliasName(i.created_by))} · ${fmtTime(i.created_at)}`)}${kv('更新', `${esc(aliasName(i.updated_by))} · ${fmtTime(i.updated_at)}`)}
        </div>${d.can_edit ? `<div style="display:flex;gap:8px;margin-top:12px;flex-wrap:wrap">
          <button class="btn btn-sm" onclick="openAccEditIssue('${i.id}')">编辑问题</button>
          ${i.verdict !== '非问题' ? `<button class="btn btn-sm" onclick="accToggleClosed('${i.id}')">${i.closed ? '重开' : '闭环'}</button>` : ''}
          <button class="btn btn-sm" style="color:var(--bad)" onclick="delAccIssue('${i.id}')">删除</button></div>` : '<div class="hint" style="margin-top:12px">验收问题由平台方测试/管理员维护。</div>'}
        </div></div></div>
    </div>`);
  if (_s !== PG._seq) return;
  feedbackLoadAttachments(threads);
}
// accRefresh 验收操作后的刷新分发：问题详情/库详情/主列表分别重拉（保留筛选与滚动）。
function accRefresh() {
  const h = location.hash || '';
  const im = h.match(/^#\/acceptance\/([A-Za-z0-9-]+)\/issues\/([A-Za-z0-9-]+)/);
  if (im) return reloadKeepScroll(() => pageAccIssueDetail(im[1], im[2]));
  const m = h.match(/^#\/acceptance\/([A-Za-z0-9-]+)/);
  if (m) return reloadKeepScroll(() => pageAccDetail(m[1]));
  reloadKeepScroll(() => pageAcceptance());
}
// ---------- 验收弹窗与操作 ----------
// ACC_DEMO_TYPES demo 下拉候选枚举（黑盒/白盒/灰盒仅为候选，允许自定义输入，拍板 #17 追加）；ACC_ISSUE_TYPES 问题类型严格枚举。
const ACC_ISSUE_TYPES = ['交付件问题', '用例问题'];
const ACC_DEMO_TYPES = ['黑盒', '白盒', '灰盒'];
// accIssueFormBody 新建/编辑共用表单体：问题类型=用例问题时显示 分支/demo/用例编号。
// 三个字段均为「候选下拉 + 自定义…」控件（拍板 #17 追加）：候选点击必弹（datalist 在 Chrome 需点箭头
// 且按前缀过滤，交互不可靠，已废弃）；选「自定义…」显示文本输入框自由填写。
// 分支候选=该库批次 branch_name；用例编号候选=所选分支批次的 case_key，随分支/demo 联动拉取。
function accIssueFormBody(i, l) {
  const it = (i && i.issue_type) || '交付件问题';
  const isCase = it === '用例问题';
  const verdict = (i && i.verdict) || '是问题';
  const branches = ((l && l.batches) || []).map((b) => b.branch_name).filter(Boolean);
  const descRow = `<div class="f-row"><label><b>*</b> 问题描述</label><textarea id="ac_desc" rows="4" placeholder="验收时发现的问题描述">${i ? esc(i.description) : ''}</textarea></div>`;
  const verdictRows = `
    <div class="f-row"><label><b>*</b> 验收判定</label><select id="ac_verdict" onchange="accVerdictChanged()">${['是问题', '非问题'].map((v) => `<option ${v === verdict ? 'selected' : ''}>${v}</option>`).join('')}</select></div>
    <div class="f-row"><label><span id="ac_verdict_required">${verdict === '非问题' ? '*' : ''}</span> 判定理由（非问题必填）</label><textarea id="ac_verdict_note" rows="3" placeholder="例如：经与开发核实，该行为符合组件原有设计，不属于缺陷">${i ? esc(i.verdict_note || '') : ''}</textarea></div>`;
  const closedRow = i ? `
    <div class="f-row"><label>是否闭环</label><select id="ac_closed" ${verdict === '非问题' ? 'disabled' : ''}><option value="0" ${!i.closed ? 'selected' : ''}>未闭环</option><option value="1" ${i.closed ? 'selected' : ''}>已闭环</option></select></div>` : '';
  return `
    ${descRow}
    ${verdictRows}
    ${closedRow}
    <div class="f-row"><label>问题类型</label><select id="ac_type" onchange="accIssueTypeChanged()">${ACC_ISSUE_TYPES.map((t) => `<option ${it === t ? 'selected' : ''}>${t}</option>`).join('')}</select></div>
    <div id="ac_case_fields" style="${isCase ? '' : 'display:none'}">
      ${accCustomField('ac_branch', '分支', branches, i ? (i.branch || '') : '', "accCustomPick('ac_branch');accCaseDatalist()", '输入自定义分支')}
      ${accCustomField('ac_demo', 'demo', ACC_DEMO_TYPES, i ? (i.demo || '') : '', "accCustomPick('ac_demo');accCaseDatalist()", '输入自定义 demo')}
      ${accCustomField('ac_case_no', '用例编号', [], i ? (i.case_no || '') : '', "accCustomPick('ac_case_no')", '输入用例编号（候选随分支/demo 联动加载）')}
      <div class="hint">三个字段均可下拉选择（枚举/产物仅为备选），选「自定义…」可直接输入；用例编号候选来自所选分支批次的扫描产物用例。</div>
    </div>`;
}
// accVerdictChanged 验收判定联动：非问题自动闭环且禁止手改；改回是问题自动重开。
function accVerdictChanged() {
  const verdict = document.getElementById('ac_verdict').value;
  const closed = document.getElementById('ac_closed');
  const required = document.getElementById('ac_verdict_required');
  if (required) required.textContent = verdict === '非问题' ? '*' : '';
  if (!closed) return;
  if (verdict === '非问题') {
    closed.value = '1';
    closed.disabled = true;
  } else {
    closed.value = '0';
    closed.disabled = false;
  }
}
// accCustomOpts 候选下拉选项：— / 候选… / 自定义…；当前值不在候选内→选中「自定义…」。
function accCustomOpts(cands, cur) {
  const selCur = !cur ? '' : cands.includes(cur) ? cur : '__custom__';
  return `<option value="" ${!selCur ? 'selected' : ''}>—</option>`
    + cands.map((c) => `<option value="${esc(c)}" ${selCur === c ? 'selected' : ''}>${esc(c)}</option>`).join('')
    + `<option value="__custom__" ${selCur === '__custom__' ? 'selected' : ''}>自定义…</option>`;
}
// accCustomField 候选下拉 + 旁路自定义输入框（select id=ac_xxx、输入框 id=ac_xxx_x；编辑回填：值不在候选→自定义态）。
function accCustomField(id, label, cands, cur, onchange, ph) {
  const custom = !!cur && !cands.includes(cur);
  return `<div class="f-row"><label>${label}</label><select id="${id}" onchange="${onchange}">${accCustomOpts(cands, cur)}</select>
    <input type="text" id="${id}_x" placeholder="${ph}" value="${custom ? esc(cur) : ''}" style="display:${custom ? 'block' : 'none'}"></div>`;
}
// accCustomPick 下拉选「自定义…」显示旁路输入框并聚焦；选回候选隐藏并清空。
function accCustomPick(id) {
  const sel = document.getElementById(id);
  const inp = document.getElementById(id + '_x');
  if (!sel || !inp) return;
  const custom = sel.value === '__custom__';
  inp.style.display = custom ? 'block' : 'none';
  if (custom) inp.focus();
  else inp.value = '';
}
// accFieldVal 自定义下拉字段当前值：选「自定义…」取旁路输入框，否则取 select 值。
function accFieldVal(id) {
  const sel = document.getElementById(id);
  if (!sel) return '';
  if (sel.value !== '__custom__') return sel.value;
  const inp = document.getElementById(id + '_x');
  return inp ? inp.value.trim() : '';
}
// accIssueRead 读弹窗表单为请求体（用例问题才带 branch/demo/case_no）。
function accIssueRead() {
  const body = {
    description: document.getElementById('ac_desc').value.trim(),
    issue_type: document.getElementById('ac_type').value,
    verdict: document.getElementById('ac_verdict').value,
    verdict_note: document.getElementById('ac_verdict_note').value.trim(),
  };
  if (body.issue_type === '用例问题') {
    body.branch = accFieldVal('ac_branch');
    body.demo = accFieldVal('ac_demo');
    body.case_no = accFieldVal('ac_case_no');
  }
  return body;
}
// accIssueTypeChanged 类型切换显示/隐藏用例字段；切到用例问题顺带按当前已选分支/demo 拉候选。
function accIssueTypeChanged() {
  const isCase = document.getElementById('ac_type').value === '用例问题';
  document.getElementById('ac_case_fields').style.display = isCase ? '' : 'none';
  if (isCase) accCaseDatalist();
}
// accCaseDatalist 按所选分支批次 + demo 类型拉用例编号候选（ListCases tab：demo/blackbox/graybox），
// 重建「用例编号」下拉并保留当前值（不在候选→自定义态）。产物缺失/请求失败候选留空，仍可自定义手填。
// 请求代次 + 元素身份双守卫：快速切换分支/demo 或重开弹窗时，旧响应不得覆盖新表单。
async function accCaseDatalist() {
  const sel = document.getElementById('ac_case_no');
  const req = PG._accCaseReq = (PG._accCaseReq || 0) + 1;
  const l = (PG.accLibs || []).find((x) => x.id === PG.accModalLibId);
  if (!l || !sel) return;
  const branch = accFieldVal('ac_branch');
  const tab = accDemoTab(accFieldVal('ac_demo'));
  const cands = [];
  if (branch && tab) {
    const b = (l.batches || []).find((x) => x.branch_name === branch);
    if (b) {
      try {
        const cases = await api(`/api/batches/${b.id}/cases?tab=${tab}`);
        cands.push(...[...new Set(cases.map((c) => c.case_key).filter(Boolean))]);
      } catch (err) { /* 候选拉取失败不阻塞手填 */ }
    }
  }
  if (req !== PG._accCaseReq || document.getElementById('ac_case_no') !== sel) return;
  const cur = accFieldVal('ac_case_no');
  const inp = document.getElementById('ac_case_no_x');
  if (!inp) return;
  sel.innerHTML = accCustomOpts(cands, cur);
  const custom = !!cur && !cands.includes(cur);
  inp.style.display = custom ? 'block' : 'none';
  inp.value = custom ? cur : '';
}
function openAccNewIssue(libId) {
  const l = (PG.accLibs || []).find((x) => x.id === libId);
  PG.accModalLibId = libId;
  openModal(`
    <div class="modal-h"><b>新建验收问题 — ${esc(l ? l.name : '')}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">${accIssueFormBody(null, l)}</div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAccNewIssue('${libId}')">保存</button></div>`);
}
async function submitAccNewIssue(libId) {
  const body = accIssueRead();
  if (!body.description) { alert('问题描述不能为空'); return; }
  if (body.verdict === '非问题' && !body.verdict_note) { alert('非问题必须填写判定理由'); return; }
  try {
    await apiPost(`/api/libraries/${libId}/acceptance/issues`, body);
    closeModal();
    accRefresh();
  } catch (err) { alert(err.message); }
}
function openAccEditIssue(id) {
  const i = accIssueById(id);
  if (!i) { alert('数据已过期，请刷新后重试'); return; }
  const l = (PG.accLibs || []).find((x) => x.id === i.library_id) || (PG.accIssueDetail && PG.accIssueDetail.library);
  PG.accModalLibId = i.library_id;
  openModal(`
    <div class="modal-h"><b>编辑验收问题</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">${accIssueFormBody(i, l)}</div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAccEditIssue('${id}')">保存</button></div>`);
  if ((i.issue_type || '交付件问题') === '用例问题') accCaseDatalist(); // 预填候选（异步不阻塞）
}
async function submitAccEditIssue(id) {
  const i = accIssueById(id);
  if (!i) { alert('数据已过期，请刷新后重试'); return; }
  const body = accIssueRead();
  if (!body.description) { alert('问题描述不能为空'); return; }
  if (body.verdict === '非问题' && !body.verdict_note) { alert('非问题必须填写判定理由'); return; }
  body.closed = document.getElementById('ac_closed').value === '1';
  if (!i.closed && body.closed && !confirm(accCloseConfirmText(i))) return;
  try {
    await apiPut(`/api/acceptance/issues/${id}`, body);
    closeModal();
    accRefresh();
  } catch (err) { alert(err.message); }
}
// accCloseConfirmText 闭环二次确认：创建人与当前操作人不一致时加强警示，防止管理员误闭环他人问题。
function accCloseConfirmText(i) {
  const base = '确认将这条验收问题标记为已闭环？';
  const creator = String((i && i.created_by) || '').trim();
  const currentName = String((me && (me.name || me.username)) || '').trim();
  const samePerson = creator && (creator === String((me && me.username) || '').trim() || creator === String((me && me.name) || '').trim());
  if (!creator || samePerson) return base;
  return `${base}\n\n人员不一致提醒：该问题由「${aliasName(creator)}」创建，当前操作人是「${currentName || '当前账号'}」。请确认你已核实问题处理结果，避免误闭环他人创建的问题。`;
}
async function accToggleClosed(id) {
  const i = accIssueById(id);
  if (!i) { alert('数据已过期，请刷新后重试'); return; }
  if (!i.closed && !confirm(accCloseConfirmText(i))) return;
  try {
    await apiPut(`/api/acceptance/issues/${id}`, { closed: !i.closed });
    accRefresh();
  } catch (err) { alert(err.message); }
}
async function delAccIssue(id) {
  if (!confirm('删除这条验收问题？（软删，仅平台记录）')) return;
  try {
    await apiDel(`/api/acceptance/issues/${id}`);
    const m = (location.hash || '').match(/^#\/acceptance\/([A-Za-z0-9-]+)\/issues\//);
    if (m) go('#/acceptance/' + m[1]);
    else accRefresh();
  } catch (err) { alert(err.message); }
}
function openAccStatus(libId) {
  const l = (PG.accLibs || []).find((x) => x.id === libId);
  if (!l) return;
  openModal(`
    <div class="modal-h"><b>更新验收情况 — ${esc(l.name)}</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label><b>*</b> 验收状态</label><select id="as_status">${ACC_STATUSES.map((s) => `<option ${s === (l.acc_status || '未验收') ? 'selected' : ''}>${s}</option>`).join('')}</select></div>
      <div class="hint">置「通过」自动记录验收人与通过时间；改回其他状态会清空。已通过的库仍可继续记录问题或打回。</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAccStatus('${libId}')">保存</button></div>`);
}
// accStatusConfirmText 更新库验收结论：此前验收人与当前操作人不一致时要求再次确认；无需提醒返回空串。
function accStatusConfirmText(l, nextStatus) {
  if (!l || (l.acc_status || '未验收') === nextStatus) return '';
  const acceptedBy = String(l.accepted_by || '').trim();
  const currentName = String((me && (me.name || me.username)) || '').trim();
  const samePerson = acceptedBy && (acceptedBy === String((me && me.username) || '').trim() || acceptedBy === String((me && me.name) || '').trim());
  if (!acceptedBy || samePerson) return '';
  return `确认将库「${l.name}」的验收状态从「${l.acc_status || '未验收'}」更新为「${nextStatus}」？\n\n人员不一致提醒：该库此前由「${aliasName(acceptedBy)}」验收，当前操作人是「${currentName || '当前账号'}」。请确认你已复核本次变更，避免误改他人的验收结论。`;
}
async function submitAccStatus(libId) {
  const l = (PG.accLibs || []).find((x) => x.id === libId);
  const nextStatus = document.getElementById('as_status').value;
  const warning = accStatusConfirmText(l, nextStatus);
  if (warning && !confirm(warning)) return;
  try {
    await apiPut(`/api/libraries/${libId}/acceptance`, { status: nextStatus });
    closeModal();
    accRefresh();
  } catch (err) { alert(err.message); }
}
// openAccAssign 勾选库批量指派测试验收人（仅 admin；参考工作台 openAssignOwner：弹窗只填人不在弹窗挑库）。
// 留空=清除指派；未验收库预指派；指派独立于验收动作（置通过记实际验收人不动指派，打回后指派仍在）。
function openAccAssign() {
  const ids = dashCheckedLibs();
  if (!ids.length) return alert('先勾选要指派的库');
  const names = (PG.accLibs || []).filter((l) => ids.includes(l.id)).map((l) => l.name);
  openModal(`
    <div class="modal-h"><b>指派测试验收人</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>已选 ${ids.length} 个库</label>
        <div class="mono" style="font-size:12px;max-height:120px;overflow:auto">${names.map(esc).join('<br>')}</div></div>
      <div class="f-row"><label>测试验收人（留空=清除指派）</label><input type="text" id="acaa_name" placeholder="姓名（登录用户名）"></div>
      <div class="hint">指派独立于验收动作：未验收库预指派；置通过自动记实际验收人、不动指派；打回后指派仍在，方便返工验收。</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAccAssign()">指派</button></div>`);
  PG._accAssignIds = ids;
}
async function submitAccAssign() {
  try {
    const r = await apiPost('/api/acceptance/assign', { library_ids: PG._accAssignIds || [], assignee: document.getElementById('acaa_name').value.trim() });
    closeModal(); alert(`已更新 ${r.assigned} 个库的测试验收人`); accRefresh();
  } catch (err) { alert(err.message); }
}
// exportAcc 按当前筛选口径导出（后端同口径过滤；可见集以内）。
function exportAcc() {
  const pf = PG.accFilter;
  const p = new URLSearchParams();
  if (pf.lib_type) p.set('type', pf.lib_type);
  if (pf.tags.length) p.set('tags', pf.tags.join(','));
  if (pf.dev) p.set('dev_owner', pf.dev);
  if (pf.accby) p.set('acc_by', pf.accby);
  if (pf.status.length) p.set('status', pf.status.join(','));
  if (pf.closed) p.set('closed', pf.closed);
  if (pf.verdict) p.set('verdict', pf.verdict);
  if (pf.q) p.set('q', pf.q);
  window.open('/api/acceptance/export?' + p.toString());
}

// ==================== 10. 数据统计 #/stats ====================
// 成员产出卡（按人聚合归因列）；MBR_COLSETS：开发/测试/双角色三视图列集（2026-10-27 用户定）
// mbrColsFor 成员产出列集选择（纯函数，可测）：未知角色回退双角色全集
function mbrColsFor(role) {
  return MBR_COLSETS[role || 'all'] || MBR_COLSETS.all;
}
const MBR_COLSETS = {
  dev: [['bb_dev', '黑盒用例'], ['gb_dev', '灰盒用例'], ['demo_dev', '白盒用例'], ['findings_dev', '白盒问题'], ['suite_dev', '自验测试集'], ['groups_confirmed', '确认修复组'], ['prs_submitted', '录入 PR'], ['prs_authored', 'PR 作者']],
  test: [['bb_test', '黑盒用例'], ['gb_test', '灰盒用例'], ['demo_test', '白盒用例'], ['suite_test', '验证测试集']],
  all: [['bb_dev', '黑盒(开)'], ['bb_test', '黑盒(测)'], ['gb_dev', '灰盒(开)'], ['gb_test', '灰盒(测)'], ['demo_dev', '白盒用例(开)'], ['demo_test', '白盒用例(测)'], ['findings_dev', '白盒问题(开)'], ['suite_dev', '自验测试集'], ['suite_test', '验证测试集'], ['groups_confirmed', '确认修复组'], ['prs_submitted', '录入 PR'], ['prs_authored', 'PR 作者']],
};
// statsQuery 统计页统一库筛选：归属方 + 类型/标签/开发/测试责任人；空条件省略。
function statsQuery() {
  const p = new URLSearchParams();
  const vals = { vendor: PG.statsVendor || '', type: PG.statsType || '', tag: PG.statsTag || '', dev_owner: PG.statsDev || '', test_owner: PG.statsTest || '' };
  Object.entries(vals).forEach(([k, v]) => { if (v) p.set(k, v); });
  const q = p.toString();
  return q ? '?' + q : '';
}
async function loadMemberStats(seq = PG.statsSeq) {
  try {
    const d = await api('/api/stats/members' + statsQuery());
    if (seq !== PG.statsSeq) return; // 只接受最后一次筛选对应的成员统计
    const el = document.getElementById('memberStats');
    if (!el) return;
    const cols = mbrColsFor(PG.statsMbrRole);
    const rows = Object.values(d)
      .filter((m) => cols.some(([k]) => m[k] > 0)) // 按当前视图口径滤掉零产出成员（开发视图不再挂纯测试成员的一排「—」）
      .sort((a, b) => (b.findings_dev + b.findings_test + b.demo_dev + b.demo_test + b.bb_dev + b.bb_test + b.gb_dev + b.gb_test)
        - (a.findings_dev + a.findings_test + a.demo_dev + a.demo_test + a.bb_dev + a.bb_test + a.gb_dev + a.gb_test))
      .map((m) => `<tr><td><b>${esc(m.username)}</b></td>${cols.map(([k]) => `<td>${m[k] || '—'}</td>`).join('')}</tr>`).join('');
    el.innerHTML = `<table>
      <tr><th>成员</th>${cols.map(([, l]) => `<th>${esc(l)}</th>`).join('')}</tr>
      ${rows || emptyRow(cols.length + 1)}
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
  const seq = PG.statsSeq = (PG.statsSeq || 0) + 1; // 同页连续筛选也只有最后一次请求可写回
  setNav('stats'); setCrumb('数据统计');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    PG.statsVendor = PG.statsVendor ?? '';
    const stType = PG.statsType ?? '', stTag = PG.statsTag ?? '';
    const stDev = PG.statsDev ?? '', stTest = PG.statsTest ?? '';
    const [f, stLibs] = await Promise.all([
      api('/api/stats/funnel' + statsQuery()),
      api('/api/libraries'), // 归属方/类型/标签/责任人筛选选项
    ]);
    if (seq !== PG.statsSeq) return;
    loadMemberStats(seq);
    // 任一筛选生效时明确为当前筛选合计，避免仅显示归属方造成口径误解。
    const hasStatsFilter = PG.statsVendor || stType || stTag || stDev || stTest;
    const scopeText = hasStatsFilter ? '当前筛选合计' : isVendor() ? '本方库合计' : '全部库合计';
    const stVendorItem = !isVendor() ? fItem('归属方', `<select id="st_vendor" style="width:auto"><option value="">全部</option><option value="_ours" ${PG.statsVendor === '_ours' ? 'selected' : ''}>平台方</option>${[...new Map(stLibs.filter((l) => l.vendor_id).map((l) => [l.vendor_id, l.vendor_name]))].map(([id, nm]) => `<option value="${id}" ${PG.statsVendor === id ? 'selected' : ''}>${esc(nm)}</option>`).join('')}</select>`) : '';
    const w = f.whitebox, bb = f.blackbox, gb = f.graybox;
    const green = 'linear-gradient(90deg,var(--ok),#4ade80)';
    const purple = 'linear-gradient(90deg,var(--purple),#a78bfa)';
    const red = 'linear-gradient(90deg,var(--bad),#f87171)';
    const stTagOptions = libTagOptions(stLibs);
    if (stTag && !stTagOptions.includes(stTag)) stTagOptions.push(stTag); // 当前值失效时仍可见，不做隐式残留筛选
    const ownerOpts = (field, cur, label) => {
      const values = [...new Set((stLibs || []).map((l) => (l[field] || '').trim()).filter(Boolean))];
      if (cur && !values.includes(cur)) values.push(cur);
      return `<option value="">全部${label}</option>${values.sort((a, b) => a.localeCompare(b, 'zh-CN')).map((v) => `<option value="${esc(v)}" ${cur === v ? 'selected' : ''}>${esc(v)}</option>`).join('')}`;
    };
    const matrixRows = (f.matrix || []).map((m) => `<tr>
      <td class="lib-col">${esc(m.library)}</td><td class="mono mono-cell">${esc(m.batch_label)}</td>
      <td class="mono">${m.bb_total}</td><td class="mono">${m.gb_total}</td><td class="mono">${m.demo_total}</td><td>${m.found}</td>
      <td>${m.valid}</td>
      <td class="mono">${m.case_test_pass}/${m.case_total} · ${m.case_dev_pass}/${m.case_total}</td>
      <td>${m.fix_done}</td><td>${m.verified}</td>
      <td>${m.pr_submitted} / ${m.merged}</td><td>${m.upstream_passed}</td>
    </tr>`).join('');
    renderIntoS(_s, `
      <div class="hint blue" style="display:flex;align-items:center">过程漏斗：扫描 → 确认 → 修复 → 验证 → 合入，黑盒用例 / 灰盒用例 / 白盒用例 / 白盒问题 四线分列，纵览各阶段流转与流失。
        <div class="spacer"></div>
        <button class="btn btn-sm" onclick="startAttachmentExport('blackbox',{vendor:PG.statsVendor})">导出黑盒${PG.statsVendor ? '' : '全量'}</button>
        <button class="btn btn-sm" onclick="startAttachmentExport('graybox',{vendor:PG.statsVendor})" style="margin-left:8px">导出灰盒${PG.statsVendor ? '' : '全量'}</button>
        <button class="btn btn-sm" onclick="startAttachmentExport('demo',{vendor:PG.statsVendor})" style="margin-left:8px">导出Demo${PG.statsVendor ? '' : '全量'}</button>
        <a class="btn btn-sm" href="/api/export/whitebox.xlsx?vendor=${encodeURIComponent(PG.statsVendor)}" style="margin-left:8px">导出白盒${PG.statsVendor ? '' : '全量'}</a></div>
      <div class="card"><div class="card-b" style="display:flex;gap:12px;flex-wrap:wrap;align-items:center">
        ${stVendorItem}
        ${fItem('类型', `<select id="st_type" style="width:auto">${libTypeOpts(stType)}</select>`)}
        ${fItem('标签', `<select id="st_tag" style="width:auto"><option value="">全部标签</option>${stTagOptions.map((t) => `<option value="${esc(t)}" ${stTag === t ? 'selected' : ''}>${esc(t)}</option>`).join('')}</select>`)}
        ${fItem('开发责任人', `<select id="st_dev" style="width:auto;max-width:180px">${ownerOpts('dev_owner', stDev, '开发')}</select>`)}
        ${fItem('测试责任人', `<select id="st_test" style="width:auto;max-width:180px">${ownerOpts('test_owner', stTest, '测试')}</select>`)}
        <button class="btn btn-sm" id="st_clear">清空筛选</button>
      </div></div>
      <div style="display:grid;grid-template-columns:1fr 1fr;gap:16px;align-items:start">
        <div class="card"><div class="card-h"><b>黑盒用例漏斗</b><span class="mono">${bb.total} 用例</span></div><div class="card-b">
          ${funRow('生成用例', bb.total, bb.total)}
          ${funRow('开发通过', bb.dev_pass, bb.total)}
          ${funRow('测试通过', bb.test_pass, bb.total)}
          ${funRow('关联问题', bb.linked_issue, bb.total, red)}
          ${funRow('问题修复完成', bb.fix_done, bb.total)}
          ${funRow('问题验证通过', bb.verified, bb.total)}
          ${funRow('问题已合入', bb.merged, bb.total, purple)}
          ${funRow('问题原库通过', bb.upstream_passed, bb.total, 'var(--ok)')}
        </div></div>
        <div class="card"><div class="card-h"><b>灰盒用例漏斗</b><span class="mono">${gb.total} 用例</span></div><div class="card-b">
          ${funRow('生成用例', gb.total, gb.total)}
          ${funRow('开发通过', gb.dev_pass, gb.total)}
          ${funRow('测试通过', gb.test_pass, gb.total)}
          ${funRow('关联问题', gb.linked_issue, gb.total, red)}
          ${funRow('问题修复完成', gb.fix_done, gb.total)}
          ${funRow('问题验证通过', gb.verified, gb.total)}
          ${funRow('问题已合入', gb.merged, gb.total, purple)}
          ${funRow('问题原库通过', gb.upstream_passed, gb.total, 'var(--ok)')}
        </div></div>
      <div class="card"><div class="card-h"><b>白盒用例漏斗</b><span class="mono">${f.demo.total} 用例</span></div><div class="card-b">
          ${funRow('生成用例', f.demo.total, f.demo.total)}
          ${funRow('开发通过', f.demo.dev_pass, f.demo.total)}
          ${funRow('测试通过', f.demo.test_pass, f.demo.total)}
          ${funRow('关联问题', f.demo.linked_issue, f.demo.total, red)}
          ${funRow('问题修复完成', f.demo.fix_done, f.demo.total)}
          ${funRow('问题验证通过', f.demo.verified, f.demo.total)}
          ${funRow('问题已合入', f.demo.merged, f.demo.total, purple)}
          ${funRow('问题原库通过', f.demo.upstream_passed, f.demo.total, 'var(--ok)')}
        </div></div>
        <div class="card"><div class="card-h"><b>白盒问题漏斗</b><span class="mono">${w.total} 问题 · ${scopeText}</span></div><div class="card-b">
          ${funRow('扫描发现', w.total, w.total)}
          ${funRow('确认有效', w.dev_valid, w.total)}
          ${funRow('挂修复组', w.linked, w.total)}
          ${funRow('修复完成', w.fix_done, w.total)}
          ${funRow('验证通过', w.verified, w.total, green)}
          ${funRow('PR 已提交', w.pr_submitted, w.total, purple)}
          ${funRow('已合入', w.merged, w.total, purple)}
          ${funRow('原库测试通过', w.upstream_passed, w.total, 'var(--ok)')}
        </div></div>
        </div>
      <div class="card" style="grid-column:1/3"><div class="card-h"><b>成员产出</b><span class="mono">双角色确认/执行/验证/录入归因</span><div class="spacer"></div>
      ${['dev','test','all'].map((v) => `<button class="btn btn-sm ${ (PG.statsMbrRole||'all')===v ? 'btn-pri' : ''}" onclick="PG.statsMbrRole='${v}';loadMemberStats()">${{dev:'开发',test:'测试',all:'双角色'}[v]}</button>`).join('')}
    </div><div class="card-b" style="padding:0" id="memberStats"><div class="empty">加载中…</div></div></div>
      <div class="card"><div class="card-h"><b>按库过程矩阵</b><span class="mono">发现 → 确认 → 用例执行 → 修复 → 验证 → 合入 → 原库通过；前四列为各类型条目数（0=上游该阶段无产物）</span></div><div class="card-b" style="padding:0">
      <div class="tbl-wrap"><table>
        <tr><th>库</th><th>批次</th><th>黑盒</th><th>灰盒</th><th>白盒Demo</th><th>白盒问题</th><th>确认有效</th><th>用例通过(测/开)</th><th>修复完成</th><th>验证通过</th><th>PR/合入</th><th>原库通过</th></tr>
        ${matrixRows || emptyRow(12)}
      </table></div>
      </div></div>`);
    if (_s !== PG._seq || seq !== PG.statsSeq) return;
    const stv = document.getElementById('st_vendor');
    if (stv) stv.onchange = () => { PG.statsVendor = stv.value; pageStats(); };
    [['st_type', 'statsType'], ['st_tag', 'statsTag'], ['st_dev', 'statsDev'], ['st_test', 'statsTest']].forEach(([id, key]) => {
      document.getElementById(id).onchange = (ev) => { PG[key] = ev.target.value; pageStats(); };
    });
    document.getElementById('st_clear').onclick = () => {
      PG.statsVendor = PG.statsType = PG.statsTag = PG.statsDev = PG.statsTest = '';
      pageStats();
    };
  } catch (err) { if (seq === PG.statsSeq) pageError(err); }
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
  { key: '_sel', label: '', always: true, thStyle: 'width:32px', render: (l) => isViewer() ? '' : `<input type="checkbox" aria-label="选择 ${esc(l.name)}" ${admSyncSelection().has(l.id) ? 'checked' : ''} ${!l._bs.length || syncTaskBusy() ? 'disabled' : ''} onclick="event.stopPropagation()" onchange="admSyncToggle('${l.id}',this.checked);renderAdmin()">` },
  { key: '_exp', label: '', always: true, thStyle: 'width:28px', render: (l) => `<span style="cursor:pointer;color:var(--sub)">${PG.admExpand[l.id] ? '▾' : '▸'}</span>` },
  { key: 'name', label: '库', sortable: true, sortVal: (l) => l.name, cls: 'lib-col', render: (l) => `<b>${esc(l.name)}</b> ${l.auto_registered ? tag('t-warn', '自动发现·待确认') : ''}<div class="mono" style="font-size:11px">${esc((l.private_repo_url || '').replace(/^https?:\/\//, ''))}</div>` },
  { key: 'vendor', label: '归属方', sortable: true, sortVal: (l) => l.vendor_name || '', render: (l) => l.vendor_name ? tag('t-purple', l.vendor_name) : tag('t-gray', '平台方') },
  { key: 'type', label: '类型', sortable: true, sortVal: (l) => l.project_type || '', render: (l) => l.project_type ? libTypeTag(l.project_type) : '—' },
  { key: 'tags', label: '标签', render: (l) => tagsHTML(l.tags) },
  { key: 'owners', label: '负责人', sortable: true, sortVal: (l) => l.dev_owner || '', render: (l) => ownerCell(l.dev_owner, l.test_owner) },
  { key: 'reviewer', label: '评审人', sortable: true, sortVal: (l) => l.reviewer || '', render: (l) => l.reviewer ? esc(l.reviewer) : '<span class="mono">—</span>' },
  { key: 'batches', label: '批次（同步）', sortable: true, sortVal: (l) => l._bs.length, render: (l) => l._bs.length
    ? `<span class="mono">${l._bs.length} 批</span> ${l._failed ? tag('t-bad', `失败 ${l._failed}/${l._bs.length}`) : syncStatusTag(l._sync)}` : '<span class="mono">无批次</span>' },
  { key: 'last_sync', label: '上次同步', sortable: true, sortVal: (l) => l._lastSync || 0, cls: 'mono muted', render: (l) => fmtTime(l._lastSync) },
  { key: '_act', label: '', always: true, render: (l) => isViewer() ? '' : `
    <button class="btn btn-sm" title="${l._bs.length ? '同步该库全部批次并强制重解析产物' : '该库暂无批次'}" ${syncTaskBusy() || !l._bs.length || l._bs.some((b) => b.sync_status === 'syncing') ? 'disabled' : ''} onclick="event.stopPropagation();runLibSync('${l.id}',this)">${syncTaskBusy() || l._bs.some((b) => b.sync_status === 'syncing') ? '同步中' : '同步'}</button>
    <button class="btn btn-sm" onclick="event.stopPropagation();openAddBatch('${l.id}')">+ 批次</button>
    <button class="btn btn-sm" onclick="event.stopPropagation();openEditLib('${l.id}')">编辑</button>
    <button class="btn btn-sm" onclick="event.stopPropagation();delLib('${l.id}','${jsStr(l.name)}')">删除</button>` },
];
LISTCOLS.admin_libs = { label: 'admin · 库管理（含批次同步）', columns: ADM_COLUMNS.filter((c) => !c.always) };
// ADM_BATCH_COLUMNS 批次管理平铺表（批次视角；库管理卡的补充视图）
const ADM_BATCH_COLUMNS = [
  { key: 'library', label: '库', sortable: true, sortVal: (b) => (b._lib || {}).name || '', cls: 'lib-col', render: (b) => esc((b._lib || {}).name || '—') },
  { key: 'vendor', label: '归属方', sortable: true, sortVal: (b) => (b._lib || {}).vendor_name || '', render: (b) => vendorTag((b._lib || {}).vendor_name) },
  { key: 'branch', label: '分支', sortable: true, sortVal: (b) => b.branch_name, cls: 'mono', render: (b) => `<span class="link btag" title="${esc(b.branch_name)}" onclick="go('#/batch/${b.id}')">${esc(b.branch_name)}</span>${b.auto_registered ? ' ' + tag('t-warn', '待确认') : ''}` },
  { key: 'ver', label: '版本 · 日期', render: (b) => `<span class="mono" style="font-size:11px">${esc(b.framework_version || '—')} · ${esc(b.batch_date || '—')}</span>` },
  { key: 'product_path', label: '产物路径', cls: 'mono mono-cell', render: (b) => esc(b.product_path || '—') },
  { key: 'pushed_by', label: '推送人', sortable: true, sortVal: (b) => b.pushed_by || '', render: (b) => b.pushed_by ? esc(aliasName(b.pushed_by)) : '<span class="mono">—</span>' },
  { key: 'last_synced_at', label: '上次同步', sortable: true, sortVal: (b) => b.last_synced_at || 0, cls: 'mono muted', render: (b) => fmtTime(b.last_synced_at) },
  { key: 'sync_status', label: '状态', sortable: true, sortVal: (b) => b.sync_status || '', render: (b) => syncStatusTag(b.sync_status) },
  { key: 'sync_error', label: '错误', cls: 'mono', title: (b) => b.sync_error || '', render: (b) => `<span style="font-size:11px">${esc((b.sync_error || '—').slice(0, 40))}</span>` },
  { key: '_act', label: '', always: true, render: (b) => isViewer() ? '' : `
    <button class="btn btn-sm" onclick="openEditBatch('${b.id}')">编辑</button>
    <button class="btn btn-sm" onclick="delBatch('${b.id}','${jsStr(b.branch_name)}')">删除</button>
    ${b.sync_status === 'failed' ? `<button class="btn btn-sm" onclick="resetBaseline('${b.id}')">重置基线</button>` : ''}` },
];
LISTCOLS.admin_batches = { label: 'admin · 批次管理', columns: ADM_BATCH_COLUMNS.filter((c) => !c.always) };
// pageAdmin 取数缓存（PG.admSt/admLibs/admGroups）后渲染；展开/筛选/排序只走 renderAdmin() 纯重渲染，不重拉数据不跳滚动。
// 本页只管业务数据（库/批次/同步）；账号/审批/名册在 #/accounts，问题类型枚举在 #/listconf（平台配置）。
// viewer 可看整页但只读（权限 G4）：写按钮全部隐藏（renderAdmin 内 ro 门）。
async function pageAdmin() {
  const _s = PG._seq;
  setNav('admin'); setCrumb('库与批次');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [st, batches, groups, libs] = await Promise.all([
      api('/api/sync/status'), allBatches(), api('/api/fix-groups'), api('/api/libraries'),
    ]);
    PG.admSt = st; PG.admGroups = groups; PG.admLibs = libs; PG.admBatches = batches;
    renderAdmin(_s);
  } catch (err) { pageError(err); }
}
// renderAdmin 纯渲染（数据已在 PG；供展开/筛选/排序复用）
function renderAdmin(_s) {
  _s = _s || PG._seq;
  PG._keepScroll = window.scrollY; // 页内重渲保持滚动位置
  const ro = isViewer(); // viewer 整页只读（权限 G4）：全部写按钮隐藏
  try {
    const st = PG.admSt, libs = PG.admLibs, groups = PG.admGroups, batches = PG.admBatches;
    const precheckFailed = groups.filter((g) => g.ai_precheck_status === 'failed');
    // 卡片折叠状态（库管理/批次管理两卡互折叠，免长滚动）
    PG.admCards = PG.admCards || { libs: true, batches: true };
    const cardToggle = (key) => `<span style="cursor:pointer;color:var(--sub);margin-right:6px;user-select:none"
      onclick="PG.admCards.${key}=!PG.admCards.${key};renderAdmin()">${PG.admCards[key] ? '▾' : '▸'}</span>`;
    // 批次平铺视图数据：挂库信息 + 筛选（归属方/库类型/框架版本/同步状态/待确认/关键字）
    const abf = PG.admBatchFilter || (PG.admBatchFilter = { vendor: '', type: '', ver: '', status: '', auto: '', q: '', sort: '', desc: false });
    const libById = {}; libs.forEach((l) => { libById[l.id] = l; });
    batches.forEach((b) => { b._lib = libById[b.library_id] || {}; });
    const viewBatches = batches.filter((b) =>
      matchVendor(b._lib, abf.vendor) &&
      (!abf.type || b._lib.project_type === abf.type) &&
      (!abf.ver || (b.framework_version || '') === abf.ver) &&
      (!abf.status || b.sync_status === abf.status) &&
      (!abf.auto || (abf.auto === 'yes' ? !!b.auto_registered : !b.auto_registered)) &&
      (!abf.q || ((b._lib.name || '') + ' ' + (b.branch_name || '') + ' ' + (b.pushed_by || '')).toLowerCase().includes(abf.q.toLowerCase())));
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
    // 筛选（类型 + 归属方 + 同步状态 + 标签 + 待确认 + 关键字）
    const alf = PG.admLibFilter || (PG.admLibFilter = { type: '', vendor: '', status: '', tags: [], auto: '', q: '', sort: '', desc: false });
    if (!Array.isArray(alf.tags)) alf.tags = [];
    const viewLibs = libs.filter((l) =>
      (!alf.type || l.project_type === alf.type) &&
      (!alf.vendor || (alf.vendor === '_ours' ? !l.vendor_name : (l.vendor_name || '') === alf.vendor)) &&
      (!alf.status || l._bs.some((b) => b.sync_status === alf.status)) &&
      (!alf.tags.length || alf.tags.some((t) => (l.tags || '').split(',').map((x) => x.trim()).includes(t))) &&
      (!alf.auto || (alf.auto === 'yes' ? !!l.auto_registered : !l.auto_registered)) &&
      (!alf.q || (l.name + ' ' + (l.private_repo_url || '') + ' ' + (l.dev_owner || '') + ' ' + (l.test_owner || '') + ' ' + (l.reviewer || '') +
        ' ' + l._bs.map((b) => b.branch_name).join(' ')).toLowerCase().includes(alf.q.toLowerCase())));
    PG.admViewLibIDs = viewLibs.filter((l) => l._bs.length).map((l) => l.id);
    const selectedCount = admSyncSelectedIDs().length;
    const libraryBatch = st.library_batch || {};
    const syncText = st.running ? '全量同步中…' : libraryBatch.running ? `批量 ${libraryBatch.completed || 0}/${libraryBatch.total || 0} · ${libraryBatch.current_library || ''}` : '空闲';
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
      <td style="white-space:nowrap">${ro ? '' : `
        <button class="btn btn-sm" onclick="openEditBatch('${b.id}')">编辑</button>
        <button class="btn btn-sm" onclick="delBatch('${b.id}','${jsStr(b.branch_name)}')">删除</button>
        ${b.sync_status === 'failed' ? `<button class="btn btn-sm" onclick="resetBaseline('${b.id}')">重置基线</button>` : ''}`}</td>
    </tr>`;
    const rows = applyClientSort(viewLibs, ADM_COLUMNS, alf).map((l) => {
      let h = `<tr style="cursor:pointer" onclick="PG.admExpand['${l.id}']=!PG.admExpand['${l.id}'];renderAdmin()">${cols.map((c) =>
        `<td class="${c.cls || ''}">${c.render(l)}</td>`).join('')}</tr>`;
      if (PG.admExpand[l.id]) {
        const bRows = l._bs.filter((b) => !alf.status || b.sync_status === alf.status);
        h += `<tr><td colspan="${cols.length}" style="padding:0"><table style="width:100%">
          <tr style="background:var(--gray-bg)"><th colspan="2">分支</th><th>版本 · 日期 · 产物路径</th><th>推送人</th><th>上次同步</th><th>状态</th><th>错误</th><th></th></tr>
          ${bRows.map(batchRow).join('') || '<tr><td class="empty" colspan="8">无批次（点行尾「+ 批次」登记）</td></tr>'}</table></td></tr>`;
      }
      return h;
    }).join('');
    renderIntoS(_s, `
      ${pendingAuto ? `<div class="hint">有 <b>${pendingAuto}</b> 条自动发现注册的库/批次待人工确认（行内黄色标记；编辑保存即确认，确认前数据照常同步解析）。</div>` : ''}
      ${st.last_error ? errHint('上次同步错误：' + st.last_error) : ''}
      ${precheckFailed.length && !ro ? `<div class="hint" style="display:flex;align-items:center">⚠ AI 预审 ${precheckFailed.length} 组失败（${precheckFailed.map((g) => esc(g.title)).join('、')}）：可批量重试或逐组在详情页重试。
        <div class="spacer"></div><button class="btn btn-sm btn-pri" onclick="retryAllPrecheck()">重试全部失败预审</button></div>` : ''}
      ${libraryBatch.completed ? `<div class="hint">最近批量同步：成功 ${libraryBatch.succeeded || 0} · 失败 ${libraryBatch.failed || 0} · 共 ${libraryBatch.total || 0} 库</div>` : ''}
      <div class="card">
        <div class="card-h">${cardToggle('libs')}<b>库管理</b>
          <span class="mono" style="font-weight:400">${syncText} · 已选 ${selectedCount} · 间隔 ${esc(st.interval || '')} · 上次 ${fmtTime(st.last_run_at)} · ${viewLibs.length} / ${libs.length} 库</span>
          <div class="spacer"></div>
          ${ro ? '' : `<button class="btn btn-sm" ${syncTaskBusy() || !PG.admViewLibIDs.length ? 'disabled' : ''} onclick="admSyncToggleFiltered(true);renderAdmin()">全选筛选</button>
          <button class="btn btn-sm" ${syncTaskBusy() || !selectedCount ? 'disabled' : ''} onclick="admSyncToggleFiltered(false);renderAdmin()">清空选择</button>
          <button class="btn btn-sm btn-pri" ${syncTaskBusy() || !selectedCount ? 'disabled' : ''} onclick="runSelectedLibSync()">同步选中（${selectedCount}）</button>
          <button class="btn btn-sm" onclick="openAddLib()">+ 注册库</button>
          <button class="btn btn-sm" ${syncTaskBusy() ? 'disabled' : ''} onclick="runSync()">${syncTaskBusy() ? '同步中' : '立即同步'}</button>`}
        </div>
        ${PG.admCards.libs ? `<div class="card-b" style="padding:0">
          <div style="padding:10px 12px 0">
            <div class="filter-bar">
              ${fItem('类型', `<select style="width:auto" onchange="PG.admLibFilter.type=this.value;renderAdmin()">${libTypeOpts(alf.type)}</select>`)}
              ${fItem('归属方', `<select style="width:auto" onchange="PG.admLibFilter.vendor=this.value;renderAdmin()">
                <option value="">全部</option><option value="_ours" ${alf.vendor === '_ours' ? 'selected' : ''}>平台方</option>${[...new Set(libs.map((l) => l.vendor_name).filter(Boolean))].map((v) => `<option value="${esc(v)}" ${alf.vendor === v ? 'selected' : ''}>${esc(v)}</option>`).join('')}</select>`)}
              ${fItem('同步状态', `<select style="width:auto" onchange="PG.admLibFilter.status=this.value;renderAdmin()">
                <option value="">全部</option>${[['ok', '正常'], ['syncing', '同步中'], ['failed', '失败'], ['pending', '待同步']].map(([v, t]) => `<option value="${v}" ${v === alf.status ? 'selected' : ''}>${t}</option>`).join('')}</select>`)}
              ${fItem('标签', `<select style="width:auto" onchange="PG.admLibFilter.tags=this.value?[this.value]:[];renderAdmin()">
                <option value="">全部</option>${libTagOptions(libs).map((t) => `<option value="${esc(t)}" ${alf.tags[0] === t ? 'selected' : ''}>${esc(t)}</option>`).join('')}</select>`)}
              ${fItem('登记来源', `<select style="width:auto" onchange="PG.admLibFilter.auto=this.value;renderAdmin()">
                <option value="">全部</option><option value="yes" ${alf.auto === 'yes' ? 'selected' : ''}>自动发现·待确认</option><option value="no" ${alf.auto === 'no' ? 'selected' : ''}>人工登记</option></select>`)}
              ${fItem('关键字', `<input type="text" placeholder="库名/地址/负责人/分支" style="width:180px" value="${esc(alf.q)}" id="admLibQ">`)}
              <div class="f-actions"><button class="btn btn-sm" onclick="PG.admLibFilter={type:'',vendor:'',status:'',tags:[],auto:'',q:'',sort:'',desc:false};renderAdmin()">清空</button></div>
            </div>
          </div>
          <div id="admLibBox" class="tbl-wrap"><table><tr>${thRow}</tr>${rows || `<tr><td colspan="${cols.length}" class="empty">暂无数据</td></tr>`}</table></div>
        </div>` : ''}
      </div>
      <div class="card">
        <div class="card-h">${cardToggle('batches')}<b>批次管理</b>
          <span class="mono" style="font-weight:400">批次视角平铺 · ${viewBatches.length} / ${batches.length} 批次</span></div>
        ${PG.admCards.batches ? `<div class="card-b" style="padding:0">
          <div style="padding:10px 12px 0">
            <div class="filter-bar">
              ${fItem('归属方', `<select id="ab_vendor" style="width:auto" onchange="PG.admBatchFilter.vendor=this.value;renderAdmin()">
                <option value="">全部</option><option value="_ours" ${abf.vendor === '_ours' ? 'selected' : ''}>平台方</option>${[...new Set(libs.map((l) => l.vendor_name).filter(Boolean))].map((v) => `<option value="${esc(v)}" ${abf.vendor === v ? 'selected' : ''}>${esc(v)}</option>`).join('')}</select>`)}
              ${fItem('库类型', `<select style="width:auto" onchange="PG.admBatchFilter.type=this.value;renderAdmin()">${libTypeOpts(abf.type)}</select>`)}
              ${fItem('框架版本', `<select style="width:auto" onchange="PG.admBatchFilter.ver=this.value;renderAdmin()">
                <option value="">全部</option>${[...new Set(batches.map((b) => b.framework_version).filter(Boolean))].sort().map((v) => `<option value="${esc(v)}" ${abf.ver === v ? 'selected' : ''}>${esc(v)}</option>`).join('')}</select>`)}
              ${fItem('同步状态', `<select id="ab_status" style="width:auto" onchange="PG.admBatchFilter.status=this.value;renderAdmin()">
                <option value="">全部</option>${[['ok', '正常'], ['syncing', '同步中'], ['failed', '失败'], ['pending', '待同步']].map(([v, t]) => `<option value="${v}" ${abf.status === v ? 'selected' : ''}>${t}</option>`).join('')}</select>`)}
              ${fItem('登记来源', `<select style="width:auto" onchange="PG.admBatchFilter.auto=this.value;renderAdmin()">
                <option value="">全部</option><option value="yes" ${abf.auto === 'yes' ? 'selected' : ''}>自动登记·待确认</option><option value="no" ${abf.auto === 'no' ? 'selected' : ''}>人工登记</option></select>`)}
              ${fItem('关键字', `<input type="text" placeholder="库名/分支/推送人" style="width:170px" value="${esc(abf.q)}" id="admBatchQ">`)}
              <div class="f-actions"><button class="btn btn-sm" onclick="PG.admBatchFilter={vendor:'',type:'',ver:'',status:'',auto:'',q:'',sort:'',desc:false};renderAdmin()">清空</button></div>
            </div>
          </div>
          <div id="admBatchBox">${tableHTML('admin_batches', ADM_BATCH_COLUMNS, applyClientSort(viewBatches, ADM_BATCH_COLUMNS, abf), abf)}</div>
        </div>` : ''}
      </div>`);
    if (_s !== PG._seq) return;
    // 卡片折叠时对应区域不渲染，绑定需判空
    const lb = document.getElementById('admLibBox');
    if (lb) {
      bindSort(lb, alf, renderAdmin);
      bindEnter(['admLibQ'], () => { PG.admLibFilter.q = document.getElementById('admLibQ').value; renderAdmin(); });
    }
    const bb = document.getElementById('admBatchBox');
    if (bb) {
      bindSort(bb, abf, renderAdmin);
      bindEnter(['admBatchQ'], () => { PG.admBatchFilter.q = document.getElementById('admBatchQ').value; renderAdmin(); });
    }
  } catch (err) { pageError(err); }
}

// ==================== 账号管理 #/accounts（admin 全权 / viewer 只读） ====================
// 供应商公司 + 账号 CRUD + 平台方申请审批 + 账户映射（人员名册）。供应商管理员的本方版本在 #/vacct。
async function pageAccounts() {
  const _s = PG._seq;
  PG._aliasRefresh = pageAccounts; // 账户映射保存后的刷新回调
  setNav('accounts'); setCrumb('账号管理');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    // 本页仅 admin/viewer 可进（路由守卫），三接口已对 viewer 放开只读
    const [users, vendors, reqs] = await Promise.all([
      api('/api/admin/users'), api('/api/admin/vendors'), api('/api/admin/account-requests'),
    ]);
    PG.admUsers = users; PG.admVendors = vendors; PG.admReqs = reqs;
    renderAccounts(_s);
  } catch (err) { pageError(err); }
}
function renderAccounts(_s) {
  _s = _s || PG._seq;
  const ro = !isAdmin(); // viewer 只读
  const admUsers0 = PG.admUsers || [], admVendors = PG.admVendors || [], admReqs = PG.admReqs || [];
  // 账号关键字筛选（用户名/归属公司/角色；组计数同步收敛）
  const aq = (PG.acctQ || '').toLowerCase();
  const roleText = { admin: '管理员 admin', viewer: '只读 viewer', dev: '开发 dev', test: '测试 test', vendor_admin: '供应商管理员 vendor_admin' };
  const admUsers = !aq ? admUsers0 : admUsers0.filter((u) =>
    ((u.username || '') + ' ' + (u.vendor_name || '') + ' ' + (roleText[u.role] || u.role || '') + ' ' + (u.created_by || '')).toLowerCase().includes(aq));
  const pendingReqs = admReqs.filter((x) => x.status === 'pending');
  // 角色下拉候选按归属区分（vendor_admin 仅供应商；admin/viewer 仅平台方）
  const roleOptsHTML = (org, cur) => (org === 'vendor' ? ['vendor_admin', 'dev', 'test'] : ['admin', 'viewer', 'dev', 'test'])
    .map((r) => `<option value="${r}" ${r === cur ? 'selected' : ''}>${roleName(r)}</option>`).join('');
  // 账号按归属分组：平台方 + 各供应商公司；组头显示组织 ID 与账号数，点击展开成员（默认收起）
  PG.acctExpand = PG.acctExpand || {};
  const groups = [{ key: 'ours', name: '平台方', seq: '0', users: admUsers.filter((u) => u.org !== 'vendor') }];
  admVendors.forEach((v) => groups.push({ key: v.id, name: v.name, seq: v.seq, users: admUsers.filter((u) => u.vendor_id === v.id) }));
  const known = new Set(admVendors.map((v) => v.id));
  const orphan = admUsers.filter((u) => u.org === 'vendor' && !known.has(u.vendor_id));
  if (orphan.length) groups.push({ key: '_orphan', name: (orphan[0].vendor_name || '供应商') + '（公司已删除）', seq: '—', users: orphan });
  const userRow = (u) => `<tr>
      <td style="padding-left:26px"><b>${esc(u.username)}</b>${u.username === me.username ? ' ' + tag('t-gray', '我') : ''}</td>
      <td>${u.username === me.username || ro ? esc(roleName(u.role))
        : `<select onchange="admSetRole('${u.id}',this.value)">${roleOptsHTML(u.org, u.role)}</select>`}</td>
      <td>${u.disabled_at ? tag('t-bad', '已停用') : u.must_change_pw ? tag('t-warn', '待改密') : tag('t-ok', '正常')}</td>
      <td class="mono">${esc(u.created_by || '—')}</td>
      <td class="mono">${fmtTime(u.created_at)}</td>
      <td style="white-space:nowrap">${ro ? '' : `
        <button class="btn btn-sm" onclick="admResetPw('${u.id}','${jsStr(u.username)}')">重置密码</button>
        ${u.username !== me.username ? (u.disabled_at
          ? `<button class="btn btn-sm" onclick="admSetDisabled('${u.id}',false)">启用</button>`
          : `<button class="btn btn-sm" onclick="admSetDisabled('${u.id}',true)">停用</button>`) : ''}`}</td>
    </tr>`;
  const groupHTML = (g) => {
    const open = !!PG.acctExpand[g.key] || !!PG.acctQ; // 筛选时自动展开组让命中可见
    return `<div style="border-bottom:1px solid var(--line)">
      <div style="display:flex;align-items:center;gap:8px;padding:10px 12px;cursor:pointer;user-select:none" onclick="PG.acctExpand['${g.key}']=!PG.acctExpand['${g.key}'];renderAccounts()">
        <span class="mono" style="width:14px">${open ? '▾' : '▸'}</span>
        ${g.key === 'ours' ? tag('t-pri', '平台方') : tag('t-purple', esc(g.name))}
        <span class="mono" style="font-size:12px">组织 ID ${esc(String(g.seq))}</span>
        <div class="spacer"></div>
        <span class="mono" style="font-size:12px">${g.users.length} 个账户</span>
      </div>
      ${open ? `<table>
        <tr><th>用户名</th><th>角色</th><th>状态</th><th>创建人</th><th>创建时间</th><th></th></tr>
        ${g.users.map(userRow).join('') || '<tr><td colspan="6" class="empty">暂无账户</td></tr>'}
      </table>` : ''}
    </div>`;
  };
  renderIntoS(_s, `
    <div class="card">
      <div class="card-h"><b>账号管理</b><span class="mono" style="font-weight:400">按归属分组，点击组头展开；新建账号首登强制改密；停用即时断连</span><div class="spacer"></div>
        <input type="text" id="acctQ" placeholder="筛用户名/归属/角色" style="width:170px" value="${esc(PG.acctQ || '')}">
        ${ro ? '' : `<button class="btn btn-sm" onclick="openCreateVendor()">+ 供应商公司</button>
        <button class="btn btn-sm" onclick="openCreateUser()">+ 新建账号</button>`}</div>
      <div class="card-b" style="padding:0">
        ${groups.map(groupHTML).join('')}
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">
          组织 ID（申请页填）：平台方 <b class="mono">0</b>${admVendors.map((v) => ` · ${esc(v.name)} <b class="mono">${v.seq}</b>`).join('')}
        </div>
      </div>
    </div>
    <div class="card">
      <div class="card-h"><b>账号审批</b><span class="mono" style="font-weight:400">全部申请（平台方 + 各供应商；通过即按申请人自填密码建号）</span>
        ${pendingReqs.length ? tag('t-warn', `${pendingReqs.length} 待审批`) : ''}</div>
      <div class="card-b" style="padding:0">
      <table>
        <tr><th>用户名</th><th>归属</th><th>角色</th><th>理由</th><th>申请时间</th><th>状态</th><th></th></tr>
        ${admReqs.map((q) => `<tr>
          <td><b>${esc(q.username)}</b></td>
          <td>${q.org === 'vendor' ? tag('t-purple', esc(q.vendor_name || '供应商')) : tag('t-pri', '平台方')}</td>
          <td>${esc(roleName(q.role))}</td>
          <td class="desc-cell" title="${esc(q.reason || '')}"><div class="clamp2">${esc(q.reason || '—')}</div></td>
          <td class="mono">${fmtTime(q.created_at)}</td>
          <td>${q.status === 'pending' ? tag('t-warn', '待审批') : q.status === 'approved' ? tag('t-ok', '已通过') : tag('t-bad', '已驳回')}${q.reject_reason ? ` <span class="mono" title="${esc(q.reject_reason)}">ⓘ</span>` : ''}</td>
          <td style="white-space:nowrap">${q.status === 'pending'
            ? (ro ? '<span class="mono">—</span>' : `<button class="btn btn-sm btn-pri" onclick="admApprove('${q.id}')">通过</button>
               <button class="btn btn-sm" onclick="admReject('${q.id}')">驳回</button>`)
            : `<span class="mono">${esc(q.reviewer || '—')}</span>`}</td>
        </tr>`).join('') || emptyRow(7)}
      </table>
      </div>
    </div>
    <div class="card">
      <div class="card-h"><b>账户映射</b><span class="mono" style="font-weight:400">GitCode login / git author → 平台用户名（作者列与统计按此显示）</span><div class="spacer"></div>
        ${ro ? '' : `<button class="btn btn-sm" onclick="openEditAlias('')">+ 新增映射</button>`}</div>
      <div class="card-b" style="padding:0">
      <table>
        <tr><th>平台用户名</th><th>归属</th><th>GitCode 登录名</th><th>git author</th><th>备注</th><th></th></tr>
        ${(PG.aliases || []).map((a) => `<tr>
          <td><b>${esc(a.platform_username)}</b></td>
          <td>${a.org === 'vendor' ? tag('t-purple', esc(aliasVendorName(a.vendor_id))) : tag('t-pri', '平台方')}</td>
          <td class="mono">${esc(a.gitcode_login || '—')}</td>
          <td class="mono">${esc(a.git_author || '—')}</td>
          <td class="mono">${esc(a.note || '—')}</td>
          <td style="white-space:nowrap">${ro ? '' : `
            <button class="btn btn-sm" onclick="openEditAlias('${a.id}')">编辑</button>
            <button class="btn btn-sm" onclick="delAlias('${a.id}','${jsStr(a.platform_username)}')">删除</button>`}</td>
        </tr>`).join('') || emptyRow(6)}
      </table>
      <div style="padding:8px 12px;font-size:12px;color:var(--sub)">映射只影响展示与统计口径；PR 白名单仍在 config（sync.pr_author_whitelist），不在此配置。</div>
      </div>
    </div>`);
  // 账号关键字筛选（回车生效；筛选时组自动展开）
  const acctQ = document.getElementById('acctQ');
  if (acctQ) acctQ.onkeydown = (e) => { if (e.key === 'Enter') { PG.acctQ = acctQ.value.trim(); renderAccounts(); } };
}
// ---------- 账号管理动作（#/accounts 账号/审批卡 + 供应商管理员页共用） ----------
// admSetRole 改角色（admin；后端做阵营×角色联动校验）
async function admSetRole(id, role) {
  try { await apiPut(`/api/admin/users/${id}`, { role }); pageAccounts(); }
  catch (err) { alert(err.message); pageAccounts(); }
}
async function admSetDisabled(id, disabled) {
  if (disabled && !confirm('停用该账号？其已登录会话将立即失效。')) return;
  try { await apiPut(`/api/admin/users/${id}`, { disabled }); pageAccounts(); }
  catch (err) { alert(err.message); }
}
// admResetPw 重置密码：返回临时密码仅此一次展示，用户首登强制改密
async function admResetPw(id, username) {
  if (!confirm(`重置「${username}」的密码？将生成临时密码并要求首登改密。`)) return;
  try {
    const r = await apiPut(`/api/admin/users/${id}`, { reset_password: true });
    showTempPassword(`已重置「${username}」的密码`, r.temp_password);
    pageAccounts();
  } catch (err) { alert(err.message); }
}
// openCreateUser 新建账号弹窗（admin 可建全部角色；密码留空=生成临时密码）
function openCreateUser() {
  const vendors = PG.admVendors || [];
  openModal(`
    <div class="modal-h"><b>新建账号</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>用户名</label><input type="text" id="cu_user" placeholder="姓名（登录用）"></div>
      <div class="f-row"><label>归属</label><select id="cu_org" onchange="cuOrgChange()">
        <option value="ours">平台方</option><option value="vendor">供应商</option></select></div>
      <div class="f-row hidden" id="cu_vendor_row"><label>供应商公司</label><select id="cu_vendor">
        ${vendors.map((v) => `<option value="${v.id}">${esc(v.name)}（组织 ID ${v.seq}）</option>`).join('')}</select></div>
      <div class="f-row"><label>角色</label><select id="cu_role"></select></div>
      <div class="f-row"><label>密码（留空=生成临时密码）</label><input type="text" id="cu_pw" placeholder="至少 8 位；首登强制改密"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitCreateUser()">创建</button></div>`);
  cuOrgChange();
}
function cuOrgChange() {
  const org = document.getElementById('cu_org').value;
  document.getElementById('cu_vendor_row').classList.toggle('hidden', org !== 'vendor');
  const roles = org === 'vendor' ? ['vendor_admin', 'dev', 'test'] : ['admin', 'viewer', 'dev', 'test'];
  document.getElementById('cu_role').innerHTML = roles.map((r) => `<option value="${r}">${roleName(r)}</option>`).join('');
}
async function submitCreateUser() {
  const v = (x) => document.getElementById(x).value.trim();
  try {
    const r = await apiPost('/api/admin/users', {
      username: v('cu_user'), org: document.getElementById('cu_org').value,
      vendor_id: document.getElementById('cu_org').value === 'vendor' ? document.getElementById('cu_vendor').value : '',
      role: document.getElementById('cu_role').value, password: v('cu_pw'),
    });
    closeModal();
    if (r.temp_password) showTempPassword(`账号「${v('cu_user')}」已创建`, r.temp_password);
    pageAccounts();
  } catch (err) { alert(err.message); }
}
function openCreateVendor() {
  openModal(`
    <div class="modal-h"><b>新建供应商公司</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>公司名称</label><input type="text" id="cv_name"></div>
      <div class="hint">创建后自动分配数字组织 ID（申请页用）。</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitCreateVendor()">创建</button></div>`);
}
async function submitCreateVendor() {
  try {
    const v = await apiPost('/api/admin/vendors', { name: document.getElementById('cv_name').value.trim() });
    closeModal();
    alert(`已创建「${v.name}」，组织 ID：${v.seq}`);
    pageAccounts();
  } catch (err) { alert(err.message); }
}
// 审批（admin=我方申请；scope='vendor' 时走 /api/vendor 端点=供应商管理员审本方申请）
async function admApprove(id, scope) {
  if (!confirm('通过该申请？将以申请人自填密码直接创建账号。')) return;
  try { await apiPost(`/api/${scope === 'vendor' ? 'vendor' : 'admin'}/account-requests/${id}/approve`); route(); }
  catch (err) { alert(err.message); }
}
async function admReject(id, scope) {
  const reason = prompt('驳回原因（申请人可见）：');
  if (!reason) return;
  try { await apiPost(`/api/${scope === 'vendor' ? 'vendor' : 'admin'}/account-requests/${id}/reject`, { reason }); route(); }
  catch (err) { alert(err.message); }
}

// ==================== 供应商管理员：本方账号 #/vacct ====================
async function pageVendorAcct() {
  const _s = PG._seq;
  PG._aliasRefresh = pageVendorAcct; // 账户映射保存后的刷新回调
  setNav('vacct'); setCrumb('账号管理（本方）');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const [users, reqs, libs] = await Promise.all([
      api('/api/vendor/users'), api('/api/vendor/account-requests'), api('/api/libraries').catch(() => []),
    ]);
    PG.vaUsers = users; PG.vaReqs = reqs; PG.vaLibs = libs;
    const pending = reqs.filter((x) => x.status === 'pending').length;
    // 本方人员名册（user_aliases 归属=本方供应商的行；/api/user-aliases 对我方∪本方下发，这里只显示本方）
    const ownAliases = (PG.aliases || []).filter((a) => a.org === 'vendor' && a.vendor_id === me.vendor_id);
    renderIntoS(_s, `
      <div class="card">
        <div class="card-h"><b>本方人员名册</b><span class="mono" style="font-weight:400">GitCode login / git author ↔ 姓名；修复 commit 与 PR 白名单按此归属匹配</span><div class="spacer"></div>
          <button class="btn btn-sm" onclick="openEditAlias('')">+ 新增人员</button></div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>姓名</th><th>GitCode 登录名</th><th>git author</th><th>备注</th><th></th></tr>
          ${ownAliases.map((a) => `<tr>
            <td><b>${esc(a.platform_username)}</b></td>
            <td class="mono">${esc(a.gitcode_login || '—')}</td>
            <td class="mono">${esc(a.git_author || '—')}</td>
            <td class="mono">${esc(a.note || '—')}</td>
            <td style="white-space:nowrap">
              <button class="btn btn-sm" onclick="openEditAlias('${a.id}')">编辑</button>
              <button class="btn btn-sm" onclick="delAlias('${a.id}','${jsStr(a.platform_username)}')">删除</button></td>
          </tr>`).join('') || emptyRow(5)}
        </table>
        <div style="padding:8px 12px;font-size:12px;color:var(--sub)">名册是「收不收」的过滤器与归因名册：本方库上非名册人员的修复 commit / PR 不会被平台收取。</div>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>账号审批（本方）</b>${pending ? tag('t-warn', `${pending} 待审批`) : ''}</div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>用户名</th><th>角色</th><th>理由</th><th>申请时间</th><th>状态</th><th></th></tr>
          ${reqs.map((q) => `<tr>
            <td><b>${esc(q.username)}</b></td>
            <td>${esc(roleName(q.role))}</td>
            <td class="desc-cell" title="${esc(q.reason || '')}"><div class="clamp2">${esc(q.reason || '—')}</div></td>
            <td class="mono">${fmtTime(q.created_at)}</td>
            <td>${q.status === 'pending' ? tag('t-warn', '待审批') : q.status === 'approved' ? tag('t-ok', '已通过') : tag('t-bad', '已驳回')}${q.reject_reason ? ` <span class="mono" title="${esc(q.reject_reason)}">ⓘ</span>` : ''}</td>
            <td style="white-space:nowrap">${q.status === 'pending'
              ? `<button class="btn btn-sm btn-pri" onclick="admApprove('${q.id}','vendor')">通过</button>
                 <button class="btn btn-sm" onclick="admReject('${q.id}','vendor')">驳回</button>`
              : `<span class="mono">${esc(q.reviewer || '—')}</span>`}</td>
          </tr>`).join('') || emptyRow(6)}
        </table>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>本方账号（dev/test）</b><span class="mono" style="font-weight:400">新建首登强制改密；停用即时断连</span><div class="spacer"></div>
          <button class="btn btn-sm" onclick="openVaCreateUser()">+ 新建账号</button></div>
        <div class="card-b" style="padding:0">
        <table>
          <tr><th>用户名</th><th>角色</th><th>状态</th><th>创建人</th><th>创建时间</th><th></th></tr>
          ${users.map((u) => `<tr>
            <td><b>${esc(u.username)}</b></td>
            <td>${esc(roleName(u.role))}</td>
            <td>${u.disabled_at ? tag('t-bad', '已停用') : u.must_change_pw ? tag('t-warn', '待改密') : tag('t-ok', '正常')}</td>
            <td class="mono">${esc(u.created_by || '—')}</td>
            <td class="mono">${fmtTime(u.created_at)}</td>
            <td style="white-space:nowrap">
              <button class="btn btn-sm" onclick="vaResetPw('${u.id}','${jsStr(u.username)}')">重置密码</button>
              ${u.disabled_at
                ? `<button class="btn btn-sm" onclick="vaSetDisabled('${u.id}',false)">启用</button>`
                : `<button class="btn btn-sm" onclick="vaSetDisabled('${u.id}',true)">停用</button>`}</td>
          </tr>`).join('') || emptyRow(6)}
        </table>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>责任人指派（本方库）</b><span class="mono" style="font-weight:400">勾选库后统一填写，保存即生效</span></div>
        <div class="card-b">
          ${libs.length ? `
          <div style="display:flex;gap:12px;margin-bottom:10px;flex-wrap:wrap">
            <div class="f"><label>开发负责人</label><input type="text" id="va_dev" style="width:160px"></div>
            <div class="f"><label>测试负责人</label><input type="text" id="va_test" style="width:160px"></div>
            <div class="f-actions" style="align-self:flex-end"><button class="btn btn-pri btn-sm" onclick="vaAssignOwners()">保存指派</button></div>
          </div>
          <table>
            <tr><th style="width:30px"><input type="checkbox" id="vaAll" title="全选本方库"></th><th>库</th><th>当前开发</th><th>当前测试</th></tr>
            ${libs.map((l) => `<tr>
              <td><input type="checkbox" class="va-libchk" value="${l.id}"></td>
              <td><b>${esc(l.name)}</b></td>
              <td class="mono">${esc(l.dev_owner || '—')}</td>
              <td class="mono">${esc(l.test_owner || '—')}</td></tr>`).join('')}
          </table>` : '<div class="empty">暂无分配到本方的库</div>'}
        </div>
      </div>`);
    // 全选本方库（责任人指派卡）
    const vaAll = document.getElementById('vaAll');
    if (vaAll) vaAll.onchange = () =>
      document.querySelectorAll('.va-libchk').forEach((b) => { b.checked = vaAll.checked; });
  } catch (err) { pageError(err); }
}
// vaAssignOwners 供应商管理员指派本方库责任人（assign-owners 已降权：后端逐库校验归属）
async function vaAssignOwners() {
  const ids = [...document.querySelectorAll('.va-libchk:checked')].map((c) => c.value);
  if (!ids.length) return alert('先勾选要指派的库');
  const dev = document.getElementById('va_dev').value.trim();
  const test = document.getElementById('va_test').value.trim();
  if (!dev && !test) return alert('至少填一个负责人');
  try {
    const r = await apiPost('/api/libraries/assign-owners', { library_ids: ids, dev_owner: dev, test_owner: test });
    alert(`已委派 ${r.assigned} 个库`); pageVendorAcct();
  } catch (err) { alert(err.message); }
}
function openVaCreateUser() {
  openModal(`
    <div class="modal-h"><b>新建本方账号</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>用户名</label><input type="text" id="vu_user" placeholder="姓名（登录用）"></div>
      <div class="f-row"><label>角色</label><select id="vu_role">
        <option value="dev">开发</option><option value="test">测试</option></select></div>
      <div class="f-row"><label>密码（留空=生成临时密码）</label><input type="text" id="vu_pw" placeholder="至少 8 位；首登强制改密"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitVaCreateUser()">创建</button></div>`);
}
async function submitVaCreateUser() {
  const v = (x) => document.getElementById(x).value.trim();
  try {
    const r = await apiPost('/api/vendor/users', {
      username: v('vu_user'), role: document.getElementById('vu_role').value, password: v('vu_pw'),
    });
    closeModal();
    if (r.temp_password) showTempPassword(`账号「${v('vu_user')}」已创建`, r.temp_password);
    pageVendorAcct();
  } catch (err) { alert(err.message); }
}
async function vaSetDisabled(id, disabled) {
  if (disabled && !confirm('停用该账号？其已登录会话将立即失效。')) return;
  try { await apiPut(`/api/vendor/users/${id}`, { disabled }); pageVendorAcct(); }
  catch (err) { alert(err.message); }
}
async function vaResetPw(id, username) {
  if (!confirm(`重置「${username}」的密码？将生成临时密码并要求首登改密。`)) return;
  try {
    const r = await apiPut(`/api/vendor/users/${id}`, { reset_password: true });
    showTempPassword(`已重置「${username}」的密码`, r.temp_password);
    pageVendorAcct();
  } catch (err) { alert(err.message); }
}

// 库编辑弹窗（复用注册表单字段，预填；默认验收批次下拉=该库全部批次）
async function openEditLib(id) {
  const [l, batches] = await Promise.all([api(`/api/libraries/${id}`), api(`/api/libraries/${id}/batches`)]);
  const batchOpts = ['<option value="">未设置（验收页自动挑选显示）</option>']
    .concat(batches.map((b) => `<option value="${b.id}" ${b.id === l.default_batch_id ? 'selected' : ''}>${esc(b.branch_name)}${b.framework_version ? `（${esc(b.framework_version)}）` : ''}</option>`));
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
        <div class="f-row"><label>评审人</label><input type="text" id="el_reviewer" value="${esc(l.reviewer || '')}"></div>
        <div class="f-row"><label>默认验收批次</label><select id="el_defbatch">${batchOpts.join('')}</select></div>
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
      project_type: document.getElementById('el_type').value, tags: v('el_tags'), dev_owner: v('el_dev'), test_owner: v('el_test'), reviewer: v('el_reviewer'),
      default_batch_id: document.getElementById('el_defbatch').value,
    });
    closeModal(); pageAdmin();
  } catch (err) { alert(err.message); }
}
async function delLib(id, name) {
  if (!confirm(`删除库「${name}」？将级联软删其全部批次、四类条目、测试集、修复组与 PR（mirror 目录同步删除）。此操作不可恢复！`)) return;
  try {
    await apiDel(`/api/libraries/${id}`);
    // 竞态守卫：DELETE 响应与重渲之间用户可能已跳页，pageAdmin 会捕获新页面的代次把旧内容盖上去（e2e 空库实测命中）
    if ((location.hash || '').startsWith('#/admin')) pageAdmin();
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
    if ((location.hash || '').startsWith('#/admin')) pageAdmin(); // 已跳页不盖新页（同 runSync 轮询守卫）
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
  apply: '申请账号', approve: '审批通过', reject: '审批驳回', reset_password: '重置密码',
  disable: '停用账号', enable: '启用账号', change_password: '修改密码',
  assign_vendor: '分配供应商', authz_deny: '越权拦截',
};
const AUDIT_ENTITY_CN = {
  library: '库', scan_batch: '批次', whitebox_finding: '白盒问题',
  case_demo: '白盒用例', case_blackbox: '黑盒用例', case_graybox: '灰盒用例',
  fix_group: '修复组', fix_commit: 'commit', issue_family: '问题族', upstream_pr: '目标库 PR',
  test_suite_case: '测试集用例', user_alias: '账户映射', app_settings: '平台设置', audit_log: '审计日志',
  user: '账号', account_request: '账号申请', vendor: '供应商公司',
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
  { key: 'created_at', label: '时间', sortable: true, sortVal: (a) => a.created_at, cls: 'mono', thStyle: 'white-space:nowrap', render: (a) => fmtTime(a.created_at) },
  { key: 'username', label: '操作人', sortable: true, sortVal: (a) => a.username, render: (a) => esc(a.username) },
  { key: 'action', label: '动作', sortable: true, sortVal: (a) => a.action, render: (a) => tag('t-pri', AUDIT_ACTION_CN[a.action] || a.action) },
  { key: 'entity_type', label: '对象', sortable: true, sortVal: (a) => a.entity_type, render: (a) => esc(AUDIT_ENTITY_CN[a.entity_type] || a.entity_type || '—') },
  { key: 'entity_id', label: 'ID', cls: 'mono', title: (a) => a.entity_id || '', render: (a) => esc((a.entity_id || '').slice(0, 8) || '—') },
  { key: 'detail', label: '内容', cls: 'desc-cell', title: (a) => a.detail || '', render: (a) => `<div class="clamp2" style="font-size:12px;color:var(--sub)">${esc(fmtAuditDetail(a.detail))}</div>` },
];
LISTCOLS.audit_log = { label: '审计日志', columns: AUDIT_COLUMNS };
// auditDefaultFromStr 审计默认起始日期（近 30 天，本地 YYYY-MM-DD，与后端默认只查热窗口一致）。
function auditDefaultFromStr(nowMs) { return new Date(nowMs - 30 * 86400000).toLocaleDateString('sv'); }
// auditMonthRangeStr 某归档月份的起止日期（含首尾日），供选择归档月份后查询该月归档文件。
function auditMonthRangeStr(month) {
  const parts = String(month || '').split('-').map(Number);
  if (parts.length !== 2 || !parts[0] || parts[1] < 1 || parts[1] > 12) return { from: '', to: '' };
  return { from: new Date(parts[0], parts[1] - 1, 1).toLocaleDateString('sv'), to: new Date(parts[0], parts[1], 0).toLocaleDateString('sv') };
}
PG.auditQ = PG.auditQ || { sort: 'created_at', desc: true, user: '', action: '', entity: '', from: auditDefaultFromStr(Date.now()), to: '' };
// ---------- 审计与备份 #/audit（admin） ----------
async function pageAudit() {
  const _s = PG._seq;
  setNav('audit'); setCrumb('审计与备份');
  renderIntoS(_s, '<div class="empty">加载中…</div>');
  try {
    const aq = PG.auditQ;
    const dayEpoch = (ds, end) => { if (!ds) return 0; const t = new Date(ds + (end ? 'T23:59:59' : 'T00:00:00')).getTime() / 1000; return isNaN(t) ? 0 : Math.floor(t); };
    const qs = new URLSearchParams({ limit: '500', sort: aq.sort, desc: aq.desc ? '1' : '0' });
    if (aq.user) qs.set('username', aq.user);
    if (aq.action) qs.set('action', aq.action);
    if (aq.entity) qs.set('entity', aq.entity);
    if (aq.from) qs.set('from', dayEpoch(aq.from, false));
    if (aq.to) qs.set('to', dayEpoch(aq.to, true));
    const [logs, bks, archs] = await Promise.all([
      api(`/api/admin/audit-log?${qs}`),
      api('/api/admin/backups'),
      api('/api/admin/audit-archives').catch((e) => { console.warn('审计归档月份清单加载失败', e); return []; }),
    ]);
    const entOpts = [...new Set((logs || []).map((a) => a.entity_type).filter(Boolean))].sort();
    renderIntoS(_s, `
      <div class="filter-bar">
        ${fItem('操作人', `<input type="text" id="aq_user" style="width:110px" value="${esc(aq.user || '')}">`)}
        ${fItem('动作', `<input type="text" id="aq_action" placeholder="如 dev_confirm" style="width:130px" value="${esc(aq.action || '')}">`)}
        ${fItem('实体类型', `<select id="aq_entity" style="width:auto"><option value="">全部</option>${entOpts.map((t) => `<option value="${esc(t)}" ${aq.entity === t ? 'selected' : ''}>${esc(t)}</option>`).join('')}</select>`)}
        ${fItem('时间起', `<input type="date" id="aq_from" style="width:auto" value="${esc(aq.from || '')}" title="不填默认只查近 30 天热数据">`)}
        ${fItem('止', `<input type="date" id="aq_to" style="width:auto" value="${esc(aq.to || '')}">`)}
        ${fItem('归档月份', `<select id="aq_arch" style="width:auto"><option value="" disabled ${!(aq.from && aq.to && (archs || []).some((a) => auditMonthRangeStr(a.month).from === aq.from && auditMonthRangeStr(a.month).to === aq.to)) ? 'selected' : ''}>选择归档月份…</option>${(archs || []).map((a) => `<option value="${esc(a.month)}" ${aq.from && aq.to && auditMonthRangeStr(a.month).from === aq.from && auditMonthRangeStr(a.month).to === aq.to ? 'selected' : ''}>${esc(a.month)}（${a.rows} 条）</option>`).join('')}</select>`)}
        <div class="f-actions">
          <button class="btn btn-pri btn-sm" id="aqApply">筛选</button>
          <button class="btn btn-sm" id="aqClear">清空</button>
        </div>
      </div>
      <div class="card">
        <div class="card-h"><b>审计日志（${(logs || []).length} 条${(logs || []).length >= 500 ? '，已达上限 500' : ''}）</b><span class="mono" style="font-size:12px;color:var(--sub);margin-left:10px">默认查近 30 天；超期审计按月完整归档留存，用「归档月份」下拉可查对应月份</span><div class="spacer"></div>
          ${isViewer() ? '' : `<button class="btn btn-sm" id="aqArchiveNow" style="margin-right:6px">归档旧审计</button><button class="btn btn-sm" style="color:var(--bad)" onclick="purgeAuditPrompt()" title="只删主库热审计，已归档月份保留">清理主库旧日志…</button>`}</div>
        <div class="card-b" style="padding:0" id="auditBox">${tableHTML('audit_log', AUDIT_COLUMNS, logs || [], PG.auditQ)}</div>
      </div>
      <div class="card">
        <div class="card-h"><b>备份</b><div class="spacer"></div>
          ${isViewer() ? '' : `<button class="btn btn-sm" onclick="runBackupNow()">立即备份</button>`}</div>
        <div class="card-b" style="padding:0"><table>
          <tr><th>文件</th><th>大小</th><th>时间</th><th></th></tr>
          ${(bks || []).slice(0, 10).map((k) => `<tr><td class="mono">${esc(k.name)}</td><td class="mono">${k.size ? (k.size / 1048576).toFixed(1) + ' MB' : '—'}</td>
            <td class="mono">${fmtTime(k.created_at || k.time)}</td>
            <td><a class="btn btn-sm" href="/api/admin/backups/${esc(k.name)}">下载</a></td></tr>`).join('') || emptyRow(4)}
        </table></div>
      </div>`);
    if (_s !== PG._seq) return;
    bindSort(document.getElementById('auditBox'), PG.auditQ, pageAudit);
    const aqApply = () => {
      aq.user = document.getElementById('aq_user').value.trim();
      aq.action = document.getElementById('aq_action').value.trim();
      aq.entity = document.getElementById('aq_entity').value;
      aq.from = document.getElementById('aq_from').value; aq.to = document.getElementById('aq_to').value;
      pageAudit();
    };
    document.getElementById('aqApply').onclick = aqApply;
    document.getElementById('aqClear').onclick = () => { PG.auditQ = { sort: aq.sort, desc: aq.desc, user: '', action: '', entity: '', from: auditDefaultFromStr(Date.now()), to: '' }; pageAudit(); };
    const archSel = document.getElementById('aq_arch');
    if (archSel) archSel.onchange = () => {
      if (!archSel.value) return; // 占位项不触发查询
      const rg = auditMonthRangeStr(archSel.value);
      aq.from = rg.from; aq.to = rg.to;
      pageAudit();
    };
    const archBtn = document.getElementById('aqArchiveNow');
    if (archBtn) archBtn.onclick = async () => {
      if (!confirm('将超期（超过近 30 天）的审计按月归档到独立归档库文件？数据完整留存，后台执行不影响正常操作，归档后默认查询只查近 30 天。')) return;
      archBtn.disabled = true; archBtn.textContent = '已启动后台归档…';
      try {
        await apiPost('/api/admin/audit-archives/run'); // 立即返回 202 后台异步执行；冲突 409
        alert('已开始后台归档旧审计，稍后重新进入本页或刷新即可在「归档月份」看到归档结果（归档动作与结果会自动写入审计）。');
        pageAudit();
      } catch (err) { alert(err.message); }
      archBtn.disabled = false; archBtn.textContent = '归档旧审计';
    };
    bindEnter(['aq_user', 'aq_action'], aqApply);
  } catch (err) { pageError(err); }
}
// purgeAuditPrompt：弹窗输入日期，仅清理主库热审计（归档库历史不受影响）；清理动作本身也会写一条审计
function purgeAuditPrompt() {
  openModal(`
    <div class="modal-h"><b style="color:var(--bad)">清理主库审计日志</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="hint red">仅物理删除主库热审计中指定日期<b>之前</b>的记录（不可恢复；已归档到归档库的历史月份不受影响）。本次清理操作本身会写入一条审计记录。若希望留存历史请先用「归档旧审计」。</div>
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
// runLibSync 单库强制同步：任务级防重入；只轮询当前库，完成/失败/离页/超时均清理定时器。
async function runLibSync(libID, btn) {
  if (syncTaskBusy()) { alert('全量同步或其他单库同步正在进行中，请等待完成'); return; }
  const jobs = PG.admSyncJobs || (PG.admSyncJobs = {});
  if (jobs[libID]) return;
  const lib = (PG.admLibs || []).find((x) => x.id === libID);
  const before = lib ? (lib._lastSync || 0) : 0;
  const deadline = Date.now() + 10 * 60 * 1000;
  const job = { timer: null };
  jobs[libID] = job;
  const onAdmin = () => (location.hash || '').startsWith('#/admin');
  const stop = (refresh) => {
    if (!jobs[libID]) return;
    if (job.timer !== null) clearInterval(job.timer);
    delete jobs[libID];
    if (refresh && onAdmin()) pageAdmin();
  };
  if (btn) { btn.disabled = true; btn.textContent = '同步中…'; }
  try {
    await apiPost('/api/libraries/' + encodeURIComponent(libID) + '/sync');
    let sawSyncing = false;
    job.timer = setInterval(async () => {
      if (!onAdmin()) { stop(false); return; }
      if (Date.now() >= deadline) {
        stop(false);
        alert('单库同步等待超时，请稍后刷新查看结果');
        pageAdmin();
        return;
      }
      try {
        const bs = (await allBatches(libID)).filter((b) => b.library_id === libID);
        const running = bs.some((b) => b.sync_status === 'syncing');
        sawSyncing = sawSyncing || running;
        const latest = Math.max(before, ...bs.map((b) => b.last_synced_at || 0));
        if (!running && (sawSyncing || latest > before)) stop(true);
      } catch { stop(true); }
    }, 3000);
  } catch (err) {
    delete jobs[libID];
    if (btn) { btn.disabled = false; btn.textContent = '同步'; }
    alert(err.message);
  }
}
// 多选库同步选择状态：Set 保存在 PG，筛选/重渲不清空；请求前剔除已删除库。
function admSyncSelection() {
  return PG.admSyncSelected || (PG.admSyncSelected = new Set());
}
function admSyncSelectedIDs() {
  const valid = new Set((PG.admLibs || []).map((l) => l.id));
  return [...admSyncSelection()].filter((id) => valid.has(id));
}
function admSyncToggle(id, checked) {
  if (checked) admSyncSelection().add(id); else admSyncSelection().delete(id);
}
function admSyncToggleFiltered(checked) {
  (PG.admViewLibIDs || []).forEach((id) => {
    if (checked) admSyncSelection().add(id); else admSyncSelection().delete(id);
  });
}
// runSelectedLibSync 多选批量同步：一个后端任务逐库串行，不并发调用单库接口。
async function runSelectedLibSync() {
  if (syncTaskBusy()) { alert('全量或其他单库同步正在进行中，请等待完成'); return; }
  const ids = admSyncSelectedIDs();
  if (!ids.length) { alert('请先勾选要同步的库'); return; }
  if (!confirm(`确定同步选中的 ${ids.length} 个库？将按顺序逐库强制重解析，期间不能发起其他同步。`)) return;
  const jobs = PG.admSyncJobs || (PG.admSyncJobs = {});
  if (jobs._bulk) return;
  const job = { timer: null };
  jobs._bulk = job;
  const onAdmin = () => (location.hash || '').startsWith('#/admin');
  const stop = (refresh) => {
    if (!jobs._bulk) return;
    if (job.timer !== null) clearInterval(job.timer);
    delete jobs._bulk;
    if (refresh && onAdmin()) pageAdmin();
  };
  try {
    await apiPost('/api/libraries/sync', { library_ids: ids });
    if (onAdmin()) pageAdmin();
    job.timer = setInterval(async () => {
      if (!onAdmin()) { stop(false); return; }
      try {
        const st = await api('/api/sync/status');
        PG.admSt = st;
        const batch = st.library_batch || {};
        if (!batch.running) {
          stop(true);
          alert(`批量同步完成：成功 ${batch.succeeded || 0} 个库，失败 ${batch.failed || 0} 个库`);
        }
      } catch { stop(true); }
    }, 3000);
  } catch (err) {
    stop(false);
    alert(err.message);
  }
}
function syncTaskBusy() {
  return !!(PG.admSt && (PG.admSt.running || (PG.admSt.library_batch && PG.admSt.library_batch.running))) || Object.keys(PG.admSyncJobs || {}).length > 0;
}
async function runSync() {
  if (syncTaskBusy()) { alert('已有同步任务进行中，请等待完成'); return; }
  if (!confirm('确定开始全量同步？将拉取全部库的最新产物并同步增量数据，期间不能发起单库同步，可能耗时较长。')) return;
  try {
    await apiPost('/api/sync/run');
    if ((location.hash || '').startsWith('#/admin')) pageAdmin(); // 已跳页不盖新页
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
// openAddBatch 库行内「+ 批次」弹框登记（库固定为该行；字段同原登记卡）
function openAddBatch(libID) {
  const l = (PG.admLibs || []).find((x) => x.id === libID);
  if (!l) return;
  const t = l.project_type || 'rn';
  openModal(`
    <div class="modal-h"><b>登记扫描批次</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="f-row"><label>所属库</label><span><b>${esc(l.name)}</b> ${l.project_type ? libTypeTag(l.project_type) : ''}</span></div>
      <div class="f-row"><label>私仓分支名</label><input type="text" id="nb_branch" placeholder="如 br_rnoh0.72_0829 / master_0908"></div>
      <div class="f-row"><label>基础分支（可选，原仓合入目标）</label><input type="text" id="nb_base" placeholder="如 br_rnoh0.72 / master"></div>
      <div class="f-row"><label>产物路径（可选，多包仓包目录）</label><input type="text" id="nb_pp" placeholder="如 packages/share_plus，空=仓根自动探测"></div>
      <div class="f-row"><label>框架版本（这次扫描针对的框架版本）</label><span style="flex:1">${fwVerInput('nb_ver', t, '')}</span></div>
      <div class="f-row"><label>批次日期（人工标注）</label><input type="text" id="nb_date" placeholder="0829"></div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn btn-pri" onclick="submitAddBatch('${libID}')">登记并首次同步</button></div>`);
}
async function submitAddBatch(libID) {
  const v = (id) => document.getElementById(id).value.trim();
  try {
    const b = await apiPost(`/api/libraries/${libID}/batches`, {
      branch_name: v('nb_branch'), framework_version: document.getElementById('nb_ver').value, batch_date: v('nb_date'),
      base_branch: v('nb_base'), product_path: v('nb_pp'),
    });
    go(`#/batch/${b.id}`);
  } catch (err) { alert(err.message); }
}

// ==================== 13. 使用说明 #/guide（全员可见；概念/角色/流程/供应商专栏/API 用法 + 内嵌 Swagger） ====================
function pageGuide() {
  const _s = PG._seq;
  setNav('guide'); setCrumb('使用说明');
  const H = (id, t) => `<div class="card" id="${id}"><div class="card-h"><b>${t}</b></div><div class="card-b">`;
  renderIntoS(_s, `
  <div class="filter-bar" style="position:sticky;top:0;z-index:5;background:var(--bg)">
    <span class="muted" style="font-size:12px">直达：</span>
    ${[['g-intro', '平台简介'], ['g-role', '角色权限'], ['g-flow', '操作流程'], ['g-vendor', '供应商指南'], ['g-api', 'API 用法'], ['g-apidoc', '完整 API 文档']]
      .map(([i, t]) => `<a href="javascript:void(0)" onclick="document.getElementById('${i}').scrollIntoView({behavior:'smooth'})">${t}</a>`).join(' · ')}
  </div>

  ${H('g-intro', '这个平台是干什么的')}
    <p>VOD-SCAN 扫描修复协作平台：平台方定时拉取扫描仓（私仓 B）的扫描分支，解析产物（<b>白盒问题 / 白盒 Demo / 黑盒用例 / 灰盒用例</b>），
    开发/测试在网页上确认问题与执行用例，跟踪修复 commit 与 PR，直至修复闭环。</p>
    <table>
      <tr><th>名词</th><th>含义</th></tr>
      <tr><td>目标仓</td><td>修复 PR 的落点仓，与扫描仓一致；修复组 PR 拉取、AI 预审、PR commits 均走扫描仓</td></tr>
      <tr><td>扫描仓（B）</td><td>gitcode.com/example-scan 组织下的私仓副本，扫描输入与修复 commit 的落点，平台只拉 B</td></tr>
      <tr><td>扫描批次</td><td>库 × 扫描分支（如 br_rnoh0.72_0923），框架版本/批次日期人工标注</td></tr>
      <tr><td>四类发现</td><td>白盒问题、白盒 Demo、黑盒用例、灰盒用例——都是「候选」，确认后才成为正式问题</td></tr>
      <tr><td>确认问题</td><td>白盒开发判「是问题」+ 用例转出的问题，进入问题总表跟踪修复</td></tr>
      <tr><td>修复组</td><td>修复 PR / commit 按相似度聚合的组，AI 预审建议关联到问题，组级一次确认</td></tr>
      <tr><td>修复轮次</td><td>问题/用例上的多轮修复记录（方案/结果/关联 issue、PR 链接），测试复核定论</td></tr>
      <tr><td>验证测试集</td><td>开发在扫描仓分支提交 fix_verify/test-cases.json，平台解析、测试点选验证</td></tr>
    </table>
  </div></div>

  ${H('g-role', '角色与权限速查')}
    <table>
      <tr><th>阵营</th><th>角色</th><th>能做什么</th></tr>
      <tr><td rowspan="4">平台方（甲方）</td><td><b>admin</b></td><td>全局最高权限：全部库可见可改、注册库/批次、分配供应商、账号/供应商管理、审计备份、同步与重排</td></tr>
      <tr><td><b>viewer</b></td><td>全局只读：能看所有数据与管理页，不能改任何数据（防误删误改）</td></tr>
      <tr><td><b>dev / test</b></td><td>与供应商开发/测试同操作，且<b>全部库可见可改</b>（含已分配供应商的库，便于模拟调试与代确认）</td></tr>
      <tr><td colspan="2" class="muted">平台方账号由 admin 在「账号管理」创建，或登录页申请（组织选平台方）由 admin 审批</td></tr>
      <tr><td rowspan="3">供应商（乙方，可多家）</td><td><b>管理员</b></td><td>本方库的开发+测试全部操作；建/停本方账号、审批本方申请、指派责任人、维护本方人员名册</td></tr>
      <tr><td><b>开发</b></td><td>本方库：确认白盒问题、用例开发确认、转出问题、填修复轮次、关联修复组、录入 PR</td></tr>
      <tr><td><b>测试</b></td><td>本方库：用例测试执行（现象+图片）、转出问题、修复轮次复核、验证测试集点选</td></tr>
    </table>
    <div class="hint blue">隔离规则：供应商之间库互不可见；一库只归属一家供应商，可改派/收回（收回即不可见，数据保留）；
    开发和测试可以互相查看对方填写的内容，但不能代填对方角色字段。</div>
  </div></div>

  ${H('g-flow', '操作主流程（问题旅程）')}
    <table>
      <tr><th>步骤</th><th>谁</th><th>在哪操作</th><th>说明</th></tr>
      <tr><td>1. 等数据</td><td>平台方</td><td>库与批次</td><td>注册库与批次后平台定时拉取解析；新扫描分支自动注册+人工确认</td></tr>
      <tr><td>2. 确认问题</td><td>开发</td><td>批次 → 白盒问题</td><td>逐条判定是/非问题，填类型/等级/根因/修复方案/相关资料（鸿蒙官方文档等证据）</td></tr>
      <tr><td>3. 执行用例</td><td>测试→开发</td><td>批次 → 白盒Demo/黑盒/灰盒</td><td>测试填执行结果与现象（可传图片）；开发确认「库问题/用例问题/非问题」；不通过可转出/关联问题</td></tr>
      <tr><td>4. 修复</td><td>开发</td><td>详情页 → 修复轮次</td><td>每轮修复登记方案/结果/关联 issue 与 PR 链接；修复分支推扫描仓后平台聚合修复组</td></tr>
      <tr><td>5. 复核闭环</td><td>测试</td><td>修复轮次复核</td><td>测试复核最新一轮（成功/失败+意见+图片）；成功抬「修复完成」，失败压回「修复中」</td></tr>
      <tr><td>6. 验证</td><td>开发/测试</td><td>验证测试集</td><td>开发提交 fix_verify 测试集，测试逐条点选验证</td></tr>
      <tr><td>7. PR 落地</td><td>开发</td><td>目标库 PR</td><td>白名单作者的 PR 自动拉取，也可人工录入；合并即闭环</td></tr>
    </table>
  </div></div>

  ${H('g-vendor', '供应商使用指南（详细）')}
    <div class="subttl">① 账号从哪来（两种方式）</div>
    <table>
      <tr><th>方式</th><th>流程</th></tr>
      <tr><td>申请制</td><td>登录页「申请账号」→ 选阵营「供应商」→ 填<b>组织 ID</b>（一串数字，平台方分配时告知，不暴露公司名）→ 供应商管理员或平台 admin 审批通过即可登录</td></tr>
      <tr><td>直接建号</td><td>供应商管理员在「账号管理 → 新建本方账号」直接创建开发/测试账号；可留空自动生成临时密码（首登强制改密）</td></tr>
    </table>
    <div class="subttl">② 库怎么到我们手上</div>
    <p>平台 admin 在工作台按标签/类型筛选后勾选（表头复选框=全选筛选结果）→「分配给供应商」。分配后你们立即可见这些库的<b>全部数据</b>（含历史确认）。
    一库一家；平台方可改派或收回，<b>收回后你们立即不可见，数据保留在平台</b>。</p>
    <div class="subttl">③ 供应商管理员日常</div>
    <table>
      <tr><th>事项</th><th>位置</th></tr>
      <tr><td>建号 / 停用 / 重置密码 / 审批申请</td><td>账号管理（本方）</td></tr>
      <tr><td>指派开发与测试责任人（支持表头全选批量）</td><td>账号管理 → 责任人指派（本方库）</td></tr>
      <tr><td>登记本方人员名册</td><td>账号管理 → 本方人员名册</td></tr>
    </table>
    <div class="hint">人员名册 = 「收不收」的过滤器：把你们开发/测试的 <b>GitCode 登录名</b>（PR 作者口径）和 <b>git author</b>（commit 口径）登记进来，
    平台只收取名册人员的修复 commit 和 PR。<b>开始修复前务必先登记名册</b>，否则推的修复不会被平台跟踪。</div>
    <div class="subttl">④ 开发日常</div>
    <table>
      <tr><th>事项</th><th>说明</th></tr>
      <tr><td>确认白盒问题</td><td>问题详情右侧面板：判定（是/非问题）、问题类型、等级、根因/影响/优先级分析、修复方案、相关资料（填鸿蒙官方文档等证据链接；issue/PR 链接放修复轮次）</td></tr>
      <tr><td>用例开发确认</td><td>测试执行后开发判「库问题/用例问题/非问题」；不通过的用例可<b>转出问题</b>（编辑后进入确认问题）或<b>关联既有问题</b>（一用例可挂多问题）</td></tr>
      <tr><td>修复轮次</td><td>详情页「修复轮次」卡：每轮填修复类别/方案/结果 + <b>关联 issue 链接、关联 PR 链接</b>（可手填 URL）；编辑后轮次回到「待测试复核」</td></tr>
      <tr><td>修复 commit / PR</td><td>修复提交推到<b>扫描仓的修复分支</b>即可，平台定时拉取并聚合修复组；PR 对白名单作者自动拉取，漏了可在「目标库 PR」人工录入</td></tr>
      <tr><td>修复组确认</td><td>修复组列表：AI 预审会建议关联的问题，组级四个下拉一次确认；也可在问题详情反向挂到修复组</td></tr>
      <tr><td>GitCode 账户映射</td><td>点右上角「GitCode 映射」登记<b>自己的</b> GitCode 登录名（个人主页 @ 后的名称），用于修复 commit / PR 归到你名下；未登记时顶部会有提醒</td></tr>
    </table>
    <div class="subttl">⑤ 测试日常</div>
    <table>
      <tr><th>事项</th><th>说明</th></tr>
      <tr><td>用例执行</td><td>三类用例详情右侧：执行结果（通过/不通过/待测试）+ 测试现象 + <b>图片附件</b>（真机截图，≤10MB）；开发确认节默认折叠避免干扰</td></tr>
      <tr><td>转出问题</td><td>不通过的用例：转出新问题（可编辑标题/描述/等级）或关联到已有问题；解除关联在「关联」卡里操作</td></tr>
      <tr><td>修复复核</td><td>开发填了轮次后出现「复核」按钮（仅最新一轮）：判修复成功/失败，<b>失败必填意见</b>，可传图片；复核结果直接改问题综合状态</td></tr>
      <tr><td>验证测试集</td><td>「验证测试集」页按库/批次点选逐条验证</td></tr>
      <tr><td>表格与图片导出</td><td>三种方式：纯表格立即下载；含图片 Excel 异步生成；表格+图片附件 ZIP 异步打包。ZIP 按库/批次/用例分目录并附映射清单，产物均保留 7 天</td></tr>
    </table>
    <div class="subttl">⑥ 你们看不到 / 不能做的</div>
    <p>别家供应商的库与数据；平台方的账号、供应商列表、审计日志；注册/删除库与批次；问题类型枚举的删除（可在确认面板快捷新增）。
    批次推送人在你们视角显示 git 原名（不做平台别名映射）。</p>
  </div></div>

  ${H('g-api', 'API 用法（自动化 / 脚本集成）')}
    <div class="subttl">认证（三选一）</div>
    <table>
      <tr><th>方式</th><th>用法</th><th>适用</th></tr>
      <tr><td>Cookie 会话</td><td>POST /api/auth/login 拿 cookie，后续请求带 -b</td><td>临时脚本、个人账号权限</td></tr>
      <tr><td>Bearer Token</td><td>请求头 <span class="mono">Authorization: Bearer &lt;token&gt;</span></td><td rowspan="2">CI / 定时任务；token 由平台方在服务器 config.json 的 tokens 段签发（role=admin，不走用户体系）</td></tr>
      <tr><td>X-API-Token</td><td>请求头 <span class="mono">X-API-Token: &lt;token&gt;</span></td></tr>
    </table>
    <div class="subttl">通用约定</div>
    <p>请求/响应均为 JSON；错误统一 <span class="mono">{"error":"..."}</span>；列表分页 <span class="mono">?page=1&page_size=50</span>（默认 50）；
    写操作按账号角色与库归属校验，越权返回 403。</p>
    <div class="subttl">常用示例（BASE 换成平台地址，如 https://203.0.113.10:8081）</div>
    <pre class="raw"># 登录（cookie 会话）
curl -k -c cj.txt -X POST "$BASE/api/auth/login" -H 'Content-Type: application/json' \
  -d '{"username":"gs1_dev","password":"****"}'

# 查：筛选待确认白盒问题（分页）
curl -k -b cj.txt "$BASE/api/findings?verdict=%E5%BE%85%E7%A1%AE%E8%AE%A4&page=1&page_size=50"

# 查：某库全部批次 / 某批次用例
curl -k -b cj.txt "$BASE/api/libraries/<库ID>/batches"
curl -k -b cj.txt "$BASE/api/batches/<批次ID>/cases?type=blackbox"

# 改（开发确认一条问题）
curl -k -b cj.txt -X PUT "$BASE/api/findings/<问题ID>/dev-confirm" -H 'Content-Type: application/json' \
  -d '{"verdict":"是问题","problem_type":"崩溃","severity":"L1","root_cause":"...","fix_plan":"..."}'

# 增（登记修复轮次，带关联 issue / PR 链接）
curl -k -b cj.txt -X POST "$BASE/api/rounds" -H 'Content-Type: application/json' \
  -d '{"owner_type":"whitebox_finding","owner_id":"<问题ID>","fix_type":"lib","fix_plan":"...","pr_url":"https://gitcode.com/.../pulls/12"}'

# 增（人工录入目标库 PR）
curl -k -b cj.txt -X POST "$BASE/api/upstream-prs" -H 'Content-Type: application/json' \
  -d '{"library_id":"<库ID>","pr_url":"https://gitcode.com/.../pulls/12","pr_title":"fix: ..."}'

# 删（软删一条轮次 / 一条 PR）
curl -k -b cj.txt -X DELETE "$BASE/api/rounds/<轮次ID>"
curl -k -b cj.txt -X DELETE "$BASE/api/upstream-prs/<PR ID>"

# 导出纯数据 Excel（批次全量 5 sheet；不嵌图片）
curl -k -b cj.txt "$BASE/api/export/batch.xlsx?batch_id=<批次ID>" -o batch.xlsx

# 图片附件：先预检，再创建异步 ZIP 任务
curl -k -b cj.txt "$BASE/api/export/preflight?source=batch&batch_id=<批次ID>"
curl -k -b cj.txt -X POST "$BASE/api/export-tasks" -H 'Content-Type: application/json' \
  -d '{"source":"batch","batch_id":"<批次ID>"}'
# 在「导出任务」页或 GET /api/export-tasks 查看进度；完成后下载
curl -k -b cj.txt "$BASE/api/export-tasks/<任务ID>/file" -o attachments.zip

# 运维 token 直连（免登录，admin 权限）
curl -k -H "Authorization: Bearer <token>" "$BASE/api/stats"</pre>
    <p class="muted" style="font-size:12px">全部端点的参数与响应见下方内嵌文档；机器可读规范：
    <a href="/api/openapi.yaml" target="_blank">/api/openapi.yaml</a>　独立页：<a href="/api/docs" target="_blank">/api/docs</a></p>
  </div></div>

  ${H('g-apidoc', '完整 API 文档（Swagger UI，实时同源）')}
    <iframe id="apiDocFrame" src="/api/docs" style="width:100%;height:1200px;border:none;background:#fff" title="scanfix API 文档" onload="fitApiDocFrame()"></iframe>
    <div class="muted" style="font-size:12px;margin-top:6px">Swagger UI 已本地化同源服务，无外部 CDN 依赖；也可用上方直链独立打开。</div>
  </div></div>`);
}
// fitApiDocFrame：同源 iframe 按内容撑高（去掉内层滚动条，避免与页面滚动嵌套）；
// Swagger 展开/折叠端点会改内容高度，用 MutationObserver 跟随。
// 性能：只监听 childList（展开折叠是节点增删，attributes 不需要）；rAF 合帧避免每次 mutation
// 强制同步布局；高度相同守卫避免重复写 style 触发整页 reflow。
function fitApiDocFrame() {
  const f = document.getElementById('apiDocFrame');
  if (!f || !f.contentDocument) return;
  const doc = f.contentDocument;
  let scheduled = false;
  const fit = () => {
    if (scheduled) return;
    scheduled = true;
    requestAnimationFrame(() => {
      scheduled = false;
      if (!f.isConnected) return;
      const h = (doc.documentElement.scrollHeight + 20) + 'px';
      if (f.style.height !== h) f.style.height = h;
    });
  };
  fit();
  new MutationObserver(fit).observe(doc.body, { childList: true, subtree: true });
}

// ---------- 初始化：已登录则直接进主界面 ----------

initSide(); // 恢复侧栏收缩状态
(async () => {
  try {
    me = await api('/api/auth/me');
    if (me.must_change_pw) { showChpw(); return; } // 首登强制改密
    const p = loadAliases(); // 与首屏数据拉取并发
    showMain();
    await p;
    maybeAliasHint();
  } catch {
    showLogin();
  }
})();
