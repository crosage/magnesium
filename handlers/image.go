package handlers

import (
	"errors"

	"github.com/gofiber/fiber/v2"
	"github.com/rs/zerolog/log"
	"go_/database"
)

var ErrResponseBodyEmpty = errors.New("response body is empty or not a map")

type SearchRequest struct {
	Tags             []string `json:"tags"`
	ExcludedTags     []string `json:"excluded_tags"`
	Page             int      `json:"page"`
	PageSize         int      `json:"size"`
	SortBy           string   `json:"sort_by"`
	SortOrder        string   `json:"sort_order"`
	Author           string   `json:"author"`
	AuthorUID        string   `json:"author_uid"`
	PID              *int     `json:"pid,omitempty"`
	MinBookmarkCount *int     `json:"min_bookmark_count,omitempty"`
	MaxBookmarkCount *int     `json:"max_bookmark_count,omitempty"`
	IsBookmarked     *bool    `json:"is_bookmarked,omitempty"`
	PublishedAfter   *int64   `json:"published_after,omitempty"`
	PublishedBefore  *int64   `json:"published_before,omitempty"`
}

func searchImages(ctx *fiber.Ctx) error {
	var req SearchRequest

	if err := ctx.BodyParser(&req); err != nil {
		rawBody := ctx.Body()
		log.Error().
			Err(err).
			Bytes("body", rawBody).
			Msg("Failed to parse image search request")
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "cannot parse JSON", nil)
	}

	if req.Page <= 0 {
		req.Page = 1
	}
	if req.PageSize <= 0 {
		req.PageSize = 20
	}
	if req.SortBy == "" {
		req.SortBy = "pid"
	}
	if req.SortOrder == "" {
		req.SortOrder = "DESC"
	}

	images, count, err := database.SearchImagesCurrent(
		req.Tags,
		req.ExcludedTags,
		req.Page,
		req.PageSize,
		req.Author,
		req.AuthorUID,
		req.SortBy,
		req.SortOrder,
		req.PID,
		req.MinBookmarkCount,
		req.MaxBookmarkCount,
		req.IsBookmarked,
		req.PublishedAfter,
		req.PublishedBefore,
	)
	if err != nil {
		log.Error().Err(err).Msg("Failed to search images")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "search images failed", nil)
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"images": images,
		"total":  count,
	})
}
