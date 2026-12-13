#!/usr/bin/env python3
"""Check skin selection, persistence, unavailable storage and responsive routes."""
import argparse
import json
from pathlib import Path
from threading import Thread

from playwright.sync_api import expect, sync_playwright
from smoke_delivery_platform_ui import EDGE, HtmlHandler, ThreadingHTTPServer, fixture, make_html
from smoke_execution_workbench import workbench_fixture
from smoke_frontend_parity import ROUTES, serve_fixture

STORAGE_KEY = 'gotorelay.ui.theme'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--screenshots', type=Path)
    args = parser.parse_args()
    if args.screenshots:
        args.screenshots.mkdir(parents=True, exist_ok=True)
    HtmlHandler.html = make_html()
    server = ThreadingHTTPServer(('127.0.0.1', 0), HtmlHandler)
    thread = Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base = f'http://127.0.0.1:{server.server_port}'
    results = []
    try:
        with sync_playwright() as playwright:
            browser = playwright.chromium.launch(headless=True, **({'executable_path': str(EDGE)} if EDGE.is_file() else {}))
            try:
                for width in (390, 1440):
                    state = fixture()
                    workbench_fixture(state)
                    with browser.new_context(viewport={'width': width, 'height': 900}, reduced_motion='reduce') as context:
                        page = context.new_page()
                        errors = []
                        writes = []
                        page.on('pageerror', lambda error: errors.append(str(error)))
                        page.on('request', lambda request: writes.append(request.url) if request.method != 'GET' else None)
                        page.route('**/*', lambda route, request: serve_fixture(route, request, state, base))
                        page.goto(base)
                        expect(page.locator('html')).to_have_attribute('data-theme', 'classic')
                        for theme, color in [('modern', '#1f40ed'), ('classic', '#b55335')]:
                            if width < 821:
                                page.get_by_role('button', name='菜单', exact=True).click()
                            picker = page.get_by_role('combobox', name='界面皮肤')
                            picker.select_option(theme)
                            expect(page.locator('html')).to_have_attribute('data-theme', theme)
                            assert page.evaluate("getComputedStyle(document.documentElement).getPropertyValue('--accent').trim().toLowerCase()") == color
                            if width < 821:
                                page.keyboard.press('Escape')
                            assert page.evaluate('(key) => localStorage.getItem(key)', STORAGE_KEY) == theme
                            # Switching keeps the active task filter and its current input intact.
                            page.goto(base + '/tasks?q=mock-source')
                            search = page.get_by_role('searchbox', name='任务搜索')
                            expect(search).to_have_value('mock-source')
                            search.fill('unsaved-filter')
                            if width < 821:
                                page.get_by_role('button', name='菜单', exact=True).click()
                            page.get_by_role('combobox', name='界面皮肤').select_option('classic' if theme == 'modern' else 'modern')
                            expect(search).to_have_value('unsaved-filter')
                            page.get_by_role('combobox', name='界面皮肤').select_option(theme)
                            if width < 821:
                                page.keyboard.press('Escape')
                            for route in ROUTES:
                                page.goto(base + route)
                                expect(page.locator('h1')).to_be_visible()
                                expect(page.locator('html')).to_have_attribute('data-theme', theme)
                                page.wait_for_function("!document.querySelector('.page-enter')")
                                assert page.evaluate('document.documentElement.scrollWidth - innerWidth') <= 1, (theme, width, route)
                                assert page.locator('h1').bounding_box()['y'] < 300, (theme, width, route)
                                expect(page.get_by_text('页面加载失败', exact=True)).to_have_count(0)
                                if args.screenshots and route == '/':
                                    page.screenshot(path=str(args.screenshots / f'{theme}-{width}.png'), full_page=True)
                                results.append({'theme': theme, 'width': width, 'route': route})
                            page.reload()
                            expect(page.locator('html')).to_have_attribute('data-theme', theme)
                        # Invalid stored values fall back to the classic skin.
                        page.evaluate('(key) => localStorage.setItem(key, "invalid")', STORAGE_KEY)
                        page.reload()
                        expect(page.locator('html')).to_have_attribute('data-theme', 'classic')
                        # Storage restrictions must still allow switching during this page visit.
                        page.add_init_script("Object.defineProperty(window, 'localStorage', {get() {throw new Error('storage unavailable')}})")
                        page.goto(base)
                        if width < 821:
                            page.get_by_role('button', name='菜单', exact=True).click()
                        page.get_by_role('combobox', name='界面皮肤').select_option('modern')
                        expect(page.locator('html')).to_have_attribute('data-theme', 'modern')
                        assert not errors, errors
                        assert not writes, writes
            finally:
                browser.close()
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)
    print(json.dumps({'status': 'PASS', 'route_checks': len(results), 'widths': [390, 1440],
                      'skins': ['classic', 'modern'], 'persistence': True, 'blocked_storage': True}, ensure_ascii=False))


if __name__ == '__main__':
    main()
