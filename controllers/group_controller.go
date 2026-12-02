package controllers

import (
	"errors"
	"log"
	"net/http"

	"flow-talk/models"
	"flow-talk/responses"

	"github.com/gin-gonic/gin"
)

// GroupController 处理群资料和群成员管理接口。
// 所有群管理权限都下沉到 models/conversation_model.go，controller 只做参数解析和响应转换。
type GroupController struct {
	Hub *models.WSHub
	Bus models.RealtimeBus
}

// AddMembersRequest 是添加群成员请求。
// user_ids 可以包含重复 ID，model 层会统一去重和校验用户是否存在。
type AddMembersRequest struct {
	ConversationID int64   `json:"conversation_id" binding:"required"`
	UserIDs        []int64 `json:"user_ids" binding:"required"`
}

// RemoveMemberRequest 是移除群成员请求。
type RemoveMemberRequest struct {
	ConversationID int64 `json:"conversation_id" binding:"required"`
	UserID         int64 `json:"user_id" binding:"required"`
}

// UpdateMemberRoleRequest 是设置管理员/普通成员的请求。
// owner 角色不能通过这个接口设置，避免绕开群主转让流程。
type UpdateMemberRoleRequest struct {
	ConversationID int64  `json:"conversation_id" binding:"required"`
	UserID         int64  `json:"user_id" binding:"required"`
	Role           string `json:"role" binding:"required"`
}

// UpdateGroupProfileRequest 是修改群资料请求。
// title 必填，avatar_url 可为空；空头像会在数据库中保存为 NULL。
type UpdateGroupProfileRequest struct {
	ConversationID int64  `json:"conversation_id" binding:"required"`
	Title          string `json:"title" binding:"required"`
	AvatarURL      string `json:"avatar_url"`
}

// AddMembers 向群聊添加成员。
// controller 只保证当前用户已登录和参数形状正确，角色权限、用户存在性和成员去重都交给 model 层。
func (ctl GroupController) AddMembers(c *gin.Context) {
	user, ok := currentUserOrUnauthorized(c)
	if !ok {
		return
	}

	var req AddMembersRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
		return
	}

	// 添加成员支持重新激活 left/removed 成员。
	// 具体权限矩阵：owner/admin 可添加，member 不可添加。
	members, err := models.AddGroupMembers(user.ID, req.ConversationID, req.UserIDs)
	if err != nil {
		writeGroupError(c, err)
		return
	}
	ctl.publishConversationChanged(req.ConversationID, models.ConversationChangeMembers)
	responses.Success(c, members, "添加群成员成功")
}

// RemoveMember 将目标用户从群聊中移除。
// 路径里的 user_id 是被移除者，当前登录用户是操作者，二者权限关系由 model 层统一判断。
func (ctl GroupController) RemoveMember(c *gin.Context) {
	user, ok := currentUserOrUnauthorized(c)
	if !ok {
		return
	}

	var req RemoveMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
		return
	}

	// 移除成员时禁止移除群主；管理员只能移除普通成员。
	if err := models.RemoveGroupMember(user.ID, req.ConversationID, req.UserID); err != nil {
		writeGroupError(c, err)
		return
	}
	ctl.publishConversationChanged(req.ConversationID, models.ConversationChangeMembers, req.UserID)
	responses.Success(c, nil, "移除群成员成功")
}

// Leave 让当前登录用户主动退出群聊。
// 退出和被移除会写入不同 member status，便于后续做审计、提示或重新入群策略。
func (ctl GroupController) Leave(c *gin.Context) {
	user, ok := currentUserOrUnauthorized(c)
	if !ok {
		return
	}

	var req ConversationIDRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
		return
	}

	// 群主不能直接退出，避免群聊没有 owner。
	// 后续如果实现群主转让，可以先转让再退出。
	if err := models.LeaveGroup(user.ID, req.ConversationID); err != nil {
		writeGroupError(c, err)
		return
	}
	ctl.publishConversationChanged(req.ConversationID, models.ConversationChangeMembers, user.ID)
	responses.Success(c, nil, "退出群聊成功")
}

// UpdateMemberRole 修改群成员角色。
// 当前只支持 owner 把成员设为 admin/member，不处理 owner 转让。
func (ctl GroupController) UpdateMemberRole(c *gin.Context) {
	user, ok := currentUserOrUnauthorized(c)
	if !ok {
		return
	}

	var req UpdateMemberRoleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
		return
	}

	// 只有 owner 可以设置 admin/member，且不能修改 owner 本身。
	var member models.ConversationMemberDTO
	var err error
	if req.Role == models.MemberRoleOwner {
		member, err = models.TransferGroupOwner(user.ID, req.ConversationID, req.UserID)
	} else {
		member, err = models.UpdateMemberRole(user.ID, req.ConversationID, req.UserID, req.Role)
	}
	if err != nil {
		writeGroupError(c, err)
		return
	}
	ctl.publishConversationChanged(req.ConversationID, models.ConversationChangeMembers)
	responses.Success(c, member, "更新成员角色成功")
}

// UpdateProfile 修改群聊资料。
// model 层会检查该会话必须是 group。
func (ctl GroupController) UpdateProfile(c *gin.Context) {
	user, ok := currentUserOrUnauthorized(c)
	if !ok {
		return
	}

	var req UpdateGroupProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
		return
	}

	// 群资料修改允许 owner/admin 操作，普通成员只读。
	conversation, err := models.UpdateGroupProfile(user.ID, req.ConversationID, req.Title, req.AvatarURL)
	if err != nil {
		writeGroupError(c, err)
		return
	}
	ctl.publishConversationChanged(req.ConversationID, models.ConversationChangeProfile)
	responses.Success(c, conversation, "修改群资料成功")
}

// publishConversationChanged 在数据库事务提交后发送增量失效通知。
// 实时通知失败不回滚已经成功的群管理操作，客户端仍可通过 HTTP 快照恢复。
func (ctl GroupController) publishConversationChanged(conversationID int64, changeType string, extraUserIDs ...int64) {
	userIDs, err := models.ListActiveConversationMemberIDs(conversationID)
	if err != nil {
		log.Printf("群聊已更新但读取通知成员失败: conversation_id=%d err=%v", conversationID, err)
		return
	}
	seen := make(map[int64]struct{}, len(userIDs)+len(extraUserIDs))
	recipients := make([]int64, 0, len(userIDs)+len(extraUserIDs))
	for _, userID := range append(userIDs, extraUserIDs...) {
		if userID <= 0 {
			continue
		}
		if _, exists := seen[userID]; exists {
			continue
		}
		seen[userID] = struct{}{}
		recipients = append(recipients, userID)
	}
	if err := publishConversationChanged(ctl.Bus, ctl.Hub, models.ConversationChangedEvent{
		UserIDs: recipients,
		Change: models.ConversationChangedPayload{
			ConversationID: conversationID,
			ChangeType:     changeType,
		},
	}); err != nil {
		log.Printf("群聊已更新但实时通知失败: conversation_id=%d err=%v", conversationID, err)
	}
}

// writeGroupError 把群管理领域错误翻译成 HTTP 响应。
func writeGroupError(c *gin.Context, err error) {
	// 这里把群管理领域错误转成对前端稳定的 HTTP 语义。
	// 权限错误统一返回 403；“只能群聊使用”属于调用场景错误，返回 400。
	switch {
	case errors.Is(err, models.ErrValidation),
		errors.Is(err, models.ErrInvalidMember),
		errors.Is(err, models.ErrInvalidMemberRole),
		errors.Is(err, models.ErrCannotRemoveOwner),
		errors.Is(err, models.ErrOwnerCannotLeave):
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
	case errors.Is(err, models.ErrPermissionDenied),
		errors.Is(err, models.ErrConversationForbidden):
		responses.Error(c, http.StatusForbidden, "无权操作该群聊")
	case errors.Is(err, models.ErrConversationNotFound):
		responses.Error(c, http.StatusNotFound, "会话不存在")
	case errors.Is(err, models.ErrGroupOnly):
		responses.Error(c, http.StatusBadRequest, "该操作只支持群聊")
	default:
		responses.Error(c, http.StatusInternalServerError, "服务器内部错误")
	}
}
