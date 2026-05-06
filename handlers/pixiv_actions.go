package handlers

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	jsoniter "github.com/json-iterator/go"
	"github.com/rs/zerolog/log"
	"go_/database"
)

var (
	pixivCSRFTokenPattern        = regexp.MustCompile(`"token":"([^"]+)"`)
	pixivEscapedCSRFTokenPattern = regexp.MustCompile(`\\"token\\":\\"([^\\"]+)\\"`)
	pixivNextDataPattern         = regexp.MustCompile(`(?s)<script id="__NEXT_DATA__" type="application/json">(.*?)</script>`)
)

type imageBookmarkRequest struct {
	Private bool     `json:"private"`
	Comment string   `json:"comment"`
	Tags    []string `json:"tags"`
}

func bookmarkImageHandler(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	pid := strings.TrimSpace(ctx.Params("pid"))
	if pid == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "missing pid", nil)
	}

	var req imageBookmarkRequest
	if len(ctx.Body()) > 0 {
		if err = ctx.BodyParser(&req); err != nil {
			return sendCommonResponse(ctx, fiber.StatusBadRequest, "invalid bookmark request", nil)
		}
	}

	result, err := addPixivBookmark(pid, req.Private, req.Comment, req.Tags, pixivCtx.Cookie)
	if err != nil {
		recordRecentFailure()
		return handlePixivActionError(ctx, err, "failed to bookmark image")
	}
	pidInt, convErr := strconv.Atoi(pid)
	if convErr == nil {
		bookmarkID := firstString(result["bookmark_id"])
		if bodyMap, ok := result["body"].(map[string]interface{}); ok {
			bookmarkID = firstString(bookmarkID, bodyMap["bookmark_id"], bodyMap["bookmarkId"], bodyMap["id"])
		}
		_ = database.UpsertImageUserStateCurrent(pidInt, true, bookmarkID)
	}

	image, err := refreshImageAfterPixivAction(pid, true, pixivCtx.Cookie)
	if err != nil {
		recordRecentFailure()
		return handlePixivActionError(ctx, err, "bookmark succeeded but image refresh failed")
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"image":          image,
		"action_result":  result,
		"is_bookmarked":  true,
		"bookmark_scope": map[bool]string{true: "private", false: "public"}[req.Private],
	})
}

func unbookmarkImageHandler(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	pid := strings.TrimSpace(ctx.Params("pid"))
	if pid == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "missing pid", nil)
	}

	bookmarkID, err := fetchCurrentBookmarkID(pid, pixivCtx.Cookie)
	if err != nil {
		recordRecentFailure()
		return handlePixivActionError(ctx, err, "failed to load bookmark state")
	}
	if bookmarkID == "" {
		pidInt, _ := strconv.Atoi(pid)
		_ = database.UpsertImageUserStateCurrent(pidInt, false, "")
		image, loadErr := database.GetImageByIdCurrent(pidInt)
		if loadErr == nil {
			return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
				"image":         image,
				"is_bookmarked": false,
			})
		}
		return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
			"is_bookmarked": false,
		})
	}

	result, err := deletePixivBookmark(pid, bookmarkID, pixivCtx.Cookie)
	if err != nil {
		recordRecentFailure()
		return handlePixivActionError(ctx, err, "failed to remove bookmark")
	}
	if pidInt, convErr := strconv.Atoi(pid); convErr == nil {
		_ = database.UpsertImageUserStateCurrent(pidInt, false, "")
	}

	image, err := refreshImageAfterPixivAction(pid, false, pixivCtx.Cookie)
	if err != nil {
		recordRecentFailure()
		return handlePixivActionError(ctx, err, "bookmark removal succeeded but image refresh failed")
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"image":         image,
		"action_result": result,
		"is_bookmarked": false,
		"bookmark_id":   bookmarkID,
	})
}

func refreshImageAfterPixivAction(pid string, fallbackBookmarkState bool, pixivCookie string) (interface{}, error) {
	if _, err := fetchPixivIllustDataFromPixivWithCookie(pid, defaultPixivProxy, pixivCookie); err != nil {
		pidInt, convErr := strconv.Atoi(pid)
		if convErr == nil {
			_ = database.UpsertImageUserStateCurrent(pidInt, fallbackBookmarkState, "")
		}
		return nil, err
	}

	pidInt, err := strconv.Atoi(pid)
	if err != nil {
		return nil, err
	}
	return database.GetImageByIdCurrent(pidInt)
}

func fetchCurrentBookmarkID(pid string, pixivCookie string) (string, error) {
	illustData, err := fetchPixivIllustDataFromPixivWithCookie(pid, defaultPixivProxy, pixivCookie)
	if err != nil {
		return "", err
	}

	bookmarkData, ok := illustData["bookmarkData"]
	if !ok || bookmarkData == nil {
		return "", nil
	}

	switch typed := bookmarkData.(type) {
	case map[string]interface{}:
		return firstString(typed["id"], typed["bookmarkId"], typed["bookmark_id"]), nil
	case string:
		return typed, nil
	default:
		return "", nil
	}
}

func addPixivBookmark(pid string, private bool, comment string, tags []string, pixivCookie string) (map[string]interface{}, error) {
	csrfToken, err := fetchPixivCSRFToken(defaultPixivProxy, pixivCookie)
	if err != nil {
		return nil, err
	}

	restrict := 0
	if private {
		restrict = 1
	}

	payload := map[string]interface{}{
		"illust_id": pid,
		"restrict":  restrict,
		"comment":   comment,
		"tags":      tags,
	}

	return doPixivJSONPost(
		"https://www.pixiv.net/ajax/illusts/bookmarks/add",
		fmt.Sprintf("https://www.pixiv.net/artworks/%s", pid),
		csrfToken,
		payload,
		defaultPixivProxy,
		pixivCookie,
	)
}

func deletePixivBookmark(pid string, bookmarkID string, pixivCookie string) (map[string]interface{}, error) {
	csrfToken, err := fetchPixivCSRFToken(defaultPixivProxy, pixivCookie)
	if err != nil {
		return nil, err
	}

	form := url.Values{}
	form.Set("bookmark_id", bookmarkID)

	return doPixivFormPost(
		"https://www.pixiv.net/ajax/illusts/bookmarks/delete",
		fmt.Sprintf("https://www.pixiv.net/artworks/%s", pid),
		csrfToken,
		form,
		defaultPixivProxy,
		pixivCookie,
	)
}

func fetchPixivCSRFToken(proxyStr string, pixivCookie string) (string, error) {
	client, err := newPixivHTTPClient(proxyStr)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodGet, "https://www.pixiv.net/", nil)
	if err != nil {
		return "", fmt.Errorf("%w: create csrf token request: %w", ErrInternalSetupFailed, err)
	}
	if err = setPixivHeadersWithCookie(req, pixivCookie, "csrf"); err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Referer", "https://www.pixiv.net/")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: csrf token request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return "", fmt.Errorf("%w: failed to read csrf page: %w", ErrPixivReadBodyFailed, readErr)
	}

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return "", fmt.Errorf("%w: csrf token page returned %d", ErrPixivBadStatus, resp.StatusCode)
	}

	token := extractPixivCSRFTokenFromHTML(bodyBytes)
	if token == "" {
		return "", fmt.Errorf("failed to extract Pixiv csrf token")
	}
	return token, nil
}

func extractPixivCSRFTokenFromHTML(bodyBytes []byte) string {
	if len(bodyBytes) == 0 {
		return ""
	}

	if token := extractPixivCSRFTokenFromNextData(bodyBytes); token != "" {
		return token
	}

	if matches := pixivCSRFTokenPattern.FindSubmatch(bodyBytes); len(matches) >= 2 {
		return string(matches[1])
	}
	if matches := pixivEscapedCSRFTokenPattern.FindSubmatch(bodyBytes); len(matches) >= 2 {
		return string(matches[1])
	}

	return ""
}

func extractPixivCSRFTokenFromNextData(bodyBytes []byte) string {
	matches := pixivNextDataPattern.FindSubmatch(bodyBytes)
	if len(matches) < 2 {
		return ""
	}

	var nextData map[string]interface{}
	if err := jsoniter.Unmarshal(matches[1], &nextData); err != nil {
		return ""
	}

	props, ok := nextData["props"].(map[string]interface{})
	if !ok {
		return ""
	}
	pageProps, ok := props["pageProps"].(map[string]interface{})
	if !ok {
		return ""
	}

	preloadedStateRaw, _ := pageProps["serverSerializedPreloadedState"].(string)
	if preloadedStateRaw == "" {
		return ""
	}

	var preloadedState map[string]interface{}
	if err := jsoniter.Unmarshal([]byte(preloadedStateRaw), &preloadedState); err != nil {
		return ""
	}

	apiMap, ok := preloadedState["api"].(map[string]interface{})
	if !ok {
		return ""
	}

	token, _ := apiMap["token"].(string)
	return token
}

func doPixivJSONPost(endpoint string, referer string, csrfToken string, payload map[string]interface{}, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	bodyBytes, err := jsoniter.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal pixiv json payload: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: create pixiv json request: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-csrf-token", csrfToken)
	return executePixivActionRequest(req, referer, proxyStr, pixivCookie)
}

func doPixivFormPost(endpoint string, referer string, csrfToken string, form url.Values, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("%w: create pixiv form request: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-csrf-token", csrfToken)
	return executePixivActionRequest(req, referer, proxyStr, pixivCookie)
}

func executePixivActionRequest(req *http.Request, referer string, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	client, err := newPixivHTTPClient(proxyStr)
	if err != nil {
		return nil, err
	}

	if err = setPixivHeadersWithCookie(req, pixivCookie, "action"); err != nil {
		return nil, err
	}
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	req.Header.Set("Origin", "https://www.pixiv.net")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: pixiv action request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("%w: failed to read pixiv action response: %w", ErrPixivReadBodyFailed, readErr)
	}

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, resp.StatusCode, string(bodyBytes))
	}

	var result map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &result); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPixivParseFailed, err)
	}

	if firstBool(result["error"]) {
		return nil, fmt.Errorf("%w: %s", ErrPixivBadStatus, firstString(result["message"]))
	}
	return result, nil
}

func newPixivHTTPClient(proxyStr string) (*http.Client, error) {
	transport := &http.Transport{}
	if proxyStr != "" {
		proxyURL, err := url.Parse(proxyStr)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy url: %w", err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}, nil
}

func handlePixivActionError(ctx *fiber.Ctx, err error, message string) error {
	log.Warn().Err(err).Msg(message)
	if isPixivAuthFailure(err) {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session is invalid or expired", nil)
	}
	return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("%s: %v", message, err), nil)
}
