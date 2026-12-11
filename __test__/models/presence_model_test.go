package models_test

import (
	"testing"

	"flow-talk/models"
)

func TestOnlinePresenceReportsLastSeenInBothEndpoints(t *testing.T) {
	hub := models.NewWSHub()
	hub.Add(models.NewWSConnection(1, "fixture"))
	provider := models.NewHubPresenceProvider(hub)

	single, err := models.GetUserPresence(provider, 1)
	if err != nil || single.LastSeenAt == "" || single.LastSeenAt != single.LastActiveAt {
		t.Fatalf("invalid single presence: %+v %v", single, err)
	}

	batch, err := models.BatchUserPresence(provider, []int64{1})
	if err != nil || len(batch) != 1 || batch[0].LastSeenAt != single.LastSeenAt {
		t.Fatalf("single and batch presence disagree: %+v %v", batch, err)
	}
}
