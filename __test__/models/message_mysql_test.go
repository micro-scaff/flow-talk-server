package models_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"flow-talk/models"
)

// TestMySQLMessageSearchAndHistoryPagination 验证搜索和历史的默认条数、上限及翻页游标。
func TestMySQLMessageSearchAndHistoryPagination(t *testing.T) {
	openMySQLTestDB(t)

	username := fmt.Sprintf("page-%d", time.Now().UnixNano())
	owner, err := models.CreateLocalUser(username, "fixture-password", "分页用例", "")
	if err != nil {
		t.Fatal(err)
	}
	group, err := models.CreateGroupConversation(owner.ID, "分页用例", "", nil)
	if err != nil {
		t.Fatal(err)
	}

	ids := make([]int64, 0, 101)
	for i := range 101 {
		message, err := models.SendMessage(owner.ID, group.ID, fmt.Sprintf("page-%d", i), models.MessageTypeText, json.RawMessage(`{"text":"pagination fixture"}`))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, message.ID)
	}
	slices.Reverse(ids)

	for _, test := range []struct {
		name  string
		limit int
		want  int
	}{
		{name: "default", limit: 0, want: 20},
		{name: "explicit", limit: 1, want: 1},
		{name: "maximum", limit: 101, want: 100},
	} {
		t.Run(test.name, func(t *testing.T) {
			matches, err := models.SearchConversationMessages(owner.ID, group.ID, "pagination", test.limit)
			if err != nil {
				t.Fatal(err)
			}
			want := ids[:test.want]
			assertMessageIDs(t, matches, want)

			page, err := models.ListMessages(owner.ID, group.ID, 0, test.limit)
			if err != nil {
				t.Fatal(err)
			}
			assertMessageIDs(t, page.Items, want)
			if !page.HasMore || page.NextBeforeID != want[len(want)-1] {
				t.Fatalf("expected next cursor at last item, got has_more=%v next_before_id=%d", page.HasMore, page.NextBeforeID)
			}
		})
	}

	t.Run("exclusive cursor reaches oldest message", func(t *testing.T) {
		before := ids[99]
		matches, err := models.SearchConversationMessages(owner.ID, group.ID, "pagination", 20, before)
		if err != nil {
			t.Fatal(err)
		}
		assertMessageIDs(t, matches, ids[100:])

		page, err := models.ListMessages(owner.ID, group.ID, before, 20)
		if err != nil {
			t.Fatal(err)
		}
		assertMessageIDs(t, page.Items, ids[100:])
		if page.HasMore || page.NextBeforeID != ids[100] {
			t.Fatalf("expected final page, got has_more=%v next_before_id=%d", page.HasMore, page.NextBeforeID)
		}
	})

	t.Run("rejects negative search cursor", func(t *testing.T) {
		if _, err := models.SearchConversationMessages(owner.ID, group.ID, "pagination", 20, -1); !errors.Is(err, models.ErrValidation) {
			t.Fatalf("expected validation error, got %v", err)
		}
	})
}

// assertMessageIDs 验证返回的消息与查询预期顺序一致。
func assertMessageIDs(t *testing.T, messages []models.MessageDTO, want []int64) {
	t.Helper()
	got := make([]int64, 0, len(messages))
	for _, message := range messages {
		got = append(got, message.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("message IDs = %v, want %v", got, want)
	}
}
