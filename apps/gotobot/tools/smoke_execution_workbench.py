#!/usr/bin/env python3
"""Validate task workbench interactions in Edge/Chromium with local fixtures."""
import argparse
import os
from pathlib import Path
import subprocess
from threading import Thread
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright

from smoke_delivery_platform_ui import (
    EDGE, WEB, HtmlHandler, ThreadingHTTPServer, fixture, fulfill, make_html, mock_api,
)


START = "2026-11-26T12:03:00Z"
END = "2026-11-26T12:03:14Z"
SOURCE = "Demo日本語_Example" * 10


def workbench_fixture(state):
    task = state["tasks"][1]
    task.update({
        "kind": "get", "retry_count": 1,
        "source": {"site": "x", "account": "mock-source", "content_id": SOURCE},
        "started_at": START, "finished_at": END, "last_execution_tool": "rclone",
        "execution_steps": [
            {"retry": 0, "phase": "download", "tool": "yt-dlp", "result": "success",
             "started_at": START, "ended_at": END, "exit_code": 0, "command": "yt-dlp [hidden]"},
            {"retry": 1, "phase": "delivery", "tool": "rclone", "platform": "openlist",
             "target_id": "openlist:ol-test", "target_attempt": 2, "result": "exit",
             "started_at": START, "ended_at": END, "exit_code": 23, "command": "rclone [hidden]",
             "stderr": "HTTP 403 " + "长诊断示例" * 150},
        ],
    })
    task["deliveries"].extend([
        {"target_id": "verified", "display_name": "模拟已核验目标", "platform": "bilibili",
         "status": "done", "receipt_confirmed": True, "external_id": "mock-reference"},
        {"target_id": "archival", "display_name": "模拟历史目标", "platform": "telegram",
         "status": "done", "receipt_confirmed": False},
    ])
    state["tasks"][0].update({"source": {"site": "x", "account": "mock-queued"}, "queue_state": "enqueued"})
    state["tasks"].extend([
        {"id": "task-tiktok-history", "status": "done", "entry": "legacy-tiktok-sqlite",
         "source": {"site": "tiktok", "account": "legacy-demo"}, "created_at": START, "updated_at": START,
         "deliveries": [{"external_id": "BV1234567890", "status": "done", "platform": "bilibili"}]},
        {"id": "task-running", "status": "downloading", "source": {"site": "youtube"}, "started_at": START,
         "created_at": START, "updated_at": START},
        {"id": "task-retryable", "status": "failed", "source": {"site": "instagram", "account": "mock-retry"},
         "retryable": True, "created_at": START, "updated_at": START, "retry_count": 0},
        {"id": "task-unknown", "status": "unobserved", "source": {"site": "streamlink"}, "created_at": START, "updated_at": START},
    ])


def route_fixture(route, request, state, base):
    if not request.url.startswith(base + "/"):
        return route.abort()
    parsed = urlsplit(request.url)
    query = {key: vals[0] for key, vals in parse_qs(parsed.query).items()}
    if parsed.path == "/api/overview":
        return fulfill(route, {
            "tasks": {"pending": 1, "failed": 2, "downloading": 1},
            "queue": {"enqueued": 1, "running": 1}, "task_summary": {"today_done": 0}, "generated_at": END,
        })
    if parsed.path in ("/api/accounts/failures", "/api/accounts/targets", "/api/accounts/rooms"):
        return fulfill(route, [])
    if parsed.path == "/api/tasks":
        data = []
        for task in state["tasks"]:
            source = " ".join(task.get("source", {}).values())
            if query.get("q", "").lower() not in (task["id"] + " " + source).lower():
                continue
            if query.get("source", "").lower() not in source.lower():
                continue
            if any(query.get(key) and query[key] != task.get(key) for key in ("status", "queue_state")):
                continue
            if query.get("failed_only") == "true" and task["status"] != "failed":
                continue
            if query.get("running_only") == "true" and task["status"] not in ("downloading", "uploading"):
                continue
            data.append({key: val for key, val in task.items() if key != "execution_steps"})
        if query.get("order") == "oldest":
            data.sort(key=lambda task: task["created_at"])
        return fulfill(route, data)
    if parsed.path == "/api/tasks/task-retryable/retry" and request.method == "POST":
        task = next(task for task in state["tasks"] if task["id"] == "task-retryable")
        task.update({"retryable": False, "status": "pending", "queue_state": "enqueued", "retry_count": task["retry_count"] + 1})
        return fulfill(route, task, status=202)
    if parsed.path.startswith("/api/"):
        return mock_api(route, state)
    return route.continue_()


def screenshot(page, directory, name):
    if directory is None:
        return
    page.evaluate("""() => {
        const label = document.createElement('div');
        label.id = 'offline-screenshot-label';
        label.textContent = '离线模拟数据 · Edge 浏览器';
        Object.assign(label.style, {position:'absolute', top:'58px', right:'8px', zIndex:1000,
            background:'#EFEDE6', color:'#191817', border:'1px solid #E2DDD1',
            borderRadius:'5px', padding:'3px 8px', fontSize:'11px', pointerEvents:'none'});
        document.body.append(label);
    }""")
    page.screenshot(path=str(directory / (name + ".png")), full_page=True)
    page.locator("#offline-screenshot-label").evaluate("(node) => node.remove()")


def assert_no_overflow(page):
    overflow = page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
    if overflow > 1:
        offenders = page.evaluate("""() => Array.from(document.querySelectorAll('*')).filter(n => n.getBoundingClientRect().right > innerWidth + 1).slice(0, 15).map(n => [n.nodeName, n.className, Math.round(n.getBoundingClientRect().right)])""")
        raise AssertionError(f"horizontal overflow: {overflow}px, {offenders}")


def check_workbench(page, base, directory, width, state):
    page.goto(base)
    expect(page.get_by_role("heading", name="运行工作台")).to_be_visible()
    expect(page.get_by_text("任务账本可读")).to_be_visible()
    expect(page.get_by_role("link", name="已排队 1")).to_be_visible()
    assert_no_overflow(page)
    screenshot(page, directory, f"after-overview-{width}")

    attention = page.locator(".workbench-feed").get_by_role("heading", name="需要处理").locator("xpath=../..")
    page.locator('.attention-list a[href="/tasks?id=task-openlist-1"]').click()
    expect(page.get_by_role("heading", name="任务详情")).to_be_visible()
    failed = page.locator(".execution-step.step-failed")
    expect(failed).to_have_attribute("open", "")
    expect(failed.get_by_text("退出码 23", exact=False)).to_be_visible()
    expect(page.get_by_text("已核验回执", exact=False)).to_have_count(1)
    expect(page.get_by_text("暂无可核验回执", exact=False)).to_have_count(2)
    expect(page.get_by_role("button", name="安全对账")).to_be_visible()
    expect(page.locator(".task-row").filter(has_text="task-openlist-1").get_by_role("button", name="释放媒体")).to_have_count(0)
    expect(page.locator(".execution-attempt")).to_have_count(2)
    assert_no_overflow(page)
    screenshot(page, directory, f"after-detail-{width}")
    # A failed read keeps the selected task and its last known evidence visible.
    detail_url = "**/api/tasks/task-openlist-1"
    page.route(detail_url, lambda route: route.fulfill(status=503, body="offline"))
    page.get_by_role("button", name="刷新详情").click()
    expect(page.get_by_text("详情更新中断", exact=False)).to_be_visible()
    expect(failed).to_be_visible()
    expect(page.get_by_role("button", name="安全对账")).to_be_disabled()
    page.unroute(detail_url)
    page.get_by_role("button", name="重新加载详情").click()
    expect(page.get_by_role("button", name="安全对账")).to_be_enabled()
    list_url = "**/api/tasks?*"
    page.route(list_url, lambda route: route.fulfill(status=503, body="offline"))
    page.get_by_role("button", name="刷新列表").click()
    expect(page.get_by_text("当前显示上次读取的列表", exact=False)).to_be_visible()
    expect(failed).to_be_visible()
    expect(page.get_by_role("button", name="安全对账")).to_be_disabled()
    page.unroute(list_url)
    page.get_by_role("button", name="刷新列表").click()
    expect(page.get_by_text("当前显示上次读取的列表", exact=False)).to_be_hidden()
    metadata = page.get_by_text("任务信息与媒体清理", exact=True)
    metadata.click()
    assert_no_overflow(page)
    metadata.click()

    failed.locator("summary").click()
    expect(failed).not_to_have_attribute("open", "")
    search_logs = page.get_by_role("searchbox", name="搜索执行记录")
    search_logs.fill("403")
    expect(page.locator(".execution-step:visible")).to_have_count(1)
    search_logs.fill("nothing")
    expect(page.get_by_text("没有匹配的执行步骤。")).to_be_visible()
    page.get_by_role("button", name="关闭详情").click()
    expect(page.get_by_role("heading", name="任务详情")).not_to_be_visible()
    screenshot(page, directory, f"after-list-{width}")

    page.get_by_role("searchbox", name="任务搜索").fill("mock-source")
    page.get_by_role("searchbox", name="来源").fill("x")
    page.get_by_role("combobox", name="状态").select_option("failed")
    page.get_by_role("combobox", name="排序").select_option("oldest")
    with page.expect_request(lambda request: "/api/tasks?" in request.url and "order=oldest" in request.url):
        page.get_by_role("button", name="应用筛选").click()
    expect(page.locator(".task-row")).to_have_count(1)
    page.locator(".task-row .run-name").press("Enter")
    expect(page.get_by_role("heading", name="任务详情")).to_be_visible()
    page.get_by_role("button", name="关闭详情").click()
    expect(page.get_by_role("searchbox", name="任务搜索")).to_have_value("mock-source")
    expect(page.locator(".task-row .run-name")).to_be_focused()

    page.get_by_role("searchbox", name="任务搜索").fill("nonexistent")
    page.get_by_role("button", name="应用筛选").click()
    expect(page.get_by_text("没有匹配任务")).to_be_visible()
    page.goto(base + "/tasks?id=task-unknown")
    expect(page.get_by_text("该任务暂无命令记录", exact=False)).to_be_visible()
    expect(page.get_by_text("未知阶段")).to_be_visible()
    expect(page.get_by_text("媒体下载", exact=True)).to_be_visible()
    page.get_by_role("button", name="关闭详情").click()
    with page.expect_request(lambda request: "/api/tasks?" in request.url and "source=tiktok" in request.url and "limit=500" in request.url):
        page.get_by_role("link", name="TikTok 投递").click()
    expect(page.locator(".task-row")).to_have_count(1)
    history = page.locator(".task-row").filter(has_text="task-tiktok-history")
    expect(history.locator(".run-status")).to_have_text("历史投递")
    history.locator(".run-name").click()
    expect(page.get_by_text("旧库投稿编号：BV1234567890")).to_be_visible()
    expect(page.get_by_role("link", name="打开 B 站投稿")).to_have_attribute("href", "https://www.bilibili.com/video/BV1234567890")

    page.goto(base + "/tasks?id=task-retryable")
    row = page.locator(".task-row").filter(has_text="task-retryable")
    detail = page.locator(".task-detail-panel")
    retry_url = "**/api/tasks/task-retryable/retry"
    page.route(retry_url, lambda route: route.abort())
    detail.get_by_role("button", name="重试").click()
    expect(page.get_by_text("重试请求未获确认", exact=False)).to_be_visible()
    expect(row.get_by_role("button", name="重试")).to_be_disabled()
    page.route(list_url, lambda route: route.fulfill(status=503, body="offline"))
    page.get_by_role("button", name="刷新列表").click()
    expect(page.get_by_text("当前显示上次读取的列表", exact=False)).to_be_visible()
    expect(detail.get_by_role("button", name="请刷新核对")).to_be_disabled()
    page.unroute(list_url)
    page.get_by_role("button", name="刷新列表").click()
    expect(detail.get_by_text("重试后的状态仍待核对", exact=False)).to_be_visible()
    expect(row.get_by_role("button", name="重试")).to_be_disabled()
    expect(detail.get_by_role("button", name="重试")).to_be_disabled()

    # Observing a later attempt permits an operator to retry that new failure.
    page.unroute(retry_url)
    retryable = next(task for task in state["tasks"] if task["id"] == "task-retryable")
    retryable["retry_count"] = 1
    page.get_by_role("button", name="刷新列表").click()
    detail.get_by_role("button", name="重试").click()
    expect(page.get_by_text("已重新入队：task-retryable")).to_be_visible()
    expect(row.get_by_text("已排队", exact=True)).to_be_visible()
    assert_no_overflow(page)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--screenshots", type=Path)
    parser.add_argument("--baseline", help="Git ref for before screenshots, e.g. HEAD")
    args = parser.parse_args()
    if args.screenshots:
        args.screenshots.mkdir(parents=True, exist_ok=True)
    current_html = make_html()
    previous_html = None
    if args.baseline:
        previous_html = current_html
        for name in ("dashboard.js", "dashboard.css"):
            path = "apps/gotobot/internal/server/ops/web/" + name
            asset = subprocess.check_output(["git", "show", f"{args.baseline}:{path}"], cwd=WEB)
            previous_html = previous_html.replace((WEB / name).read_text(encoding="utf-8").encode(), asset, 1)

    server = ThreadingHTTPServer(("127.0.0.1", 0), HtmlHandler)
    server_thread = Thread(target=server.serve_forever, daemon=True)
    server_thread.start()
    base = f"http://127.0.0.1:{server.server_port}"
    executable = os.environ.get("TGBOT_BROWSER_EXECUTABLE") or (str(EDGE) if EDGE.is_file() else None)
    try:
        with sync_playwright() as playwright:
            browser = playwright.chromium.launch(headless=True, executable_path=executable)
            for width in (1440, 390):
                state = fixture()
                workbench_fixture(state)
                with browser.new_context(viewport={"width": width, "height": 900}, service_workers="block") as context:
                    page = context.new_page()
                    errors = []
                    page.on("pageerror", lambda error: errors.append(str(error)))
                    page.route("**/*", lambda route, request: route_fixture(route, request, state, base))
                    if previous_html:
                        HtmlHandler.html = previous_html
                        page.goto(base)
                        expect(page.get_by_role("heading", name="需要处理")).to_be_visible()
                        screenshot(page, args.screenshots, f"before-overview-{width}")
                        page.goto(base + "/tasks")
                        expect(page.locator(".task-row")).to_have_count(len(state["tasks"]))
                        screenshot(page, args.screenshots, f"before-list-{width}")
                        page.locator(".task-row").filter(has_text="task-openlist-1").click()
                        expect(page.get_by_role("heading", name="任务详情")).to_be_visible()
                        screenshot(page, args.screenshots, f"before-detail-{width}")
                    HtmlHandler.html = current_html
                    check_workbench(page, base, args.screenshots, width, state)
                    assert not errors, errors
            browser.close()
    finally:
        server.shutdown()
        server.server_close()
        server_thread.join(timeout=5)
    print("PASS: execution workbench, Edge/Chromium, 1440px + 390px, local fixtures")


if __name__ == "__main__":
    main()
