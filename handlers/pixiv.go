package handlers

import (
	"errors"
	"fmt"
	"github.com/gofiber/fiber/v2"
	jsoniter "github.com/json-iterator/go"
	"github.com/rs/zerolog/log"
	"go_/database"
	"go_/structs"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrPixivRequestFailed  = errors.New("failed to execute request to Pixiv API")
	ErrPixivBadStatus      = errors.New("pixiv API returned non-OK status")
	ErrPixivReadBodyFailed = errors.New("failed to read Pixiv response body")
	ErrPixivParseFailed    = errors.New("failed to parse JSON data from Pixiv")
	ErrInternalSetupFailed = errors.New("internal setup failed (request creation/headers)")
	ErrPixivUnauthorized   = errors.New("pixiv authentication failed")
	illustImportGuards     sync.Map
	illustImportSemaphore  = make(chan struct{}, getEnvInt("PIXIV_HELPER_IMPORT_CONCURRENCY", 1))
	followingAuthorsCache  sync.Map
)

const (
	followingAuthorsDefaultLimit = 48
	followingAuthorsMaxLimit     = 100
	followingAuthorsCacheTTL     = 2 * time.Minute
)

type followingAuthorsCacheEntry struct {
	Summaries []structs.FollowedAuthorSummary
	Total     int
	CachedAt  time.Time
}

type BookmarkPayload struct {
	IllustID string   `json:"illust_id"`
	Restrict int      `json:"restrict"`
	Comment  string   `json:"comment"`
	Tags     []string `json:"tags"`
}

func extractPixivUserIDFromCookie(cookie string) string {
	if cookie == "" {
		return ""
	}

	for _, part := range strings.Split(cookie, ";") {
		segment := strings.TrimSpace(part)
		if segment == "" {
			continue
		}
		if strings.HasPrefix(segment, "PHPSESSID=") {
			segment = strings.TrimPrefix(segment, "PHPSESSID=")
		}
		if segment == "" {
			continue
		}

		pieces := strings.SplitN(segment, "_", 2)
		if len(pieces) == 0 || pieces[0] == "" {
			continue
		}
		if _, err := strconv.Atoi(pieces[0]); err == nil {
			return pieces[0]
		}
	}

	return ""
}

func getCurrentPixivUserID() (string, error) {
	cookie, err := database.GetPixivCookie()
	if err != nil {
		return "", err
	}
	userID := extractPixivUserIDFromCookie(cookie)
	if userID == "" {
		return "", fmt.Errorf("failed to extract current Pixiv user ID from cookie")
	}
	return userID, nil
}

func extractPixivDisplayNameFromCookie(cookie string) string {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return ""
	}
	cookie = strings.TrimPrefix(cookie, "PHPSESSID=")
	parts := strings.SplitN(cookie, "_", 2)
	if len(parts) == 0 {
		return ""
	}
	if _, err := strconv.Atoi(parts[0]); err == nil {
		return parts[0]
	}
	return strings.TrimSpace(parts[0])
}

func validatePixivSession(cookie string) (string, string, error) {
	normalized := strings.TrimSpace(cookie)
	if normalized == "" {
		return "", "", fmt.Errorf("empty session")
	}
	if !strings.Contains(normalized, "=") {
		normalized = "PHPSESSID=" + normalized
	}

	userID := extractPixivUserIDFromCookie(normalized)
	if userID == "" {
		return "", "", fmt.Errorf("failed to extract Pixiv user id from session")
	}

	displayName := extractPixivDisplayNameFromCookie(normalized)
	if _, err := fetchFollowLatestIllustsValidation(userID, normalized); err != nil {
		return "", "", err
	}

	return userID, displayName, nil
}

func fetchFollowLatestIllustsValidation(userID string, pixivCookie string) (map[string]interface{}, error) {
	baseURL := "https://www.pixiv.net/touch/ajax/follow/latest"
	params := url.Values{}
	params.Add("type", "illusts")
	params.Add("p", "1")
	params.Add("include_meta", "1")
	params.Add("lang", "zh")
	fullURL := baseURL + "?" + params.Encode()

	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	if err = setPixivHeadersWithCookie(req, pixivCookie, userID); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 6.0; Nexus 5 Build/MRA58N) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Mobile Safari/537.36 Edg/146.0.0.0")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/bookmark_new_illust.php")
	req.Header.Set("x-user-id", userID)

	client := &http.Client{
		Transport: buildPixivTransport(defaultPixivProxy),
		Timeout:   20 * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if readErr != nil {
		return nil, readErr
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrPixivUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected Pixiv status: %d body %s", resp.StatusCode, string(bodyBytes))
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("failed to parse Pixiv validation response: %w", err)
	}

	if errorFlag, ok := payload["error"].(bool); ok && errorFlag {
		message, _ := payload["message"].(string)
		if message == "" {
			message = "pixiv validation returned error=true"
		}
		return nil, fmt.Errorf("%w: %s", ErrPixivUnauthorized, message)
	}

	bodyMap, ok := payload["body"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("pixiv validation missing body")
	}

	if _, ok := bodyMap["illusts"]; !ok {
		return nil, fmt.Errorf("pixiv validation missing illusts")
	}

	return payload, nil
}

func triggerBackgroundIllustImports(pids []string, source string) {
	pixivCookie, err := database.GetPixivCookie()
	if err != nil {
		log.Warn().Err(err).Str("source", source).Msg("Failed to load Pixiv cookie for background imports")
		return
	}
	triggerBackgroundIllustImportsWithCookie(pids, source, pixivCookie)
}

func triggerBackgroundIllustImportsWithCookie(pids []string, source string, pixivCookie string) {
	for _, pid := range pids {
		pid = strings.TrimSpace(pid)
		if pid == "" {
			continue
		}

		pidInt, err := strconv.Atoi(pid)
		if err != nil {
			continue
		}

		exists, err := database.CheckPidExistsCurrent(pidInt)
		if err != nil {
			log.Warn().Err(err).Str("pid", pid).Str("source", source).Msg("Failed to check illust existence before background import")
			continue
		}
		if exists {
			continue
		}

		stateAny, _ := illustImportGuards.LoadOrStore(pid, &atomicBool{})
		state := stateAny.(*atomicBool)
		if !state.CompareAndSwap(false, true) {
			continue
		}

		go func(importPID string, importSource string, guard *atomicBool) {
			defer guard.Store(false)
			finishTask := beginBackgroundIllustImportTask()
			defer finishTask()
			illustImportSemaphore <- struct{}{}
			defer func() { <-illustImportSemaphore }()
			time.Sleep(time.Duration(getEnvInt("PIXIV_HELPER_IMPORT_DELAY_MS", 450)) * time.Millisecond)

			if _, err := fetchPixivIllustDataFromPixivWithCookie(importPID, defaultPixivProxy, pixivCookie); err != nil {
				recordRecentFailure()
				log.Warn().Err(err).Str("pid", importPID).Str("source", importSource).Msg("Background illust import failed")
				return
			}

			log.Info().Str("pid", importPID).Str("source", importSource).Msg("Background illust import completed")
		}(pid, source, state)
	}
}

func getPixivCookie(ctx *fiber.Ctx) error {
	userCtx, err := requireRequestUser(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "unable to resolve current user", nil)
	}

	cookie, err := database.GetPixivCookieByUserID(userCtx.User.ID)
	if err != nil {
		log.Error().Msg(err.Error())
		return sendCommonResponse(ctx, 500, err.Error(), nil)
	}
	return sendCommonResponse(ctx, 200, "success", map[string]interface{}{
		"cookie": cookie,
	})
}

type UpdateCookieRequest struct {
	Cookie string `json:"cookie"`
}

func updatePixivCookie(ctx *fiber.Ctx) error {
	req := new(UpdateCookieRequest)
	if err := ctx.BodyParser(req); err != nil {
		return sendCommonResponse(ctx, 500, err.Error(), nil)
	}
	cookie := strings.TrimSpace(req.Cookie)
	if cookie == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "cookie is required", nil)
	}
	if !strings.Contains(cookie, "=") {
		cookie = "PHPSESSID=" + cookie
	}
	err := database.UpdatePixivCookie(cookie)
	if err != nil {
		return sendCommonResponse(ctx, 500, err.Error(), nil)
	}
	return sendCommonResponse(ctx, 200, "闂備胶鎳撻悺銊╁礉閺囩喐鍙忔繛鎴炵婵ジ鏌涢幘妤€鎳忛悗鐠玱okie", nil)

}

func setPixivHeaders(req *http.Request, pid string) error {
	pixivCookie, err := database.GetPixivCookie()
	if err != nil {
		return err
	}
	return setPixivHeadersWithCookie(req, pixivCookie, pid)
}

func setPixivHeadersWithCookie(req *http.Request, pixivCookie string, pid string) error {
	pixivCookie = strings.TrimSpace(pixivCookie)
	if pixivCookie == "" {
		return fmt.Errorf("pixiv session unavailable")
	}
	if !strings.Contains(pixivCookie, "=") {
		pixivCookie = "PHPSESSID=" + pixivCookie
	}
	userAgent := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/100.0.0.0 Safari/537.36"
	pixivBaseURL := "https://www.pixiv.net"
	req.Header.Set("Cookie", pixivCookie)
	req.Header.Set("User-Agent", userAgent)

	if pid != "" {
		req.Header.Set("Referer", pixivBaseURL)
	}
	return nil
}

var ErrPixivNotFound = errors.New("pixiv resource not found")

func fetchPixivIllustDataFromPixiv(pid string, proxyStr string) (map[string]interface{}, error) {
	pixivCookie, err := database.GetPixivCookie()
	if err != nil {
		return nil, err
	}
	return fetchPixivIllustDataFromPixivWithCookie(pid, proxyStr, pixivCookie)
}

func fetchPixivIllustDataFromPixivWithCookie(pid string, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	log.Debug().Str("pid", pid).Str("proxy", proxyStr).Msg("fetching Pixiv illust data")
	transport := &http.Transport{}
	if proxyStr != "" {
		proxyURL, err := url.Parse(proxyStr)
		if err != nil {
			log.Error().Err(err).Str("proxy_url", proxyStr).Msg("闂備礁鎼崯鐗堟叏閻㈠灚鍏滈柛鎾茬劍閸犲棝鏌ㄥ┑鍡橆棤闁逞屽墲婵倗绮嬮幒妤佹櫜闁搞儯鍔岄埀?URL")
			return nil, fmt.Errorf("濠电偛顕刊瀵稿緤閸ф绠栧┑鐘叉处閻撯偓閻庡箍鍎卞ú銊╁几閸岀偞鈷戦柟绋挎捣閹冲棙銇? %w", err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
		log.Debug().Str("proxy", proxyStr).Msg("using proxy")
	} else {
		log.Debug().Msg("not using proxy")
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	pixivURL := fmt.Sprintf("https://www.pixiv.net/ajax/illust/%s", pid)
	req, err := http.NewRequest("GET", pixivURL, nil)
	if err != nil {
		log.Error().Err(err).Str("pid", pid).Str("url", pixivURL).Msg("failed to create Pixiv request")
		return nil, fmt.Errorf("闂備礁鎼鍛偓姘煎墰缁辨捇骞橀懜闈涚彴闂備礁鐏濋鍥э耿閺夋埈鐔嗛柟顖涘缁ㄥ潡鎮? %w", err)
	}
	err = setPixivHeadersWithCookie(req, pixivCookie, pid)
	if err != nil {
		return nil, fmt.Errorf("闂佽崵濮崇粈浣规櫠娴犲鍋柛鈩冪懄鐎氭岸姊洪崹顕呭剳婵犫偓閺夋埈鐔嗛柤绋跨仛缂嶆垿鏌曢崶銊ョ仼闁? %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Error().Err(err).Str("pid", pid).Str("url", pixivURL).Msg("failed to request Pixiv API")
		return nil, fmt.Errorf("闂佽崵濮村ú顓㈠绩闁秵鍎?Pixiv API 濠电姰鍨洪崕鑲╁垝閸撗勫枂? %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		log.Warn().
			Str("pid", pid).
			Int("status_code", resp.StatusCode).
			Str("response_body", string(bodyBytes)).
			AnErr("read_error", readErr).
			Msg("Pixiv API returned non-OK status")

		if resp.StatusCode == http.StatusNotFound {
			return nil, ErrPixivNotFound
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("Pixiv API 闂佸搫顦弲婊堝蓟閵娿儍娲冀椤撶喓鍙嗗┑鐐叉鐢晠宕甸弽顓熺厽婵☆垰鐏濋悡鎰版煃? %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Error().Err(err).Str("pid", pid).Msg("failed to read Pixiv response body")
		return nil, fmt.Errorf("闂佽崵濮村ú鈺咁敋瑜戦妵?Pixiv 闂備礁鎲＄换鍌滅矓鐎垫瓕濮抽柛娆忣槸缁剁偤寮堕崼顐函鐞? %w", err)
	}
	var pixivData map[string]interface{}
	err = jsoniter.Unmarshal(bodyBytes, &pixivData)
	if err != nil {
		log.Error().Err(err).Str("pid", pid).Str("body", string(bodyBytes)).Msg("闂佽崵鍠愰悷杈╁緤妤ｅ啯鍊?Pixiv 闂佸搫顦弲婊堝蓟閵娿儍娲冀椤撶喎鍓?JSON 闂備浇妗ㄩ懗鑸垫櫠濡も偓閻ｅ灚鎷呴悷鎵獮闁哄鐗滈崑澶庮杺")
		return nil, fmt.Errorf("闂佽崵鍠愰悷杈╁緤妤ｅ啯鍊?Pixiv 闂備礁鎲＄换鍌滅矓鐎垫瓕濮抽柡灞诲劚閺嬩線鏌ｅΔ鈧悧鍡欑矈閿曗偓椤潡骞嗛幍顔剧勘闁? %w", err)
	}
	bodyInterface, ok := pixivData["body"]
	if !ok {
		log.Error().Interface("response_data", pixivData).Msg("Key 'body' not found in successful Pixiv response")
		return nil, fmt.Errorf("Pixiv response body field missing")
	}
	if bodyInterface == nil {
		log.Warn().Msg("Value for key 'body' is nil")
		return nil, fmt.Errorf("闂佽瀛╃粙鎺椼€冮崱娑辨晩?'body' 闂備焦鐪归崝宀€鈧凹鍓熼崺鈧い鎺戝閿涚喖鎮?nil")
	}
	pixivIllustData, ok := bodyInterface.(map[string]interface{})
	if !ok {
		log.Error().Interface("value", bodyInterface).Msg("Value for key 'body' is not a map[string]interface{}")
		return nil, fmt.Errorf("闂佽瀛╃粙鎺椼€冮崱娑辨晩?'body' 闂備焦鐪归崝宀€鈧凹鍓熼崺鈧い鎺戝閿涚喓绱掑Δ鈧ˇ闈涱嚕娴兼惌鏁嶉柣鎴濇濞堛劑姊洪崫鍕ⅱ闁哥姵鎸搁埢?map 缂傚倸鍊烽悞锕傚箰婵犳碍鍊?(闂佽楠稿﹢閬嶅磻閵堝拋鐎舵い鏍ㄧ矌鐏忕敻鎮归崶顏勭毢闁? %T)", bodyInterface)
	}
	log.Debug().Msg("Successfully extracted illust data from 'body' field.")
	pidstr, err := strconv.Atoi(pid)
	exists, err := database.CheckPidExistsCurrent(pidstr)
	print(exists)
	if err != nil {
		return nil, fmt.Errorf("error checking pid %s existence: %w", pid, err)
	}
	name := getIllustInformationFromPixivIllust(pixivIllustData)
	urls := getUrlsFromPixivIllust(pixivIllustData)
	bookmarkCount := getBookmarkCountFromPixivIllust(pixivIllustData)
	isBookmarked := getBookmarkFromPixivIllust(pixivIllustData)
	bookmarkID := getBookmarkIDFromPixivIllust(pixivIllustData)
	publishedAt := getPublishedAtFromPixivIllust(pixivIllustData)
	pageCount := getPageCountFromPixivIllust(pixivIllustData)
	authorInfo := structs.Author{
		Name: getUserNameFromPixivIllust(pixivIllustData),
		UID:  getUserIdFromPixivIllust(pixivIllustData),
	}

	author, err := database.GetOrCreateAuthorCurrent(authorInfo)

	if err != nil {
		return nil, fmt.Errorf("error getting or creating author for pid %s: %w", pid, err)
	}
	if author.UID != "" && author.AvatarNeedsFresh {
		avatarURL, avatarErr := fetchPixivUserAvatarFromPixivWithCookie(author.UID, proxyStr, pixivCookie)
		if avatarErr != nil {
			log.Warn().Err(avatarErr).Str("uid", author.UID).Msg("Failed to refresh author avatar")
		} else if avatarURL != "" {
			if updateErr := database.UpdateAuthorAvatarByUIDCurrent(author.UID, avatarURL, time.Now().Unix()); updateErr != nil {
				log.Warn().Err(updateErr).Str("uid", author.UID).Msg("Failed to persist author avatar")
			} else {
				author.AvatarURL = avatarURL
				author.AvatarUpdatedAt = time.Now().Unix()
				author.AvatarNeedsFresh = false
			}
		}
	}

	if exists {
		err = database.UpdateImageCurrent(pidstr, name, author.ID, bookmarkCount, isBookmarked, publishedAt, urls)
		if err != nil {
			return nil, fmt.Errorf("error updating image record for pid %s: %w", pid, err)
		}
		err = database.DeleteImageTagsCurrent(pidstr)
		if err != nil {
			return nil, fmt.Errorf("error clearing old tags for pid %s: %w", pid, err)
		}
	} else {
		_, err = database.CreateImageCurrent(pidstr, name, author.ID, bookmarkCount, isBookmarked, publishedAt, urls)
		if err != nil {
			return nil, fmt.Errorf("error creating image record for pid %s: %w", pid, err)
		}
	}
	if err = database.UpsertImageUserStateCurrent(pidstr, isBookmarked, bookmarkID); err != nil {
		return nil, fmt.Errorf("error updating image user state for pid %s: %w", pid, err)
	}

	tags := getTagsFromPixivIllust(pixivIllustData)
	for _, tagName := range tags {
		tid, err := database.GetOrCreateTagIdByNameCurrent(tagName)
		if err != nil {
			return nil, fmt.Errorf("error getting or creating tag id for tag '%s' (pid %s): %w", tagName, pid, err)
		}
		err = database.InsertImageTagCurrent(pidstr, tid)
		if err != nil {
			return nil, fmt.Errorf("error inserting image-tag link for pid %s, tag id %d: %w", pid, tid, err)
		}
	}

	if err = database.ReplacePagesByPidCurrent(pidstr, pageCount); err != nil {
		return nil, fmt.Errorf("error syncing image pages for pid %s: %w", pid, err)
	}
	return pixivIllustData, nil
}

func getTagsFromPixivIllust(result map[string]interface{}) []string {
	var tagNames []string
	tags, _ := result["tags"].(map[string]interface{})
	tagList, _ := tags["tags"].([]interface{})
	for _, tagItem := range tagList {
		tagMap, _ := tagItem.(map[string]interface{})
		tagName, _ := tagMap["tag"].(string)
		tagNames = append(tagNames, tagName)
	}
	return tagNames
}

func getUrlsFromPixivIllust(result map[string]interface{}) structs.ImageURLs {
	var extractedUrls structs.ImageURLs
	urlsInterface, ok := result["urls"]
	if !ok {
		return extractedUrls
	}

	urlsMap, ok := urlsInterface.(map[string]interface{})
	if !ok {
		return extractedUrls
	}
	if urlValue, ok := urlsMap["original"].(string); ok {
		extractedUrls.Original = urlValue
	}
	if urlValue, ok := urlsMap["mini"].(string); ok {
		extractedUrls.Mini = urlValue
	}
	if urlValue, ok := urlsMap["thumb"].(string); ok {
		extractedUrls.Thumb = urlValue
	}
	if urlValue, ok := urlsMap["small"].(string); ok {
		extractedUrls.Small = urlValue
	}
	if urlValue, ok := urlsMap["regular"].(string); ok {
		extractedUrls.Regular = urlValue
	}

	return extractedUrls
}

func getIllustInformationFromPixivIllust(result map[string]interface{}) string {
	var illustTitle string
	illustTitle = result["illustTitle"].(string)
	return illustTitle
}
func getUserIdFromPixivIllust(result map[string]interface{}) string {
	var userId string
	userId = result["userId"].(string)
	return userId
}
func getUserNameFromPixivIllust(result map[string]interface{}) string {
	var userName string
	userName = result["userName"].(string)
	return userName
}
func getBookmarkCountFromPixivIllust(result map[string]interface{}) int {
	var bookmarkCount int
	//log.Debug().Interface("test", result).Msg("test")
	bookmarkCount = int(result["bookmarkCount"].(float64))
	return bookmarkCount
}
func getBookmarkFromPixivIllust(result map[string]interface{}) bool {
	var isBookmarked bool
	bookmarkDataValue, ok := result["bookmarkData"]
	isBookmarked = ok && bookmarkDataValue != nil
	return isBookmarked
}

func getBookmarkIDFromPixivIllust(result map[string]interface{}) string {
	bookmarkDataValue, ok := result["bookmarkData"]
	if ok && bookmarkDataValue != nil {
		if bookmarkData, isMap := bookmarkDataValue.(map[string]interface{}); isMap {
			return firstString(bookmarkData["id"], bookmarkData["bookmarkId"], bookmarkData["bookmark_id"])
		}
		if bookmarkData, isString := bookmarkDataValue.(string); isString {
			return bookmarkData
		}
	}
	return firstString(result["bookmark_id"], result["bookmarkId"])
}

func getPublishedAtFromPixivIllust(result map[string]interface{}) int64 {
	raw := firstString(
		result["createDate"],
		result["uploadDate"],
		result["publishedAt"],
	)
	if raw == "" {
		return 0
	}

	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.Unix()
		}
	}

	if unixSeconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return unixSeconds
	}
	return 0
}

func getPageCountFromPixivIllust(result map[string]interface{}) int {
	pageCount := firstInt(result["pageCount"], result["page_count"])
	if pageCount <= 0 {
		return 1
	}
	return pageCount
}

func getNormalizedImageByPid(ctx *fiber.Ctx) error {
	pidStr := ctx.Params("pid")
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "闂備礁鎼崯鐗堟叏閻㈢鐤鹃柕澶嗘櫆閸?PID", nil)
	}

	existsLocally, existsErr := database.CheckPidExistsCurrent(pid)
	if existsErr != nil {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, fmt.Sprintf("婵犵妲呴崑鈧柛瀣崌閺岋紕浠︾拠鎻掑缂傚倸绉靛Λ鍐ㄧ暦椤愶絾濯撮悷娆忓珔閿曞倹鐓曟慨妯哄⒔閻ｉ亶鏌ｆ幊閸旀垵鐣烽悜钘壩╅柕澶涚导閺夘參鏌? %v", existsErr), nil)
	}

	_, fetchErr := fetchPixivIllustDataFromPixiv(pidStr, defaultPixivProxy)
	if fetchErr != nil {
		if !existsLocally {
			if errors.Is(fetchErr, ErrPixivNotFound) {
				return sendCommonResponse(ctx, fiber.StatusNotFound, "Pixiv artwork not found", nil)
			}
			if isPixivAuthFailure(fetchErr) {
				return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie 闁诲海鎳撻幉陇銇愰崘顔嘉﹂柟杈剧畱閺嬩線鏌涢銈呮瀻闁诲繑顨婇弻鈩冨緞婵犲倹娈诲┑鈥冲⒔閸庛倗绮欐径濠庡悑闁割偅绻傞弸娆撴⒑閹稿海鈽夐柣顓濈窔椤㈡岸顢楅崟顐ゎ槯闂佸壊鍋嗛崰鎰棯椤栫偞鐓?cookie", nil)
			}
			return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("闂備礁鍚嬮崕鎶藉床閼艰翰浜?Pixiv 濠电偠鎻徊鍓у垝瀹€鍕鐟滃繘骞忛悩缁樻櫆闁芥ê顦竟鍫熺節閵忊€冲姸缂侇喖澧介幉? %v", fetchErr), nil)
		}
		log.Warn().Err(fetchErr).Str("pid", pidStr).Msg("Failed to refresh image detail from Pixiv, falling back to local DB")
	}

	image, err := database.GetImageByIdCurrent(pid)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusNotFound, fmt.Sprintf("闂佽崵濮村ú鈺咁敋瑜戦妵鎰板炊閵婏箑顎撳┑鐘诧工閸燁垶骞嗛崒鐐村仯闁搞儳鍏樺顕€鏌涙惔锛勭鐎垫澘瀚蹇涱敃閵? %v", err), nil)
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"image": image,
	})
}

func fetchPixivFollowingFromPixiv(userID string, offset int, limit int, pixivCookie string) (map[string]interface{}, error) {
	baseURL := fmt.Sprintf("https://www.pixiv.net/ajax/user/%s/following", userID)
	params := url.Values{}
	params.Add("offset", strconv.Itoa(offset))
	params.Add("limit", strconv.Itoa(limit))
	params.Add("rest", "show")
	params.Add("tag", "")
	params.Add("acceptingRequests", "0")
	params.Add("lang", "zh")
	fullURL := baseURL + "?" + params.Encode()

	log.Debug().Str("url", fullURL).Str("userID", userID).Msg("fetchPixivFollowingFromPixiv: Preparing request")

	proxyURL, _ := url.Parse("http://127.0.0.1:7890")
	transport := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
	}
	client := &http.Client{
		Transport: transport,
	}

	req, err := http.NewRequest("GET", fullURL, nil)
	if err != nil {
		log.Error().Err(err).Msg("fetchPixivFollowingFromPixiv: Failed to create request object")
		return nil, fmt.Errorf("%w: creating request: %w", ErrInternalSetupFailed, err)
	}

	err = setPixivHeadersWithCookie(req, pixivCookie, "")
	if err != nil {
		log.Error().Err(err).Msg("fetchPixivFollowingFromPixiv: Failed to set common headers")
		return nil, fmt.Errorf("%w: setting common headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Referer", fmt.Sprintf("https://www.pixiv.net/users/%s/following", userID))
	req.Header.Set("x-user-id", userID)

	res, err := client.Do(req)
	if err != nil {
		log.Error().Err(err).Str("userID", userID).Msg("fetchPixivFollowingFromPixiv: Failed to execute request to Pixiv")
		return nil, fmt.Errorf("%w: %w", ErrPixivRequestFailed, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(res.Body)
		log.Error().Int("status", res.StatusCode).Str("body", string(bodyBytes)).Str("userID", userID).Msg("fetchPixivFollowingFromPixiv: Pixiv returned non-OK status")
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, res.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, res.StatusCode, string(bodyBytes))
	}

	bodyBytes, err := io.ReadAll(res.Body)
	if err != nil {
		log.Error().Err(err).Str("userID", userID).Msg("fetchPixivFollowingFromPixiv: Failed to read response body")
		return nil, fmt.Errorf("%w: %w", ErrPixivReadBodyFailed, err)
	}

	var pixivData map[string]interface{}
	err = jsoniter.Unmarshal(bodyBytes, &pixivData)
	if err != nil {
		log.Error().Err(err).Str("body", string(bodyBytes)).Msg("fetchPixivFollowingFromPixiv: Failed to parse JSON")
		return nil, fmt.Errorf("%w: %w", ErrPixivParseFailed, err)
	}

	log.Debug().Str("userID", userID).Msg("fetchPixivFollowingFromPixiv: Successfully fetched and parsed data")
	return pixivData, nil
}

func fetchPixivUserAvatarFromPixiv(userID string, proxyStr string) (string, error) {
	pixivCookie, err := database.GetPixivCookie()
	if err != nil {
		return "", err
	}
	return fetchPixivUserAvatarFromPixivWithCookie(userID, proxyStr, pixivCookie)
}

func fetchPixivUserAvatarFromPixivWithCookie(userID string, proxyStr string, pixivCookie string) (string, error) {
	transport := &http.Transport{}
	if proxyStr != "" {
		proxyURL, err := url.Parse(proxyStr)
		if err != nil {
			return "", fmt.Errorf("闂佽崵鍠愰悷杈╁緤妤ｅ啯鍊甸柤鎭掑劤椤╃兘鏌ㄥ┑鍡樺闁稿﹦鍋涢…鍧楀箚閹殿喚缈遍柣? %w", err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}

	fullURL := fmt.Sprintf("https://www.pixiv.net/ajax/user/%s?full=1&lang=zh", userID)
	req, err := http.NewRequest("GET", fullURL, nil)
	if err != nil {
		return "", fmt.Errorf("闂備礁鎲＄敮妤冪矙閹寸姷纾介柟鍓х帛閸嬨劑鏌曟繝蹇曠暠闁绘挻娲栬彁闁搞儻绲芥晶鎻捗归悡搴㈠櫧闁归濞€閺屻劎鈧綆鍓氶崟鐐節閵忊€冲姸缂侇喖澧介幉? %w", err)
	}
	if err = setPixivHeadersWithCookie(req, pixivCookie, ""); err != nil {
		return "", fmt.Errorf("闂佽崵濮崇粈浣规櫠娴犲鍋柛鈩冪⊕閸嬨劑鏌曟繝蹇曠暠闁绘挻娲栬彁闁搞儻绲芥晶鎻捗归悡搴㈠櫧闁归濞€閺屻劎鈧綆鍓氶崟鐐節閵忥絽鐓愭繛鍏肩懇婵＄敻骞嬮悩鍐差伕? %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("闂佽崵濮村ú顓㈠绩闁秵鍎?Pixiv 闂備焦妞垮鍧楀礉瀹ュ鏄ユ繛鎴炵懅閳瑰秹鏌嶉埡浣告殨缂佽鲸鐗曢…鍧楀箚閹殿喚缈遍柣? %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("Pixiv 闂備焦妞垮鍧楀礉瀹ュ鏄ユ繛鎴炵懅閳瑰秹鏌嶉埡浣告殨缂佽鲸鐗犻弻鐔煎箒閹烘垵濮庨悷婊呭缁嬫帒顭囨繝姘闁圭娴烽ˇ銉╂倵濞堝灝鏋涢柛濠冩倐閹?%d: %s", resp.StatusCode, string(bodyBytes))
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("闂佽崵濮村ú鈺咁敋瑜戦妵?Pixiv 闂備焦妞垮鍧楀礉瀹ュ鏄ユ繛鎴炵懅閳瑰秹鏌嶉埡浣告殨缂佽鲸鐗曢…鍧楀箚閹殿喚缈遍柣? %w", err)
	}

	var pixivData map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &pixivData); err != nil {
		return "", fmt.Errorf("闂佽崵鍠愰悷杈╁緤妤ｅ啯鍊?Pixiv 闂備焦妞垮鍧楀礉瀹ュ鏄ユ繛鎴炵懅閳瑰秹鏌嶉埡浣告殨缂佽鲸鐗曢…鍧楀箚閹殿喚缈遍柣? %w", err)
	}

	bodyMap, ok := pixivData["body"].(map[string]interface{})
	if !ok {
		return "", fmt.Errorf("Pixiv response body field missing")
	}
	imageBig, _ := bodyMap["imageBig"].(string)
	if imageBig == "" {
		imageBig, _ = bodyMap["image"].(string)
	}
	return imageBig, nil
}

func getFollowingAuthorsHandlerV2(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}
	userID := strings.TrimSpace(ctx.Query("user_id"))
	if userID == "" {
		userID = pixivCtx.PixivUserID
	}

	offset := 0
	if rawOffset := strings.TrimSpace(ctx.Query("offset")); rawOffset != "" {
		if parsed, err := strconv.Atoi(rawOffset); err == nil && parsed >= 0 {
			offset = parsed
		}
	}

	limit := followingAuthorsDefaultLimit
	if rawLimit := strings.TrimSpace(ctx.Query("limit")); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > followingAuthorsMaxLimit {
		limit = followingAuthorsMaxLimit
	}

	sortMode := normalizeFollowingAuthorSortMode(ctx.Query("sort"))
	forceRefresh := firstBool(ctx.Query("force"), ctx.Query("refresh"))
	query := strings.TrimSpace(ctx.Query("query"))

	allAuthors, total, err := getAllFollowingAuthorSummaries(userID, forceRefresh, pixivCtx.Cookie)
	if err != nil {
		return respondFollowingUsersError(ctx, err)
	}

	sortFollowingAuthorSummaries(allAuthors, sortMode)
	filteredAuthors := filterFollowingAuthorSummaries(allAuthors, query)

	if offset > len(filteredAuthors) {
		offset = len(filteredAuthors)
	}
	end := offset + limit
	if end > len(filteredAuthors) {
		end = len(filteredAuthors)
	}
	authors := filteredAuthors[offset:end]

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"authors":       authors,
		"total":         len(filteredAuthors),
		"overall_total": total,
		"offset":        offset,
		"limit":         limit,
		"user_id":       userID,
		"has_more":      offset+len(authors) < len(filteredAuthors),
		"sort_mode":     sortMode,
		"query":         query,
		"from_cache":    !forceRefresh,
	})
}

func respondFollowingUsersError(ctx *fiber.Ctx, err error) error {
	if errors.Is(err, ErrInternalSetupFailed) {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "internal server setup error", nil)
	}
	if errors.Is(err, ErrPixivRequestFailed) {
		return sendCommonResponse(ctx, fiber.StatusServiceUnavailable, "闂備礁鎼崯鐗堟叏閻㈠灚鍏滈柤绋跨仛娴溿倝鏌ｉ幇顓熺稇濠㈣泛绉归弻?Pixiv", nil)
	}
	if errors.Is(err, ErrPixivBadStatus) {
		errMsg := fmt.Sprintf("Pixiv 闂備胶顭堢换妤€鈻嶉弴銏犳瀬闁绘劕鎼粻鎶芥煏婢跺牆鍔氱紓宥嗘崌閹綊宕堕浣规殸闂佹椿浜炴晶妤€顕ラ崟顒佺秶妞ゆ劑鍎? %v", err)
		if isPixivAuthFailure(err) {
			return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie 闁诲海鎳撻幉陇銇愰崘顔嘉﹂柟杈剧畱閺嬩線鏌涢銈呮瀻闁诲繑顨婇弻鈩冨緞婵犲倹娈诲┑鈥冲⒔閸庛倗绮欐径濠庡悑闁割偅绻傞弸娆撴⒑閹稿海鈽夐柣顓濈窔椤㈡岸顢楅崟顐ゎ槯闂佸壊鍋嗛崰鎰棯椤栫偞鐓?cookie", nil)
		}
		return sendCommonResponse(ctx, fiber.StatusBadGateway, errMsg, nil)
	}
	if errors.Is(err, ErrPixivReadBodyFailed) {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "failed to read Pixiv response", nil)
	}
	if errors.Is(err, ErrPixivParseFailed) {
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "failed to parse Pixiv response", nil)
	}
	if isPixivAuthFailure(err) {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie 闁诲海鎳撻幉陇銇愰崘顔嘉﹂柟杈剧畱閺嬩線鏌涢銈呮瀻闁诲繑顨婇弻鈩冨緞婵犲倹娈诲┑鈥冲⒔閸庛倗绮欐径濠庡悑闁割偅绻傞弸娆撴⒑閹稿海鈽夐柣顓濈窔椤㈡岸顢楅崟顐ゎ槯闂佸壊鍋嗛崰鎰棯椤栫偞鐓?cookie", nil)
	}
	return sendCommonResponse(ctx, fiber.StatusInternalServerError, "unknown following list error", nil)
}

func buildFollowingAuthorSummaries(pixivData map[string]interface{}) ([]structs.FollowedAuthorSummary, int, error) {
	body, ok := pixivData["body"].(map[string]interface{})
	if !ok {
		return nil, 0, fmt.Errorf("Pixiv response body field missing")
	}

	total := firstInt(body["total"])
	users, ok := body["users"].([]interface{})
	if !ok {
		return nil, total, fmt.Errorf("Pixiv response users field missing")
	}

	summaries := make([]structs.FollowedAuthorSummary, 0, len(users))

	for _, item := range users {
		userMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		author := upsertFollowedAuthorFromPixiv(userMap)
		summary := buildFollowingAuthorSummary(userMap, author)
		summaries = append(summaries, summary)
	}

	return summaries, total, nil
}

func getAllFollowingAuthorSummaries(userID string, forceRefresh bool, pixivCookie string) ([]structs.FollowedAuthorSummary, int, error) {
	if !forceRefresh {
		if cachedAuthors, cachedTotal, ok := loadFollowingAuthorsCache(userID); ok {
			return cachedAuthors, cachedTotal, nil
		}
	}

	allAuthors := make([]structs.FollowedAuthorSummary, 0, followingAuthorsMaxLimit)
	total := 0
	offset := 0

	for {
		pixivData, err := fetchPixivFollowingFromPixiv(userID, offset, followingAuthorsMaxLimit, pixivCookie)
		if err != nil {
			return nil, 0, err
		}

		pageAuthors, pageTotal, err := buildFollowingAuthorSummaries(pixivData)
		if err != nil {
			return nil, 0, err
		}

		if total == 0 {
			total = pageTotal
		}

		allAuthors = append(allAuthors, pageAuthors...)
		offset += len(pageAuthors)

		if len(pageAuthors) == 0 || offset >= total {
			break
		}
	}

	storeFollowingAuthorsCache(userID, allAuthors, total)
	return cloneFollowingAuthorSummaries(allAuthors), total, nil
}

func loadFollowingAuthorsCache(userID string) ([]structs.FollowedAuthorSummary, int, bool) {
	cachedValue, ok := followingAuthorsCache.Load(userID)
	if !ok {
		return nil, 0, false
	}

	entry, ok := cachedValue.(followingAuthorsCacheEntry)
	if !ok {
		followingAuthorsCache.Delete(userID)
		return nil, 0, false
	}

	if time.Since(entry.CachedAt) > followingAuthorsCacheTTL {
		followingAuthorsCache.Delete(userID)
		return nil, 0, false
	}

	return cloneFollowingAuthorSummaries(entry.Summaries), entry.Total, true
}

func storeFollowingAuthorsCache(userID string, authors []structs.FollowedAuthorSummary, total int) {
	followingAuthorsCache.Store(userID, followingAuthorsCacheEntry{
		Summaries: cloneFollowingAuthorSummaries(authors),
		Total:     total,
		CachedAt:  time.Now(),
	})
}

func cloneFollowingAuthorSummaries(authors []structs.FollowedAuthorSummary) []structs.FollowedAuthorSummary {
	cloned := make([]structs.FollowedAuthorSummary, len(authors))
	copy(cloned, authors)
	return cloned
}

func normalizeFollowingAuthorSortMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "name":
		return "name"
	default:
		return "recent_work"
	}
}

func sortFollowingAuthorSummaries(authors []structs.FollowedAuthorSummary, sortMode string) {
	sort.SliceStable(authors, func(i, j int) bool {
		left := authors[i]
		right := authors[j]

		switch sortMode {
		case "name":
			leftName := strings.ToLower(left.Author.Name)
			rightName := strings.ToLower(right.Author.Name)
			if leftName != rightName {
				return leftName < rightName
			}
			return left.Author.UID < right.Author.UID
		default:
			if left.RecentWorkAt != right.RecentWorkAt {
				return left.RecentWorkAt > right.RecentWorkAt
			}
			return strings.ToLower(left.Author.Name) < strings.ToLower(right.Author.Name)
		}
	})
}

func filterFollowingAuthorSummaries(authors []structs.FollowedAuthorSummary, query string) []structs.FollowedAuthorSummary {
	keyword := strings.ToLower(strings.TrimSpace(query))
	if keyword == "" {
		return authors
	}

	filtered := make([]structs.FollowedAuthorSummary, 0, len(authors))
	for _, author := range authors {
		searchFields := []string{
			author.Author.Name,
			author.Author.UID,
			author.Comment,
			author.RecentWorkTitle,
		}
		for _, work := range author.RecentWorks {
			searchFields = append(searchFields, work.Title)
		}

		haystack := strings.ToLower(strings.Join(searchFields, " "))
		if strings.Contains(haystack, keyword) {
			filtered = append(filtered, author)
		}
	}

	return filtered
}

func buildFollowingAuthorSummary(userMap map[string]interface{}, author structs.Author) structs.FollowedAuthorSummary {
	recentWorks := extractFollowingPreviewWorks(userMap, 4)
	recentPID, recentAt, recentTitle, _ := summarizeFollowingPreviewWorks(recentWorks)
	previewCount := countFollowingPreviewWorks(userMap)

	return structs.FollowedAuthorSummary{
		Author:              author,
		Comment:             sanitizeAuthorComment(firstString(userMap["userComment"])),
		FollowedBack:        firstBool(userMap["followed"]),
		AcceptingCommission: firstBool(valueAtPath(userMap, "commission.acceptRequest")),
		Premium:             firstBool(userMap["premium"]),
		RecentWorkPID:       recentPID,
		RecentWorkTitle:     recentTitle,
		RecentWorkAt:        recentAt,
		PixivPreviewCount:   previewCount,
		RecentWorks:         recentWorks,
	}
}

func upsertFollowedAuthorFromPixiv(userMap map[string]interface{}) structs.Author {
	now := time.Now().Unix()
	uid := firstString(userMap["userId"])
	name := firstString(userMap["userName"])
	avatarURL := firstString(
		userMap["profileImageUrl"],
		userMap["profileImageSmallUrl"],
	)

	seed := structs.Author{
		UID:             uid,
		Name:            name,
		AvatarURL:       avatarURL,
		AvatarUpdatedAt: now,
	}
	author, err := database.GetOrCreateAuthorCurrent(seed)
	if err != nil {
		log.Warn().Err(err).Str("uid", uid).Msg("Failed to upsert followed author")
		seed.AvatarNeedsFresh = avatarURL == ""
		return seed
	}

	if avatarURL != "" {
		if err = database.UpdateAuthorAvatarByUIDCurrent(uid, avatarURL, now); err != nil {
			log.Warn().Err(err).Str("uid", uid).Msg("Failed to persist followed author avatar")
		} else {
			author.AvatarURL = avatarURL
			author.AvatarUpdatedAt = now
			author.AvatarNeedsFresh = false
		}
	}

	if author.UID == "" {
		author.UID = uid
	}
	if author.Name == "" {
		author.Name = name
	}
	return author
}

func extractFollowingPreviewWorks(userMap map[string]interface{}, maxItems int) []structs.FollowedAuthorWorkPreview {
	illusts, ok := userMap["illusts"].([]interface{})
	if !ok {
		return nil
	}

	previews := make([]structs.FollowedAuthorWorkPreview, 0, len(illusts))
	for _, item := range illusts {
		illustMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		pid := firstInt(illustMap["id"])
		thumbURL := firstString(
			illustMap["url"],
			illustMap["url_s"],
			illustMap["url_m"],
			illustMap["urlM"],
			illustMap["thumbnail"],
		)
		if pid <= 0 || thumbURL == "" {
			continue
		}

		previews = append(previews, structs.FollowedAuthorWorkPreview{
			PID:           pid,
			Title:         firstString(illustMap["title"]),
			ThumbURL:      thumbURL,
			BookmarkCount: firstInt(illustMap["bookmarkCount"]),
			PublishedAt:   getPublishedAtFromPixivIllust(illustMap),
			Width:         firstInt(illustMap["width"]),
			Height:        firstInt(illustMap["height"]),
		})
	}

	sort.SliceStable(previews, func(i, j int) bool {
		if previews[i].PublishedAt == previews[j].PublishedAt {
			return previews[i].PID > previews[j].PID
		}
		return previews[i].PublishedAt > previews[j].PublishedAt
	})

	if maxItems > 0 && len(previews) > maxItems {
		previews = previews[:maxItems]
	}

	return previews
}

func summarizeFollowingPreviewWorks(previews []structs.FollowedAuthorWorkPreview) (int, int64, string, int) {
	if len(previews) == 0 {
		return 0, 0, "", 0
	}

	head := previews[0]
	return head.PID, head.PublishedAt, head.Title, len(previews)
}

func countFollowingPreviewWorks(userMap map[string]interface{}) int {
	illusts, ok := userMap["illusts"].([]interface{})
	if !ok {
		return 0
	}
	return len(illusts)
}

func fetchFollowLatestIllustsFromPixiv(page int, mode, lang, userID string, pixivCookie string) ([]structs.Image, error) {
	baseURL := "https://www.pixiv.net/touch/ajax/follow/latest"
	// userID 濠电偛顕慨鎾箠閹版澘鏋侀柕鍫濇椤╂煡骞栧ǎ顒€鈧倝宕惔锝囩＝闁告劖鍎抽弸锔姐亜閺囥劌澧弫鍫ユ煕鐏炴儳鎼稿ù鐘茬墦閺?	baseURL := "https://www.pixiv.net/touch/ajax/follow/latest"
	params := url.Values{}
	params.Add("type", "illusts")
	params.Add("p", strconv.Itoa(page))
	params.Add("include_meta", "1")
	params.Add("lang", lang)
	fullURL := baseURL + "?" + params.Encode()
	log.Debug().Str("url", fullURL).Int("page", page).Str("mode", mode).Str("userID", userID).Msg("fetchFollowLatestIllusts: Preparing request")
	proxyURL, _ := url.Parse("http://127.0.0.1:7890")
	transport := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest("GET", fullURL, nil)
	if err != nil {
		log.Error().Err(err).Str("url", fullURL).Msg("fetchFollowLatestIllusts: Failed to create request object")
		return nil, fmt.Errorf("%w: creating request: %w", ErrInternalSetupFailed, err)
	}

	err = setPixivHeadersWithCookie(req, pixivCookie, userID)
	if err != nil {
		log.Error().Err(err).Msg("fetchFollowLatestIllusts: Failed to set common headers")
		return nil, fmt.Errorf("%w: setting common headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 6.0; Nexus 5 Build/MRA58N) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Mobile Safari/537.36 Edg/146.0.0.0")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/bookmark_new_illust.php")
	req.Header.Set("x-user-id", userID)

	res, err := client.Do(req)
	if err != nil {
		log.Error().Err(err).Str("url", fullURL).Str("userID", userID).Msg("fetchFollowLatestIllusts: Failed to execute request to Pixiv")
		return nil, fmt.Errorf("%w: executing request: %w", ErrPixivRequestFailed, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(res.Body)
		log.Error().Int("status", res.StatusCode).Str("body", string(bodyBytes)).Str("url", fullURL).Str("userID", userID).Msg("fetchFollowLatestIllusts: Pixiv returned non-OK status")
		return nil, fmt.Errorf("%w: status code %d", ErrPixivBadStatus, res.StatusCode)
	}

	bodyBytes, err := io.ReadAll(res.Body)
	if err != nil {
		log.Error().Err(err).Str("url", fullURL).Str("userID", userID).Msg("fetchFollowLatestIllusts: Failed to read response body")
		return nil, fmt.Errorf("%w: reading body: %w", ErrPixivReadBodyFailed, err)
	}

	var pixivData map[string]interface{}
	err = jsoniter.Unmarshal(bodyBytes, &pixivData)
	if err != nil {
		log.Error().Err(err).Str("body", string(bodyBytes)).Str("url", fullURL).Msg("fetchFollowLatestIllusts: Failed to parse JSON")
		return nil, fmt.Errorf("%w: unmarshaling json: %w", ErrPixivParseFailed, err)
	}

	log.Debug().Int("page", page).Str("mode", mode).Str("userID", userID).Msg("fetchFollowLatestIllusts: Successfully fetched and parsed data")
	bodyDataInterface, ok := pixivData["body"]
	if !ok {
		return nil, fmt.Errorf("%w: missing 'body' key", ErrPixivParseFailed)
	}
	bodyData, ok := bodyDataInterface.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("%w: invalid 'body' type", ErrPixivParseFailed)
	}
	illustsInterface, ok := bodyData["illusts"]
	if !ok {
		return nil, fmt.Errorf("%w: missing 'illusts' key in 'body'", ErrPixivParseFailed)
	}
	illustsSlice, ok := illustsInterface.([]interface{})
	if !ok {
		return nil, fmt.Errorf("%w: 'illusts' is not an array/slice", ErrPixivParseFailed)
	}

	images := make([]structs.Image, 0, len(illustsSlice))
	for _, itemInterface := range illustsSlice {
		illustMap, ok := itemInterface.(map[string]interface{})
		if !ok {
			continue
		}
		if !touchFollowIllustMatchesMode(illustMap, mode) {
			continue
		}

		idStr := firstString(illustMap["id"])
		if idStr == "" {
			continue
		}
		pid, err := strconv.Atoi(idStr)
		if err != nil {
			continue
		}

		already, err := database.CheckPidExistsCurrent(pid)
		if err != nil {
			return nil, err
		}
		if !already {
			if _, err = fetchPixivIllustDataFromPixiv(idStr, "http://127.0.0.1:7890"); err != nil {
				return nil, err
			}
		}

		image, err := database.GetImageByIdCurrent(pid)
		if err != nil {
			return nil, err
		}
		images = append(images, image)
	}
	return images, nil
}

func touchFollowIllustMatchesMode(illust map[string]interface{}, mode string) bool {
	if mode == "" || mode == "all" {
		return true
	}

	xRestrict := firstInt(illust["x_restrict"], illust["xRestrict"])
	restrict := firstInt(illust["restrict"])
	sl := firstInt(illust["sl"])
	isSensitive := xRestrict > 0 || restrict > 0 || sl >= 6 || touchFollowIllustHasSensitiveTag(illust)

	switch strings.ToLower(mode) {
	case "safe":
		return !isSensitive
	case "r18":
		return isSensitive
	default:
		return true
	}
}

func touchFollowIllustHasSensitiveTag(illust map[string]interface{}) bool {
	tagsInterface, ok := illust["tags"]
	if !ok {
		return false
	}
	tags, ok := tagsInterface.([]interface{})
	if !ok {
		return false
	}
	for _, tag := range tags {
		tagName, ok := tag.(string)
		if !ok {
			continue
		}
		normalized := strings.ToLower(strings.ReplaceAll(tagName, "-", ""))
		if normalized == "r18" || normalized == "r18g" {
			return true
		}
	}
	return false
}

type FollowLatestRequestPayload struct {
	UserID string  `json:"userID"`
	Page   *int    `json:"page"`
	Mode   *string `json:"mode"`
	Lang   *string `json:"lang"`
}

func postFollowLatestIllustsHandler(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	var payload FollowLatestRequestPayload
	if err := ctx.BodyParser(&payload); err != nil {
		log.Error().Err(err).Str("body", string(ctx.Body())).Msg("Handler: Cannot parse request body JSON for follow_latest")
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "闂備礁鎼崯鐗堟叏閻㈢鐤鹃柕澶嗘櫆閸庡秹鏌涢弴銊ユ珮闁搞倗鍋為幈銊╂偡閺夊簱鍋撴搴ｇ?JSON 闂備礁鎼粔鍫曞储瑜忓Σ?(Invalid request body JSON format)", nil)
	}
	userID := strings.TrimSpace(payload.UserID)
	if userID == "" {
		userID = pixivCtx.PixivUserID
	}
	defaultPage := 1
	defaultMode := "all"
	defaultLang := "zh"

	page := defaultPage
	if payload.Page != nil {
		if *payload.Page >= 1 {
			page = *payload.Page
		} else {
			log.Warn().Int("providedPage", *payload.Page).Msg("Handler: Provided page is invalid (< 1), using default")
		}
	}
	mode := defaultMode
	if payload.Mode != nil && *payload.Mode != "" {
		mode = *payload.Mode
	} else if payload.Mode != nil {
		log.Warn().Str("providedMode", *payload.Mode).Msg("Handler: Provided mode is empty, using default")
	}
	lang := defaultLang
	if payload.Lang != nil && *payload.Lang != "" {
		lang = *payload.Lang
	} else if payload.Lang != nil {
		log.Warn().Str("providedLang", *payload.Lang).Msg("Handler: Provided lang is empty, using default")
	}
	log.Info().Str("userID", userID).Int("page", page).Str("mode", mode).Str("lang", lang).Msg("Handler: Processing request for follow latest illusts")
	pixivData, err := fetchFollowLatestIllustsFromPixiv(page, mode, lang, userID, pixivCtx.Cookie)

	if err != nil {
		log.Error().Err(err).Str("userID", userID).Int("page", page).Str("mode", mode).Str("lang", lang).Msg("Handler: Error received from fetchFollowLatestIllusts")
		if errors.Is(err, ErrInternalSetupFailed) {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, "闂備礁鎲￠崝鏇㈠箠濮椻偓瀹曟洟骞橀鐓庣彉閻庡箍鍎遍幊搴綖閵堝鐓曢柨婵嗗暙婵偓濡炪倖姊瑰ú婊呮閺冨牜鏁嬮柍褜鍓熷顐ｇ節閸曨剙鐝?(Internal server setup error)", nil)
		} else if errors.Is(err, ErrPixivRequestFailed) {
			return sendCommonResponse(ctx, fiber.StatusServiceUnavailable, "闂備礁鎼崯鐗堟叏閻㈠灚鍏滈柤绋跨仛娴溿倝鏌ｉ幇顓熺稇濠㈣泛绉归弻?Pixiv API (Could not connect to Pixiv API)", nil)
		} else if errors.Is(err, ErrPixivBadStatus) {
			errMsg := fmt.Sprintf("Pixiv API 闂佽崵濮村ú顓㈠绩闁秵鍎戦柣妤€鐗嗙欢鐐哄级閸偄浜悮?(Pixiv API request failed): %v", err)
			var statusCode int
			if _, scanErr := fmt.Sscanf(err.Error(), "Pixiv API (follow_latest) 闂佸搫顦弲婊堝蓟閵娿儍娲冀椤撶喓鍙嗗┑鐐叉鐢晠宕甸弽顓熺厽婵☆垰鐏濋悡鎰版煃? %d", &statusCode); scanErr == nil {
				if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
					return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv authentication failed", nil)
				}
			}
			return sendCommonResponse(ctx, fiber.StatusBadGateway, errMsg, nil)
		} else if errors.Is(err, ErrPixivReadBodyFailed) {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, "闂佽崵濮村ú鈺咁敋瑜戦妵?Pixiv 闂備礁鎲＄换鍌滅矓鐎垫瓕濮抽柛娆忣槸缁剁偤寮堕崼顐函鐞?(Failed to read Pixiv response)", nil)
		} else if errors.Is(err, ErrPixivParseFailed) {
			return sendCommonResponse(ctx, fiber.StatusInternalServerError, "闂佽崵鍠愰悷杈╁緤妤ｅ啯鍊?Pixiv 闂備礁鎲＄换鍌滅矓鐎垫瓕濮抽柛娆忣槸缁剁偤寮堕崼顐函鐞?(Failed to parse Pixiv response)", nil)
		}
		return sendCommonResponse(ctx, fiber.StatusInternalServerError, "unknown following feed error", nil)

	}

	log.Info().Str("userID", userID).Int("page", page).Str("mode", mode).Msg("Handler: Successfully processed follow_latest request, sending response")
	return sendCommonResponse(ctx, fiber.StatusOK, "闂備胶鎳撻悺銊╁礉閺囩喐鍙忔繛鎴欏灪閸ゆ梻鈧懓瀚妯煎緤閸ф鐓曢煫鍥ㄧ閻濐亪鏌℃担鍝勪槐闁诡喕绮欐俊鎼佹晝閳ь剟鎮￠弴銏＄厽闁靛鍎遍顏呯箾閹惧磭鍩ｇ€殿噮鍓熼幃褔宕煎┑鍫偡闂?(Successfully retrieved latest illustrations from followed users)", map[string]interface{}{
		"images": pixivData})
}

func getImageRecommendations(ctx *fiber.Ctx) error {
	pidStr := ctx.Params("pid")
	if pidStr == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "缂傚倸鍊搁崐鎼佸箹椤愶附鍎?PID", nil)
	}
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	offset, err := strconv.Atoi(ctx.Query("offset", "0"))
	if err != nil || offset < 0 {
		offset = 0
	}
	if offset > 240 {
		offset = 240
	}

	limit, err := strconv.Atoi(ctx.Query("limit", "18"))
	if err != nil || limit <= 0 {
		limit = 18
	}
	if limit > 30 {
		limit = 30
	}

	userID := pixivCtx.PixivUserID

	fetchLimit := limit + offset
	if fetchLimit > 30 {
		fetchLimit = 30
	}

	payload, err := fetchIllustRecommendInit(pidStr, fetchLimit, "zh", userID, pixivCtx.Cookie)
	if err != nil {
		if isPixivAuthFailure(err) {
			return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie 闁诲海鎳撻幉陇銇愰崘顔嘉﹂柟杈剧畱閺嬩線鏌涢銈呮瀻闁诲繑顨婇弻鈩冨緞婵犲倹娈诲┑鈥冲⒔閸庛倗绮欐径濠庡悑闁割偅绻傞弸娆撴⒑閹稿海鈽夐柣顓濈窔椤㈡岸顢楅崟顐ゎ槯闂佸壊鍋嗛崰鎰棯椤栫偞鐓?cookie", nil)
		}
		return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("闂備礁鍚嬮崕鎶藉床閼艰翰浜归柛銉墯閸庡海绱掔€ｎ亞浠㈢憸鎵█閺岀喖骞侀幒鎴濐潊閻庤娲樿摫鐎垫澘瀚蹇涱敃閵? %v", err), nil)
	}

	body, _ := payload["body"].(map[string]interface{})
	illustsRaw, _ := body["illusts"].([]interface{})
	nextIDs := extractStringList(body["nextIds"])
	importIDs := make([]string, 0, len(illustsRaw))

	recommendations := make([]structs.RecommendationImage, 0, len(illustsRaw))
	seenPIDs := make(map[int]struct{}, len(illustsRaw))
	for _, item := range illustsRaw {
		illustMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(firstString(illustMap["id"]))
		if err != nil {
			continue
		}
		if _, exists := seenPIDs[pid]; exists {
			continue
		}
		seenPIDs[pid] = struct{}{}
		importIDs = append(importIDs, strconv.Itoa(pid))

		recommendations = append(recommendations, structs.RecommendationImage{
			PID:   pid,
			Title: firstString(illustMap["title"]),
			Author: structs.Author{
				Name:             firstString(illustMap["userName"]),
				UID:              firstString(illustMap["userId"]),
				AvatarURL:        firstString(illustMap["profileImageUrl"]),
				AvatarUpdatedAt:  0,
				AvatarNeedsFresh: false,
			},
			ThumbURL:      firstString(illustMap["url"]),
			BookmarkCount: firstInt(illustMap["bookmarkCount"]),
			IsBookmarked:  illustMap["bookmarkData"] != nil,
			PageCount:     firstInt(illustMap["pageCount"]),
			Width:         firstInt(illustMap["width"]),
			Height:        firstInt(illustMap["height"]),
			PublishedAt:   getPublishedAtFromPixivIllust(illustMap),
			Tags:          extractStringList(illustMap["tags"]),
			Type:          firstString(illustMap["type"]),
		})
	}

	triggerBackgroundIllustImportsWithCookie(importIDs, "recommendations", pixivCtx.Cookie)
	targetCount := offset + limit
	if len(recommendations) < targetCount && len(nextIDs) > 0 {
		neededCount := targetCount - len(recommendations)
		nextDetailIDs := takeStringIDs(nextIDs, neededCount)
		detailMaps, detailErr := fetchIllustDetailsManyFromPixiv(nextDetailIDs, "zh", userID, pixivCtx.Cookie)
		if detailErr != nil {
			log.Warn().Err(detailErr).Str("seed_pid", pidStr).Msg("Failed to hydrate recommendation nextIds")
		} else {
			for _, illustMap := range detailMaps {
				recommendation, ok := buildRecommendationImageFromIllustMap(illustMap)
				if !ok {
					continue
				}
				if _, exists := seenPIDs[recommendation.PID]; exists {
					continue
				}
				seenPIDs[recommendation.PID] = struct{}{}
				recommendations = append(recommendations, recommendation)
				importIDs = append(importIDs, strconv.Itoa(recommendation.PID))
				if len(recommendations) >= targetCount {
					break
				}
			}
			triggerBackgroundIllustImportsWithCookie(importIDs, "recommendation_next_ids", pixivCtx.Cookie)
		}
	}
	start := offset
	if start > len(recommendations) {
		start = len(recommendations)
	}
	end := start + limit
	if end > len(recommendations) {
		end = len(recommendations)
	}
	visibleRecommendations := recommendations[start:end]

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"images":   visibleRecommendations,
		"next_ids": nextIDs,
		"seed_pid": pidStr,
		"offset":   offset,
		"has_more": len(nextIDs) > 0 || end < len(recommendations),
	})
}

func getDiscoveryRecommendations(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	limit, err := strconv.Atoi(ctx.Query("limit", "30"))
	if err != nil || limit <= 0 {
		limit = 30
	}
	if limit > 60 {
		limit = 60
	}

	mode := strings.TrimSpace(ctx.Query("mode", "all"))
	if mode == "" {
		mode = "all"
	}
	seenPIDs := parseSeenPidSet(ctx.Query("seen"))
	filters := parseDiscoveryFilters(ctx)

	userID := pixivCtx.PixivUserID

	recommendations := make([]structs.RecommendationImage, 0, limit)
	importIDs := make([]string, 0, limit)
	importIDSet := make(map[string]struct{}, limit)
	addRecommendation := func(recommendation structs.RecommendationImage) bool {
		recommendation = enrichBookmarkRecommendationFromLocalImage(recommendation)
		if _, exists := seenPIDs[recommendation.PID]; exists {
			return false
		}
		if filters.IsBookmarked == nil && recommendation.IsBookmarked {
			seenPIDs[recommendation.PID] = struct{}{}
			return false
		}
		if !matchesDiscoveryFilters(recommendation, filters) {
			seenPIDs[recommendation.PID] = struct{}{}
			return false
		}
		seenPIDs[recommendation.PID] = struct{}{}
		recommendations = append(recommendations, recommendation)

		pidText := strconv.Itoa(recommendation.PID)
		if _, exists := importIDSet[pidText]; !exists {
			importIDSet[pidText] = struct{}{}
			importIDs = append(importIDs, pidText)
		}
		return true
	}

	const maxDiscoveryAttempts = 4
	for attempt := 0; attempt < maxDiscoveryAttempts && len(recommendations) < limit; attempt++ {
		touchRecommendations, touchErr := fetchTouchRecommenderRecommendations(mode, "zh", userID, pixivCtx.Cookie, limit-len(recommendations), seenPIDs)
		if touchErr == nil {
			addedThisAttempt := 0
			for _, recommendation := range touchRecommendations {
				if addRecommendation(recommendation) {
					addedThisAttempt++
				}
				if len(recommendations) >= limit {
					break
				}
			}
			if addedThisAttempt > 0 {
				continue
			}
			log.Warn().Msg("Touch recommender returned no new matching images, falling back to web discovery")
		} else {
			log.Warn().Err(touchErr).Msg("Touch recommender failed, falling back to web discovery")
		}

		fetchLimit := limit
		if len(seenPIDs) > 0 {
			fetchLimit = 60
		}

		payload, err := fetchDiscoveryArtworksFromPixiv(fetchLimit, mode, "zh", userID, pixivCtx.Cookie)
		if err != nil {
			if isPixivAuthFailure(err) {
				return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie invalid or permission denied", nil)
			}
			return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("failed to fetch Pixiv discovery: %v", err), nil)
		}

		body, _ := payload["body"].(map[string]interface{})
		illustsRaw := extractDiscoveryIllusts(body)
		for _, item := range illustsRaw {
			illustMap, ok := item.(map[string]interface{})
			if !ok {
				continue
			}

			recommendation, ok := buildRecommendationImageFromIllustMap(illustMap)
			if !ok {
				continue
			}
			addRecommendation(recommendation)
			if len(recommendations) >= limit {
				break
			}
		}
	}

	triggerBackgroundIllustImportsWithCookie(importIDs, "discovery", pixivCtx.Cookie)

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"images":   recommendations,
		"mode":     mode,
		"limit":    limit,
		"has_more": true,
	})
}

func parseSeenPidSet(raw string) map[int]struct{} {
	seen := make(map[int]struct{})
	for _, part := range strings.Split(raw, ",") {
		pid, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || pid <= 0 {
			continue
		}
		seen[pid] = struct{}{}
	}
	return seen
}

type discoveryFilters struct {
	Tags             []string
	ExcludedTags     []string
	AuthorName       string
	AuthorUID        string
	PID              *int
	MinBookmarkCount *int
	MaxBookmarkCount *int
	IsBookmarked     *bool
	PublishedAfter   *int64
	PublishedBefore  *int64
}

func parseDiscoveryFilters(ctx *fiber.Ctx) discoveryFilters {
	return discoveryFilters{
		Tags:             parseCSVQuery(ctx.Query("tags")),
		ExcludedTags:     parseCSVQuery(ctx.Query("excluded_tags")),
		AuthorName:       strings.TrimSpace(ctx.Query("author")),
		AuthorUID:        strings.TrimSpace(ctx.Query("author_uid")),
		PID:              parseOptionalIntQuery(ctx.Query("pid")),
		MinBookmarkCount: parseOptionalIntQuery(ctx.Query("min_bookmark_count")),
		MaxBookmarkCount: parseOptionalIntQuery(ctx.Query("max_bookmark_count")),
		IsBookmarked:     parseOptionalBoolQuery(ctx.Query("is_bookmarked")),
		PublishedAfter:   parseOptionalInt64Query(ctx.Query("published_after")),
		PublishedBefore:  parseOptionalInt64Query(ctx.Query("published_before")),
	}
}

func parseCSVQuery(raw string) []string {
	parts := strings.Split(raw, ",")
	values := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		value := strings.TrimSpace(part)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		values = append(values, value)
	}
	return values
}

func parseOptionalIntQuery(raw string) *int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	return &value
}

func parseOptionalInt64Query(raw string) *int64 {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return nil
	}
	return &value
}

func parseOptionalBoolQuery(raw string) *bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes":
		value := true
		return &value
	case "false", "0", "no":
		value := false
		return &value
	default:
		return nil
	}
}

func matchesDiscoveryFilters(image structs.RecommendationImage, filters discoveryFilters) bool {
	if filters.PID != nil && image.PID != *filters.PID {
		return false
	}
	if filters.AuthorUID != "" && image.Author.UID != filters.AuthorUID {
		return false
	}
	if filters.AuthorName != "" && !strings.Contains(strings.ToLower(image.Author.Name), strings.ToLower(filters.AuthorName)) {
		return false
	}
	if filters.MinBookmarkCount != nil && image.BookmarkCount < *filters.MinBookmarkCount {
		return false
	}
	if filters.MaxBookmarkCount != nil && image.BookmarkCount > *filters.MaxBookmarkCount {
		return false
	}
	if filters.IsBookmarked != nil && image.IsBookmarked != *filters.IsBookmarked {
		return false
	}
	if filters.PublishedAfter != nil && image.PublishedAt > 0 && image.PublishedAt < *filters.PublishedAfter {
		return false
	}
	if filters.PublishedBefore != nil && image.PublishedAt > 0 && image.PublishedAt > *filters.PublishedBefore {
		return false
	}
	if !containsAllTags(image.Tags, filters.Tags) {
		return false
	}
	if containsAnyTag(image.Tags, filters.ExcludedTags) {
		return false
	}
	return true
}

func containsAllTags(haystack []string, needles []string) bool {
	if len(needles) == 0 {
		return true
	}
	normalized := normalizeTagSet(haystack)
	for _, needle := range needles {
		if _, exists := normalized[strings.ToLower(strings.TrimSpace(needle))]; !exists {
			return false
		}
	}
	return true
}

func containsAnyTag(haystack []string, needles []string) bool {
	if len(needles) == 0 {
		return false
	}
	normalized := normalizeTagSet(haystack)
	for _, needle := range needles {
		if _, exists := normalized[strings.ToLower(strings.TrimSpace(needle))]; exists {
			return true
		}
	}
	return false
}

func normalizeTagSet(tags []string) map[string]struct{} {
	normalized := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag != "" {
			normalized[tag] = struct{}{}
		}
	}
	return normalized
}

func buildRecommendationImageFromIllustMap(illustMap map[string]interface{}) (structs.RecommendationImage, bool) {
	pid, err := strconv.Atoi(firstString(
		illustMap["id"],
		illustMap["illustId"],
		illustMap["illust_id"],
	))
	if err != nil || pid <= 0 {
		return structs.RecommendationImage{}, false
	}
	imageURLs, _ := illustMap["image_urls"].(map[string]interface{})
	urls, _ := illustMap["urls"].(map[string]interface{})
	authorDetails, _ := illustMap["author_details"].(map[string]interface{})
	bookmarkCount := firstInt(
		illustMap["bookmarkCount"],
		illustMap["bookmark_count"],
		illustMap["bookmark_cnt"],
		illustMap["bookmarks"],
		illustMap["rating_count"],
		illustMap["total_bookmarks"],
		illustMap["total_bookmark"],
		illustMap["total_bookmark_count"],
	)
	if bookmarkCount <= 0 {
		bookmarkCount = firstNestedIntByKeys(
			illustMap,
			"bookmarkCount",
			"bookmark_count",
			"bookmark_cnt",
			"bookmarks",
			"rating_count",
			"total_bookmarks",
			"total_bookmark",
			"total_bookmark_count",
		)
	}

	return structs.RecommendationImage{
		PID:   pid,
		Title: firstString(illustMap["title"], illustMap["illustTitle"], illustMap["illust_title"]),
		Author: structs.Author{
			Name:             firstString(illustMap["userName"], illustMap["user_name"], authorDetails["user_name"], authorDetails["name"]),
			UID:              firstString(illustMap["userId"], illustMap["user_id"], authorDetails["user_id"]),
			AvatarURL:        firstString(illustMap["profileImageUrl"], illustMap["profile_img"], illustMap["user_profile_img"], authorDetails["profile_img"], authorDetails["image"]),
			AvatarUpdatedAt:  0,
			AvatarNeedsFresh: false,
		},
		ThumbURL: firstString(
			illustMap["url"],
			illustMap["thumbUrl"],
			illustMap["thumb_url"],
			illustMap["url_s"],
			illustMap["url_ss"],
			illustMap["url_sm"],
			illustMap["url_w"],
			illustMap["url_big"],
			imageURLs["small"],
			imageURLs["medium"],
			urls["small"],
			urls["thumb"],
		),
		BookmarkCount: bookmarkCount,
		IsBookmarked:  illustMap["bookmarkData"] != nil || firstString(illustMap["bookmark_id"]) != "",
		PageCount:     firstInt(illustMap["pageCount"], illustMap["page_count"], illustMap["illust_page_count"]),
		Width:         firstInt(illustMap["width"]),
		Height:        firstInt(illustMap["height"]),
		PublishedAt:   firstInt64(illustMap["illust_upload_timestamp"], illustMap["upload_timestamp"], getPublishedAtFromPixivIllust(illustMap)),
		Tags:          extractStringList(illustMap["tags"]),
		Type:          firstString(illustMap["type"], illustMap["illust_type"]),
	}, true
}

func firstNestedIntByKeys(value interface{}, keys ...string) int {
	keySet := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		keySet[strings.ToLower(key)] = struct{}{}
	}

	var walk func(interface{}) int
	walk = func(current interface{}) int {
		switch typed := current.(type) {
		case map[string]interface{}:
			for key, item := range typed {
				if _, ok := keySet[strings.ToLower(key)]; ok {
					if parsed := firstInt(item); parsed > 0 {
						return parsed
					}
				}
			}
			for _, item := range typed {
				if parsed := walk(item); parsed > 0 {
					return parsed
				}
			}
		case []interface{}:
			for _, item := range typed {
				if parsed := walk(item); parsed > 0 {
					return parsed
				}
			}
		}
		return 0
	}

	return walk(value)
}

func takeStringIDs(ids []string, count int) []string {
	if count <= 0 || len(ids) == 0 {
		return nil
	}
	if count > len(ids) {
		count = len(ids)
	}
	result := make([]string, 0, count)
	seen := make(map[string]struct{}, count)
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
		if len(result) >= count {
			break
		}
	}
	return result
}

func fetchTouchRecommenderRecommendations(mode string, lang string, userID string, pixivCookie string, limit int, seenPIDs map[int]struct{}) ([]structs.RecommendationImage, error) {
	payload, err := fetchTouchRecommenderIllustFromPixiv(mode, lang, userID, pixivCookie)
	if err != nil {
		return nil, err
	}
	body := payload["body"]

	detailMaps := extractIllustMapsFromValue(body)
	if len(detailMaps) == 0 {
		ids := extractIllustIDsFromValue(body)
		ids = filterSeenStringIDs(ids, seenPIDs)
		if limit > 0 && len(ids) > limit {
			ids = ids[:limit]
		}
		detailMaps, err = fetchIllustDetailsManyFromPixiv(ids, lang, userID, pixivCookie)
		if err != nil {
			return nil, err
		}
	}

	recommendations := make([]structs.RecommendationImage, 0, len(detailMaps))
	for _, illustMap := range detailMaps {
		recommendation, ok := buildRecommendationImageFromIllustMap(illustMap)
		if !ok {
			continue
		}
		if _, exists := seenPIDs[recommendation.PID]; exists {
			continue
		}
		recommendations = append(recommendations, recommendation)
		if limit > 0 && len(recommendations) >= limit {
			break
		}
	}
	return recommendations, nil
}

func getDailyRankingHandler(ctx *fiber.Ctx) error {
	page, err := strconv.Atoi(ctx.Query("page", "1"))
	if err != nil || page <= 0 {
		page = 1
	}
	mode := normalizeRankingMode(ctx.Query("mode", "daily"))
	date := normalizeRankingDate(ctx.Query("date"))

	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	userID := pixivCtx.PixivUserID
	rankingImages, dateLabel, err := fetchDailyRankingFromPixiv(page, mode, date, userID, pixivCtx.Cookie)
	if err != nil {
		if isPixivAuthFailure(err) {
			return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie 闁诲海鎳撻幉陇銇愰崘顔嘉﹂柟杈剧畱閺嬩線鏌涢銈呮瀻闁诲繑顨婇弻鈩冨緞婵犲倹娈诲┑鈥冲⒔閸庛倗绮欐径濠庡悑闁割偅绻傞弸娆撴⒑閹稿海鈽夐柣顓濈窔椤㈡岸顢楅崟顐ゎ槯闂佸壊鍋嗛崰鎰棯椤栫偞鐓?cookie", nil)
		}
		return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("闂備礁鍚嬮崕鎶藉床閼艰翰浜?Pixiv 闂備礁鎼崯銊╁磿閺屻儮鈧梹鎷呴悷鎵獮闁哄鐗滈崑澶庮杺: %v", err), nil)
	}

	importIDs := make([]string, 0, len(rankingImages))
	for _, image := range rankingImages {
		importIDs = append(importIDs, strconv.Itoa(image.PID))
	}
	triggerBackgroundIllustImportsWithCookie(importIDs, "daily_ranking", pixivCtx.Cookie)

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"page":       page,
		"mode":       mode,
		"date":       date,
		"date_label": dateLabel,
		"images":     rankingImages,
	})
}

func normalizeRankingMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	allowed := map[string]bool{
		"daily":      true,
		"weekly":     true,
		"monthly":    true,
		"rookie":     true,
		"original":   true,
		"male":       true,
		"female":     true,
		"daily_r18":  true,
		"weekly_r18": true,
		"male_r18":   true,
		"female_r18": true,
		"r18g":       true,
	}
	if allowed[mode] {
		return mode
	}
	return "daily"
}

func normalizeRankingDate(date string) string {
	date = strings.TrimSpace(date)
	if len(date) != 8 {
		return ""
	}
	if _, err := time.Parse("20060102", date); err != nil {
		return ""
	}
	return date
}

func fetchDailyRankingFromPixiv(page int, mode string, date string, userID string, pixivCookie string) ([]structs.DailyRankingImage, string, error) {
	baseURL := "https://www.pixiv.net/ranking.php"
	params := url.Values{}
	params.Add("mode", mode)
	params.Add("content", "illust")
	params.Add("format", "json")
	params.Add("p", strconv.Itoa(page))
	if date != "" {
		params.Add("date", date)
	}
	fullURL := baseURL + "?" + params.Encode()

	transport := &http.Transport{}
	if defaultPixivProxy != "" {
		proxyURL, err := url.Parse(defaultPixivProxy)
		if err != nil {
			return nil, "", fmt.Errorf("%w: parse daily ranking proxy: %w", ErrInternalSetupFailed, err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("%w: create daily ranking request: %w", ErrInternalSetupFailed, err)
	}
	if err = setPixivHeadersWithCookie(req, pixivCookie, userID); err != nil {
		return nil, "", fmt.Errorf("%w: set daily ranking headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/ranking.php?mode="+url.QueryEscape(mode))
	req.Header.Set("x-user-id", userID)

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("%w: daily ranking request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, "", fmt.Errorf("%w: failed to read daily ranking response: %w", ErrPixivReadBodyFailed, readErr)
	}

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, "", fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, "", fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, resp.StatusCode, string(bodyBytes))
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, "", fmt.Errorf("%w: failed to parse daily ranking response: %w", ErrPixivParseFailed, err)
	}

	contents, _ := payload["contents"].([]interface{})
	dateLabel := firstString(payload["date"])
	images := make([]structs.DailyRankingImage, 0, len(contents))

	for _, item := range contents {
		entry, ok := item.(map[string]interface{})
		if !ok {
			continue
		}

		pid := firstInt(entry["illust_id"], entry["illustId"], entry["id"])
		if pid <= 0 {
			continue
		}

		images = append(images, structs.DailyRankingImage{
			PID:   pid,
			Title: firstString(entry["title"]),
			Author: structs.Author{
				Name:      firstString(entry["user_name"]),
				UID:       firstString(entry["user_id"]),
				AvatarURL: firstString(entry["profile_img"]),
			},
			ThumbURL:      firstString(entry["url"]),
			BookmarkCount: firstInt(entry["rating_count"]),
			PageCount:     firstInt(entry["illust_page_count"]),
			Width:         firstInt(entry["width"]),
			Height:        firstInt(entry["height"]),
			PublishedAt:   firstInt64(entry["illust_upload_timestamp"]),
			Tags:          extractStringList(entry["tags"]),
			Type:          firstString(entry["illust_type"]),
			Rank:          firstInt(entry["rank"]),
			PreviousRank:  firstInt(entry["yes_rank"]),
			ViewCount:     firstInt(entry["view_count"]),
			DateLabel:     firstString(entry["date"]),
		})
	}

	if dateLabel == "" && len(images) > 0 {
		dateLabel = images[0].DateLabel
	}
	return images, dateLabel, nil
}

func fetchIllustRecommendInit(illustID string, limit int, lang string, userID string, pixivCookie string) (map[string]interface{}, error) {
	baseURL := fmt.Sprintf("https://www.pixiv.net/ajax/illust/%s/recommend/init", illustID)
	params := url.Values{}
	params.Add("limit", strconv.Itoa(limit))
	params.Add("lang", lang)
	fullURL := baseURL + "?" + params.Encode()

	log.Debug().Str("url", fullURL).Str("illustID", illustID).Int("limit", limit).Str("lang", lang).Str("userID", userID).Msg("fetchIllustRecommendInit: Preparing request")
	proxyURL, _ := url.Parse("http://127.0.0.1:7890")
	transport := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest("GET", fullURL, nil)
	if err != nil {
		log.Error().Err(err).Str("url", fullURL).Msg("fetchIllustRecommendInit: Failed to create request object")
		return nil, fmt.Errorf("%w: creating request: %w", ErrInternalSetupFailed, err)
	}
	err = setPixivHeadersWithCookie(req, pixivCookie, userID)
	if err != nil {
		log.Error().Err(err).Msg("fetchIllustRecommendInit: Failed to set common headers")
		return nil, fmt.Errorf("%w: setting common headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", fmt.Sprintf("https://www.pixiv.net/artworks/%s", illustID))
	req.Header.Set("x-user-id", userID)

	res, err := client.Do(req)
	if err != nil {
		log.Error().Err(err).Str("url", fullURL).Str("illustID", illustID).Str("userID", userID).Msg("fetchIllustRecommendInit: Failed to execute request to Pixiv")
		return nil, fmt.Errorf("%w: executing request: %w", ErrPixivRequestFailed, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(res.Body)
		log.Error().Int("status", res.StatusCode).Str("body", string(bodyBytes)).Str("url", fullURL).Str("illustID", illustID).Msg("fetchIllustRecommendInit: Pixiv returned non-OK status")
		return nil, fmt.Errorf("%w: status code %d", ErrPixivBadStatus, res.StatusCode)
	}

	bodyBytes, err := io.ReadAll(res.Body)
	if err != nil {
		log.Error().Err(err).Str("url", fullURL).Str("illustID", illustID).Msg("fetchIllustRecommendInit: Failed to read response body")
		return nil, fmt.Errorf("%w: reading body: %w", ErrPixivReadBodyFailed, err)
	}

	var pixivData map[string]interface{}
	err = jsoniter.Unmarshal(bodyBytes, &pixivData)
	if err != nil {
		log.Error().Err(err).Str("body", string(bodyBytes)).Str("url", fullURL).Msg("fetchIllustRecommendInit: Failed to parse JSON")
		return nil, fmt.Errorf("%w: unmarshaling json: %w", ErrPixivParseFailed, err)
	}

	log.Debug().Str("illustID", illustID).Int("limit", limit).Str("userID", userID).Msg("fetchIllustRecommendInit: Successfully fetched and parsed data")
	return pixivData, nil
}

func fetchTouchRecommenderIllustFromPixiv(mode string, lang string, userID string, pixivCookie ...string) (map[string]interface{}, error) {
	baseURL := "https://www.pixiv.net/touch/ajax/recommender/illust"
	params := url.Values{}
	params.Add("mode", mode)
	params.Add("lang", lang)
	fullURL := baseURL + "?" + params.Encode()

	transport := &http.Transport{}
	if defaultPixivProxy != "" {
		proxyURL, err := url.Parse(defaultPixivProxy)
		if err != nil {
			return nil, fmt.Errorf("%w: parse touch recommender proxy: %w", ErrInternalSetupFailed, err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create touch recommender request: %w", ErrInternalSetupFailed, err)
	}
	if len(pixivCookie) > 0 {
		if err = setPixivHeadersWithCookie(req, pixivCookie[0], userID); err != nil {
			return nil, fmt.Errorf("%w: set touch recommender headers: %w", ErrInternalSetupFailed, err)
		}
	} else if err = setPixivHeadersWithCookie(req, "", userID); err != nil {
		return nil, fmt.Errorf("%w: set touch recommender headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/discovery")
	req.Header.Set("x-user-id", userID)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: touch recommender request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("%w: failed to read touch recommender response: %w", ErrPixivReadBodyFailed, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, resp.StatusCode, string(bodyBytes))
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("%w: failed to parse touch recommender response: %w", ErrPixivParseFailed, err)
	}
	return payload, nil
}

func fetchIllustDetailsManyFromPixiv(illustIDs []string, lang string, userID string, pixivCookie ...string) ([]map[string]interface{}, error) {
	illustIDs = takeStringIDs(illustIDs, 60)
	if len(illustIDs) == 0 {
		return nil, nil
	}

	baseURL := "https://www.pixiv.net/touch/ajax/illust/details/many"
	params := url.Values{}
	for _, id := range illustIDs {
		params.Add("illust_ids[]", id)
	}
	params.Add("lang", lang)
	fullURL := baseURL + "?" + params.Encode()

	transport := &http.Transport{}
	if defaultPixivProxy != "" {
		proxyURL, err := url.Parse(defaultPixivProxy)
		if err != nil {
			return nil, fmt.Errorf("%w: parse details/many proxy: %w", ErrInternalSetupFailed, err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create details/many request: %w", ErrInternalSetupFailed, err)
	}
	if len(pixivCookie) > 0 {
		if err = setPixivHeadersWithCookie(req, pixivCookie[0], userID); err != nil {
			return nil, fmt.Errorf("%w: set details/many headers: %w", ErrInternalSetupFailed, err)
		}
	} else if err = setPixivHeadersWithCookie(req, "", userID); err != nil {
		return nil, fmt.Errorf("%w: set details/many headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/discovery")
	req.Header.Set("x-user-id", userID)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: details/many request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("%w: failed to read details/many response: %w", ErrPixivReadBodyFailed, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, resp.StatusCode, string(bodyBytes))
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("%w: failed to parse details/many response: %w", ErrPixivParseFailed, err)
	}
	return extractIllustMapsFromValue(payload["body"]), nil
}

func fetchDiscoveryArtworksFromPixiv(limit int, mode string, lang string, userID string, pixivCookie ...string) (map[string]interface{}, error) {
	baseURL := "https://www.pixiv.net/ajax/discovery/artworks"
	params := url.Values{}
	params.Add("mode", mode)
	params.Add("limit", strconv.Itoa(limit))
	params.Add("lang", lang)
	fullURL := baseURL + "?" + params.Encode()

	transport := &http.Transport{}
	if defaultPixivProxy != "" {
		proxyURL, err := url.Parse(defaultPixivProxy)
		if err != nil {
			return nil, fmt.Errorf("%w: parse discovery proxy: %w", ErrInternalSetupFailed, err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}
	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: create discovery request: %w", ErrInternalSetupFailed, err)
	}
	if len(pixivCookie) > 0 {
		if err = setPixivHeadersWithCookie(req, pixivCookie[0], userID); err != nil {
			return nil, fmt.Errorf("%w: set discovery headers: %w", ErrInternalSetupFailed, err)
		}
	} else if err = setPixivHeadersWithCookie(req, "", userID); err != nil {
		return nil, fmt.Errorf("%w: set discovery headers: %w", ErrInternalSetupFailed, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://www.pixiv.net/discovery")
	req.Header.Set("x-user-id", userID)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: discovery request failed: %w", ErrPixivRequestFailed, err)
	}
	defer resp.Body.Close()

	bodyBytes, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("%w: failed to read discovery response: %w", ErrPixivReadBodyFailed, readErr)
	}

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivBadStatus, resp.StatusCode, string(bodyBytes))
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("%w: failed to parse discovery response: %w", ErrPixivParseFailed, err)
	}
	return payload, nil
}

func extractDiscoveryIllusts(body map[string]interface{}) []interface{} {
	if body == nil {
		return nil
	}
	if thumbnails, ok := body["thumbnails"].(map[string]interface{}); ok {
		if illusts, ok := thumbnails["illust"].([]interface{}); ok {
			return illusts
		}
		if illusts, ok := thumbnails["illusts"].([]interface{}); ok {
			return illusts
		}
	}
	if illusts, ok := body["illusts"].([]interface{}); ok {
		return illusts
	}
	if illusts, ok := body["illust"].([]interface{}); ok {
		return illusts
	}
	if works, ok := body["works"].([]interface{}); ok {
		return works
	}
	return nil
}

func filterSeenStringIDs(ids []string, seenPIDs map[int]struct{}) []string {
	if len(ids) == 0 {
		return nil
	}
	filtered := make([]string, 0, len(ids))
	seenText := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		pid, err := strconv.Atoi(id)
		if err != nil || pid <= 0 {
			continue
		}
		if _, exists := seenPIDs[pid]; exists {
			continue
		}
		if _, exists := seenText[id]; exists {
			continue
		}
		seenText[id] = struct{}{}
		filtered = append(filtered, id)
	}
	return filtered
}

func extractIllustIDsFromValue(value interface{}) []string {
	var ids []string
	var walk func(interface{})
	walk = func(current interface{}) {
		switch typed := current.(type) {
		case []interface{}:
			for _, item := range typed {
				walk(item)
			}
		case map[string]interface{}:
			for key, item := range typed {
				lowerKey := strings.ToLower(key)
				if strings.Contains(lowerKey, "illust") || lowerKey == "ids" || lowerKey == "id" {
					switch idValue := item.(type) {
					case string:
						if _, err := strconv.Atoi(idValue); err == nil {
							ids = append(ids, idValue)
						}
					case float64:
						if idValue > 0 {
							ids = append(ids, strconv.Itoa(int(idValue)))
						}
					case []interface{}:
						for _, nested := range idValue {
							if str := firstString(nested); str != "" {
								if _, err := strconv.Atoi(str); err == nil {
									ids = append(ids, str)
								}
							}
						}
					default:
						walk(item)
					}
					continue
				}
				walk(item)
			}
		}
	}
	walk(value)
	return takeStringIDs(ids, len(ids))
}

func extractIllustMapsFromValue(value interface{}) []map[string]interface{} {
	var items []map[string]interface{}
	var walk func(interface{})
	walk = func(current interface{}) {
		switch typed := current.(type) {
		case []interface{}:
			for _, item := range typed {
				walk(item)
			}
		case map[string]interface{}:
			if looksLikeIllustMap(typed) {
				items = append(items, typed)
				return
			}
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(value)
	return items
}

func looksLikeIllustMap(value map[string]interface{}) bool {
	if firstString(value["id"], value["illustId"], value["illust_id"]) == "" {
		return false
	}
	return firstString(value["title"], value["illustTitle"], value["illust_title"]) != "" ||
		firstString(value["url"], value["thumbUrl"], value["thumb_url"], value["url_s"]) != ""
}

func extractStringList(value interface{}) []string {
	items, ok := value.([]interface{})
	if !ok {
		return nil
	}

	result := make([]string, 0, len(items))
	for _, item := range items {
		switch typed := item.(type) {
		case string:
			if typed != "" {
				result = append(result, typed)
			}
		case map[string]interface{}:
			if str := firstString(typed["tag"], typed["name"]); str != "" {
				result = append(result, str)
			}
		}
	}
	return result
}
