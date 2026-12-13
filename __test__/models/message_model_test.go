/**
 * 验证发送消息的输入校验以及消息 DTO 的正文可见规则。
 */
package models_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"flow-talk/models"
)

/**
 * TestSendMessageWithResultRejectsInvalidInputs 验证 HTTP 和 WebSocket 共用的发送入口在访问数据库前拒绝无效请求。
 * @param t 当前测试上下文。
 */
func TestSendMessageWithResultRejectsInvalidInputs(t *testing.T) {
	const validText = `{"text":"计划中的消息"}`
	const blankText = `{"text":" \t"}`

	for _, test := range []struct {
		name           string
		senderID       int64
		conversationID int64
		clientMsgID    string
		messageType    string
		content        string
		err            error
	}{
		{"发送者 ID 必须为正数", 0, 2, "send-1", models.MessageTypeText, validText, models.ErrValidation},
		{"会话 ID 不能为零", 1, 0, "send-1", models.MessageTypeText, validText, models.ErrValidation},
		{"会话 ID 不能为负数", 1, -2, "send-1", models.MessageTypeText, validText, models.ErrValidation},
		{"去掉空白后仍应有客户端标识", 1, 2, " \t", models.MessageTypeText, validText, models.ErrValidation},
		{"客户端标识不能超过 64 个字符", 1, 2, strings.Repeat("键", 65), models.MessageTypeText, validText, models.ErrValidation},
		{"64 个多字节字符在修剪后可以进入正文校验", 1, 2, " " + strings.Repeat("键", 64) + "\t", models.MessageTypeText, blankText, models.ErrInvalidMessageContent},
		{"缺少正文", 1, 2, "send-1", models.MessageTypeText, "", models.ErrInvalidMessageContent},
		{"正文 JSON 损坏", 1, 2, "send-1", models.MessageTypeText, `{"text":`, models.ErrInvalidMessageContent},
		{"文本字段必须是字符串", 1, 2, "send-1", models.MessageTypeText, `{"text":123}`, models.ErrInvalidMessageContent},
		{"图片地址必须符合资源引用规则", 1, 2, "send-1", models.MessageTypeImage, `{"url":"http://example.test/image.png"}`, models.ErrInvalidMessageContent},
		{"文件消息必须提供有效地址", 1, 2, "send-1", models.MessageTypeFile, `{}`, models.ErrInvalidMessageContent},
		{"客户端不能发送系统消息", 1, 2, "send-1", models.MessageTypeSystem, validText, models.ErrInvalidMessageType},
		{"拒绝未知消息类型", 1, 2, "send-1", "unsupported", validText, models.ErrInvalidMessageType},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := models.SendMessageWithResult(test.senderID, test.conversationID, test.clientMsgID, test.messageType, json.RawMessage(test.content))
			if !errors.Is(err, test.err) {
				t.Fatalf("SendMessageWithResult() 的错误为 %v，期望 %v", err, test.err)
			}
			if result.Created || result.Message.ID != 0 {
				t.Fatalf("无效请求不应返回已创建消息，实际结果为 %+v", result)
			}
		})
	}
}

/**
 * TestMessageToDTOContentVisibility 验证正常消息保留正文，已撤回消息仍提供标识但隐藏正文。
 * @param t 当前测试上下文。
 */
func TestMessageToDTOContentVisibility(t *testing.T) {
	const body = `{"text":"仅正常消息可见"}`
	message := models.Message{
		ID:             12,
		ConversationID: 4,
		SenderID:       7,
		ClientMsgID:    "send-12",
		MessageType:    models.MessageTypeText,
		Content:        json.RawMessage(body),
		SentAt:         time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	}

	for _, test := range []struct {
		name    string
		status  string
		content json.RawMessage
	}{
		{name: "正常消息保留正文", status: models.MessageStatusNormal, content: json.RawMessage(body)},
		{name: "已撤回消息隐藏正文", status: models.MessageStatusRecalled},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := message
			source.Status = test.status
			want := models.MessageDTO{
				ID:             12,
				ConversationID: 4,
				SenderID:       7,
				ClientMsgID:    "send-12",
				MessageType:    models.MessageTypeText,
				Content:        test.content,
				Status:         test.status,
				SentAt:         "2026-01-02T03:04:05Z",
			}
			if got := source.ToDTO(); !reflect.DeepEqual(got, want) {
				t.Fatalf("ToDTO() = %+v，期望 %+v", got, want)
			}
			if string(source.Content) != body {
				t.Fatalf("转换 DTO 不应改变原消息正文，实际为 %q", source.Content)
			}
		})
	}
}
