package database

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"go_/structs"
)

const imageRefreshInterval = 30 * 24 * time.Hour

func CreateImage(pid int, name string, authorId int, bookmarkCount int, isBookmarked bool, publishedAt int64, urls structs.ImageURLs) (int, error) {
	nowUnix := time.Now().Unix()
	result, err := db.Exec(`
        INSERT INTO image(pid, author_id, name, url_original,url_mini, url_thumb, url_small, url_regular,updated_at,bookmark_count,is_bookmarked,published_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?,?,?,?,?)`,
		pid, authorId, name, urls.Original, urls.Mini, urls.Thumb, urls.Small, urls.Regular, nowUnix, bookmarkCount, isBookmarked, publishedAt)
	if err != nil {
		return 0, fmt.Errorf("failed to execute insert for pid %d: %w", pid, err)
	}

	userID, userErr := currentOwnerUserID()
	if userErr == nil {
		if err = UpsertImageUserState(userID, pid, isBookmarked, ""); err != nil {
			return 0, fmt.Errorf("failed to persist image user state for pid %d: %w", pid, err)
		}
	}

	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("failed to get last insert id for pid %d: %w", pid, err)
	}
	return int(id), nil
}

func CreateImageCurrent(pid int, name string, authorId int, bookmarkCount int, isBookmarked bool, publishedAt int64, urls structs.ImageURLs) (int, error) {
	return CreateImage(pid, name, authorId, bookmarkCount, isBookmarked, publishedAt, urls)
}

func UpdateImage(pid int, name string, authorId int, bookmarkCount int, isBookmarked bool, publishedAt int64, urls structs.ImageURLs) error {
	nowUnix := time.Now().Unix()
	result, err := db.Exec(`
        UPDATE image
        SET author_id = ?, name = ?, url_original = ?, url_mini = ?,
            url_thumb = ?, url_small = ?, url_regular = ?, updated_at = ?, bookmark_count = ?, is_bookmarked = ?, published_at = ?
        WHERE pid = ?`,
		authorId, name, urls.Original, urls.Mini, urls.Thumb, urls.Small, urls.Regular, nowUnix, bookmarkCount, isBookmarked, publishedAt, pid)
	if err != nil {
		return fmt.Errorf("failed to execute update for pid %d: %w", pid, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		fmt.Printf("Warning: could not get rows affected for update pid %d: %v\n", pid, err)
		return nil
	}
	if rowsAffected == 0 {
		return fmt.Errorf("update failed for pid %d: record not found (or data was identical)", pid)
	}

	userID, userErr := currentOwnerUserID()
	if userErr == nil {
		if err = UpsertImageUserState(userID, pid, isBookmarked, ""); err != nil {
			return fmt.Errorf("failed to persist image user state for pid %d: %w", pid, err)
		}
	}
	return nil
}

func UpdateImageCurrent(pid int, name string, authorId int, bookmarkCount int, isBookmarked bool, publishedAt int64, urls structs.ImageURLs) error {
	return UpdateImage(pid, name, authorId, bookmarkCount, isBookmarked, publishedAt, urls)
}

func UpdateImageBookmarkState(ownerUserID int, pid int, isBookmarked bool) error {
	return UpsertImageUserState(ownerUserID, pid, isBookmarked, "")
}

func UpdateImageBookmarkStateCurrent(pid int, isBookmarked bool) error {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return err
	}
	return UpdateImageBookmarkState(ownerUserID, pid, isBookmarked)
}

func UpsertImageUserState(ownerUserID int, pid int, isBookmarked bool, bookmarkID string) error {
	nowUnix := time.Now().Unix()
	_, err := db.Exec(`
		INSERT INTO image_user_state(user_id, pid, is_bookmarked, bookmark_id, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, pid) DO UPDATE SET
			is_bookmarked = excluded.is_bookmarked,
			bookmark_id = CASE
				WHEN excluded.bookmark_id <> '' THEN excluded.bookmark_id
				WHEN excluded.is_bookmarked = 0 THEN ''
				ELSE image_user_state.bookmark_id
			END,
			updated_at = excluded.updated_at
	`, ownerUserID, pid, isBookmarked, strings.TrimSpace(bookmarkID), nowUnix)
	if err != nil {
		return fmt.Errorf("failed to upsert image user state for pid %d: %w", pid, err)
	}
	return nil
}

func UpsertImageUserStateCurrent(pid int, isBookmarked bool, bookmarkID string) error {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return err
	}
	return UpsertImageUserState(ownerUserID, pid, isBookmarked, bookmarkID)
}

func GetImageBookmarkState(ownerUserID int, pid int) (bool, string, error) {
	var isBookmarked bool
	var bookmarkID string
	err := db.QueryRow(`
		SELECT COALESCE(is_bookmarked, 0), COALESCE(bookmark_id, '')
		FROM image_user_state
		WHERE user_id = ? AND pid = ?
	`, ownerUserID, pid).Scan(&isBookmarked, &bookmarkID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, "", nil
		}
		return false, "", err
	}
	return isBookmarked, bookmarkID, nil
}

func GetImageById(ownerUserID int, pid int) (structs.Image, error) {
	var image structs.Image
	var err error
	row := db.QueryRow(`
       SELECT i.id, i.pid, i.author_id, i.name, i.bookmark_count,
              COALESCE(ius.is_bookmarked, 0) AS is_bookmarked,
              COALESCE(CAST(i.published_at AS INTEGER), 0), COALESCE(CAST(i.updated_at AS INTEGER), 0),
              i.url_original, i.url_mini, i.url_thumb, i.url_small, i.url_regular
       FROM image i
       LEFT JOIN image_user_state ius ON ius.user_id = ? AND ius.pid = i.pid
       WHERE i.pid = ?
    `, ownerUserID, pid)

	err = scanImageRow(row, &image)
	if err != nil {
		return image, err
	}

	image.Author, err = GetAuthorById(image.Author.ID)
	if err != nil {
		return image, fmt.Errorf("failed to get author %d for image %d: %w", image.Author.ID, pid, err)
	}
	image.Tags, err = GetTagsByPid(pid)
	if err != nil {
		return image, fmt.Errorf("failed to get tags for image %d: %w", pid, err)
	}
	image.Pages, err = GetPageByPid(pid)
	if err != nil {
		return image, fmt.Errorf("failed to get pages for image %d: %w", pid, err)
	}

	return image, nil
}

func GetImageByIdCurrent(pid int) (structs.Image, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return structs.Image{}, err
	}
	return GetImageById(ownerUserID, pid)
}

func GetAuthorImageCounts() ([]structs.AuthorCount, error) {
	var authorImageCounts []structs.AuthorCount

	rows, err := db.Query(`
        SELECT a.id, a.name, COUNT(i.id) AS image_count
        FROM author a
        INNER JOIN image i ON a.id = i.author_id
        GROUP BY a.id, a.name
        ORDER BY image_count DESC
    `)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var authorImageCount structs.AuthorCount
		err := rows.Scan(&authorImageCount.ID, &authorImageCount.Name, &authorImageCount.Count)
		if err != nil {
			return nil, err
		}
		authorImageCounts = append(authorImageCounts, authorImageCount)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return authorImageCounts, nil
}

func GetAuthorImageCountsCurrent() ([]structs.AuthorCount, error) {
	return GetAuthorImageCounts()
}

var allowedSortColumns = map[string]bool{
	"id":             true,
	"pid":            true,
	"name":           true,
	"bookmark_count": true,
	"published_at":   true,
	"updated_at":     true,
	"smart":          true,
}

var allowedSortOrders = map[string]bool{
	"ASC":  true,
	"DESC": true,
}

func SearchImages(
	ownerUserID int,
	tags []string,
	excludedTags []string,
	pageNum int,
	pageSize int,
	authorName string,
	authorUID string,
	sortBy string,
	sortOrder string,
	pid *int,
	minBookmarkCount *int,
	maxBookmarkCount *int,
	isBookmarked *bool,
	publishedAfter *int64,
	publishedBefore *int64,
) ([]structs.Image, int, error) {
	var images []structs.Image
	var count int

	query, args := buildQuery(
		ownerUserID,
		tags,
		excludedTags,
		pageNum,
		pageSize,
		authorName,
		authorUID,
		sortBy,
		sortOrder,
		pid,
		minBookmarkCount,
		maxBookmarkCount,
		isBookmarked,
		publishedAfter,
		publishedBefore,
	)
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	countQuery, countArgs := buildCountQuery(
		ownerUserID,
		tags,
		excludedTags,
		authorName,
		authorUID,
		pid,
		minBookmarkCount,
		maxBookmarkCount,
		isBookmarked,
		publishedAfter,
		publishedBefore,
	)
	log.Debug().Str("query", countQuery).Interface("args", countArgs).Msg("Executing SearchImages count query")

	err = db.QueryRow(countQuery, countArgs...).Scan(&count)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []structs.Image{}, 0, nil
		}
		return nil, 0, err
	}

	for rows.Next() {
		var image structs.Image
		err = scanImageRow(rows, &image)
		if err != nil {
			return nil, 0, err
		}
		images = append(images, image)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	if err := hydrateImageAssociations(images); err != nil {
		return nil, 0, err
	}

	return images, count, nil
}

func SearchImagesCurrent(
	tags []string,
	excludedTags []string,
	pageNum int,
	pageSize int,
	authorName string,
	authorUID string,
	sortBy string,
	sortOrder string,
	pid *int,
	minBookmarkCount *int,
	maxBookmarkCount *int,
	isBookmarked *bool,
	publishedAfter *int64,
	publishedBefore *int64,
) ([]structs.Image, int, error) {
	ownerUserID, err := currentOwnerUserID()
	if err != nil {
		return nil, 0, err
	}
	return SearchImages(
		ownerUserID,
		tags,
		excludedTags,
		pageNum,
		pageSize,
		authorName,
		authorUID,
		sortBy,
		sortOrder,
		pid,
		minBookmarkCount,
		maxBookmarkCount,
		isBookmarked,
		publishedAfter,
		publishedBefore,
	)
}

func hydrateImageAssociations(images []structs.Image) error {
	if len(images) == 0 {
		return nil
	}

	authorIDs := make([]int, 0, len(images))
	pids := make([]int, 0, len(images))
	for _, image := range images {
		authorIDs = append(authorIDs, image.Author.ID)
		pids = append(pids, image.PID)
	}

	authorsByID, err := GetAuthorsByIds(authorIDs)
	if err != nil {
		return fmt.Errorf("failed to batch load authors during search: %w", err)
	}
	tagsByPid, err := GetTagsByPids(pids)
	if err != nil {
		return fmt.Errorf("failed to batch load tags during search: %w", err)
	}
	pagesByPid, err := GetPagesByPids(pids)
	if err != nil {
		return fmt.Errorf("failed to batch load pages during search: %w", err)
	}

	for index := range images {
		authorID := images[index].Author.ID
		author, ok := authorsByID[authorID]
		if !ok {
			return fmt.Errorf("failed to find author %d during search hydration", authorID)
		}
		images[index].Author = author
		images[index].Tags = tagsByPid[images[index].PID]
		images[index].Pages = pagesByPid[images[index].PID]
	}

	return nil
}

func CheckPidExists(pid int) (bool, error) {
	var exists bool
	query := "SELECT EXISTS(SELECT 1 FROM image WHERE pid=?)"
	err := db.QueryRow(query, pid).Scan(&exists)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return exists, nil
}

func CheckPidExistsCurrent(pid int) (bool, error) {
	return CheckPidExists(pid)
}

func buildQuery(
	ownerUserID int,
	tags []string,
	excludedTags []string,
	page int,
	pageSize int,
	authorName string,
	authorUID string,
	sortBy string,
	sortOrder string,
	pid *int,
	minBookmarkCount *int,
	maxBookmarkCount *int,
	isBookmarked *bool,
	publishedAfter *int64,
	publishedBefore *int64,
) (string, []interface{}) {
	var sb strings.Builder
	var args []interface{}

	hasTags := len(tags) > 0
	effectivePublishedAt := "COALESCE(NULLIF(CAST(i.published_at AS INTEGER), 0), CAST(i.updated_at AS INTEGER), 0)"

	sb.WriteString(`SELECT DISTINCT i.id, i.pid, i.author_id, i.name, i.bookmark_count,
                       COALESCE(ius.is_bookmarked, 0) AS is_bookmarked,
                       COALESCE(CAST(i.published_at AS INTEGER), 0), COALESCE(CAST(i.updated_at AS INTEGER), 0),
                       i.url_original, i.url_mini, i.url_thumb, i.url_small, i.url_regular `)
	sb.WriteString(" FROM image i ")

	joinClauses, whereConditions, filterArgs := buildSearchFilters(
		ownerUserID,
		tags,
		excludedTags,
		authorName,
		authorUID,
		pid,
		minBookmarkCount,
		maxBookmarkCount,
		isBookmarked,
		publishedAfter,
		publishedBefore,
		effectivePublishedAt,
	)
	args = append(args, filterArgs...)

	if len(joinClauses) > 0 {
		sb.WriteString(strings.Join(joinClauses, ""))
	}
	if len(whereConditions) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(whereConditions, " AND "))
	}

	if hasTags {
		sb.WriteString(` GROUP BY i.id, i.pid, i.author_id, i.name, i.bookmark_count, COALESCE(ius.is_bookmarked, 0), i.published_at, i.updated_at, i.url_original, i.url_mini, i.url_thumb, i.url_small, i.url_regular `)
		sb.WriteString(" HAVING COUNT(DISTINCT t.id) = ? ")
		args = append(args, len(tags))
	}

	sb.WriteString(fmt.Sprintf(" ORDER BY %s ", buildSortClause(sortBy, sortOrder, effectivePublishedAt)))

	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	offset := (page - 1) * pageSize
	sb.WriteString(" LIMIT ? OFFSET ? ")
	args = append(args, pageSize, offset)
	log.Debug().Str("query", sb.String()).Msg("Built image search query")
	return sb.String(), args
}

func buildCountQuery(
	ownerUserID int,
	tags []string,
	excludedTags []string,
	authorName string,
	authorUID string,
	pid *int,
	minBookmarkCount *int,
	maxBookmarkCount *int,
	isBookmarked *bool,
	publishedAfter *int64,
	publishedBefore *int64,
) (string, []interface{}) {
	var sb strings.Builder
	var args []interface{}

	hasTags := len(tags) > 0
	effectivePublishedAt := "COALESCE(NULLIF(CAST(i.published_at AS INTEGER), 0), CAST(i.updated_at AS INTEGER), 0)"

	if hasTags {
		sb.WriteString("SELECT COUNT(*) FROM (SELECT i.id FROM image i ")
	} else {
		sb.WriteString("SELECT COUNT(DISTINCT i.id) FROM image i ")
	}

	joinClauses, whereConditions, filterArgs := buildSearchFilters(
		ownerUserID,
		tags,
		excludedTags,
		authorName,
		authorUID,
		pid,
		minBookmarkCount,
		maxBookmarkCount,
		isBookmarked,
		publishedAfter,
		publishedBefore,
		effectivePublishedAt,
	)
	args = append(args, filterArgs...)

	if len(joinClauses) > 0 {
		sb.WriteString(strings.Join(joinClauses, ""))
	}
	if len(whereConditions) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(whereConditions, " AND "))
	}

	if hasTags {
		sb.WriteString(" GROUP BY i.id HAVING COUNT(DISTINCT t.id) = ? ) AS matching_images")
		args = append(args, len(tags))
	}

	log.Debug().Str("query", sb.String()).Msg("Built image search count query")
	return sb.String(), args
}

func buildSearchFilters(
	ownerUserID int,
	tags []string,
	excludedTags []string,
	authorName string,
	authorUID string,
	pid *int,
	minBookmarkCount *int,
	maxBookmarkCount *int,
	isBookmarked *bool,
	publishedAfter *int64,
	publishedBefore *int64,
	effectivePublishedAt string,
) ([]string, []string, []interface{}) {
	var joinClauses []string
	var whereConditions []string
	var args []interface{}

	hasTags := len(tags) > 0
	hasExcludedTags := len(excludedTags) > 0

	if authorName != "" || authorUID != "" {
		joinClauses = append(joinClauses, " JOIN author a ON i.author_id = a.id ")
	}
	joinClauses = append(joinClauses, " LEFT JOIN image_user_state ius ON ius.user_id = ? AND ius.pid = i.pid ")
	args = append(args, ownerUserID)
	if hasTags {
		joinClauses = append(joinClauses, " JOIN image_tag it ON i.pid = it.image_id ")
		joinClauses = append(joinClauses, " JOIN tag t ON it.tag_id = t.id ")
	}

	whereConditions = append(whereConditions, "i.url_regular IS NOT NULL")

	if pid != nil {
		whereConditions = append(whereConditions, "i.pid = ?")
		args = append(args, *pid)
	}
	if authorName != "" {
		whereConditions = append(whereConditions, "a.name = ?")
		args = append(args, authorName)
	}
	if authorUID != "" {
		whereConditions = append(whereConditions, "a.uid = ?")
		args = append(args, authorUID)
	}
	if minBookmarkCount != nil {
		whereConditions = append(whereConditions, "i.bookmark_count >= ?")
		args = append(args, *minBookmarkCount)
	}
	if maxBookmarkCount != nil {
		whereConditions = append(whereConditions, "i.bookmark_count <= ?")
		args = append(args, *maxBookmarkCount)
	}
	if isBookmarked != nil {
		whereConditions = append(whereConditions, "COALESCE(ius.is_bookmarked, 0) = ?")
		args = append(args, *isBookmarked)
	}
	if publishedAfter != nil {
		whereConditions = append(whereConditions, effectivePublishedAt+" >= ?")
		args = append(args, *publishedAfter)
	}
	if publishedBefore != nil {
		whereConditions = append(whereConditions, effectivePublishedAt+" <= ?")
		args = append(args, *publishedBefore)
	}

	if hasTags {
		whereConditions = append(whereConditions, "t.name IN ("+buildPlaceholders(len(tags))+")")
		for _, tag := range tags {
			args = append(args, tag)
		}
	}
	if hasExcludedTags {
		whereConditions = append(
			whereConditions,
			"NOT EXISTS (SELECT 1 FROM image_tag it_ex JOIN tag t_ex ON it_ex.tag_id = t_ex.id WHERE it_ex.image_id = i.pid AND t_ex.name IN ("+buildPlaceholders(len(excludedTags))+"))",
		)
		for _, tag := range excludedTags {
			args = append(args, tag)
		}
	}

	return joinClauses, whereConditions, args
}

func buildPlaceholders(count int) string {
	if count <= 0 {
		return ""
	}
	return strings.Repeat("?,", count-1) + "?"
}

func buildSortClause(sortBy string, sortOrder string, effectivePublishedAt string) string {
	dbSortClause := "i.pid DESC"
	dbSortOrder := "DESC"
	if allowedSortOrders[strings.ToUpper(sortOrder)] {
		dbSortOrder = strings.ToUpper(sortOrder)
	}

	switch sortBy {
	case "name", "id", "pid", "bookmark_count":
		dbSortClause = fmt.Sprintf("i.%s %s", sortBy, dbSortOrder)
	case "published_at":
		dbSortClause = fmt.Sprintf("%s %s, i.pid DESC", effectivePublishedAt, dbSortOrder)
	case "updated_at":
		dbSortClause = fmt.Sprintf("COALESCE(CAST(i.updated_at AS INTEGER), 0) %s", dbSortOrder)
	case "smart":
		staleCutoff := time.Now().Add(-imageRefreshInterval).Unix()
		dbSortClause = fmt.Sprintf(
			"CASE WHEN COALESCE(CAST(i.updated_at AS INTEGER), 0) < %d THEN 1 ELSE 0 END ASC, i.bookmark_count DESC, COALESCE(CAST(i.updated_at AS INTEGER), 0) DESC, i.pid DESC",
			staleCutoff,
		)
	default:
		if allowedSortColumns[sortBy] {
			dbSortClause = fmt.Sprintf("i.%s %s", sortBy, dbSortOrder)
		}
	}

	return dbSortClause
}

func GetAllPids() ([]int, error) {
	rows, err := db.Query(`SELECT pid FROM image ORDER BY pid`)
	if err != nil {
		return nil, fmt.Errorf("failed to query pids from image table: %w", err)
	}
	defer rows.Close()

	var pids []int
	for rows.Next() {
		var pid int
		if err := rows.Scan(&pid); err != nil {
			fmt.Printf("Warning: failed to scan pid: %v\n", err)
			continue
		}
		pids = append(pids, pid)
	}

	if err = rows.Err(); err != nil {
		return pids, fmt.Errorf("error encountered during row iteration for pids: %w", err)
	}

	return pids, nil
}

func GetAllPidsCurrent() ([]int, error) {
	return GetAllPids()
}

func GetPidsByBookmarkRange(minBookmarks int, maxBookmarks int) ([]int, error) {
	query := `
        SELECT pid
        FROM image
        WHERE bookmark_count >= ? AND bookmark_count <= ?
        ORDER BY pid
    `

	rows, err := db.Query(query, minBookmarks, maxBookmarks)
	if err != nil {
		return nil, fmt.Errorf("failed to query pids by bookmark range [%d, %d]: %w", minBookmarks, maxBookmarks, err)
	}
	defer rows.Close()

	var pids []int
	for rows.Next() {
		var pid int
		if err := rows.Scan(&pid); err != nil {
			fmt.Printf("Warning: failed to scan pid during bookmark range query: %v\n", err)
			continue
		}
		pids = append(pids, pid)
	}
	if err = rows.Err(); err != nil {
		return pids, fmt.Errorf("error encountered during row iteration for bookmark range query [%d, %d]: %w", minBookmarks, maxBookmarks, err)
	}
	return pids, nil
}

func GetPidsByBookmarkRangeCurrent(minBookmarks int, maxBookmarks int) ([]int, error) {
	return GetPidsByBookmarkRange(minBookmarks, maxBookmarks)
}

type imageScanner interface {
	Scan(dest ...interface{}) error
}

func scanImageRow(scanner imageScanner, image *structs.Image) error {
	err := scanner.Scan(
		&image.ID, &image.PID, &image.Author.ID, &image.Name,
		&image.BookmarkCount, &image.IsBookmarked, &image.PublishedAt, &image.UpdatedAt,
		&image.URLs.Original, &image.URLs.Mini, &image.URLs.Thumb, &image.URLs.Small, &image.URLs.Regular,
	)
	if err != nil {
		return err
	}
	image.NeedsRefresh = shouldRefreshImage(image.UpdatedAt)
	return nil
}

func shouldRefreshImage(updatedAt int64) bool {
	if updatedAt <= 0 {
		return true
	}
	return time.Since(time.Unix(updatedAt, 0)) > imageRefreshInterval
}
