package ops

import storepkg "gotobot/internal/store"

func sqliteStateFromAccountFile(data accountStoreFile) storepkg.OpsAccountState {
	state := storepkg.OpsAccountState{SchemaVersion: data.SchemaVersion}
	for _, v := range data.Accounts {
		state.Accounts = append(state.Accounts, storepkg.OpsAccountRow{ID: v.ID, Platform: string(v.Platform), DisplayName: v.DisplayName, Purpose: string(v.Purpose), Enabled: v.Enabled, Status: string(v.Status), LastFailure: v.LastFailure, CooldownUntil: v.CooldownUntil, UpdatedAt: v.UpdatedAt, CredentialRef: v.CredentialRef, FailureStreak: v.FailureStreak})
	}
	for _, v := range data.TelegramTargets {
		state.TelegramTargets = append(state.TelegramTargets, storepkg.OpsTelegramTargetRow{ID: v.ID, Platform: string(v.Platform), ChatID: v.ChatID, DisplayName: v.DisplayName, Enabled: v.Enabled, Verification: string(v.Verification), VerifiedAt: v.VerifiedAt, LastFailure: v.LastFailure, AdminAlert: v.AdminAlert, UpdatedAt: v.UpdatedAt})
	}
	for _, v := range data.OpenListTargets {
		state.OpenListTargets = append(state.OpenListTargets, storepkg.OpsOpenListTargetRow{ID: v.ID, DisplayName: v.DisplayName, BaseURL: v.BaseURL, PublicBaseURL: v.PublicBaseURL, MountPath: v.MountPath, AccountID: v.AccountID, VerifyMode: v.VerifyMode, MaxConcurrency: v.MaxConcurrency, Enabled: v.Enabled, UpdatedAt: v.UpdatedAt})
	}
	for _, v := range data.RoomRules {
		state.RoomRules = append(state.RoomRules, storepkg.OpsRoomRuleRow{RoomKey: v.RoomKey, SourcePlatform: string(v.SourcePlatform), PersonID: v.PersonID, SourceDisplayName: v.SourceDisplayName, TelegramEnabled: v.TelegramEnabled, TelegramTargetIDs: append([]string(nil), v.TelegramTargetIDs...), BilibiliEnabled: v.BilibiliEnabled, BilibiliAccountID: v.BilibiliAccountID, BilibiliSeasonID: v.BilibiliSeasonID, BilibiliPartition: v.BilibiliPartition, BilibiliCopyright: v.BilibiliCopyright, BilibiliDTime: v.BilibiliDTime, BilibiliLine: v.BilibiliLine, BilibiliSubmit: v.BilibiliSubmit, BilibiliDynamic: v.BilibiliDynamic, BilibiliNoReprint: v.BilibiliNoReprint, AcfunEnabled: v.AcfunEnabled, AcfunAccountID: v.AcfunAccountID, OpenListEnabled: v.OpenListEnabled, OpenListTargetIDs: append([]string(nil), v.OpenListTargetIDs...), OpenListRemoteDir: v.OpenListRemoteDir, TitleTemplate: v.TitleTemplate, Description: v.Description, Tags: append([]string(nil), v.Tags...), Version: v.Version, UpdatedAt: v.UpdatedAt})
	}
	for _, v := range data.NotificationRules {
		state.NotificationRules = append(state.NotificationRules, storepkg.OpsNotificationRuleRow{ID: v.ID, Name: v.Name, Enabled: v.Enabled, EventTypes: append([]string(nil), v.EventTypes...), TargetIDs: append([]string(nil), v.TargetIDs...), UpdatedAt: v.UpdatedAt})
	}
	for _, v := range data.Integrations {
		state.Integrations = append(state.Integrations, storepkg.OpsIntegrationRow{Platform: string(v.Platform), Enabled: v.Enabled, UpdatedAt: v.UpdatedAt})
	}
	for _, v := range data.Failures {
		state.Failures = append(state.Failures, storepkg.OpsDeliveryFailureRow{ID: v.ID, RoomKey: v.RoomKey, Platform: string(v.Platform), AccountID: v.AccountID, AccountDisplayName: v.AccountDisplayName, Stage: v.Stage, ErrorCode: v.ErrorCode, NotificationStatus: v.NotificationStatus, OccurredAt: v.OccurredAt, Current: v.Current, ResolvedAt: v.ResolvedAt})
	}
	return state
}

func accountFileFromSQLiteState(state storepkg.OpsAccountState) accountStoreFile {
	data := accountStoreFile{SchemaVersion: state.SchemaVersion, Accounts: map[string]storedAccount{}, TelegramTargets: map[string]TelegramTarget{}, OpenListTargets: map[string]OpenListTarget{}, RoomRules: map[string]RoomDeliveryRule{}, NotificationRules: map[string]NotificationRule{}, Integrations: map[string]IntegrationSetting{}, Failures: []DeliveryFailure{}}
	for _, v := range state.Accounts {
		data.Accounts[v.ID] = storedAccount{ID: v.ID, Platform: AccountPlatform(v.Platform), DisplayName: v.DisplayName, Purpose: AccountPurpose(v.Purpose), Enabled: v.Enabled, Status: AccountStatus(v.Status), LastFailure: v.LastFailure, CooldownUntil: v.CooldownUntil, UpdatedAt: v.UpdatedAt, CredentialRef: v.CredentialRef, FailureStreak: v.FailureStreak}
	}
	for _, v := range state.TelegramTargets {
		data.TelegramTargets[v.ID] = TelegramTarget{ID: v.ID, Platform: AccountPlatform(v.Platform), ChatID: v.ChatID, DisplayName: v.DisplayName, Enabled: v.Enabled, Verification: TargetVerification(v.Verification), VerifiedAt: v.VerifiedAt, LastFailure: v.LastFailure, AdminAlert: v.AdminAlert, UpdatedAt: v.UpdatedAt}
	}
	for _, v := range state.OpenListTargets {
		data.OpenListTargets[v.ID] = OpenListTarget{ID: v.ID, DisplayName: v.DisplayName, BaseURL: v.BaseURL, PublicBaseURL: v.PublicBaseURL, MountPath: v.MountPath, AccountID: v.AccountID, VerifyMode: v.VerifyMode, MaxConcurrency: v.MaxConcurrency, Enabled: v.Enabled, UpdatedAt: v.UpdatedAt}
	}
	for _, v := range state.RoomRules {
		key := deliveryRuleStorageKey(AccountPlatform(v.SourcePlatform), v.RoomKey)
		data.RoomRules[key] = RoomDeliveryRule{RoomKey: v.RoomKey, SourcePlatform: AccountPlatform(v.SourcePlatform), PersonID: v.PersonID, SourceDisplayName: v.SourceDisplayName, TelegramEnabled: v.TelegramEnabled, TelegramTargetIDs: append([]string(nil), v.TelegramTargetIDs...), BilibiliEnabled: v.BilibiliEnabled, BilibiliAccountID: v.BilibiliAccountID, BilibiliSeasonID: v.BilibiliSeasonID, BilibiliPartition: v.BilibiliPartition, BilibiliCopyright: v.BilibiliCopyright, BilibiliDTime: v.BilibiliDTime, BilibiliLine: v.BilibiliLine, BilibiliSubmit: v.BilibiliSubmit, BilibiliDynamic: v.BilibiliDynamic, BilibiliNoReprint: v.BilibiliNoReprint, AcfunEnabled: v.AcfunEnabled, AcfunAccountID: v.AcfunAccountID, OpenListEnabled: v.OpenListEnabled, OpenListTargetIDs: append([]string(nil), v.OpenListTargetIDs...), OpenListRemoteDir: v.OpenListRemoteDir, TitleTemplate: v.TitleTemplate, Description: v.Description, Tags: append([]string(nil), v.Tags...), Version: v.Version, UpdatedAt: v.UpdatedAt}
	}
	for _, v := range state.NotificationRules {
		data.NotificationRules[v.ID] = NotificationRule{ID: v.ID, Name: v.Name, Enabled: v.Enabled, EventTypes: append([]string(nil), v.EventTypes...), TargetIDs: append([]string(nil), v.TargetIDs...), UpdatedAt: v.UpdatedAt}
	}
	for _, v := range state.Integrations {
		data.Integrations[v.Platform] = IntegrationSetting{Platform: AccountPlatform(v.Platform), Enabled: v.Enabled, UpdatedAt: v.UpdatedAt}
	}
	for _, v := range state.Failures {
		data.Failures = append(data.Failures, DeliveryFailure{ID: v.ID, RoomKey: v.RoomKey, Platform: AccountPlatform(v.Platform), AccountID: v.AccountID, AccountDisplayName: v.AccountDisplayName, Stage: v.Stage, ErrorCode: v.ErrorCode, NotificationStatus: v.NotificationStatus, OccurredAt: v.OccurredAt, Current: v.Current, ResolvedAt: v.ResolvedAt})
	}
	return data
}
