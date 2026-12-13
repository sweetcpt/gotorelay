package telegram

import "gotobot/internal/scheduler/tasks"

type UserRef struct {
	Target tasks.Target
}

type IncomingMessage struct {
	Text  string
	Chat  tasks.Target
	From  tasks.Target
	Reply *tasks.Target
}
