package handlers

import (
	"github.com/gofiber/fiber/v2"
	"github.com/rs/zerolog/log"
	"go_/database"
)

func getTagsByPid() {

}
func getTagsWithPagination(ctx *fiber.Ctx) error {
	var req SearchRequest
	if err := ctx.BodyParser(&req); err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "cannot parse JSON", nil)
	}

	if req.Page <= 0 {
		req.Page = 1
	}

	if req.PageSize <= 0 {
		req.PageSize = 20
	}
	tags, err := database.GetTagsCurrent(req.Page, req.PageSize)
	if err != nil {
		log.Error().Err(err).Msg("Failed to load tags with pagination")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, err.Error(), nil)
	}
	return sendCommonResponse(ctx, 200, "success", map[string]interface{}{
		"tags":  tags,
		"total": len(tags),
	})
}

func getTagsWithCount(ctx *fiber.Ctx) error {
	tags, err := database.GetTagCountsCurrent()
	if err != nil {
		log.Error().Msg(err.Error())
		return sendCommonResponse(ctx, 500, "error", nil)
	}
	return sendCommonResponse(ctx, 200, "success", map[string]interface{}{
		"tags":  tags,
		"total": len(tags),
	})
}
