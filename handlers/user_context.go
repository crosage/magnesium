package handlers

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v2"
	"go_/database"
	"go_/structs"
)

const appUserHeader = "X-App-User-Id"

type requestUserContext struct {
	User structs.AppUser
}

type requestPixivContext struct {
	User        structs.AppUser
	Cookie      string
	PixivUserID string
}

func getRequestUser(ctx *fiber.Ctx) (structs.AppUser, error) {
	headerValue := strings.TrimSpace(ctx.Get(appUserHeader))
	if headerValue == "" {
		return database.EnsureActiveAppUser()
	}

	userID, err := strconv.Atoi(headerValue)
	if err != nil || userID <= 0 {
		return database.EnsureActiveAppUser()
	}
	return database.GetAppUserByID(userID)
}

func requireRequestUser(ctx *fiber.Ctx) (requestUserContext, error) {
	user, err := getRequestUser(ctx)
	if err != nil {
		return requestUserContext{}, err
	}
	return requestUserContext{User: user}, nil
}

func loadPixivContextForUser(user structs.AppUser) (requestPixivContext, error) {
	cookie, err := database.GetPixivCookieByUserID(user.ID)
	if err != nil {
		return requestPixivContext{}, err
	}

	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return requestPixivContext{}, fmt.Errorf("pixiv session unavailable")
	}

	pixivUserID := strings.TrimSpace(user.PixivUserID)
	if pixivUserID == "" {
		pixivUserID = extractPixivUserIDFromCookie(cookie)
	}

	return requestPixivContext{
		User:        user,
		Cookie:      cookie,
		PixivUserID: pixivUserID,
	}, nil
}

func requireRequestPixivContext(ctx *fiber.Ctx) (requestPixivContext, error) {
	userCtx, err := requireRequestUser(ctx)
	if err != nil {
		return requestPixivContext{}, err
	}
	return loadPixivContextForUser(userCtx.User)
}
