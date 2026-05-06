package handlers

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	jsoniter "github.com/json-iterator/go"
	"github.com/rs/zerolog/log"
	"go_/database"
	"go_/structs"
)

func getPixivBookmarksHandler(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	page, err := strconv.Atoi(ctx.Query("page", ctx.Query("p", "1")))
	if err != nil || page <= 0 {
		page = 1
	}

	rest := normalizePixivBookmarkRest(ctx.Query("rest", "hide"))
	mode := strings.TrimSpace(ctx.Query("mode", "all"))
	if mode == "" {
		mode = "all"
	}

	userID := strings.TrimSpace(ctx.Query("user_id", ctx.Query("id", "")))
	if userID == "" {
		if pixivCtx.PixivUserID == "" {
			return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie unavailable", nil)
		}
		userID = pixivCtx.PixivUserID
	}

	images, err := fetchPixivBookmarksFromPixiv(userID, page, rest, mode, "zh", pixivCtx.Cookie)
	if err != nil {
		if isPixivAuthFailure(err) {
			return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie invalid or permission denied", nil)
		}
		return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("failed to fetch Pixiv bookmarks: %v", err), nil)
	}

	importIDs := make([]string, 0, len(images))
	for _, image := range images {
		importIDs = append(importIDs, strconv.Itoa(image.PID))
	}
	triggerBackgroundIllustImportsWithCookie(importIDs, "bookmarks", pixivCtx.Cookie)

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"images":   images,
		"page":     page,
		"rest":     rest,
		"mode":     mode,
		"user_id":  userID,
		"has_more": len(images) > 0,
	})
}

func normalizePixivBookmarkRest(rest string) string {
	rest = strings.ToLower(strings.TrimSpace(rest))
	if rest == "show" {
		return "show"
	}
	return "hide"
}

func fetchPixivBookmarksFromPixiv(userID string, page int, rest string, mode string, lang string, pixivCookie string) ([]structs.RecommendationImage, error) {
	payload, err := fetchPixivBookmarksPayload(userID, page, rest, mode, lang, pixivCookie)
	if err != nil {
		return nil, err
	}

	body := payload["body"]
	detailMaps := extractIllustMapsFromValue(body)
	if len(detailMaps) == 0 {
		ids := extractIllustIDsFromValue(body)
		detailMaps, err = fetchIllustDetailsManyFromPixiv(ids, lang, userID, pixivCookie)
		if err != nil {
			return nil, err
		}
	}

	images := make([]structs.RecommendationImage, 0, len(detailMaps))
	seen := make(map[int]struct{}, len(detailMaps))
	for _, illustMap := range detailMaps {
		image, ok := buildRecommendationImageFromIllustMap(illustMap)
		if !ok {
			continue
		}
		if _, exists := seen[image.PID]; exists {
			continue
		}
		seen[image.PID] = struct{}{}
		image.IsBookmarked = true
		image = enrichBookmarkRecommendationFromLocalImage(image)
		images = append(images, image)
	}
	return images, nil
}

func enrichBookmarkRecommendationFromLocalImage(image structs.RecommendationImage) structs.RecommendationImage {
	localImage, err := database.GetImageByIdCurrent(image.PID)
	if err != nil {
		return image
	}
	if image.BookmarkCount <= 0 {
		image.BookmarkCount = localImage.BookmarkCount
	}
	if !image.IsBookmarked {
		image.IsBookmarked = localImage.IsBookmarked
	}
	if image.Author.Name == "" {
		image.Author.Name = localImage.Author.Name
	}
	if image.Author.UID == "" {
		image.Author.UID = localImage.Author.UID
	}
	if image.Author.AvatarURL == "" {
		image.Author.AvatarURL = localImage.Author.AvatarURL
		image.Author.AvatarUpdatedAt = localImage.Author.AvatarUpdatedAt
		image.Author.AvatarNeedsFresh = localImage.Author.AvatarNeedsFresh
	}
	if image.PublishedAt <= 0 {
		image.PublishedAt = localImage.PublishedAt
	}
	if image.PageCount <= 0 && len(localImage.Pages) > 0 {
		image.PageCount = len(localImage.Pages)
	}
	return image
}

func fetchPixivBookmarksPayload(userID string, page int, rest string, mode string, lang string, pixivCookie string) (map[string]interface{}, error) {
	baseURL := "https://www.pixiv.net/touch/ajax/user/bookmarks"
	params := url.Values{}
	params.Add("id", userID)
	params.Add("type", "illust")
	params.Add("rest", rest)
	params.Add("p", strconv.Itoa(page))
	params.Add("order", "desc")
	params.Add("mode", mode)
	params.Add("lang", lang)
	fullURL := baseURL + "?" + params.Encode()

	transport := &http.Transport{}
	if defaultPixivProxy != "" {
		proxyURL, err := url.Parse(defaultPixivProxy)
		if err != nil {
			return nil, fmt.Errorf("%w: parse bookmarks proxy: %w", ErrInternalSetupFailed, err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create bookmarks request: %w", ErrInternalSetupFailed, err)
	}
	if err = setPixivHeadersWithCookie(req, pixivCookie, userID); err != nil {
		return nil, fmt.Errorf("%w: set bookmarks headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", fmt.Sprintf("https://www.pixiv.net/users/%s/bookmarks/artworks?rest=%s", userID, rest))
	req.Header.Set("x-user-id", userID)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: bookmarks request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("%w: failed to read bookmarks response: %w", ErrPixivReadBodyFailed, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, resp.StatusCode, string(bodyBytes))
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("%w: failed to parse bookmarks response: %w", ErrPixivParseFailed, err)
	}
	if errorFlag, ok := payload["error"].(bool); ok && errorFlag {
		log.Warn().Interface("message", payload["message"]).Msg("Pixiv bookmarks endpoint returned error")
	}
	return payload, nil
}
