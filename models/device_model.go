package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	// ErrInvalidDevice 表示设备上报参数不合法，或当前用户没有可操作的设备记录。
	ErrInvalidDevice = errors.New("无效设备")
)

// UserDevice 映射 user_devices 表。
// 设备记录用于保存客户端上报的原始设备 JSON，不等同于当前在线连接。
type UserDevice struct {
	ID        int64           `gorm:"column:id;primaryKey;autoIncrement" json:"id"`
	UserID    int64           `gorm:"column:user_id" json:"user_id"`
	DeviceID  string          `gorm:"column:device_id" json:"device_id"`
	Data      json.RawMessage `gorm:"column:data;type:json" json:"data"`
	CreatedAt time.Time       `gorm:"column:created_at" json:"created_at"`
	UpdatedAt time.Time       `gorm:"column:updated_at" json:"updated_at"`
}

func (UserDevice) TableName() string {
	return "user_devices"
}

// UserDeviceDTO 是设备接口返回给前端的结构。
// Data 保留客户端原始 JSON，服务端只约束它必须是合法 JSON，不绑定具体设备字段。
type UserDeviceDTO struct {
	ID        int64           `json:"id"`
	UserID    int64           `json:"user_id"`
	DeviceID  string          `json:"device_id"`
	Data      json.RawMessage `json:"data"`
	UpdatedAt string          `json:"updated_at,omitempty"`
}

// ToDTO 把设备数据库模型转换成接口模型，并格式化最近活跃时间。
func (d UserDevice) ToDTO() UserDeviceDTO {
	return UserDeviceDTO{
		ID:        d.ID,
		UserID:    d.UserID,
		DeviceID:  d.DeviceID,
		Data:      d.Data,
		UpdatedAt: d.UpdatedAt.Format(time.RFC3339),
	}
}

// UpsertUserDevice 新增或更新当前用户的设备记录。
// 以用户和设备标识作为幂等键，避免不同客户端互相覆盖。
func UpsertUserDevice(userID int64, data json.RawMessage) (UserDeviceDTO, error) {
	var payload map[string]json.RawMessage
	if userID <= 0 || len(data) > 16*1024 || json.Unmarshal(data, &payload) != nil || payload == nil {
		return UserDeviceDTO{}, ErrInvalidDevice
	}
	// 历史客户端未传 device_id 时沿用一个兼容记录，避免升级后无法上报。
	deviceID := "legacy"
	if raw, ok := payload["device_id"]; ok {
		if json.Unmarshal(raw, &deviceID) != nil {
			return UserDeviceDTO{}, ErrInvalidDevice
		}
		deviceID = strings.TrimSpace(deviceID)
		if deviceID == "" || utf8.RuneCountInString(deviceID) > 128 {
			return UserDeviceDTO{}, ErrInvalidDevice
		}
	}

	// Create + OnConflict 让新增和更新走同一条数据库语句。
	// 这样客户端重复上报、网络重试都不会产生重复设备记录。
	device := UserDevice{
		UserID:   userID,
		DeviceID: deviceID,
		Data:     data,
	}

	now := time.Now()
	err := DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "user_id"}, {Name: "device_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"data":       data,
			"updated_at": now,
		}),
	}).Create(&device).Error
	if err != nil {
		return UserDeviceDTO{}, fmt.Errorf("上报设备失败: %w", err)
	}

	// MySQL ON DUPLICATE KEY UPDATE 不一定会把已存在记录的 id 回填到当前结构体。
	// 因此 upsert 后再查一次，保证响应里包含真实数据库记录。
	saved, err := findUserDevice(userID, deviceID)
	if err != nil {
		return UserDeviceDTO{}, err
	}
	return saved.ToDTO(), nil
}

// ListUserDevices 查询当前用户的设备上报记录。
// 所有查询和删除都以当前登录用户为边界。
func ListUserDevices(userID int64) ([]UserDeviceDTO, error) {
	if userID <= 0 {
		return nil, ErrInvalidDevice
	}

	// 最近活跃设备排在前面，客户端更容易展示当前使用设备或最近登录设备。
	var devices []UserDevice
	err := DB.Where("user_id = ?", userID).
		Order("updated_at DESC").
		Find(&devices).Error
	if err != nil {
		return nil, fmt.Errorf("查询设备列表失败: %w", err)
	}

	result := make([]UserDeviceDTO, 0, len(devices))
	for _, device := range devices {
		result = append(result, device.ToDTO())
	}
	return result, nil
}

// DeleteUserDevice 删除当前用户自己的设备上报数据。
// 删除不存在的设备返回成功，方便客户端重复调用。
func DeleteUserDevice(userID int64, deviceID string) error {
	if userID <= 0 {
		return ErrInvalidDevice
	}
	// Delete 带 user_id 条件，确保不能删除其它用户设备。
	// GORM 删除 0 行不会返回错误，刚好满足接口幂等要求。
	query := DB.Where("user_id = ?", userID)
	if deviceID != "" {
		query = query.Where("device_id = ?", deviceID)
	}
	err := query.Delete(&UserDevice{}).Error
	if err != nil {
		return fmt.Errorf("删除设备失败: %w", err)
	}
	return nil
}

// TouchUserDevice 更新设备记录的更新时间，作为最近活跃时间。
// 如果设备还没通过 HTTP 上报，则不自动创建，避免留下没有 data 的脏数据。
func TouchUserDevice(userID int64, deviceID string) error {
	if userID <= 0 {
		return ErrInvalidDevice
	}
	now := time.Now()
	// 这里只更新已存在设备，不自动插入。
	// 原因是自动插入会缺少客户端上报 data，容易留下无法判断来源的设备记录。
	err := DB.Model(&UserDevice{}).
		Where("user_id = ? AND device_id = ?", userID, deviceID).
		Update("updated_at", now).Error
	if err != nil {
		return fmt.Errorf("更新设备活跃时间失败: %w", err)
	}
	return nil
}

// LatestDeviceSeenAt 返回用户最近一次设备活跃时间。
// 在线状态接口用它补充 last_seen_at；没有设备记录时返回 nil，不当作业务错误。
func LatestDeviceSeenAt(userID int64) (*time.Time, error) {
	if userID <= 0 {
		return nil, ErrInvalidDevice
	}
	// 在线状态接口会使用 updated_at 作为离线用户的最近活跃时间。
	// 没有设备记录时返回 nil，不把“没有上报过设备”当成错误。
	var device UserDevice
	result := DB.Where("user_id = ?", userID).
		Order("updated_at DESC").
		Limit(1).
		Find(&device)
	if result.Error != nil {
		return nil, fmt.Errorf("查询设备活跃时间失败: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return nil, nil
	}
	return &device.UpdatedAt, nil
}

// findUserDevice 根据用户 ID 查找设备记录。
// Upsert 后会再查一次该记录，避免数据库 upsert 分支没有回填自增 ID。
func findUserDevice(userID int64, deviceID string) (UserDevice, error) {
	var device UserDevice
	err := DB.Where("user_id = ? AND device_id = ?", userID, deviceID).First(&device).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return UserDevice{}, ErrInvalidDevice
	}
	if err != nil {
		return UserDevice{}, fmt.Errorf("查询设备失败: %w", err)
	}
	return device, nil
}
