package handlers

import (
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	jsoniter "github.com/json-iterator/go"
	"github.com/rs/zerolog/log"
	"go_/structs"
)

func InitHandlers(app *fiber.App) {
	app.Use(cors.New(cors.Config{
		AllowOrigins: "*",
		AllowMethods: "GET, POST, PUT, DELETE",
	}))
	app.Get("/api/users", listAppUsers)
	app.Post("/api/users", createAppUser)
	app.Post("/api/users/switch", switchActiveUser)
	app.Post("/api/auth/session", loginWithPixivSession)
	app.Get("/api/pixiv/cookie", getPixivCookie)
	app.Get("/api/pixiv/lognow", getPixivUser)
	app.Post("/api/pixiv/cookie", updateCurrentUserPixivCookie)
	app.Get("/api/pixiv/image/update", triggerUpdateAllHandler)
	app.Get("/api/pixiv/image/checker", triggerUpdateAllHandlerChecker)
	app.Get("/api/image/proxy", proxyPixivImage)
	app.Get("/api/pixiv/image/:pid", getImageByPid)
	app.Get("/api/image/:pid", getNormalizedImageByPid)
	app.Get("/api/image/:pid/recommendations", getImageRecommendations)
	app.Get("/api/pixiv/discovery/artworks", getDiscoveryRecommendations)
	app.Get("/api/pixiv/bookmarks", getPixivBookmarksHandler)
	app.Get("/api/pixiv/ranking/daily", getDailyRankingHandler)
	app.Get("/api/system/summary", getSystemSummary)
	app.Post("/api/image/:pid/bookmark", bookmarkImageHandler)
	app.Delete("/api/image/:pid/bookmark", unbookmarkImageHandler)
	app.Post("/api/image/:pid/like", likeImageHandler)
	app.Post("/api/pixiv/image/following", postFollowLatestIllustsHandler)
	app.Post("/api/pixiv/usr/following", postFollowingUsersHandler)
	app.Get("/api/pixiv/following/authors", getFollowingAuthorsHandlerV2)
	app.Post("/api/image", searchImages)
	app.Post("/api/tag", getTagsWithPagination)
	app.Get("/api/tag/tag-statistics", getTagsWithCount)
	app.Get("/api/author/author-statistics", getAuthorsWithCount)
	app.Get("/api/author/:uid/profile", getAuthorProfile)
	app.Post("/api/author/avatar/refresh", refreshAuthorAvatars)

}
func sendCommonResponse(ctx *fiber.Ctx, code int, message string, data map[string]interface{}) error {
	response := structs.Response{
		Code: code,
		Msg:  message,
		Data: data,
	}
	json, err := jsoniter.Marshal(response)
	if err != nil {
		// THIS SHOULD NOT HAPPEN
		// If this happens, just stop the server and wait for further investigation
		log.Error().Err(err).Msg("发送报文出现错误")
	}
	return ctx.Status(code).Send(json)
}
