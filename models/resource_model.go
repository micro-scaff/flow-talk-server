package models

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// ResourceTypeImage 表示用户上传的是聊天图片资源。
	ResourceTypeImage = "image"
	// ResourceTypeVideo 表示用户上传的是聊天视频资源。
	ResourceTypeVideo = "video"

	// MaxAvatarBytes 是头像解码后的最大字节数。Base64 文本会比原文件大约三分之一，
	// 请求体上限需要在 middleware 中额外预留编码和 JSON 字段开销。
	MaxAvatarBytes int64 = 10 << 20

	// 资源 URL 和磁盘位置保持解耦。多实例使用同一个持久卷即可读取同一份媒体。
	ResourcePurposeAvatar     = "avatar"
	ResourcePurposeAttachment = "attachment"
	resourceURLPrefix         = "/api/static/"
	attachmentLifetime        = 24 * time.Hour
)

var (
	// ErrInvalidResourceType 表示上传资源类型不是 image/video。
	ErrInvalidResourceType = errors.New("无效资源类型")
	// ErrInvalidResourceFile 表示文件名、后缀或文件内容不符合当前版本规则。
	ErrInvalidResourceFile = errors.New("无效资源文件")
	// ErrInvalidAvatarBase64 表示注册头像不是合法 base64 字符串。
	ErrInvalidAvatarBase64 = errors.New("无效头像 base64")
	// ErrAvatarTooLarge 表示头像解码后的原始内容超过 10 MiB。
	ErrAvatarTooLarge = errors.New("头像大小超过 10 MB")
	ErrResourceQuota  = errors.New("账号的媒体存储配额已用完")
)

// ResourceDTO 是资源上传成功后的返回结构。
// URL 通过资源控制器读取，以便根据资源用途执行权限检查。
type ResourceDTO struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type storedResource struct {
	ID             string
	OwnerID        int64
	ConversationID *int64
	MessageID      *int64
	Purpose        string
	ResourceType   string
	SizeBytes      int64
	CreatedAt      time.Time
}

func (storedResource) TableName() string { return "media_resources" }

var storedResourceName = regexp.MustCompile(`^[A-Z2-7]{26,64}\.(jpg|jpeg|png|gif|webp|mp4|mov|webm)$`)
var legacyResourcePath = regexp.MustCompile(`^(images|videos)/[0-9]+/[0-9]+\.(jpg|jpeg|png|gif|webp|mp4|mov|webm)$`)

func mediaRoot() string {
	if root := os.Getenv("FLOW_TALK_MEDIA_DIR"); root != "" {
		return root
	}
	return "static"
}

// SaveUploadedResource 写入媒体和访问元数据。附件先由上传者临时持有，
// 发信事务绑定后才对活跃成员可见。群头像是显式公开资源。
func SaveUploadedResource(userID, conversationID int64, resourceType, purpose string, header *multipart.FileHeader, src multipart.File, quotas ...int64) (ResourceDTO, error) {
	resourceType = strings.TrimSpace(resourceType)
	if userID <= 0 || header == nil || src == nil || header.Size <= 0 {
		return ResourceDTO{}, ErrInvalidResourceFile
	}
	var scope *int64
	switch purpose {
	case ResourcePurposeAttachment:
		if err := EnsureMessageAccess(userID, conversationID); err != nil {
			return ResourceDTO{}, err
		}
		scope = &conversationID
	case ResourcePurposeAvatar:
		if resourceType != ResourceTypeImage || conversationID != 0 || header.Size > MaxAvatarBytes {
			return ResourceDTO{}, ErrInvalidResourceFile
		}
	default:
		return ResourceDTO{}, ErrInvalidResourceType
	}
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if _, err := resourceDirAndValidateExt(resourceType, ext); err != nil {
		return ResourceDTO{}, err
	}
	headerBytes := make([]byte, 512)
	n, readErr := io.ReadFull(src, headerBytes)
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		return ResourceDTO{}, ErrInvalidResourceFile
	}
	headerBytes = headerBytes[:n]
	if !matchesResourceSignature(ext, headerBytes) {
		return ResourceDTO{}, ErrInvalidResourceFile
	}

	storageDir := filepath.Join(mediaRoot(), "managed")
	if err := os.MkdirAll(storageDir, 0700); err != nil {
		return ResourceDTO{}, fmt.Errorf("创建资源目录失败: %w", err)
	}
	filename := rand.Text() + ext
	filePath := filepath.Join(storageDir, filename)
	dst, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ResourceDTO{}, fmt.Errorf("创建资源文件失败: %w", err)
	}
	saved := false
	defer func() {
		_ = dst.Close()
		if !saved {
			_ = os.Remove(filePath)
		}
	}()
	size, err := io.Copy(dst, io.MultiReader(bytes.NewReader(headerBytes), src))
	if err != nil {
		return ResourceDTO{}, fmt.Errorf("保存资源文件失败: %w", err)
	}
	if err := dst.Close(); err != nil {
		return ResourceDTO{}, fmt.Errorf("关闭资源文件失败: %w", err)
	}
	media := storedResource{ID: filename, OwnerID: userID, ConversationID: scope, Purpose: purpose, ResourceType: resourceType, SizeBytes: size}
	quotaBytes := int64(2 << 30)
	if len(quotas) > 0 && quotas[0] > 0 {
		quotaBytes = quotas[0]
	}
	err = DB.Transaction(func(tx *gorm.DB) error {
		// 锁定上传者行，序列化其配额扣减。两个并发上传不能同时读到一份剩余额度。
		var owner User
		if err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).First(&owner, userID).Error; err != nil {
			return err
		}
		var usedBytes int64
		if err := tx.Model(&storedResource{}).Select("COALESCE(SUM(size_bytes), 0)").Where("owner_id = ?", userID).Scan(&usedBytes).Error; err != nil {
			return err
		}
		if size > quotaBytes || usedBytes > quotaBytes-size {
			return ErrResourceQuota
		}
		return tx.Create(&media).Error
	})
	if err != nil {
		return ResourceDTO{}, fmt.Errorf("记录资源元数据失败: %w", err)
	}
	saved = true
	return ResourceDTO{Type: resourceType, URL: resourceURLPrefix + "managed/" + filename}, nil
}

// ValidateResourceReference 支持受控的站内媒体 URL 和普通 HTTPS 文件链接。
// 文件链接仅供点击打开，浏览器不应将外部链接自动加载为图片或视频。
func ValidateResourceReference(value string) bool {
	if strings.HasPrefix(value, resourceURLPrefix+"managed/") {
		return storedResourceName.MatchString(strings.TrimPrefix(value, resourceURLPrefix+"managed/"))
	}
	if strings.HasPrefix(value, resourceURLPrefix) {
		return legacyResourcePath.MatchString(strings.TrimPrefix(value, resourceURLPrefix))
	}
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

// validateGroupAvatar 拒绝把会话附件改成公开头像。旧群头像保持原值时，可继续修改群名等字段。
func validateGroupAvatar(tx *gorm.DB, actorID int64, value, previous string) error {
	if value == "" || value == previous {
		return nil
	}
	const managedPrefix = resourceURLPrefix + "managed/"
	if strings.HasPrefix(value, managedPrefix) {
		var count int64
		if err := tx.Model(&storedResource{}).Where("id = ? AND owner_id = ? AND purpose = ?",
			strings.TrimPrefix(value, managedPrefix), actorID, ResourcePurposeAvatar).Count(&count).Error; err != nil {
			return err
		}
		if count == 1 {
			return nil
		}
	}
	if strings.HasPrefix(value, "https://") {
		return nil
	}
	return ErrValidation
}

// PurgeAbandonedResources 清理未绑定且已过期的私有附件。删除前带上与绑定操作
// 相同的状态条件，确保并发发送刚绑定的资源不会被清理。
func PurgeAbandonedResources() error {
	cutoff := time.Now().Add(-attachmentLifetime)
	var resources []storedResource
	if err := DB.Where("purpose = ? AND message_id IS NULL AND created_at < ?", ResourcePurposeAttachment, cutoff).
		Order("created_at").Limit(100).Find(&resources).Error; err != nil {
		return err
	}
	var failures error
	for _, resource := range resources {
		if !storedResourceName.MatchString(resource.ID) {
			continue
		}
		err := DB.Transaction(func(tx *gorm.DB) error {
			var pending storedResource
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND purpose = ? AND message_id IS NULL AND created_at < ?", resource.ID, ResourcePurposeAttachment, cutoff).First(&pending).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			// 磁盘删除失败时保留记录，下次继续尝试；同一行锁防止清理与绑定同时写入。
			err = os.Remove(filepath.Join(mediaRoot(), "managed", resource.ID))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return tx.Delete(&pending).Error
		})
		failures = errors.Join(failures, err)
	}
	return failures
}

func bindMessageResource(tx *gorm.DB, message Message) error {
	if message.MessageType != MessageTypeImage && message.MessageType != MessageTypeFile {
		return nil
	}
	var content struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(message.Content, &content); err != nil {
		return ErrInvalidMessageContent
	}
	const managedPrefix = resourceURLPrefix + "managed/"
	if !strings.HasPrefix(content.URL, managedPrefix) {
		// 旧消息仍可读取，通过兼容路由检查权限。新消息只能绑定本次上传的资源。
		if message.MessageType == MessageTypeFile && strings.HasPrefix(content.URL, "https://") {
			return nil
		}
		return ErrInvalidMessageContent
	}
	query := tx.Model(&storedResource{}).
		Where("id = ? AND owner_id = ? AND conversation_id = ? AND purpose = ? AND message_id IS NULL AND created_at >= ?",
			strings.TrimPrefix(content.URL, managedPrefix), message.SenderID, message.ConversationID, ResourcePurposeAttachment, time.Now().Add(-attachmentLifetime))
	if message.MessageType == MessageTypeImage {
		query = query.Where("resource_type = ?", ResourceTypeImage)
	}
	result := query.Update("message_id", message.ID)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrInvalidMessageContent
	}
	return nil
}

// ResolveResourcePath 只返回经过权限检查的磁盘路径。上传者在绑定前可预览，
// 绑定后由消息可见性决定，撤回和退出立即影响之后的文件请求。
func ResolveResourcePath(resourcePath string, userID int64) (string, bool, error) {
	if filename := strings.TrimPrefix(resourcePath, "managed/"); filename != resourcePath {
		if !storedResourceName.MatchString(filename) {
			return "", false, gorm.ErrRecordNotFound
		}
		var resource storedResource
		if err := DB.First(&resource, "id = ?", filename).Error; err != nil {
			return "", false, err
		}
		public := resource.Purpose == ResourcePurposeAvatar
		if !public {
			if userID <= 0 || resource.ConversationID == nil {
				return "", false, ErrMessageForbidden
			}
			if err := EnsureMessageAccess(userID, *resource.ConversationID); err != nil {
				return "", false, err
			}
			if resource.MessageID == nil {
				if resource.OwnerID != userID || time.Since(resource.CreatedAt) >= attachmentLifetime {
					return "", false, ErrMessageForbidden
				}
			} else {
				var count int64
				if err := DB.Model(&Message{}).Where("id = ? AND conversation_id = ? AND status = ?", *resource.MessageID, *resource.ConversationID, MessageStatusNormal).Count(&count).Error; err != nil {
					return "", false, err
				}
				if count == 0 {
					return "", false, gorm.ErrRecordNotFound
				}
			}
		}
		return filepath.Join(mediaRoot(), "managed", filename), public, nil
	}

	if !legacyResourcePath.MatchString(resourcePath) {
		return "", false, gorm.ErrRecordNotFound
	}
	// 兼容旧 URL。群头像仍公开，旧附件必须通过仍可见的正常消息授权。
	url := resourceURLPrefix + resourcePath
	var count int64
	if err := DB.Model(&Conversation{}).Where("avatar_url = ?", url).Count(&count).Error; err != nil {
		return "", false, err
	}
	if count > 0 {
		return filepath.Join(mediaRoot(), resourcePath), true, nil
	}
	if userID <= 0 {
		return "", false, ErrMessageForbidden
	}
	if err := DB.Table("messages m").Joins("JOIN conversation_members cm ON cm.conversation_id = m.conversation_id").
		Where("cm.user_id = ? AND cm.status = ? AND m.status = ? AND m.message_type IN ? AND JSON_UNQUOTE(JSON_EXTRACT(m.content, '$.url')) = ?", userID, MemberStatusActive, MessageStatusNormal, []string{MessageTypeImage, MessageTypeFile}, url).
		Limit(1).Select("1").Scan(&count).Error; err != nil {
		return "", false, err
	}
	if count == 0 {
		return "", false, gorm.ErrRecordNotFound
	}
	return filepath.Join(mediaRoot(), resourcePath), false, nil
}

// ReadUserAvatar 从原有用户字段读取图片。通用目录仅返回引用，避免每次同步重复传输 Base64。
func ReadUserAvatar(userID int64) ([]byte, string, error) {
	var user User
	if err := DB.Select("avatar_url").Where("auth_source = ?", AuthSourceLocal).First(&user, userID).Error; err != nil {
		return nil, "", err
	}
	value := stringValue(user.AvatarURL)
	if _, tail, found := strings.Cut(value, ","); found {
		value = tail
	}
	value = strings.TrimSpace(value)
	image, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		image, err = base64.RawStdEncoding.DecodeString(value)
	}
	if err != nil || len(image) == 0 || int64(len(image)) > MaxAvatarBytes {
		return nil, "", ErrInvalidAvatarBase64
	}
	mime := http.DetectContentType(image)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return image, mime, nil
	default:
		return nil, "", ErrInvalidAvatarBase64
	}
}

func matchesResourceSignature(ext string, data []byte) bool {
	switch ext {
	case ".jpg", ".jpeg":
		return len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff
	case ".png":
		return len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	case ".gif":
		return len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a")))
	case ".webp":
		return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP"))
	case ".mp4", ".mov":
		return len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp"))
	case ".webm":
		return len(data) >= 4 && bytes.Equal(data[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})
	default:
		return false
	}
}

// NormalizeAvatarBase64 校验注册头像 base64。
// 文档要求头像“直接转换为 base64 存储”，所以这里不落文件，只确认字符串可解码后原样保存。
func NormalizeAvatarBase64(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}

	encoded := value
	if comma := strings.Index(value, ","); comma >= 0 {
		// 支持前端常见 data URL：data:image/png;base64,xxxx。
		// 实际解码时只取逗号后的 base64 数据，但数据库仍保存原始字符串，方便前端直接展示。
		encoded = value[comma+1:]
	}
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return "", ErrInvalidAvatarBase64
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return "", ErrInvalidAvatarBase64
		}
	}
	if int64(len(decoded)) > MaxAvatarBytes {
		return "", ErrAvatarTooLarge
	}
	return value, nil
}

func resourceDirAndValidateExt(resourceType string, ext string) (string, error) {
	// resourceType 决定子目录和后缀白名单。
	// 这里返回目录名而不是完整路径，让上层统一拼 userID 目录。
	if ext == "" {
		return "", ErrInvalidResourceFile
	}

	switch resourceType {
	case ResourceTypeImage:
		if !allowedExt(ext, []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}) {
			return "", ErrInvalidResourceFile
		}
		return "images", nil
	case ResourceTypeVideo:
		if !allowedExt(ext, []string{".mp4", ".mov", ".webm"}) {
			return "", ErrInvalidResourceFile
		}
		return "videos", nil
	default:
		return "", ErrInvalidResourceType
	}
}

func allowedExt(ext string, allowed []string) bool {
	// allowed 列表保持小而明确；新增格式时只需要改白名单，不需要碰上传主流程。
	for _, item := range allowed {
		if ext == item {
			return true
		}
	}
	return false
}
