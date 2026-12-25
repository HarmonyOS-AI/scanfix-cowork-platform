// 前端纯函数测试（web/js/app.js 是浏览器全局脚本，无构建链/测试基建）。
// 测法：读 app.js 源文本，按声明抽取目标函数（function 声明花括号配对 / const 单行），
// 在 node:vm 沙盒里执行，PG/me/prompt/document 等全局依赖由沙盒注入——测的是真实源码而非复制件。
// 运行：node --test 'test/**/*.test.js'

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'app.js'), 'utf8');

// extractFn 抽取 `function name(...)` 声明（含 async function）：从参数表后的函数体 { 起做花括号配对。
// 不能取首个 {：opts = {} 这类默认参数会被误判为函数体。模板串里的 ${...} 花括号均成对，朴素计数即可。
function extractFn(src, marker) {
  const start = src.indexOf(marker);
  assert.notEqual(start, -1, `找不到声明: ${marker}`);
  let i = src.indexOf(') {', start);
  assert.notEqual(i, -1, `找不到函数体: ${marker}`);
  i += 1;
  let depth = 0;
  for (let j = i; j < src.length; j++) {
    if (src[j] === '{') depth++;
    else if (src[j] === '}') {
      depth--;
      if (depth === 0) return src.slice(start, j + 1);
    }
  }
  throw new Error(`花括号未闭合: ${marker}`);
}
// extractLine 抽取 `const xxx = ...;` 单行声明。
function extractLine(src, marker) {
  const start = src.indexOf(marker);
  assert.notEqual(start, -1, `找不到声明: ${marker}`);
  const end = src.indexOf('\n', start);
  const line = src.slice(start, end).trim();
  assert.ok(line.endsWith(';'), `非单行声明: ${marker}`);
  return line;
}

const code = [
  extractLine(SRC, 'const TODO_CACHE_MS ='),
  extractLine(SRC, 'const _todoRespCache ='),
  extractFn(SRC, 'function invalidateTodoCache('),
  extractFn(SRC, 'function apiTodo('),
  extractFn(SRC, 'async function api('),
  extractFn(SRC, 'function esc('),
  extractLine(SRC, 'const TAG_PALETTE ='),
  extractFn(SRC, 'function tagColorCls('),
  extractFn(SRC, 'function tagsHTML('),
  extractLine(SRC, 'const jsStr ='),
  extractLine(SRC, 'const canDev ='),
  extractLine(SRC, 'const isVendor ='),
  extractLine(SRC, 'const isVendorAdmin ='),
  extractLine(SRC, 'const PRESET_PTYPES ='),
  extractFn(SRC, 'function ptypeOptions('),
  extractFn(SRC, 'function ptypeLabel('),
  extractFn(SRC, 'function ptypeSelectHTML('),
  extractFn(SRC, 'async function addPtypeQuick('),
  extractFn(SRC, 'function aliasName('),
  extractFn(SRC, 'function batchLabelsText('),
  extractFn(SRC, 'function dashAgg('),
  extractFn(SRC, 'function tabDataKey('),
  extractFn(SRC, 'function batchTabCount('),
  extractFn(SRC, 'function pageSlice('),
  extractFn(SRC, 'function groupByLibRows('),
  extractFn(SRC, 'function auditDefaultFromStr('),
  extractFn(SRC, 'function auditMonthRangeStr('),
  extractFn(SRC, 'function fgCandItemsHTML('),
  extractFn(SRC, 'function fmtTime('),
  extractLine(SRC, 'const sha8 ='),
  extractLine(SRC, 'const safeUrl ='),
  extractFn(SRC, 'function issueGroupBodyHTML('),
  extractFn(SRC, 'function prAuthorCell('),
  extractFn(SRC, 'function mbrColsFor('),
  extractFn(SRC, 'const MBR_COLSETS =')+';',
  extractFn(SRC, 'function linkTargetRoute('),
  extractFn(SRC, 'function goBack('),
  extractFn(SRC, 'function scrollRestore('),
  extractFn(SRC, 'function fgLinkTip('),
  extractFn(SRC, 'function fmtTodoCount('),
  extractFn(SRC, 'function todoAge('),
  extractFn(SRC, 'function todoRoleOf('),
  extractFn(SRC, 'function todoGroupCollapsed('),
  extractFn(SRC, 'async function pageTodos('),
  extractFn(SRC, 'function prQueryFilter('),
  extractFn(SRC, 'async function runLibSync('),
  extractFn(SRC, 'function syncTaskBusy('),
  extractFn(SRC, 'async function runSync('),
  extractFn(SRC, 'function caseNumColor('),
  extractFn(SRC, 'function ownerCell('),
  extractFn(SRC, 'function caseFullColor('),
  extractFn(SRC, 'function statsQuery('),
  extractFn(SRC, 'async function loadMemberStats('),
  extractFn(SRC, 'function pickAccBatch('),
  extractFn(SRC, 'function accLibIssueStat('),
  extractFn(SRC, 'function accLibLatestAt('),
  extractFn(SRC, 'function accOwnerOptions('),
  extractFn(SRC, 'function accDefaultFilter('),
  extractFn(SRC, 'function accLibFilterMatch('),
  extractFn(SRC, 'function accIssueTypeTag('),
  extractFn(SRC, 'function accCaseLine('),
  extractFn(SRC, 'function accDemoTab('),
  extractFn(SRC, 'function accCustomOpts('),
  extractFn(SRC, 'function accAccByCell('),
  extractFn(SRC, 'function accFieldVal('),
  extractFn(SRC, 'async function accCaseDatalist('),
  extractLine(SRC, 'const canAccEdit ='),
  extractFn(SRC, 'function accStatusTag('),
].join('\n');

// 每个用例一个干净沙盒（PG/me 等全局态隔离）。
function makeSandbox(overrides = {}) {
  const ctx = vm.createContext({
    me: null,
    PG: {},
    prompt: () => null,
    alert: () => {},
    document: { getElementById: () => null },
    URLSearchParams, // node 内置全局，沙盒需显式注入
    apiPost: async () => ({ types: [] }),
    waitForServiceReady: async () => false, // 默认不进入长等待；升级过渡用例会显式覆盖
    tag: (cls, text) => `<span class="tag ${cls}">${text}</span>`,
    ...overrides,
  });
  vm.runInContext(
    code + '\nglobalThis.__f = { api, apiTodo, invalidateTodoCache, esc, jsStr, ptypeOptions, ptypeLabel, ptypeSelectHTML, addPtypeQuick, aliasName, batchLabelsText, dashAgg, tabDataKey, batchTabCount, pageSlice, groupByLibRows, auditDefaultFromStr, auditMonthRangeStr, fgCandItemsHTML, fmtTime, sha8, safeUrl, issueGroupBodyHTML, prAuthorCell, mbrColsFor, MBR_COLSETS, linkTargetRoute, goBack, scrollRestore, fgLinkTip, fmtTodoCount, todoAge, todoRoleOf, todoGroupCollapsed, pageTodos, prQueryFilter, caseNumColor, caseFullColor, ownerCell, statsQuery, loadMemberStats, pickAccBatch, accLibIssueStat, accLibLatestAt, accOwnerOptions, accDefaultFilter, accLibFilterMatch, accIssueTypeTag, accCaseLine, accDemoTab, accCustomOpts, accAccByCell, accFieldVal, accCaseDatalist, canAccEdit, accStatusTag, tag };',
    ctx,
  );
  return ctx;
}

// ---------- esc ----------

test('esc 转义标签/引号/&/单引号', () => {
  const { esc } = makeSandbox().__f;
  assert.equal(esc(`<a href="x">&'`), '&lt;a href=&quot;x&quot;&gt;&amp;&#39;');
  assert.equal(esc('<img src=x onerror=alert(1)>'), '&lt;img src=x onerror=alert(1)&gt;');
});

test('esc 空值与数字', () => {
  const { esc } = makeSandbox().__f;
  assert.equal(esc(null), '');
  assert.equal(esc(undefined), '');
  assert.equal(esc(0), '0');
  assert.equal(esc('中文不变'), '中文不变');
});

// ---------- jsStr ----------

test('jsStr：单引号走 \\x27 转义序列，不产生字面引号', () => {
  const { jsStr } = makeSandbox().__f;
  const out = jsStr("br_rnoh0.72_'dev");
  assert.equal(out, 'br_rnoh0.72_\\x27dev');
  assert.ok(!out.includes("'"), '输出不得含字面单引号');
});

test('jsStr：反斜杠加倍、HTML 特殊字符过 esc', () => {
  const { jsStr } = makeSandbox().__f;
  assert.equal(jsStr('a\\b'), 'a\\\\b');
  assert.equal(jsStr('<b>'), '&lt;b&gt;');
  assert.equal(jsStr('"'), '&quot;');
  assert.equal(jsStr(null), '');
});

test('jsStr：换行转义为 \\n 字面序列（2026-10-27 修复：字面换行进 onclick 单引号串是 SyntaxError，多行备注点不开气泡）', () => {
  const { jsStr } = makeSandbox().__f;
  assert.equal(jsStr('a\nb'), 'a\\nb');
  assert.equal(jsStr('a\r\nb'), 'a\\nb');
  // 进 onclick 属性后可被 JS 正确解析还原换行
  const attr = `onclick="f('${jsStr('第一行\n第二行')}')"`;
  assert.ok(!attr.includes('\n'), '属性内不得含字面换行');
});

// ---------- ptypeOptions / ptypeLabel ----------

test('ptypeOptions：未配置读预置默认，不指定在首位', () => {
  const { ptypeOptions } = makeSandbox({ PG: { problemTypes: [] } }).__f;
  assert.deepEqual([...ptypeOptions('')], ['不指定', '崩溃', '功能异常', '性能', '兼容性']);
});

test('ptypeOptions：cur 不在枚举内并入且不重复', () => {
  const ctx = makeSandbox({ PG: { problemTypes: ['崩溃', '自定义'] } });
  assert.deepEqual([...ctx.__f.ptypeOptions('历史类型')], ['不指定', '崩溃', '自定义', '历史类型']);
  assert.deepEqual([...ctx.__f.ptypeOptions('崩溃')], ['不指定', '崩溃', '自定义']);
  assert.deepEqual([...ctx.__f.ptypeOptions('')], ['不指定', '崩溃', '自定义']);
});

test('ptypeLabel：预置加标注，自定义/不指定原样', () => {
  const { ptypeLabel } = makeSandbox().__f;
  assert.equal(ptypeLabel('崩溃'), '崩溃（预置）');
  assert.equal(ptypeLabel('自定义'), '自定义');
  assert.equal(ptypeLabel('不指定'), '不指定');
});

// ---------- ptypeSelectHTML（XSS 修复回归） ----------

test('ptypeSelectHTML：枚举值含 <img onerror> / 引号，value 与文本全转义', () => {
  const ctx = makeSandbox({
    PG: { problemTypes: ['<img src=x onerror=alert(1)>', '带"引号', '崩溃'] },
    me: { role: 'viewer' }, // 非 dev：走无 + 按钮的纯下拉分支
  });
  const out = ctx.__f.ptypeSelectHTML('sel1', '带"引号');
  assert.ok(!out.includes('<img'), '不得含未转义的 <img');
  assert.ok(out.includes('&lt;img src=x onerror=alert(1)&gt;'), 'img 枚举应转义后呈现');
  assert.ok(out.includes('value="带&quot;引号"'), 'value 属性内引号应转义');
  assert.ok(out.includes('value="带&quot;引号" selected'), 'cur 命中应 selected');
  // 整串不得存在把属性提前闭合的裸引号组合
  assert.ok(!/value="[^"]*"[^=>\s]/.test(out), 'value 属性不得被引号截断');
});

test('ptypeSelectHTML：「不指定」语义保持（value 为空、cur 空时默认选中）', () => {
  const ctx = makeSandbox({ PG: { problemTypes: ['崩溃'] }, me: { role: 'viewer' } });
  const out = ctx.__f.ptypeSelectHTML('sel2', '');
  assert.ok(out.includes('<option value="" selected>不指定</option>'), '不指定=空值且默认选中');
  const out2 = ctx.__f.ptypeSelectHTML('sel2', '崩溃');
  assert.ok(out2.includes('<option value="" >不指定</option>'), '有 cur 时不指定不再选中（未选中项 selected 位为空串，标签前留空格）');
  assert.ok(out2.includes('<option value="崩溃" selected>崩溃（预置）</option>'), 'CJK 预置值选中+标注');
});

test('ptypeSelectHTML：cur 不在枚举内并入并选中；dev 视角带 + 按钮与引导文案', () => {
  const ctx = makeSandbox({ PG: { problemTypes: ['崩溃'] }, me: { role: 'dev', org: 'ours' } });
  const out = ctx.__f.ptypeSelectHTML('sel3', '存量类型');
  assert.ok(out.includes('<option value="存量类型" selected>存量类型</option>'), '存量值并入且选中');
  assert.ok(out.includes(`onclick="addPtypeQuick('sel3')"`), 'dev 旁带 + 快捷新增');
  assert.ok(out.includes('>不指定（新增点右侧 +）</option>'), '不指定带引导文案（esc 后 replace 仍命中）');
});

// ---------- addPtypeQuick 重绘处（XSS 修复回归） ----------

test('addPtypeQuick：新增值含 HTML 时重绘 options 全转义，sel.value 为原始值', async () => {
  const xss = '<svg onload=alert(1)>';
  const sel = { innerHTML: '', value: '' };
  const ctx = makeSandbox({
    PG: { problemTypes: ['崩溃'] },
    prompt: () => xss,
    apiPost: async () => ({ types: ['崩溃', xss] }),
    document: { getElementById: () => sel },
  });
  await ctx.__f.addPtypeQuick('sel4');
  assert.equal(ctx.PG.problemTypes.length, 2, '后端返回枚举应落 PG');
  assert.ok(!sel.innerHTML.includes('<svg'), '重绘不得含未转义的 <svg');
  assert.ok(sel.innerHTML.includes('&lt;svg onload=alert(1)&gt;'), '重绘应转义呈现');
  assert.ok(sel.innerHTML.includes('selected'), '新增值应选中');
  assert.equal(sel.value, xss, 'sel.value 走属性赋值保留原始值');
});

test('addPtypeQuick：空输入直接返回不调接口', async () => {
  let posted = false;
  const ctx = makeSandbox({
    prompt: () => '   ',
    apiPost: async () => { posted = true; return { types: [] }; },
  });
  await ctx.__f.addPtypeQuick('sel5');
  assert.equal(posted, false);
});

// ---------- aliasName ----------

function aliasSandbox(me = null) {
  return makeSandbox({
    me,
    PG: {
      aliasByLogin: { demo_gitcode: '张示例' },
      aliasByGit: { 'zhang san': '张三' },
      aliasByUser: { '张示例': 'demo_gitcode' },
    },
  });
}

test('aliasName：login 命中 → 平台名（原名）', () => {
  assert.equal(aliasSandbox().__f.aliasName('demo_gitcode'), '张示例（demo_gitcode）');
});

test('aliasName：git author 命中（大小写不敏感）', () => {
  assert.equal(aliasSandbox().__f.aliasName('Zhang San'), '张三（Zhang San）');
});

test('aliasName：平台用户名反向补 login 括号', () => {
  assert.equal(aliasSandbox().__f.aliasName('张示例'), '张示例（demo_gitcode）');
});

test('aliasName：未映射原样返回', () => {
  assert.equal(aliasSandbox().__f.aliasName('nobody'), 'nobody');
});

test('aliasName：供应商视角不套映射', () => {
  const ctx = aliasSandbox({ username: 'v1', role: 'dev', org: 'vendor', vendor_id: 'vend-a' });
  assert.equal(ctx.__f.aliasName('demo_gitcode'), 'demo_gitcode');
  assert.equal(ctx.__f.aliasName('张示例'), '张示例');
});

test('aliasName：空值显示 —', () => {
  const { aliasName } = aliasSandbox().__f;
  assert.equal(aliasName(''), '—');
  assert.equal(aliasName(null), '—');
  assert.equal(aliasName(undefined), '—');
});

// ---------- batchLabelsText（openLinkGroup 分支名 XSS 修复回归） ----------

test('batchLabelsText：分支名含 <img onerror> 渲染输出全转义', () => {
  const { batchLabelsText } = makeSandbox().__f;
  const out = batchLabelsText(['br_rnoh0.72_0824', '<img src=x onerror=alert(1)>']);
  assert.ok(!out.includes('<img'), '不得含未转义的 <img');
  assert.ok(out.includes('&lt;img src=x onerror=alert(1)&gt;'), '恶意分支名应转义呈现');
  assert.equal(out, 'br_rnoh0.72_0824 · &lt;img src=x onerror=alert(1)&gt;');
});

test('batchLabelsText：空/缺省标签为空串', () => {
  const { batchLabelsText } = makeSandbox().__f;
  assert.equal(batchLabelsText(undefined), '');
  assert.equal(batchLabelsText(null), '');
  assert.equal(batchLabelsText([]), '');
});

// ---------- dashAgg（工作台统计卡随筛选聚合） ----------

test('dashAgg：多库求和（用例待测试/问题/PR/修复组/批次）', () => {
  const { dashAgg } = makeSandbox().__f;
  const a = dashAgg([
    { p: { bb_pending: 3, bb_total: 10, gb_pending: 1, gb_total: 4, demo_pending: 2, demo_total: 5, findings_total: 8, findings_confirmed: 6, findings_valid: 2, pr_open: 1, pr_merged: 2, pr_closed: 1, pending_groups: 3 }, batches: [{}, {}] },
    { p: { bb_pending: 0, bb_total: 2, gb_pending: 0, gb_total: 0, demo_pending: 1, demo_total: 1, findings_total: 4, findings_confirmed: 4, findings_valid: 1, pr_open: 0, pr_merged: 0, pr_closed: 0, pending_groups: 0 }, batches: [{}] },
  ]);
  assert.equal(a.libs, 2);
  assert.equal(a.batches, 3);
  assert.equal(a.bbPend, 3); assert.equal(a.bbTot, 12);
  assert.equal(a.gbPend, 1); assert.equal(a.gbTot, 4);
  assert.equal(a.dmPend, 3); assert.equal(a.dmTot, 6);
  assert.equal(a.fTot, 12); assert.equal(a.fDone, 10); assert.equal(a.fValid, 3);
  assert.equal(a.prTot, 4); assert.equal(a.prRev, 1);
  assert.equal(a.fgPend, 3);
});

test('dashAgg：空筛选结果全零；字段缺失按 0 计', () => {
  const { dashAgg } = makeSandbox().__f;
  const a0 = dashAgg([]);
  assert.equal(a0.libs, 0); assert.equal(a0.bbPend, 0); assert.equal(a0.prTot, 0);
  const a1 = dashAgg([{ p: {}, batches: undefined }]);
  assert.equal(a1.libs, 1); assert.equal(a1.batches, 0); assert.equal(a1.fgPend, 0);
});

// ---------- tabDataKey（批次页 tab → 懒加载缓存键） ----------

test('tabDataKey：wb/confirm 共用 findings，demo/bb/gb 各自独立，report 自管理', () => {
  const { tabDataKey } = makeSandbox().__f;
  assert.equal(tabDataKey('wb'), 'findings');
  assert.equal(tabDataKey('confirm'), 'findings');
  assert.equal(tabDataKey('demo'), 'demos');
  assert.equal(tabDataKey('bb'), 'bbs');
  assert.equal(tabDataKey('gb'), 'gbs');
  assert.equal(tabDataKey('report'), null);
  assert.equal(tabDataKey('unknown'), null);
});

// ---------- batchTabCount（批次页 tab 徽标，未加载为空串） ----------

test('batchTabCount：未加载返回空串，加载后按口径计数', () => {
  const PG = {
    findings: [
      { problem_type: 'crash', dev_verdict: '是问题' },
      { problem_type: 'case_found', dev_verdict: '是问题' },
      { problem_type: 'malfunction', dev_verdict: '待确认' },
    ],
    bbs: [{}, {}],
    gbs: [{}],
    demos: [],
  };
  const { batchTabCount } = makeSandbox({ PG }).__f;
  assert.equal(batchTabCount('wb'), 2); // 白盒问题 tab 排除 case_found
  assert.equal(batchTabCount('confirm'), 2); // 确认问题口径 dev_verdict='是问题'（含 case_found）
  assert.equal(batchTabCount('bb'), 2);
  assert.equal(batchTabCount('gb'), 1);
  assert.equal(batchTabCount('demo'), 0);
  assert.equal(batchTabCount('report'), '');
  const empty = makeSandbox({ PG: {} }).__f;
  assert.equal(empty.batchTabCount('bb'), '');
  assert.equal(empty.batchTabCount('wb'), '');
});

// ---------- pageSlice（批次页客户端分页切片） ----------

test('pageSlice：按页切片，页码越界自动收敛', () => {
  const { pageSlice } = makeSandbox().__f;
  const list = Array.from({ length: 120 }, (_, i) => i);
  const q = { page: 2, page_size: 50 };
  assert.deepEqual(pageSlice(list, q), list.slice(50, 100));
  assert.equal(q.page, 2);
  const q2 = { page: 99, page_size: 50 };
  assert.deepEqual(pageSlice(list, q2), list.slice(100, 120));
  assert.equal(q2.page, 3, '越界页码收敛到末页');
  const q3 = { page: 0, page_size: 50 };
  assert.deepEqual(pageSlice(list, q3), list.slice(0, 50));
  assert.equal(q3.page, 1, '非法页码收敛到第 1 页');
  const q4 = {};
  assert.equal(pageSlice([], q4).length, 0);
  assert.equal(q4.page, 1, '空列表也有第 1 页');

  // 修复确认页分页+按库分组：2282 组大列表切到每页 50 后，DOM 行数（含组头）有严格上界
  const { groupByLibRows } = makeSandbox().__f;
  const groups2282 = Array.from({ length: 2282 }, (_, i) => ({ id: String(i), library_name: 'lib-' + (i % 30) }));
  const q5 = { page: 1, page_size: 50 };
  const pageItems = pageSlice(groups2282, q5);
  assert.equal(pageItems.length, 50);
  const totals = {};
  groups2282.forEach((g) => { totals[g.library_name] = (totals[g.library_name] || 0) + 1; });
  const rows = groupByLibRows(pageItems, totals, {});
  assert.ok(rows.length <= 50 + 30, `当页总行数（含库组头）应有界: ${rows.length}`);
  assert.equal(rows.filter((r) => !r.__grp).length, 50);
  const grp0 = rows.find((r) => r.__grp);
  assert.equal(grp0.__n, totals[grp0.__grp], '组头计数应显示该库全部匹配数而非当页切片数');
  // 折叠态只保留组头不展开行；未知库名归入「(未知库)」
  const cRows = groupByLibRows([{ id: 'x', library_name: 'lib-A' }, { id: 'y', library_name: '' }], { 'lib-A': 10 }, { 'lib-A': true });
  assert.equal(cRows.length, 3); // lib-A 组头（折叠仅 1 行）+ (未知库) 组头及其 1 行（共 2 行）
  assert.equal(cRows[0].__n, 10);
  assert.equal(cRows[1].__grp, '(未知库)');
});

// ---------- fgCandItemsHTML（修复组详情候选面板懒渲染） ----------

test('fgCandItemsHTML：已选勾中、标题/key 转义、空候选占位', () => {
  const PG = {
    fgCand: {
      blackbox_case: [
        { id: 'id-1', key: 'F-01-01', title: '<img src=x onerror=alert(1)>' },
        { id: 'id-2', key: 'F-01-02', title: '正常用例' },
      ],
    },
    fgLinks: { blackbox_case: [{ target_id: 'id-2', target_key: 'F-01-02', source: 'dev' }] },
  };
  const out = makeSandbox({ PG }).__f.fgCandItemsHTML('blackbox_case');
  assert.ok(!out.includes('<img'), '不得含未转义的 <img');
  assert.ok(out.includes('&lt;img src=x onerror=alert(1)&gt;'), '恶意标题应转义呈现');
  const items = out.match(/class="ms-item"/g) || [];
  assert.equal(items.length, 2);
  assert.ok(/value="id-2"\s*\n?\s*checked/.test(out), '已选候选应带 checked');
  assert.ok(!/value="id-1"[^>]*checked/.test(out), '未选候选不带 checked');
  const empty = makeSandbox({ PG: { fgCand: {}, fgLinks: {} } }).__f;
  assert.ok(empty.fgCandItemsHTML('whitebox_finding').includes('无候选'), '空候选渲染占位');
});

// ---------- issueGroupBodyHTML（PR 组/commit 组双形态，2026-10-26 问题详情 PR 组空 commit 事故回归） ----------

test('issueGroupBodyHTML：PR 驱动组渲染 PR 卡（链接+分支+commit 数），不出现「暂无 commit」', () => {
  const { issueGroupBodyHTML } = makeSandbox().__f;
  const out = issueGroupBodyHTML({ source: 'pr', pr_url: 'https://gitcode.com/example-scan/x/merge_requests/4', pr_base_branch: 'master', pr_commit_count: 3 });
  assert.ok(out.includes('https://gitcode.com/example-scan/x/merge_requests/4'));
  assert.ok(out.includes('master') && out.includes('3 个 commit'));
  assert.ok(!out.includes('暂无 commit'));
});

test('issueGroupBodyHTML：commit 驱动组列 commit 清单', () => {
  const { issueGroupBodyHTML } = makeSandbox().__f;
  const out = issueGroupBodyHTML({ source: 'commit', commits: [{ sha: 'abcdef123456', message: 'fix: x', branch_name: 'br1', batch_label: 'b1', author_name: 'a', committed_at: 1700000000, diff_stat: '+1-1' }] });
  assert.ok(out.includes('fix: x') && out.includes('abcdef12') && out.includes('br1'));
});

test('issueGroupBodyHTML：commit 组无 commit 才显示「暂无」', () => {
  const { issueGroupBodyHTML } = makeSandbox().__f;
  assert.ok(issueGroupBodyHTML({ source: 'commit', commits: [] }).includes('组内暂无 commit'));
});

// ---------- prAuthorCell（PR 列表作者列：别名拆行/无括号断词） ----------

test('prAuthorCell：姓名（login）拆两行', () => {
  const { prAuthorCell } = makeSandbox().__f;
  const out = prAuthorCell('demo_gitcode'); // 沙盒无别名映射 → 原名透传无括号
  assert.ok(out.includes('demo_gitcode') && out.includes('break-all'));
});
test('prAuthorCell：带别名映射拆姓名+login 两行；未映射单行', () => {
  const ctx = makeSandbox({ PG: { aliasByLogin: { 'demo_gitcode': '张示例' }, aliasByGit: {}, aliasByUser: {} }, me: { username: 'admin', role: 'admin' } });
  const out = ctx.__f.prAuthorCell('demo_gitcode');
  assert.ok(out.includes('张示例') && out.includes('（demo_gitcode）'));
});

// ---------- mbrColsFor（成员产出三视图列集，统计页角色切换） ----------

test('mbrColsFor：开发只含开发列，测试只含测试列，默认/未知回退双角色全集', () => {
  const { mbrColsFor } = makeSandbox().__f;
  const keys = (r) => JSON.stringify(mbrColsFor(r).map((c) => c[0])); // vm 沙盒数组原型不同，走 JSON 比较
  assert.equal(keys('dev'), JSON.stringify(['bb_dev', 'gb_dev', 'demo_dev', 'findings_dev', 'suite_dev', 'groups_confirmed', 'prs_submitted', 'prs_authored']));
  assert.equal(keys('test'), JSON.stringify(['bb_test', 'gb_test', 'demo_test', 'suite_test']));
  assert.equal(mbrColsFor('all').length, 12);
  assert.equal(keys('bogus'), keys('all'));
  assert.equal(keys(''), keys('all'));
});

// ---------- 使用说明页文案契约（对外只呈现最终态；与代码口径一致，防回退） ----------

test('pageGuide：不写死端点数、不含过程性表述，权限/枚举/字段名与代码一致', () => {
  const guide = extractFn(SRC, 'function pageGuide(');
  assert.ok(!guide.includes('个端点'), '端点数量不写死（随 openapi 漂移）');
  assert.ok(!guide.includes('2026-'), '对外说明不含过程性日期/变更记录');
  assert.ok(!guide.includes('已分配的库只读'), '平台方 dev/test 全库可写（auth.CanWriteLibrary）');
  assert.ok(guide.includes('全部库可见可改'));
  assert.ok(guide.includes('通过/不通过/待测试'), '用例执行结果枚举与 store.CaseConfirm 一致');
  assert.ok(!guide.includes('阻塞/未测'));
  assert.ok(guide.includes('"pr_title"'), 'PR 录入示例字段名与 store.PRInput 一致');
  assert.ok(!guide.includes('"title":"fix'), '不得再用错误的 title 字段');
});

// ---------- linkTargetRoute / goBack（修复组关联确认 chips 跳详情 + 返回来源页） ----------

test('linkTargetRoute：四类条目映射到正确详情路由，未知类型回退修复组列表', () => {
  const { linkTargetRoute } = makeSandbox().__f;
  assert.equal(linkTargetRoute('whitebox_finding', 'F1'), '#/issue/F1');
  assert.equal(linkTargetRoute('whitebox_demo', 'D1'), '#/case/demo/D1');
  assert.equal(linkTargetRoute('blackbox_case', 'B1'), '#/case/blackbox/B1');
  assert.equal(linkTargetRoute('graybox_case', 'G1'), '#/case/graybox/G1');
  assert.equal(linkTargetRoute('bogus', 'X'), '#/fixgroups');
});

test('goBack：有来源 hash 走 history.back（回关联确认页）；无来源/同页回退兜底', () => {
  let backed = 0; const went = [];
  const ctx = makeSandbox({
    history: { back: () => { backed++; } },
    go: (h) => went.push(h),
    location: { hash: '#/issue/F1' },
    PG: { _prevHash: '#/fixgroup/G9' },
  });
  ctx.__f.goBack('#/batch/B1');
  assert.equal(backed, 1); assert.deepEqual(went, []);

  backed = 0;
  const ctx2 = makeSandbox({
    history: { back: () => { backed++; } },
    go: (h) => went.push(h),
    location: { hash: '#/issue/F1' },
    PG: {}, // 直接打开详情，无来源
  });
  ctx2.__f.goBack('#/batch/B1');
  assert.equal(backed, 0); assert.deepEqual(went, ['#/batch/B1']);

  const went3 = [];
  const ctx3 = makeSandbox({
    history: { back: () => { throw new Error('不应 back'); } },
    go: (h) => went3.push(h),
    location: { hash: '#/issue/F1' },
    PG: { _prevHash: '#/issue/F1' }, // 同页守卫
  });
  ctx3.__f.goBack('#/batch/B1');
  assert.deepEqual(went3, ['#/batch/B1']);
});

test('批次页返回使用 goBack：从验收详情进入后可回原来源页，而非固定回工作台', () => {
  const page = extractFn(SRC, 'async function pageBatch(');
  assert.ok(page.includes('onclick="goBack(\'#/dash\')"'));
  assert.ok(!page.includes('onclick="go(\'#/dash\')"'));
});

// ---------- scrollRestore（详情跳往返回到来源页原滚动位置） ----------

test('scrollRestore：离开记位置、返回恢复、首进回顶、同页重载不动', () => {
  const { scrollRestore } = makeSandbox().__f;
  const PG = { _lastHash: '#/fixgroup/G1' };
  // 组页 → 问题详情：记住组页滚动 1500，详情首进回顶
  assert.equal(scrollRestore(PG, '#/issue/F1', 1500), 0);
  assert.equal(PG._scrollPos['#/fixgroup/G1'], 1500);
  PG._lastHash = '#/issue/F1';
  // 详情 → 返回组页：恢复 1500
  assert.equal(scrollRestore(PG, '#/fixgroup/G1', 300), 1500);
  PG._lastHash = '#/fixgroup/G1';
  // 组页同页重载（保存确认）：保持当前滚动
  assert.equal(scrollRestore(PG, '#/fixgroup/G1', 1600), 1600);
  // 详情页被记住 300（返回时旧页是详情，scrollY=300）
  PG._lastHash = '#/issue/F1';
  assert.equal(scrollRestore(PG, '#/fixgroup/G1', 300), 1500);
  // 首次进入全新页面：无记录回顶
  assert.equal(scrollRestore(PG, '#/dash', 0), 0);
});

// ---------- fgLinkTip（chip 悬浮气泡：AI 置信度+理由不被链接 title 盖住） ----------

test('fgLinkTip：AI 项含置信度与理由，人工项仅跳转提示', () => {
  const { fgLinkTip } = makeSandbox().__f;
  const reasons = { 'whitebox_finding:C03-1': '同根因' };
  const ai = fgLinkTip({ source: 'ai', confidence: 0.9, target_type: 'whitebox_finding', target_key: 'C03-1' }, reasons);
  assert.ok(ai.includes('AI 置信度 0.9') && ai.includes('同根因') && ai.includes('点击打开详情'));
  const aiNoReason = fgLinkTip({ source: 'ai', confidence: 0, target_type: 'whitebox_finding', target_key: 'X' }, {});
  assert.ok(aiNoReason.includes('AI 置信度 —'), '置信度缺失显示 —');
  const manual = fgLinkTip({ source: 'dev', target_type: 'whitebox_finding', target_key: 'C03-1' }, reasons);
  assert.equal(manual, '点击打开详情（返回可回到本页）');
});

test('goBack：同家族详情连续翻页（上一条/下一条）直接回兜底页，不逐条倒退', () => {
  const went = [];
  const ctx = makeSandbox({
    history: { back: () => { throw new Error('同家族翻页不应 history.back'); } },
    go: (h) => went.push(h),
    location: { hash: '#/issue/B' },
    PG: { _prevHash: '#/issue/A' }, // 连续确认：A → B
  });
  ctx.__f.goBack('#/batch/B1');
  assert.deepEqual(went, ['#/batch/B1']);

  // 用例家族同理
  const went2 = [];
  const ctx2 = makeSandbox({
    history: { back: () => { throw new Error('不应 back'); } },
    go: (h) => went2.push(h),
    location: { hash: '#/case/demo/B' },
    PG: { _prevHash: '#/case/demo/A' },
  });
  ctx2.__f.goBack('#/batch/B1');
  assert.deepEqual(went2, ['#/batch/B1']);

  // 但修复组 → 问题详情是不同类页面，仍回来源组页
  let backed = 0;
  const ctx3 = makeSandbox({
    history: { back: () => { backed++; } },
    go: () => {},
    location: { hash: '#/issue/B' },
    PG: { _prevHash: '#/fixgroup/G1' },
  });
  ctx3.__f.goBack('#/batch/B1');
  assert.equal(backed, 1);
});

// ---------- 边界补测（首次加载/空值/零值） ----------

test('scrollRestore 边界：首次加载无 _lastHash、已存位置为 0、空 PG', () => {
  const { scrollRestore } = makeSandbox().__f;
  // 首次加载（_lastHash 不存在）：不记位、回顶，且不抛异常
  const PG = {};
  assert.equal(scrollRestore(PG, '#/dash', 0), 0);
  assert.equal(Object.keys(PG._scrollPos).length, 0); // vm 沙盒对象原型不同，不断言 deepEqual
  // 已存位置恰好是 0（顶部）：|| 0 不能把「存过 0」和「没存过」混淆出错误行为
  const PG2 = { _lastHash: '#/issue/F1', _scrollPos: { '#/fixgroup/G1': 0 } };
  assert.equal(scrollRestore(PG2, '#/fixgroup/G1', 800), 0);
  // _scrollPos 未初始化但 _lastHash 有值：离开页正常记位
  const PG3 = { _lastHash: '#/fixgroup/G1' };
  assert.equal(scrollRestore(PG3, '#/issue/F1', 1200), 0);
  assert.equal(PG3._scrollPos['#/fixgroup/G1'], 1200);
});

test('goBack 边界：_prevHash 为空串按无来源处理', () => {
  const went = [];
  const ctx = makeSandbox({
    history: { back: () => { throw new Error('空串来源不应 back'); } },
    go: (h) => went.push(h),
    location: { hash: '#/issue/F1' },
    PG: { _prevHash: '' },
  });
  ctx.__f.goBack('#/batch/B1');
  assert.deepEqual(went, ['#/batch/B1']);
});

test('fgLinkTip 边界：aiReasons 传 undefined 不抛异常；理由 key 不匹配不拼接', () => {
  const { fgLinkTip } = makeSandbox().__f;
  const t = fgLinkTip({ source: 'ai', confidence: 0.7, target_type: 'whitebox_finding', target_key: 'K1' }, undefined);
  assert.ok(t.includes('AI 置信度 0.7') && !t.includes('：'), '无理由时不出现理由分隔符');
  const t2 = fgLinkTip({ source: 'ai', confidence: 0.7, target_type: 'whitebox_finding', target_key: 'K1' },
    { 'whitebox_finding:K2': '别的理由' });
  assert.ok(!t2.includes('别的理由'), 'key 不匹配不得串理由');
});

// ---------- 待办中心纯函数（气泡计数/欠账时长/角色色点） ----------

test('fmtTodoCount：0/正常值/99+ 封顶', () => {
  const { fmtTodoCount } = makeSandbox().__f;
  assert.equal(fmtTodoCount(0), '0');
  assert.equal(fmtTodoCount(7), '7');
  assert.equal(fmtTodoCount(99), '99');
  assert.equal(fmtTodoCount(100), '99+');
  assert.equal(fmtTodoCount(1234), '99+');
});

test('todoAge：刚刚/N 小时/N 天', () => {
  const { todoAge } = makeSandbox().__f;
  const now = Date.now() / 1000;
  assert.equal(todoAge(now - 60), '刚刚');
  assert.equal(todoAge(now - 3599), '刚刚');
  assert.equal(todoAge(now - 3600), '1 小时');
  assert.equal(todoAge(now - 86399), '23 小时');
  assert.equal(todoAge(now - 86400), '1 天');
  assert.equal(todoAge(now - 3 * 86400), '3 天');

  // 审计默认近 30 天起始日期与归档月份首尾日期（含闰年 2 月）
  const { auditDefaultFromStr, auditMonthRangeStr } = makeSandbox().__f;
  assert.equal(auditDefaultFromStr(new Date('2026-12-24T12:00:00').getTime()), '2026-11-24');
  const r1 = auditMonthRangeStr('2026-11');
  assert.equal(r1.from, '2026-11-01');
  assert.equal(r1.to, '2026-11-30');
  const r2 = auditMonthRangeStr('2028-02');
  assert.equal(r2.from, '2028-02-01');
  assert.equal(r2.to, '2028-02-29');
  const rb = auditMonthRangeStr('bad');
  assert.equal(rb.from, '');
  assert.equal(rb.to, '');
});

test('todoRoleOf：D=dev T=test R=review，F1=验收测试/F2=供应商反馈，异常回退 review', () => {
  const { todoRoleOf } = makeSandbox().__f;
  assert.equal(todoRoleOf('D2'), 'dev');
  assert.equal(todoRoleOf('T2'), 'test');
  assert.equal(todoRoleOf('R1'), 'review');
  assert.equal(todoRoleOf('F1'), 'test');
  assert.equal(todoRoleOf('F2'), 'dev');
  assert.equal(todoRoleOf(''), 'review');
  assert.equal(todoRoleOf(undefined), 'review');
});

test('todoGroupCollapsed：默认首组展开其余收起，记忆值优先', () => {
  const { todoGroupCollapsed } = makeSandbox().__f;
  assert.equal(todoGroupCollapsed(undefined, 0), false);
  assert.equal(todoGroupCollapsed(undefined, 1), true);
  assert.equal(todoGroupCollapsed(undefined, 5), true);
  assert.equal(todoGroupCollapsed(false, 3), false, '记忆展开优先于默认收起');
  assert.equal(todoGroupCollapsed(true, 0), true, '记忆收起优先于默认展开');
});

test('待办按类型真实渲染项目验收分组，并以页面 force 同步刷新角标', async () => {
  const ctx = makeSandbox({
    PG: { _seq: 1, todoGroup: 'type' },
    setNav: () => {}, setCrumb: () => {}, isAdmin: () => false,
    fItem: (label, control) => `${label}${control}`,
    pageError: (err) => { throw err; },
  });
  const items = [
    { type: 'F1', title: '验收反馈待复核', link: '#/acceptance/L1', library_id: 'L1', library_name: '库一', first_seen_at: 100 },
    { type: 'F2', title: '验收反馈待补充', link: '#/acceptance/L1', library_id: 'L1', library_name: '库一', first_seen_at: 200 },
  ];
  ctx.apiTodo = async (path) => {
    if (path.startsWith('/api/todos/summary')) return {
      summary: { by_type: { F1: 1, F2: 1 }, open_total: 2, today_new: 0, today_done: 0 },
      type_names: { F1: '验收反馈待复核', F2: '验收反馈待补充' },
    };
    if (path.includes('status=resolved')) return { items: [], total: 0 };
    if (path.startsWith('/api/todos?x=1')) return { items, total: 2 };
    throw new Error('未预期的待办请求：' + path);
  };
  ctx.api = async () => [{ id: 'L1', name: '库一' }];
  const badgeForce = [];
  ctx.refreshTodoBadge = async (force) => { badgeForce.push(force); };
  let html = '';
  ctx.renderIntoS = (_seq, value) => { html = value; };

  await ctx.__f.pageTodos(true);
  assert.ok(html.includes('验收反馈待复核') && html.includes('验收反馈待补充'), 'F1/F2 分组与条目必须真实渲染');
  assert.deepEqual(badgeForce, [true], '手动刷新应把 force=true 传给角标');

  await ctx.__f.pageTodos();
  assert.deepEqual(badgeForce, [true, false], '普通进入待办页也应刷新角标且不绕过短缓存');
});

test('prQueryFilter：库+评审人=我+状态 应用；先清旧筛选（保留排序），空查询也复位', () => {
  const { prQueryFilter } = makeSandbox().__f;
  const pf = { library_id: '', reviewer: '', status: [] };
  prQueryFilter('lib=L1&rev=me&st=' + encodeURIComponent('评审中'), pf, '邹益人');
  assert.equal(pf.library_id, 'L1');
  assert.equal(pf.reviewer, '邹益人');
  assert.deepEqual(Array.from(pf.status), ['评审中']);
  // 空查询也复位（待办跳转是完整口径，但保留 sort/desc）
  const pf2 = { library_id: 'KEEP', reviewer: '某人', status: ['已合入'], sort: 'submitted_at', desc: true };
  prQueryFilter('', pf2, '邹益人');
  assert.equal(pf2.library_id, '');
  assert.equal(pf2.reviewer, '');
  assert.deepEqual(Array.from(pf2.status), []);
  assert.equal(pf2.sort, 'submitted_at');
  // 残留筛选（评审人/关键字/标签）不得把目标 PR 滤没
  const pf3 = { library_id: 'OLD', reviewer: '某人', status: ['已合入'], q: 'foo', tags: ['高'], branch: 'master' };
  prQueryFilter('lib=L2&st=' + encodeURIComponent('评审中'), pf3, '邹益人');
  assert.equal(pf3.library_id, 'L2');
  assert.equal(pf3.reviewer, '', '无 rev=me 时旧 reviewer 必须清空（兜底 R1 跳转否则看不到）');
  assert.equal(pf3.q, '');
  assert.deepEqual(Array.from(pf3.tags), []);
  assert.deepEqual(Array.from(pf3.status), ['评审中']);
});

// ---------- 工作台用例两行三段数字（测=不通过/已执行/总数；开=库问题/已确认/总数） ----------

test('工作台用例列：紧凑三段数字 + 颜色（计数红/全绿/未满橙）', () => {
  for (const t of ['bb', 'gb', 'demo']) {
    assert.ok(SRC.includes(`caseNumColor(r.p.${t}_test_fail, r.p.${t}_tested, r.p.${t}_total)`), `${t} 测行不通过计数色`);
    assert.ok(SRC.includes(`caseFullColor(r.p.${t}_tested, r.p.${t}_total)`), `${t} 测行完成度色`);
    assert.ok(SRC.includes(`caseNumColor(r.p.${t}_lib_issue, r.p.${t}_deved, r.p.${t}_total)`), `${t} 开行库问题计数色`);
    assert.ok(SRC.includes(`caseFullColor(r.p.${t}_deved, r.p.${t}_total)`), `${t} 开行完成度色`);
    assert.ok(!SRC.includes('不通过 ·'), '单元格不得带中文计数后缀（会撑宽列）');
    assert.ok(!SRC.includes(`测：\${r.p.${t}_test_pass || 0}`), `${t} 列不得再用通过数充当已测`);
  }
});

test('caseNumColor/caseFullColor：计数红/全通过绿/无数据灰，完成度绿/橙/灰', () => {
  const { caseNumColor, caseFullColor } = makeSandbox().__f;
  assert.equal(caseNumColor(3, 38, 111), 'var(--bad)');
  assert.equal(caseNumColor(0, 111, 111), 'var(--ok)', '全部通过时 0 也是绿色');
  assert.equal(caseNumColor(0, 38, 111), 'var(--sub)', '未执行完暂不绿');
  assert.equal(caseNumColor(0, 0, 0), 'var(--sub)', '无数据保持灰');
  assert.equal(caseNumColor(undefined, 0, 0), 'var(--sub)');
  assert.equal(caseFullColor(111, 111), 'var(--ok)', '已执行=总数绿色');
  assert.equal(caseFullColor(38, 111), 'var(--warn)', '未满橙色');
  assert.equal(caseFullColor(0, 111), 'var(--sub)', '未开始灰色');
  assert.equal(caseFullColor(0, 0), 'var(--sub)', '无数据灰色（不算全绿）');
});

test('白盒问题列：有效/已确认/总数三段数字+颜色', () => {
  assert.ok(SRC.includes('caseNumColor(r.p.findings_valid, r.p.findings_confirmed, r.p.findings_total)'), '有效问题数红色');
  assert.ok(SRC.includes('caseFullColor(r.p.findings_confirmed, r.p.findings_total)'), '确认完成度色');
});

test('白盒问题列名保持「白盒问题确认」（不得擅改列名）', () => {
  assert.ok(SRC.includes("key: 'findings', label: '白盒问题确认'"));
});

// ---------- 工作台列 ⇄ 库列表导出 关联契约（2026-10-28 防两边格式漂移） ----------
// 同一份语义在 app.js 列渲染与 export.go ExportLibraryRows 各自拼格式，
// 这里把字段映射钉死：改任何一边的字段/顺序/口径，本测试强制两边同步修改。
const EXPORT_GO = fs.readFileSync(path.join(__dirname, '..', 'internal', 'store', 'export.go'), 'utf8');

test('契约：用例三段字段在 JS 列渲染与 Go 导出中一一对应', () => {
  const pairs = [
    ['bb', 'Bb'], ['gb', 'Gb'], ['demo', 'Demo'],
  ];
  for (const [js, go] of pairs) {
    // JS：测=不通过(test_fail)/已执行(tested)/总数(total)；开=库问题(lib_issue)/已确认(deved)/总数
    assert.ok(SRC.includes(`caseNumColor(r.p.${js}_test_fail, r.p.${js}_tested, r.p.${js}_total)`), `JS ${js} 测行不通过字段`);
    assert.ok(SRC.includes(`caseFullColor(r.p.${js}_tested, r.p.${js}_total)`), `JS ${js} 已执行字段`);
    assert.ok(SRC.includes(`caseNumColor(r.p.${js}_lib_issue, r.p.${js}_deved, r.p.${js}_total)`), `JS ${js} 库问题字段`);
    assert.ok(SRC.includes(`caseFullColor(r.p.${js}_deved, r.p.${js}_total)`), `JS ${js} 已确认字段`);
    // Go 导出：caseTriple(fail, tested, total, libIssue, deved) 参数顺序必须同语义
    assert.ok(EXPORT_GO.includes(`caseTriple(p.${go}TestFail, p.${go}Tested, p.${go}Total, p.${go}LibIssue, p.${go}Deved)`),
      `Go 导出 ${go} caseTriple 参数顺序/字段与 JS 不一致`);
  }
  // 白盒问题：有效/已确认/总数 两边同序
  assert.ok(SRC.includes('caseNumColor(r.p.findings_valid, r.p.findings_confirmed, r.p.findings_total)'));
  assert.ok(SRC.includes('caseFullColor(r.p.findings_confirmed, r.p.findings_total)'));
  assert.ok(EXPORT_GO.includes('num3(p.FindingsValid, p.FindingsConfirmed, p.FindingsTotal)'));
  // caseTriple 文本形态：测行在前开行在后（与 JS <br> 顺序一致）
  assert.ok(EXPORT_GO.includes('"测 %d/%d/%d\\n开 %d/%d/%d"'), 'Go caseTriple 格式与 JS 行序不一致');
});

test('ownerCell：先测试后开发（2026-10-28 用户定）', () => {
  const { ownerCell } = makeSandbox().__f;
  const html = ownerCell('张三', '李四');
  assert.ok(html.indexOf('李四') < html.indexOf('张三'), '测试应排在开发前');
  assert.ok(html.includes('未指派') === false);
  assert.ok(ownerCell('', '').includes('未指派'));
});

// ---------- 待办读缓存：并发去重 / 5 秒复用 / 写后失效 ----------

test('待办前端缓存：并发与连续读复用，业务写后立即失效', async () => {
  let now = 1000, reads = 0, writes = 0;
  const { api, apiTodo, invalidateTodoCache } = makeSandbox({
    Date: { now: () => now },
    fetch: async (path, opts) => {
      if ((opts.method || 'GET').toUpperCase() === 'GET') reads++;
      else writes++;
      return { status: 200, ok: true, json: async () => ({ path }) };
    },
  }).__f;
  await Promise.all([apiTodo('/api/todos'), apiTodo('/api/todos')]);
  assert.equal(reads, 1, '同路径并发请求必须合并');
  now += 1000;
  await apiTodo('/api/todos');
  assert.equal(reads, 1, '5 秒内连续读不得重复请求');
  await apiTodo('/api/todos', true);
  assert.equal(reads, 2, '手动刷新必须绕过短缓存');
  await apiTodo('/api/todos');
  assert.equal(reads, 2, '强制刷新后的结果仍可供连续读复用');
  await api('/api/rounds', { method: 'POST' });
  assert.equal(writes, 1);
  await apiTodo('/api/todos');
  assert.equal(reads, 3, '业务写后待办缓存必须失效');
  invalidateTodoCache();
  await apiTodo('/api/todos');
  assert.equal(reads, 4, '手动失效后应重新请求');
  now += 5001;
  await apiTodo('/api/todos');
  assert.equal(reads, 5, '超过 5 秒应重新请求');
});

// ---------- 数据统计统一库筛选 ----------

test('statsQuery：归属方/类型/标签/开发/测试统一序列化，空条件省略', () => {
  const box = makeSandbox(), { statsQuery } = box.__f;
  assert.equal(statsQuery(), '');
  box.PG.statsVendor = '_ours';
  box.PG.statsType = 'rn';
  box.PG.statsTag = '第一批';
  box.PG.statsDev = '张 三';
  box.PG.statsTest = '李四';
  const q = new URLSearchParams(statsQuery());
  assert.equal(q.get('vendor'), '_ours');
  assert.equal(q.get('type'), 'rn');
  assert.equal(q.get('tag'), '第一批');
  assert.equal(q.get('dev_owner'), '张 三');
  assert.equal(q.get('test_owner'), '李四');
  box.PG.statsType = box.PG.statsTag = box.PG.statsDev = box.PG.statsTest = '';
  assert.equal(statsQuery(), '?vendor=_ours');
});

test('统计请求竞态：旧成员响应不得覆盖新筛选，漏斗/矩阵也必须有代次守卫', async () => {
  let resolveFetch;
  const el = { innerHTML: '' };
  const box = makeSandbox({
    fetch: () => new Promise((resolve) => { resolveFetch = resolve; }),
    document: { getElementById: () => el },
  });
  box.PG.statsSeq = 2;
  const pending = box.__f.loadMemberStats(1);
  resolveFetch({ status: 200, ok: true, json: async () => ({ dev1: { username: 'dev1', findings_dev: 1 } }) });
  await pending;
  assert.equal(el.innerHTML, '', '旧成员统计响应必须被丢弃');
  const guards = SRC.match(/seq !== PG\.statsSeq/g) || [];
  assert.ok(guards.length >= 3, '漏斗、矩阵和错误路径都应检查 statsSeq');
});

// ---------- 项目验收（#/acceptance）----------

test('项目验收开发责任人：只显示平台姓名，不附带 GitCode 账户名', () => {
  const box = aliasSandbox();
  vm.runInContext(extractFn(SRC, 'function accDevOwnerName('), box);
  assert.equal(vm.runInContext("accDevOwnerName('demo_gitcode')", box), '张示例');
  assert.equal(vm.runInContext("accDevOwnerName('Zhang San')", box), '张三');
  assert.equal(vm.runInContext("accDevOwnerName('张示例')", box), '张示例');
  assert.equal(vm.runInContext("accDevOwnerName('nobody')", box), 'nobody');
  assert.equal(vm.runInContext("accDevOwnerName('')", box), '—');
  const vendor = aliasSandbox({ username: 'v1', role: 'dev', org: 'vendor', vendor_id: 'vend-a' });
  vm.runInContext(extractFn(SRC, 'function accDevOwnerName('), vendor);
  assert.equal(vm.runInContext("accDevOwnerName('demo_gitcode')", vendor), 'demo_gitcode', '供应商视角仍遵循全站原始账户名规则');
});

test('项目验收更新按钮：列表与详情均简称为「更新」', () => {
  const start = SRC.indexOf('const ACC_LIB_COLUMNS =');
  const columns = SRC.slice(start, SRC.indexOf('LISTCOLS.accLib', start));
  const detail = extractFn(SRC, 'function accDetailPanel(');
  const list = extractFn(SRC, 'function renderAcceptance(');
  assert.ok(columns.includes('>更新</button>') && !columns.includes('>更新验收情况</button>'));
  assert.ok(detail.includes('>更新</button>') && !detail.includes('>更新验收情况</button>'));
  assert.ok(list.includes('详情页「更新」维护库验收状态'));
});

test('项目验收库名与默认批次：当前页内容撑宽，剩余空间不分配给两列', () => {
  const start = SRC.indexOf('const ACC_LIB_COLUMNS =');
  const columns = SRC.slice(start, SRC.indexOf('LISTCOLS.accLib', start));
  const name = columns.split('\n').find((line) => line.includes("key: 'name'"));
  const batch = columns.split('\n').find((line) => line.includes("key: 'batch'"));
  assert.ok(name.includes("cls: 'lib-col'") && name.includes("thStyle: 'width:1%'"), name);
  assert.ok(name.includes('style="white-space:nowrap"'), '库名应完整展示，避免 1% 宽度退成逐字换行');
  assert.ok(batch.includes("thStyle: 'width:1%'"), batch);
  const cell = extractFn(SRC, 'function accBatchCell(');
  assert.ok(cell.includes('class="btag"') && cell.includes('width:max-content'), '批次应按当前页最长内容撑宽');
  assert.ok(cell.includes('max-width:256px') && cell.includes('white-space:normal'), '批次含内边距总宽不得超过 280px，超出应折行');
});

test('pickAccBatch：库属性 default_batch_id 优先；未设置按 确认多>日期新>四类完整>创建新 挑显示候选', () => {
  const { pickAccBatch } = makeSandbox().__f;
  const bs = [
    { id: 'b1', batch_date: '0824', confirmed: 3, complete: true, created_at: 100 },
    { id: 'b2', batch_date: '0909', confirmed: 3, complete: false, created_at: 200 },
    { id: 'b3', batch_date: '0915', confirmed: 0, complete: false, created_at: 300 },
  ];
  // 库属性优先（哪怕不是最优批次）
  assert.equal(pickAccBatch({ default_batch_id: 'b3', batches: bs }).id, 'b3');
  // 无属性：确认信息多者优先（b1 与 b2 并列 3，日期新者 b2 胜出——规则序 确认>日期>完整）
  assert.equal(pickAccBatch({ batches: bs }).id, 'b2');
  // 确认数压倒日期：confirmed=0 的 b3 日期最新也不选
  assert.equal(pickAccBatch({ batches: [bs[1], bs[2]] }).id, 'b2');
  // 确认并列、日期新者胜
  assert.equal(pickAccBatch({ batches: [bs[0], { id: 'b4', batch_date: '0920', confirmed: 3, complete: false, created_at: 50 }] }).id, 'b4');
  // 全空批次/无批次 → null
  assert.equal(pickAccBatch({ batches: [] }), null);
  assert.equal(pickAccBatch({}), null);
  // batch_date 非纯数字（如 9.28/0.72 混写）不炸，回退 created_at
  const odd = [
    { id: 'x1', batch_date: 'a.b', confirmed: 0, complete: false, created_at: 10 },
    { id: 'x2', batch_date: '', confirmed: 0, complete: false, created_at: 20 },
  ];
  assert.equal(pickAccBatch({ batches: odd }).id, 'x2');
});

test('accLibIssueStat：库问题聚合（总数/未闭环），无问题库返回零值', () => {
  const { accLibIssueStat } = makeSandbox().__f;
  const zero = accLibIssueStat({ issues: [] });
  assert.equal(zero.total, 0);
  assert.equal(zero.open, 0);
  const none = accLibIssueStat({});
  assert.equal(none.total, 0);
  assert.equal(none.open, 0);
  const stat = accLibIssueStat({ issues: [
    { closed: false, updated_at: 100 },
    { closed: true, updated_at: 300 },
    { closed: false, updated_at: 200 },
  ] });
  assert.equal(stat.total, 3);
  assert.equal(stat.open, 2);
});

test('accLibLatestAt：统一更新时间 = 库修改 ∨ 验收状态修改 ∨ 问题修改 取最新；无变化返回 0', () => {
  const { accLibLatestAt } = makeSandbox().__f;
  assert.equal(accLibLatestAt({}), 0);
  assert.equal(accLibLatestAt({ issues: [] }), 0);
  // 三来源取最新
  assert.equal(accLibLatestAt({ updated_at: 10, acc_updated_at: 50, issues: [{ updated_at: 30 }] }), 50);
  assert.equal(accLibLatestAt({ updated_at: 10, acc_updated_at: 20, issues: [{ updated_at: 30 }, { updated_at: 25 }] }), 30);
  // 只有库字段修改
  assert.equal(accLibLatestAt({ updated_at: 99 }), 99);
  // updated_at 缺失按 0 处理，不炸
  assert.equal(accLibLatestAt({ issues: [{ closed: true }] }), 0);
});

test('accOwnerOptions：人员下拉选项聚合去重排序（dev_owner/accepted_by 共用）', () => {
  const { accOwnerOptions } = makeSandbox().__f;
  const libs = [
    { dev_owner: ' dev1 ', accepted_by: 'tester' },
    { dev_owner: 'dev1', accepted_by: '' },
    { dev_owner: '', accepted_by: ' alice ' },
    { dev_owner: 'dev2', accepted_by: 'tester' },
  ];
  // 数组断言用 join 规避 vm 跨 realm 原型不等（同 accLibIssueStat 用例做法）
  assert.equal(accOwnerOptions(libs, 'dev_owner').join(','), 'dev1,dev2');
  assert.equal(accOwnerOptions(libs, 'accepted_by').join(','), 'alice,tester');
  assert.equal(accOwnerOptions([], 'dev_owner').join(','), '');
});

test('accDefaultFilter：验收页默认筛选默认勾选标签「第一批」（拍板 #16），其余条件为空', () => {
  const { accDefaultFilter } = makeSandbox().__f;
  const f = accDefaultFilter();
  assert.ok(Array.isArray(f.tags), 'tags 应为数组');
  assert.equal(f.tags.join(','), '第一批');
  assert.equal(f.lib_type, '');
  assert.equal(f.dev, '');
  assert.equal(f.accby, '');
  assert.ok(Array.isArray(f.status) && f.status.length === 0, 'status 应为空数组');
  assert.equal(f.closed, '');
  assert.equal(f.q, '');
  assert.equal(f.sort, '');
  assert.equal(f.desc, false);
});

test('accLibFilterMatch：测试验收人筛选使用 acc_by 指派优先口径，与实际验收人解耦', () => {
  const { accDefaultFilter, accLibFilterMatch } = makeSandbox().__f;
  const lib = {
    name: 'lib-a', project_type: 'RN', tags: '第一批', dev_owner: 'dev1',
    acc_by: 'assigned', acc_assignee: 'assigned', accepted_by: 'actual', acc_status: '未验收', issues: [],
  };
  const pf = accDefaultFilter();
  pf.accby = 'assigned';
  assert.equal(accLibFilterMatch(lib, pf), true, '应能按指派人筛中尚未实际验收的库');
  pf.accby = 'actual';
  assert.equal(accLibFilterMatch(lib, pf), false, '存在指派时不得回退按实际验收人筛选');
});

test('accBatchCell：验收列表默认批次列只展示批次名，不堆叠版本和提示', () => {
  const box = makeSandbox();
  vm.runInContext(extractFn(SRC, 'function accBatchCell('), box);
  box.lib = {
    default_batch_id: 'b1', acc_status: '通过',
    batches: [{ id: 'b1', branch_name: 'br_0.72_0824', framework_version: '0.72' }],
  };
  const html = vm.runInContext('accBatchCell(lib)', box);
  assert.ok(html.includes('br_0.72_0824'));
  assert.ok(!html.includes('0.72</div>'), '不得再展示框架版本行');
  assert.ok(!html.includes('默认批次未确认'), '不得再堆叠提示标签');
});

test('accBatchPanelCell：详情右栏默认批次不堆叠版本和提示，保留跳转与切换', () => {
  const box = makeSandbox({ pickHTML: () => '<button>切换批次</button>' });
  vm.runInContext(extractFn(SRC, 'function accBatchPanelCell('), box);
  box.lib = {
    default_batch_id: 'b1', acc_status: '通过',
    batches: [{ id: 'b1', branch_name: 'br_0.72_0824', framework_version: '0.72' }],
  };
  const html = vm.runInContext('accBatchPanelCell(lib)', box);
  assert.ok(html.includes("go('#/batch/b1')") && html.includes('br_0.72_0824'));
  assert.ok(html.includes('切换批次'));
  assert.ok(!html.includes('0.72</div>'), '右栏不得再展示框架版本行');
  assert.ok(!html.includes('默认批次未确认'), '右栏不得再堆叠提示标签');
});

test('canAccFeedback：平台 test/admin、供应商责任人与 vendor_admin 可反馈，其余不可', () => {
  const box = makeSandbox();
  vm.runInContext(extractFn(SRC, 'function canAccFeedback('), box);
  box.lib = { dev_owner: 'vadev', test_owner: 'vatest' };
  const check = (role, org, username) => {
    box.me = { role, org, username, name: '' };
    return vm.runInContext('canAccFeedback(lib)', box);
  };
  assert.equal(check('admin', 'ours', 'admin'), true);
  assert.equal(check('test', 'ours', 'test1'), true);
  assert.equal(check('dev', 'ours', 'dev1'), false);
  assert.equal(check('dev', 'vendor', 'vadev'), true);
  assert.equal(check('test', 'vendor', 'vatest'), true);
  assert.equal(check('dev', 'vendor', 'other'), false);
  assert.equal(check('vendor_admin', 'vendor', 'vadmin'), true);
});

test('feedbackReplyLabel：平台始终回复；仅供应商在已复核后显示再次反馈', () => {
  const box = makeSandbox();
  vm.runInContext(extractFn(SRC, 'function feedbackReplyLabel('), box);
  const check = (canReview, status) => {
    box.t = { can_review: canReview, status };
    return vm.runInContext('feedbackReplyLabel(t)', box);
  };
  assert.equal(check(true, '已复核'), '回复');
  assert.equal(check(true, '待复核'), '回复');
  assert.equal(check(false, '已复核'), '再次反馈');
  assert.equal(check(false, '待供应商反馈'), '回复');
});

test('反馈主题：显示库内序号，回复输入框全宽且可纵向调整', () => {
  const render = extractFn(SRC, 'function feedbackThreadHTML(');
  assert.ok(render.includes('反馈 #${t.feedback_no}'));
  const reply = render.indexOf('id="fb_reply_${t.id}"');
  assert.ok(reply > 0 && render.slice(reply, reply + 220).includes('width:100%;box-sizing:border-box;resize:vertical'));
});

test('accToggleClosed：闭环需二次确认，取消不写库，重开不弹确认', async () => {
  const run = async (closed, accepted) => {
    let puts = 0, confirms = 0;
    const box = makeSandbox({
      accIssueById: () => ({ id: 'i1', closed }),
      confirm: () => { confirms++; return accepted; },
      apiPut: async () => { puts++; },
      accRefresh: () => {},
    });
    vm.runInContext(extractFn(SRC, 'function accCloseConfirmText('), box);
    vm.runInContext(extractFn(SRC, 'async function accToggleClosed('), box);
    await vm.runInContext('accToggleClosed("i1")', box);
    return { puts, confirms };
  };
  assert.deepEqual(await run(false, false), { puts: 0, confirms: 1 });
  assert.deepEqual(await run(false, true), { puts: 1, confirms: 1 });
  assert.deepEqual(await run(true, true), { puts: 1, confirms: 0 });
});

test('闭环提醒：创建人与操作人不一致时加强警示，同人/无创建人保持原提示', () => {
  const box = makeSandbox({ me: { username: 'admin', name: '管理员' } });
  vm.runInContext(extractFn(SRC, 'function accCloseConfirmText('), box);
  const text = vm.runInContext('accCloseConfirmText({created_by:"test1"})', box);
  assert.ok(text.includes('人员不一致提醒'));
  assert.ok(text.includes('test1'));
  assert.ok(text.includes('管理员'));
  assert.ok(text.includes('避免误闭环他人创建的问题'));
  assert.equal(vm.runInContext('accCloseConfirmText({created_by:"admin"})', box), '确认将这条验收问题标记为已闭环？');
  assert.equal(vm.runInContext('accCloseConfirmText({})', box), '确认将这条验收问题标记为已闭环？');
  const submit = extractFn(SRC, 'async function submitAccEditIssue(');
  assert.ok(submit.includes('!i.closed && body.closed && !confirm(accCloseConfirmText(i))'), '编辑保存闭环也必须经过同一警示');
});

test('编辑验收问题保存：真实执行确认拦截与正常保存，不出现 i 未定义', async () => {
  const run = async (accepted) => {
    let puts = 0, confirms = 0;
    const box = makeSandbox({
      me: { username: 'admin', name: '管理员' },
      accIssueById: () => ({ id: 'i1', closed: false, created_by: 'test1' }),
      accIssueRead: () => ({ description: '问题', issue_type: '交付件问题' }),
      document: { getElementById: () => ({ value: '1' }) },
      confirm: () => { confirms++; return accepted; },
      apiPut: async () => { puts++; },
      closeModal: () => {}, accRefresh: () => {},
    });
    vm.runInContext(extractFn(SRC, 'function accCloseConfirmText('), box);
    vm.runInContext(extractFn(SRC, 'async function submitAccEditIssue('), box);
    await vm.runInContext('submitAccEditIssue("i1")', box);
    return { puts, confirms };
  };
  assert.deepEqual(await run(false), { puts: 0, confirms: 1 });
  assert.deepEqual(await run(true), { puts: 1, confirms: 1 });
});

test('API 401 状态码与升级过渡恢复：GET 断网/503 自动恢复重试、写请求绝不重放、不重登不丢页', async () => {
  const box = makeSandbox({
    me: { username: 'admin' },
    fetch: async () => ({ status: 401, ok: false, json: async () => ({}) }),
    showLogin: () => {},
  });
  await vm.runInContext('__f.api("/x").catch((e) => { globalThis._err = e; })', box);
  assert.equal(vm.runInContext('_err.status', box), 401);
  assert.equal(vm.runInContext('me', box), null);

  // 场景 1：GET 遇到进程替换 connection refused（fetch reject）→ 等恢复后自动重发成功，不触发 401/showLogin、不刷新路由
  let netCalls = 0, netWaits = 0, netShowLogin = 0;
  const getBox = makeSandbox({
    me: { username: 'admin' },
    fetch: async () => {
      netCalls++;
      if (netCalls === 1) throw new TypeError('fetch failed');
      return { status: 200, ok: true, json: async () => ({ ok: true, n: 42 }) };
    },
    waitForServiceReady: async () => { netWaits++; return true; },
    showLogin: () => { netShowLogin++; },
  });
  const got = await getBox.__f.api('/api/items');
  assert.equal(got.n, 42);
  assert.equal(netCalls, 2, 'GET 应在恢复后重发一次');
  assert.equal(netWaits, 1, '应进入一次升级恢复等待');
  assert.equal(netShowLogin, 0, '升级断网不应触发登录页');

  // 场景 2：GET 收到「非应用错误体」的 503（如代理网关页/空体）→ 进入升级恢复并自动重试
  let s503Calls = 0;
  const b503 = makeSandbox({
    me: { username: 'admin' },
    fetch: async () => {
      s503Calls++;
      return s503Calls === 1
        ? { status: 503, ok: false, json: async () => { throw new SyntaxError('not json'); } }
        : { status: 200, ok: true, json: async () => ({ recovered: 1 }) };
    },
    waitForServiceReady: async () => true,
  });
  const r503 = await b503.__f.api('/api/items');
  assert.equal(r503.recovered, 1);
  assert.equal(s503Calls, 2);

  // 场景 2b（防误判）：业务自身的 JSON 503（如 SQLITE_BUSY「数据库正忙」）与 502（如上游拉取失败）
  // 绝不弹升级遮罩、绝不重试、完整保留后端原文错误与状态码
  for (const tc of [
    { status: 503, text: '数据库正忙，请稍后重试' },
    { status: 502, text: '拉取 PR commits 失败: timeout' },
  ]) {
    let bizCalls = 0, bizWaits = 0;
    const bBiz = makeSandbox({
      me: { username: 'admin' },
      fetch: async () => { bizCalls++; return { status: tc.status, ok: false, statusText: '', json: async () => ({ error: tc.text }) }; },
      waitForServiceReady: async () => { bizWaits++; return true; },
    });
    let bErr = null;
    await bBiz.__f.api('/api/busy').catch((e) => { bErr = e; });
    assert.ok(bErr && bErr.message === tc.text, `${tc.status}: 必须原样透出业务错误文案，不得吞成升级提示`);
    assert.equal(bErr.status, tc.status);
    assert.equal(bErr.transient, undefined, '业务错误不得打 transient 标记');
    assert.equal(bizWaits, 0, '业务 503/502 不得触发升级恢复遮罩');
    assert.equal(bizCalls, 1, '业务 503/502 不得放大重试请求');

    // 业务 503 写请求同理：直接报「数据库正忙」，不误导为「未确认送达」
    let wWaits = 0;
    const bBizW = makeSandbox({
      me: { username: 'admin' },
      fetch: async () => ({ status: 503, ok: false, json: async () => ({ error: tc.text }) }),
      waitForServiceReady: async () => { wWaits++; return true; },
    });
    let wErr = null;
    await bBizW.__f.api('/api/confirm', { method: 'PUT', body: '{}' }).catch((e) => { wErr = e; });
    assert.equal(wErr.message, tc.text);
    assert.equal(wWaits, 0, '业务 503 写请求也不得弹升级遮罩');
  }

  // 场景 3：非 GET（写操作）断网/网关 503 → 即使服务已恢复也绝不自动重放，抛 transient 错误让用户手动重试
  for (const mode of ['net', 503]) {
    let putCalls = 0;
    const putBox = makeSandbox({
      me: { username: 'admin' },
      fetch: async () => {
        putCalls++;
        if (mode === 'net') throw new TypeError('socket hang up');
        return { status: 503, ok: false, json: async () => ({}) };
      },
      waitForServiceReady: async () => true, // 服务已恢复，也不得自动重发写请求
    });
    let caught = null;
    await putBox.__f.api('/api/confirm', { method: 'PUT', body: '{}' }).catch((e) => { caught = e; });
    assert.ok(caught && caught.transient === true, `${mode}: 写失败应抛 transient 标记`);
    assert.equal(putCalls, 1, `${mode}: 写请求严禁自动重放`);
    assert.ok(caught.message.includes('内容已保留'), `${mode}: 提示语应告知内容已保留`);
  }

  // 场景 4：等待超时未恢复 → 不再盲目重试，GET 也抛 transient 由调用方处理
  let timeoutCalls = 0;
  const tBox = makeSandbox({
    me: { username: 'admin' },
    fetch: async () => { timeoutCalls++; throw new TypeError('fetch failed'); },
    waitForServiceReady: async () => false,
  });
  let tErr = null;
  await tBox.__f.api('/api/items').catch((e) => { tErr = e; });
  assert.ok(tErr && tErr.transient === true && timeoutCalls === 1, '超时未恢复不应重发原请求');

  // 场景 5：真实 waitForServiceReady + 遮罩函数（沙盒执行真实源码）：并发单飞共享、健康恢复关闭遮罩、超时退出
  const els = {};
  const maskEl = () => ({
    id: 'upgradeMask', innerHTML: '',
    cls: new Set(),
    classList: { add: (c) => maskElCls.add(c), remove: (c) => maskElCls.delete(c) },
  });
  const maskElCls = new Set();
  const elObj = maskEl();
  const elapsedStub = { textContent: '0' };
  let healthCalls = 0;
  let healthHealthyAfter = 3; // 第 3 次探测恢复健康
  const uBox = vm.createContext({
    Date, setTimeout, clearTimeout, setInterval, clearInterval, AbortController, console,
    fetch: async () => {
      healthCalls++;
      const ok = healthCalls >= healthHealthyAfter;
      return { ok, json: async () => ({ status: ok ? 'ok' : 'starting' }) };
    },
    document: {
      getElementById: (id) => (id === 'upgradeMask' ? (els.upgradeMask || null) : (id === 'upgradeElapsed' ? elapsedStub : null)),
      createElement: () => elObj,
      body: { appendChild: (n) => { els[n.id] = n; } },
    },
  });
  const upgSrc = [
    extractLine(SRC, 'const UPGRADE_MAX_WAIT_MS ='),
    extractLine(SRC, 'let _upgWaitPromise ='),
    extractLine(SRC, 'let _upgTimer ='),
    extractFn(SRC, 'function showUpgradeOverlay('),
    extractFn(SRC, 'function hideUpgradeOverlay('),
    extractFn(SRC, 'function dismissUpgradeOverlay('),
    extractFn(SRC, 'async function probeHealthOnce('),
    extractFn(SRC, 'function waitForServiceReady('),
  ].join('\n');
  vm.runInContext(upgSrc + '\nglobalThis.runWait = waitForServiceReady;', uBox);
  const [rA, rB] = await Promise.all([uBox.runWait(5000), uBox.runWait(5000)]);
  assert.equal(rA, true);
  assert.equal(rB, true);
  assert.equal(healthCalls, 3, '并发两个等待必须单飞共享同一次探测循环');
  assert.ok(!maskElCls.has('show'), '恢复后遮罩必须关闭');
  assert.ok(els.upgradeMask.innerHTML.includes('平台正在升级或重启'), '遮罩文案应说明升级/重启');

  // 二次展示复用旧 DOM 时秒数必须先归零（不闪出上次累计秒数）
  elapsedStub.textContent = '37';
  healthHealthyAfter = healthCalls + 1;
  assert.equal(await uBox.runWait(5000), true);
  assert.equal(elapsedStub.textContent, '0', '第二次展示遮罩应立即把秒数重置为 0');

  // 超时分支：健康检查始终失败，在有限时间内退出且收起遮罩
  healthHealthyAfter = 1e9;
  const healthBefore = healthCalls;
  const timedOut = await uBox.runWait(700);
  assert.equal(timedOut, false, '持续不可达超过 maxWaitMs 应返回 false');
  assert.ok(healthCalls - healthBefore >= 1, '超时前至少探测过一次');
  assert.ok(!maskElCls.has('show'), '超时退出后也不遗留遮罩');
});

test('更新验收情况：此前验收人与当前操作人不一致时增强提醒', () => {
  const box = makeSandbox({ me: { username: 'admin', name: '管理员' } });
  vm.runInContext(extractFn(SRC, 'function accStatusConfirmText('), box);
  const lib = { name: 'demo-lib', acc_status: '通过', accepted_by: 'test1' };
  const text = vm.runInContext('accStatusConfirmText('+JSON.stringify(lib)+',"不通过")', box);
  assert.ok(text.includes('从「通过」更新为「不通过」'));
  assert.ok(text.includes('人员不一致提醒'));
  assert.ok(text.includes('test1'));
  assert.ok(text.includes('管理员'));
  assert.ok(text.includes('避免误改他人的验收结论'));
  assert.equal(vm.runInContext('accStatusConfirmText('+JSON.stringify(lib)+',"通过")', box), '', '状态未变化不提醒');
  assert.equal(vm.runInContext('accStatusConfirmText({name:"x",acc_status:"通过",accepted_by:"admin"},"不通过")', box), '', '同人不提醒');
  assert.equal(vm.runInContext('accStatusConfirmText({name:"x",acc_status:"未验收"},"通过")', box), '', '无此前验收人不提醒');
  const submit = extractFn(SRC, 'async function submitAccStatus(');
  assert.ok(submit.includes('if (warning && !confirm(warning)) return;'));
});

test('验收问题详情路由：#/acceptance/{lib}/issues/{issue} 进入新详情页', () => {
  const route = extractFn(SRC, 'function route(');
  assert.ok(route.includes("parts[3] ? pageAccIssueDetail(parts[1], parts[3])"));
});

test('验收页批量指派：与筛选按钮同一行且位于其前，不新增独立操作栏', () => {
  const render = extractFn(SRC, 'function renderAcceptance(');
  const actions = render.indexOf('<div class="f-actions">');
  const assign = render.indexOf('onclick="openAccAssign()"');
  const apply = render.indexOf('id="accApply"');
  assert.ok(actions >= 0 && assign > actions && assign < apply, '指派按钮应位于筛选按钮前');
  assert.ok(!render.includes('      </div>\n      ${isAdmin() ? `<div style="display:flex'), '不得新增占空间的独立第二行');
});

test('验收问题详情表：使用独立排序状态、排序后的行并绑定表头事件（拍板 #20）', () => {
  const render = extractFn(SRC, 'function renderAccDetail(');
  assert.ok(render.includes("PG.accIssueSort = PG.accIssueSort || { sort: '', desc: false }"));
  assert.ok(render.includes('applyClientSort(l.issues || [], ACC_COLUMNS, sort)'));
  assert.ok(render.includes("tableHTML('acc', ACC_COLUMNS, issues, sort)"));
  assert.ok(render.includes("bindSort(document.getElementById('accIssueBox'), sort"));
});

test('accIssueTypeTag/accCaseLine/accDemoTab：问题类型角标、用例附加行、demo→tab 映射（拍板 #17）', () => {
  const { accIssueTypeTag, accCaseLine, accDemoTab } = makeSandbox().__f;
  // 角标：用例问题 indigo、交付件问题灰、空回退交付件
  assert.ok(accIssueTypeTag('用例问题').includes('t-indigo') && accIssueTypeTag('用例问题').includes('用例问题'));
  assert.ok(accIssueTypeTag('交付件问题').includes('t-gray'));
  assert.ok(accIssueTypeTag('').includes('交付件问题'));
  // 用例附加行：用例问题拼 分支·demo·编号；交付件问题/空字段返回空串
  assert.equal(accCaseLine({ issue_type: '交付件问题', branch: 'b', demo: '黑盒', case_no: 'F-1' }), '');
  assert.equal(accCaseLine({ issue_type: '用例问题' }), '');
  const line = accCaseLine({ issue_type: '用例问题', branch: 'br_a', demo: '白盒', case_no: 'BUG-DEMO-1' });
  assert.ok(line.includes('br_a · 白盒 · BUG-DEMO-1') && line.includes('用例：'));
  // 字段缺失跳过不炸
  assert.ok(accCaseLine({ issue_type: '用例问题', case_no: 'C1' }).includes('C1'));
  // demo→ListCases tab 映射：白盒=demo、黑盒=blackbox、灰盒=graybox、未知=空串
  assert.equal(accDemoTab('白盒'), 'demo');
  assert.equal(accDemoTab('黑盒'), 'blackbox');
  assert.equal(accDemoTab('灰盒'), 'graybox');
  assert.equal(accDemoTab('单元测试'), '');
  assert.equal(accDemoTab(''), '');
});

test('accAccByCell：acc_by 统一口径渲染；指派≠实际验收时 title 提示（拍板 #18）', () => {
  const { accAccByCell } = makeSandbox().__f;
  // 空口径 → 占位符
  assert.equal(accAccByCell({ acc_by: '' }), '<span class="mono">—</span>');
  assert.equal(accAccByCell({}), '<span class="mono">—</span>');
  // 正常渲染人名（aliasName 转平台名）
  const cell = accAccByCell({ acc_by: 'test1', acc_assignee: 'test1', accepted_by: 'test1' });
  assert.ok(cell.includes('test1') || cell.includes('陈桃红') || cell.includes('（test1）'));
  // 指派≠实际验收 → title 说明；无 title 时不含提示
  const diff = accAccByCell({ acc_by: 't1', acc_assignee: 't1', accepted_by: 't2' });
  assert.ok(diff.includes('title="指派 t1') && diff.includes('实际验收 t2'));
  // 相同或单边缺省 → 无 title
  const same = accAccByCell({ acc_by: 't1', acc_assignee: 't1', accepted_by: 't1' });
  assert.ok(!same.includes('title='));
  const noAcc = accAccByCell({ acc_by: 't1', acc_assignee: 't1', accepted_by: '' });
  assert.ok(!noAcc.includes('title='));
});

test('accCustomOpts：候选下拉 = — / 候选 / 自定义…，当前值不在候选→选中自定义（拍板 #17 追加）', () => {
  const { accCustomOpts } = makeSandbox().__f;
  // 空值 → — 选中；含全部候选与自定义选项
  const empty = accCustomOpts(['a', 'b'], '');
  assert.ok(empty.startsWith('<option value="" selected>—</option>'));
  assert.ok(empty.includes('value="a"') && empty.includes('value="b"'));
  assert.ok(empty.includes('自定义…'));
  // 当前值在候选内 → 选中该候选
  const hit = accCustomOpts(['a', 'b'], 'a');
  assert.ok(hit.includes('<option value="a" selected>'));
  assert.ok(!hit.includes('value="__custom__" selected'));
  // 当前值不在候选 → 自定义选中（回填态）
  const custom = accCustomOpts(['a'], 'xx');
  assert.ok(custom.includes('<option value="__custom__" selected>'));
  // 候选值 HTML 转义
  assert.ok(accCustomOpts(['<x>'], '').includes('value="&lt;x&gt;"'));
});

test('accCaseDatalist：快速切换分支时旧请求不得覆盖新候选', async () => {
  const els = {
    ac_branch: { value: 'br1' },
    ac_demo: { value: '黑盒' },
    ac_case_no: { value: '', innerHTML: '' },
    ac_case_no_x: { value: '', style: {} },
  };
  const box = makeSandbox({ document: { getElementById: (id) => els[id] || null } });
  box.PG.accModalLibId = 'lib1';
  box.PG.accLibs = [{ id: 'lib1', batches: [
    { id: 'b1', branch_name: 'br1' }, { id: 'b2', branch_name: 'br2' },
  ] }];
  const pending = new Map();
  box.api = (url) => new Promise((resolve) => pending.set(url, resolve));

  const first = box.__f.accCaseDatalist();
  els.ac_branch.value = 'br2';
  const second = box.__f.accCaseDatalist();
  pending.get('/api/batches/b2/cases?tab=blackbox')([{ case_key: 'NEW-CASE' }]);
  await second;
  pending.get('/api/batches/b1/cases?tab=blackbox')([{ case_key: 'OLD-CASE' }]);
  await first;

  assert.ok(els.ac_case_no.innerHTML.includes('NEW-CASE'));
  assert.ok(!els.ac_case_no.innerHTML.includes('OLD-CASE'), '旧分支响应不得覆盖新分支候选');
});

test('canAccEdit：admin 与我方 test 可编辑；vendor_admin/供应商 test/dev/viewer 不可', () => {
  const mk = (overrides) => makeSandbox({ ...overrides }).__f;
  const asMe = (box, me) => { box.me = me; return box.__f.canAccEdit(); };
  let box = makeSandbox();
  assert.equal(asMe(box, { role: 'admin', org: 'ours' }), true);
  assert.equal(asMe(box, { role: 'test', org: 'ours' }), true);
  assert.equal(asMe(box, { role: 'dev', org: 'ours' }), false);
  assert.equal(asMe(box, { role: 'viewer', org: 'ours' }), false);
  assert.equal(asMe(box, { role: 'vendor_admin', org: 'vendor' }), false);
  assert.equal(asMe(box, { role: 'test', org: 'vendor' }), false);
  assert.equal(box.__f.canAccEdit(), false, '未登录为假');
});

test('accStatusTag：通过=绿 t-ok / 不通过=红 t-bad / 其余（含空）=灰 t-gray', () => {
  const { accStatusTag } = makeSandbox().__f;
  assert.ok(accStatusTag('通过').includes('t-ok'));
  assert.ok(accStatusTag('不通过').includes('t-bad'));
  assert.ok(accStatusTag('未验收').includes('t-gray'));
  assert.ok(accStatusTag('').includes('t-gray'));
});

test('导航：保留修复确认/PR 评审气泡；待办导航与顶栏铃铛下线且不再请求 /api/todos*', async () => {
  const html = fs.readFileSync(path.join(__dirname, '..', 'web', 'index.html'), 'utf8');
  assert.ok(html.includes('title="修复确认"'));
  assert.ok(html.includes('title="PR 评审"'));
  for (const id of ['navFgBadge', 'navPrBadge']) {
    assert.ok(html.includes(`class="todo-badge hidden" id="${id}"`), id);
  }
  // 待办导航、角标、铃铛按钮元素均已移除
  for (const frag of ['data-nav="todos"', 'id="navTodoBadge"', 'id="todoBell"', 'id="bellTodoBadge"']) {
    assert.ok(!html.includes(frag), '不应再包含已下线入口: ' + frag);
  }
  const badgeFn = extractFn(SRC, 'async function refreshNavBadge(');
  assert.ok(badgeFn.includes('fmtTodoCount(s.fix_groups_pending)'));
  assert.ok(badgeFn.includes('fmtTodoCount(s.prs_reviewing)'));

  // 隔离沙盒真实执行 refreshTodoBadge / updateExportBadge：只拉 /api/export-tasks 的 ready，绝不调任何 /api/todos 接口
  const calls = [];
  const badgeEl = { textContent: '', toggled: null, classList: { toggle: (_c, v) => { badgeEl.toggled = v; } } };
  const box = vm.createContext({
    document: { getElementById: (id) => (id === 'navExportBadge' ? badgeEl : null) },
    api: async (...args) => { calls.push(args); return { ready: 3 }; },
    fmtTodoCount: (n) => String(n),
  });
  vm.runInContext(extractFn(SRC, 'function updateExportBadge(') + '\n'
    + extractFn(SRC, 'async function refreshTodoBadge(') + '\nthis.runBadge = refreshTodoBadge; this.updateExportBadge = updateExportBadge;', box);
  await box.runBadge();
  assert.deepEqual(calls, [['/api/export-tasks']], '角标刷新只以单参数 GET 请求导出任务接口，不传布尔 opts');
  assert.equal(badgeEl.textContent, '3');
  assert.equal(badgeEl.toggled, false, '有完成导出时角标应显示');
  box.updateExportBadge(0);
  assert.equal(badgeEl.toggled, true, 'updateExportBadge(0) 应隐藏角标');
  const exportTasksSrc = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'export-tasks.js'), 'utf8');
  assert.ok(exportTasksSrc.includes('updateExportBadge(d.ready)'), '导出任务页应复用列表响应的 ready 刷新角标');

  // #/todos 老书签重定向必须替换当前历史项而非压栈，避免浏览器后退死循环
  const appSrc = SRC;
  assert.ok(appSrc.includes("case 'todos': location.replace('#/dash'); return;"), '#/todos 应使用 location.replace 重定向');
});

test('导航：侧栏适度收窄，管理入口统一命名为库与批次', () => {
  const html = fs.readFileSync(path.join(__dirname, '..', 'web', 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '..', 'web', 'css', 'app.css'), 'utf8');
  assert.ok(css.includes('.side{width:184px;'));
  assert.ok(html.includes('title="库与批次"'));
  assert.ok(!html.includes('库与批次 · 同步'));
  assert.ok(SRC.includes("setCrumb('库与批次')"));
  assert.ok(!SRC.includes('库与批次 · 同步'));
  assert.ok(!SRC.includes('库与批次·同步'));
});

test('PR 评审页：会话首次进入默认筛选评审中，待办口径和清空逻辑不受影响', () => {
  assert.ok(SRC.includes("PG.prFilter = PG.prFilter || { library_id: '', lib_type: '', vendor: '', tags: [], status: ['评审中'], result: [], branch: '', q: '', reviewer: '', sort: 'submitted_at', desc: true };"));
  const box = makeSandbox();
  vm.runInContext(extractFn(SRC, 'function prQueryFilter('), box);
  const out = vm.runInContext('prQueryFilter("", {status:["评审中"]}, "tester")', box);
  assert.deepEqual(Array.from(out.status), [], '显式空 hash 仍按原逻辑清空状态');
});

// ---- 标签多样化配色（2026-12-01）：语义色保留，其余按哈希稳定取色，避开蓝/框架色 ----
test('tagColorCls：非语义标签哈希取色稳定，配色盘避开蓝与框架类型色', () => {
  const box = makeSandbox();
  const palette = vm.runInContext('TAG_PALETTE', box);
  assert.ok(Array.isArray(palette) && palette.length >= 3, '配色盘至少 3 色才谈得上多样化');
  // 禁用色：蓝（链接 t-pri）、框架色（RN t-teal / Flutter t-purple / SDK t-indigo）、
  // 语义色（高 t-warn / 第一批 t-ok / 第二批 t-slate）、错误红 t-bad、默认灰 t-gray
  const banned = ['t-pri', 't-teal', 't-purple', 't-indigo', 't-warn', 't-ok', 't-slate', 't-bad', 't-gray'];
  for (const c of palette) assert.ok(!banned.includes(c), `配色盘不得含禁用色 ${c}`);
  const samples = ['1201-vodscan召回率', '1123高优', '回归', '长稳', '安全专项', 'P0', 'demo', '第三批', '性能', '兼容性'];
  const colors = new Set();
  for (const t of samples) {
    const c1 = vm.runInContext(`tagColorCls(${JSON.stringify(t)})`, box);
    const c2 = vm.runInContext(`tagColorCls(${JSON.stringify(t)})`, box);
    assert.equal(c1, c2, `同一标签必须稳定同色: ${t}`);
    assert.ok(palette.includes(c1), `${t} 取色必须落在配色盘内`);
    colors.add(c1);
  }
  assert.ok(colors.size >= 3, `10 个样例标签至少散到 3 种颜色，实际 ${colors.size}`);
});

test('tagsHTML：语义色规则保留，非语义标签走配色盘且全站同色', () => {
  const box = makeSandbox();
  const html = vm.runInContext('tagsHTML("高1,第一批,第二批,1201-vodscan召回率")', box);
  assert.ok(html.includes('tag t-warn">高1'), '含「高」仍为橙');
  assert.ok(html.includes('tag t-ok">第一批'), '第一批仍为绿');
  assert.ok(html.includes('tag t-slate">第二批'), '第二批仍为蓝灰');
  const recallCls = vm.runInContext('tagColorCls("1201-vodscan召回率")', box);
  assert.ok(html.includes(`tag ${recallCls}">1201-vodscan召回率`), '召回率标签用配色盘色');
  assert.ok(!html.includes('t-gray'), '非语义标签不再一律浅灰');
  // 空/纯空白输入仍回退占位符
  assert.ok(vm.runInContext('tagsHTML("")', box).includes('—'));
  assert.ok(vm.runInContext('tagsHTML(" , ")', box).includes('—'));
  // XSS：标签文本必须转义
  const xss = vm.runInContext('tagsHTML("<img src=x onerror=alert(1)>")', box);
  assert.ok(!xss.includes('<img'), '标签文本必须 esc 转义');
});

test('标签配色盘 CSS 类齐全（app.css 与 TAG_PALETTE 契约）', () => {
  const css = fs.readFileSync(path.join(__dirname, '..', 'web', 'css', 'app.css'), 'utf8');
  const box = makeSandbox();
  const palette = vm.runInContext('TAG_PALETTE', box);
  for (const c of palette) assert.ok(css.includes(`.${c}{`), `app.css 缺少配色类 .${c}`);
});


// ---- 库与批次：单库同步入口 ----
test('单库同步按钮：走单库接口、阻止展开行，同步期间禁用', async () => {
  assert.ok(SRC.includes('event.stopPropagation();runLibSync'), '按钮点击不得触发展开批次行');
  assert.ok(SRC.includes('syncTaskBusy() || !l._bs.length'), '无批次或本地任务进行中必须禁用');
  assert.ok(SRC.includes("l._bs.some((b) => b.sync_status === 'syncing')"), '任一批次同步中必须禁用（不能受 failed 聚合优先级影响）');
  let posted = '', tick, cleared = 0, refreshed = 0;
  let batches = [{ library_id: 'lib/1', sync_status: 'syncing', last_synced_at: 100 }];
  const btn = { disabled: false, textContent: '同步' };
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib/1', _lastSync: 100 }] },
    libID: 'lib/1', btn,
    apiPost: async (p) => { posted = p; return { status: 'started' }; },
    setInterval: (fn, ms) => { tick = fn; assert.equal(ms, 3000); return 7; },
    clearInterval: (id) => { assert.equal(id, 7); cleared++; },
    allBatches: async () => batches,
    pageAdmin: () => { refreshed++; },
    location: { hash: '#/admin' },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  assert.equal(posted, '/api/libraries/lib%2F1/sync');
  assert.equal(btn.disabled, true);
  assert.equal(btn.textContent, '同步中…');
  await tick(); // 先观察到 syncing：即使 last_synced_at 尚未前进也不能提前结束
  assert.equal(cleared, 0);
  assert.equal(refreshed, 0);
  batches = [{ library_id: 'lib/1', sync_status: 'ok', last_synced_at: 101 }];
  await tick();
  assert.equal(cleared, 1);
  assert.equal(refreshed, 1);
});

test('单库同步：快速完成未观察到 syncing 时，按同步时间前进刷新', async () => {
  let tick, cleared = 0, refreshed = 0;
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    apiPost: async () => ({ status: 'started' }),
    setInterval: (fn) => { tick = fn; return 9; },
    clearInterval: () => { cleared++; },
    allBatches: async () => [{ library_id: 'lib1', sync_status: 'ok', last_synced_at: 101 }],
    pageAdmin: () => { refreshed++; },
    location: { hash: '#/admin' },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  await tick();
  assert.equal(cleared, 1);
  assert.equal(refreshed, 1);
});

test('单库同步：接口失败恢复按钮并提示，不启动轮询', async () => {
  let timerStarted = false, message = '';
  const btn = { disabled: false, textContent: '同步' };
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn,
    apiPost: async () => { throw new Error('同步器未启用'); },
    setInterval: () => { timerStarted = true; },
    alert: (s) => { message = s; },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  assert.equal(timerStarted, false);
  assert.equal(btn.disabled, false);
  assert.equal(btn.textContent, '同步');
  assert.equal(message, '同步器未启用');
});

test('单库同步：轮询失败停止等待并刷新，离开页面后不强制跳回', async () => {
  let tick, cleared = 0, refreshed = 0;
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    apiPost: async () => ({ status: 'started' }),
    setInterval: (fn) => { tick = fn; return 11; },
    clearInterval: () => { cleared++; },
    allBatches: async () => { throw new Error('网络错误'); },
    pageAdmin: () => { refreshed++; },
    location: { hash: '#/dashboard' },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  await tick();
  assert.equal(cleared, 1);
  assert.equal(refreshed, 0, '离开 admin 页后不得强制跳回');
});


test('单库同步：轮询只请求当前库，并在页面重渲后保持防重入', async () => {
  let posts = 0, tick, requested = '', refreshed = 0;
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    apiPost: async () => { posts++; return { status: 'started' }; },
    setInterval: (fn) => { tick = fn; return 1; },
    clearInterval: () => {},
    allBatches: async (id) => {
      requested = id;
      return [{ library_id: 'lib1', sync_status: 'ok', last_synced_at: 101 }];
    },
    pageAdmin: () => { refreshed++; },
    location: { hash: '#/admin' },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  await vm.runInContext('runLibSync(libID, btn)', box);
  assert.equal(posts, 1, '重渲或重复点击不得再次触发后端任务');
  await tick();
  assert.equal(requested, 'lib1', '轮询必须走单库批次接口');
  assert.equal(refreshed, 1);
});

test('单库同步：等待超过 10 分钟停止轮询并刷新提示', async () => {
  let now = 0, tick, cleared = 0, refreshed = 0, message = '';
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    Date: { now: () => now },
    apiPost: async () => ({ status: 'started' }),
    setInterval: (fn) => { tick = fn; return 2; },
    clearInterval: () => { cleared++; },
    allBatches: async () => [{ library_id: 'lib1', sync_status: 'syncing', last_synced_at: 100 }],
    pageAdmin: () => { refreshed++; },
    alert: (s) => { message = s; },
    location: { hash: '#/admin' },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  now = 10 * 60 * 1000;
  await tick();
  assert.equal(cleared, 1);
  assert.equal(refreshed, 1);
  assert.match(message, /超时/);
});

test('单库同步：离开 admin 页立即停止轮询且不再请求', async () => {
  let tick, cleared = 0, reads = 0;
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    apiPost: async () => ({ status: 'started' }),
    setInterval: (fn) => { tick = fn; return 3; },
    clearInterval: () => { cleared++; },
    allBatches: async () => { reads++; return []; },
    location: { hash: '#/dashboard' },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  await tick();
  assert.equal(cleared, 1);
  assert.equal(reads, 0);
});


// ---- 库与批次：全量同步确认及全量/单库互斥 ----
test('全量立即同步：取消二次确认时不发请求', async () => {
  let posts = 0, confirms = 0;
  const box = makeSandbox({
    PG: { admSt: { running: false }, admSyncJobs: {} },
    confirm: (msg) => { confirms++; assert.match(msg, /全量同步/); return false; },
    apiPost: async () => { posts++; return {}; },
    pageAdmin: () => {},
    setInterval: () => 1,
  });
  await vm.runInContext('runSync()', box);
  assert.equal(confirms, 1);
  assert.equal(posts, 0);
});

test('全量立即同步：确认后调用全量接口，忙碌时不重复触发', async () => {
  let posts = 0, confirms = 0;
  const box = makeSandbox({
    PG: { admSt: { running: false }, admSyncJobs: {} },
    confirm: () => { confirms++; return true; },
    apiPost: async (url) => { posts++; assert.equal(url, '/api/sync/run'); return {}; },
    pageAdmin: () => {},
    setInterval: () => 1,
    alert: () => {},
  });
  await vm.runInContext('runSync()', box);
  assert.equal(posts, 1);
  assert.equal(confirms, 1);
  box.PG.admSt.running = true;
  await vm.runInContext('runSync()', box);
  assert.equal(posts, 1, '全量运行中不得重复触发');
  assert.equal(confirms, 1, '忙碌时应先拦截，不再弹确认');
  box.PG.admSt.running = false;
  box.PG.admSyncJobs = { lib1: {} };
  await vm.runInContext('runSync()', box);
  assert.equal(posts, 1, '单库运行中不得启动全量同步');
  assert.equal(confirms, 1);
});

test('单库同步：全量运行中不发单库请求', async () => {
  let posts = 0, message = '';
  const box = makeSandbox({
    PG: { admSt: { running: true }, admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    apiPost: async () => { posts++; return {}; },
    alert: (s) => { message = s; },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  assert.equal(posts, 0);
  assert.match(message, /全量同步/);
});

test('同步按钮：全量或单库任务运行时禁用', () => {
  assert.ok(SRC.includes('function syncTaskBusy()'), '应有统一的全量忙碌状态判断');
  assert.ok(SRC.includes("${syncTaskBusy() ? 'disabled' : ''}"), '全量按钮应跟随忙碌状态禁用');
  assert.ok(SRC.includes('syncTaskBusy() || !l._bs.length'), '单库按钮在全量或任一单库运行中必须禁用');
});


test('单库同步：其他单库运行中不发请求', async () => {
  let posts = 0, message = '';
  const box = makeSandbox({
    PG: { admSt: { running: false }, admSyncJobs: { other: {} }, admLibs: [{ id: 'lib1', _lastSync: 100 }] },
    libID: 'lib1', btn: null,
    apiPost: async () => { posts++; return {}; },
    setInterval: () => 1,
    alert: (s) => { message = s; },
  });
  await vm.runInContext('runLibSync(libID, btn)', box);
  assert.equal(posts, 0);
  assert.match(message, /单库|全量/);
});


// ---- 库与批次：多选库批量同步 ----
test('批量同步：库行复选、全选筛选、确认按钮与批量接口存在', () => {
  assert.ok(SRC.includes("key: '_sel'"), '库列表必须有选择列');
  const css = fs.readFileSync(path.join(__dirname, '..', 'web', 'css', 'app.css'), 'utf8');
  assert.ok(css.includes('#admLibBox>table{min-width:1180px}'), '多选列加入后窄视口必须走横向滚动而非逐字换行');
  assert.ok(SRC.includes('admSyncToggleFiltered(true)'), '必须支持全选当前筛选');
  assert.ok(SRC.includes('runSelectedLibSync()'), '必须有批量同步入口');
  assert.ok(SRC.includes("'/api/libraries/sync'"), '批量入口必须走后端批量接口');
  assert.ok(!SRC.includes("Promise.all(ids.map"), '不得并发触发多个单库强制同步');
});

test('批量选择：清理已删除库、单选切换、全选/清空当前筛选', () => {
  const box = makeSandbox({
    PG: {
      admLibs: [{ id: 'a' }, { id: 'b' }, { id: 'c' }],
      admSyncSelected: new Set(['a', 'ghost']),
      admViewLibIDs: ['b', 'c'],
    },
  });
  vm.runInContext([
    extractFn(SRC, 'function admSyncSelection('),
    extractFn(SRC, 'function admSyncSelectedIDs('),
    extractFn(SRC, 'function admSyncToggle('),
    extractFn(SRC, 'function admSyncToggleFiltered('),
  ].join('\n'), box);
  const selectedJSON = () => JSON.stringify(vm.runInContext('admSyncSelectedIDs()', box));
  assert.equal(selectedJSON(), '["a"]', '已删除库不得进入批量请求');
  vm.runInContext("admSyncToggle('b', true)", box);
  assert.equal(selectedJSON(), '["a","b"]');
  vm.runInContext('admSyncToggleFiltered(true)', box);
  assert.equal(selectedJSON(), '["a","b","c"]');
  vm.runInContext('admSyncToggleFiltered(false)', box);
  assert.equal(selectedJSON(), '["a"]');
});

test('批量同步：忙碌状态包含后端批量任务', () => {
  const box = makeSandbox({ PG: { admSt: { running: false, library_batch: { running: true } }, admSyncJobs: {} } });
  assert.equal(vm.runInContext('syncTaskBusy()', box), true);
  box.PG.admSt.library_batch.running = false;
  assert.equal(vm.runInContext('syncTaskBusy()', box), false);
});

test('批量同步：去重选择只发一个请求，轮询完成展示成功和失败数', async () => {
  let path = '', body, tick, cleared = 0, refreshed = 0, message = '';
  const box = makeSandbox({
    PG: {
      admLibs: [{ id: 'a' }, { id: 'b' }],
      admSyncSelected: new Set(['b', 'a']),
      admSt: {}, admSyncJobs: {},
    },
    confirm: (s) => { assert.match(s, /2 个库/); return true; },
    apiPost: async (p, b) => { path = p; body = b; return { status: 'started', total: 2 }; },
    fetch: async () => ({ ok: true, json: async () => ({ running: false, library_batch: { running: false, total: 2, completed: 2, succeeded: 1, failed: 1 } }) }),
    setInterval: (fn) => { tick = fn; return 11; },
    clearInterval: (id) => { assert.equal(id, 11); cleared++; },
    pageAdmin: () => { refreshed++; },
    alert: (s) => { message = s; },
    location: { hash: '#/admin' },
  });
  vm.runInContext([
    extractFn(SRC, 'function admSyncSelection('),
    extractFn(SRC, 'function admSyncSelectedIDs('),
    extractFn(SRC, 'async function runSelectedLibSync('),
  ].join('\n'), box);
  await vm.runInContext('runSelectedLibSync()', box);
  assert.equal(path, '/api/libraries/sync');
  assert.equal(JSON.stringify(body), '{"library_ids":["b","a"]}');
  await tick();
  assert.equal(cleared, 1);
  assert.equal(refreshed, 2, '启动和完成均应刷新页面');
  assert.match(message, /成功 1.*失败 1/);
  assert.equal(vm.runInContext('syncTaskBusy()', box), false, '完成后必须清理本地批量任务');
});

test('批量同步：取消确认不发请求', async () => {
  let posts = 0;
  const box = makeSandbox({
    PG: { admLibs: [{ id: 'a' }], admSyncSelected: new Set(['a']), admSt: {}, admSyncJobs: {} },
    confirm: () => false,
    apiPost: async () => { posts++; },
  });
  vm.runInContext([
    extractFn(SRC, 'function admSyncSelection('),
    extractFn(SRC, 'function admSyncSelectedIDs('),
    extractFn(SRC, 'async function runSelectedLibSync('),
  ].join('\n'), box);
  await vm.runInContext('runSelectedLibSync()', box);
  assert.equal(posts, 0);
});


// ---- 项目验收：非问题判定、统计与编辑联动 ----
test('accLibIssueStat：非问题不计入问题总数和未闭环数，但列表数据仍保留', () => {
  const { accLibIssueStat } = makeSandbox().__f;
  const lib = { issues: [
    { verdict: '是问题', closed: false },
    { verdict: '是问题', closed: true },
    { verdict: '非问题', closed: true },
    { closed: false }, // 老数据未带 verdict 时按是问题兼容
  ] };
  const stat = accLibIssueStat(lib);
  assert.equal(stat.total, 3);
  assert.equal(stat.open, 2);
  assert.equal(lib.issues.length, 4, '统计过滤不得修改原始列表');
});

test('验收判定筛选：主列表默认全部，按是问题/非问题筛选库', () => {
  const { accDefaultFilter, accLibFilterMatch } = makeSandbox().__f;
  const pf = accDefaultFilter();
  assert.equal(pf.verdict, '');
  const lib = { name: 'lib-a', project_type: 'RN', tags: '第一批', dev_owner: '', acc_by: '', acc_status: '未验收', issues: [
    { verdict: '非问题', closed: true },
  ] };
  assert.equal(accLibFilterMatch(lib, pf), true);
  pf.verdict = '非问题';
  assert.equal(accLibFilterMatch(lib, pf), true);
  pf.verdict = '是问题';
  assert.equal(accLibFilterMatch(lib, pf), false);
  lib.issues.push({ verdict: '是问题', closed: false });
  assert.equal(accLibFilterMatch(lib, pf), true);
});

test('验收问题编辑表单：判定和理由位于描述后、闭环前，并随判定联动', () => {
  const form = extractFn(SRC, 'function accIssueFormBody(');
  assert.ok(form.includes('id="ac_verdict"'));
  assert.ok(form.includes('id="ac_verdict_note"'));
  assert.ok(form.indexOf('ac_desc') < form.indexOf('ac_verdict'));
  assert.ok(form.indexOf('ac_verdict') < form.indexOf('ac_closed'));
  const columns = SRC.slice(SRC.indexOf('const ACC_COLUMNS ='), SRC.indexOf('LISTCOLS.acc ='));
  assert.ok(columns.includes("key: 'verdict'"), '详情列表只新增一列验收判定');
  assert.ok(!columns.includes("key: 'verdict_note'"), '判定理由不单独做列表列');
  assert.ok(columns.includes("i.verdict === '非问题'"), '非问题行必须有独立操作分支');
});

test('accVerdictChanged：非问题自动闭环且禁止手改，改回是问题自动重开', () => {
  const els = {
    ac_desc: { value: '疑似问题' },
    ac_type: { value: '交付件问题' },
    ac_verdict: { value: '非问题' },
    ac_verdict_note: { value: '与开发确认是预期行为' },
    ac_closed: { value: '0', disabled: false },
    ac_verdict_required: { textContent: '', style: {} },
  };
  const box = makeSandbox({ document: { getElementById: (id) => els[id] } });
  vm.runInContext(extractFn(SRC, 'function accVerdictChanged('), box);
  vm.runInContext('accVerdictChanged()', box);
  assert.equal(els.ac_closed.value, '1');
  assert.equal(els.ac_closed.disabled, true);
  assert.equal(els.ac_verdict_required.textContent, '*');
  els.ac_verdict.value = '是问题';
  vm.runInContext('accVerdictChanged()', box);
  assert.equal(els.ac_closed.value, '0');
  assert.equal(els.ac_closed.disabled, false);
  vm.runInContext(extractFn(SRC, 'function accIssueRead('), box);
  const body = vm.runInContext('accIssueRead()', box);
  assert.equal(body.verdict, '是问题');
  assert.equal(body.verdict_note, '与开发确认是预期行为');
});

test('非问题行操作：不显示普通重开，只保留编辑和删除', () => {
  const columns = SRC.slice(SRC.indexOf('const ACC_COLUMNS ='), SRC.indexOf('LISTCOLS.acc ='));
  assert.ok(columns.includes("i.verdict === '非问题' ? '' : `<button"));
  const detail = extractFn(SRC, 'function renderAccIssueDetail(');
  assert.ok(detail.includes('验收判定'));
  assert.ok(detail.includes('判定理由'));
  assert.ok(detail.includes("i.verdict !== '非问题'"), '详情页非问题也不得显示普通闭环/重开');
});
