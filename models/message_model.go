package models

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

const (
	// MessageTypeText 是普通文本消息。
	MessageTypeText = "text"
	// MessageTypeImage 是图片消息，v3 只保存图片 URL 和基础元数据。
	MessageTypeImage = "image"
	// MessageTypeFile 是文件消息，v3 只保存文件 URL 和基础元数据。
	MessageTypeFile = "file"
	// MessageTypeSystem 预留给服务端系统消息，普通 HTTP 发送接口不允许客户端提交。
	MessageTypeSystem = "system"

	// MessageStatusNormal 表示消息正常展示。
	MessageStatusNormal = "normal"
	// MessageStatusRecalled 表示发送者已撤回，消息内容仍保留在数据库中。
	MessageStatusRecalled = "recalled"
)

const (
	defaultMessagePageLimit = 20
	maxMessagePageLimit     = 100
	maxClientMsgIDRunes     = 64
)

var (
	// ErrMessageNotFound 表示消息不存在。
	ErrMessageNotFound = errors.New("消息不存在")
	// ErrInvalidMessageType 表示消息类型不在当前版本允许范围内。
	ErrInvalidMessageType = errors.New("无效消息类型")
	// ErrInvalidMessageContent 表示 content JSON 结构不符合消息类型要求。
	ErrInvalidMessageContent = errors.New("无效消息内容")
	// ErrMessageForbidden 表示当前用户不是会话 active 成员，不能操作消息。
	ErrMessageForbidden = errors.New("无权操作该消息")
	// ErrReadCursorInvalid 表示已读游标不属于当前会话。
	ErrReadCursorInvalid = errors.New("无效已读游标")
	// ErrMessageIdempotencyConflict 表示同一发送者尝试用相同请求键提交不同消息。
	ErrMessageIdempotencyConflict = errors.New("发送请求标识已用于其他消息")
	errMessageInsertRace          = errors.New("消息已被并发写入")
)

// Message 映射 messages 表。所有单聊和群聊消息统一存在这里。
type Message struct {
	ID             int64           `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	ConversationID int64           `gorm:"column:conversation_id" json:"conversation_id"`
	SenderID       int64           `gorm:"column:sender_id" json:"sender_id"`
	ClientMsgID    string          `gorm:"column:client_msg_id" json:"client_msg_id"`
	MessageType    string          `gorm:"column:message_type" json:"message_type"`
	Content        json.RawMessage `gorm:"column:content" json:"content"`
	Status         string          `gorm:"column:status" json:"status"`
	SentAt         time.Time       `gorm:"column:sent_at" json:"sent_at"`
	CreatedAt      time.Time       `gorm:"column:created_at" json:"created_at"`
}

func (Message) TableName() string {
	return "messages"
}

// MessageDTO 是消息接口对外返回的结构。
// 当前版本只返回正常消息，状态固定为 normal。
type MessageDTO struct {
	ID             int64           `json:"id"`
	ConversationID int64           `json:"conversation_id"`
	SenderID       int64           `json:"sender_id"`
	ClientMsgID    string          `json:"client_msg_id,omitempty"`
	MessageType    string          `json:"message_type"`
	Content        json.RawMessage `json:"content"`
	Status         string          `json:"status"`
	SentAt         string          `json:"sent_at"`
}

// SendMessageResult 表示一次发送请求的结果。
// Created 用于区分真正新写入的消息和 client_msg_id 幂等命中的旧消息。
type SendMessageResult struct {
	Message MessageDTO
	Created bool
}

// MessagePageDTO 是历史消息分页响应。
// NextBeforeID 使用当前页最后一条消息 ID，客户端下一页传 before_id 即可继续向前翻。
type MessagePageDTO struct {
	Items          []MessageDTO `json:"items"`
	NextBeforeID   int64        `json:"next_before_id"`
	HasMore        bool         `json:"has_more"`
	UnavailableIDs []int64      `json:"unavailable_ids,omitempty"`
}

// SendMessage 写入消息，并同步更新会话最后消息。
// 这个方法是 HTTP 发送和后续 WebSocket 发送的共同入口，避免两套入库逻辑分叉。
func SendMessage(senderID int64, conversationID int64, clientMsgID string, messageType string, content json.RawMessage) (MessageDTO, error) {
	result, err := SendMessageWithResult(senderID, conversationID, clientMsgID, messageType, content)
	if err != nil {
		return MessageDTO{}, err
	}
	return result.Message, nil
}

// SendMessageWithResult 写入消息，并返回该请求是否真正创建了新消息。
// HTTP 重试或 WebSocket ack 超时后的兜底发送可能命中同一个 client_msg_id；
// 这类幂等请求应返回已有消息，但不应再次触发实时投递。
func SendMessageWithResult(senderID int64, conversationID int64, clientMsgID string, messageType string, content json.RawMessage) (SendMessageResult, error) {
	clientMsgID = strings.TrimSpace(clientMsgID)
	messageType = strings.TrimSpace(messageType)
	if senderID <= 0 || conversationID <= 0 || clientMsgID == "" ||
		utf8.RuneCountInString(clientMsgID) > maxClientMsgIDRunes {
		return SendMessageResult{}, ErrValidation
	}
	if err := validateMessageContent(messageType, content); err != nil {
		return SendMessageResult{}, err
	}

	var saved Message
	created := false
	err := DB.Transaction(func(tx *gorm.DB) error {
		// 先锁会话，再分配消息 ID。这样同一会话不会出现小 ID 晚于大 ID 提交，
		// 也不会在成员移除事务已生效后继续使用旧的 active 权限。
		if _, err := lockConversation(tx, conversationID); err != nil {
			return err
		}
		// 发送消息前必须确认发送者仍是 active 成员。
		if _, err := ensureActiveMemberWithDB(tx, senderID, conversationID); err != nil {
			return err
		}

		// client_msg_id 用于客户端重试幂等；已有消息直接返回。
		existing, err := findMessageByClientMsgIDWithDB(tx, senderID, clientMsgID)
		if err == nil {
			if !matchesMessageRequest(existing, conversationID, messageType, content) {
				return ErrMessageIdempotencyConflict
			}
			saved = existing
			created = false
			return nil
		}
		if !errors.Is(err, ErrMessageNotFound) {
			return err
		}

		message := Message{
			ConversationID: conversationID,
			SenderID:       senderID,
			ClientMsgID:    clientMsgID,
			MessageType:    messageType,
			Content:        content,
			Status:         MessageStatusNormal,
			SentAt:         time.Now(),
		}
		if err := tx.Create(&message).Error; err != nil {
			if isDuplicateKey(err) {
				// 不同会话仍可能同时竞争发送者级别的唯一键。回滚后用新快照识别胜出请求。
				return errMessageInsertRace
			}
			return err
		}

		if err := bindMessageResource(tx, message); err != nil {
			return err
		}
		updates := map[string]any{
			"last_message_id": message.ID,
			"last_message_at": message.SentAt,
			"state_revision":  gorm.Expr("state_revision + 1"),
		}
		// 持有会话锁期间，当前消息是最后一条正常消息。
		if err := tx.Model(&Conversation{}).
			Where("id = ?", conversationID).
			Updates(updates).Error; err != nil {
			return err
		}
		saved = message
		created = true
		return nil
	})
	if errors.Is(err, errMessageInsertRace) {
		saved, err = findMessageByClientMsgIDWithDB(DB, senderID, clientMsgID)
		if err == nil && !matchesMessageRequest(saved, conversationID, messageType, content) {
			err = ErrMessageIdempotencyConflict
		}
	}
	if err != nil {
		return SendMessageResult{}, fmt.Errorf("发送消息失败: %w", err)
	}
	return SendMessageResult{
		Message: saved.ToDTO(),
		Created: created,
	}, nil
}

// matchesMessageRequest 比较业务内容。MySQL JSON 会规范化键顺序和空白，
// 因此不能直接按字节判断客户端原始 JSON 是否相同。
func matchesMessageRequest(saved Message, conversationID int64, messageType string, content json.RawMessage) bool {
	if saved.ConversationID != conversationID || saved.MessageType != messageType {
		return false
	}
	var existing, incoming any
	for _, item := range []struct {
		raw    json.RawMessage
		target *any
	}{{saved.Content, &existing}, {content, &incoming}} {
		decoder := json.NewDecoder(bytes.NewReader(item.raw))
		decoder.UseNumber()
		if err := decoder.Decode(item.target); err != nil {
			return false
		}
	}
	return reflect.DeepEqual(existing, incoming)
}

// ListMessages 按消息 ID 游标分页查询历史消息。
func ListMessages(userID int64, conversationID int64, beforeID int64, limit int, aroundIDs ...int64) (MessagePageDTO, error) {
	aroundID := int64(0)
	if len(aroundIDs) > 0 {
		aroundID = aroundIDs[0]
	}
	return ListMessageSnapshot(userID, conversationID, beforeID, limit, aroundID, nil)
}

// ListMessageSnapshot 从同一数据库快照读取成员权限、历史窗口和失效的缓存消息。
func ListMessageSnapshot(userID, conversationID, beforeID int64, limit int, aroundID int64, knownIDs []int64) (MessagePageDTO, error) {
	if beforeID < 0 || aroundID < 0 || (aroundID > 0 && beforeID > 0) || len(knownIDs) > 1000 {
		return MessagePageDTO{}, ErrValidation
	}
	var page MessagePageDTO
	err := DB.Transaction(func(tx *gorm.DB) error {
		if _, err := ensureActiveMemberWithDB(tx, userID, conversationID); err != nil {
			return err
		}
		var err error
		page, err = listMessagePage(tx, conversationID, beforeID, limit, aroundID)
		if err != nil {
			return err
		}
		page.UnavailableIDs, err = listUnavailableMessageIDs(tx, conversationID, knownIDs)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return page, err
}

func listMessagePage(tx *gorm.DB, conversationID, beforeID int64, limit int, aroundID int64) (MessagePageDTO, error) {
	pageLimit := normalizeMessagePageLimit(limit)
	// 多查 1 条用于判断 has_more，不需要额外 COUNT。
	// 聊天历史通常只关心“是否还有上一页”，COUNT 大表成本更高。
	queryLimit := pageLimit + 1

	query := tx.Model(&Message{}).Where("conversation_id = ? AND status = ?", conversationID, MessageStatusNormal)
	if beforeID > 0 {
		query = query.Where("id < ?", beforeID)
	}

	// 搜索定位窗口以目标消息为中心，避免用户必须连续加载多页才能找到命中。
	var following []Message
	if aroundID > 0 {
		target := aroundID
		var count int64
		if err := query.Session(&gorm.Session{}).Where("id = ?", target).Count(&count).Error; err != nil {
			return MessagePageDTO{}, err
		}
		if count == 0 {
			return MessagePageDTO{}, ErrMessageNotFound
		}
		if err := query.Session(&gorm.Session{}).Where("id > ?", target).Order("id asc").Limit(pageLimit / 2).Find(&following).Error; err != nil {
			return MessagePageDTO{}, err
		}
		query = query.Where("id <= ?", target)
		queryLimit -= len(following)
	}
	var messages []Message
	if err := query.Order("id desc").Limit(queryLimit).Find(&messages).Error; err != nil {
		return MessagePageDTO{}, fmt.Errorf("查询历史消息失败: %w", err)
	}

	hasMore := len(messages) >= queryLimit
	if hasMore {
		messages = messages[:queryLimit-1]
	}
	for _, message := range following {
		messages = append(messages, message)
	}
	// 窗口查询的后半部分按升序取距离最近的消息，再恢复约定的降序输出。
	sort.Slice(messages, func(i, j int) bool { return messages[i].ID > messages[j].ID })

	// 数据库按 id desc 取最近消息，接口保持这个顺序返回；
	// 前端如需从旧到新展示，可以在本地按 id 升序排列。
	items := make([]MessageDTO, 0, len(messages))
	var nextBeforeID int64
	for _, message := range messages {
		items = append(items, message.ToDTO())
		nextBeforeID = message.ID
	}

	return MessagePageDTO{
		Items:        items,
		NextBeforeID: nextBeforeID,
		HasMore:      hasMore,
	}, nil
}

// listUnavailableMessageIDs 校准客户端已经缓存的分页。撤回通知可能在离线期间丢失，
// 客户端回传已缓存的 ID 后，服务端返回当前不再可见的记录，而无需重新下载各页正文。
func listUnavailableMessageIDs(tx *gorm.DB, conversationID int64, knownIDs []int64) ([]int64, error) {
	positive := uniquePositiveIDs(knownIDs)
	if len(positive) == 0 {
		return nil, nil
	}
	var visible []int64
	if err := tx.Model(&Message{}).Where("conversation_id = ? AND status = ? AND id IN ?", conversationID, MessageStatusNormal, positive).
		Pluck("id", &visible).Error; err != nil {
		return nil, err
	}
	present := make(map[int64]struct{}, len(visible))
	for _, id := range visible {
		present[id] = struct{}{}
	}
	var unavailable []int64
	for _, id := range positive {
		if _, ok := present[id]; !ok {
			unavailable = append(unavailable, id)
		}
	}
	return unavailable, nil
}

// RecallMessage 软撤回消息：数据库保留消息正文，只把状态标记为 recalled。
// 当前版本只允许发送者本人撤回自己的正常消息；接口、搜索和未读统计只展示 normal 消息。
func RecallMessage(userID int64, messageID int64) error {
	if userID <= 0 || messageID <= 0 {
		return ErrValidation
	}

	// 第一次查询只定位会话。锁定会话后重新读取消息和成员，避免沿用旧的状态。
	initial, err := FindMessageByID(messageID)
	if err != nil {
		return err
	}
	err = DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockConversation(tx, initial.ConversationID); err != nil {
			return err
		}

		message, err := findMessageByIDWithDB(tx, messageID)
		if err != nil {
			return err
		}

		if _, err := ensureActiveMemberWithDB(tx, userID, message.ConversationID); err != nil {
			return err
		}

		if message.SenderID != userID {
			return ErrMessageForbidden
		}

		if message.Status == MessageStatusRecalled {
			return nil
		}

		if message.Status != MessageStatusNormal {
			return ErrValidation
		}

		if err := tx.Model(&Message{}).
			Where("id = ? AND status = ?", message.ID, MessageStatusNormal).
			Update("status", MessageStatusRecalled).Error; err != nil {
			return err
		}

		if err := refreshConversationLastMessageAfterRecall(tx, message); err != nil {
			return err
		}
		// 撤回任意消息都可能影响未读计数，即使会话摘要指向的消息没有变化。
		if err := advanceConversationRevision(tx, message.ConversationID); err != nil {
			return err
		}
		return recordConversationAudit(tx, message.ConversationID, userID, messageID, "message_recalled")
	})
	if err != nil {
		return fmt.Errorf("撤回消息失败: %w", err)
	}
	return nil
}

// MarkConversationRead 更新当前用户在会话中的已读游标。
func MarkConversationRead(userID int64, conversationID int64, lastReadMessageID int64, receiptIDs ...int64) (ConversationUnreadStateDTO, error) {
	if userID <= 0 || conversationID <= 0 || lastReadMessageID <= 0 || len(receiptIDs) > maxMessagePageLimit {
		return ConversationUnreadStateDTO{}, ErrValidation
	}

	var state ConversationUnreadStateDTO
	err := DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockConversation(tx, conversationID); err != nil {
			return err
		}
		if _, err := ensureActiveMemberWithDB(tx, userID, conversationID); err != nil {
			return err
		}

		message, err := findMessageByIDWithDB(tx, lastReadMessageID)
		if err != nil {
			return err
		}
		if message.ConversationID != conversationID {
			// 已读游标必须属于当前会话，不能用其它会话的消息 ID 推进游标。
			return ErrReadCursorInvalid
		}

		// 条件更新使游标只向前移动，并确保无权限记录不会被意外更新。
		update := tx.Model(&ConversationMember{}).
			Where("conversation_id = ? AND user_id = ? AND status = ? AND (last_read_message_id IS NULL OR last_read_message_id < ?)",
				conversationID, userID, MemberStatusActive, lastReadMessageID).
			Updates(map[string]any{"last_read_message_id": lastReadMessageID, "last_read_at": time.Now()})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 0 {
			if err := advanceConversationRevision(tx, conversationID); err != nil {
				return err
			}
		}
		// 只为已展示且尚未标记已读的正常消息写回执，重试保留原已读时间。
		if len(receiptIDs) > 0 {
			if err := tx.Exec(`INSERT INTO message_receipts (message_id, user_id, status, updated_at)
     SELECT messages.id, ?, ?, NOW() FROM messages
     LEFT JOIN message_receipts AS existing
       ON existing.message_id = messages.id AND existing.user_id = ? AND existing.status = ?
     WHERE messages.conversation_id = ? AND messages.status = ? AND messages.sender_id <> ?
       AND messages.id <= ? AND messages.id IN ? AND existing.id IS NULL
     ON DUPLICATE KEY UPDATE
       updated_at = IF(message_receipts.status = ?, message_receipts.updated_at, NOW()), status = ?`,
				userID, MessageReceiptRead, userID, MessageReceiptRead,
				conversationID, MessageStatusNormal, userID, lastReadMessageID, receiptIDs,
				MessageReceiptRead, MessageReceiptRead).Error; err != nil {
				return err
			}
		}
		state, err = getConversationUnreadState(tx, userID, conversationID)
		return err
	})
	if err != nil {
		return ConversationUnreadStateDTO{}, fmt.Errorf("标记已读失败: %w", err)
	}
	return state, nil
}

// FindMessageByID 根据消息 ID 查询消息。
func FindMessageByID(messageID int64) (Message, error) {
	return findMessageByIDWithDB(DB, messageID)
}

func refreshConversationLastMessageAfterRecall(db *gorm.DB, recalledMessage Message) error {
	var conversation Conversation
	err := db.Select("id", "last_message_id").
		First(&conversation, recalledMessage.ConversationID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrConversationNotFound
	}
	if err != nil {
		return fmt.Errorf("查询会话失败: %w", err)
	}

	if int64Value(conversation.LastMessageID) != recalledMessage.ID {
		return nil
	}

	var previousMessage Message
	err = db.Where("conversation_id = ? AND status = ? AND id < ?", recalledMessage.ConversationID, MessageStatusNormal, recalledMessage.ID).
		Order("id desc").
		Limit(1).
		Find(&previousMessage).Error
	if err != nil {
		return fmt.Errorf("查询上一条正常消息失败: %w", err)
	}

	updates := map[string]any{}
	if previousMessage.ID > 0 {
		updates["last_message_id"] = previousMessage.ID
		updates["last_message_at"] = previousMessage.SentAt
	} else {
		updates["last_message_id"] = nil
		updates["last_message_at"] = nil
	}

	if err := db.Model(&Conversation{}).
		Where("id = ?", recalledMessage.ConversationID).
		Updates(updates).Error; err != nil {
		return fmt.Errorf("更新会话最后消息失败: %w", err)
	}
	return nil
}

// EnsureMessageAccess 复用会话 active 成员校验，并把错误转换到消息领域。
func EnsureMessageAccess(userID int64, conversationID int64) error {
	if _, err := EnsureActiveMember(userID, conversationID); err != nil {
		if errors.Is(err, ErrConversationForbidden) {
			return ErrMessageForbidden
		}
		return err
	}
	return nil
}

// ToDTO 把消息数据库模型转换成接口输出模型。
func (m Message) ToDTO() MessageDTO {
	// 幂等重试可能返回已撤回状态，应返回消息标识而不能重新显示原正文。
	if m.Status == MessageStatusRecalled {
		m.Content = nil
	}
	return MessageDTO{
		ID:             m.ID,
		ConversationID: m.ConversationID,
		SenderID:       m.SenderID,
		ClientMsgID:    m.ClientMsgID,
		MessageType:    m.MessageType,
		Content:        m.Content,
		Status:         m.Status,
		SentAt:         m.SentAt.Format(time.RFC3339),
	}
}

// validateMessageContent 按消息类型校验 content JSON。
// 当前只允许客户端发送 text/image/file，system 留给服务端未来生成系统消息。
func validateMessageContent(messageType string, content json.RawMessage) error {
	if len(content) == 0 || !json.Valid(content) {
		return ErrInvalidMessageContent
	}

	switch messageType {
	case MessageTypeText:
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(content, &payload); err != nil {
			return ErrInvalidMessageContent
		}
		if strings.TrimSpace(payload.Text) == "" {
			return ErrInvalidMessageContent
		}
		return nil
	case MessageTypeImage:
		var payload struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(content, &payload); err != nil {
			return ErrInvalidMessageContent
		}
		if !ValidateResourceReference(payload.URL) {
			return ErrInvalidMessageContent
		}
		return nil
	case MessageTypeFile:
		var payload struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(content, &payload); err != nil {
			return ErrInvalidMessageContent
		}
		if !ValidateResourceReference(payload.URL) {
			return ErrInvalidMessageContent
		}
		return nil
	case MessageTypeSystem:
		return ErrInvalidMessageType
	default:
		return ErrInvalidMessageType
	}
}

// normalizeMessagePageLimit 把分页 limit 归一到安全范围。
// 未传或传 0 使用默认值，超过上限时截断，避免一次查询过多历史消息。
func normalizeMessagePageLimit(limit int) int {
	if limit <= 0 {
		return defaultMessagePageLimit
	}
	if limit > maxMessagePageLimit {
		return maxMessagePageLimit
	}
	return limit
}

// findMessageByIDWithDB 在指定事务/连接中按主键查消息。
// 传入 db 参数可以让发送、已读等事务复用同一个查询 helper。
func findMessageByIDWithDB(db *gorm.DB, messageID int64) (Message, error) {
	if messageID <= 0 {
		return Message{}, ErrMessageNotFound
	}
	var message Message
	err := db.First(&message, messageID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Message{}, ErrMessageNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("查询消息失败: %w", err)
	}
	return message, nil
}

// findMessageByClientMsgIDWithDB 根据发送者和 client_msg_id 查找幂等消息。
// client_msg_id 的唯一性只在同一个发送者范围内成立，不要求全局唯一。
func findMessageByClientMsgIDWithDB(db *gorm.DB, senderID int64, clientMsgID string) (Message, error) {
	var message Message
	result := db.Where("sender_id = ? AND client_msg_id = ?", senderID, clientMsgID).Limit(1).Find(&message)
	if result.Error != nil {
		return Message{}, fmt.Errorf("查询消息失败: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return Message{}, ErrMessageNotFound
	}
	return message, nil
}

// ensureActiveMemberWithDB 在消息领域校验 active 成员身份。
// 与会话 helper 不同，这里会把无权限映射成 ErrMessageForbidden，方便 controller 返回消息领域文案。
func ensureActiveMemberWithDB(db *gorm.DB, userID int64, conversationID int64) (ConversationMember, error) {
	if userID <= 0 || conversationID <= 0 {
		return ConversationMember{}, ErrInvalidMember
	}
	var member ConversationMember
	err := db.Where("conversation_id = ? AND user_id = ? AND status = ?", conversationID, userID, MemberStatusActive).First(&member).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ConversationMember{}, ErrMessageForbidden
	}
	if err != nil {
		return ConversationMember{}, fmt.Errorf("查询会话成员失败: %w", err)
	}
	return member, nil
}
