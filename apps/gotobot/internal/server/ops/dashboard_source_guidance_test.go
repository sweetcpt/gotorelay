package ops

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestDashboardIdentityPagesResolveBeforePeopleBinding(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderIdentitySource", "async function renderXSource")
	for _, want := range []string{
		"resolveSourceIdentity",
		"people/",
		"自动识别并保存",
		"sources/registry",
		"source_id:",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("renderIdentitySource missing %q", want)
		}
	}

	primaryFields := dashboardGuidanceSection(t, body, "var form = node('form'", "editorContent.append(form)")
	for _, forbidden := range []string{
		"field('Cookie",
		"field('Token",
		"field('Cookie/Token",
		"field('文件路径",
		"field('账号缓存路径",
		"input('text','','/opt/",
		"input('text', '', '/opt/",
	} {
		if strings.Contains(primaryFields, forbidden) {
			t.Errorf("renderIdentitySource primary form exposes credential input %q", forbidden)
		}
	}
}

func TestDashboardShowroomAndStreamlinkUseOwnedConfigurationPaths(t *testing.T) {
	t.Run("Showroom separates registration from recorder effectiveness", func(t *testing.T) {
		body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderShowroom", "async function renderEvents")
		for _, want := range []string{
			"source-options?platform=showroom",
			"sources/registry",
			"selectableRooms=rooms.map",
			"登记 Showroom 房间",
			"showroom/rooms",
			"config.json",
			"可恢复副本",
			"重启后读取",
			"已登记",
			"已绑定人物",
			"录制器实际生效",
			"录制器摘要中未确认",
			"room.room_key",
			"api('people'",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("renderShowroom missing room registration/effectiveness guidance %q", want)
			}
		}
		if strings.Contains(body, "不会自动启动录制") == false {
			t.Error("new Showroom registration must not claim or imply recorder activation")
		}
	})

	t.Run("Streamlink derives a stable target ID from URL", func(t *testing.T) {
		body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderStreamlinkSource", "async function renderPeople")
		for _, want := range []string{
			"targetID.readOnly=true",
			"targetSlug()",
			"sources/streamlink/targets",
			"normalizeStreamlinkURL",
			"stableURLHash",
			"ensureRegistrySource",
			"streamURL.readOnly=true",
			"streamURL.readOnly=false",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("renderStreamlinkSource missing owned target behavior %q", want)
			}
		}
		if !dashboardGuidanceQuotedTextContainsAll(body, "稳定目标 ID", "URL", "自动生成", "无需填写") {
			t.Error("renderStreamlinkSource missing copy explaining that the stable target ID is generated from the URL and does not need input")
		}
		if !dashboardGuidanceQuotedTextContainsAll(body, "已保存", "元数据未同步") {
			t.Error("renderStreamlinkSource missing partial-success copy explaining that the target was saved but metadata was not synchronized")
		}
		registrySync := dashboardGuidanceSection(t, body, "ensureRegistrySource('streamlink'", ");}catch(error){registryError=error;}")
		if strings.Contains(registrySync, "target_url:normalized") {
			t.Error("Streamlink registry metadata must not receive the full query-bearing target URL; publicIdentityURL must strip query and fragment")
		}
	})
}

func TestDashboardNewPersonBindingUsesReadableSourceName(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderPeopleRegistry", "async function renderPerson")
	for _, want := range []string{
		"function sourceReadableDisplayName(source)",
		"function prefillNewPersonNameFromSource(source)",
		"newPersonNameManuallyEdited",
		"newPersonName.addEventListener('input'",
		"sourceSelect.addEventListener('change'",
		"button('复制来源名称'",
		"navigator.clipboard.writeText",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("new-person/source binding UI missing %q", want)
		}
	}
	readable := dashboardGuidanceSection(t, body, "function sourceReadableDisplayName(source)", "function prefillNewPersonNameFromSource(source)")
	if strings.Contains(readable, "sourceLabel(source)") || strings.Contains(readable, "（尚未绑定）") {
		t.Error("new-person name must use a readable source name, not the status-bearing source option label")
	}
	prefill := dashboardGuidanceSection(t, body, "function prefillNewPersonNameFromSource(source)", "function rebuildPeopleSelection")
	if !strings.Contains(prefill, "newPersonNameManuallyEdited") || !strings.Contains(prefill, "sourceReadableDisplayName(source)") {
		t.Error("prefill must use the readable source name and respect a manually edited person name")
	}
}

func TestDashboardNewPersonNamePrefillUsesReadableNameAndRespectsManualInput(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderPeopleRegistry", "async function renderPerson")
	functions := dashboardGuidanceSection(t, body, "function sourceReadableDisplayName(source)", "function sourceHandle(source)")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required for person-name prefill validation: %v", err)
	}
	script := `var personSelect={value:"__new__"};var newPersonName={value:""};var newPersonNameManuallyEdited=false;
` + functions + `
prefillNewPersonNameFromSource({display_name:"示例成员10",account_id:"room-id",room_id:"room-id"});
if(newPersonName.value!=="示例成员10")process.exit(1);
newPersonName.value="";prefillNewPersonNameFromSource({display_name:"room-id",account_id:"room-id",room_id:"room-id"});
if(newPersonName.value!=="")process.exit(2);
newPersonName.value="手动输入";newPersonNameManuallyEdited=true;
prefillNewPersonNameFromSource({display_name:"其他来源",account_id:"other-id",room_id:"other-id"});
if(newPersonName.value!=="手动输入")process.exit(3);`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("person-name prefill used a technical ID or overwrote manual input: %v\n%s", err, out)
	}
}

func TestDashboardShowroomRoomKeyParsingAcceptsOnlyRoomKeysAndOfficialPages(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderShowroom", "async function renderEvents")
	function := dashboardGuidanceSection(t, body, "function showroomRoomKey(raw)", "function showroomPersonID()")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required for Showroom room-key validation: %v", err)
	}
	script := function + `
[["room_demo_28","room_demo_28"],["https://www.showroom-live.com/r/room_demo_28","room_demo_28"],["showroom-live.com/r/ROOM_DEMO_28","ROOM_DEMO_28"]].forEach(function(item){if(showroomRoomKey(item[0])!==item[1])process.exit(1);});
["https://evil.example/r/room_demo_28","https://showroom-live.com/one/two","bad key"].forEach(function(value){var rejected=false;try{showroomRoomKey(value);}catch(error){rejected=true;}if(!rejected)process.exit(2);});`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("Showroom room-key parser accepted an invalid or non-Showroom input: %v\n%s", err, out)
	}
}

func TestDashboardStreamlinkHashIsWiderThanLegacyFNV32(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderStreamlinkSource", "async function renderPeople")
	hashFunction := dashboardGuidanceSection(t, body, "function stableURLHash", "function safeStreamURL")
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required for Streamlink hash validation: %v", err)
	}
	script := hashFunction + `
const left=stableURLHash("https://example.com/live?n=13s8bfb-2wn");
const right=stableURLHash("https://example.com/live?n=1huk15e-12w8");
if(left===right||left.length<12||right.length<12)process.exit(1);
process.stdout.write(left+"\n"+right);`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("Streamlink stable URL hash remains collision-prone: %v\n%s", err, out)
	}
}

func TestDashboardNativeCollectorPagesStayReadOnlyAndExplainJoySetup(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderNativeCollectorSource", "async function renderSource")

	t.Run("Collector sources remain read-only", func(t *testing.T) {
		for _, want := range []string{
			"collector_sources（只读）",
			"成员摘要由 Collector 动态发现",
			"动态成员摘要",
			"record.source.account",
			"drawMembers",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("renderNativeCollectorSource missing read-only guidance %q", want)
			}
		}
		for _, forbidden := range []string{
			"sources/registry",
			"field('Cookie",
			"field('Token",
			"cookie_path",
			"token_path",
		} {
			if strings.Contains(body, forbidden) {
				t.Errorf("renderNativeCollectorSource exposes writable or credential field %q", forbidden)
			}
		}
		if path := dashboardServerAbsolutePath.FindString(body); path != "" {
			t.Errorf("renderNativeCollectorSource exposes server absolute path %q", path)
		}
	})

	t.Run("JOY explains setup and verification", func(t *testing.T) {
		for _, want := range []string{
			"platform.id==='joylink'",
			"账号配置前置条件",
			"安全模式",
			"运行状态",
			"立即检查",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("renderNativeCollectorSource JOY guidance missing %q", want)
			}
		}
	})

	t.Run("ME LINK replay names the room and loading stage", func(t *testing.T) {
		for _, want := range []string{
			"data.replay_format",
			"补发格式",
			"#示例成员10",
			"图片/视频可预览",
			"请选择 Telegram 目标频道",
			"match.status==='reading_history'",
			"正在读取 VPS 缓存，尚未发送",
			"只读取 VPS 缓存，不会访问 '+linkName+'。",
			"确认从 VPS 缓存完整补发",
			"尚未导入可补发缓存",
			"data.replay_cache",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("renderNativeCollectorSource replay UI missing %q", want)
			}
		}
		if strings.Contains(body, "sourceKey+' · '+(targets.length?'选择目标频道后才会开始'") {
			t.Error("replay UI still exposes the collector profile as the room label")
		}
	})

	t.Run("ME and JOY share the replay panel with dynamic labels", func(t *testing.T) {
		for _, want := range []string{
			"if(['melink','joylink'].indexOf(platform.id)>=0){",
			"const linkName=platform.name",
			"linkName+' 房间 '",
			"linkName+'。",
			"missing_published",
			"needsTimestampRefresh",
			"同步原始发布时间",
			"collectors/replay/refresh-timestamps",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("shared LINK replay UI missing %q", want)
			}
		}
		if strings.Contains(body, "if(platform.id==='melink'){") {
			t.Error("replay UI is still restricted to ME LINK")
		}
	})
}

func TestDashboardPeopleRegistryCreatesStablePersonID(t *testing.T) {
	body := dashboardGuidanceFunctionBody(t, dashboardJS, "async function renderPeopleRegistry", "async function renderPerson")
	for _, want := range []string{
		"function newPersonID()",
		"人物绑定顺序：平台 → 人物 → 来源",
		"var platformSelect = select(",
		"var personSelect = select(",
		"var sourceSelect = select(",
		"function rebuildBindingSources()",
		"function sourceOwner(",
		"source_id:source.id",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("renderPeopleRegistry missing new-person ID behavior %q", want)
		}
	}
	if strings.Contains(body, "data-source-id") {
		t.Error("renderPeopleRegistry still renders an all-source checkbox wall instead of the ordered binding picker")
	}
}

var dashboardServerAbsolutePath = regexp.MustCompile(`(?i)(?:[a-z]:\\|/(?:opt|root|home|var|etc)/)`)

func dashboardGuidanceFunctionBody(t *testing.T, source, startMarker, endMarker string) string {
	t.Helper()
	start := strings.Index(source, startMarker)
	if start < 0 {
		t.Fatalf("dashboard function start marker missing: %q", startMarker)
	}
	rest := source[start+len(startMarker):]
	end := strings.Index(rest, endMarker)
	if end < 0 {
		t.Fatalf("dashboard function end marker missing after %q: %q", startMarker, endMarker)
	}
	return source[start : start+len(startMarker)+end]
}

func dashboardGuidanceSection(t *testing.T, source, startMarker, endMarker string) string {
	t.Helper()
	start := strings.Index(source, startMarker)
	if start < 0 {
		t.Fatalf("dashboard section start marker missing: %q", startMarker)
	}
	rest := source[start+len(startMarker):]
	end := strings.Index(rest, endMarker)
	if end < 0 {
		t.Fatalf("dashboard section end marker missing after %q: %q", startMarker, endMarker)
	}
	return source[start : start+len(startMarker)+end]
}

func dashboardGuidanceQuotedTextContainsAll(source string, parts ...string) bool {
	quoted := strings.Split(source, "'")
	for i := 1; i < len(quoted); i += 2 {
		containsAll := true
		for _, part := range parts {
			if !strings.Contains(quoted[i], part) {
				containsAll = false
				break
			}
		}
		if containsAll {
			return true
		}
	}
	return false
}
