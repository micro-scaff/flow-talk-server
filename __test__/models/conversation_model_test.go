/**
 * 验证会话单聊唯一键、群成员管理规则和会话详情输出。
 */
package models_test

import (
	"errors"
	"math"
	"testing"

	"flow-talk/models"
)

/**
 * TestBuildDirectKey 验证单聊键与发起顺序无关，并拒绝无效成员和自己。
 * @param t 当前测试上下文。
 */
func TestBuildDirectKey(t *testing.T) {
	for _, test := range []struct {
		name   string
		user   int64
		target int64
		key    string
		err    error
	}{
		{name: "按 ID 数值生成单聊键", user: 2, target: 10, key: "2:10"},
		{name: "交换发起顺序仍使用同一个键", user: 10, target: 2, key: "2:10"},
		{name: "保留正数 ID 边界的完整精度", user: math.MaxInt64, target: 1, key: "1:9223372036854775807"},
		{name: "拒绝零发起人 ID", user: 0, target: 2, err: models.ErrInvalidMember},
		{name: "拒绝负发起人 ID", user: -1, target: 2, err: models.ErrInvalidMember},
		{name: "拒绝零目标 ID", user: 2, target: 0, err: models.ErrInvalidMember},
		{name: "拒绝负目标 ID", user: 2, target: -1, err: models.ErrInvalidMember},
		{name: "拒绝与自己发起单聊", user: 2, target: 2, err: models.ErrCannotCreateDirectWithSelf},
	} {
		t.Run(test.name, func(t *testing.T) {
			key, err := models.BuildDirectKey(test.user, test.target)
			if key != test.key || !errors.Is(err, test.err) {
				t.Fatalf("BuildDirectKey(%d, %d) = %q, %v，期望 %q, %v", test.user, test.target, key, err, test.key, test.err)
			}
		})
	}
}

/**
 * TestCanManageGroupMember 验证群成员角色以及双方在群状态对管理权限的影响。
 * @param t 当前测试上下文。
 */
func TestCanManageGroupMember(t *testing.T) {
	const (
		owner   = models.MemberRoleOwner
		admin   = models.MemberRoleAdmin
		member  = models.MemberRoleMember
		active  = models.MemberStatusActive
		left    = models.MemberStatusLeft
		removed = models.MemberStatusRemoved
	)

	for _, test := range []struct {
		name           string
		operatorRole   string
		operatorStatus string
		targetRole     string
		targetStatus   string
		allowed        bool
	}{
		{"群主不能管理群主", owner, active, owner, active, false},
		{"群主可以管理管理员", owner, active, admin, active, true},
		{"群主可以管理普通成员", owner, active, member, active, true},
		{"管理员不能管理群主", admin, active, owner, active, false},
		{"管理员不能管理其他管理员", admin, active, admin, active, false},
		{"管理员可以管理普通成员", admin, active, member, active, true},
		{"普通成员不能管理群主", member, active, owner, active, false},
		{"普通成员不能管理管理员", member, active, admin, active, false},
		{"普通成员不能管理其他普通成员", member, active, member, active, false},
		{"已经退出的操作者无法管理活跃目标", admin, left, member, active, false},
		{"已经移除的操作者无法管理活跃目标", admin, removed, member, active, false},
		{"不能管理已经退出的目标", owner, active, member, left, false},
		{"不能管理已经移除的目标", owner, active, member, removed, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			operator := models.ConversationMember{Role: test.operatorRole, Status: test.operatorStatus}
			target := models.ConversationMember{Role: test.targetRole, Status: test.targetStatus}
			if allowed := models.CanManageGroupMember(operator, target); allowed != test.allowed {
				t.Fatalf("CanManageGroupMember(%s/%s, %s/%s) = %t，期望 %t",
					test.operatorRole, test.operatorStatus, test.targetRole, test.targetStatus, allowed, test.allowed)
			}
		})
	}
}

/**
 * TestConversationToDetailDTOCountsOnlyActiveMembers 验证详情保留成员列表但仅统计活跃成员。
 * @param t 当前测试上下文。
 */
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
