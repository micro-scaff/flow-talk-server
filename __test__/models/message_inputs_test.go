package models_test

import (
	"errors"
	"strings"
	"testing"

	"flow-talk/models"
)

// TestMessageSearchRejectsInvalidInputs 验证搜索在查询数据库前拒绝无效输入。
func TestMessageSearchRejectsInvalidInputs(t *testing.T) {
	tooLong := strings.Repeat("话", 129)
	for _, test := range []struct {
		name   string
		search func() ([]models.MessageDTO, error)
	}{
		{"blank conversation keyword", func() ([]models.MessageDTO, error) {
			return models.SearchConversationMessages(1, 1, " \t", 20)
		}},
		{"long conversation keyword", func() ([]models.MessageDTO, error) {
			return models.SearchConversationMessages(1, 1, tooLong, 20)
		}},
		{"blank global keyword", func() ([]models.MessageDTO, error) {
			return models.SearchMyMessages(1, " \t", 20)
		}},
		{"long global keyword", func() ([]models.MessageDTO, error) {
			return models.SearchMyMessages(1, tooLong, 20)
		}},
		{"invalid global user", func() ([]models.MessageDTO, error) {
			return models.SearchMyMessages(0, "keyword", 20)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.search(); !errors.Is(err, models.ErrValidation) {
				t.Fatalf("expected validation error, got %v", err)
			}
		})
	}
}

// TestMessageSnapshotRejectsInvalidArguments 验证历史查询拒绝无效游标及过量缓存 ID。
func TestMessageSnapshotRejectsInvalidArguments(t *testing.T) {
	for _, test := range []struct {
		name   string
		before int64
		around int64
		known  []int64
	}{
		{name: "negative before cursor", before: -1},
		{name: "negative around cursor", around: -1},
		{name: "both cursors", before: 2, around: 1},
		{name: "too many known IDs", known: make([]int64, 1001)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := models.ListMessageSnapshot(1, 1, test.before, 20, test.around, test.known); !errors.Is(err, models.ErrValidation) {
				t.Fatalf("expected validation error, got %v", err)
			}
		})
	}
}
