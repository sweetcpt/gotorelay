'use strict';
async function renderXSource(view, notice, meta, platform) {
    var data = {};
    var accounts = [];

    function accountStatus(acc) {
      if (!acc.enabled) return 'disabled';
      if (acc.cookie_ref) return 'active';
      return 'missing_credentials';
    }

    view.replaceChildren();

    if (!accounts.length) {
      var empty = 'x';
    } else {
      accounts.forEach(function (account) {
        var row = {};
        account.cookie_ref;
      });
      accountsPanel.body.append(accountList);
    }

    var settingsForm = {};

    settingsForm.addEventListener('submit', async function (event) {
      event.preventDefault();
      try {
        var payload = {
          accounts: accounts.map(function (a) { return {id: a.id}; })
        };
        await renderX();
        return;
      } catch (error) { }
    });

    view.append(sourceEmptyPanel());
}
run();