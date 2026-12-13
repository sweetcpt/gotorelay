package main

import (
	"strings"

	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/tasks"
)

func makeSourcePriority(rules []tasks.SourcePriorityRule, people []ops.Person) func(tasks.Task) int {
	type sourceKey struct{ site, account string }
	key := func(site, account string) sourceKey {
		return sourceKey{strings.ToLower(strings.TrimSpace(site)), strings.ToLower(strings.TrimSpace(account))}
	}
	bindings := make(map[sourceKey]string)
	for _, person := range people {
		if !person.Enabled {
			continue
		}
		for _, binding := range person.Bindings {
			if !binding.Enabled {
				continue
			}
			source := key(binding.Platform, binding.AccountID)
			if other, known := bindings[source]; known && other != person.ID {
				bindings[source] = ""
			} else {
				bindings[source] = person.ID
			}
		}
	}
	return func(task tasks.Task) int {
		if task.Kind != tasks.KindGet && task.Kind != tasks.KindTag &&
			(task.Kind != tasks.KindForward || len(task.MediaPaths) == 0) {
			return 0
		}
		source := task.RoutingSource()
		if platform := ops.RouteSourcePlatform(source); platform != "" {
			source.Site = string(platform)
		}
		return tasks.MatchSourcePriority(rules, source, bindings[key(source.Site, source.Account)])
	}
}
