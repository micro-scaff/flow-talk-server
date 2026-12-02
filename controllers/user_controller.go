package controllers

import (
	"net/http"
	"strconv"
	"strings"

	"flow-talk/models"
	"flow-talk/responses"

	"github.com/gin-gonic/gin"
)

// UserController 处理用户列表相关接口。
type UserController struct{}

// Index 获取数据库中的 user 信息。
func (ctl UserController) Index(c *gin.Context) {
	// 该接口在 routers/router.go 中挂了 AuthRequired 中间件，只有携带有效 token 的请求能访问。
	// all=true 时返回全部用户；否则支持 limit/offset 分页读取。
	// 参数只影响查询范围，不参与权限放大；当前调用方仍只能看到 DTO 中允许暴露的字段。
	limit, limitOK := parseNonNegativeInt(c.Query("limit"), 0)
	offset, offsetOK := parseNonNegativeInt(c.Query("offset"), 0)
	beforeID, beforeErr := strconv.ParseInt(c.DefaultQuery("before_id", "0"), 10, 64)
	all, allOK := parseBool(c.Query("all"))
	source := strings.TrimSpace(c.Query("auth_source"))
	if !limitOK || !offsetOK || beforeErr != nil || beforeID < 0 || !allOK ||
		(source != "" && source != models.AuthSourceLocal && source != models.AuthSourceExternal) {
		responses.Error(c, http.StatusBadRequest, "用户列表筛选条件无效")
		return
	}
	options := models.UserListOptions{
		Keyword: c.Query("keyword"), AuthSource: source, Limit: limit, Offset: offset, BeforeID: beforeID, All: all,
	}
	if rawStatus, provided := c.GetQuery("status"); provided {
		status, ok := parseNonNegativeInt(rawStatus, -1)
		if !ok || (status != models.UserStatusEnabled && status != models.UserStatusDisabled) {
			responses.Error(c, http.StatusBadRequest, "用户状态筛选无效")
			return
		}
		options.Status = &status
	}

	users, err := models.ListUsers(options)
	if err != nil {
		responses.Error(c, http.StatusInternalServerError, "服务器内部错误")
		return
	}
	responses.Success(c, users, "获取用户列表成功")
}

// 显式传入的非法筛选字段返回参数错误，避免静默扩大目录查询范围。
func parseNonNegativeInt(value string, fallback int) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback, true
	}
	number, err := strconv.Atoi(value)
	return number, err == nil && number >= 0
}

func parseBool(value string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "y":
		return true, true
	case "", "0", "false", "no", "n":
		return false, true
	default:
		return false, false
	}
}
