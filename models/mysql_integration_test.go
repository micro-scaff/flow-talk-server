package models

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
)

type integrationUpload struct{ *bytes.Reader }

func (integrationUpload) Close() error { return nil }

// TestMySQLConversationLifecycle 串联已迁移的 MySQL 测试库中的会话生命周期。
// 测试会检查库名，防止误写项目已有数据。
func TestMySQLConversationLifecycle(t *testing.T) {
	dsn := os.Getenv("FLOW_TALK_TEST_DSN")
	if dsn == "" {
		t.Skip("set FLOW_TALK_TEST_DSN to run the MySQL integration test")
	}
	cfg, err := mysqlDriver.ParseDSN(dsn)
	if err != nil || !strings.HasPrefix(cfg.DBName, "flow_talk_test") {
		t.Fatal("test DSN must select a database named flow_talk_test*")
	}
	if err := InitDB(MySQLConfig{DSN: dsn}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = CloseDB(); DB = nil })
	t.Setenv("FLOW_TALK_MEDIA_DIR", t.TempDir())

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	newUser := func(name string) User {
		t.Helper()
		user, err := CreateLocalUser(name+suffix, "fixture-password", name, "")
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	owner, member, outsider := newUser("owner"), newUser("member"), newUser("outsider")
	group, err := CreateGroupConversation(owner.ID, "integration group", "", []int64{member.ID}, "fixture-creation")
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := CreateGroupConversation(owner.ID, "integration group", "", []int64{member.ID}, "fixture-creation"); err != nil || duplicate.ID != group.ID {
		t.Fatalf("duplicated group: %+v %v", duplicate, err)
	}

	// 并发提交同一个幂等键时，两个调用共享同一条已提交的消息。
	var sends [2]SendMessageResult
	var sendErrs [2]error
	var wg sync.WaitGroup
	for i := range sends {
		wg.Go(func() {
			sends[i], sendErrs[i] = SendMessageWithResult(owner.ID, group.ID, "same-key", MessageTypeText, json.RawMessage(`{"text":"first % message"}`))
		})
	}
	wg.Wait()
	first := sends[0].Message
	if sendErrs[0] != nil || sendErrs[1] != nil || first.ID != sends[1].Message.ID || sends[0].Created == sends[1].Created {
		t.Fatalf("invalid idempotent results: %+v %v", sends, sendErrs)
	}
	if _, err := SendMessageWithResult(owner.ID, group.ID, "same-key", MessageTypeText, json.RawMessage(`{"text":"different"}`)); !errors.Is(err, ErrMessageIdempotencyConflict) {
		t.Fatalf("expected idempotency conflict, got %v", err)
	}
	second, err := SendMessage(owner.ID, group.ID, "second", MessageTypeText, json.RawMessage(`{"text":"second message"}`))
	if err != nil {
		t.Fatal(err)
	}
	var readErrs [2]error
	for i, id := range []int64{first.ID, second.ID} {
		wg.Go(func() {
			_, readErrs[i] = MarkConversationRead(member.ID, group.ID, id, id)
		})
	}
	wg.Wait()
	state, err := GetConversationUnreadState(member.ID, group.ID)
	if readErrs[0] != nil || readErrs[1] != nil || err != nil || state.LastReadMessageID != second.ID || state.UnreadCount != 0 {
		t.Fatalf("read cursor did not converge: %+v %v %v", state, readErrs, err)
	}
	receipts, err := ListMessageReceipts(member.ID, first.ID)
	if err != nil || len(receipts) != 1 || receipts[0].Status != MessageReceiptRead {
		t.Fatalf("read transaction did not write receipt: %+v %v", receipts, err)
	}
	t.Run("read receipt retries preserve existing read time", func(t *testing.T) {
		if err := MarkMessageUnread(second.ID, member.ID); err != nil {
			t.Fatal(err)
		}
		messageIDs := []int64{first.ID, second.ID}
		originalTime := time.Date(2001, time.January, 1, 0, 0, 0, 0, cfg.Loc)
		if err := DB.Model(&MessageReceipt{}).Where("user_id = ? AND message_id IN ?", member.ID, messageIDs).
			UpdateColumn("updated_at", originalTime).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := MarkConversationRead(member.ID, group.ID, second.ID, messageIDs...); err != nil {
			t.Fatal(err)
		}
		var updated []MessageReceipt
		if err := DB.Where("user_id = ? AND message_id IN ?", member.ID, messageIDs).Order("message_id").Find(&updated).Error; err != nil {
			t.Fatal(err)
		}
		if len(updated) != 2 || updated[0].Status != MessageReceiptRead || !updated[0].UpdatedAt.Equal(originalTime) ||
			updated[1].Status != MessageReceiptRead || !updated[1].UpdatedAt.After(originalTime) {
			t.Fatalf("expected stable read time and unread-to-read transition: %+v", updated)
		}
	})
	if matches, err := SearchMyMessages(member.ID, "%", 20); err != nil || len(matches) != 1 || matches[0].ID != first.ID {
		t.Fatalf("search should treat percent literally: %+v %v", matches, err)
	}
	if page, err := ListMessages(member.ID, group.ID, 0, 30, first.ID); err != nil || len(page.Items) != 2 || page.Items[1].ID != first.ID {
		t.Fatalf("invalid search target window: %+v %v", page, err)
	}

	if err := RecallMessage(owner.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	revised, err := GetConversationUnreadState(member.ID, group.ID)
	if err != nil || revised.LastMessageID != first.ID || revised.Revision <= state.Revision {
		t.Fatalf("recall must update summary with a newer revision: %+v %v", revised, err)
	}
	if page, err := ListMessageSnapshot(member.ID, group.ID, 0, 1, first.ID, []int64{first.ID, second.ID}); err != nil ||
		len(page.UnavailableIDs) != 1 || page.UnavailableIDs[0] != second.ID ||
		len(page.Items) != 1 || page.Items[0].ID != first.ID {
		t.Fatalf("incorrect message window or cache invalidation: %+v %v", page, err)
	}
	if _, err := ListMessages(outsider.ID, group.ID, 0, 30); !errors.Is(err, ErrMessageForbidden) {
		t.Fatalf("outsider retained history access: %v", err)
	}

	mockPNG := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if _, err := SaveUploadedResource(owner.ID, group.ID, ResourceTypeImage, ResourcePurposeAttachment,
		&multipart.FileHeader{Filename: "over-quota.png", Size: int64(len(mockPNG))}, integrationUpload{bytes.NewReader(mockPNG)}, 1); !errors.Is(err, ErrResourceQuota) {
		t.Fatalf("expected storage quota enforcement, got %v", err)
	}
	resource, err := SaveUploadedResource(owner.ID, group.ID, ResourceTypeImage, ResourcePurposeAttachment,
		&multipart.FileHeader{Filename: "fixture.png", Size: int64(len(mockPNG))}, integrationUpload{bytes.NewReader(mockPNG)})
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(resource.URL, resourceURLPrefix)
	if _, _, err := ResolveResourcePath(path, member.ID); !errors.Is(err, ErrMessageForbidden) {
		t.Fatalf("unattached file must only be visible to uploader: %v", err)
	}
	attachment, err := SendMessage(owner.ID, group.ID, "attachment", MessageTypeImage, json.RawMessage(fmt.Sprintf(`{"url":%q}`, resource.URL)))
	if err != nil {
		t.Fatal(err)
	}
	if _, public, err := ResolveResourcePath(path, member.ID); public || err != nil {
		t.Fatalf("member should see attached file: public=%v err=%v", public, err)
	}
	if err := RecallMessage(owner.ID, attachment.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ResolveResourcePath(path, member.ID); err == nil {
		t.Fatal("recalled media was still accessible")
	}

	for _, deviceID := range []string{"one", "two"} {
		if _, err := UpsertUserDevice(member.ID, json.RawMessage(fmt.Sprintf(`{"device_id":%q}`, deviceID))); err != nil {
			t.Fatal(err)
		}
	}
	if err := DeleteUserDevice(member.ID, "one"); err != nil {
		t.Fatal(err)
	}
	if devices, err := ListUserDevices(member.ID); err != nil || len(devices) != 1 || devices[0].DeviceID != "two" {
		t.Fatalf("deleting one device affected others: %+v %v", devices, err)
	}
	if newOwner, err := TransferGroupOwner(owner.ID, group.ID, member.ID); err != nil || newOwner.Role != MemberRoleOwner {
		t.Fatalf("transfer failed: %+v %v", newOwner, err)
	}
	if err := LeaveGroup(owner.ID, group.ID); err != nil {
		t.Fatal(err)
	}
}
