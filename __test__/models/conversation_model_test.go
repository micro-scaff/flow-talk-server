package models_test

import (
	"testing"

	"flow-talk/models"
)

func TestConversationToDetailDTOCountsOnlyActiveMembers(t *testing.T) {
	conversation := models.Conversation{ID: 16, Type: models.ConversationTypeGroup}
	members := []models.ConversationMember{
		{UserID: 1, Role: models.MemberRoleOwner, Status: models.MemberStatusActive},
		{UserID: 2, Role: models.MemberRoleMember, Status: models.MemberStatusActive},
		{UserID: 3, Role: models.MemberRoleMember, Status: models.MemberStatusLeft},
		{UserID: 4, Role: models.MemberRoleMember, Status: models.MemberStatusRemoved},
	}

	detail := conversation.ToDetailDTO(members)

	if detail.MemberCount != 2 {
		t.Fatalf("ToDetailDTO().MemberCount = %d, want 2", detail.MemberCount)
	}
	if len(detail.Members) != len(members) {
		t.Fatalf("len(ToDetailDTO().Members) = %d, want %d", len(detail.Members), len(members))
	}
}
