package handlers

import (
	"github.com/gofiber/fiber/v2"
	"github.com/rs/zerolog/log"
	"go_/database"
	"time"
)

func getSystemSummary(ctx *fiber.Ctx) error {
	summary, err := database.GetSystemSummaryRowCurrent()
	if err != nil {
		log.Error().Err(err).Msg("Failed to load system summary")
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "读取系统摘要失败", nil)
	}

	cacheBytes, cacheFiles, cacheErr := collectImageCacheSummary(imageCacheRoot)
	if cacheErr != nil {
		log.Warn().Err(cacheErr).Str("path", imageCacheRoot).Msg("Failed to collect image cache summary")
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "成功", map[string]interface{}{
		"image_total":          summary.ImageTotal,
		"author_total":         summary.AuthorTotal,
		"bookmarked_total":     summary.BookmarkedTotal,
		"unbookmarked_total":   summary.ImageTotal - summary.BookmarkedTotal,
		"recent_24h_added":     summary.Recent24hAdded,
		"cache_path":           imageCacheRoot,
		"cache_total_bytes":    cacheBytes,
		"cache_file_count":     cacheFiles,
		"running_task_count":   currentRunningTaskCount(),
		"recent_failure_count": recentFailureCount(24 * time.Hour),
	})
}
