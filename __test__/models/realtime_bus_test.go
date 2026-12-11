package models_test

import (
	"reflect"
	"testing"

	"flow-talk/models"
)

func TestMemoryRealtimeBusPublishesConversationChanged(t *testing.T) {
	bus := models.NewMemoryRealtimeBus()
	want := models.ConversationChangedEvent{
		UserIDs: []int64{1, 2, 3},
		Change: models.ConversationChangedPayload{
			ConversationID: 16,
			ChangeType:     models.ConversationChangeMembers,
		},
	}

	var received models.ConversationChangedEvent
	if err := bus.SubscribeConversationChanged(func(event models.ConversationChangedEvent) {
		received = event
	}); err != nil {
		t.Fatalf("SubscribeConversationChanged() error = %v", err)
	}
	if err := bus.PublishConversationChanged(want); err != nil {
		t.Fatalf("PublishConversationChanged() error = %v", err)
	}

	if !reflect.DeepEqual(received, want) {
		t.Fatalf("received event = %#v, want %#v", received, want)
	}
}
