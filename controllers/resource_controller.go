package controllers

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"flow-talk/middlewares"
	"flow-talk/models"
	"flow-talk/responses"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	// MaxResourceUploadBytes 是单个资源上传请求体上限。
	// 当前先给图片和短视频一个保守上限，避免异常大文件直接打满磁盘或内存。
	MaxResourceUploadBytes = 100 << 20 // 100 MiB
)

var uploadSlots = make(chan struct{}, 8)

// ResourceController 处理图片、视频等静态资源上传。
type ResourceController struct {
	JWT             models.JWTConfig
	MediaQuotaBytes int64
}

// Upload 接收 multipart/form-data 上传，并按 docs/图片、视频等资源存放.md 的规则写入 static 目录。
func (ctl ResourceController) Upload(c *gin.Context) {
	user, ok := currentUserOrUnauthorized(c)
	if !ok {
		return
	}

	// 限制同一节点同时解析的大文件数，单请求限额无法约束并行的临时文件。
	select {
	case uploadSlots <- struct{}{}:
		defer func() { <-uploadSlots }()
	default:
		responses.Error(c, http.StatusTooManyRequests, "上传繁忙，请稍后重试")
		return
	}
	// 先限制请求体大小，再解析 multipart，避免大文件在解析阶段占用过多资源。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxResourceUploadBytes)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		var limitError *http.MaxBytesError
		if errors.As(err, &limitError) {
			responses.Error(c, http.StatusRequestEntityTooLarge, "上传请求体过大")
			return
		}
		responses.Error(c, http.StatusBadRequest, "请选择上传文件")
		return
	}
	defer file.Close()

	// 通过用途区分公开头像与聊天附件。附件必须提供会话 ID，
	// 以便按当前成员权限校验上传和后续的发信绑定。
	var conversationID int64
	if raw := c.PostForm("conversation_id"); raw != "" {
		conversationID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || conversationID <= 0 {
			responses.Error(c, http.StatusBadRequest, "会话 ID 无效")
			return
		}
	}
	resource, err := models.SaveUploadedResource(user.ID, conversationID, c.PostForm("type"), c.PostForm("purpose"), header, file, ctl.MediaQuotaBytes)
	if err != nil {
		writeResourceError(c, err)
		return
	}
	responses.Success(c, resource, "上传资源成功")
}

// Download 逐次校验权限，保留标准 Range 支持以供视频播放和拖动。
func (ctl ResourceController) Download(c *gin.Context) {
	userID := middlewares.MediaUserID(c, ctl.JWT)
	resourcePath := strings.TrimPrefix(c.Param("resourcePath"), "/")
	if id, ok := strings.CutPrefix(resourcePath, "user-avatars/"); ok {
		avatarID, err := strconv.ParseInt(id, 10, 64)
		if userID <= 0 || err != nil || avatarID <= 0 {
			c.Status(http.StatusNotFound)
			return
		}
		image, mime, err := models.ReadUserAvatar(avatarID)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Header("Content-Type", mime)
		c.Header("Cache-Control", "private, max-age=300")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Cross-Origin-Resource-Policy", "same-origin")
		http.ServeContent(c.Writer, c.Request, "", time.Time{}, bytes.NewReader(image))
		return
	}
	path, public, err := models.ResolveResourcePath(resourcePath, userID)
	if err != nil {
		// 统一隐藏私有资源是否存在，避免未授权读取时透露资源元数据。
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, models.ErrMessageForbidden) ||
			errors.Is(err, models.ErrConversationForbidden) || errors.Is(err, models.ErrInvalidMember) {
			c.Status(http.StatusNotFound)
		} else {
			c.Status(http.StatusInternalServerError)
		}
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	if public {
		c.Header("Cache-Control", "public, max-age=300")
	} else {
		c.Header("Cache-Control", "private, no-store")
	}
	c.File(path)
}

func writeResourceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, models.ErrResourceQuota):
		responses.Error(c, http.StatusInsufficientStorage, models.ErrResourceQuota.Error())
	case errors.Is(err, models.ErrMessageForbidden), errors.Is(err, models.ErrConversationForbidden):
		responses.Error(c, http.StatusForbidden, "无权上传会话附件")
	case errors.Is(err, models.ErrInvalidResourceType),
		errors.Is(err, models.ErrInvalidResourceFile),
		errors.Is(err, models.ErrInvalidMember):
		responses.Error(c, http.StatusBadRequest, "参数校验失败")
	default:
		responses.Error(c, http.StatusInternalServerError, "服务器内部错误")
	}
}
