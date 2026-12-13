package main

import (
	"testing"

	"gotobot/internal/server/ops"
	"gotobot/internal/scheduler/tasks"
)

func TestSourcePriorityUsesCanonicalYouTubeBinding(t *testing.T) {
	rank := makeSourcePriority([]tasks.SourcePriorityRule{
		{Site: "youtube", Priority: 2},
		{Site: "youtube", PersonID: "person-a", Priority: 8},
	}, []ops.Person{{
		ID: "person-a", Enabled: true,
		Bindings: []ops.PersonSourceBinding{{Platform: "youtube", AccountID: "UC-TEST", Enabled: true}},
	}})
	for _, test := range []struct {
		task tasks.Task
		want int
	}{
		{tasks.Task{Kind: tasks.KindGet, Source: tasks.RouteSource{Site: "youtube", Account: "UC-TEST"}}, 8},
		{tasks.Task{Kind: tasks.KindGet, URL: "https://www.youtube.com/watch?v=example"}, 2},
		{tasks.Task{Kind: tasks.KindForward, Text: "notice", Source: tasks.RouteSource{Site: "youtube", Account: "UC-TEST"}}, 0},
	} {
		if got := rank(test.task); got != test.want {
			t.Errorf("task=%+v rank=%d want=%d", test.task, got, test.want)
		}
	}
}
