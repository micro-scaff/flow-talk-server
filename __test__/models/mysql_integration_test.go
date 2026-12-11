package models_test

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

	"flow-talk/models"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
)

type integrationUpload struct{ *bytes.Reader }

func (integrationUpload) Close() error { return nil }

// openMySQLTestDB 连接已迁移的专用测试库，避免误写项目已有数据。
func openMySQLTestDB(t *testing.T) *mysqlDriver.Config {
	t.Helper()
	dsn := os.Getenv("FLOW_TALK_TEST_DSN")
	if dsn == "" {
		t.Skip("set FLOW_TALK_TEST_DSN to run the MySQL integration test")
	}
	cfg, err := mysqlDriver.ParseDSN(dsn)
	if err != nil || !strings.HasPrefix(cfg.DBName, "flow_talk_test") {
		t.Fatal("test DSN must select a database named flow_talk_test*")
	}
	if err := models.InitDB(models.MySQLConfig{DSN: dsn}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = models.CloseDB(); models.DB = nil })
	return cfg
}

// TestMySQLConversationLifecycle 串联已迁移的 MySQL 测试库中的会话生命周期。
func TestMySQLConversationLifecycle(t *testing.T) {
	cfg := openMySQLTestDB(t)
	t.Setenv("FLOW_TALK_MEDIA_DIR", t.TempDir())

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	newUser := func(name string) models.User {
		t.Helper()
		user, err := models.CreateLocalUser(name+suffix, "fixture-password", name, "")
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	owner, member, outsider := newUser("owner"), newUser("member"), newUser("outsider")
	group, err := models.CreateGroupConversation(owner.ID, "integration group", "", []int64{member.ID}, "fixture-creation")
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := models.CreateGroupConversation(owner.ID, "integration group", "", []int64{member.ID}, "fixture-creation"); err != nil || duplicate.ID != group.ID {
		t.Fatalf("duplicated group: %+v %v", duplicate, err)
	}

	// 并发提交同一个幂等键时，两个调用共享同一条已提交的消息。
	var sends [2]models.SendMessageResult
	var sendErrs [2]error
	var wg sync.WaitGroup
	for i := range sends {
		wg.Go(func() {
			sends[i], sendErrs[i] = models.SendMessageWithResult(owner.ID, group.ID, "same-key", models.MessageTypeText, json.RawMessage(`{"text":"first % message"}`))
		})
	}
	wg.Wait()
	first := sends[0].Message
	if sendErrs[0] != nil || sendErrs[1] != nil || first.ID != sends[1].Message.ID || sends[0].Created == sends[1].Created {
		t.Fatalf("invalid idempotent results: %+v %v", sends, sendErrs)
	}
	if _, err := models.SendMessageWithResult(owner.ID, group.ID, "same-key", models.MessageTypeText, json.RawMessage(`{"text":"different"}`)); !errors.Is(err, models.ErrMessageIdempotencyConflict) {
		t.Fatalf("expected idempotency conflict, got %v", err)
	}
	second, err := models.SendMessage(owner.ID, group.ID, "second", models.MessageTypeText, json.RawMessage(`{"text":"second message"}`))
	if err != nil {
		t.Fatal(err)
	}
	var readErrs [2]error
	for i, id := range []int64{first.ID, second.ID} {
		wg.Go(func() {
			_, readErrs[i] = models.MarkConversationRead(member.ID, group.ID, id, id)
		})
	}
	wg.Wait()
	state, err := models.GetConversationUnreadState(member.ID, group.ID)
	if readErrs[0] != nil || readErrs[1] != nil || err != nil || state.LastReadMessageID != second.ID || state.UnreadCount != 0 {
		t.Fatalf("read cursor did not converge: %+v %v %v", state, readErrs, err)
	}
	receipts, err := models.ListMessageReceipts(member.ID, first.ID)
	if err != nil || len(receipts) != 1 || receipts[0].Status != models.MessageReceiptRead {
		t.Fatalf("read transaction did not write receipt: %+v %v", receipts, err)
	}
	t.Run("read receipt retries preserve existing read time", func(t *testing.T) {
		if err := models.MarkMessageUnread(second.ID, member.ID); err != nil {
			t.Fatal(err)
		}
		messageIDs := []int64{first.ID, second.ID}
		originalTime := time.Date(2001, time.January, 1, 0, 0, 0, 0, cfg.Loc)
		if err := models.DB.Model(&models.MessageReceipt{}).Where("user_id = ? AND message_id IN ?", member.ID, messageIDs).
			UpdateColumn("updated_at", originalTime).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := models.MarkConversationRead(member.ID, group.ID, second.ID, messageIDs...); err != nil {
			t.Fatal(err)
		}
		var updated []models.MessageReceipt
		if err := models.DB.Where("user_id = ? AND message_id IN ?", member.ID, messageIDs).Order("message_id").Find(&updated).Error; err != nil {
			t.Fatal(err)
		}
		if len(updated) != 2 || updated[0].Status != models.MessageReceiptRead || !updated[0].UpdatedAt.Equal(originalTime) ||
			updated[1].Status != models.MessageReceiptRead || !updated[1].UpdatedAt.After(originalTime) {
			t.Fatalf("expected stable read time and unread-to-read transition: %+v", updated)
		}
	})
	if matches, err := models.SearchMyMessages(member.ID, "%", 20); err != nil || len(matches) != 1 || matches[0].ID != first.ID {
		t.Fatalf("search should treat percent literally: %+v %v", matches, err)
	}
	if page, err := models.ListMessages(member.ID, group.ID, 0, 30, first.ID); err != nil || len(page.Items) != 2 || page.Items[1].ID != first.ID {
		t.Fatalf("invalid search target window: %+v %v", page, err)
	}

	if err := models.RecallMessage(owner.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	revised, err := models.GetConversationUnreadState(member.ID, group.ID)
	if err != nil || revised.LastMessageID != first.ID || revised.Revision <= state.Revision {
		t.Fatalf("recall must update summary with a newer revision: %+v %v", revised, err)
	}
	if page, err := models.ListMessageSnapshot(member.ID, group.ID, 0, 1, first.ID, []int64{first.ID, second.ID}); err != nil ||
		len(page.UnavailableIDs) != 1 || page.UnavailableIDs[0] != second.ID ||
		len(page.Items) != 1 || page.Items[0].ID != first.ID {
		t.Fatalf("incorrect message window or cache invalidation: %+v %v", page, err)
	}
	if _, err := models.ListMessages(outsider.ID, group.ID, 0, 30); !errors.Is(err, models.ErrMessageForbidden) {
		t.Fatalf("outsider retained history access: %v", err)
	}

	mockPNG := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if _, err := models.SaveUploadedResource(owner.ID, group.ID, models.ResourceTypeImage, models.ResourcePurposeAttachment,
		&multipart.FileHeader{Filename: "over-quota.png", Size: int64(len(mockPNG))}, integrationUpload{bytes.NewReader(mockPNG)}, 1); !errors.Is(err, models.ErrResourceQuota) {
		t.Fatalf("expected storage quota enforcement, got %v", err)
	}
	resource, err := models.SaveUploadedResource(owner.ID, group.ID, models.ResourceTypeImage, models.ResourcePurposeAttachment,
		&multipart.FileHeader{Filename: "fixture.png", Size: int64(len(mockPNG))}, integrationUpload{bytes.NewReader(mockPNG)})
	if err != nil {
		t.Fatal(err)
	}
	path, ok := strings.CutPrefix(resource.URL, "/api/static/")
	if !ok {
		t.Fatalf("unexpected public resource route: %q", resource.URL)
	}
	if _, _, err := models.ResolveResourcePath(path, member.ID); !errors.Is(err, models.ErrMessageForbidden) {
		t.Fatalf("unattached file must only be visible to uploader: %v", err)
	}
	attachment, err := models.SendMessage(owner.ID, group.ID, "attachment", models.MessageTypeImage, json.RawMessage(fmt.Sprintf(`{"url":%q}`, resource.URL)))
	if err != nil {
		t.Fatal(err)
	}
	if _, public, err := models.ResolveResourcePath(path, member.ID); public || err != nil {
		t.Fatalf("member should see attached file: public=%v err=%v", public, err)
	}
	if err := models.RecallMessage(owner.ID, attachment.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := models.ResolveResourcePath(path, member.ID); err == nil {
		t.Fatal("recalled media was still accessible")
	}

	for _, deviceID := range []string{"one", "two"} {
		if _, err := models.UpsertUserDevice(member.ID, json.RawMessage(fmt.Sprintf(`{"device_id":%q}`, deviceID))); err != nil {
			t.Fatal(err)
		}
	}
	if err := models.DeleteUserDevice(member.ID, "one"); err != nil {
		t.Fatal(err)
	}
	if devices, err := models.ListUserDevices(member.ID); err != nil || len(devices) != 1 || devices[0].DeviceID != "two" {
		t.Fatalf("deleting one device affected others: %+v %v", devices, err)
	}
	if newOwner, err := models.TransferGroupOwner(owner.ID, group.ID, member.ID); err != nil || newOwner.Role != models.MemberRoleOwner {
		t.Fatalf("transfer failed: %+v %v", newOwner, err)
	}
	if err := models.LeaveGroup(owner.ID, group.ID); err != nil {
		t.Fatal(err)
	}
}
