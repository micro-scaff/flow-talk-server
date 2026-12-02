package models

import "testing"

func TestOnlinePresenceReportsLastSeenInBothEndpoints(t *testing.T) {
	hub := NewWSHub()
	hub.Add(NewWSConnection(1, "fixture"))
	provider := NewHubPresenceProvider(hub)

	single, err := GetUserPresence(provider, 1)
	if err != nil || single.LastSeenAt == "" || single.LastSeenAt != single.LastActiveAt {
		t.Fatalf("invalid single presence: %+v %v", single, err)
	}

	batch, err := BatchUserPresence(provider, []int64{1})
	if err != nil || len(batch) != 1 || batch[0].LastSeenAt != single.LastSeenAt {
		t.Fatalf("single and batch presence disagree: %+v %v", batch, err)
	}
}
