package tasks

import "fmt"

type PeerKind string

const (
	PeerUnknown PeerKind = "unknown"
	PeerUser    PeerKind = "user"
	PeerChat    PeerKind = "chat"
	PeerChannel PeerKind = "channel"
	PeerSelf    PeerKind = "self"
)

type Target struct {
	Kind       PeerKind `json:"kind"`
	ID         int64    `json:"id,omitempty"`
	AccessHash int64    `json:"access_hash,omitempty"`
	Username   string   `json:"username,omitempty"`
	Title      string   `json:"title,omitempty"`
	IsSelf     bool     `json:"is_self,omitempty"`
}

func (t Target) Key() string {
	return fmt.Sprintf("%s:%d:%d:%t", t.Kind, t.ID, t.AccessHash, t.IsSelf)
}

func (t Target) Empty() bool {
	return (t.Kind == "" || t.Kind == PeerUnknown) && t.ID == 0 && t.AccessHash == 0 && !t.IsSelf && t.Username == ""
}
