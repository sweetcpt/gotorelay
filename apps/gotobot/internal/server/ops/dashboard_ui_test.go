package ops

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gotobot/internal/scheduler/tasks"
)

func TestDashboardCanonicalInformationArchitectureRoutes(t *testing.T) {
	_, _, _, _, mux := newAdminDashboard(t)
	for _, path := range []string{
		"/", "/tasks", "/recordings", "/sources",
		"/sources/showroom", "/sources/x", "/sources/instagram", "/sources/youtube", "/sources/streamlink",
		"/sources/melink", "/sources/joylink", "/sources/tiktok", "/sources/tiktoklive", "/sources/targets",
		"/people", "/people/fujisawa-riko", "/delivery", "/notifications",
		"/history", "/integrations", "/accounts", "/system",
	} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != http.StatusOK {
			t.Fatalf("page %s = %d, body=%s", path, res.Code, res.Body.String())
		}
	}
}

func TestDashboardUsesGotoRelayBranding(t *testing.T) {
	body := dashboardPageStart + dashboardJS + dashboardPageEnd
	for _, marker := range []string{"<title>GotoRelay</title>", "node('strong', 'GotoRelay')", "node('span', 'G', 'brand-mark')", "GotoBot 任务台账"} {
		if !strings.Contains(body, marker) {
			t.Errorf("dashboard branding missing %q", marker)
		}
	}
	for _, obsolete := range []string{"<title>Media Operations</title>", "node('strong', 'Media Operations')", "node('span', 'M', 'brand-mark')"} {
		if strings.Contains(body, obsolete) {
			t.Errorf("dashboard still contains old branding %q", obsolete)
		}
	}
	for _, marker := range []string{"<title>登录 · GotoRelay</title>", "<strong>GotoRelay</strong>", "class=\"brand-mark\">G</span>"} {
		if !strings.Contains(loginPageHTML, marker) {
			t.Errorf("login branding missing %q", marker)
		}
	}
}

func TestDashboardSourceCatalogLinksAreCanonicalPages(t *testing.T) {
	_, _, _, _, mux := newAdminDashboard(t)
	matches := regexp.MustCompile(`path:'(/sources/[^']+)'`).FindAllStringSubmatch(dashboardJS, -1)
	if len(matches) == 0 {
		t.Fatal("dashboard source catalog has no source page paths")
	}
	seen := map[string]bool{}
	for _, match := range matches {
		path := match[1]
		if seen[path] {
			continue
		}
		seen[path] = true
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != http.StatusOK {
			t.Fatalf("source catalog path %s = %d, body=%s", path, res.Code, res.Body.String())
		}
	}
}

func TestDashboardLegacyPagesRedirectToCanonicalRoutes(t *testing.T) {
	_, _, _, _, mux := newAdminDashboard(t)
	cases := map[string]string{
		"/showroom":   "/sources/showroom",
		"/monitoring": "/sources/showroom",
		"/events":     "/history",
		"/targets":    "/delivery",
		"/routes":     "/delivery",
		"/p3":         "/integrations",
	}
	for from, to := range cases {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, from, nil))
		if res.Code != http.StatusTemporaryRedirect {
			t.Fatalf("%s status = %d, want %d", from, res.Code, http.StatusTemporaryRedirect)
		}
		if got := res.Header().Get("Location"); got != to {
			t.Fatalf("%s location = %q, want %q", from, got, to)
		}
	}
}

func TestDashboardHidesLegacyRouteConfigurationUI(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"button('兼容路由'",
		"panel('兼容目标与路由'",
		"添加兼容目标",
		"添加兼容路由",
		"保存路由",
		"预览匹配",
		"routes/preview",
		"loadLegacy",
	} {
		if strings.Contains(body, marker) {
			t.Errorf("dashboard UI still exposes legacy route configuration marker %q", marker)
		}
	}
}

func TestDashboardDeliveryTabsKeepTargetAndRuleSwitching(t *testing.T) {
	body := dashboardJS
	for _, marker := range []string{
		"function showTab(name)",
		"targetPanel.root.hidden = name !== 'targets'",
		"rulePanel.root.hidden = name !== 'rules'",
		"showTab('targets')",
		"showTab('rules')",
	} {
		if !strings.Contains(body, marker) {
			t.Errorf("delivery UI is missing target/rule tab switching behavior %q", marker)
		}
	}
}

func TestDashboardDeliveryPlatformNavigationShowsRealCollectionAndQueueStates(t *testing.T) {
	body := dashboardPageStart + "test-csrf" + dashboardPageEnd
	start := strings.Index(body, "async function renderDelivery(view, notice)")
	end := strings.Index(body[start:], "async function renderAccounts(view, notice)")
	if start < 0 || end < 0 {
		t.Fatal("delivery renderer boundaries are missing")
	}
	delivery := body[start : start+end]
	for _, marker := range []string{
		"delivery-platform-nav",
		"delivery-search",
		"全部概览",
		"采集状态不可用",
		"来源状态",
		"collectors/overview",
		"showroom/overview",
		"sources/streamlink",
		"tasks?kind=recording",
		"刷新交付",
		"已选择交付目标",
		"deliveryRulePresentation",
		"当前有可用目标",
	} {
		if !strings.Contains(delivery, marker) {
			t.Errorf("delivery UI is missing platform/evidence behavior %q", marker)
		}
	}
	for _, marker := range []string{"立即入队", "立即上传", "规则已启用"} {
		if strings.Contains(delivery, marker) {
			t.Errorf("delivery UI must not expose a fake queue action %q", marker)
		}
	}
}

func TestDashboardDeliveryTargetResetUsesItsOwnEditorSummary(t *testing.T) {
	start := strings.Index(dashboardJS, "async function renderDelivery(view, notice)")
	end := strings.Index(dashboardJS, "async function renderAccounts(view, notice)")
	if start < 0 || end <= start {
		t.Fatal("delivery page renderer boundaries are missing")
	}
	deliveryJS := dashboardJS[start:end]
	for _, marker := range []string{
		"var targetSummary = node('summary', '添加 Telegram 目标')",
		"function resetDeliveryTarget()",
		"targetSummary.textContent='添加 Telegram 目标'",
		"targetSummary.textContent='编辑：'",
		"resetDeliveryTarget();showNotice(notice,changed?",
	} {
		if !strings.Contains(deliveryJS, marker) {
			t.Errorf("delivery target editor lost %q", marker)
		}
	}
	if strings.Contains(deliveryJS, "targetEditorTitle") {
		t.Fatal("delivery target editor refers to notification page's out-of-scope targetEditorTitle")
	}
}

func TestDashboardUIUsesApprovedSiteStructureAndSafeDOMRendering(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"日常",
		"管理",
		"更多设置",
		"nav-more",
		"/recordings",
		"/sources",
		"/people",
		"/notifications",
		"/history",
		"/system",
		"/sources/showroom",
		"/sources/x",
		"/sources/instagram",
		"/sources/youtube",
		"/sources/streamlink",
		"/sources/melink",
		"/sources/joylink",
		"/sources/tiktok",
		"/sources/tiktoklive",
		"renderStreamlinkSource",
		"source-options",
		"平台概览",
		"监控对象",
		"检测设置",
		"交付配置",
		"最近记录",
		"检测间隔",
		"每天生效时段",
		"配置来源",
		"renderSources",
		"renderSource",
		"renderPeople",
		"renderNotifications",
		"renderSystem",
		"renderNativeCollectorSource",
		"collectors/overview",
		"showroom-card",
		"failure_kind",
		"retryable",
		"maskChatID",
		"加入机器人并授予发消息权限",
		"授予发消息权限",
		"保存后发送验证消息",
		".btn.mobile-menu{display:none}",
		"立即检查",
		"collectors/run",
		"paused_sources",
		"定时查询已暂停；可手动历史补发",
		"拉取最近 500 条",
		"collector_sources（只读）",
		"协议实现",
		"采集 / 下载 Cookie 账号",
		"cookies/' + encodeURIComponent",
		"检查连通",
		"全部站点",
		"网站",
		"账号别名",
		"scope='+encodeURIComponent(usageID)",
		"真实登录",
		"Streamlink 录制任务当前只读取本目标的凭据配置",
		"advanced-filter-fields",
		"删除 Cookie",
		"selectedCookieSite",
		"/delete",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard UI missing %q", marker)
		}
	}
	if strings.Contains(body, "上传并替换") || strings.Contains(body, "上传并拆分") {
		t.Fatal("dashboard UI still exposes per-card replacement upload controls")
	}
	if strings.Contains(body, "innerHTML") {
		t.Fatal("dashboard UI must not use innerHTML")
	}
	if strings.Contains(body, "action:'/p3'") {
		t.Fatal("dashboard UI must not link back to the redirected legacy P3 page")
	}
	integrationsStart := strings.Index(body, "async function renderIntegrations")
	if integrationsStart < 0 {
		t.Fatal("integration renderer boundaries are missing")
	}
	integrationsEnd := strings.Index(body[integrationsStart:], "async function appendP3Integration")
	if integrationsEnd < 0 {
		t.Fatal("P3 renderer boundary is missing")
	}
	integrationsUI := body[integrationsStart : integrationsStart+integrationsEnd]
	if strings.Contains(integrationsUI, "appendP3Integration") || strings.Contains(integrationsUI, "#p3") {
		t.Fatal("experimental P3 controls must not be exposed in the integrations page")
	}
	if !strings.Contains(body, "textContent") {
		t.Fatal("dashboard UI must render API strings through textContent")
	}
}

func TestDashboardRegistryPeopleAndPlatformForms(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"sources/registry", "renderRegistrySource", "新增人物", "创建人物", "旧绑定（保留；取消即解除）",
		"data-binding-id", "data-source-id", "房间 key", "状态 URL", "状态路径", "状态路径",
		"手动应用计划", "前置条件", "未自动执行",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard registry UI missing %q", marker)
		}
	}
}

func TestDashboardDeliveryListsPlatformSourcesBeforePerson(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"var sourcePerson = select([{value:'',label:'暂不绑定人物'}], '');",
		"function populateSourceAccounts",
		"function syncSourceSelection",
		"people/bind-source",
		"全局人物绑定已保存",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("delivery source-first workflow marker missing: %q", marker)
		}
	}
	accountField := strings.Index(body, "sourcePlatformField, sourceAccountField, customAccountField, sourceIdentityField, sourcePlatformNote, sourcePersonField")
	if accountField < 0 {
		t.Fatal("delivery form must keep platform/source account ahead of person selection")
	}
	if !strings.Contains(body, "sourceAccountField.querySelector('label').textContent=sourceObjectLabel(sourcePlatform.value)") {
		t.Fatal("delivery account label must reflect the selected source platform")
	}
}

func TestDashboardUINavigationUsesInlineSVGIcons(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"navIcon",
		"createElementNS",
		"currentColor",
		"svg.setAttribute('aria-hidden', 'true')",
		"icon:'overview'",
		"icon:'tasks'",
		"icon:'recordings'",
		"icon:'sources'",
		"icon:'people'",
		"icon:'delivery'",
		"icon:'notifications'",
		"icon:'history'",
		"icon:'integrations'",
		"icon:'accounts'",
		"icon:'system'",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard UI missing SVG navigation marker %q", marker)
		}
	}
	for _, obsolete := range []string{
		"glyph:'01'", "glyph:'02'", "glyph:'03'", "glyph:'04'",
		"glyph:'05'", "glyph:'06'", "glyph:'07'", "glyph:'08'",
		"glyph:'09'", "glyph:'10'", "glyph:'11'",
	} {
		if strings.Contains(body, obsolete) {
			t.Fatalf("dashboard UI still contains numbered navigation glyph %q", obsolete)
		}
	}
}

func TestDashboardUIClosesRunBeforeStartingIIFE(t *testing.T) {
	pageEnd := strings.ReplaceAll(dashboardPageEnd, "\r\n", "\n")
	if !strings.Contains(pageEnd, "\n  }\n  run();\n}());") {
		t.Fatal("dashboard UI run function or outer IIFE is not closed in order")
	}
}

func TestDashboardUIKeepsCredentialsOutOfIdentityPages(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, forbidden := range []string{
		"field('Cookie 文件路径'",
		"field('Cookie/Token 文件路径'",
		"/opt/idol-monitor/cookies",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("identity UI must not expose credential path %q", forbidden)
		}
	}
}

func TestDashboardUIProvidesFunctionalPeopleNotificationAndIntegrationControls(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"api('people')",
		"新增来源绑定",
		"source-identities/resolve",
		"账号、主页链接或用户名",
		"自动识别",
		"识别中…",
		"平台身份已核验",
		"已复用绑定 · 身份待核验",
		"无法自动识别？手动填写高级信息",
		"从已有账号 / 房间选择",
		"account_id",
		"解除绑定",
		"accounts/targets/",
		"notifications/rules",
		"发送验证消息",
		"保存通知规则",
		"api('integrations')",
		"integrations/'+encodeURIComponent(item.platform)",
		"当前配置源不可写",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard functional UI missing %q", marker)
		}
	}
	if strings.Contains(body, "csrfToken") {
		t.Fatal("dashboard UI references undefined csrfToken instead of the shared opsCsrf helper")
	}
	for _, placeholder := range []string{
		"下一切片",
		"本切片",
		"尚未接入计划存储",
		"等待检测计划接入",
		"当前路由已保留，尚未写入人物资料",
		"control.disabled=true",
	} {
		if strings.Contains(body, placeholder) {
			t.Fatalf("dashboard still contains placeholder-only UI %q", placeholder)
		}
	}
}

func TestDashboardUIExposesExistingSafeMutationSurfaces(t *testing.T) {
	body := dashboardJS
	for _, marker := range []string{
		"tasks/' + encodeURIComponent(task.id) + '/retry",
		"people/'+encodeURIComponent(person.id)",
		"notifications/rules/",
		"sources/'+platformID",
		"sources/streamlink/targets/",
		"collectors/run",
		"accounts/'+encodeURIComponent(account.id)+'/cookie",
		"accounts/'+encodeURIComponent(account.id)+'/recover",
		"accounts/targets/",
		"delivery/rules/",
		"integrations/'+encodeURIComponent(item.platform)",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("existing safe Dashboard mutation lost its WebUI control marker %q", marker)
		}
	}
	for _, forbidden := range []string{
		"collector_sources（可编辑）",
		"删除账号",
		"/api/whitelist",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("dashboard fabricates unsupported control %q", forbidden)
		}
	}
}

func TestDashboardCookiePageUsesSitePickerInsteadOfAccountLibrary(t *testing.T) {
	start := strings.Index(dashboardJS, "async function renderAccounts")
	end := strings.Index(dashboardJS[start:], "function sourceDefinition")
	if start < 0 || end < 0 {
		t.Fatal("account page renderer boundaries are missing")
	}
	body := dashboardJS[start : start+end]
	for _, marker := range []string{"网站", "value:'all',label:'全部站点'", "select(siteOptions, 'all')", "替换 Cookie", "Instagram 共享池账号由现有 manifest 管理", "替换凭据会保留恢复副本", "用途（可多选）", "兼容用途", "保存用途", "恢复 Cookie", "cookies/scopes", "usage_scopes", "cookies.txt / JSON", "Y2A 格式检查通过 · 登录状态未验证"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("cookie site picker missing %q", marker)
		}
	}
	for _, forbidden := range []string{"账号库", "登记新账号", "下载账号可轮换"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("legacy account library still rendered: %q", forbidden)
		}
	}
}

func TestDashboardUIKeepsEditableControlsAlignedWithRealBackendCapabilities(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"Telegram、Bilibili、AcFun",
		"(rule.source_platform||'showroom')==='showroom'",
		"sourceAccount.disabled = true",
		"既有规则；当前来源未配置",
		"{value:'youtube',label:'YouTube'}",
		"numericChoices([15,30,60,120,360,999]",
		"collector_sources（只读）",
		"保存后发送验证消息",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard capability-alignment UI missing %q", marker)
		}
	}
	for _, forbidden := range []string{
		"Showroom AcFun 不提供",
		"numericChoices([0,15,30,60,120,360,999]",
		"/opt/streamlink-recorder/profiles",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("dashboard UI still exposes misleading or sensitive capability text %q", forbidden)
		}
	}
}

func TestMediaOpsShowsFilesystemEvidenceAndCleanupReason(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"task.media_presence", "task.presence_evidence", "task.cleanup_policy",
		"task.cleanup_reason", "task.next_cleanup_at", "task.cleanup_completed_at",
		"task.external_cleanup_state", "task.cleanup_evidence_source",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("Media Ops UI must render %q from the task response", marker)
		}
	}
}

func TestStreamlinkPanelDisplaysCleanupOutcomeAndRetry(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{"status.cleanup_state", "status.cleanup_at", "status.next_cleanup_at", "status.cleanup_attempts", "status.retained_reason"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("Streamlink panel must render %q from recorder status", marker)
		}
	}
}

func TestDashboardIntegrationsExposeQQLinkSettings(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{"renderQQLinkSettings", "integrations/qq-link", "secret_configured", "client_secret", "restart_required", "delivery-qq-field", "QQ LINK 当前已停用；保存群配置不会自动启用。", "check.disabled=!accountID", "saveQQ=qqSelectionDirty"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("Integrations UI must render QQ LINK setting marker %q", marker)
		}
	}
}

func TestDashboardUIUsesSelectionFirstSourceDeliveryAndNotificationWorkflows(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"管理 / 编辑",
		"编辑绑定",
		"更新监控身份",
		"常用参数直接选择",
		"快速交付方案",
		"全部可用平台（推荐）",
		"选择全部已验证目标",
		"命名、简介与标签（可选）",
		"人物 + 平台 + 日期（推荐）",
		"通知发送到哪里",
		"关键事件（推荐）",
		"失败与待确认",
		"录制完成（已接入）",
		"交付全过程",
		"只选管理告警目标",
		"自定义事件与高级信息",
		"最佳画质（推荐）",
		"高级录制设置",
		"自动生成",
		"1 个（最稳妥）",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard selection-first UI missing %q", marker)
		}
	}
	for _, obsolete := range []string{
		"规则通过稳定 target_id 绑定通知目标",
		"field('平台',targetPlatform,'full')",
	} {
		if strings.Contains(body, obsolete) {
			t.Fatalf("dashboard still exposes implementation detail %q in the primary workflow", obsolete)
		}
	}
}

func TestDashboardNotificationFormAuxiliaryBlocksSpanFullGrid(t *testing.T) {
	// Details and status text are direct children of the 12-column notification
	// form. They must span the grid instead of being squeezed into one column.
	if !strings.Contains(dashboardCSS, ".form-grid>.showroom-room-details,.form-grid>.safety-note{grid-column:span 12}") {
		t.Fatal("notification auxiliary blocks must span the full form grid")
	}
}

func TestDashboardFormGridDirectActionsAndResolutionSpanFullGrid(t *testing.T) {
	// Binding editors deliberately place actions and asynchronous resolution
	// results directly in a form grid. Neither may be auto-placed in one of the
	// twelve narrow columns, which makes CJK button labels wrap character by
	// character.
	for _, rule := range []string{
		".form-grid>.btn{grid-column:span 12;justify-self:start;white-space:nowrap}",
		".form-grid>.item-row{grid-column:span 12}",
	} {
		if !strings.Contains(dashboardCSS, rule) {
			t.Fatalf("form-grid direct child layout rule missing: %s", rule)
		}
	}
}

func TestTaskWorkbenchCollapsesBeforeTaskRowsBecomeTooNarrow(t *testing.T) {
	// The fixed sidebar reduces the dashboard's content width while viewport
	// media queries still see the full browser width. Stack the task list and
	// detail pane before the four-column rows lose room for their source badge.
	const rule = "@media(max-width:1280px){.task-workbench{grid-template-columns:1fr}.task-detail-host{position:static}}"
	if !strings.Contains(dashboardCSS, rule) {
		t.Fatal("task workbench must stack before narrow task rows can overlap their status badges")
	}
}

// TestDashboardPageRealResponseIsValidJavaScript assembles the page exactly as
// page() serves it (login session + CSRF token + embedded dashboard JS) and
// proves the delivered script is one self-contained IIFE that passes
// `node --check`. Marker-only checks miss the production white-screen class of
// bugs (script outside the IIFE, spliced code after run(), broken braces).

func TestDashboardUIRegistryFormsUseSafeResolutionPreview(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	start := strings.Index(dashboardJS, "async function renderRegistrySource")
	end := strings.Index(dashboardJS[start:], "async function renderNativeCollectorSource")
	if start < 0 || end < 0 {
		t.Fatal("identity source renderer boundaries are missing")
	}
	identityBody := dashboardJS[start : start+end]
	for _, marker := range []string{
		"identityInputPlaceholder",
		"resolveSourceIdentity",
		"renderIdentityResolution",
		"card._resolve",
		"await row._resolve()",
		"解析预览",
		"高级信息",
		"可选设置",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard identity UI missing %q", marker)
		}
	}
	if strings.Contains(identityBody, "Cookie") || strings.Contains(identityBody, "Token") {
		t.Fatal("registry forms must not expose credentials")
	}
}

func TestDashboardPageRealResponseIsValidJavaScript(t *testing.T) {
	dir := t.TempDir()
	events, err := NewStore(filepath.Join(dir, "events.jsonl"), 10)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(filepath.Join(dir, "ops-targets.json"), filepath.Join(dir, "ops-routes.json"), filepath.Join(dir, "ops-audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := tasks.NewLedger(filepath.Join(dir, "task-ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	dashboard := NewDashboard(events, "event-secret")
	sum := sha256.Sum256([]byte("correct-horse"))
	dashboard.SetLoginCredentials("admin", hex.EncodeToString(sum[:]))
	dashboard.SetAdmin(manager, ledger, &dashboardRetryer{})
	mux := http.NewServeMux()
	dashboard.Register(mux)

	login := httptest.NewRecorder()
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password=correct-horse"))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(login, loginReq)
	if login.Code != http.StatusSeeOther {
		t.Fatalf("login status = %d, want %d", login.Code, http.StatusSeeOther)
	}
	var session *http.Cookie
	for _, c := range login.Result().Cookies() {
		if c.Name == sessionCookieName {
			session = c
		}
	}
	if session == nil {
		t.Fatal("login did not issue a session cookie")
	}

	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(session)
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("page status = %d, want 200", res.Code)
	}
	body := res.Body.String()

	if n := strings.Count(body, "<script"); n != 1 {
		t.Fatalf("expected exactly one inline <script> block, got %d", n)
	}
	for _, forbidden := range []string{"__CSRF_TOKEN__", " src=", "fonts.googleapis.com", "<link rel=\"preconnect\""} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("served page must not reference %q (must be self-contained)", forbidden)
		}
	}

	start := strings.Index(body, "<script>")
	end := strings.Index(body[start:], "</script>") + start
	if start < 0 || end <= start {
		t.Fatal("could not locate the inline script block")
	}
	script := body[start+len("<script>") : end]

	embedded := extractOpsCsrf(t, script)
	var csrfToken string
	for _, c := range res.Result().Cookies() {
		if c.Name == csrfCookieName {
			csrfToken = c.Value
		}
	}
	if csrfToken == "" {
		t.Fatal("page did not issue a CSRF cookie")
	}
	if embedded != csrfToken {
		t.Fatalf("embedded opsCsrf = %q, CSRF cookie = %q", embedded, csrfToken)
	}

	// The embedded source-rendering code must be defined inside the IIFE
	// and before run(); placing it after </script> or outside the IIFE is the
	// historical white-screen failure mode.
	idxFn := strings.Index(script, "async function renderRegistrySource")
	idxRun := strings.Index(script, "run();")
	iifeStart := strings.Index(script, "(function () {")
	notificationStart := strings.Index(script, "async function renderNotifications")
	if iifeStart < 0 || notificationStart <= iifeStart || (idxRun >= 0 && notificationStart >= idxRun) {
		t.Fatal("notification renderer must be inside the main IIFE and before run()")
	}
	if idxFn < 0 {
		t.Fatal("renderRegistrySource is not present in the served script")
	}
	if idxRun < 0 {
		t.Fatal("run(); call is missing from the served script")
	}
	if idxFn > idxRun {
		t.Fatalf("renderRegistrySource defined at %d after run() at %d", idxFn, idxRun)
	}
	if !strings.HasSuffix(strings.TrimSpace(script), "}());") {
		t.Fatal("served script does not close its outer IIFE before </script>")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required for dashboard JavaScript validation: %v", err)
	}
	jsPath := filepath.Join(dir, "page.js")
	if err := os.WriteFile(jsPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "--check", jsPath).CombinedOutput()
	if err != nil {
		t.Fatalf("node --check failed: %v\n%s", err, out)
	}
}

func extractOpsCsrf(t *testing.T, script string) string {
	t.Helper()
	prefix := "const opsCsrf="
	idx := strings.Index(script, prefix)
	if idx < 0 {
		t.Fatal("script missing const opsCsrf")
	}
	rest := script[idx+len(prefix):]
	if !strings.HasPrefix(rest, `"`) {
		t.Fatal("opsCsrf value is not a JSON string")
	}
	quoteEnd := strings.IndexByte(rest[1:], '"')
	if quoteEnd < 0 {
		t.Fatal("opsCsrf JSON string is unterminated")
	}
	var decoded string
	if err := json.Unmarshal([]byte(rest[:quoteEnd+2]), &decoded); err != nil {
		t.Fatalf("opsCsrf value is not valid JSON: %v", err)
	}
	return decoded
}

func TestDashboardNonCookieEnhancementsPreserveSafetyInvariants(t *testing.T) {
	body := dashboardPageStart + dashboardPageEnd
	for _, marker := range []string{
		"formatDelay",
		"bili-template-strip",
		"delivery/biliup-options",
		"delivery/format-preview",
		"tasks-summary-bar",
		"tasks-batch-retry-btn",
		"task-inline-error",
		"投稿审核与核对摘要",
		"sourceFlowStepper",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("dashboard non-cookie UI missing %q", marker)
		}
	}
	if strings.Contains(body, "innerHTML") {
		t.Fatal("dashboard UI must never use innerHTML")
	}
}
