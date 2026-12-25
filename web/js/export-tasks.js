// 图片附件异步导出：选择弹框、任务列表、进度与下载。
// 依赖 app.js 的全局 api/openModal 等；纯函数同时挂 ExportTaskPure 供 node:test 覆盖。

function attachmentExportQuery(source, params = {}) {
  const p = new URLSearchParams();
  if (source) p.set('source', source);
  ['batch_id', 'library_id', 'vendor'].forEach((k) => {
    if (params[k]) p.set(k, params[k]);
  });
  return p.toString();
}
function attachmentExcelURL(source, params = {}) {
  const path = { batch: 'batch', blackbox: 'blackbox', demo: 'demo', graybox: 'graybox' }[source];
  const q = attachmentExportQuery('', params);
  return `/api/export/${path}.xlsx${q ? '?' + q : ''}`;
}
function exportStatusMeta(status) {
  return {
    queued: ['排队中', 't-gray'], running: ['打包中', 't-warn'], succeeded: ['可下载', 't-ok'],
    failed: ['失败', 't-bad'], expired: ['已过期', 't-gray'], canceled: ['已取消', 't-gray'],
  }[status] || [status, 't-gray'];
}
function exportProgressText(task) {
  if (task.status === 'succeeded') return `${task.processed_files}/${task.total_files} 个已处理`;
  if (task.status === 'queued') return '等待后台执行';
  if (task.status === 'running') return `${task.processed_files}/${task.total_files} 个已处理`;
  return '—';
}
function fmtExportBytes(n) {
  n = Number(n || 0);
  if (n >= 1024 * 1024 * 1024) return (n / 1024 / 1024 / 1024).toFixed(2) + ' GB';
  if (n >= 1024 * 1024) return (n / 1024 / 1024).toFixed(1) + ' MB';
  if (n >= 1024) return (n / 1024).toFixed(1) + ' KB';
  return n + ' B';
}

function attachmentPrecheckPlan(status, files) {
  if ([400, 401, 403, 404].includes(status)) return 'block';
  if (status !== 200 || !files) return 'excel';
  return 'modal';
}

// startAttachmentExport 预检失败不阻塞纯表格下载；有图片时才提供异步附件包选项。
async function startAttachmentExport(source, params = {}) {
  const query = attachmentExportQuery(source, params);
  let pre;
  try {
    pre = await api('/api/export/preflight?' + query);
  } catch (err) {
    if (attachmentPrecheckPlan(err.status, 0) === 'block') {
      alert('导出预检失败：' + err.message);
      return;
    }
    window.open(attachmentExcelURL(source, params));
    alert('表格已开始下载；图片预检未完成，可稍后在「导出任务」创建附件包。');
    return;
  }
  if (attachmentPrecheckPlan(200, pre.files) === 'excel') {
    window.open(attachmentExcelURL(source, params));
    return;
  }
  openModal(`
    <div class="modal-h"><b>导出表格与图片附件</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
    <div class="modal-b">
      <div class="hint blue">可选择纯表格立即下载、表格+附件 ZIP 异步打包，或含图片 Excel 异步生成。大任务均在后台排队，避免影响平台使用。</div>
      <div class="kv" style="grid-template-columns:110px 1fr">
        <div class="k">导出范围</div><div>${esc(pre.name || source)}</div>
        <div class="k">条目 / 图片</div><div>${pre.items} 条 / ${pre.files} 张</div>
        <div class="k">图片原始大小</div><div>${fmtExportBytes(pre.bytes)}</div>
      </div>
      <div style="margin-top:14px;color:var(--sub);font-size:13px">异步任务可离开当前页面，在左侧「导出任务」查看进度并下载；产物保留 7 天。</div>
    </div>
    <div class="modal-f"><button class="btn" onclick="closeModal()">取消</button>
      <button class="btn" id="exportTableOnly">仅导出表格</button>
      <button class="btn" id="exportImageXlsx">导出表格（含图片）</button>
      <button class="btn btn-pri" id="exportTableAndZip">导出表格及全部图片附件</button></div>`);
  document.getElementById('exportTableOnly').onclick = () => {
    closeModal();
    window.open(attachmentExcelURL(source, params));
  };
  document.getElementById('exportImageXlsx').onclick = async (ev) => {
    ev.currentTarget.disabled = true;
    closeModal();
    try {
      const task = await apiPost('/api/export-tasks', { source, output_type: 'xlsx', ...params });
      openModal(`
        <div class="modal-h"><b>含图片表格已进入导出队列</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
        <div class="modal-b"><div class="hint blue">${pre.files} 张图片将在后台嵌入 Excel。可离开本页，稍后到「导出任务」下载，产物保留 7 天。</div></div>
        <div class="modal-f"><button class="btn" onclick="closeModal()">留在本页</button>
          <button class="btn btn-pri" onclick="closeModal();go('#/exports')">前往导出任务</button></div>`);
      refreshTodoBadge();
      return task;
    } catch (err) {
      alert('含图片表格任务创建失败：' + err.message);
    }
  };
  document.getElementById('exportTableAndZip').onclick = async (ev) => {
    ev.currentTarget.disabled = true;
    closeModal();
    window.open(attachmentExcelURL(source, params));
    try {
      const task = await apiPost('/api/export-tasks', { source, ...params });
      openModal(`
        <div class="modal-h"><b>附件包已进入导出队列</b><div class="spacer"></div><button class="btn btn-sm" onclick="closeModal()">×</button></div>
        <div class="modal-b"><div class="hint blue">表格已开始下载；${pre.files} 张图片将在后台打包。可离开本页，稍后到「导出任务」下载。</div></div>
        <div class="modal-f"><button class="btn" onclick="closeModal()">留在本页</button>
          <button class="btn btn-pri" onclick="closeModal();go('#/exports')">前往导出任务</button></div>`);
      refreshTodoBadge();
      return task;
    } catch (err) {
      alert('表格已下载，但附件任务创建失败：' + err.message);
    }
  };
}

async function pageExportTasks(force = false) {
  const seq = PG._seq;
  setNav('exports'); setCrumb('导出任务');
  if (!force) renderIntoS(seq, '<div class="empty">加载中…</div>');
  try {
    const d = await api('/api/export-tasks' + (PG.exportAll && isAdmin() ? '?all=1' : ''));
    if (seq !== PG._seq) return;
    const rows = (d.items || []).map((t) => {
      const [label, cls] = exportStatusMeta(t.status);
      const result = t.result || {};
      const actions = [];
      if (t.status === 'succeeded') actions.push(`<a class="btn btn-pri btn-sm" href="/api/export-tasks/${t.id}/file" onclick="setTimeout(()=>refreshTodoBadge(),300)">${t.output_type === 'xlsx' ? '下载 Excel' : '下载 ZIP'}</a>`);
      if (['queued', 'running'].includes(t.status)) actions.push(`<button class="btn btn-sm" onclick="exportTaskAction('${t.id}','cancel')">取消</button>`);
      if (t.status === 'failed') actions.push(`<button class="btn btn-sm" onclick="exportTaskAction('${t.id}','retry')">重试</button>`);
      if (!['queued', 'running'].includes(t.status)) actions.push(`<button class="btn btn-sm" onclick="exportTaskAction('${t.id}','delete')">删除记录</button>`);
      return `<tr>
        <td><b>${esc(t.name)}</b><div class="mono" style="font-size:11px">${t.output_type === 'xlsx' ? '含图片 Excel' : '附件 ZIP'} · ${esc(t.source_type)}</div></td>
        <td>${t.total_files} 张<div class="mono" style="font-size:11px">${fmtExportBytes(t.total_bytes)}</div></td>
        <td>${tag(cls, label)}<div class="mono" style="font-size:11px;margin-top:4px">${exportProgressText(t)}</div>
          ${t.downloaded_at ? '<div class="mono" style="font-size:11px">已下载，仍可再次下载</div>' : ''}
          ${['queued', 'running'].includes(t.status) ? `<progress max="${t.total_files || 1}" value="${t.processed_files || 0}" style="width:120px;height:8px"></progress>` : ''}</td>
        <td>${t.file_size ? fmtExportBytes(t.file_size) : '—'}${result.missing_files ? `<div style="color:var(--warn);font-size:11px">${result.missing_files} 个源文件缺失</div>` : ''}</td>
        <td>${esc(t.requested_by)}</td><td>${fmtTime(t.created_at)}</td>
        <td><div style="display:flex;gap:6px;flex-wrap:wrap">${actions.join('')}</div>
          ${t.error ? `<div title="${esc(t.error)}" style="color:var(--bad);font-size:11px;margin-top:5px;max-width:240px">${esc(t.error)}</div>` : ''}
          ${t.status === 'expired' ? '<div class="mono" style="font-size:11px">产物已清理，请重新导出</div>' : ''}</td>
      </tr>`;
    }).join('');
    renderIntoS(seq, `
      <div class="hint blue" style="display:flex;align-items:center">纯表格立即下载；含图片 Excel 和附件 ZIP 在后台单任务排队生成，本人首次下载后清除提醒，文件仍保留 7 天。
        <div class="spacer"></div>
        ${d.can_view_all ? `<button class="btn btn-sm" onclick="PG.exportAll=!PG.exportAll;pageExportTasks()">${PG.exportAll ? '只看我的' : '查看全部'}</button>` : ''}
        <button class="btn btn-sm" onclick="pageExportTasks(true)">刷新</button></div>
      <div class="card"><div class="card-h"><b>附件导出任务</b><span class="mono">${(d.items || []).length} 条</span></div>
        <div class="card-b" style="padding:0;overflow:auto"><table>
          <tr><th>任务</th><th>图片</th><th>状态 / 进度</th><th>产物</th><th>创建人</th><th>创建时间</th><th>操作</th></tr>
          ${rows || '<tr><td colspan="7"><div class="empty">还没有附件导出任务；可在批次或数据统计页选择“导出表格及全部图片附件”。</div></td></tr>'}
        </table></div></div>`);
    updateExportBadge(d.ready); // 列表响应已带本人 ready 计数，直接刷新角标不重复拉列表
    if ((d.items || []).some((t) => ['queued', 'running'].includes(t.status))) {
      setTimeout(() => { if (seq === PG._seq && location.hash === '#/exports') pageExportTasks(true); }, 5000);
    }
  } catch (err) { pageError(err); }
}

async function exportTaskAction(id, action) {
  const labels = { cancel: '取消该导出任务？', retry: '按原筛选和权限快照重试该任务？', delete: '删除该任务记录及附件包？' };
  if (!confirm(labels[action])) return;
  try {
    if (action === 'delete') await apiDel('/api/export-tasks/' + id);
    else await apiPost(`/api/export-tasks/${id}/${action}`);
    await pageExportTasks(true);
  } catch (err) { alert(err.message); }
}

const ExportTaskPure = { attachmentExportQuery, attachmentExcelURL, attachmentPrecheckPlan, exportStatusMeta, exportProgressText, fmtExportBytes };
if (typeof module !== 'undefined' && module.exports) module.exports = ExportTaskPure;
