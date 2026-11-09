const { test } = require('node:test');
const assert = require('node:assert/strict');
const p = require('../web/js/export-tasks.js');

test('附件预检与 Excel 使用同筛选参数，不带 source 到 Excel', () => {
  const params = { batch_id: 'b 1', library_id: 'lib/1', vendor: 'v&1' };
  const q = p.attachmentExportQuery('batch', params);
  const got = new URLSearchParams(q);
  assert.equal(got.get('source'), 'batch');
  assert.equal(got.get('batch_id'), 'b 1');
  assert.equal(got.get('library_id'), 'lib/1');
  assert.equal(got.get('vendor'), 'v&1');
  const excel = p.attachmentExcelURL('batch', { batch_id: 'b 1' });
  assert.ok(excel.startsWith('/api/export/batch.xlsx?'));
  assert.equal(new URLSearchParams(excel.split('?')[1]).get('source'), null);
});

test('空筛选与四类导出路径', () => {
  for (const source of ['batch', 'blackbox', 'demo', 'graybox']) {
    assert.equal(p.attachmentExcelURL(source), `/api/export/${source}.xlsx`);
  }
  assert.equal(p.attachmentExportQuery('demo', { batch_id: '', vendor: '' }), 'source=demo');
});

test('任务状态与进度文案', () => {
  assert.deepEqual(p.exportStatusMeta('succeeded'), ['可下载', 't-ok']);
  assert.deepEqual(p.exportStatusMeta('failed'), ['失败', 't-bad']);
  assert.deepEqual(p.exportStatusMeta('other'), ['other', 't-gray']);
  assert.equal(p.exportProgressText({ status: 'queued' }), '等待后台执行');
  assert.equal(p.exportProgressText({ status: 'running', processed_files: 2, total_files: 5 }), '2/5 个已处理');
  assert.equal(p.exportProgressText({ status: 'succeeded', processed_files: 5, total_files: 5 }), '5/5 个已处理');
  assert.equal(p.exportProgressText({ status: 'expired' }), '—');
});

test('文件大小格式覆盖边界', () => {
  assert.equal(p.fmtExportBytes(0), '0 B');
  assert.equal(p.fmtExportBytes(1023), '1023 B');
  assert.equal(p.fmtExportBytes(1024), '1.0 KB');
  assert.equal(p.fmtExportBytes(1024 * 1024), '1.0 MB');
  assert.equal(p.fmtExportBytes(1024 * 1024 * 1024), '1.00 GB');
  assert.equal(p.fmtExportBytes(null), '0 B');
});

test('预检降级矩阵：权限/参数错误阻断，服务故障与无图直下，有图弹框', () => {
  for (const status of [400, 401, 403, 404]) assert.equal(p.attachmentPrecheckPlan(status, 3), 'block');
  assert.equal(p.attachmentPrecheckPlan(500, 3), 'excel');
  assert.equal(p.attachmentPrecheckPlan(undefined, 3), 'excel');
  assert.equal(p.attachmentPrecheckPlan(200, 0), 'excel');
  assert.equal(p.attachmentPrecheckPlan(200, 2), 'modal');
});

test('导出弹框提供纯表格、含图片 Excel、表格+ZIP 三种方式', () => {
  const fs = require('node:fs');
  const src = fs.readFileSync(require('node:path').join(__dirname, '..', 'web', 'js', 'export-tasks.js'), 'utf8');
  assert.ok(src.includes('id="exportTableOnly"'));
  assert.ok(src.includes('id="exportImageXlsx"'));
  assert.ok(src.includes('id="exportTableAndZip"'));
  assert.ok(src.includes("output_type: 'xlsx'"));
  assert.ok(src.includes("t.output_type === 'xlsx' ? '下载 Excel' : '下载 ZIP'"));
});
