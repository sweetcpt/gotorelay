package telegram

import "gotobot/internal/scheduler/tasks"

type UserRef struct {
	Target tasks.Target
}

type IncomingMessage struct {
	ID    int
	Text  string
	Chat  tasks.Target
	From  tasks.Target
	Reply *tasks.Target
}
