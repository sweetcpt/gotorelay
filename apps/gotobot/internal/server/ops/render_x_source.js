async function renderXSource(view, notice, meta, platform) {
    var data = await optionalAPI('sources/x', {accounts:[], fetch_limit:8, cooldown_minutes:60, using_legacy_cookie:false, legacy_cookie:'', updated_at:''});
    var accounts = data.accounts || [];
    var usingLegacy = data.using_legacy_cookie;

    function accountStatus(acc) {
      if (!acc.enabled) return 'disabled';
      if (acc.cookie_ref) return 'active';
      return 'missing_credentials';
    }

    view.replaceChildren(pageHeader([], meta), sourceTabBar());

    // ── platform overview ──
    var overviewPanel = panel('平台概览', platform.description, 'span-12');
    overviewPanel.root.id = 'platform-overview';
    var ovfacts = node('div', null, 'entity-facts');
    var connLabel;
    if (accounts.length) {
      connLabel = '已配置 ' + accounts.length + ' 个账号';
    } else if (usingLegacy) {
      connLabel = 'Legacy 单 cookie';
    } else {
      connLabel = '未配置';
    }
    [
      ['连接状态', connLabel],
      ['轮询方式', '按采集配置执行'],
      ['监控目标', '按已配置的来源账号采集'],
      ['下次检测', '以调度器状态为准']
    ].forEach(function (entry) {
      var fact = node('div', null, 'fact');
      fact.append(node('span', entry[0]), node('strong', entry[1]));
      ovfacts.append(fact);
    });
    overviewPanel.body.append(ovfacts);
    view.append(overviewPanel.root);

    // ── monitored objects ──
    var accountsPanel = panel('监控对象', 'X 下载账号选择器。每次轮询在已勾选且凭据文件存在的账号间轮换；认证失败时冷却该账号。', 'span-12');
    accountsPanel.root.id = 'monitored-objects';
    if (!accounts.length) {
      accountsPanel.body.append(emptyState('无 ' + platform.objectLabel, '源 YAML 中暂无 X accounts 段落。可在检测设置标签保存勾选账号。'));
    } else {
      var accountList = node('div', null, 'item-list');
      accounts.forEach(function (account) {
        var row = node('div', null, 'item-row');
        var mainBody = node('div', null, 'item-main');
        mainBody.append(node('div', account.display_name || account.id, 'item-title'), node('div', account.id || '—', 'item-sub mono'));
        row.append(mainBody, statusPill(accountStatus(account)));
        accountList.append(row);
      });
      accountsPanel.body.append(accountList);
    }
    view.append(accountsPanel.root);

    // ── detection settings (writable form) ──
    var settingsPanel = panel('检测设置', '以下字段写入 idol-monitor/config.yaml 中的 X 段；保存后需重启 monitor 才会生效。', 'span-12');
    settingsPanel.root.id = 'detection-settings';
    var settingsForm = node('form', null, 'form-grid');
    var fetchInput = input('number', data.fetch_limit);
    fetchInput.min = 1; fetchInput.max = 100; fetchInput.placeholder = '8';
    var cooldownInput = input('number', data.cooldown_minutes);
    cooldownInput.min = 0; cooldownInput.max = 999; cooldownInput.placeholder = '60';
    settingsForm.append(
      field('最近推文（获取 N 条）', fetchInput, 'compact'),
      field('账号冷却（分钟）', cooldownInput, 'compact')
    );
    settingsForm.append(field(
      '轮询时段',
      node('span', '由 idol-monitor 硬编码；保存后需重启 monitor 才生效。', 'compact'),
      'compact'
    ));
    var xSaveWrap = node('div', null, 'field full');
    xSaveWrap.append(submitButton('保存 X 配置', 'primary'));
    settingsForm.append(xSaveWrap);

    settingsForm.addEventListener('submit', async function (event) {
      event.preventDefault();
      try {
        var payload = {
          fetch_limit: Number(fetchInput.value),
          cooldown_minutes: Number(cooldownInput.value),
          accounts: accounts.map(function (a) {
            return { id: a.id, display_name: a.display_name, enabled: a.enabled, cookie_ref: a.cookie_ref };
          })
        };
        await api('sources/x', jsonOptions('PUT', payload));
        showNotice(notice, 'X 配置已保存；idol-monitor 重启后生效。', false);
        await renderXSource(view, notice, meta, platform);
        return;
      } catch (error) {
        showNotice(notice, error.message, true);
      }
    });
    settingsPanel.body.append(settingsForm);
    view.append(settingsPanel.root);

    // remaining tabs
    view.append(sourceEmptyPanel('delivery-settings', '交付配置', 'X 推送直接进入频道，无须额外绑定。', '暂无', '来源已建立后这里会自动出现可绑定目标。'));
    view.append(sourceEmptyPanel('recent-records', '最近记录', '检测、解析、下载和失败事件', '暂无记录', '检测开始后记录将出现在历史页面。'));
  };