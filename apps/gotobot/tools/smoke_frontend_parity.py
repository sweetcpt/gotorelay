#!/usr/bin/env python3
"""Check frontend routes, navigation and layout with offline synthetic data."""
import argparse
import json
from pathlib import Path
from threading import Thread
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright
from smoke_delivery_platform_ui import EDGE, HtmlHandler, ThreadingHTTPServer, fixture, fulfill, make_html
from smoke_execution_workbench import workbench_fixture, route_fixture

ROUTES = ['/', '/tasks', '/recordings', '/sources', '/people', '/people/person-star',
          '/delivery', '/notifications', '/history', '/accounts', '/integrations', '/system']
ROUTES += ['/sources/' + site for site in ('x', 'instagram', 'youtube', 'showroom', 'streamlink', 'melink', 'joylink', 'tiktok', 'tiktoklive')]


def serve_fixture(route, request, state, base):
    path = urlsplit(request.url).path
    if request.method == 'GET':
        extra = {
            '/api/sources/registry': state['sources'],
            '/api/notifications/rules': [],
            '/api/cookies': [], '/api/y2a/accounts': [],
            '/api/people/person-star': state['people'][0],
            '/api/collectors/stream': None,
        }
        if path == '/api/collectors/stream':
            return route.fulfill(content_type='text/event-stream', body='retry: 60000\n\n')
        if path in extra:
            return fulfill(route, extra[path])
        if path in ('/api/sources/x', '/api/sources/instagram', '/api/sources/youtube'):
            return fulfill(route, {'enabled': True, 'fetch_limit': 8, 'cooldown_minutes': 60})
    return route_fixture(route, request, state, base)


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
        with sync_playwright() as pw:
            browser = pw.chromium.launch(headless=True, **({'executable_path': str(EDGE)} if EDGE.is_file() else {}))
            try:
                for width in (390, 820, 1024, 1440):
                    state = fixture()
                    workbench_fixture(state)
                    with browser.new_context(viewport={'width': width, 'height': 900}, reduced_motion='reduce') as context:
                        context.add_init_script("try { localStorage.setItem('gotorelay.ui.theme', 'modern'); } catch (_) {}")
                        page = context.new_page()
                        errors = []
                        page.on('pageerror', lambda error: errors.append(str(error)))
                        page.route('**/*', lambda route, request: serve_fixture(route, request, state, base))
                        for route in ROUTES:
                            page.goto(base + route, wait_until='domcontentloaded')
                            expect(page.locator('h1')).to_be_visible()
                            page.wait_for_function("!document.querySelector('.page-enter')")
                            expect(page.get_by_text('页面加载失败', exact=True)).to_have_count(0)
                            overflow = page.evaluate('document.documentElement.scrollWidth - innerWidth')
                            assert overflow <= 1, (width, route, overflow)
                            assert page.locator('h1').bounding_box()['y'] < 300, (width, route, 'blank first screen')
                            if route == '/sources' and width > 820:
                                cards = page.locator('.platform-card')
                                for i in range(0, cards.count()-1, 2):
                                    left, right = cards.nth(i), cards.nth(i+1)
                                    if abs(left.bounding_box()['y']-right.bounding_box()['y']) < 2:
                                        for selector in ('.entity-facts', '.item-actions'):
                                            assert abs(left.locator(selector).bounding_box()['y']-right.locator(selector).bounding_box()['y']) < 2, (width, i, selector)
                            if route == '/':
                                for path in ('/sources', '/people', '/delivery', '/system'):
                                    expect(page.locator(f'.workbench-footer a[href="{path}"]')).to_be_visible()
                                panels = page.locator('.workbench-feed > .panel')
                                if width > 820:
                                    boxes = [panels.nth(i).bounding_box() for i in range(4)]
                                    assert max(b['width'] for b in boxes)-min(b['width'] for b in boxes) < 2, boxes
                                    heads = [panels.nth(i).locator('.panel-head').bounding_box() for i in range(4)]
                                    assert max(b['height'] for b in heads)-min(b['height'] for b in heads) < 2, heads
                                search = page.get_by_role('searchbox', name='快速检索任务或来源')
                                search.fill('mock-source')
                                search.press('Enter')
                                page.wait_for_url(lambda url: urlsplit(url).path == '/tasks' and parse_qs(urlsplit(url).query).get('q') == ['mock-source'])
                                expect(page.get_by_role('searchbox', name='任务搜索')).to_have_value('mock-source')
                                page.goto(base)
                                page.wait_for_function("!document.querySelector('.page-enter')")
                                if width <= 820:
                                    menu = page.get_by_role('button', name='菜单', exact=True)
                                    menu.click()
                                    expect(menu).to_have_attribute('aria-expanded', 'true')
                                    page.locator('.nav-more > summary').click()
                                    expect(page.locator('.sidebar a[href="/accounts"]')).to_be_visible()
                                    page.keyboard.press('Escape')
                                    expect(menu).to_have_attribute('aria-expanded', 'false')
                                    expect(page.locator('.sidebar')).to_be_hidden()
                            if args.screenshots and width in (390, 1440):
                                name = route.strip('/').replace('/', '-') or 'overview'
                                page.screenshot(path=str(args.screenshots / f'{name}-{width}.png'), full_page=True)
                            assert not errors, (width, route, errors)
                            results.append({'width': width, 'route': route, 'overflow': overflow})
            finally:
                browser.close()
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)
    if args.screenshots:
        (args.screenshots / 'results.json').write_text(json.dumps(results, indent=2), encoding='utf8')
    print(f'PASS: {len(results)} route/viewport checks; navigation, search, aligned panels, no overflow or page errors; synthetic APIs only')


if __name__ == '__main__':
    main()
