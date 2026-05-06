package database

import (
	"database/sql"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"github.com/rs/zerolog/log"
	"os"
	"strconv"
	"strings"
)

var db *sql.DB

func InitDatabase() {
	var err error
	dbPath := strings.TrimSpace(os.Getenv("PIXIV_HELPER_DB"))
	if dbPath == "" {
		dbPath = "./database.db"
	}
	db, err = sql.Open("sqlite3", dbPath)
	if err != nil {
		log.Fatal().Err(err).Msg("Fail to open database")
	}
	_, err = db.Exec("PRAGMA busy_timeout = 5000;")
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to set busy_timeout")
	}
	_, err = db.Exec("PRAGMA journal_mode=WAL;")
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to enable WAL journal_mode")
	}

	createTables()

	defaultUser, err := EnsureActiveAppUser()
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to ensure active app user")
	}
	if err = BackfillOwnedData(defaultUser.ID); err != nil {
		log.Fatal().Err(err).Msg("Failed to backfill owned data")
	}
	if err = BackfillImageUserStates(defaultUser.ID); err != nil {
		log.Fatal().Err(err).Msg("Failed to backfill image user states")
	}
	if err = MigrateLegacyPixivCookie(defaultUser.ID); err != nil {
		log.Fatal().Err(err).Msg("Failed to migrate legacy Pixiv cookie")
	}
}

func createTables() {
	_, err := db.Exec(`DROP TABLE IF EXISTS local_gallery`)
	if err != nil {
		log.Fatal().Err(err)
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS app_user (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		pixiv_user_id TEXT DEFAULT "",
		is_active BOOLEAN DEFAULT FALSE,
		created_at INTEGER DEFAULT 0,
		updated_at INTEGER DEFAULT 0
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS author (
		id INTEGER PRIMARY KEY,
		name TEXT,
		uid TEXT,
		avatar_url TEXT DEFAULT "",
		avatar_updated_at INTEGER DEFAULT 0
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("author", "avatar_url", `ALTER TABLE author ADD COLUMN avatar_url TEXT DEFAULT ""`)
	ensureColumnExists("author", "avatar_updated_at", `ALTER TABLE author ADD COLUMN avatar_updated_at INTEGER DEFAULT 0`)

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS tag (
		id INTEGER PRIMARY KEY,
		name TEXT,
		translate_name TEXT DEFAULT ""
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}

	_, err = db.Exec(`
    CREATE TABLE IF NOT EXISTS image (
        id INTEGER PRIMARY KEY,
        pid INTEGER,
        author_id INTEGER,
        name TEXT,
        bookmark_count INTEGER DEFAULT 0,
        is_bookmarked BOOLEAN DEFAULT FALSE,
        published_at INTEGER DEFAULT 0,
        url_original TEXT,
        url_mini TEXT,
        url_thumb TEXT,
        url_small TEXT,
        url_regular TEXT,
		updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
        FOREIGN KEY (author_id) REFERENCES author(id) ON DELETE CASCADE
    );`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("image", "published_at", `ALTER TABLE image ADD COLUMN published_at INTEGER DEFAULT 0`)

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS image_user_state (
		id INTEGER PRIMARY KEY,
		user_id INTEGER NOT NULL,
		pid INTEGER NOT NULL,
		is_bookmarked BOOLEAN DEFAULT TRUE,
		bookmark_id TEXT DEFAULT "",
		updated_at INTEGER DEFAULT 0,
		FOREIGN KEY (user_id) REFERENCES app_user(id) ON DELETE CASCADE
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("image_user_state", "bookmark_id", `ALTER TABLE image_user_state ADD COLUMN bookmark_id TEXT DEFAULT ""`)
	ensureColumnExists("image_user_state", "updated_at", `ALTER TABLE image_user_state ADD COLUMN updated_at INTEGER DEFAULT 0`)

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS page (
		id INTEGER PRIMARY KEY,
		image_id INTEGER,
		page_id INTEGER,
		FOREIGN KEY (image_id) REFERENCES image(id) ON DELETE CASCADE 
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS image_tag (
		id INTEGER PRIMARY KEY,
		image_id INTEGER,
		tag_id INTEGER,
		FOREIGN KEY (image_id) REFERENCES image(pid) ON DELETE CASCADE,
		FOREIGN KEY (tag_id) REFERENCES tag(id) ON DELETE CASCADE
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS configuration (
		id INTEGER PRIMARY KEY,
		key TEXT UNIQUE NOT NULL,
		value TEXT
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS user_configuration (
		id INTEGER PRIMARY KEY,
		user_id INTEGER NOT NULL,
		key TEXT NOT NULL,
		value TEXT,
		FOREIGN KEY (user_id) REFERENCES app_user(id) ON DELETE CASCADE
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}

	if err = runPreIndexDedupes(); err != nil {
		log.Fatal().Err(err).Msg("Failed to deduplicate legacy rows before creating unique indexes")
	}

	indexStatements := []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_app_user_name ON app_user(name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_user_configuration_user_key ON user_configuration(user_id, key)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_author_uid ON author(uid) WHERE uid IS NOT NULL AND uid <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_author_name ON author(name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tag_name ON tag(name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_image_pid ON image(pid)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_image_user_state_user_pid ON image_user_state(user_id, pid)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_page_image_page ON page(image_id, page_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_image_tag_image_tag ON image_tag(image_id, tag_id)`,
	}
	for _, statement := range indexStatements {
		if _, err = db.Exec(statement); err != nil {
			log.Fatal().Err(err).Str("statement", statement).Msg("Failed to create index")
		}
	}
}

func runPreIndexDedupes() error {
	steps := []struct {
		name string
		fn   func() error
	}{
		{name: "app_user.name", fn: dedupeAppUserNames},
		{name: "user_configuration(user_id,key)", fn: dedupeUserConfigurations},
		{name: "author.uid", fn: dedupeAuthorsByUID},
		{name: "tag.name", fn: dedupeTagsByName},
		{name: "image.pid", fn: dedupeImagesByPID},
		{name: "image_user_state(user_id,pid)", fn: dedupeImageUserStates},
		{name: "page(image_id,page_id)", fn: dedupePages},
		{name: "image_tag(image_id,tag_id)", fn: dedupeImageTags},
	}

	for _, step := range steps {
		if err := step.fn(); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return nil
}

func dedupeAppUserNames() error {
	rows, err := db.Query(`
		SELECT name, GROUP_CONCAT(id), MIN(id), COUNT(*)
		FROM app_user
		WHERE name IS NOT NULL
		GROUP BY name
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateUserName struct {
		Name     string
		IDCSV    string
		KeepID   int
		RowCount int
	}

	var duplicates []duplicateUserName
	for rows.Next() {
		var item duplicateUserName
		if err = rows.Scan(&item.Name, &item.IDCSV, &item.KeepID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		baseName := strings.TrimSpace(item.Name)
		if baseName == "" {
			baseName = "user"
		}
		for _, authorID := range splitCSVInts(item.IDCSV) {
			if authorID == item.KeepID {
				continue
			}
			newName := fmt.Sprintf("%s-%d", baseName, authorID)
			if _, err = tx.Exec(`UPDATE app_user SET name = ? WHERE id = ?`, newName, authorID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func dedupeUserConfigurations() error {
	rows, err := db.Query(`
		SELECT user_id, key, GROUP_CONCAT(id), COUNT(*)
		FROM user_configuration
		GROUP BY user_id, key
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateUserConfig struct {
		UserID   int
		Key      string
		IDCSV    string
		RowCount int
	}

	var duplicates []duplicateUserConfig
	for rows.Next() {
		var item duplicateUserConfig
		if err = rows.Scan(&item.UserID, &item.Key, &item.IDCSV, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		keepID := 0
		row := tx.QueryRow(`
			SELECT id
			FROM user_configuration
			WHERE user_id = ? AND key = ?
			ORDER BY id DESC
			LIMIT 1
		`, item.UserID, item.Key)
		if err = row.Scan(&keepID); err != nil {
			return err
		}
		for _, configID := range splitCSVInts(item.IDCSV) {
			if configID == keepID {
				continue
			}
			if _, err = tx.Exec(`DELETE FROM user_configuration WHERE id = ?`, configID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func dedupeAuthorsByUID() error {
	rows, err := db.Query(`
		SELECT uid, GROUP_CONCAT(id), MIN(id), COUNT(*)
		FROM author
		WHERE uid IS NOT NULL AND uid <> ''
		GROUP BY uid
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateAuthorUID struct {
		UID      string
		IDCSV    string
		KeepID   int
		RowCount int
	}

	var duplicates []duplicateAuthorUID
	for rows.Next() {
		var item duplicateAuthorUID
		if err = rows.Scan(&item.UID, &item.IDCSV, &item.KeepID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		parts := strings.Split(item.IDCSV, ",")
		for _, rawID := range parts {
			rawID = strings.TrimSpace(rawID)
			if rawID == "" {
				continue
			}

			authorID, convErr := strconv.Atoi(rawID)
			if convErr != nil {
				return convErr
			}
			if authorID == item.KeepID {
				continue
			}

			if _, err = tx.Exec(`UPDATE image SET author_id = ? WHERE author_id = ?`, item.KeepID, authorID); err != nil {
				return err
			}
			if _, err = tx.Exec(`DELETE FROM author WHERE id = ?`, authorID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func dedupeTagsByName() error {
	rows, err := db.Query(`
		SELECT name, GROUP_CONCAT(id), MIN(id), COUNT(*)
		FROM tag
		WHERE name IS NOT NULL
		GROUP BY name
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateTagName struct {
		Name     string
		IDCSV    string
		KeepID   int
		RowCount int
	}

	var duplicates []duplicateTagName
	for rows.Next() {
		var item duplicateTagName
		if err = rows.Scan(&item.Name, &item.IDCSV, &item.KeepID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		for _, tagID := range splitCSVInts(item.IDCSV) {
			if tagID == item.KeepID {
				continue
			}
			if _, err = tx.Exec(`UPDATE image_tag SET tag_id = ? WHERE tag_id = ?`, item.KeepID, tagID); err != nil {
				return err
			}
			if _, err = tx.Exec(`DELETE FROM tag WHERE id = ?`, tagID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func dedupeImagesByPID() error {
	rows, err := db.Query(`
		SELECT pid, GROUP_CONCAT(id), MAX(id), COUNT(*)
		FROM image
		GROUP BY pid
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateImagePID struct {
		PID      int
		IDCSV    string
		KeepID   int
		RowCount int
	}

	var duplicates []duplicateImagePID
	for rows.Next() {
		var item duplicateImagePID
		if err = rows.Scan(&item.PID, &item.IDCSV, &item.KeepID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		for _, imageID := range splitCSVInts(item.IDCSV) {
			if imageID == item.KeepID {
				continue
			}
			if _, err = tx.Exec(`DELETE FROM image WHERE id = ?`, imageID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func dedupeImageUserStates() error {
	rows, err := db.Query(`
		SELECT user_id, pid, COUNT(*)
		FROM image_user_state
		GROUP BY user_id, pid
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateImageUserState struct {
		UserID   int
		PID      int
		RowCount int
	}

	var duplicates []duplicateImageUserState
	for rows.Next() {
		var item duplicateImageUserState
		if err = rows.Scan(&item.UserID, &item.PID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		keepID := 0
		row := tx.QueryRow(`
			SELECT id
			FROM image_user_state
			WHERE user_id = ? AND pid = ?
			ORDER BY
				CASE WHEN COALESCE(bookmark_id, '') <> '' THEN 1 ELSE 0 END DESC,
				COALESCE(is_bookmarked, 0) DESC,
				COALESCE(updated_at, 0) DESC,
				id DESC
			LIMIT 1
		`, item.UserID, item.PID)
		if err = row.Scan(&keepID); err != nil {
			return err
		}
		if _, err = tx.Exec(`
			DELETE FROM image_user_state
			WHERE user_id = ? AND pid = ? AND id <> ?
		`, item.UserID, item.PID, keepID); err != nil {
			return err
		}
	}

	err = tx.Commit()
	return err
}

func dedupePages() error {
	rows, err := db.Query(`
		SELECT image_id, page_id, GROUP_CONCAT(id), MAX(id), COUNT(*)
		FROM page
		GROUP BY image_id, page_id
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicatePage struct {
		ImageID  int
		PageID   int
		IDCSV    string
		KeepID   int
		RowCount int
	}

	var duplicates []duplicatePage
	for rows.Next() {
		var item duplicatePage
		if err = rows.Scan(&item.ImageID, &item.PageID, &item.IDCSV, &item.KeepID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		for _, pageRowID := range splitCSVInts(item.IDCSV) {
			if pageRowID == item.KeepID {
				continue
			}
			if _, err = tx.Exec(`DELETE FROM page WHERE id = ?`, pageRowID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func dedupeImageTags() error {
	rows, err := db.Query(`
		SELECT image_id, tag_id, GROUP_CONCAT(id), MAX(id), COUNT(*)
		FROM image_tag
		GROUP BY image_id, tag_id
		HAVING COUNT(*) > 1
	`)
	if err != nil {
		return err
	}
	defer rows.Close()

	type duplicateImageTag struct {
		ImageID  int
		TagID    int
		IDCSV    string
		KeepID   int
		RowCount int
	}

	var duplicates []duplicateImageTag
	for rows.Next() {
		var item duplicateImageTag
		if err = rows.Scan(&item.ImageID, &item.TagID, &item.IDCSV, &item.KeepID, &item.RowCount); err != nil {
			return err
		}
		duplicates = append(duplicates, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(duplicates) == 0 {
		return nil
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	for _, item := range duplicates {
		for _, imageTagID := range splitCSVInts(item.IDCSV) {
			if imageTagID == item.KeepID {
				continue
			}
			if _, err = tx.Exec(`DELETE FROM image_tag WHERE id = ?`, imageTagID); err != nil {
				return err
			}
		}
	}

	err = tx.Commit()
	return err
}

func splitCSVInts(raw string) []int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	parts := strings.Split(raw, ",")
	values := make([]int, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		value, err := strconv.Atoi(part)
		if err != nil {
			continue
		}
		values = append(values, value)
	}
	return values
}

func ensureColumnExists(table string, column string, alterSQL string) {
	_, err := db.Exec(alterSQL)
	if err == nil {
		return
	}
	if strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return
	}
	log.Fatal().Err(err).Str("table", table).Str("column", column).Msg("Failed to ensure column exists")
}

func uniqueInts(values []int) []int {
	if len(values) == 0 {
		return nil
	}

	seen := make(map[int]struct{}, len(values))
	unique := make([]int, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}
