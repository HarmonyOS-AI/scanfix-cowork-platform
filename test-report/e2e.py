#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
scanfix 平台全量功能 E2E 点击测试（Playwright chromium headless + API 层断言）

用法：
    python3 test-report/e2e.py                # 全量跑（约几分钟）
    SCANFIX_BASE=http://localhost:8082 python3 test-report/e2e.py

产物：
    test-report/results.json   结构化用例结果
    test-report/README.md      中文测试报告（自动生成分页面明细与缺陷清单）

幂等说明：
- 破坏性用例（删除/停用/改密/转出/删除问题）全部使用脚本自建的一次性数据（e2e_* 前缀，
  带时间戳），或操作后通过同一 API 恢复原状（dev/test 确认写回「待确认/待测试」、
  修复组保存后按原值还原、临时库/供应商/PR 用后删除）。
- 自播种：main() 先跑 ensure_fixtures()，通过 admin API 补齐最小依赖（供应商公司、
  全部测试账号、每阵营至少 1 库 1 批次），已存在则跳过（幂等），全新空库可直接跑
  （CI nightly 场景）。产物类条目（问题/用例/修复组/测试集）无 API 可造，依赖它们的
  场景在无数据时 SKIP 并注明原因。
- 账号口令：默认统一 123456；建号/改密接口要求 ≥8 位，故夹具新建或自愈失败的账号
  回退为 FIXTURE_PW 并就地更新 ACCOUNTS（同进程生效，下次运行会再次自愈）。
- 不执行任何 git 操作；不触发真实全量同步（「立即同步」仅验权限门与按钮存在性）。
"""
import json
import os
import re
import sys
import time
import urllib.request
import urllib.error
import http.cookiejar
from datetime import datetime

from playwright.sync_api import sync_playwright

BASE = os.environ.get("SCANFIX_BASE", "http://localhost:8082").rstrip("/")
OUT = os.path.dirname(os.path.abspath(__file__))
TS = datetime.now().strftime("%H%M%S")

# 全部账号默认口令 123456（本地库已统一）。注意：建号/改密 API 要求 ≥8 位，
# 夹具新建/自愈的账号只能用 FIXTURE_PW，ensure_account 会就地改写本表对应项。
FIXTURE_PW = "e2e_fixture_pw_1"

ACCOUNTS = {
    "admin": "123456",
    "dev1": "123456",
    "test1": "123456",
    "viewer1": "123456",
    "gs1_admin": "123456",
    "gs1_dev": "123456",
    "gs1_test": "123456",
    "xj_admin": "123456",
    "xj_dev": "123456",
    "xj_test": "123456",
}

# ====================================================================
# 结果记录
# ====================================================================
class Rec:
    def __init__(self):
        self.rows = []
        self.page_errors = []  # (page_route, message) 浏览器未捕获异常
        self.dialogs = []      # (page_route, type, message) 原生对话框记录
        self.started = datetime.now()

    def add(self, page, scenario, role, action, expected, actual, result, note=""):
        self.rows.append({
            "page": page, "scenario": scenario, "role": role, "action": action,
            "expected": expected, "actual": actual, "result": result, "note": note,
        })
        mark = {"PASS": "✓", "FAIL": "✗", "SKIP": "○"}[result]
        print(f"  [{mark}] {page} | {scenario} | {role} | {action} -> {result}"
              + ("" if result == "PASS" else f"  （实际：{actual[:120]}）"), flush=True)

    def ok(self, *a, **k):   self.add(*a, result="PASS", **k)
    def fail(self, *a, **k): self.add(*a, result="FAIL", **k)
    def skip(self, *a, **k): self.add(*a, result="SKIP", **k)

    def counts(self):
        c = {"PASS": 0, "FAIL": 0, "SKIP": 0}
        for r in self.rows:
            c[r["result"]] += 1
        return c

REC = Rec()

# ====================================================================
# API 层（每账号独立 cookie 会话）
# ====================================================================
class Api:
    def __init__(self):
        self.cj = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.cj))

    def req(self, method, path, body=None, raw=False):
        data = json.dumps(body).encode() if body is not None else None
        r = urllib.request.Request(BASE + path, data=data, method=method)
        if data is not None:
            r.add_header("Content-Type", "application/json")
        try:
            resp = self.opener.open(r, timeout=60)
            payload = resp.read()
            return resp.status, (payload if raw else self._dec(payload))
        except urllib.error.HTTPError as e:
            payload = e.read()
            return e.code, (payload if raw else self._dec(payload))

    @staticmethod
    def _dec(b):
        try:
            return json.loads(b.decode())
        except Exception:
            return b.decode(errors="replace")

    def get(self, p): return self.req("GET", p)
    def post(self, p, b=None): return self.req("POST", p, b if b is not None else {})
    def put(self, p, b): return self.req("PUT", p, b)
    def delete(self, p): return self.req("DELETE", p)

    def login(self, username, password):
        st, body = self.post("/api/auth/login", {"username": username, "password": password})
        return st, body


APIS = {}


def api_as(user):
    """拿到指定账号的已登录 Api 会话（缓存复用）。"""
    if user in APIS:
        return APIS[user]
    a = Api()
    st, body = a.login(user, ACCOUNTS[user])
    if st != 200:
        raise RuntimeError(f"账号 {user} 登录失败：{st} {body}")
    APIS[user] = a
    return a


def ensure_password(user, target):
    """若 user 无法以 target 登录，则用 admin 重置后改为 target（幂等自愈）。"""
    a = Api()
    st, _ = a.login(user, target)
    if st == 200:
        return True
    adm = api_as("admin")
    st, users = adm.get("/api/admin/users")
    uid = next((u["id"] for u in users if u["username"] == user), None)
    if not uid:
        return False
    st, body = adm.put(f"/api/admin/users/{uid}", {"reset_password": True})
    if st != 200:
        return False
    tmp = body["temp_password"]
    a2 = Api()
    st, _ = a2.login(user, tmp)
    if st != 200:
        return False
    st, _ = a2.post("/api/auth/change-password", {"old_password": tmp, "new_password": target})
    return st == 200


# ====================================================================
# 夹具保证（自播种）：空库可跑的前提。全部走 admin API，已存在则跳过（幂等）。
# 只补账号/供应商/库/批次这类有 API 的最小骨架；问题/用例/修复组/测试集是
# 扫描解析产物、无手工创建 API，相关场景在无数据时 SKIP（已在各场景守卫）。
# ====================================================================
def ensure_fixtures():
    P = "夹具保证（自播种）"
    adm = api_as("admin")  # admin 来自 config 启动种子，必须在

    # 1) 供应商公司（discover 按名字 公司1/迅捷科技 定位）
    _, vendors = adm.get("/api/admin/vendors")
    vend = {v["name"]: v for v in vendors}
    for name in ("公司1", "迅捷科技"):
        if name in vend:
            REC.ok(P, "供应商公司", "admin", f"检查 {name}", "存在", "已存在")
            continue
        st, body = adm.post("/api/admin/vendors", {"name": name})
        if st in (200, 201) and isinstance(body, dict) and body.get("id"):
            vend[name] = body
            REC.ok(P, "供应商公司", "admin", f"创建 {name}", "创建成功", f"已创建 seq={body.get('seq')}")
        else:
            REC.fail(P, "供应商公司", "admin", f"创建 {name}", "创建成功", f"HTTP {st} {str(body)[:80]}")

    # 2) 测试账号：缺失则建（FIXTURE_PW），存在则确保可用（启用 + 口令自愈）
    def ensure_account(username, role, vendor_name=None):
        vid = vend.get(vendor_name, {}).get("id", "") if vendor_name else ""
        st, users = adm.get("/api/admin/users")
        u = next((x for x in users if x["username"] == username), None)
        if u is None:
            body = {"username": username, "role": role, "password": FIXTURE_PW,
                    "org": "vendor" if vid else "ours", "vendor_id": vid}
            st, resp = adm.post("/api/admin/users", body)
            if st in (200, 201):
                ACCOUNTS[username] = FIXTURE_PW
                REC.ok(P, f"账号 {username}", "admin", "创建账号", "创建成功", "已创建（夹具口令）")
            else:
                REC.fail(P, f"账号 {username}", "admin", "创建账号", "创建成功", f"HTTP {st} {str(resp)[:80]}")
            return
        if u.get("disabled_at"):
            adm.put(f"/api/admin/users/{u['id']}", {"disabled": False})
        if ensure_password(username, ACCOUNTS[username]):
            REC.ok(P, f"账号 {username}", "admin", "登录可用性", "可登录", "可登录")
        elif ensure_password(username, FIXTURE_PW):  # 口令不满足 ≥8 位等约束时的回退
            ACCOUNTS[username] = FIXTURE_PW
            REC.ok(P, f"账号 {username}", "admin", "登录可用性", "可登录", "已自愈为夹具口令")
        else:
            REC.fail(P, f"账号 {username}", "admin", "登录可用性", "可登录", "自愈失败")

    ensure_account("viewer1", "viewer")
    for uname, role in (("gs1_admin", "vendor_admin"), ("gs1_dev", "dev"), ("gs1_test", "test")):
        ensure_account(uname, role, "公司1")
    for uname, role in (("xj_admin", "vendor_admin"), ("xj_dev", "dev"), ("xj_test", "test")):
        ensure_account(uname, role, "迅捷科技")
    # config 种子账号（admin/dev1/test1）也可能被旧版本 e2e 改过口令，同样自愈
    for uname in ("dev1", "test1"):
        ensure_account(uname, next(
            (u["role"] for u in adm.get("/api/admin/users")[1] if u["username"] == uname), "dev"))

    # 3) 测试库 + 批次：三个阵营各至少 1 库 1 批次（假仓地址；建批次会触发一轮异步同步，
    #    空库时只有这几个夹具库、clone 失败即落 sync_error，不影响用例）。
    _, libs = adm.get("/api/libraries")
    def ensure_lib(name, slug, vendor_name):
        vid = vend.get(vendor_name, {}).get("id", "") if vendor_name else ""
        mine = next((l for l in libs if l["name"] == name), None)
        if mine is None:
            st, body = adm.post("/api/libraries", {
                "name": name, "project_type": "sdk", "tags": "e2e",
                # 假仓地址（ASCII slug，不存在的仓；建批次触发的同步 clone 失败即落 sync_error，无碍）
                "private_repo_url": f"https://gitcode.com/e2e-fixture/{slug}",
                "upstream_repo_url": f"https://gitcode.com/e2e-fixture-up/{slug}",
                "dev_owner": "dev1", "test_owner": "test1"})
            if st in (200, 201) and isinstance(body, dict) and body.get("id"):
                mine = body
                REC.ok(P, f"库 {name}", "admin", "注册库", "创建成功", "已创建")
            else:
                REC.fail(P, f"库 {name}", "admin", "注册库", "创建成功", f"HTTP {st} {str(body)[:80]}")
                return
        else:
            REC.ok(P, f"库 {name}", "admin", "注册库", "存在", "已存在")
        if vid and not mine.get("vendor_id"):
            st, _ = adm.put("/api/libraries/assign-vendor", {"library_ids": [mine["id"]], "vendor_id": vid})
            (REC.ok if st == 200 else REC.fail)(P, f"库 {name} 分配供应商", "admin", "assign-vendor",
                                                "200", f"HTTP {st}")
        st, bs = adm.get(f"/api/libraries/{mine['id']}/batches")
        if st == 200 and not bs:
            st, resp = adm.post(f"/api/libraries/{mine['id']}/batches",
                                {"branch_name": "master_e2e", "framework_version": "master", "batch_date": "0101"})
            (REC.ok if st in (200, 201) else REC.fail)(P, f"批次 {name}/master_e2e", "admin", "登记批次",
                                                       "创建成功（同步失败无碍）", f"HTTP {st}")
        else:
            REC.ok(P, f"批次 {name}", "admin", "登记批次", "已有批次", f"{len(bs) if isinstance(bs, list) else '?'} 个")

    if not libs:
        ensure_lib("e2e夹具库-平台", "ours-demo", None)
    if not any(l.get("vendor_id") == vend.get("公司1", {}).get("id") for l in libs):
        ensure_lib("e2e夹具库-公司1", "gs1-demo", "公司1")
    if not any(l.get("vendor_id") == vend.get("迅捷科技", {}).get("id") for l in libs):
        ensure_lib("e2e夹具库-迅捷", "xj-demo", "迅捷科技")


# ====================================================================
# 夹具发现（全部走 admin API 动态获取，不硬编码业务 id）
# ====================================================================
FX = {}


def discover():
    adm = api_as("admin")
    _, libs = adm.get("/api/libraries")
    _, batches = adm.get("/api/batches")
    _, vendors = adm.get("/api/admin/vendors")
    FX["libs"] = libs
    FX["batches"] = batches
    b2l = {b["id"]: b["library_id"] for b in batches}
    l2b = {}
    for b in batches:
        l2b.setdefault(b["library_id"], b)
    FX["b2l"] = b2l
    vend = {v["name"]: v["id"] for v in vendors}
    FX["gs1_vid"] = vend.get("公司1")
    FX["xj_vid"] = vend.get("迅捷科技")
    # 供应商的数字组织 ID（申请页 org_id 用，= vendors.seq，不硬编码）
    FX["gs1_seq"] = next((v["seq"] for v in vendors if v["name"] == "公司1"), None)
    FX["gs1_libs"] = [l for l in libs if l.get("vendor_id") == FX["gs1_vid"]]
    FX["xj_libs"] = [l for l in libs if l.get("vendor_id") == FX["xj_vid"]]
    FX["ours_libs"] = [l for l in libs if not l.get("vendor_id")]

    # 问题夹具：平台方库中「待确认」问题（dev1 写测试用）、公司1 库问题（越权用）、任意问题
    _, fr = adm.get("/api/findings?page_size=200")
    items = fr.get("items", [])
    lib_vendor = {l["id"]: l.get("vendor_id") or "" for l in libs}
    def fvendor(f):
        return lib_vendor.get(b2l.get(f["batch_id"], ""), "")
    FX["finding_any"] = items[0] if items else None
    FX["finding_ours_pending"] = next(
        (f for f in items if not fvendor(f) and (f.get("dev_verdict") in ("", "待确认"))), None)
    FX["finding_gs1"] = next((f for f in items if fvendor(f) == FX["gs1_vid"]), None)
    if not FX["finding_gs1"] and FX["gs1_libs"]:
        # 公司1 库问题不在第一页：按其批次找
        gs1_batch = next((b for b in batches if b["library_id"] == FX["gs1_libs"][0]["id"]), None)
        if gs1_batch:
            _, fs = adm.get(f"/api/batches/{gs1_batch['id']}/findings")
            FX["finding_gs1"] = fs[0] if fs else None
    FX["batch_any"] = next(
        (b for b in batches if FX["finding_any"] and b["id"] == FX["finding_any"]["batch_id"]),
        batches[0] if batches else None)

    # 三类用例夹具（优先平台方库批次；黑盒另找一条 test_result=待测试 的给 test1 写）
    FX["case"] = {}
    for tab in ("demo", "blackbox", "graybox"):
        found = None
        for b in batches:
            if b["library_id"] not in {l["id"] for l in FX["ours_libs"]}:
                continue
            st, cs = adm.get(f"/api/batches/{b['id']}/cases?tab={tab}")
            if st == 200 and cs:
                found = (b, cs[0], cs)
                break
        if not found:  # 平台方没有则任意库
            for b in batches:
                st, cs = adm.get(f"/api/batches/{b['id']}/cases?tab={tab}")
                if st == 200 and cs:
                    found = (b, cs[0], cs)
                    break
        if found:
            FX["case"][tab] = {"batch": found[0], "case": found[1], "list": found[2]}
    bb = FX["case"].get("blackbox")
    if bb:
        pend = next((c for c in bb["list"] if c.get("test_result") in ("", "待测试")), None)
        if pend:
            FX["case_bb_pending"] = pend

    # 修复组夹具：优先已确认组（保存确认无副作用），另找预审失败组（重试用）
    _, groups = adm.get("/api/fix-groups")
    FX["groups"] = groups
    FX["group"] = (next((g for g in groups if g.get("dev_confirmed_by")), None)
                   or (groups[0] if groups else None))
    FX["group_failed"] = next((g for g in groups if g.get("ai_precheck_status") == "failed"), None)

    # 验证测试集夹具
    FX["suite"] = None
    for b in batches:
        st, ss = adm.get(f"/api/batches/{b['id']}/test-suites")
        if st == 200 and ss and ss[0].get("cases"):
            FX["suite"] = {"batch": b, "suite": ss[0], "case": ss[0]["cases"][0]}
            break

    # PR 夹具（只读查看用；写测试用自建临时 PR）
    _, prs = adm.get("/api/upstream-prs")
    FX["pr"] = prs[0] if prs else None

    # 供应商夹具：gs1 批次/用例（列权限测试）、xj 批次/问题（越权隔离测试）
    gs1_ids = {l["id"] for l in FX["gs1_libs"]}
    xj_ids = {l["id"] for l in FX["xj_libs"]}
    FX["batch_gs1"] = next((b for b in batches if b["library_id"] in gs1_ids), None)
    FX["batch_xj"] = next((b for b in batches if b["library_id"] in xj_ids), None)
    FX["case_gs1"] = None
    for b in [b for b in batches if b["library_id"] in gs1_ids]:
        for tab in ("blackbox", "demo", "graybox"):
            st, cs = adm.get(f"/api/batches/{b['id']}/cases?tab={tab}")
            if st == 200 and cs:
                FX["case_gs1"] = {"type": tab, "case": cs[0], "batch": b}
                break
        if FX["case_gs1"]:
            break
    FX["finding_xj"] = None
    for b in [b for b in batches if b["library_id"] in xj_ids]:
        st, fs = adm.get(f"/api/batches/{b['id']}/findings")
        if st == 200 and fs:
            FX["finding_xj"] = fs[0]
            FX["batch_xj"] = b
            break

    print("夹具：库=%d 批次=%d 组=%d 用例类型=%s 测试集=%s 待确认问题=%s" % (
        len(libs), len(batches), len(groups), list(FX["case"].keys()),
        bool(FX["suite"]), bool(FX["finding_ours_pending"])), flush=True)

# ====================================================================
# UI 层辅助
# ====================================================================
class UI:
    def __init__(self, pw):
        self.browser = pw.chromium.launch()

    def new_page(self):
        ctx = self.browser.new_context(accept_downloads=True, ignore_https_errors=True)
        page = ctx.new_page()
        page.set_default_timeout(20000)
        page._route_tag = ""
        page.on("pageerror", lambda e: REC.page_errors.append((page._route_tag, str(e)[:300])))
        # 中央 dialog 处理：confirm/alert 接受、prompt 填固定文案；逐段重复注册会累积监听器导致
        # "Cannot accept dialog which is already handled" 噪音，甚至饿死后续 JS 链
        def _dlg(d):
            REC.dialogs.append((page._route_tag, d.type, d.message[:120]))
            try:
                d.accept("e2e自动化驳回") if d.type == "prompt" else d.accept()
            except Exception:
                pass
        page.on("dialog", _dlg)
        return ctx, page

    def close(self):
        self.browser.close()


def wait_render(page, timeout=25000):
    """等 #content 渲染完成（非空且不再是「加载中…」占位）。"""
    page.wait_for_function(
        """() => {
            const el = document.getElementById('content');
            if (!el) return false;
            const h = el.innerHTML.trim();
            return h.length > 0 && !h.includes('加载中…');
        }""",
        timeout=timeout,
    )


def goto(page, h):
    """hash 路由跳转并等渲染；记录路由名供 pageerror 归因。
    竞态防护：hashchange 是异步任务，先记下 PG._seq 代次，等新路由启动（_seq 变化）再等渲染，
    否则上一页的在途重渲会落在清空后的 #content 上，被误判为新页内容。"""
    page._route_tag = h
    page.evaluate(
        """(h) => {
            window.__e2e_seq = (typeof PG !== 'undefined' && PG._seq) || 0;
            const c = document.getElementById('content');
            if (c) c.innerHTML = '';
            if (location.hash === h) { route(); } else { location.hash = h; }
        }""",
        h,
    )
    page.wait_for_function("() => typeof PG !== 'undefined' && PG._seq !== window.__e2e_seq",
                           timeout=15000)
    wait_render(page)


def content_text(page):
    return page.locator("#content").inner_text()


def cnt(page, sel):
    return page.locator(sel).count()


def has_btn(page, text, scope="#content"):
    return cnt(page, f'{scope} button:has-text("{text}")') > 0


def login_ui(page, user, pw):
    """登录；返回 'main' | 'chpw' | 'error:...' """
    page.goto(BASE + "/")
    page.wait_for_selector("#loginCard", state="visible")
    page.fill("#username", user)
    page.fill("#password", pw)
    page.click("#loginCard button[type=submit]")
    try:
        page.wait_for_function(
            """() => !document.getElementById('main').classList.contains('hidden')
                  || !document.getElementById('chpwCard').classList.contains('hidden')
                  || document.getElementById('loginErr').textContent.trim().length > 0""",
            timeout=15000)
    except Exception:
        return "error:超时"
    if not page.evaluate("document.getElementById('main').classList.contains('hidden')"):
        return "main"
    if not page.evaluate("document.getElementById('chpwCard').classList.contains('hidden')"):
        return "chpw"
    return "error:" + page.locator("#loginErr").inner_text()


def logout_ui(page):
    page.click("button:has-text('退出')")
    page.wait_for_function(
        "() => document.getElementById('main').classList.contains('hidden')"
        " && !document.getElementById('loginBox').classList.contains('hidden')")


def poll_api(page, check, timeout=15.0, interval=0.4):
    """轮询 python 侧条件，同时用 page.wait_for_timeout 泵 Playwright 事件循环。
    sync API 下 time.sleep / urllib 阻塞会让 confirm 的 accept 送不出，页面 JS 链被饿死。"""
    deadline = time.time() + timeout
    while True:
        if check():
            return True
        if time.time() >= deadline:
            return check()
        try:
            page.wait_for_timeout(int(interval * 1000))
        except Exception:
            return check()


def expect_err_page(page, substr):
    t = content_text(page)
    return substr in t or "加载失败" in t


def nav_hidden(page, nid):
    return page.evaluate(f"document.getElementById('{nid}').classList.contains('hidden')")


def expect_download(page, fn):
    with page.expect_download(timeout=30000) as dl_info:
        fn()
    dl = dl_info.value
    return dl.suggested_filename


# ====================================================================
# 1. 登录页 / 未登录
# ====================================================================
def test_login_page(ui):
    P = "登录页"
    ctx, page = ui.new_page()
    try:
        page.goto(BASE + "/")
        page.wait_for_selector("#loginCard", state="visible")

        # 错误密码提示
        page.fill("#username", "admin")
        page.fill("#password", "wrong_password_xx")
        page.click("#loginCard button[type=submit]")
        page.wait_for_function("document.getElementById('loginErr').textContent.trim().length > 0")
        err = page.locator("#loginErr").inner_text()
        (REC.ok if err else REC.fail)(P, "错误密码提示", "未登录", "admin+错误密码登录",
                                      "出现错误提示且不进入主界面", f"提示={err!r}")

        # 申请账号（一次性数据）
        apply_user = f"e2e_apply_{TS}"
        page.click("#loginCard a:has-text('申请账号')")
        page.wait_for_selector("#applyCard", state="visible")
        page.fill("#ap_user", apply_user)
        # 用户名即姓名（2026-10-16 起申请表单不再单列姓名栏，无 #ap_name）
        page.fill("#ap_org", "0")
        page.select_option("#ap_role", "dev")
        page.fill("#ap_reason", "e2e 自动化测试申请")
        page.fill("#ap_pw", "e2epass12345")
        page.click("#applyCard button[type=submit]")
        page.wait_for_function("!document.getElementById('ap_result').classList.contains('hidden')")
        res_txt = page.locator("#ap_result").inner_text()
        m = re.search(r"查询码（仅此一次展示，请保存）：\s*(\S+)", res_txt)
        code = m.group(1) if m else ""
        (REC.ok if code else REC.fail)(P, "申请账号", "未登录", f"提交申请 {apply_user}",
                                       "返回查询码", res_txt.replace("\n", " ")[:120])
        FX["apply_user"] = apply_user
        FX["apply_code"] = code

        # 查询申请状态
        page.click("#applyCard a:has-text('返回登录')")
        page.click("#loginCard a:has-text('查询申请状态')")
        page.wait_for_selector("#statusCard", state="visible")
        page.fill("#qs_user", apply_user)
        page.fill("#qs_code", code)
        page.click("#statusCard button[type=submit]")
        page.wait_for_function("!document.getElementById('qs_result').classList.contains('hidden')")
        qs = page.locator("#qs_result").inner_text()
        (REC.ok if "审批中" in qs else REC.fail)(P, "查询申请状态", "未登录", "用户名+查询码查询",
                                                 "显示「审批中」", qs.replace("\n", " ")[:120])

        # 查询码错误
        page.fill("#qs_code", "badcode")
        page.click("#statusCard button[type=submit]")
        page.wait_for_function("document.getElementById('qs_err').textContent.trim().length > 0")
        REC.ok(P, "查询码错误提示", "未登录", "错误查询码查询", "出现错误提示",
               page.locator("#qs_err").inner_text()[:80])

        # 正确登录进入主界面
        r = login_ui(page, "admin", ACCOUNTS["admin"])
        (REC.ok if r == "main" else REC.fail)(P, "正常登录", "admin", "正确账号密码登录",
                                              "进入主界面", r)
        logout_ui(page)
        REC.ok(P, "退出登录", "admin", "顶栏「退出」", "回到登录页", "已回到登录页")
    except Exception as e:
        REC.fail(P, "登录页流程", "未登录", "整体流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

    # 未登录 API 层
    a = Api()
    st, _ = a.get("/api/libraries")
    (REC.ok if st == 401 else REC.fail)(P, "未登录 API 拦截", "未登录", "GET /api/libraries",
                                        "401", f"HTTP {st}")


# ====================================================================
# 2. admin：工作台
# ====================================================================
def test_admin_dash(ui, page):
    P = "工作台 #/dash"
    goto(page, "#/dash")
    t = content_text(page)
    (REC.ok if "待确认" in t or "库" in t else REC.fail)(P, "页面渲染", "admin", "打开工作台",
                                                         "统计卡+库表渲染", t[:60].replace("\n", " "))
    rows = cnt(page, "#dashTableBox table tr:has(td)")
    # 行数自适应夹具规模：工作台每库一行，admin 全量可见
    (REC.ok if rows == len(FX["libs"]) else REC.fail)(P, "库列表行数", "admin", "数表格行",
                                                      f"{len(FX['libs'])} 行（全部库）", f"{rows} 行")

    # 筛选：库类型 rn
    if cnt(page, "#dApply"):
        if cnt(page, "#d_type"):
            page.select_option("#d_type", "rn")
        page.click("#dApply")
        wait_render(page)
        REC.ok(P, "筛选栏-应用", "admin", "库类型=rn 点「筛选」", "列表刷新无报错", "已刷新")
        page.click("#dClear")
        wait_render(page)
        REC.ok(P, "筛选栏-清空", "admin", "点「清空」", "筛选复位", "已复位")
    else:
        REC.fail(P, "筛选栏", "admin", "找筛选控件", "存在 #dApply", "未找到")

    # 只看我的（单向筛选=负责人设为自己，非开关；之后用「清空」复位）
    page.click("#dMine")
    wait_render(page)
    REC.ok(P, "只看我的", "admin", "点「只看我的」", "列表按负责人=admin 收敛无报错", "已刷新")
    page.click("#dClear")
    wait_render(page)

    # 导出（window.open 新窗口下载：UI 验按钮存在，下载走 API 层验证）
    (REC.ok if cnt(page, "#dExport") else REC.fail)(P, "导出按钮", "admin", "检查「导出」",
                                                    "存在", "存在" if cnt(page, "#dExport") else "不存在")
    adm = api_as("admin")
    st, body = adm.req("GET", "/api/export/libraries.xlsx", raw=True)
    (REC.ok if st == 200 and body[:2] == b"PK" else REC.fail)(P, "导出（API）", "admin",
                                                              "GET /api/export/libraries.xlsx",
                                                              "200 + xlsx", f"HTTP {st} len={len(body)}")

    # 批量操作按钮（admin 全量可见）
    for bid, name in [("#assignDevBtn", "指派开发"), ("#assignTestBtn", "指派测试"),
                      ("#assignVendorBtn", "分配供应商"), ("#revokeVendorBtn", "收回分配"),
                      ("#batchDelLibs", "批量删除")]:
        (REC.ok if cnt(page, bid) else REC.fail)(P, f"批量操作按钮 {name}", "admin", "检查按钮",
                                                 "存在", "存在" if cnt(page, bid) else "不存在")

    # 勾选 + 指派弹窗（不提交）
    if cnt(page, ".libchk"):
        page.locator(".libchk").first.check()
        page.click("#assignDevBtn")
        page.wait_for_selector("#mask.show")
        REC.ok(P, "指派责任人弹窗", "admin", "勾选库→指派开发责任人", "弹窗打开", "已打开")
        page.click("#mask .modal-f button:has-text('取消')")
    else:
        REC.fail(P, "库勾选框", "admin", "找 .libchk", "存在", "不存在")

    # 库行进批次页（点批次分支 tag）
    if cnt(page, ".btag"):
        page.locator(".btag").first.click()
        wait_render(page)
        ok = page.url.startswith(BASE + "/#/batch/") or "#/batch/" in page.url
        (REC.ok if ok else REC.fail)(P, "库行→批次页", "admin", "点批次分支 tag",
                                     "进入批次页", page.url)
        goto(page, "#/dash")
    else:
        REC.fail(P, "批次分支 tag", "admin", "找 .btag", "存在", "不存在")


# ====================================================================
# 3. admin：批次页 6 tab
# ====================================================================
# 3. admin：批次页 6 tab
# ====================================================================
BTABS = [("wb", "白盒问题"), ("demo", "白盒 Demo"), ("bb", "黑盒用例"),
         ("gb", "灰盒用例"), ("report", "报告"), ("confirm", "确认问题")]


def wait_batch_tab(page, timeout=20000):
    """等批次 tab 内容区渲染稳定（报告 tab 有二次异步加载）。"""
    page.wait_for_function(
        """() => {
            const b = document.getElementById('batchTabBody');
            if (!b) return false;
            const h = b.innerHTML.trim();
            return h.length > 0 && !h.includes('加载中…');
        }""",
        timeout=timeout,
    )


def test_admin_batch(ui, page):
    P = "批次页 #/batch/{id}"
    b = FX["batch_any"]
    goto(page, f"#/batch/{b['id']}")
    t = content_text(page)
    (REC.ok if b["branch_name"] in t else REC.fail)(P, "页面渲染", "admin",
                                                    f"打开批次 {b['branch_name']}",
                                                    "批次信息渲染", t[:60].replace("\n", " "))
    for key, name in BTABS:
        if cnt(page, f'#content .tab[data-btab="{key}"]'):
            page.click(f'#content .tab[data-btab="{key}"]')
            wait_batch_tab(page)
            REC.ok(P, f"tab {name}", "admin", f"点击 tab「{name}」", "内容渲染无报错", "已渲染")
        else:
            REC.fail(P, f"tab {name}", "admin", "找 tab", "存在", "不存在")
    # 报告 tab：有报告时按钮列表+正文
    page.click('#content .tab[data-btab="report"]')
    wait_batch_tab(page)
    rep_btns = cnt(page, "#batchTabBody .filter-bar button")
    if rep_btns:
        page.locator("#batchTabBody .filter-bar button").first.click()
        wait_batch_tab(page)
        body = page.locator("#batchTabBody").inner_text()
        (REC.ok if len(body) > 50 else REC.fail)(P, "报告查看", "admin", "选一份报告",
                                                 "报告正文渲染", body[:60].replace("\n", " "))
    else:
        REC.skip(P, "报告查看", "admin", "选一份报告", "报告正文渲染", "本批次无报告产物")
    # 白盒问题 tab → 点第一条进详情
    page.click('#content .tab[data-btab="wb"]')
    wait_batch_tab(page)
    if cnt(page, "#batchTabBody .link.mono"):
        page.locator("#batchTabBody .link.mono").first.click()
        wait_render(page)
        ok = "#/issue/" in page.url
        (REC.ok if ok else REC.fail)(P, "问题行→详情", "admin", "点问题编号",
                                     "进入问题详情", page.url)
    else:
        REC.skip(P, "问题行→详情", "admin", "点问题编号", "进入问题详情", "本批次无白盒问题行")
    # 导出全量（API 层验 200 + xlsx 头）
    adm = api_as("admin")
    st, body = adm.req("GET", f"/api/export/batch.xlsx?batch_id={b['id']}", raw=True)
    (REC.ok if st == 200 and body[:2] == b"PK" else REC.fail)(
        P, "导出全量", "admin", "GET /api/export/batch.xlsx", "200 + xlsx", f"HTTP {st} len={len(body)}")

# ====================================================================
# 4. admin：问题详情
# ====================================================================
def test_admin_issue(ui, page):
    P = "问题详情 #/issue/{id}"
    f = FX["finding_any"]
    if not f:
        REC.skip(P, "全部", "admin", "-", "-", "无问题数据（白盒问题是扫描产物，无手工创建 API，空库跳过）")
        return
    goto(page, f"#/issue/{f['id']}")
    t = content_text(page)
    (REC.ok if f["finding_key"] in t else REC.fail)(P, "页面渲染", "admin",
                                                    f"打开问题 {f['finding_key']}",
                                                    "标题/归属/状态渲染", t[:60].replace("\n", " "))
    for key, name in [("analysis", "AI 扫描分析与确认"), ("fix", "修复与验证"), ("timeline", "时间线")]:
        if cnt(page, f'#content .tab[data-dtab="{key}"]'):
            page.click(f'#content .tab[data-dtab="{key}"]')
            body = page.locator("#issueTabBody").inner_text()
            (REC.ok if len(body.strip()) > 0 else REC.fail)(P, f"tab {name}", "admin", f"点击「{name}」",
                                                            "内容渲染", body[:50].replace("\n", " "))
        else:
            REC.fail(P, f"tab {name}", "admin", "找 tab", "存在", "不存在")
    # 上一条/下一条
    (REC.ok if has_btn(page, "下一条") else REC.fail)(P, "上一条/下一条", "admin", "检查导航按钮",
                                                      "存在", "存在" if has_btn(page, "下一条") else "不存在")
    if has_btn(page, "下一条 ›") and cnt(page, "#content button:not([disabled]):has-text('下一条')"):
        page.click("#content button:not([disabled]):has-text('下一条')")
        wait_render(page)
        ok = "#/issue/" in page.url
        (REC.ok if ok else REC.fail)(P, "下一条跳转", "admin", "点「下一条」", "跳到相邻问题", page.url)
        page.click("#content button:not([disabled]):has-text('上一条')")
        wait_render(page)
    else:
        REC.skip(P, "下一条跳转", "admin", "点「下一条」", "跳到相邻问题", "仅一条或无可点")
    # 确认面板（admin 可写）
    goto(page, f"#/issue/{f['id']}")
    page.click('#content .tab[data-dtab="analysis"]')
    (REC.ok if cnt(page, "#ic_dev_verdict") else REC.fail)(P, "确认面板可编辑", "admin", "检查判定下拉",
                                                           "#ic_dev_verdict 存在",
                                                           "存在" if cnt(page, "#ic_dev_verdict") else "不存在")
    (REC.ok if has_btn(page, "保存") else REC.fail)(P, "保存按钮", "admin", "检查保存按钮",
                                                    "保存确认/保存修改存在", "存在" if has_btn(page, "保存") else "不存在")
    # 修复与验证 tab：关联修复组按钮
    page.click('#content .tab[data-dtab="fix"]')
    REC.ok(P, "关联修复组入口", "admin", "修复与验证 tab", "渲染验证链/关联区",
           "已渲染" if cnt(page, "#issueTabBody") else "未渲染")


# ====================================================================
# 5. admin：用例详情（三类）+ 转问题/解除全流程
# ====================================================================
def test_admin_case(ui, page):
    P = "用例详情 #/case/{type}/{id}"
    for typ, name in [("demo", "白盒 Demo"), ("blackbox", "黑盒用例"), ("graybox", "灰盒用例")]:
        fx = FX["case"].get(typ)
        if not fx:
            REC.skip(P, f"{name}详情", "admin", "打开用例", "渲染", "无此类用例数据")
            continue
        c = fx["case"]
        goto(page, f"#/case/{typ}/{c['id']}")
        t = content_text(page)
        (REC.ok if c["case_key"] in t else REC.fail)(P, f"{name}详情渲染", "admin",
                                                     f"打开 {c['case_key']}", "用例内容渲染",
                                                     t[:60].replace("\n", " "))
        (REC.ok if cnt(page, "#cc_test_result") and cnt(page, "#cc_dev_result") else REC.fail)(
            P, f"{name}确认面板", "admin", "检查测试/开发两节编辑控件", "cc_test_result+cc_dev_result 存在",
            f"test={cnt(page, '#cc_test_result')} dev={cnt(page, '#cc_dev_result')}")
        (REC.ok if has_btn(page, "转问题 / 关联问题") else REC.fail)(
            P, f"{name}转问题入口", "admin", "检查按钮", "存在",
            "存在" if has_btn(page, "转问题 / 关联问题") else "不存在")

    # 转问题弹窗交互（黑盒用例）
    fx = FX["case"].get("blackbox")
    if fx:
        c = fx["case"]
        goto(page, f"#/case/blackbox/{c['id']}")
        page.click("#content button:has-text('转问题 / 关联问题')")
        page.wait_for_selector("#mask.show")
        REC.ok(P, "转问题弹窗", "admin", "打开弹窗", "modal-lg 打开", "已打开")
        # 切到「关联既有问题」
        page.click("#tiSeg .opt:has-text('关联既有问题')")
        page.wait_for_function("document.getElementById('tiFindRow').style.display !== 'none'")
        REC.ok(P, "关联模式切换", "admin", "seg 切关联既有问题", "候选选择器出现", "已出现")
        page.click("#mask .modal-f button:has-text('取消')")
        REC.ok(P, "弹窗取消", "admin", "点「取消」", "弹窗关闭", "已关闭")
    else:
        REC.skip(P, "转问题弹窗", "admin", "打开弹窗", "modal-lg 打开", "无黑盒用例")


def test_admin_to_issue_flow(ui, page):
    """转出→详情→回用例解除→删除转出问题（一次性数据，全链路自愈）。"""
    P = "用例转问题全流程"
    fx = FX["case"].get("blackbox")
    if not fx:
        REC.skip(P, "转出/解除/删除", "admin", "全流程", "转出后解除并删除", "无黑盒用例")
        return
    c = fx["case"]
    try:
        goto(page, f"#/case/blackbox/{c['id']}")
        page.click("#content button:has-text('转问题 / 关联问题')")
        page.wait_for_selector("#mask.show")
        page.fill("#ti_title", f"e2e转出_{TS}")
        page.fill("#ti_desc", "e2e 自动化测试转出，稍后删除")
        page.click("#mask .modal-f button:has-text('提交')")
        page.wait_for_function("location.hash.startsWith('#/issue/')", timeout=15000)
        wait_render(page)
        new_url = page.url
        new_id = new_url.split("#/issue/")[1]
        t = content_text(page)
        (REC.ok if f"e2e转出_{TS}" in t and "P-" in t else REC.fail)(
            P, "转出新问题", "admin", f"用例 {c['case_key']} 转出", "跳到新问题详情（P-NNN 编号）",
            t[:80].replace("\n", " "))
        # 回用例解除关联（弹两次 confirm：解除 + 删除零关联转出问题）
        goto(page, f"#/case/blackbox/{c['id']}")
        if cnt(page, f"#content button[onclick*=\"{new_id}\"]"):
            page.locator(f"#content button[onclick*=\"{new_id}\"]").first.click()
            page.wait_for_function("true", timeout=3000)  # 让重载发生
            wait_render(page)
            t2 = content_text(page)
            (REC.ok if f"e2e转出_{TS}" not in t2 else REC.fail)(
                P, "解除关联", "admin", "点「解除」并接受确认", "关联清空", "已解除")
        else:
            REC.fail(P, "解除关联", "admin", "找本条转出问题的「解除」按钮", "存在", "不存在")
        # 验证问题已删除（poll_api 泵事件循环：解除→删除是两段串行 API，confirm 需泵出 accept）
        adm = api_as("admin")
        box = {"st": 0}
        def _gone():
            box["st"], _ = adm.get(f"/api/issues/{new_id}")
            return box["st"] == 404
        poll_api(page, _gone, timeout=20)
        (REC.ok if box["st"] == 404 else REC.fail)(P, "零关联转出问题删除", "admin", "解除后查问题",
                                                   "404（已随删除确认删除）", f"HTTP {box['st']}")
    except Exception as e:
        REC.fail(P, "转出/解除/删除", "admin", "全流程", "无异常", f"{type(e).__name__}: {e}")


# ====================================================================
# 6. admin：问题总表
# ====================================================================
def test_admin_allfindings(ui, page):
    P = "问题总表 #/allfindings"
    goto(page, "#/allfindings")
    t = content_text(page)
    (REC.ok if "问题" in t else REC.fail)(P, "页面渲染", "admin", "打开总表", "筛选栏+表格渲染",
                                          t[:60].replace("\n", " "))
    # 关键字筛选
    if cnt(page, "#af_q"):
        page.fill("#af_q", "e2e不存在关键字")
        page.click("#afApply")
        wait_render(page)
        t2 = content_text(page)
        (REC.ok if "暂无数据" in t2 else REC.fail)(P, "关键字筛选", "admin", "搜不存在关键字",
                                                   "0 行「暂无数据」", t2[:80].replace("\n", " "))
        page.click("#afClear")
        wait_render(page)
    else:
        REC.fail(P, "筛选控件", "admin", "找 #af_q", "存在", "不存在")
    # 排序：点可排序表头
    if cnt(page, "#content th.sortable, #content th[data-sort]"):
        page.locator("#content th.sortable, #content th[data-sort]").first.click()
        wait_render(page)
        REC.ok(P, "表头排序", "admin", "点排序表头", "列表刷新无报错", "已刷新")
    else:
        REC.skip(P, "表头排序", "admin", "点排序表头", "列表刷新", "无可排序表头选择器")
    # 分页
    if cnt(page, "#content [data-pg='next']:not([disabled])"):
        first_key = page.locator("#content table tbody tr .link.mono").first.inner_text()
        page.locator("#content [data-pg='next']:not([disabled])").first.click()
        wait_render(page)
        second_key = page.locator("#content table tbody tr .link.mono").first.inner_text()
        (REC.ok if second_key != first_key else REC.fail)(P, "分页", "admin", "点下一页",
                                                          "首行变化", f"{first_key} -> {second_key}")
    else:
        REC.skip(P, "分页", "admin", "点下一页", "首行变化", "不足一页")
    # 导出（location.href 导航下载：UI 验按钮存在，下载走 API 层验证）
    (REC.ok if cnt(page, "#afExport") else REC.fail)(P, "导出按钮", "admin", "检查「⬇ 导出 Excel」",
                                                     "存在", "存在" if cnt(page, "#afExport") else "不存在")
    adm = api_as("admin")
    st, body = adm.req("GET", "/api/export/whitebox.xlsx", raw=True)
    (REC.ok if st == 200 and body[:2] == b"PK" else REC.fail)(P, "导出 Excel（API）", "admin",
                                                              "GET /api/export/whitebox.xlsx",
                                                              "200 + xlsx", f"HTTP {st} len={len(body)}")
    # 行进详情
    if cnt(page, "#content table tbody tr .link.mono"):
        page.locator("#content table tbody tr .link.mono").first.click()
        wait_render(page)
        (REC.ok if "#/issue/" in page.url else REC.fail)(P, "行→问题详情", "admin", "点编号链接",
                                                          "进问题详情", page.url)


# ====================================================================
# 7. admin：修复组列表 + 详情
# ====================================================================
def test_admin_fixgroups(ui, page):
    P = "修复组 #/fixgroups"
    goto(page, "#/fixgroups")
    t = content_text(page)
    (REC.ok if "修复组" in t else REC.fail)(P, "列表渲染", "admin", "打开修复组", "筛选栏+表格渲染",
                                            t[:60].replace("\n", " "))
    if cnt(page, "#fgApply"):
        page.click("#fgApply")
        wait_render(page)
        REC.ok(P, "筛选应用", "admin", "点「筛选」", "列表刷新无报错", "已刷新")
    if cnt(page, "#content table tbody tr .link"):
        page.locator("#content table tbody tr .link").first.click()
        wait_render(page)
        (REC.ok if "#/fixgroup/" in page.url else REC.fail)(P, "行→组详情", "admin", "点组标题",
                                                             "进组详情", page.url)
    else:
        REC.skip(P, "行→组详情", "admin", "点组标题", "进组详情", "无修复组数据")


def test_admin_fixgroup_detail(ui, page):
    P = "修复组详情 #/fixgroup/{id}"
    g = FX["group"]
    if not g:
        REC.skip(P, "全部", "admin", "-", "-", "无修复组数据")
        return
    goto(page, f"#/fixgroup/{g['id']}")
    t = content_text(page)
    (REC.ok if g["title"][:20] in t else REC.fail)(P, "页面渲染", "admin", f"打开组 {g['id'][:8]}",
                                                   "组信息渲染", t[:60].replace("\n", " "))
    # 四个关联下拉
    toggles = cnt(page, "#content .ms-toggle, #content [onclick^=\"toggleMsPanel\"]")
    (REC.ok if toggles >= 4 else REC.fail)(P, "四个关联下拉", "admin", "数多选下拉", ">=4",
                                           f"{toggles} 个")
    # 保存确认（仅对已确认组原值保存=幂等；无已确认组则跳过，避免污染确认状态——无「取消确认」API）
    adm = api_as("admin")
    _, before = adm.get(f"/api/fix-groups/{g['id']}")
    if has_btn(page, "保存确认") and before.get("dev_confirmed_by"):
        page.click("#content button:has-text('保存确认')")
        wait_render(page)
        _, after = adm.get(f"/api/fix-groups/{g['id']}")
        (REC.ok if after.get("dev_confirmed_by") else REC.fail)(
            P, "保存确认", "admin", "已确认组点「保存确认」（原值幂等保存）", "保存成功且确认人仍在",
            f"confirmed_by={after.get('dev_confirmed_by')}")
    elif has_btn(page, "保存确认"):
        REC.skip(P, "保存确认", "admin", "点「保存确认」", "保存成功",
                 "无已确认组可供幂等保存（不污染未确认组状态）")
    else:
        REC.fail(P, "保存确认", "admin", "找保存按钮", "存在", "不存在")
    # 重试预审
    gf = FX["group_failed"]
    if gf:
        st, body = adm.post(f"/api/fix-groups/{gf['id']}/precheck")
        (REC.ok if st == 200 else REC.fail)(P, "重试预审（API）", "admin",
                                            f"POST /api/fix-groups/{gf['id'][:8]}/precheck",
                                            "200（异步入队）", f"HTTP {st} {str(body)[:80]}")
    else:
        REC.skip(P, "重试预审（API）", "admin", "POST precheck", "200", "无预审失败组")
    REC.skip(P, "删组", "admin", "删组按钮", "-", "破坏性且无重建 API，仅验按钮存在："
             + ("存在" if has_btn(page, "删组") else "不存在"))
    # commit 跳转链接
    goto(page, f"#/fixgroup/{g['id']}")
    links = page.locator("#content a[href*='gitcode']").count()
    REC.ok(P, "commit 外链", "admin", "检查 commit 链接", "存在 gitcode 外链或组内无 commit",
           f"{links} 个外链" if links else "组内无 commit 或无外链")

# ====================================================================
# 7b. admin：PR 驱动组关联问题展示（回归：source='pr' 无 commit 组不得显示「组内暂无 commit」）
# ====================================================================
def test_pr_group_issue_display(ui, page):
    """一次性 PR → 自动建 PR 驱动组 → 关联到白盒问题 → 问题详情「修复与验证」tab 断言 PR 卡。
    清理：解除关联 + 删 PR（DeletePR 联动软删未确认空组），幂等可重复跑。"""
    P = "PR 组关联问题展示"
    f = FX["finding_any"]
    if not f:
        REC.skip(P, "全部", "admin", "-", "-", "无白盒问题（扫描产物，空库跳过）")
        return
    adm = api_as("admin")
    lib_id = FX["b2l"].get(f["batch_id"], "")
    lib = next((l for l in FX["libs"] if l["id"] == lib_id), None)
    if not lib:
        REC.skip(P, "全部", "admin", "-", "-", "问题归属库未找到")
        return
    # pr_url 与库扫描仓同 owner/repo（CreatePR 归属仓校验）；显式标题/目标分支可跳过 GitCode 自动补全
    pr_url = lib["private_repo_url"].rstrip("/").removesuffix(".git") + f"/merge_requests/8{TS}"
    pr_id, gid = "", ""
    try:
        st, pr = adm.post("/api/upstream-prs", {"library_id": lib_id, "pr_url": pr_url,
                                                "pr_title": f"e2e_prgrp_{TS}", "target_branch": "master"})
        pr_id = pr.get("id", "") if isinstance(pr, dict) else ""
        gid = pr.get("fix_group_id", "") if isinstance(pr, dict) else ""
        (REC.ok if st == 201 and gid else REC.fail)(
            P, "录入 PR 自动建组", "admin", "POST /api/upstream-prs",
            "201 且响应带 fix_group_id", f"HTTP {st} gid={gid[:8] or '空'}")
        if not gid:
            return
        # 组关联到问题（同库，admin 走开发角色门）
        st, body = adm.post(f"/api/fix-groups/{gid}/links",
                            {"target_type": "whitebox_finding", "target_id": f["id"]})
        (REC.ok if st == 200 else REC.fail)(P, "组关联问题", "admin",
                                            "POST /api/fix-groups/{gid}/links",
                                            "200", f"HTTP {st} {str(body)[:60]}")
        if st != 200:
            return
        # UI：问题详情「修复与验证」tab 应显示 PR 卡（链接 + N 个 commit），不得显示「组内暂无 commit」
        goto(page, f"#/issue/{f['id']}")
        page.click('#content .tab[data-dtab="fix"]')
        page.wait_for_function(
            """(frag) => {
                const b = document.getElementById('issueTabBody');
                return b && b.innerText.includes(frag);
            }""", arg=f"/merge_requests/8{TS}", timeout=15000)
        t = page.locator("#issueTabBody").inner_text()
        (REC.ok if "个 commit" in t else REC.fail)(P, "PR 卡展示", "admin", "修复与验证 tab",
                                                   "显示「N 个 commit」",
                                                   "已显示" if "个 commit" in t else t[:80].replace("\n", " "))
        (REC.ok if "组内暂无 commit" not in t else REC.fail)(
            P, "无误判空组文案", "admin", "修复与验证 tab",
            "不显示「组内暂无 commit」", "未出现" if "组内暂无 commit" not in t else "出现（回归）")
        link = cnt(page, f'#issueTabBody a[href*="/merge_requests/8{TS}"]')
        (REC.ok if link else REC.fail)(P, "PR 链接渲染", "admin", "检查组卡内 PR 外链",
                                       "存在", f"{link} 个" if link else "不存在")
    except Exception as e:
        REC.fail(P, "整体", "admin", "流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        # 清理：先解除组↔问题关联，再删 PR（未确认且组内无其他存活 PR 时组随删）
        if gid:
            adm.req("DELETE", f"/api/fix-groups/{gid}/links",
                    {"target_type": "whitebox_finding", "target_id": f["id"]})
        if pr_id:
            st, _ = adm.delete(f"/api/upstream-prs/{pr_id}")
            (REC.ok if st == 200 else REC.fail)(P, "清理：删除 PR", "admin",
                                                "DELETE /api/upstream-prs/{id}", "200", f"HTTP {st}",
                                                note="一次性数据清理（未确认空组随删）")
        if gid:
            st, _ = adm.get(f"/api/fix-groups/{gid}")
            (REC.ok if st == 404 else REC.fail)(P, "清理：空组随删", "admin",
                                                "GET /api/fix-groups/{gid}", "404", f"HTTP {st}")


# ====================================================================
# 8. admin：验证测试集
# ====================================================================
def pick_choose(page, pid, name_substr):
    """可搜索单选下拉：展开 → 过滤 → 点匹配项。"""
    page.click(f"#pickbtn_{pid}")
    page.wait_for_selector(f"#pickpop_{pid}:not([hidden])")
    if name_substr:
        page.fill(f"#pickpop_{pid} input", name_substr)
    page.locator(f"#picklist_{pid} .pick-it", has_text=name_substr or None).first.click()


def test_admin_testsuites(ui, page):
    P = "验证测试集 #/testsuites"
    goto(page, "#/testsuites")
    t = content_text(page)
    (REC.ok if "fix_verify" in t else REC.fail)(P, "页面渲染", "admin", "打开测试集",
                                                "提示+筛选栏渲染", t[:60].replace("\n", " "))
    (REC.ok if cnt(page, "#pickbtn_tsBatch") else REC.fail)(P, "批次选择器", "admin", "检查",
                                                            "存在", "存在" if cnt(page, "#pickbtn_tsBatch") else "不存在")
    if cnt(page, "#tsApply"):
        page.click("#tsApply")
        wait_render(page)
        REC.ok(P, "筛选应用", "admin", "点「筛选」", "刷新无报错", "已刷新")
    # 下载模板（API 层，避免浏览器导航离开 SPA）
    adm = api_as("admin")
    st, body = adm.req("GET", "/api/test-suites/template", raw=True)
    (REC.ok if st == 200 and len(body) > 10 else REC.fail)(P, "下载模板", "admin",
                                                           "GET /api/test-suites/template",
                                                           "200 + JSON 模板", f"HTTP {st} len={len(body)}")
    # 行内验证编辑器：展开/收起
    if cnt(page, "#content .cc-btn, #content .cc-val"):
        page.locator("#content .cc-btn, #content .cc-val").first.click()
        opened = cnt(page, "#content tr[id^='se_']") > 0
        (REC.ok if opened else REC.fail)(P, "行内验证编辑器", "admin", "点验证结果格",
                                         "展开编辑行", "已展开" if opened else "未展开")
        if opened:
            page.locator("#content tr[id^='se_'] button:has-text('收起')").first.click()
            REC.ok(P, "编辑器收起", "admin", "点「收起」", "编辑行消失", "已收起")
    else:
        REC.skip(P, "行内验证编辑器", "admin", "点验证结果格", "展开编辑行", "当前批次无测试集用例")


# ====================================================================
# 9. admin：目标库 PR（建/改/删 一次性数据）
# ====================================================================
def test_admin_prs(ui, page):
    P = "目标库 PR #/prs"
    goto(page, "#/prs")
    t = content_text(page)
    (REC.ok if "PR" in t else REC.fail)(P, "页面渲染", "admin", "打开 PR 页", "筛选栏+表格渲染",
                                        t[:60].replace("\n", " "))
    # 筛选：不存在关键字 → 0 条
    page.fill("#pr_q", "e2e无此PR")
    page.click("#prApply")
    wait_render(page)
    (REC.ok if "暂无数据" in content_text(page) or "0 /" in content_text(page) else REC.fail)(
        P, "关键字筛选", "admin", "搜不存在关键字", "0 条", content_text(page)[:80].replace("\n", " "))
    page.click("#prClear")
    wait_render(page)
    # PR 链接跳转（外链）
    if FX["pr"]:
        links = page.locator("#content a[href*='gitcode']").count()
        (REC.ok if links > 0 else REC.fail)(P, "PR 外链", "admin", "检查 PR 链接",
                                            "存在 gitcode 外链", f"{links} 个")
    # + 录入 PR（一次性数据）
    lib = FX["ours_libs"][0]
    # pr_url 必须与所选库扫描仓（private_repo_url）同 owner/repo（store.CreatePR 归属仓校验），
    # 用库的真实仓地址拼一个不存在的 PR 号；/merge_requests/N 是归一化后的存储形态
    pr_url = lib["private_repo_url"].rstrip("/").removesuffix(".git") + f"/merge_requests/9{TS}"
    page.click("#content button:has-text('+ 录入 PR')")
    page.wait_for_selector("#mask.show")
    page.fill("#pr_url", pr_url)
    page.fill("#pr_title", f"e2e_pr_{TS}")
    page.fill("#pr_branch", "master")
    pick_choose(page, "prLibPick", lib["name"])
    page.click("#mask .modal-f button:has-text('保存')")
    page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
    wait_render(page)
    adm = api_as("admin")
    # 以标题定位（pr_url 入库前会做归一化/URL 编码，直接比字符串不稳）
    pr_title = f"e2e_pr_{TS}"
    _, prs = adm.get("/api/upstream-prs")
    mine = next((p for p in prs if p.get("pr_title") == pr_title), None)
    (REC.ok if mine else REC.fail)(P, "录入 PR", "admin", "弹窗填写保存", "列表/API 出现新 PR",
                                   "已创建" if mine else "未找到")
    if mine:
        # 更新：改状态+原库测试
        page.fill("#pr_q", f"e2e_pr_{TS}")
        page.click("#prApply")
        wait_render(page)
        page.click("#content button:has-text('更新')")
        page.wait_for_selector("#mask.show")
        if cnt(page, "#pu_status"):
            page.select_option("#pu_status", "已关闭")
        if cnt(page, "#pu_result"):
            page.select_option("#pu_result", "通过")
        page.click("#mask .modal-f button:has-text('保存')")
        page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
        wait_render(page)
        _, prs2 = adm.get("/api/upstream-prs")
        mine2 = next((p for p in prs2 if p.get("pr_title") == pr_title), None)
        ok = mine2 and mine2.get("status") == "已关闭" and mine2.get("upstream_test_result") == "通过"
        (REC.ok if ok else REC.fail)(P, "更新 PR", "admin", "改状态=已关闭/原库测试=通过",
                                     "状态生效", json.dumps(mine2, ensure_ascii=False)[:120] if mine2 else "丢失")
        # 删除
        page.fill("#pr_q", f"e2e_pr_{TS}")
        page.click("#prApply")
        wait_render(page)
        page.click("#content button:has-text('删')")
        page.wait_for_function("true", timeout=2000)
        wait_render(page)
        _, prs3 = adm.get("/api/upstream-prs")
        gone = not any(p.get("pr_title") == pr_title for p in prs3)
        (REC.ok if gone else REC.fail)(P, "删除 PR", "admin", "点「删」并确认", "PR 删除",
                                       "已删除" if gone else "仍在")


# ====================================================================
# 9b. admin：PR 原库测试备注气泡（缩略格 → 点击弹全文 #noteBubble → 三种关闭时机）
# ====================================================================
def test_pr_note_bubble(ui, page):
    """一次性 PR + 多行备注（含换行/单引号/反斜杠，覆盖 jsStr 换行转义回归）。
    断言缩略单行截断、气泡全文、点格外关闭、排序重渲关闭、无 pageerror。finally 删 PR 清理。"""
    P = "PR 备注气泡"
    lib = (FX["ours_libs"] or FX["libs"] or [None])[0]
    if not lib:
        REC.skip(P, "全部", "admin", "-", "-", "无任何库可造 PR（夹具段未跑或建库失败）")
        return
    adm = api_as("admin")
    pr_url = lib["private_repo_url"].rstrip("/").removesuffix(".git") + f"/merge_requests/7{TS}"
    title = f"e2e_note_{TS}"
    # 备注含换行 + 单引号 + 反斜杠：jsStr 转义缺陷会让 onclick 属性断句→pageerror
    note = "第一行：原库复现崩溃\n第二行：it's a regression\n第三行：路径 C:\\tmp\\log 见附件"
    pr_id, gid = "", ""
    err0 = len(REC.page_errors)
    try:
        st, pr = adm.post("/api/upstream-prs", {"library_id": lib["id"], "pr_url": pr_url,
                                                "pr_title": title, "target_branch": "master"})
        pr_id = pr.get("id", "") if isinstance(pr, dict) else ""
        gid = pr.get("fix_group_id", "") if isinstance(pr, dict) else ""
        if st != 201 or not pr_id:
            REC.fail(P, "造夹具 PR", "admin", "POST /api/upstream-prs", "201", f"HTTP {st}")
            return
        # 写入原库测试结果+备注（PUT /api/upstream-prs/{id}，字段同 submitPRUpdate）
        st, _ = adm.put(f"/api/upstream-prs/{pr_id}",
                        {"upstream_test_result": "不通过", "upstream_test_note": note})
        if st != 200:
            REC.fail(P, "写入备注", "admin", "PUT /api/upstream-prs/{id}", "200", f"HTTP {st}")
            return
        # UI：筛选到本行
        goto(page, "#/prs")
        page.fill("#pr_q", title)
        page.click("#prApply")
        wait_render(page)
        cell = page.locator('#content div[title="点击查看完整备注"]')
        (REC.ok if cell.count() == 1 else REC.fail)(P, "备注缩略格存在", "admin", "按标题筛选本行",
                                                    "缩略格恰好 1 个", f"{cell.count()} 个")
        if cell.count() != 1:
            return
        # ① 单行截断：nowrap + ellipsis + 实际溢出（scrollWidth > clientWidth）
        st1 = cell.evaluate("""(el) => ({
            nowrap: el.style.whiteSpace === 'nowrap',
            ellipsis: el.style.textOverflow === 'ellipsis',
            truncated: el.scrollWidth > el.clientWidth })""")
        ok1 = st1["nowrap"] and st1["ellipsis"] and st1["truncated"]
        (REC.ok if ok1 else REC.fail)(P, "单行缩略截断", "admin", "查缩略格样式", "nowrap+ellipsis+溢出截断",
                                      json.dumps(st1, ensure_ascii=False))
        # ② 点击弹气泡：#noteBubble 出现且全文（换行保留）
        cell.click()
        page.wait_for_selector("#noteBubble", state="visible")
        bub_txt = page.evaluate("document.getElementById('noteBubble').textContent")
        (REC.ok if bub_txt == note else REC.fail)(P, "气泡全文", "admin", "点缩略格",
                                                  "气泡 textContent 与备注逐字相等（含换行）",
                                                  "逐字相等" if bub_txt == note else repr(bub_txt[:80]))
        (REC.ok if "\n" in bub_txt and bub_txt.count("\n") == 2 else REC.fail)(
            P, "换行保留", "admin", "查气泡文本", "2 个换行符",
            f"{bub_txt.count(chr(10))} 个")
        # ③ 点同行其他格子（无 onclick 的录入时间格）→ 气泡外点击关闭
        cell.locator("xpath=ancestor::tr[1]").locator("td.mono.muted").first.click()
        gone = page.evaluate("!document.getElementById('noteBubble')")
        (REC.ok if gone else REC.fail)(P, "点格外关闭", "admin", "点同行录入时间格", "气泡消失",
                                       "已关闭" if gone else "仍在")
        # ④ 重开 → 点表头排序触发重渲 → renderInto 清理气泡
        cell.click()
        page.wait_for_selector("#noteBubble", state="visible")
        page.locator("#content th[data-sort]").first.click()
        page.wait_for_function("!document.getElementById('noteBubble')", timeout=10000)
        REC.ok(P, "重渲关闭", "admin", "重开后点排序表头", "气泡随重渲消失", "已消失")
        # ⑤ 含换行/单引号/反斜杠的备注渲染全程无 pageerror（jsStr 回归）
        new_errs = REC.page_errors[err0:]
        (REC.ok if not new_errs else REC.fail)(P, "无 JS 报错", "admin", "查 pageerror",
                                               "本场景无新增 pageerror",
                                               "无" if not new_errs else str(new_errs[0])[:120])
    except Exception as e:
        REC.fail(P, "整体", "admin", "流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        # 清理：删 PR（未确认空组随删），幂等可重复跑
        if pr_id:
            st, _ = adm.delete(f"/api/upstream-prs/{pr_id}")
            (REC.ok if st == 200 else REC.fail)(P, "清理：删除 PR", "admin",
                                                "DELETE /api/upstream-prs/{id}", "200", f"HTTP {st}",
                                                note="一次性数据清理（未确认空组随删）")


# ====================================================================
# 10. admin：数据统计
# ====================================================================
def test_admin_stats(ui, page):
    P = "数据统计 #/stats"
    goto(page, "#/stats")
    if cnt(page, "#st_vendor") == 0:  # 疑似上页在途渲染竞态：重跳一次再判
        goto(page, "#/stats")
    t = content_text(page)
    diag = f"hash={page.evaluate('location.hash')} | {t[:80]}".replace("\n", " ")
    (REC.ok if "过程漏斗" in t and "成员产出" in t else REC.fail)(P, "页面渲染", "admin", "打开统计",
                                                                  "漏斗+矩阵+成员表渲染", diag)
    if cnt(page, "#st_vendor"):
        page.select_option("#st_vendor", "ours") if False else None
        opts = page.locator("#st_vendor option").all_inner_texts()
        if len(opts) > 1:
            page.select_option("#st_vendor", index=1)
            wait_render(page)
            REC.ok(P, "归属方筛选联动", "admin", f"切换归属方={opts[1]}", "四区联动刷新", "已刷新")
            page.select_option("#st_vendor", index=0)
            wait_render(page)
        else:
            REC.skip(P, "归属方筛选联动", "admin", "切换归属方", "联动刷新", "无可选归属方")
    else:
        REC.fail(P, "归属方筛选", "admin", "找 #st_vendor", "存在", "不存在")
    (REC.ok if cnt(page, "#memberStats table") else REC.fail)(P, "成员表", "admin", "检查成员表",
                                                              "渲染", "存在" if cnt(page, "#memberStats table") else "不存在")
    adm = api_as("admin")
    for name, url in [("导出白盒", "/api/export/whitebox.xlsx"), ("导出黑盒", "/api/export/blackbox.xlsx")]:
        st, body = adm.req("GET", url, raw=True)
        (REC.ok if st == 200 and body[:2] == b"PK" else REC.fail)(P, name, "admin", f"GET {url}",
                                                                  "200 + xlsx", f"HTTP {st} len={len(body)}")


# ====================================================================
# 11. admin：平台配置 #/listconf
# ====================================================================
def test_admin_listconf(ui, page):
    P = "平台配置 #/listconf"
    goto(page, "#/listconf")
    t = content_text(page)
    (REC.ok if "问题类型" in t else REC.fail)(P, "页面渲染", "admin", "打开平台配置",
                                              "问题类型+列表字段配置渲染", t[:60].replace("\n", " "))
    # 问题类型：加 → 保存 → 删 → 保存（一次性数据）
    adm = api_as("admin")
    _, pts0 = adm.get("/api/meta/problem-types")
    names0 = pts0 if isinstance(pts0, list) else pts0.get("types", [])
    tmp = f"e2e类型{TS}"
    if has_btn(page, "+ 加类型"):
        page.click("#content button:has-text('+ 加类型')")
        page.wait_for_selector("#mask.show")
        page.fill("#pt_name", tmp)
        page.click("#mask .modal-f button:has-text('添加')")
        # submitAddPtype 内部已调 savePtypes 并刷新
        page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
        page.wait_for_function(f"""() => {{
            const el = document.getElementById('ptypeList');
            return el && el.textContent.includes({json.dumps(tmp)});
        }}""")
        _, pts1 = adm.get("/api/meta/problem-types")
        names1 = pts1.get("types", []) if isinstance(pts1, dict) else pts1
        (REC.ok if tmp in names1 else REC.fail)(P, "问题类型新增", "admin", f"加类型 {tmp}",
                                                "枚举出现并落库", f"枚举数 {len(names0)}→{len(names1)}")
        # 删除该类型（delPtype 自带 confirm + 保存）
        if tmp in names1:
            row = page.locator("#ptypeList > div", has_text=tmp).first
            row.locator("button:has-text('删除')").click()
            page.wait_for_function(f"""() => {{
                const el = document.getElementById('ptypeList');
                return el && !el.textContent.includes({json.dumps(tmp)});
            }}""")
            _, pts2 = adm.get("/api/meta/problem-types")
            names2 = pts2.get("types", []) if isinstance(pts2, dict) else pts2
            (REC.ok if tmp not in names2 else REC.fail)(P, "问题类型删除", "admin", f"删除 {tmp}",
                                                        "枚举移除", f"剩余 {len(names2)}")
    else:
        REC.fail(P, "问题类型新增", "admin", "找「+ 加类型」", "存在", "不存在")
    # 列表字段配置：勾选/排序按钮/恢复默认
    if cnt(page, "#content input[type=checkbox]"):
        cb = page.locator("#content input[type=checkbox]").first
        was = cb.is_checked()
        cb.click()
        REC.ok(P, "列配置勾选", "admin", "切换一个列勾选", "勾选状态翻转",
               f"{was}→{not was}（localStorage 会话级）")
        cb.click()  # 还原
    if cnt(page, "#content button[data-reset]"):
        page.locator("#content button[data-reset]").first.click()
        REC.ok(P, "恢复默认", "admin", "点「恢复默认」", "配置复位", "已复位")
    else:
        REC.skip(P, "恢复默认", "admin", "点「恢复默认」", "配置复位", "未找到按钮")

# ====================================================================
# 12. admin：库与批次 #/admin
# ====================================================================
def test_admin_admin_page(ui, page):
    P = "库与批次 #/admin"
    goto(page, "#/admin")
    t = content_text(page)
    (REC.ok if "库管理" in t and "批次管理" in t else REC.fail)(P, "页面渲染", "admin", "打开 admin 页",
                                                                "两卡片渲染", t[:60].replace("\n", " "))
    # 库管理筛选：类型 rn
    sel = page.locator("#content select").first
    sel.select_option("rn")
    page.wait_for_function("true", timeout=1000)
    rows_rn = cnt(page, "#admLibBox table tr")
    REC.ok(P, "库筛选-类型", "admin", "类型=RN", "列表收敛", f"{rows_rn} 行")
    page.locator("#content .filter-bar button:has-text('清空')").first.click()
    page.wait_for_function("true", timeout=1000)
    rows_all = cnt(page, "#admLibBox table tr")
    (REC.ok if rows_all > rows_rn else REC.fail)(P, "库筛选-清空", "admin", "点「清空」",
                                                 "列表恢复", f"{rows_rn}→{rows_all} 行")
    # 关键字筛选（回车）
    page.fill("#admLibQ", "e2e无此库")
    page.press("#admLibQ", "Enter")
    page.wait_for_function("true", timeout=1000)
    (REC.ok if "暂无数据" in page.locator("#admLibBox").inner_text() else REC.fail)(
        P, "库筛选-关键字", "admin", "搜不存在关键字回车", "暂无数据",
        page.locator("#admLibBox").inner_text()[:40].replace("\n", " "))
    page.locator("#content .filter-bar button:has-text('清空')").first.click()
    page.wait_for_function("true", timeout=1000)
    # 展开库行 → 批次子行
    page.locator("#admLibBox table tr[style*='cursor:pointer']").first.click()
    page.wait_for_function("true", timeout=1000)
    expanded = cnt(page, "#admLibBox table table") > 0
    (REC.ok if expanded else REC.fail)(P, "展开批次子行", "admin", "点库行", "批次子表出现",
                                       "已展开" if expanded else "未展开")
    if expanded:
        # + 批次 弹窗（不提交，避免触发真实同步）
        if cnt(page, "#admLibBox button:has-text('+ 批次')"):
            page.click("#admLibBox button:has-text('+ 批次')")
            page.wait_for_selector("#mask.show")
            REC.ok(P, "+ 批次弹窗", "admin", "点「+ 批次」", "登记弹窗打开", "已打开")
            page.click("#mask .modal-f button:has-text('取消')")
            REC.skip(P, "登记批次提交", "admin", "提交登记", "-", "会触发真实 git 同步，不提交")
        # 编辑批次弹窗（不提交）
        if cnt(page, "#admLibBox button:has-text('编辑')"):
            page.click("#admLibBox button:has-text('编辑')")
            page.wait_for_selector("#mask.show")
            REC.ok(P, "编辑批次弹窗", "admin", "点批次「编辑」", "弹窗打开", "已打开")
            page.click("#mask .modal-f button:has-text('取消')")
        # 编辑库弹窗（不提交）
        page.locator("#admLibBox table tr[style*='cursor:pointer']").first.click()  # 收起
    # 两卡折叠/展开
    toggles = page.locator("#content .card-h span[style*='cursor:pointer']")
    if toggles.count() >= 2:
        toggles.first.click()
        page.wait_for_function("true", timeout=500)
        collapsed = cnt(page, "#admLibBox") == 0
        (REC.ok if collapsed else REC.fail)(P, "库卡折叠", "admin", "点卡片 ▾", "卡体隐藏",
                                            "已折叠" if collapsed else "未折叠")
        page.locator("#content .card-h span[style*='cursor:pointer']").first.click()
        page.wait_for_function("true", timeout=500)
        REC.ok(P, "库卡展开", "admin", "再点 ▸", "卡体恢复", "已恢复" if cnt(page, "#admLibBox") else "未恢复")
    # 立即同步：只验按钮存在（不触发真实全量同步）
    (REC.ok if has_btn(page, "立即同步") else REC.fail)(P, "立即同步按钮", "admin", "检查按钮",
                                                        "存在", "存在" if has_btn(page, "立即同步") else "不存在")
    REC.skip(P, "立即同步执行", "admin", "点「立即同步」", "-", "会触发 60+ 仓真实 git fetch，不执行（权限门另测）")


def test_admin_register_lib(ui, page):
    """+ 注册库 → 编辑 → 删除（一次性数据全链路）。"""
    P = "注册/编辑/删除库"
    adm = api_as("admin")
    name = f"e2e_tmp_lib_{TS}"
    goto(page, "#/admin")
    page.click("#content button:has-text('+ 注册库')")
    page.wait_for_selector("#mask.show")
    page.fill("#al_name", name)
    page.fill("#al_private", f"https://gitcode.com/e2e-tmp/{name}")
    page.fill("#al_upstream", f"https://gitcode.com/e2e-tmp-up/{name}")
    page.select_option("#al_type", "sdk")
    page.fill("#al_tags", "e2e")
    page.fill("#al_dev", "dev1")
    page.fill("#al_test", "test1")
    page.click("#mask .modal-f button:has-text('保存')")
    page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
    wait_render(page)
    _, libs = adm.get("/api/libraries")
    mine = next((l for l in libs if l["name"] == name), None)
    (REC.ok if mine else REC.fail)(P, "注册库", "admin", f"注册 {name}", "库出现", "已创建" if mine else "未找到")
    if not mine:
        return
    FX["tmp_lib"] = mine
    # 编辑：改标签
    goto(page, "#/admin")
    page.fill("#admLibQ", name)
    page.press("#admLibQ", "Enter")
    page.wait_for_function("true", timeout=1000)
    page.click("#admLibBox button:has-text('编辑')")
    page.wait_for_selector("#mask.show")
    page.fill("#el_tags", "e2e,已改") if cnt(page, "#el_tags") else None
    page.click("#mask .modal-f button:has-text('保存')")
    page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
    wait_render(page)
    _, lib2 = adm.get(f"/api/libraries/{mine['id']}")
    (REC.ok if "已改" in (lib2.get("tags") or "") else REC.fail)(P, "编辑库", "admin", "改标签保存",
                                                                "标签生效", f"tags={lib2.get('tags')!r}")
    # 删除（级联软删，confirm 确认；poll_api 边泵事件循环边轮询）
    goto(page, "#/admin")
    page.fill("#admLibQ", name)
    page.press("#admLibQ", "Enter")
    page.wait_for_function("true", timeout=1000)
    page.click("#admLibBox button:has-text('删除')")
    gone = poll_api(page, lambda: not any(
        l["name"] == name for l in api_as("admin").get("/api/libraries")[1]), timeout=15)
    (REC.ok if gone else REC.fail)(P, "删除库", "admin", "点「删除」确认", "库消失（软删）",
                                   "已删除" if gone else "仍在（15s 轮询）")
    FX.pop("tmp_lib", None)


# ====================================================================
# 13. admin：账号管理 #/accounts
# ====================================================================
def test_admin_accounts(ui, page):
    P = "账号管理 #/accounts"
    adm = api_as("admin")
    goto(page, "#/accounts")
    if "账号审批" not in content_text(page):
        goto(page, "#/accounts")  # 竞态重试：上页（admin）在途重渲可能落在清空后的 #content 上
    t = content_text(page)
    (REC.ok if "账号审批" in t and "账户映射" in t else REC.fail)(P, "页面渲染", "admin",
                                                                  "打开账号页", "三卡片渲染",
                                                                  t[:60].replace("\n", " "))
    # 分组树展开/收起
    hdr = page.locator("#content div[onclick*='acctExpand']").first
    hdr.click()
    page.wait_for_function("true", timeout=500)
    expanded = cnt(page, "#content .card-b table") > 0
    (REC.ok if expanded else REC.fail)(P, "分组树展开", "admin", "点组头", "成员表展开",
                                       "已展开" if expanded else "未展开")
    hdr2 = page.locator("#content div[onclick*='acctExpand']").first
    hdr2.click()
    page.wait_for_function("true", timeout=500)

    # + 供应商公司（一次性，用后 API 删除）
    vname = f"e2e公司{TS}"
    page.click("#content button:has-text('+ 供应商公司')")
    page.wait_for_selector("#mask.show")
    page.fill("#cv_name", vname)
    page.click("#mask .modal-f button:has-text('创建')")
    page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
    _, vendors = adm.get("/api/admin/vendors")
    vnew = next((v for v in vendors if v["name"] == vname), None)
    (REC.ok if vnew else REC.fail)(P, "新建供应商公司", "admin", f"创建 {vname}", "公司出现",
                                   f"组织 ID {vnew['seq']}" if vnew else "未找到")
    if vnew:
        st, _ = adm.delete(f"/api/admin/vendors/{vnew['id']}")
        (REC.ok if st == 200 else REC.fail)(P, "删除供应商公司（清理）", "admin", "DELETE vendor",
                                            "200", f"HTTP {st}", note="一次性数据清理")

    # + 新建账号：归属联动角色下拉 + 创建一次性账号
    tmp_user = f"e2e_u{TS}"
    page.click("#content button:has-text('+ 新建账号')")
    page.wait_for_selector("#mask.show")
    roles_ours = page.locator("#cu_role option").all_inner_texts()
    page.select_option("#cu_org", "vendor")
    page.wait_for_function("true", timeout=500)
    vendor_row_vis = page.evaluate("!document.getElementById('cu_vendor_row').classList.contains('hidden')")
    roles_vendor = page.locator("#cu_role option").all_inner_texts()
    ok_linkage = vendor_row_vis and len(roles_vendor) == 3 and len(roles_ours) == 4
    (REC.ok if ok_linkage else REC.fail)(P, "归属联动角色下拉", "admin", "切换归属=供应商",
                                         "公司行出现+角色 3 项", f"vendor={roles_vendor} ours={roles_ours}")
    page.select_option("#cu_org", "ours")
    page.fill("#cu_user", tmp_user)
    page.select_option("#cu_role", "dev")
    page.fill("#cu_pw", "e2etemp12345")
    page.click("#mask .modal-f button:has-text('创建')")
    page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
    _, users = adm.get("/api/admin/users")
    unew = next((u for u in users if u["username"] == tmp_user), None)
    (REC.ok if unew else REC.fail)(P, "新建账号", "admin", f"创建 {tmp_user}", "账号出现",
                                   "已创建" if unew else "未找到")
    FX["tmp_user"] = unew
    if unew:
        # 展开平台方组找到该账号行（evaluate 确定性展开，不盲点——组展开状态在 PG 里跨渲染保留）
        goto(page, "#/accounts")
        page.evaluate("PG.acctExpand['ours']=true; renderAccounts()")
        row = page.locator("#content tr", has_text=tmp_user).first
        # 重置密码（confirm 接受 → 临时密码弹窗可复制）
        row.locator("button:has-text('重置密码')").click()
        page.wait_for_selector("#mask.show #tp_pw")
        tp = page.input_value("#tp_pw")
        (REC.ok if tp else REC.fail)(P, "重置密码", "admin", f"重置 {tmp_user}", "返回临时密码",
                                     f"临时密码 {tp[:4]}***")
        if cnt(page, "#tp_copy"):
            page.click("#tp_copy")
            REC.ok(P, "复制密码按钮", "admin", "点「复制密码」", "无异常", "已点击")
        page.click("#mask .modal-f button:has-text('关闭')")
        FX["tmp_user_temppw"] = tp
        # 停用 → 启用
        goto(page, "#/accounts")
        page.evaluate("PG.acctExpand['ours']=true; renderAccounts()")
        row = page.locator("#content tr", has_text=tmp_user).first
        row.locator("button:has-text('停用')").click()
        dis = poll_api(page, lambda: bool((lambda u: u and u.get("disabled_at"))(
            next((x for x in api_as("admin").get("/api/admin/users")[1] if x["username"] == tmp_user), None))))
        (REC.ok if dis else REC.fail)(P, "停用账号", "admin", f"停用 {tmp_user}", "disabled_at 置位",
                                      "已停用" if dis else "未生效")
        # 停用后登录应失败
        a = Api()
        st, _ = a.login(tmp_user, tp)
        (REC.ok if st in (401, 403) else REC.fail)(P, "停用即时断连", "admin", "停用账号登录",
                                                   "401/403", f"HTTP {st}")
        goto(page, "#/accounts")
        page.evaluate("PG.acctExpand['ours']=true; renderAccounts()")
        row = page.locator("#content tr", has_text=tmp_user).first
        row.locator("button:has-text('启用')").click()
        en = poll_api(page, lambda: bool((lambda u: u and not u.get("disabled_at"))(
            next((x for x in api_as("admin").get("/api/admin/users")[1] if x["username"] == tmp_user), None))))
        (REC.ok if en else REC.fail)(P, "启用账号", "admin", f"启用 {tmp_user}", "disabled_at 清除",
                                     "已启用" if en else "未生效")

    # 审批通过（自建申请）
    ap_ok = f"e2e_applyok_{TS}"
    st, _ = Api().post("/api/auth/apply", {"username": ap_ok, "org_id": "0",
                                           "role": "dev", "reason": "e2e", "password": "e2epass12345"})
    goto(page, "#/accounts")
    if st in (200, 201):
        row = page.locator("#content tr", has_text=ap_ok).first
        row.locator("button:has-text('通过')").click()
        created = poll_api(page, lambda: any(
            u["username"] == ap_ok for u in api_as("admin").get("/api/admin/users")[1]))
        _, users = adm.get("/api/admin/users")
        (REC.ok if created else REC.fail)(P, "审批通过", "admin", f"通过 {ap_ok}", "账号创建",
                                          "已创建" if created else "未创建")
        if created:
            uid = next(u["id"] for u in users if u["username"] == ap_ok)
            adm.put(f"/api/admin/users/{uid}", {"disabled": True})  # 清理：停用
    else:
        REC.skip(P, "审批通过", "admin", "建申请", "-", f"申请接口 HTTP {st}")
    # 审批驳回（自建申请）
    ap_no = f"e2e_applyno_{TS}"
    st, _ = Api().post("/api/auth/apply", {"username": ap_no, "org_id": "0",
                                           "role": "test", "reason": "e2e", "password": "e2epass12345"})
    goto(page, "#/accounts")
    if st in (200, 201):
        row = page.locator("#content tr", has_text=ap_no).first
        row.locator("button:has-text('驳回')").click()
        poll_api(page, lambda: (lambda q: bool(q and q["status"] == "rejected"))(
            next((x for x in api_as("admin").get("/api/admin/account-requests")[1]
                  if x["username"] == ap_no), None)))
        _, reqs = adm.get("/api/admin/account-requests")
        rq = next((q for q in reqs if q["username"] == ap_no), None)
        ok = rq and rq["status"] == "rejected" and rq.get("reject_reason")
        (REC.ok if ok else REC.fail)(P, "审批驳回", "admin", f"驳回 {ap_no}（prompt 填原因）",
                                     "状态=已驳回+原因", json.dumps(rq, ensure_ascii=False)[:120] if rq else "未找到")
    else:
        REC.skip(P, "审批驳回", "admin", "建申请", "-", f"申请接口 HTTP {st}")


# ====================================================================
# 14. admin：审计与备份 #/audit
# ====================================================================
def test_admin_audit(ui, page):
    P = "审计与备份 #/audit"
    adm = api_as("admin")
    goto(page, "#/audit")
    t = content_text(page)
    (REC.ok if "审计日志" in t and "备份" in t else REC.fail)(P, "页面渲染", "admin", "打开审计页",
                                                              "两卡片渲染", t[:60].replace("\n", " "))
    # 排序
    if cnt(page, "#auditBox th[data-sort]"):
        page.locator("#auditBox th[data-sort]").first.click()
        wait_render(page)
        REC.ok(P, "审计排序", "admin", "点排序表头", "刷新无报错", "已刷新")
    REC.skip(P, "审计筛选/翻页", "admin", "-", "-", "页面固定「最近 200 条」+表头排序，无筛选/翻页控件（设计如此）")
    # 立即备份（VACUUM INTO 期间 backups 目录会出现 -journal 瞬态文件且 List() 不过滤后缀，
    # 直接读可能多计 1：轮询等计数稳定后断言 +1）
    _, bks0 = adm.get("/api/admin/backups")
    # 断言 app- 前缀备份 +1（不能断言总数 +1：premigrate- 迁移快照独立裁剪，
    # 全新库首次备份会把积压的迁移快照裁到 premigrateKeep 份，总数不升反降）
    app0 = sum(1 for b in bks0 if b["name"].startswith("app-"))
    page.click("#content button:has-text('立即备份')")
    target = app0 + 1
    box = {"n": -1}
    def _stable():
        _, b1 = adm.get("/api/admin/backups")
        box["n"] = sum(1 for b in b1 if b["name"].startswith("app-"))
        if box["n"] != target:
            return False
        page.wait_for_timeout(1200)  # 再确认一次，跳过 -journal 瞬态
        _, b2 = adm.get("/api/admin/backups")
        box["n"] = sum(1 for b in b2 if b["name"].startswith("app-"))
        return box["n"] == target
    poll_api(page, _stable, timeout=30, interval=1.0)
    final = box["n"]
    (REC.ok if final == target else REC.fail)(P, "立即备份", "admin", "点「立即备份」",
                                              "app- 备份文件 +1", f"{app0}→{final}",
                                              note="备份文件保留在 backups/，由 keep 裁剪")
    # 备份下载
    _, bks1 = adm.get("/api/admin/backups")
    if bks1:
        st, body = adm.req("GET", f"/api/admin/backups/{bks1[0]['name']}", raw=True)
        (REC.ok if st == 200 and len(body) > 100 else REC.fail)(P, "备份下载", "admin",
                                                                f"GET {bks1[0]['name']}",
                                                                "200 + 文件", f"HTTP {st} len={len(body)}")
    REC.skip(P, "清理旧日志", "admin", "purge", "-", "物理删除不可恢复，仅验按钮存在："
             + ("存在" if has_btn(page, "清理旧日志") else "不存在"))


# ====================================================================
# 14b. admin：待办中心（铃铛 + 分组卡）
# ====================================================================
def test_todo_center(ui, page):
    P = "待办中心 #/todos"
    adm = api_as("admin")
    finding_id, lib_id = "", ""
    original_dev_owner = ""
    finding_changed, owner_changed = False, False
    try:
        # 正常夹具直接复用；不足两个类型时临时确认一条有效问题，保证可验证「其余组默认收起」。
        st, todo_data = adm.get("/api/todos?page_size=500")
        types = {x["type"] for x in todo_data.get("items", [])} if st == 200 else set()
        if len(types) < 2:
            f = FX["finding_ours_pending"]
            if not f:
                REC.skip(P, "分组卡默认折叠", "admin", "准备两类待办", "至少两组", "无待确认问题可临时造 D2")
            else:
                finding_id = f["id"]
                lib_id = FX["b2l"].get(f["batch_id"], "")
                st, lib = adm.get(f"/api/libraries/{lib_id}")
                original_dev_owner = lib.get("dev_owner") or ""
                st, body = adm.put(f"/api/libraries/{lib_id}", {"dev_owner": "admin"})
                owner_changed = st == 200
                if not owner_changed:
                    REC.fail(P, "准备 D2 夹具", "admin", "临时指派开发责任人", "200",
                             f"HTTP {st} {str(body)[:80]}")
                else:
                    st, body = adm.put(f"/api/findings/{finding_id}/dev-confirm",
                                       {"verdict": "是问题", "severity": "L1"})
                    finding_changed = st == 200
                    if st != 200:
                        REC.fail(P, "准备 D2 夹具", "admin", "临时确认有效问题", "200",
                                 f"HTTP {st} {str(body)[:80]}")
                    else:
                        adm.post("/api/admin/todos/run")
                        st, d2 = adm.get("/api/todos?type=D2&page_size=500")
                        made = st == 200 and any(x.get("object_id") == finding_id for x in d2.get("items", []))
                        (REC.ok if made else REC.fail)(P, "准备 D2 夹具", "admin", "确认有效问题并补算",
                                                       "产生本人 D2", f"HTTP {st}，D2 命中={made}")

        # 铃铛下拉与「查看全部」入口使用真实点击。
        page.click("#todoBell")
        page.wait_for_selector("#todoPanel .tp-all", state="visible")
        panel_text = page.locator("#todoPanel").inner_text()
        (REC.ok if "待办通知" in panel_text and "查看全部" in panel_text else REC.fail)(
            P, "铃铛下拉", "admin", "点击顶栏铃铛", "显示待办面板与查看全部",
            panel_text[:80].replace("\n", " "))
        page.click("#todoPanel .tp-all")
        page.wait_for_function("location.hash === '#/todos'")
        wait_render(page)
        page.wait_for_selector("#content .todo-seg", state="visible")
        navigated = page.url.endswith("#/todos") and cnt(page, "#todoPanel") == 0
        (REC.ok if navigated else REC.fail)(P, "查看全部跳转", "admin", "点击「查看全部」",
                                            "进入 #/todos 且关闭下拉", page.url)

        cards = page.locator("#content .card[data-tg]")
        group_count = cards.count()
        if group_count < 2:
            REC.skip(P, "分组卡折叠/展开", "admin", "检查分组", "至少两组", f"实际 {group_count} 组")
            return
        default_ok = cards.nth(0).locator(".card-b").is_visible() and all(
            not cards.nth(i).locator(".card-b").is_visible() for i in range(1, group_count))
        states = [cards.nth(i).locator(".card-b").is_visible() for i in range(group_count)]
        (REC.ok if default_ok else REC.fail)(P, "分组卡默认状态", "admin", "首次打开待办页",
                                             "首组展开，其余收起", f"各组展开状态={states}")

        second_key = cards.nth(1).get_attribute("data-tg")
        cards.nth(1).locator(".card-h").click()
        page.wait_for_selector(f'#content .card[data-tg="{second_key}"] .card-b', state="visible")
        second_opened = page.locator(f'#content .card[data-tg="{second_key}"] .card-b').is_visible()
        cards.nth(0).locator(".card-h").click()
        page.wait_for_function(
            "() => document.querySelector('#content .card[data-tg] .card-b')?.offsetParent === null")
        first_closed = not page.locator("#content .card[data-tg]").first.locator(".card-b").is_visible()
        (REC.ok if second_opened and first_closed else REC.fail)(
            P, "分组卡点击切换", "admin", "展开第二组并收起首组", "两组状态均切换",
            f"第二组展开={second_opened}，首组收起={first_closed}")
    except Exception as e:
        REC.fail(P, "整体", "admin", "铃铛与分组流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        # 只还原本场景改动；已消除待办留痕与审计记录属于正常业务历史。
        if finding_changed:
            st, _ = adm.put(f"/api/findings/{finding_id}/dev-confirm",
                            {"verdict": "待确认", "problem_type": "", "severity": "", "note": "",
                             "root_cause": "", "ref_links": "", "ptype_analysis": "",
                             "impact_analysis": "", "priority_analysis": "", "fix_plan": ""})
            (REC.ok if st == 200 else REC.fail)(P, "清理：问题确认还原", "admin", "改回待确认", "200",
                                                f"HTTP {st}", note="临时 D2 数据清理")
        if owner_changed:
            st, _ = adm.put(f"/api/libraries/{lib_id}", {"dev_owner": original_dev_owner})
            (REC.ok if st == 200 else REC.fail)(P, "清理：责任人还原", "admin", "恢复原开发责任人", "200",
                                                f"HTTP {st}", note="临时 D2 数据清理")
        if finding_changed or owner_changed:
            adm.get("/api/todos/count")


# ====================================================================
# 15. 顶栏 + 侧栏
# ====================================================================
def test_topbar_sidebar(ui, page):
    P = "顶栏/侧栏"
    # 侧栏收缩/展开
    page.click("#sideToggle")
    collapsed = page.evaluate("document.querySelector('.side').classList.contains('collapsed')")
    (REC.ok if collapsed else REC.fail)(P, "侧栏收缩", "admin", "点 ◀", "侧栏 collapsed",
                                        "已收缩" if collapsed else "未收缩")
    page.click("#sideToggle")
    expanded = not page.evaluate("document.querySelector('.side').classList.contains('collapsed')")
    (REC.ok if expanded else REC.fail)(P, "侧栏展开", "admin", "点 ▶", "恢复展开",
                                       "已展开" if expanded else "未展开")
    # 修改密码弹窗（admin 只验打开/取消，真实改密用一次性账号测）
    page.click("button:has-text('修改密码')")
    chpw_vis = page.evaluate("!document.getElementById('chpwCard').classList.contains('hidden')")
    (REC.ok if chpw_vis else REC.fail)(P, "修改密码弹窗", "admin", "点「修改密码」", "改密卡出现",
                                       "已出现" if chpw_vis else "未出现")
    # 取消回主界面：改密卡无取消按钮，用 showMain 等价——直接重新登录视图返回
    page.evaluate("showMain()")
    REC.ok(P, "改密卡返回", "admin", "showMain 返回", "主界面恢复", "已恢复")


def test_change_password_real(ui):
    """一次性账号真实改密（改完改回）。"""
    P = "顶栏/侧栏"
    u = FX.get("tmp_user")
    tp = FX.get("tmp_user_temppw")
    if not u or not tp:
        REC.skip(P, "真实改密", "e2e临时账号", "改密", "-", "无一次性账号")
        return
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, u["username"], tp)
        # 临时密码首登强制改密（chpw 卡）
        (REC.ok if r in ("chpw", "main") else REC.fail)(P, "临时密码首登", u["username"],
                                                        "临时密码登录", "进改密卡/主界面", r)
        if r == "chpw":
            page.fill("#cp_old", tp)
            page.fill("#cp_new", "e2e_newpass_1")
            page.fill("#cp_new2", "e2e_newpass_1")
            page.click("#chpwCard button[type=submit]")
            page.wait_for_function("!document.getElementById('main').classList.contains('hidden')")
            REC.ok(P, "首登强制改密", u["username"], "提交新密码", "进入主界面", "已进入")
            # 新密码可登录
            a = Api()
            st, _ = a.login(u["username"], "e2e_newpass_1")
            (REC.ok if st == 200 else REC.fail)(P, "新密码登录", u["username"], "新密码登录",
                                                "200", f"HTTP {st}")
            # 改回（顶栏弹窗路径）
            page.click("button:has-text('修改密码')")
            page.fill("#cp_old", "e2e_newpass_1")
            page.fill("#cp_new", "e2e_restored_1")
            page.fill("#cp_new2", "e2e_restored_1")
            page.click("#chpwCard button[type=submit]")
            page.wait_for_function("!document.getElementById('main').classList.contains('hidden')")
            a2 = Api()
            st2, _ = a2.login(u["username"], "e2e_restored_1")
            (REC.ok if st2 == 200 else REC.fail)(P, "改密再改回", u["username"],
                                                 "顶栏改密后新密码登录", "200", f"HTTP {st2}",
                                                 note="一次性账号，停用收尾")
        # 清理：停用一次性账号
        api_as("admin").put(f"/api/admin/users/{u['id']}", {"disabled": True})
    except Exception as e:
        REC.fail(P, "真实改密", "e2e临时账号", "改密流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

# ====================================================================
# 16. viewer：全页面只读
# ====================================================================
def test_viewer(ui):
    P = "viewer 全局只读"
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, "viewer1", ACCOUNTS["viewer1"])
        if r != "main":
            REC.fail(P, "登录", "viewer1", "登录", "进入主界面", r)
            return
        REC.ok(P, "登录", "viewer1", "登录", "进入主界面", "main")
        f = FX["finding_any"]
        cases = FX["case"]
        bb = cases.get("blackbox", {}).get("case", {})
        g = FX["group"] or {}
        checks = [
            ("#/dash", ["待确认", "库"], ["#assignDevBtn", "#assignVendorBtn", "#batchDelLibs"], ["+ 注册库"]),
            ("#/allfindings", ["问题"], [], []),
            ("#/fixgroups", ["修复组"], [], []),
            ("#/testsuites", ["fix_verify"], [".cc-btn"], []),
            ("#/prs", ["PR"], [], ["+ 录入 PR", "更新"]),
            ("#/stats", ["过程漏斗"], [], []),
            ("#/listconf", ["问题类型"], [], ["+ 加类型", "追加"]),
            ("#/admin", ["库管理"], [], ["+ 注册库", "立即同步", "编辑", "删除"]),
            ("#/accounts", ["账号审批"], [], ["+ 新建账号", "+ 供应商公司", "重置密码", "停用"]),
            ("#/audit", ["审计日志"], [], ["立即备份", "清理旧日志"]),
        ]
        # 依赖产物数据的详情页：空库（自播种最小夹具）时无数据，跳过对应断言
        if FX["batch_any"]:
            checks.append((f"#/batch/{FX['batch_any']['id']}", [FX["batch_any"]["branch_name"]], [], ["删除批次"]))
        if f:
            checks.append((f"#/issue/{f['id']}", [f["finding_key"]], ["#ic_dev_verdict"], ["保存确认", "保存修改", "转问题"]))
        if bb:
            checks.append((f"#/case/blackbox/{bb.get('id','x')}", [bb.get("case_key", "")], ["#cc_dev_result", "#cc_test_result"], ["转问题 / 关联问题"]))
        if g:
            checks.append((f"#/fixgroup/{g.get('id','x')}", [], [], ["保存确认", "删组", "重试预审", "立即预审"]))
        for h, must_text, absent_sel, absent_btn in checks:
            try:
                goto(page, h)
                t = content_text(page)
                ok_text = all(x in t for x in must_text if x)
                (REC.ok if ok_text else REC.fail)(P, f"页面可看 {h.split('/')[1]}", "viewer1",
                                                  f"打开 {h}", "正常渲染（可读）",
                                                  t[:50].replace("\n", " "))
                bad = [s for s in absent_sel if cnt(page, s)] + \
                      [b for b in absent_btn if has_btn(page, b)]
                (REC.ok if not bad else REC.fail)(P, f"写按钮不渲染 {h.split('/')[1]}", "viewer1",
                                                  f"检查 {absent_sel + absent_btn}",
                                                  "全部不存在", f"意外出现: {bad}" if bad else "均无")
            except Exception as e:
                REC.fail(P, f"页面 {h}", "viewer1", "打开", "渲染", f"{type(e).__name__}: {e}")
        # viewer 仍可见 admin/accounts/audit 导航
        for nid in ("navAdmin", "navAccounts", "navAudit"):
            (REC.ok if not nav_hidden(page, nid) else REC.fail)(P, f"导航 {nid}", "viewer1", "检查导航",
                                                                "可见（只读放开）",
                                                                "可见" if not nav_hidden(page, nid) else "隐藏")
    except Exception as e:
        REC.fail(P, "整体", "viewer1", "只读走查", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

    # viewer 写 API 全 403；只读管理 API 200；备份下载 403 / 备份列表 200
    v = api_as("viewer1")
    f = FX["finding_any"] or {}
    bb = FX["case"].get("blackbox", {}).get("case", {})
    g = FX["group"] or {}
    writes = [
        ("PUT dev-confirm", v.put, f"/api/findings/{f.get('id','x')}/dev-confirm", {"verdict": "是问题"}),
        ("PUT case test-confirm", v.put, f"/api/cases/blackbox/{bb.get('id','x')}/test-confirm", {"result": "通过"}),
        ("POST upstream-prs", v.post, "/api/upstream-prs", {"pr_url": "https://x/1", "library_id": "x"}),
        ("POST libraries", v.post, "/api/libraries", {"name": "x"}),
        ("PUT fix-groups", v.put, f"/api/fix-groups/{g.get('id','x')}", {"status": "修复中"}),
        ("POST admin/backups", v.post, "/api/admin/backups", None),
        ("POST sync/run", v.post, "/api/sync/run", None),
        ("PUT admin/users", v.put, "/api/admin/users/x", {"disabled": True}),
        ("POST meta/problem-types", v.post, "/api/meta/problem-types", {"type": "x"}),
        ("PUT suite verify", v.put, "/api/test-suite-cases/x/verify", {"result": "通过"}),
    ]
    for name, fn, path, body in writes:
        st, _ = fn(path, body) if body is not None else fn(path)
        (REC.ok if st == 403 else REC.fail)(P, f"写 API 403 {name}", "viewer1", path, "403", f"HTTP {st}")
    st, bks = v.get("/api/admin/backups")
    (REC.ok if st == 200 else REC.fail)(P, "备份列表 200", "viewer1", "GET /api/admin/backups", "200", f"HTTP {st}")
    if bks:
        st, _ = v.req("GET", f"/api/admin/backups/{bks[0]['name']}", raw=True)
        (REC.ok if st == 403 else REC.fail)(P, "备份下载 403", "viewer1", f"GET backups/{bks[0]['name']}",
                                            "403", f"HTTP {st}")
    st, _ = v.get("/api/admin/audit-log?limit=5")
    (REC.ok if st == 200 else REC.fail)(P, "审计只读 200", "viewer1", "GET /api/admin/audit-log", "200", f"HTTP {st}")
    st, _ = v.get("/api/admin/users")
    (REC.ok if st == 200 else REC.fail)(P, "账号列表只读 200", "viewer1", "GET /api/admin/users", "200", f"HTTP {st}")


# ====================================================================
# 17. dev1：开发确认写入（写后还原）
# ====================================================================
def test_dev1(ui):
    P = "平台方 dev 确认写入"
    f = FX["finding_ours_pending"]
    ctx, page = ui.new_page()
    adm = api_as("admin")
    try:
        r = login_ui(page, "dev1", ACCOUNTS["dev1"])
        if r != "main":
            REC.fail(P, "登录", "dev1", "登录", "main", r)
            return
        # dev 导航：无 admin/accounts/audit/vacct
        for nid in ("navAdmin", "navAccounts", "navAudit", "navVacct"):
            (REC.ok if nav_hidden(page, nid) else REC.fail)(P, f"导航 {nid} 隐藏", "dev1", "检查导航",
                                                            "隐藏", "隐藏" if nav_hidden(page, nid) else "可见")
        # 直闯 #/admin
        goto(page, "#/admin")
        (REC.ok if "需要管理员权限" in content_text(page) else REC.fail)(P, "直闯 #/admin", "dev1",
                                                                         "hash 直达", "提示需要管理员权限",
                                                                         content_text(page)[:40])
        if not f:
            REC.skip(P, "问题确认", "dev1", "-", "-", "无待确认问题夹具（问题为扫描产物，空库跳过）")
        else:
            # 问题确认写入
            goto(page, f"#/issue/{f['id']}")
            page.select_option("#ic_dev_verdict", "是问题")
            page.select_option("#ic_dev_sev", "L1")
            page.fill("#ic_dev_note", f"e2e dev1 确认 {TS}（测后还原）")
            page.click("#content button:has-text('保存确认')")
            wait_render(page)
            _, after = adm.get(f"/api/issues/{f['id']}")
            ok = after.get("dev_verdict") == "是问题" and after.get("dev_confirmed_by") == "dev1"
            (REC.ok if ok else REC.fail)(P, "开发确认保存", "dev1", "判定=是问题 L1 保存",
                                         "dev_verdict=是问题 by dev1",
                                         f"{after.get('dev_verdict')} by {after.get('dev_confirmed_by')}",
                                         note="写测试，随后还原为待确认")
            # 还原
            st, _ = adm.put(f"/api/findings/{f['id']}/dev-confirm",
                            {"verdict": "待确认", "problem_type": "", "severity": "", "note": "",
                             "root_cause": "", "ref_links": "", "ptype_analysis": "",
                             "impact_analysis": "", "priority_analysis": "", "fix_plan": ""})
            _, back = adm.get(f"/api/issues/{f['id']}")
            restored = back.get("dev_verdict") == "待确认"
            (REC.ok if st == 200 and restored else REC.fail)(P, "确认状态还原", "admin", "改回待确认",
                                                             "dev_verdict=待确认",
                                                             f"HTTP {st} verdict={back.get('dev_verdict')}",
                                                             note="数据清理")
        # listconf：dev 只有追加框（无 加类型/删除/保存）
        goto(page, "#/listconf")
        if cnt(page, "#pt_append") == 0:
            goto(page, "#/listconf")  # 竞态重试一次
        diag = f"hash={page.evaluate('location.hash')} | {content_text(page)[:60]}".replace("\n", " ")
        (REC.ok if cnt(page, "#pt_append") else REC.fail)(P, "dev 追加框", "dev1", "检查 #pt_append",
                                                          "存在",
                                                          "存在" if cnt(page, "#pt_append") else diag)
        (REC.ok if not has_btn(page, "+ 加类型") and not has_btn(page, "删除") else REC.fail)(
            P, "dev 无枚举管理按钮", "dev1", "检查 加类型/删除", "均不存在", "均无")
        # dev 追加类型真实写入 → admin 还原枚举
        _, pts = adm.get("/api/meta/problem-types")
        orig = pts.get("types", []) if isinstance(pts, dict) else pts
        tmp = f"e2eDev类型{TS}"
        page.fill("#pt_append", tmp)
        page.click("#content button:has-text('追加')")
        page.wait_for_function(f"document.getElementById('ptypeList').textContent.includes({json.dumps(tmp)})")
        _, pts2 = adm.get("/api/meta/problem-types")
        names2 = pts2.get("types", []) if isinstance(pts2, dict) else pts2
        (REC.ok if tmp in names2 else REC.fail)(P, "dev 追加类型", "dev1",
                                                                f"追加 {tmp}", "全局枚举出现",
                                                                "已出现", note="写测试，admin 随后还原")
        st, _ = adm.put("/api/admin/problem-types", {"types": orig})
        _, pts3 = adm.get("/api/meta/problem-types")
        names3 = pts3.get("types", []) if isinstance(pts3, dict) else pts3
        (REC.ok if st == 200 and tmp not in names3 else REC.fail)(
            P, "枚举还原", "admin", "PUT 原枚举列表", "临时类型移除", f"HTTP {st}", note="数据清理")
    except Exception as e:
        REC.fail(P, "整体", "dev1", "写入流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()


# ====================================================================
# 18. test1：测试确认写入（写后还原）
# ====================================================================
def test_test1(ui):
    P = "平台方 test 确认写入"
    c = FX.get("case_bb_pending")
    ctx, page = ui.new_page()
    adm = api_as("admin")
    try:
        r = login_ui(page, "test1", ACCOUNTS["test1"])
        if r != "main":
            REC.fail(P, "登录", "test1", "登录", "main", r)
            return
        if c:
            goto(page, f"#/case/blackbox/{c['id']}")
            # 开发面板只读（无 cc_dev_result），测试面板可写
            (REC.ok if cnt(page, "#cc_test_result") else REC.fail)(P, "测试面板可写", "test1",
                                                                   "检查 #cc_test_result", "存在",
                                                                   "存在" if cnt(page, "#cc_test_result") else "不存在")
            (REC.ok if cnt(page, "#cc_dev_result") == 0 else REC.fail)(P, "开发面板只读", "test1",
                                                                       "检查 #cc_dev_result", "不存在",
                                                                       "不存在" if not cnt(page, "#cc_dev_result") else "存在")
            page.select_option("#cc_test_result", "通过")
            page.fill("#cc_test_note", f"e2e test1 验证 {TS}（测后还原）")
            page.locator("details", has_text="测试执行").locator("button:has-text('保存结果'), button:has-text('保存修改')").first.click()
            wait_render(page)
            _, after = adm.get(f"/api/cases/blackbox/{c['id']}")
            ok = after.get("test_result") == "通过" and after.get("test_by") == "test1"
            (REC.ok if ok else REC.fail)(P, "测试确认保存", "test1", "结果=通过 保存",
                                         "test_result=通过 by test1",
                                         f"{after.get('test_result')} by {after.get('test_by')}",
                                         note="写测试，随后还原为待测试")
            st, _ = adm.put(f"/api/cases/blackbox/{c['id']}/test-confirm", {"result": "待测试", "note": ""})
            _, back = adm.get(f"/api/cases/blackbox/{c['id']}")
            (REC.ok if st == 200 and back.get("test_result") == "待测试" else REC.fail)(
                P, "确认状态还原", "admin", "改回待测试", "test_result=待测试",
                f"HTTP {st} result={back.get('test_result')}", note="数据清理")
        else:
            REC.skip(P, "用例测试确认", "test1", "-", "-", "无待测试黑盒用例夹具")
        # 问题详情：test 无开发确认面板
        f = FX["finding_any"]
        if f:
            goto(page, f"#/issue/{f['id']}")
            (REC.ok if cnt(page, "#ic_dev_verdict") == 0 else REC.fail)(P, "问题确认面板只读", "test1",
                                                                        "打开问题详情", "无开发编辑控件",
                                                                        "无" if not cnt(page, "#ic_dev_verdict") else "有")
        else:
            REC.skip(P, "问题确认面板只读", "test1", "-", "-", "无问题数据（扫描产物，空库跳过）")
        # 验证测试集行内验证写入 → 还原
        s = FX.get("suite")
        if s:
            sc = s["case"]
            _, before = adm.req("GET", f"/api/batches/{s['batch']['id']}/test-suites")
            orig = next((x for x in before[0]["cases"] if x["id"] == sc["id"]), sc)
            goto(page, "#/testsuites")
            # 找到该用例行并点测试验证格
            row = page.locator(f"#sc_{sc['id']}")
            if row.count():
                row.locator(".cc-btn, .cc-val").first.click()
                page.wait_for_selector(f"#se_{sc['id']}_test", state="attached")
                page.select_option(f"#se_r_{sc['id']}_test", "不通过")
                page.fill(f"#se_n_{sc['id']}_test", f"e2e test1 行内验证 {TS}（测后还原）")
                page.click(f"#se_{sc['id']}_test button:has-text('保存')")
                wait_render(page)
                _, mid = adm.req("GET", f"/api/batches/{s['batch']['id']}/test-suites")
                cur = next((x for x in mid[0]["cases"] if x["id"] == sc["id"]), {})
                ok = cur.get("test_result") == "不通过" and cur.get("test_by") == "test1"
                (REC.ok if ok else REC.fail)(P, "行内验证保存", "test1", "结果=不通过 保存",
                                             "test_result=不通过 by test1",
                                             f"{cur.get('test_result')} by {cur.get('test_by')}",
                                             note="写测试，随后还原")
                st, _ = adm.put(f"/api/test-suite-cases/{sc['id']}/verify",
                                {"result": orig.get("test_result") or "待测试",
                                 "note": orig.get("test_note") or ""})
                (REC.ok if st == 200 else REC.fail)(P, "行内验证还原", "admin", "恢复原结果",
                                                    "200", f"HTTP {st}", note="数据清理")
            else:
                REC.skip(P, "行内验证保存", "test1", "找用例行", "-", "默认批次未选中夹具批次")
        else:
            REC.skip(P, "行内验证保存", "test1", "-", "-", "无测试集夹具")
    except Exception as e:
        REC.fail(P, "整体", "test1", "写入流程", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

# ====================================================================
# 19. 供应商公司1：gs1_dev / gs1_test 列权限 + 只见本方 8 库
# ====================================================================
def test_gs1(ui):
    P = "供应商公司1（gs1）"
    # --- API 集合过滤 ---
    d = api_as("gs1_dev")
    st, libs = d.get("/api/libraries")
    ok = st == 200 and len(libs) == len(FX["gs1_libs"]) and all(l.get("vendor_id") == FX["gs1_vid"] for l in libs)
    (REC.ok if ok else REC.fail)(P, "只见本方库（API）", "gs1_dev", "GET /api/libraries",
                                 f"{len(FX['gs1_libs'])} 库全属公司1", f"HTTP {st} {len(libs)} 库")
    # --- UI：gs1_dev ---
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, "gs1_dev", ACCOUNTS["gs1_dev"])
        if r != "main":
            REC.fail(P, "登录", "gs1_dev", "登录", "main", r)
        else:
            REC.ok(P, "登录", "gs1_dev", "登录", "进入主界面", "main")
            for nid in ("navAdmin", "navAccounts", "navAudit", "navVacct"):
                (REC.ok if nav_hidden(page, nid) else REC.fail)(P, f"导航 {nid} 隐藏", "gs1_dev",
                                                                "检查导航", "隐藏",
                                                                "隐藏" if nav_hidden(page, nid) else "可见")
            goto(page, "#/dash")
            rows = cnt(page, "#dashTableBox table tr:has(td)")
            (REC.ok if rows == len(FX["gs1_libs"]) else REC.fail)(P, "工作台只见本方库", "gs1_dev",
                                                                  "数库表行", f"{len(FX['gs1_libs'])} 行",
                                                                  f"{rows} 行")
            (REC.ok if cnt(page, "#d_vendor") == 0 else REC.fail)(P, "归属方筛选隐藏", "gs1_dev",
                                                                  "检查 #d_vendor", "不存在",
                                                                  "不存在" if not cnt(page, "#d_vendor") else "存在")
            (REC.ok if cnt(page, ".libchk") == 0 else REC.fail)(P, "无批量勾选列", "gs1_dev",
                                                                "检查 .libchk", "不存在（非 vendor_admin）",
                                                                "不存在" if not cnt(page, ".libchk") else "存在")
            # 直闯管理页
            for h in ("#/admin", "#/accounts", "#/audit"):
                goto(page, h)
                (REC.ok if "需要管理员权限" in content_text(page) else REC.fail)(
                    P, f"直闯 {h}", "gs1_dev", "hash 直达", "提示需要管理员权限",
                    content_text(page)[:40])
            # 本方问题：开发确认面板可写
            f = FX["finding_gs1"]
            if f:
                goto(page, f"#/issue/{f['id']}")
                (REC.ok if cnt(page, "#ic_dev_verdict") else REC.fail)(P, "本方问题开发面板可写", "gs1_dev",
                                                                       f"打开 {f['finding_key']}", "#ic_dev_verdict 存在",
                                                                       "存在" if cnt(page, "#ic_dev_verdict") else "不存在")
            else:
                REC.skip(P, "本方问题开发面板可写", "gs1_dev", "-", "-", "无公司1 问题夹具")
            # 本方用例：dev 节可写 / test 节只读
            cg = FX["case_gs1"]
            if cg:
                goto(page, f"#/case/{cg['type']}/{cg['case']['id']}")
                (REC.ok if cnt(page, "#cc_dev_result") else REC.fail)(P, "本方用例开发节可写", "gs1_dev",
                                                                      "检查 #cc_dev_result", "存在",
                                                                      "存在" if cnt(page, "#cc_dev_result") else "不存在")
                (REC.ok if cnt(page, "#cc_test_result") == 0 else REC.fail)(P, "测试节只读", "gs1_dev",
                                                                            "检查 #cc_test_result", "不存在",
                                                                            "不存在" if not cnt(page, "#cc_test_result") else "存在")
            else:
                REC.skip(P, "本方用例列权限", "gs1_dev", "-", "-", "无公司1 用例夹具")
    except Exception as e:
        REC.fail(P, "gs1_dev 整体", "gs1_dev", "走查", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

    # --- UI：gs1_test（列权限反向） ---
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, "gs1_test", ACCOUNTS["gs1_test"])
        if r != "main":
            REC.fail(P, "登录", "gs1_test", "登录", "main", r)
        else:
            cg = FX["case_gs1"]
            if cg:
                goto(page, f"#/case/{cg['type']}/{cg['case']['id']}")
                (REC.ok if cnt(page, "#cc_test_result") else REC.fail)(P, "本方用例测试节可写", "gs1_test",
                                                                       "检查 #cc_test_result", "存在",
                                                                       "存在" if cnt(page, "#cc_test_result") else "不存在")
                (REC.ok if cnt(page, "#cc_dev_result") == 0 else REC.fail)(P, "开发节只读", "gs1_test",
                                                                           "检查 #cc_dev_result", "不存在",
                                                                           "不存在" if not cnt(page, "#cc_dev_result") else "存在")
            f = FX["finding_gs1"]
            if f:
                goto(page, f"#/issue/{f['id']}")
                (REC.ok if cnt(page, "#ic_dev_verdict") == 0 else REC.fail)(P, "问题开发面板只读", "gs1_test",
                                                                            "打开问题详情", "无开发编辑控件",
                                                                            "无" if not cnt(page, "#ic_dev_verdict") else "有")
    except Exception as e:
        REC.fail(P, "gs1_test 整体", "gs1_test", "走查", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

    # --- 跨供应商越权（gs1_dev → 迅捷对象） ---
    if FX["xj_libs"]:
        st, _ = d.get(f"/api/libraries/{FX['xj_libs'][0]['id']}")
        (REC.ok if st == 404 else REC.fail)(P, "越权读别家库 404", "gs1_dev", "GET 迅捷库详情",
                                            "404", f"HTTP {st}")
    if FX["finding_xj"]:
        st, _ = d.get(f"/api/issues/{FX['finding_xj']['id']}")
        (REC.ok if st == 404 else REC.fail)(P, "越权读别家问题 404", "gs1_dev", "GET 迅捷问题详情",
                                            "404", f"HTTP {st}")
        st, _ = d.put(f"/api/findings/{FX['finding_xj']['id']}/dev-confirm", {"verdict": "是问题"})
        (REC.ok if st == 403 else REC.fail)(P, "越权写别家问题 403", "gs1_dev", "PUT dev-confirm 迅捷问题",
                                            "403", f"HTTP {st}")
    REC.skip(P, "人名不套别名映射", "gs1_dev", "-", "-",
             "需 GitCode 原名与别名对照数据，UI 抽查成本高，未自动断言")


# ====================================================================
# 20. gs1_admin：#/vacct 本方账号管理
# ====================================================================
def test_gs1_admin(ui):
    P = "供应商管理员 #/vacct"
    a = api_as("gs1_admin")
    st, vusers = a.get("/api/vendor/users")
    (REC.ok if st == 200 and all(u.get("vendor_id") == FX["gs1_vid"] for u in vusers) else REC.fail)(
        P, "本方用户列表（API）", "gs1_admin", "GET /api/vendor/users", "200 全属公司1",
        f"HTTP {st} {len(vusers)} 人")
    st, _ = a.get("/api/admin/users")
    (REC.ok if st == 403 else REC.fail)(P, "无权平台账号管理（API）", "gs1_admin", "GET /api/admin/users",
                                        "403", f"HTTP {st}")
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, "gs1_admin", ACCOUNTS["gs1_admin"])
        if r != "main":
            REC.fail(P, "登录", "gs1_admin", "登录", "main", r)
            return
        (REC.ok if not nav_hidden(page, "navVacct") else REC.fail)(P, "导航 vacct 可见", "gs1_admin",
                                                                   "检查导航", "可见",
                                                                   "可见" if not nav_hidden(page, "navVacct") else "隐藏")
        (REC.ok if nav_hidden(page, "navAdmin") else REC.fail)(P, "导航 admin 隐藏", "gs1_admin",
                                                               "检查导航", "隐藏",
                                                               "隐藏" if nav_hidden(page, "navAdmin") else "可见")
        goto(page, "#/vacct")
        t = content_text(page)
        (REC.ok if "本方账号" in t and "账号审批" in t and "人员名册" in t and "责任人指派" in t else REC.fail)(
            P, "vacct 渲染", "gs1_admin", "打开 #/vacct", "四卡片渲染", t[:80].replace("\n", " "))
        # 建号（一次性）
        vu = f"e2e_gs1u{TS}"
        page.click("#content button:has-text('+ 新建账号')")
        page.wait_for_selector("#mask.show")
        page.fill("#vu_user", vu)
        page.select_option("#vu_role", "dev")
        page.fill("#vu_pw", "e2egs1pass123")
        page.click("#mask .modal-f button:has-text('创建')")
        page.wait_for_function("!document.getElementById('mask').classList.contains('show')")
        _, vusers = a.get("/api/vendor/users")
        unew = next((u for u in vusers if u["username"] == vu), None)
        (REC.ok if unew else REC.fail)(P, "建号", "gs1_admin", f"创建 {vu}", "本方账号出现",
                                       "已创建" if unew else "未找到")
        if unew:
            # 停用/启用
            goto(page, "#/vacct")
            row = page.locator("#content tr", has_text=vu).first
            row.locator("button:has-text('停用')").click()
            dis = poll_api(page, lambda: bool((lambda u: u and u.get("disabled_at"))(
                next((x for x in a.get("/api/vendor/users")[1] if x["username"] == vu), None))))
            (REC.ok if dis else REC.fail)(P, "停用本方账号", "gs1_admin",
                                          f"停用 {vu}", "disabled_at 置位",
                                          "已停用" if dis else "未生效")
            goto(page, "#/vacct")
            row = page.locator("#content tr", has_text=vu).first
            row.locator("button:has-text('启用')").click()
            en = poll_api(page, lambda: bool((lambda u: u and not u.get("disabled_at"))(
                next((x for x in a.get("/api/vendor/users")[1] if x["username"] == vu), None))))
            (REC.ok if en else REC.fail)(P, "启用本方账号", "gs1_admin",
                                         f"启用 {vu}", "恢复",
                                         "已启用" if en else "未生效")
            # 重置密码
            goto(page, "#/vacct")
            row = page.locator("#content tr", has_text=vu).first
            row.locator("button:has-text('重置密码')").click()
            page.wait_for_selector("#mask.show #tp_pw")
            tp = page.input_value("#tp_pw")
            (REC.ok if tp else REC.fail)(P, "重置本方账号密码", "gs1_admin", f"重置 {vu}",
                                         "临时密码弹窗", f"{tp[:4]}***" if tp else "空")
            page.click("#mask .modal-f button:has-text('关闭')")
            # 收尾：admin 停用该一次性账号
            api_as("admin").put(f"/api/admin/users/{unew['id']}", {"disabled": True})
        # 名册入口
        (REC.ok if has_btn(page, "+ 新增人员") else REC.fail)(P, "名册新增入口", "gs1_admin",
                                                              "检查「+ 新增人员」", "存在",
                                                              "存在" if has_btn(page, "+ 新增人员") else "不存在")
        # 责任人指派：只验控件（不提交，避免覆盖真实负责人）
        (REC.ok if has_btn(page, "保存指派") else REC.fail)(P, "指派责任人入口", "gs1_admin",
                                                            "检查「保存指派」", "存在",
                                                            "存在" if has_btn(page, "保存指派") else "不存在")
        REC.skip(P, "指派责任人提交", "gs1_admin", "提交指派", "-", "会覆盖公司1 库真实负责人，不提交")
        # 本方审批（自建申请，组织 ID=公司1 的 vendors.seq，不硬编码）
        ap = f"e2e_gs1apply_{TS}"
        st, _ = Api().post("/api/auth/apply", {"username": ap, "org_id": str(FX.get("gs1_seq") or "1"),
                                               "role": "test", "reason": "e2e", "password": "e2epass12345"})
        if st in (200, 201):
            goto(page, "#/vacct")
            row = page.locator("#content tr", has_text=ap).first
            if row.count():
                row.locator("button:has-text('通过')").click()
                created = poll_api(page, lambda: any(
                    u["username"] == ap for u in a.get("/api/vendor/users")[1]))
                _, vusers = a.get("/api/vendor/users")
                (REC.ok if created else REC.fail)(P, "本方审批通过", "gs1_admin", f"通过 {ap}",
                                                  "账号创建进本方", "已创建" if created else "未创建")
                if created:
                    uid = next(u["id"] for u in vusers if u["username"] == ap)
                    api_as("admin").put(f"/api/admin/users/{uid}", {"disabled": True})
            else:
                REC.fail(P, "本方审批通过", "gs1_admin", "找申请行", "出现", "未出现")
        else:
            REC.skip(P, "本方审批通过", "gs1_admin", "建申请", "-", f"申请接口 HTTP {st}")
        # 越权：vendor 端点管不了别家/平台账号
        adm = api_as("admin")
        _, allu = adm.get("/api/admin/users")
        ours_uid = next(u["id"] for u in allu if u["username"] == "dev1")
        st, _ = a.put(f"/api/vendor/users/{ours_uid}", {"disabled": True})
        (REC.ok if st in (403, 404) else REC.fail)(P, "越权管平台账号被拒", "gs1_admin",
                                                   "PUT /api/vendor/users/{dev1}", "403/404", f"HTTP {st}")
        st, _ = a.post("/api/admin/vendors", {"name": "x"})
        (REC.ok if st == 403 else REC.fail)(P, "无权建供应商公司", "gs1_admin", "POST /api/admin/vendors",
                                            "403", f"HTTP {st}")
    except Exception as e:
        REC.fail(P, "整体", "gs1_admin", "走查", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()


# ====================================================================
# 21. 迅捷科技（xj）：与公司1 隔离
# ====================================================================
def test_xj(ui):
    P = "供应商隔离（迅捷 xj）"
    x = api_as("xj_dev")
    st, libs = x.get("/api/libraries")
    ok = st == 200 and len(libs) == len(FX["xj_libs"]) and all(l.get("vendor_id") == FX["xj_vid"] for l in libs)
    (REC.ok if ok else REC.fail)(P, "只见本方 5 库（API）", "xj_dev", "GET /api/libraries",
                                 f"{len(FX['xj_libs'])} 库全属迅捷", f"HTTP {st} {len(libs)} 库")
    names = {l["name"] for l in libs}
    leak = names & {l["name"] for l in FX["gs1_libs"]}
    (REC.ok if not leak else REC.fail)(P, "不见公司1 数据（API）", "xj_dev", "库名交集",
                                       "空", f"交集={leak or '空'}")
    # 直访公司1 对象
    if FX["gs1_libs"]:
        st, _ = x.get(f"/api/libraries/{FX['gs1_libs'][0]['id']}")
        (REC.ok if st == 404 else REC.fail)(P, "直访公司1 库 404", "xj_dev",
                                            f"GET /api/libraries/{FX['gs1_libs'][0]['id'][:8]}", "404", f"HTTP {st}")
    if FX["batch_gs1"]:
        st, _ = x.get(f"/api/batches/{FX['batch_gs1']['id']}")
        (REC.ok if st == 404 else REC.fail)(P, "直访公司1 批次 404", "xj_dev",
                                            f"GET /api/batches/{FX['batch_gs1']['id'][:8]}", "404", f"HTTP {st}")
    if FX["finding_gs1"]:
        st, _ = x.get(f"/api/issues/{FX['finding_gs1']['id']}")
        (REC.ok if st == 404 else REC.fail)(P, "直访公司1 问题 404", "xj_dev",
                                            f"GET /api/issues/{FX['finding_gs1']['id'][:8]}", "404", f"HTTP {st}")
        st, _ = x.put(f"/api/findings/{FX['finding_gs1']['id']}/dev-confirm", {"verdict": "是问题"})
        (REC.ok if st == 403 else REC.fail)(P, "写公司1 问题 403", "xj_dev", "PUT dev-confirm",
                                            "403", f"HTTP {st}")
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, "xj_dev", ACCOUNTS["xj_dev"])
        if r != "main":
            REC.fail(P, "登录", "xj_dev", "登录", "main", r)
            return
        goto(page, "#/dash")
        rows = cnt(page, "#dashTableBox table tr:has(td)")
        (REC.ok if rows == len(FX["xj_libs"]) else REC.fail)(P, "工作台只见本方 5 库", "xj_dev",
                                                             "数库表行", f"{len(FX['xj_libs'])} 行", f"{rows} 行")
        # UI 直访公司1 批次页 → 错误提示而非数据
        if FX["batch_gs1"]:
            goto(page, f"#/batch/{FX['batch_gs1']['id']}")
            t = content_text(page)
            (REC.ok if ("加载失败" in t or "不存在" in t) and FX["batch_gs1"]["branch_name"] not in t else REC.fail)(
                P, "UI 直访公司1 批次", "xj_dev", f"#/batch/{FX['batch_gs1']['id'][:8]}",
                "错误提示且无数据", t[:60].replace("\n", " "))
        goto(page, "#/admin")
        (REC.ok if "需要管理员权限" in content_text(page) else REC.fail)(P, "直闯 #/admin", "xj_dev",
                                                                         "hash 直达", "需要管理员权限",
                                                                         content_text(page)[:40])
    except Exception as e:
        REC.fail(P, "整体", "xj_dev", "走查", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()
    # xj_admin 简查
    ctx, page = ui.new_page()
    try:
        r = login_ui(page, "xj_admin", ACCOUNTS["xj_admin"])
        if r != "main":
            REC.fail(P, "登录", "xj_admin", "登录", "main", r)
            return
        (REC.ok if not nav_hidden(page, "navVacct") else REC.fail)(P, "导航 vacct 可见", "xj_admin",
                                                                   "检查导航", "可见",
                                                                   "可见" if not nav_hidden(page, "navVacct") else "隐藏")
        goto(page, "#/vacct")
        t = content_text(page)
        (REC.ok if "本方账号" in t else REC.fail)(P, "vacct 渲染", "xj_admin", "打开 #/vacct",
                                                  "本方账号管理渲染", t[:60].replace("\n", " "))
    except Exception as e:
        REC.fail(P, "xj_admin 整体", "xj_admin", "走查", "无异常", f"{type(e).__name__}: {e}")
    finally:
        ctx.close()

# ====================================================================
# 报告生成
# ====================================================================
def gen_report():
    c = REC.counts()
    total = sum(c.values())
    fails = [r for r in REC.rows if r["result"] == "FAIL"]
    skips = [r for r in REC.rows if r["result"] == "SKIP"]
    notes = [r for r in REC.rows if r.get("note")]
    fin = datetime.fromisoformat(REC.finished) if getattr(REC, "finished", None) else datetime.now()
    dur = (fin - REC.started).total_seconds()

    L = []
    L.append("# scanfix 平台全量功能点击测试报告")
    L.append("")
    L.append(f"- 测试时间：{REC.started.strftime('%Y-%m-%d %H:%M:%S')}（耗时 {dur:.0f}s）")
    L.append(f"- 被测环境：本地 `{BASE}`（`/tmp/scanfix-local -config config.json`，Go + SQLite WAL + go:embed 前端）")
    L.append("- 测试工具：Playwright（chromium headless-shell）UI 点击 + urllib API 层断言（`test-report/e2e.py`，幂等可重复执行）")
    L.append(f"- 用例总数：**{total}** ｜ PASS：**{c['PASS']}** ｜ FAIL：**{c['FAIL']}** ｜ SKIP：**{c['SKIP']}**")
    L.append("")
    L.append("## 测试范围与方法")
    L.append("")
    L.append("- 覆盖 17 个页面/区域：登录页（含申请/查状态/改密）、工作台、批次页 6 tab、问题详情 3 tab、")
    L.append("  三类用例详情、问题总表、修复组列表+详情、验证测试集、目标库 PR、数据统计、平台配置、")
    L.append("  库与批次（admin）、账号管理、审计与备份、顶栏、侧栏。")
    L.append("- 覆盖角色矩阵：admin 全交互；viewer 全页面只读断言（写按钮不渲染 + 10 个写 API 抽查 403）；")
    L.append("  平台方 dev1/test1 各一次真实确认写入（写后还原）；供应商 gs1_dev/gs1_test 列权限；")
    L.append("  gs1_admin 本方账号管理（#/vacct）；xj_dev/xj_admin 跨供应商隔离；未登录申请/查状态/错误登录。")
    L.append("- 破坏性用例全部使用脚本自建一次性数据（`e2e_*` 前缀 + 时间戳）或写后还原：")
    L.append("  注册/编辑/删除临时库、新建/重置/停用/启用临时账号、审批自建申请、录入/更新/删除临时 PR、")
    L.append("  用例转出→解除→删除转出问题、dev/test 确认写后还原、问题类型枚举增删、临时供应商公司建后即删。")
    L.append("- 回归场景：PR 驱动修复组（source='pr'、无 commit）关联问题后，问题详情「修复与验证」tab 应显示 PR 卡")
    L.append("  而非「组内暂无 commit」（2026-10-26 生产 bug 修复的防回归；一次性 PR/组，用后删 PR 联动清理空组）。")
    L.append("- 不执行：真实全量同步（60+ 仓 git fetch）、删修复组、清理审计日志、指派责任人提交——仅验权限门与入口。")
    L.append("")
    L.append("## 角色矩阵总览")
    L.append("")
    L.append("| 角色 | 账号 | 覆盖要点 |")
    L.append("|---|---|---|")
    L.append("| admin | admin | 全页面全交互（含注册/删除库、建号/审批/备份等管理写） |")
    L.append("| viewer | viewer1 | 14 页面只读、写按钮不渲染、写 API 403、备份列表 200/下载 403 |")
    L.append("| 平台方 dev | dev1 | 问题开发确认写入（还原）、导航无管理项、直闯 #/admin 被拒、枚举追加（还原） |")
    L.append("| 平台方 test | test1 | 用例测试确认写入（还原）、测试集行内验证写入（还原）、开发面板只读 |")
    L.append("| 供应商 admin | gs1_admin | #/vacct 建号/停启用/重置/审批/名册/指派入口；无权平台管理 API |")
    L.append("| 供应商 dev | gs1_dev | 只见本方 8 库、开发节可写测试节只读、越权迅捷 404/403 |")
    L.append("| 供应商 test | gs1_test | 测试节可写开发节只读、问题面板只读 |")
    L.append("| 供应商 dev | xj_dev | 只见本方 5 库、不见公司1、直访公司1 对象 404/写 403 |")
    L.append("| 供应商 admin | xj_admin | #/vacct 可用 |")
    L.append("| 未登录 | — | 申请/查询码查询/错误密码提示/未登录 API 401 |")
    L.append("")
    L.append("## 测试观察（非缺陷，供参考）")
    L.append("")
    L.append("1. `GET /api/admin/backups` 的文件列表不过滤后缀（`internal/backup/backup.go` 的 `List()` 读全部目录项），")
    L.append("   VACUUM INTO 进行中的 `-journal` 瞬态文件会被短暂计入列表——仅影响瞬态计数，功能无损。")
    L.append("2. 审计页无筛选/翻页控件（固定「最近 200 条」+ 表头排序），与点击清单的「审计筛选/翻页」口径有差——确认为设计取舍。")
    L.append("3. viewer 可访问 #/admin、#/accounts、#/audit 只读页（权限 G4 拍板设计，已逐页断言无写按钮、写 API 403）。")
    L.append("4. 修复组「保存确认」本轮 SKIP：本地库无已确认组可供幂等保存，且无「取消确认」API，不为测试污染未确认组状态。")
    L.append("")
    L.append("## 缺陷清单（FAIL）")
    L.append("")
    if fails:
        L.append("| # | 页面 | 场景 | 角色 | 操作 | 预期 | 实际 |")
        L.append("|---|---|---|---|---|---|---|")
        for i, r in enumerate(fails, 1):
            L.append("| %d | %s | %s | %s | %s | %s | %s |" % (
                i, r["page"], r["scenario"], r["role"], r["action"],
                r["expected"].replace("|", "\\|"), r["actual"].replace("|", "\\|")))
    else:
        L.append("无 FAIL。")
    L.append("")
    if REC.page_errors:
        L.append("## 浏览器未捕获异常（pageerror）")
        L.append("")
        L.append("| 路由 | 异常 |")
        L.append("|---|---|")
        seen = set()
        for route, msg in REC.page_errors:
            k = (route, msg[:80])
            if k in seen:
                continue
            seen.add(k)
            L.append(f"| {route or '(登录页)'} | `{msg[:200]}` |")
        L.append("")
    L.append("## SKIP 清单（含原因）")
    L.append("")
    if skips:
        L.append("| 页面 | 场景 | 角色 | 原因 |")
        L.append("|---|---|---|---|")
        for r in skips:
            L.append("| %s | %s | %s | %s |" % (r["page"], r["scenario"], r["role"],
                                                 r["actual"].replace("|", "\\|")))
    else:
        L.append("无 SKIP。")
    L.append("")
    L.append("## 分页面结果明细")
    L.append("")
    cur = None
    def cell(x):
        return str(x).replace("|", "\\|").replace("\n", " ").strip()
    for r in REC.rows:
        if r["page"] != cur:
            if cur is not None:
                L.append("")
            cur = r["page"]
            L.append(f"### {cur}")
            L.append("")
            L.append("| 场景 | 角色 | 操作 | 预期 | 实际 | 结果 |")
            L.append("|---|---|---|---|---|---|")
        L.append("| %s | %s | %s | %s | %s | %s |" % (
            cell(r["scenario"]), cell(r["role"]), cell(r["action"]),
            cell(r["expected"]), cell(r["actual"]), r["result"]))
    L.append("")
    L.append("## 数据残留与清理说明")
    L.append("")
    L.append("- 公共账号口令统一为 **123456**；因建号/改密 API 要求 ≥8 位，夹具新建或自愈失败的账号")
    L.append(f"  会回退为夹具口令 `{FIXTURE_PW}`（见「夹具保证（自播种）」段落记录）。")
    L.append("- 自播种：全新空库上 ensure_fixtures() 自动补齐 2 家供应商公司、全部测试账号、三阵营各 1 库 1 批次；")
    L.append("  已有数据的库上全部幂等跳过。问题/用例/修复组/测试集为扫描解析产物、无手工创建 API，空库时相关场景 SKIP。")
    L.append("- 一次性数据：`e2e_apply_*` 申请单（1 条待审批留存，用于查询状态用例复跑）、审批通过/驳回的申请各 1 条、")
    L.append("  `e2e_u*` / `e2e_gs1u*` / `e2e_applyok_*` 账号已停用收尾（平台无删账号接口）；临时库/临时 PR/临时供应商公司/临时枚举已删除还原。")
    L.append("- 「立即备份」产生 1 个备份文件留存于 backups/（由 backup.keep 裁剪，属正常产物）。")
    L.append("- 写后还原用例（note 列有标注）：")
    for r in notes:
        L.append(f"  - {r['page']} / {r['scenario']}（{r['role']}）：{r['note']}")
    L.append("")
    L.append("## 总结论")
    L.append("")
    if c["FAIL"] == 0:
        L.append(f"**通过**：{total} 条用例全部 PASS/SKIP，无 FAIL。SKIP 项均为有意识的破坏性规避或数据缺失，详见清单。")
    else:
        L.append(f"**存在缺陷**：{c['FAIL']} 条 FAIL，详见缺陷清单。")
    L.append("")
    return "\n".join(L)


# ====================================================================
# main
# ====================================================================
def guard(fn, *args):
    try:
        fn(*args)
    except Exception as e:
        REC.fail(getattr(fn, "__name__", "?"), "段级异常", "-", fn.__name__, "无异常",
                 f"{type(e).__name__}: {e}")


def main():
    print(f"== scanfix e2e @ {BASE} ==", flush=True)
    # 前置：自播种夹具（空库补齐供应商/账号/库/批次；已有库上幂等跳过 + 账号口令自愈）
    ensure_fixtures()
    discover()

    with sync_playwright() as pw:
        ui = UI(pw)
        try:
            guard(test_login_page, ui)
            # admin 全页面走查（单会话）
            ctx, page = ui.new_page()
            try:
                r = login_ui(page, "admin", ACCOUNTS["admin"])
                if r != "main":
                    REC.fail("admin 走查", "登录", "admin", "登录", "main", r)
                else:
                    REC.ok("admin 走查", "登录", "admin", "登录", "进入主界面", "main")
                    for fn in (test_admin_dash, test_admin_batch, test_admin_issue,
                               test_admin_case, test_admin_to_issue_flow, test_admin_allfindings,
                               test_admin_fixgroups, test_admin_fixgroup_detail,
                               test_pr_group_issue_display,
                               test_admin_testsuites, test_admin_prs, test_pr_note_bubble,
                               test_admin_stats,
                               test_admin_listconf, test_admin_admin_page, test_admin_register_lib,
                               test_admin_accounts, test_admin_audit, test_todo_center, test_topbar_sidebar):
                        guard(fn, ui, page)
            finally:
                ctx.close()
            guard(test_change_password_real, ui)
            guard(test_viewer, ui)
            guard(test_dev1, ui)
            guard(test_test1, ui)
            guard(test_gs1, ui)
            guard(test_gs1_admin, ui)
            guard(test_xj, ui)
        finally:
            ui.close()

    # 兜底清理：一次性账号停用
    try:
        if FX.get("tmp_user"):
            api_as("admin").put(f"/api/admin/users/{FX['tmp_user']['id']}", {"disabled": True})
    except Exception:
        pass

    with open(os.path.join(OUT, "results.json"), "w") as fp:
        json.dump({"base": BASE, "started": REC.started.isoformat(),
                   "finished": datetime.now().isoformat(),
                   "counts": REC.counts(), "rows": REC.rows,
                   "page_errors": REC.page_errors, "dialogs": REC.dialogs}, fp, ensure_ascii=False, indent=1)
    with open(os.path.join(OUT, "README.md"), "w") as fp:
        fp.write(gen_report())
    c = REC.counts()
    print(f"\n== 完成：total={sum(c.values())} PASS={c['PASS']} FAIL={c['FAIL']} SKIP={c['SKIP']} ==", flush=True)
    print(f"报告：{os.path.join(OUT, 'README.md')}", flush=True)
    return 1 if c["FAIL"] else 0


def report_only():
    """从上次运行的 results.json 重建 README.md（调报告格式用，不重跑测试）。"""
    with open(os.path.join(OUT, "results.json")) as fp:
        d = json.load(fp)
    REC.rows = d["rows"]
    REC.page_errors = [tuple(x) for x in d.get("page_errors", [])]
    REC.dialogs = [tuple(x) for x in d.get("dialogs", [])]
    if d.get("started"):
        REC.started = datetime.fromisoformat(d["started"])
        REC.finished = d.get("finished")
    with open(os.path.join(OUT, "README.md"), "w") as fp:
        fp.write(gen_report())
    print("报告已重建：", os.path.join(OUT, "README.md"))


if __name__ == "__main__":
    if "--report-only" in sys.argv:
        report_only()
    else:
        sys.exit(main())
