package handlers

import (
	"database/sql"
	"strings"

	"github.com/gofiber/fiber/v2"
	"github.com/rs/zerolog/log"
	"go_/database"
)

type createUserRequest struct {
	Name        string `json:"name"`
	PixivUserID string `json:"pixiv_user_id"`
	SetActive   bool   `json:"set_active"`
}

type switchUserRequest struct {
	UserID int `json:"user_id"`
}

type sessionLoginRequest struct {
	Session string `json:"session"`
	Name    string `json:"name"`
}

func listAppUsers(ctx *fiber.Ctx) error {
	users, err := database.ListAppUsers()
	if err != nil {
		log.Error().Err(err).Msg("Failed to list app users")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "读取用户列表失败", nil)
	}

	activeUser, err := database.EnsureActiveAppUser()
	if err != nil {
		log.Error().Err(err).Msg("Failed to load active app user")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "读取当前用户失败", nil)
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"users":          users,
		"active_user":    activeUser,
		"active_user_id": activeUser.ID,
	})
}

func createAppUser(ctx *fiber.Ctx) error {
	var req createUserRequest
	if err := ctx.BodyParser(&req); err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "无法解析用户创建请求", nil)
	}

	user, err := database.CreateAppUser(req.Name, req.PixivUserID, req.SetActive)
	if err != nil {
		log.Error().Err(err).Msg("Failed to create app user")
		return sendCommonResponse(ctx, fiber.StatusBadRequest, err.Error(), nil)
	}

	users, _ := database.ListAppUsers()
	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"user":           user,
		"users":          users,
		"active_user":    user,
		"active_user_id": user.ID,
	})
}

func switchActiveUser(ctx *fiber.Ctx) error {
	var req switchUserRequest
	if err := ctx.BodyParser(&req); err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "无法解析切换用户请求", nil)
	}
	if req.UserID <= 0 {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "缺少有效用户 ID", nil)
	}

	err := database.SetActiveAppUser(req.UserID)
	if err != nil {
		if err == sql.ErrNoRows {
			return sendCommonResponse(ctx, fiber.StatusNotFound, "用户不存在", nil)
		}
		log.Error().Err(err).Msg("Failed to switch app user")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "切换用户失败", nil)
	}

	activeUser, err := database.GetAppUserByID(req.UserID)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "读取切换后的用户失败", nil)
	}
	users, _ := database.ListAppUsers()
	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"users":          users,
		"active_user":    activeUser,
		"active_user_id": activeUser.ID,
	})
}

func logoutCurrentUser(ctx *fiber.Ctx) error {
	userCtx, err := requireRequestUser(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "无法确定当前用户", nil)
	}

	if err = database.UpdatePixivCookieByUserID(userCtx.User.ID, ""); err != nil {
		log.Error().Err(err).Int("user_id", userCtx.User.ID).Msg("Failed to clear current user Pixiv cookie")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "退出登录失败", nil)
	}
	if err = database.UpdateAppUserPixivUserID(userCtx.User.ID, ""); err != nil {
		log.Error().Err(err).Int("user_id", userCtx.User.ID).Msg("Failed to clear current user Pixiv user id")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "退出登录失败", nil)
	}

	activeUser, err := database.GetAppUserByID(userCtx.User.ID)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "读取当前用户失败", nil)
	}
	users, _ := database.ListAppUsers()
	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"users":          users,
		"active_user":    activeUser,
		"active_user_id": activeUser.ID,
	})
}

func updateCurrentUserPixivCookie(ctx *fiber.Ctx) error {
	userCtx, err := requireRequestUser(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "无法确定当前用户", nil)
	}

	req := new(UpdateCookieRequest)
	if err = ctx.BodyParser(req); err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, err.Error(), nil)
	}

	cookie := strings.TrimSpace(req.Cookie)
	if cookie == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "cookie 不能为空", nil)
	}
	if !strings.Contains(cookie, "=") {
		cookie = "PHPSESSID=" + cookie
	}

	if err = database.UpdatePixivCookieByUserID(userCtx.User.ID, cookie); err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
	}

	pixivUserID := extractPixivUserIDFromCookie(cookie)
	if pixivUserID != "" {
		_ = database.UpdateAppUserPixivUserID(userCtx.User.ID, pixivUserID)
	}

	user, loadErr := database.GetAppUserByID(userCtx.User.ID)
	if loadErr != nil {
		user = userCtx.User
	}
	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"user": user,
	})
}

func loginWithPixivSession(ctx *fiber.Ctx) error {
	var req sessionLoginRequest
	if err := ctx.BodyParser(&req); err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "无法解析登录请求", nil)
	}

	cookie := strings.TrimSpace(req.Session)
	if cookie == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "session 不能为空", nil)
	}
	if !strings.Contains(cookie, "=") {
		cookie = "PHPSESSID=" + cookie
	}

	pixivUserID, displayName, err := validatePixivSession(cookie)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to validate Pixiv session")
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "提供的 session 无效或已过期", nil)
	}

	appUserName := strings.TrimSpace(req.Name)
	if appUserName == "" {
		appUserName = displayName
	}
	if appUserName == "" {
		appUserName = pixivUserID
	}

	existingUser, lookupErr := database.GetAppUserByPixivUserID(pixivUserID)
	if lookupErr == nil {
		if err = database.UpdateAppUserName(existingUser.ID, appUserName); err != nil {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
		}
		if err = database.UpdatePixivCookieByUserID(existingUser.ID, cookie); err != nil {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
		}
		if err = database.SetActiveAppUser(existingUser.ID); err != nil {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
		}
		activeUser, _ := database.GetAppUserByID(existingUser.ID)
		users, _ := database.ListAppUsers()
		return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
			"users":          users,
			"active_user":    activeUser,
			"active_user_id": activeUser.ID,
			"is_new_user":    false,
		})
	}

	namedUser, nameLookupErr := database.GetAppUserByName(appUserName)
	if nameLookupErr == nil && strings.TrimSpace(namedUser.PixivUserID) == "" {
		if err = database.UpdateAppUserPixivUserID(namedUser.ID, pixivUserID); err != nil {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
		}
		if err = database.UpdatePixivCookieByUserID(namedUser.ID, cookie); err != nil {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
		}
		if err = database.SetActiveAppUser(namedUser.ID); err != nil {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
		}
		activeUser, _ := database.GetAppUserByID(namedUser.ID)
		users, _ := database.ListAppUsers()
		return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
			"users":          users,
			"active_user":    activeUser,
			"active_user_id": activeUser.ID,
			"is_new_user":    false,
		})
	}

	user, err := database.CreateAppUser(appUserName, pixivUserID, true)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
	}
	if err = database.UpdatePixivCookieByUserID(user.ID, cookie); err != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
	}
	activeUser, _ := database.GetAppUserByID(user.ID)
	users, _ := database.ListAppUsers()
	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"users":          users,
		"active_user":    activeUser,
		"active_user_id": activeUser.ID,
		"is_new_user":    true,
	})
}
