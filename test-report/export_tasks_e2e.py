from pathlib import Path
from zipfile import ZipFile
import csv
import json
from playwright.sync_api import sync_playwright

BASE = 'http://127.0.0.1:8082'
OUT = Path(__file__).parent
results = {'checks': [], 'console_errors': []}

def ok(name):
    results['checks'].append(name)
    print('PASS', name)

with sync_playwright() as p:
    browser = p.chromium.launch(headless=True)
    page = browser.new_page(accept_downloads=True)
    errors = []
    page.on('console', lambda msg: errors.append(msg.text) if msg.type == 'error' and '401 (Unauthorized)' not in msg.text else None)
    page.goto(BASE, wait_until='networkidle')
    page.locator('#username').fill('admin')
    page.locator('#password').fill('123456')
    page.locator('#loginCard button[type=submit]').click()
    page.wait_for_selector('#main:not(.hidden)')
    page.goto(BASE + '/#/batch/export-demo-batch', wait_until='networkidle')
    page.get_by_role('button', name='导出全量', exact=True).click()
    page.wait_for_selector('#exportTableAndZip')
    assert '3 张' in page.locator('#modalBox').inner_text()
    page.screenshot(path=str(OUT / 'export-choice.png'))
    ok('有图时展示三种导出选择及范围统计')

    with page.expect_download() as dl:
        page.locator('#exportTableOnly').click()
    download = dl.value
    xlsx = OUT / 'export-only.xlsx'
    download.save_as(str(xlsx))
    with ZipFile(xlsx) as z:
        assert not any(n.startswith('xl/media/') for n in z.namelist())
        assert len([n for n in z.namelist() if n.startswith('xl/worksheets/sheet')]) == 5
    ok('仅表格立即下载，5 sheet 且无嵌入图片')

    page.get_by_role('button', name='导出全量', exact=True).click()
    page.wait_for_selector('#exportTableAndZip')
    with page.expect_download() as dl2:
        page.locator('#exportTableAndZip').click()
    dl2.value.save_as(str(OUT / 'export-with-zip.xlsx'))
    page.get_by_role('button', name='前往导出任务').click()
    page.wait_for_url('**/#/exports')
    page.wait_for_function("document.querySelector('#content') && document.querySelector('#content').innerText.includes('可下载')", timeout=15000)
    page.screenshot(path=str(OUT / 'export-tasks.png', ), full_page=True)
    ok('表格+附件选择后进入任务页并异步完成')

    with page.expect_download() as zdl:
        page.get_by_role('link', name='下载 ZIP', exact=True).first.click()
    zp = OUT / 'attachments.zip'
    zdl.value.save_as(str(zp))
    with ZipFile(zp) as z:
        names = z.namelist()
        assert 'attachment-manifest.csv' in names
        images = [n for n in names if n.endswith('.png')]
        assert len(images) == 3, images
        assert any('/黑盒用例/F-EXPORT-001/' in n for n in images)
        assert any('/白盒Demo/BUG-DEMO-EXPORT-001/' in n for n in images)
        assert any('/灰盒用例/GB-EXPORT-001/' in n for n in images)
        manifest = z.read('attachment-manifest.csv').decode('utf-8-sig')
        rows = list(csv.reader(manifest.splitlines()))
        assert len(rows) == 4
        assert {r[6] for r in rows[1:]} == {'F-EXPORT-001', 'BUG-DEMO-EXPORT-001', 'GB-EXPORT-001'}
    ok('ZIP 目录层级、三类附件及 manifest 映射正确')

    page.goto(BASE + '/#/batch/export-demo-batch', wait_until='networkidle')
    page.get_by_role('button', name='导出全量', exact=True).click()
    page.wait_for_selector('#exportImageXlsx')
    page.locator('#exportImageXlsx').click()
    page.get_by_role('button', name='前往导出任务').click()
    page.wait_for_function("document.querySelector('#content').innerText.includes('含图片 Excel')")
    with page.expect_download() as xdl:
        page.get_by_role('link', name='下载 Excel', exact=True).first.click()
    image_xlsx = OUT / 'export-images.xlsx'
    xdl.value.save_as(str(image_xlsx))
    with ZipFile(image_xlsx) as z:
        assert any(n.startswith('xl/media/') for n in z.namelist())
        assert len([n for n in z.namelist() if n.startswith('xl/worksheets/sheet')]) == 5
    assert '含图片' in xdl.value.suggested_filename
    ok('含图片 Excel 异步生成，5 sheet 且真实嵌图')

    page.get_by_role('button', name='查看全部', exact=True).click()
    page.wait_for_function("document.querySelector('#content').innerText.includes('admin')")
    page.get_by_role('button', name='只看我的', exact=True).click()
    ok('admin 全部/本人任务切换正常')

    page.goto(BASE + '/#/stats', wait_until='networkidle')
    page.get_by_role('button', name='导出Demo全量').click()
    page.wait_for_selector('#exportTableOnly')
    page.locator('#exportTableOnly').click()
    page.wait_for_timeout(300)
    ok('数据统计页导出入口也使用新选择弹框')

    results['console_errors'] = errors
    assert not errors, errors
    browser.close()

(OUT / 'export-e2e-results.json').write_text(json.dumps(results, ensure_ascii=False, indent=2), encoding='utf-8')
print(json.dumps(results, ensure_ascii=False, indent=2))
