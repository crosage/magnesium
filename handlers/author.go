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

const (
	authorImportDelay = 280 * time.Millisecond
)

var authorSyncGuards sync.Map

type RefreshAuthorAvatarsRequest struct {
	UIDs  []string `json:"uids"`
	Force bool     `json:"force"`
}

func refreshAuthorAvatars(ctx *fiber.Ctx) error {
	pixivCtx, pixivErr := requireRequestPixivContext(ctx)
	if pixivErr != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	var req RefreshAuthorAvatarsRequest
	if err := ctx.BodyParser(&req); err != nil {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "cannot parse request body", nil)
	}

	seen := make(map[string]struct{})
	updatedAuthors := make([]structs.Author, 0, len(req.UIDs))

	for _, uid := range req.UIDs {
		if uid == "" {
			continue
		}
		if _, exists := seen[uid]; exists {
			continue
		}
		seen[uid] = struct{}{}

		author, err := database.GetAuthorByUIDCurrent(uid)
		if err != nil {
			log.Warn().Err(err).Str("uid", uid).Msg("Failed to load author before refreshing avatar")
			continue
		}

		if !req.Force && !author.AvatarNeedsFresh && author.AvatarURL != "" {
			updatedAuthors = append(updatedAuthors, author)
			continue
		}

		avatarURL, err := fetchPixivUserAvatarFromPixivWithCookie(uid, defaultPixivProxy, pixivCtx.Cookie)
		if err != nil {
			if isPixivAuthFailure(err) {
				log.Warn().Err(err).Str("uid", uid).Msg("Pixiv authentication failed while refreshing author avatars")
				return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie 瀹告彃銇戦弫鍫熷灗閺夊啴妾烘稉宥堝喕閿涘矁顕崗鍫熸纯閺?cookie", map[string]interface{}{
					"authors": updatedAuthors,
					"total":   len(updatedAuthors),
				})
			}
			log.Warn().Err(err).Str("uid", uid).Msg("Failed to refresh author avatar")
			continue
		}
		if avatarURL == "" {
			continue
		}

		now := time.Now().Unix()
		if err = database.UpdateAuthorAvatarByUIDCurrent(uid, avatarURL, now); err != nil {
			log.Warn().Err(err).Str("uid", uid).Msg("Failed to save refreshed author avatar")
			continue
		}

		author.AvatarURL = avatarURL
		author.AvatarUpdatedAt = now
		author.AvatarNeedsFresh = false
		updatedAuthors = append(updatedAuthors, author)
	}

	return sendCommonResponse(ctx, 200, "success", map[string]interface{}{
		"authors": updatedAuthors,
		"total":   len(updatedAuthors),
	})
}

func getAuthorProfile(ctx *fiber.Ctx) error {
	pixivCtx, err := requireRequestPixivContext(ctx)
	if err != nil {
		return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv session unavailable", nil)
	}

	uid := ctx.Params("uid")
	if uid == "" {
		return sendCommonResponse(ctx, fiber.StatusBadRequest, "missing author uid", nil)
	}

	author, profile, recentIDs, recentWorks, syncSummary, err := buildAuthorProfile(uid, pixivCtx.Cookie)
	if err != nil {
		log.Error().Err(err).Str("uid", uid).Msg("Failed to build author profile")
		if strings.Contains(strings.ToLower(err.Error()), "cookie invalid or expired") {
			return sendCommonResponse(ctx, fiber.StatusUnauthorized, "Pixiv cookie is invalid or expired", nil)
		}
		return sendCommonResponse(ctx, fiber.StatusBadGateway, fmt.Sprintf("failed to build author profile: %v", err), nil)
	}

	return sendCommonResponse(ctx, fiber.StatusOK, "success", map[string]interface{}{
		"author":              author,
		"profile":             profile,
		"pixiv_recent_ids":    recentIDs,
		"pixiv_preview_count": len(recentIDs),
		"recent_works":        recentWorks,
		"sync_summary":        syncSummary,
	})
}

func buildAuthorProfile(uid string, pixivCookie string) (structs.Author, structs.AuthorProfileDetails, []string, []structs.FollowedAuthorWorkPreview, structs.AuthorSyncSummary, error) {
	author, authorErr := database.GetAuthorByUIDCurrent(uid)

	userBody, profileAllBody, userErr, profileAllErr := fetchAuthorProfileBodies(uid, pixivCookie)

	if authorErr != nil && userErr != nil {
		if isPixivAuthFailure(userErr) {
			return structs.Author{}, structs.AuthorProfileDetails{}, nil, nil, structs.AuthorSyncSummary{}, fmt.Errorf("pixiv cookie invalid or expired")
		}
		return structs.Author{}, structs.AuthorProfileDetails{}, nil, nil, structs.AuthorSyncSummary{}, fmt.Errorf("local author lookup failed: %v; pixiv lookup failed: %w", authorErr, userErr)
	}

	if userErr == nil {
		author = upsertAuthorFromPixiv(uid, userBody, author)
	}
	if author.UID == "" {
		author.UID = uid
	}

	profile := extractAuthorProfileDetails(userBody, profileAllBody)
	recentIDs := mergePixivWorkIDs(profileAllBody)
	recentWorks := buildAuthorRecentWorks(recentIDs, 12)
	syncSummary := previewAuthorSyncSummary(recentIDs)
	if syncSummary.Queued > 0 {
		syncSummary.InProgress = triggerAuthorProfileSync(uid, recentIDs, pixivCookie)
	} else {
		syncSummary.InProgress = isAuthorProfileSyncRunning(uid)
	}

	refreshedAuthor, err := database.GetAuthorByUIDCurrent(uid)
	if err == nil {
		author = refreshedAuthor
	}

	if profileAllErr != nil {
		if isPixivAuthFailure(profileAllErr) {
			log.Warn().Err(profileAllErr).Str("uid", uid).Msg("Pixiv authentication failed while loading profile/all")
		} else {
			log.Warn().Err(profileAllErr).Str("uid", uid).Msg("Failed to load profile/all from Pixiv")
		}
	}

	return author, profile, recentIDs, recentWorks, syncSummary, nil
}

func buildAuthorRecentWorks(workIDs []string, maxItems int) []structs.FollowedAuthorWorkPreview {
	if len(workIDs) == 0 || maxItems == 0 {
		return nil
	}

	limit := len(workIDs)
	if maxItems > 0 && limit > maxItems {
		limit = maxItems
	}

	previews := make([]structs.FollowedAuthorWorkPreview, 0, limit)
	for _, pid := range workIDs {
		if len(previews) >= limit {
			break
		}

		pidInt, err := strconv.Atoi(pid)
		if err != nil {
			continue
		}

		image, err := database.GetImageByIdCurrent(pidInt)
		if err != nil {
			continue
		}

		thumbURL := firstString(
			image.URLs.Regular,
			image.URLs.Small,
			image.URLs.Thumb,
			image.URLs.Mini,
		)
		if thumbURL == "" {
			continue
		}

		previews = append(previews, structs.FollowedAuthorWorkPreview{
			PID:           image.PID,
			Title:         image.Name,
			ThumbURL:      thumbURL,
			BookmarkCount: image.BookmarkCount,
			PublishedAt:   image.PublishedAt,
			Width:         0,
			Height:        0,
		})
	}

	return previews
}

func fetchAuthorProfileBodies(uid string, pixivCookie string) (map[string]interface{}, map[string]interface{}, error, error) {
	var (
		userBody       map[string]interface{}
		profileAllBody map[string]interface{}
		userErr        error
		profileAllErr  error
		wg             sync.WaitGroup
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		userBody, userErr = fetchPixivUserDetailFromPixiv(uid, defaultPixivProxy, pixivCookie)
	}()
	go func() {
		defer wg.Done()
		profileAllBody, profileAllErr = fetchPixivUserProfileAllFromPixiv(uid, defaultPixivProxy, pixivCookie)
	}()
	wg.Wait()

	return userBody, profileAllBody, userErr, profileAllErr
}

func previewAuthorSyncSummary(workIDs []string) structs.AuthorSyncSummary {
	summary := structs.AuthorSyncSummary{
		Checked: len(workIDs),
	}

	for _, pid := range workIDs {
		pidInt, err := strconv.Atoi(pid)
		if err != nil {
			summary.Failed++
			continue
		}

		exists, err := database.CheckPidExistsCurrent(pidInt)
		if err != nil {
			summary.Failed++
			log.Warn().Err(err).Str("pid", pid).Msg("Failed to check image existence while preparing author sync preview")
			continue
		}
		if exists {
			summary.Existing++
		} else {
			summary.Queued++
		}
	}

	return summary
}

func triggerAuthorProfileSync(uid string, workIDs []string, pixivCookie string) bool {
	if len(workIDs) == 0 {
		return false
	}

	stateAny, _ := authorSyncGuards.LoadOrStore(uid, &atomicBool{})
	state := stateAny.(*atomicBool)
	if !state.CompareAndSwap(false, true) {
		return true
	}

	workIDsCopy := append([]string(nil), workIDs...)
	go func() {
		finishTask := beginAuthorProfileSyncTask()
		defer finishTask()
		defer state.Store(false)

		summary := syncAuthorWorksIntoDB(workIDsCopy, pixivCookie)
		if summary.Failed > 0 {
			recordRecentFailure()
		}
		log.Info().
			Str("uid", uid).
			Int("checked", summary.Checked).
			Int("existing", summary.Existing).
			Int("queued", summary.Queued).
			Int("imported", summary.Imported).
			Int("failed", summary.Failed).
			Msg("Completed background author sync")
	}()

	return true
}

func isAuthorProfileSyncRunning(uid string) bool {
	stateAny, ok := authorSyncGuards.Load(uid)
	if !ok {
		return false
	}
	return stateAny.(*atomicBool).Load()
}

func upsertAuthorFromPixiv(uid string, userBody map[string]interface{}, fallback structs.Author) structs.Author {
	if userBody == nil {
		return fallback
	}

	now := time.Now().Unix()
	name := firstString(
		valueAtPath(userBody, "name"),
		valueAtPath(userBody, "userDetails.name"),
	)
	avatarURL := firstString(
		valueAtPath(userBody, "imageBig"),
		valueAtPath(userBody, "image"),
		valueAtPath(userBody, "userDetails.imageBig"),
		valueAtPath(userBody, "userDetails.image"),
	)

	seed := fallback
	seed.UID = uid
	if name != "" {
		seed.Name = name
	}
	if avatarURL != "" {
		seed.AvatarURL = avatarURL
		seed.AvatarUpdatedAt = now
		seed.AvatarNeedsFresh = false
	}

	author, err := database.GetOrCreateAuthorCurrent(seed)
	if err != nil {
		log.Warn().Err(err).Str("uid", uid).Msg("Failed to upsert Pixiv author")
		return seed
	}

	if avatarURL != "" {
		if err = database.UpdateAuthorAvatarByUIDCurrent(uid, avatarURL, now); err == nil {
			author.AvatarURL = avatarURL
			author.AvatarUpdatedAt = now
			author.AvatarNeedsFresh = false
		}
	}
	return author
}

func extractAuthorProfileDetails(userBody map[string]interface{}, profileAllBody map[string]interface{}) structs.AuthorProfileDetails {
	illustIDs := extractNumericMapKeys(valueAtPath(profileAllBody, "illusts"))
	mangaIDs := extractNumericMapKeys(valueAtPath(profileAllBody, "manga"))

	return structs.AuthorProfileDetails{
		Comment: sanitizeAuthorComment(firstString(
			valueAtPath(userBody, "comment"),
			valueAtPath(userBody, "commentHtml"),
			valueAtPath(userBody, "userDetails.comment"),
		)),
		Webpage: firstString(
			valueAtPath(userBody, "webpage"),
			valueAtPath(userBody, "webpageUrl"),
			valueAtPath(userBody, "social.webpage.url"),
		),
		TwitterURL: firstString(
			valueAtPath(userBody, "twitterUrl"),
			valueAtPath(userBody, "social.twitter.url"),
			valueAtPath(userBody, "social.twitterUrl"),
		),
		BackgroundURL: firstString(
			valueAtPath(userBody, "background.url"),
			valueAtPath(userBody, "background.imageUrl"),
			valueAtPath(userBody, "backgroundUrl"),
			valueAtPath(userBody, "backgroundImageUrl"),
		),
		IsFollowed: firstBool(
			valueAtPath(userBody, "isFollowed"),
			valueAtPath(userBody, "is_followed"),
			valueAtPath(userBody, "followed"),
		),
		Followers: firstInt(
			valueAtPath(userBody, "followers"),
			valueAtPath(userBody, "followUser"),
			valueAtPath(userBody, "follower"),
			valueAtPath(userBody, "followerCount"),
		),
		Following: firstInt(
			valueAtPath(userBody, "following"),
			valueAtPath(userBody, "followingUser"),
			valueAtPath(userBody, "followingCount"),
		),
		Illusts: len(illustIDs),
		Manga:   len(mangaIDs),
		Works:   len(illustIDs) + len(mangaIDs),
	}
}

func syncAuthorWorksIntoDB(workIDs []string, pixivCookie string) structs.AuthorSyncSummary {
	summary := previewAuthorSyncSummary(workIDs)
	for index, pid := range workIDs {
		pidInt, err := strconv.Atoi(pid)
		if err != nil {
			continue
		}

		exists, err := database.CheckPidExistsCurrent(pidInt)
		if err != nil {
			log.Warn().Err(err).Str("pid", pid).Msg("Failed to check image existence before author sync")
			continue
		}
		if exists {
			continue
		}

		if _, err = fetchPixivIllustDataFromPixivWithCookie(pid, defaultPixivProxy, pixivCookie); err != nil {
			log.Warn().Err(err).Str("pid", pid).Msg("Failed to import author work")
			summary.Failed++
			continue
		}

		if summary.Queued > 0 {
			summary.Queued--
		}
		summary.Imported++
		if index < len(workIDs)-1 {
			time.Sleep(authorImportDelay)
		}
	}
	return summary
}

func fetchPixivUserDetailFromPixiv(userID string, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	fullURL := fmt.Sprintf("https://www.pixiv.net/ajax/user/%s?full=1&lang=zh", userID)
	return fetchPixivAjaxBody(fullURL, "https://www.pixiv.net/", proxyStr, pixivCookie)
}

func fetchPixivUserProfileAllFromPixiv(userID string, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	fullURL := fmt.Sprintf("https://www.pixiv.net/ajax/user/%s/profile/all?lang=zh", userID)
	referer := fmt.Sprintf("https://www.pixiv.net/users/%s", userID)
	return fetchPixivAjaxBody(fullURL, referer, proxyStr, pixivCookie)
}

func fetchPixivAjaxBody(fullURL string, referer string, proxyStr string, pixivCookie string) (map[string]interface{}, error) {
	transport := &http.Transport{}
	if proxyStr != "" {
		proxyURL, err := url.Parse(proxyStr)
		if err != nil {
			return nil, fmt.Errorf("鐟欙絾鐎芥禒锝囨倞婢惰精瑙? %w", err)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
	}

	req, err := http.NewRequest(http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("閸掓稑缂撶拠閿嬬湴婢惰精瑙? %w", err)
	}
	if err = setPixivHeadersWithCookie(req, pixivCookie, ""); err != nil {
		return nil, fmt.Errorf("鐠佸墽鐤嗙拠閿嬬湴婢舵潙銇戠拹? %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", referer)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("鐠囬攱鐪?Pixiv 婢惰精瑙? %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: status code %d body %s", ErrPixivUnauthorized, resp.StatusCode, string(bodyBytes))
		}
		return nil, fmt.Errorf("Pixiv 閹恒儱褰涙潻鏂挎礀瀵倸鐖?%d: %s", resp.StatusCode, string(bodyBytes))
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("鐠囪褰?Pixiv 閸濆秴绨叉径杈Е: %w", err)
	}

	var payload map[string]interface{}
	if err = jsoniter.Unmarshal(bodyBytes, &payload); err != nil {
		return nil, fmt.Errorf("鐟欙絾鐎?Pixiv 閸濆秴绨叉径杈Е: %w", err)
	}

	body, ok := payload["body"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("Pixiv 閸濆秴绨茬紓鍝勭毌 body")
	}
	return body, nil
}

func mergePixivWorkIDs(profileAllBody map[string]interface{}) []string {
	workSet := make(map[string]struct{})
	for _, section := range []string{"illusts", "manga"} {
		for _, id := range extractNumericMapKeys(valueAtPath(profileAllBody, section)) {
			workSet[id] = struct{}{}
		}
	}

	ids := make([]string, 0, len(workSet))
	for id := range workSet {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		left, leftErr := strconv.Atoi(ids[i])
		right, rightErr := strconv.Atoi(ids[j])
		if leftErr != nil || rightErr != nil {
			return ids[i] > ids[j]
		}
		return left > right
	})
	return ids
}

func extractNumericMapKeys(value interface{}) []string {
	valueMap, ok := value.(map[string]interface{})
	if !ok {
		return nil
	}

	keys := make([]string, 0, len(valueMap))
	for key := range valueMap {
		if _, err := strconv.Atoi(key); err == nil {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		left, _ := strconv.Atoi(keys[i])
		right, _ := strconv.Atoi(keys[j])
		return left > right
	})
	return keys
}

func valueAtPath(source map[string]interface{}, path string) interface{} {
	if source == nil || path == "" {
		return nil
	}

	current := interface{}(source)
	segments := strings.Split(path, ".")
	for _, segment := range segments {
		nextMap, ok := current.(map[string]interface{})
		if !ok {
			return nil
		}
		current = nextMap[segment]
		if current == nil {
			return nil
		}
	}
	return current
}

func firstString(values ...interface{}) string {
	for _, value := range values {
		if str, ok := value.(string); ok && str != "" {
			return str
		}
	}
	return ""
}

func firstInt(values ...interface{}) int {
	for _, value := range values {
		switch typed := value.(type) {
		case int:
			if typed != 0 {
				return typed
			}
		case int64:
			if typed != 0 {
				return int(typed)
			}
		case float64:
			if typed != 0 {
				return int(typed)
			}
		case string:
			if typed == "" {
				continue
			}
			normalized := strings.ReplaceAll(strings.TrimSpace(typed), ",", "")
			if parsed, err := strconv.Atoi(normalized); err == nil && parsed != 0 {
				return parsed
			}
		}
	}
	return 0
}

func firstInt64(values ...interface{}) int64 {
	for _, value := range values {
		switch typed := value.(type) {
		case int:
			if typed != 0 {
				return int64(typed)
			}
		case int64:
			if typed != 0 {
				return typed
			}
		case float64:
			if typed != 0 {
				return int64(typed)
			}
		case string:
			if typed == "" {
				continue
			}
			if parsed, err := strconv.ParseInt(typed, 10, 64); err == nil && parsed != 0 {
				return parsed
			}
		}
	}
	return 0
}

func firstBool(values ...interface{}) bool {
	for _, value := range values {
		switch typed := value.(type) {
		case bool:
			return typed
		case string:
			lower := strings.ToLower(strings.TrimSpace(typed))
			if lower == "true" || lower == "1" {
				return true
			}
			if lower == "false" || lower == "0" || lower == "" {
				continue
			}
		case int:
			return typed != 0
		case int64:
			return typed != 0
		case float64:
			return typed != 0
		}
	}
	return false
}

func sanitizeAuthorComment(comment string) string {
	if comment == "" {
		return ""
	}
	replacer := strings.NewReplacer(
		"<br />", "\n",
		"<br/>", "\n",
		"<br>", "\n",
		"&lt;", "<",
		"&gt;", ">",
		"&amp;", "&",
	)
	comment = replacer.Replace(comment)
	comment = strings.ReplaceAll(comment, "<strong>", "")
	comment = strings.ReplaceAll(comment, "</strong>", "")
	comment = strings.TrimSpace(comment)
	return comment
}

func isPixivAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrPixivUnauthorized) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "status code 401") ||
		strings.Contains(message, "status code 403") ||
		strings.Contains(message, " 401:") ||
		strings.Contains(message, " 403:")
}
