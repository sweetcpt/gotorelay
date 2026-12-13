package ops

import "gotobot/internal/scheduler/tasks"

// UnifiedRouteProvider keeps legacy P3 routing as the fallback while allowing
// a saved source delivery rule to freeze explicit accounts, targets and naming.
type UnifiedRouteProvider struct {
	legacy   *P3ConfigStore
	accounts *AccountStore
}

func NewUnifiedRouteProvider(legacy *P3ConfigStore, accounts *AccountStore) *UnifiedRouteProvider {
	return &UnifiedRouteProvider{legacy: legacy, accounts: accounts}
}

// RouteSnapshot is retained for the existing Showroom recording API.
func (p *UnifiedRouteProvider) RouteSnapshot(group, room string) tasks.RouteSnapshot {
	return p.SourceRouteSnapshot(PlatformShowroom, group, room)
}

// SourceRouteSnapshot is the platform-aware entry point for new producers.
// X, Instagram and YouTube can use the same persisted delivery rules once
// their recording/upload ingress calls this method.
func (p *UnifiedRouteProvider) SourceRouteSnapshot(platform AccountPlatform, group, sourceAccountID string) tasks.RouteSnapshot {
	if !validPlatform(platform) {
		return tasks.RouteSnapshot{Version: tasks.P3SchemaVersion, Mode: tasks.RouteSerial, Deliveries: []tasks.DeliverySpec{}}
	}
	if p != nil && p.accounts != nil {
		if !p.accounts.PlatformEnabled(normalizeDeliverySourcePlatform(platform)) {
			return tasks.RouteSnapshot{Version: tasks.P3SchemaVersion, Mode: tasks.RouteSerial, Deliveries: []tasks.DeliverySpec{}}
		}
		if route, found := p.accounts.DeliveryRouteSnapshot(platform, sourceAccountID); found {
			return p.accounts.ApplyIntegrationGates(route)
		}
	}
	var route tasks.RouteSnapshot
	if p != nil && p.legacy != nil {
		route = p.legacy.RouteSnapshot(group, sourceAccountID)
	} else {
		route = tasks.DefaultRouteSnapshot()
	}
	if p != nil && p.accounts != nil {
		return p.accounts.ApplyIntegrationGates(route)
	}
	return route
}
