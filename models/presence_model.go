package models

import (
	"errors"
	"fmt"
	"time"
)

// PresenceQueryType 是批量在线状态接口的人员范围枚举。
type PresenceQueryType string

const (
	// PresenceQueryAll 查询全部人员。
	PresenceQueryAll PresenceQueryType = "all"
	// PresenceQueryOnline 只查询在线人员。
	PresenceQueryOnline PresenceQueryType = "online"
	// PresenceQueryOffline 只查询离线人员。
	PresenceQueryOffline PresenceQueryType = "offline"
	// PresenceQuerySpecified 查询 user_ids 指定的人员。
	PresenceQuerySpecified PresenceQueryType = "specified"
)

var ErrInvalidPresenceQuery = errors.New("无效在线人员查询类型")

// PresenceDTO 是用户在线状态的接口输出。
// Online/ConnectionCount 来自当前进程内存 Hub，LastSeenAt 兼容设备表的离线最近活跃时间。
type PresenceDTO struct {
	UserID          int64  `json:"user_id"`
	Online          bool   `json:"online"`
	ConnectionCount int    `json:"connection_count"`
	LastActiveAt    string `json:"last_active_at,omitempty"`
	LastSeenAt      string `json:"last_seen_at,omitempty"`
	Revision        int64  `json:"revision"`
}

// UserPresenceDTO 合并用户资料和在线状态，供前端直接渲染人员列表。
// 保留 user_id 字段兼容原批量在线状态接口，同时返回 UserDTO 的 id、昵称、头像等资料。
type UserPresenceDTO struct {
	UserDTO
	PresenceDTO
}

// PresenceProvider 抽象在线状态来源。默认实现读取本机 Hub；启用 Redis 后读取全局 presence。
type PresenceProvider interface {
	Presence(userID int64) (PresenceDTO, error)
	BatchPresence(userIDs []int64) ([]PresenceDTO, error)
}

// HubPresenceProvider 从本机 WSHub 读取在线状态，适用于单实例部署和本地开发。
type HubPresenceProvider struct {
	Hub *WSHub
}

// NewHubPresenceProvider 创建基于本机 Hub 的在线状态读取器。
func NewHubPresenceProvider(hub *WSHub) HubPresenceProvider {
	return HubPresenceProvider{Hub: hub}
}

// Presence 查询单个用户在当前进程内的在线状态。
// Hub 为空时返回离线状态，方便测试或未初始化实时模块时安全降级。
func (p HubPresenceProvider) Presence(userID int64) (PresenceDTO, error) {
	if p.Hub == nil {
		return PresenceDTO{UserID: userID}, nil
	}
	return p.Hub.LocalPresence(userID), nil
}

// BatchPresence 批量查询本机 Hub 中的在线状态。
// 这里会复用 uniquePositiveIDs 去重和排序，避免同一个用户重复出现在响应里。
func (p HubPresenceProvider) BatchPresence(userIDs []int64) ([]PresenceDTO, error) {
	userIDs = uniquePositiveIDs(userIDs)
	if len(userIDs) == 0 {
		return nil, ErrInvalidMember
	}

	result := make([]PresenceDTO, 0, len(userIDs))
	for _, userID := range userIDs {
		presence, err := p.Presence(userID)
		if err != nil {
			return nil, err
		}
		result = append(result, presence)
	}
	return result, nil
}

// GetUserPresence 返回单个用户的在线状态。
func GetUserPresence(provider PresenceProvider, userID int64) (PresenceDTO, error) {
	if userID <= 0 {
		return PresenceDTO{}, ErrInvalidMember
	}

	if provider == nil {
		provider = NewHubPresenceProvider(nil)
	}

	// 在线状态由注入的 provider 决定：默认本机 Hub，启用 Redis 后为全局 presence。
	presence, err := provider.Presence(userID)
	if err != nil {
		return PresenceDTO{}, err
	}
	// 活跃连接比设备上报更及时，单查和批量查询应返回相同的口径。
	if presence.LastActiveAt != "" {
		presence.LastSeenAt = presence.LastActiveAt
		return presence, nil
	}
	if DB == nil {
		return presence, nil
	}
	// last_seen_at 取自设备表 updated_at，即使用户当前离线，也能给客户端展示最近活跃时间。
	seenAt, err := LatestDeviceSeenAt(userID)
	if err != nil {
		return PresenceDTO{}, err
	}
	presence.LastSeenAt = timeString(seenAt)
	return presence, nil
}

// BatchUserPresence 批量查询用户在线状态。
func BatchUserPresence(provider PresenceProvider, userIDs []int64) ([]PresenceDTO, error) {
	// 去重和排序放在 model 层，保证不同 controller/调用方拿到一致的结果顺序。
	userIDs = uniquePositiveIDs(userIDs)
	if len(userIDs) == 0 {
		return nil, ErrInvalidMember
	}
	if provider == nil {
		provider = NewHubPresenceProvider(nil)
	}

	// 在线状态从 provider 批量读取。仅对需要补齐最近在线时间的用户查设备表，
	// 用一条聚合 SQL 代替逐个查询，并兼容一名用户持有多条设备记录。
	result, err := provider.BatchPresence(userIDs)
	if err != nil {
		return nil, err
	}
	missingIDs := make([]int64, 0, len(result))
	for i := range result {
		if result[i].LastActiveAt != "" {
			result[i].LastSeenAt = result[i].LastActiveAt
		} else {
			missingIDs = append(missingIDs, result[i].UserID)
		}
	}
	if len(missingIDs) == 0 || DB == nil {
		return result, nil
	}
	var seenRows []struct {
		UserID   int64
		LastSeen *time.Time
	}
	if err := DB.Model(&UserDevice{}).Select("user_id, MAX(updated_at) AS last_seen").
		Where("user_id IN ?", missingIDs).Group("user_id").Scan(&seenRows).Error; err != nil {
		return nil, err
	}
	seenByUser := make(map[int64]*time.Time, len(seenRows))
	for _, row := range seenRows {
		seenByUser[row.UserID] = row.LastSeen
	}
	for i := range result {
		if result[i].LastActiveAt == "" {
			result[i].LastSeenAt = timeString(seenByUser[result[i].UserID])
		}
	}
	return result, nil
}

// QueryUserPresence 按人员范围查询用户资料及在线状态。
// all、online、offline 从 users 表读取实际存在的用户；specified 只查询请求指定且实际存在的用户。
func QueryUserPresence(provider PresenceProvider, queryType PresenceQueryType, userIDs []int64) ([]UserPresenceDTO, error) {
	users, err := listPresenceUsers(queryType, userIDs)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return []UserPresenceDTO{}, nil
	}

	presenceUserIDs := make([]int64, 0, len(users))
	usersByID := make(map[int64]UserDTO, len(users))
	for _, user := range users {
		presenceUserIDs = append(presenceUserIDs, user.ID)
		usersByID[user.ID] = user.ToDTO()
	}

	presences, err := BatchUserPresence(provider, presenceUserIDs)
	if err != nil {
		return nil, err
	}
	presences = filterUserPresence(presences, queryType)

	result := make([]UserPresenceDTO, 0, len(presences))
	for _, presence := range presences {
		result = append(result, UserPresenceDTO{
			UserDTO:     usersByID[presence.UserID],
			PresenceDTO: presence,
		})
	}
	return result, nil
}

func listPresenceUsers(queryType PresenceQueryType, userIDs []int64) ([]User, error) {
	if DB == nil {
		return nil, fmt.Errorf("查询在线人员失败: 数据库未初始化")
	}

	query := DB.Model(&User{}).Select("id", "external_id", "username", "nickname", "auth_source", "status")
	switch queryType {
	case PresenceQuerySpecified:
		userIDs = uniquePositiveIDs(userIDs)
		if len(userIDs) == 0 {
			return nil, ErrInvalidMember
		}
		query = query.Where("id IN ?", userIDs)
	case PresenceQueryAll, PresenceQueryOnline, PresenceQueryOffline:
	default:
		return nil, ErrInvalidPresenceQuery
	}

	var users []User
	if err := query.Order("id asc").Find(&users).Error; err != nil {
		return nil, fmt.Errorf("查询在线人员失败: %w", err)
	}
	return users, nil
}

func filterUserPresence(presences []PresenceDTO, queryType PresenceQueryType) []PresenceDTO {
	if queryType == PresenceQueryAll || queryType == PresenceQuerySpecified {
		return presences
	}

	result := make([]PresenceDTO, 0, len(presences))
	for _, presence := range presences {
		if queryType == PresenceQueryOnline && presence.Online {
			result = append(result, presence)
		}
		if queryType == PresenceQueryOffline && !presence.Online {
			result = append(result, presence)
		}
	}
	return result
}
