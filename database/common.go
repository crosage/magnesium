package database

import (
	"database/sql"
	_ "github.com/mattn/go-sqlite3"
	"github.com/rs/zerolog/log"
	"os"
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
		owner_user_id INTEGER DEFAULT 0,
		name TEXT,
		uid TEXT,
		avatar_url TEXT DEFAULT "",
		avatar_updated_at INTEGER DEFAULT 0,
		FOREIGN KEY (owner_user_id) REFERENCES app_user(id) ON DELETE CASCADE
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("author", "owner_user_id", `ALTER TABLE author ADD COLUMN owner_user_id INTEGER DEFAULT 0`)
	ensureColumnExists("author", "avatar_url", `ALTER TABLE author ADD COLUMN avatar_url TEXT DEFAULT ""`)
	ensureColumnExists("author", "avatar_updated_at", `ALTER TABLE author ADD COLUMN avatar_updated_at INTEGER DEFAULT 0`)

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS tag (
		id INTEGER PRIMARY KEY,
		owner_user_id INTEGER DEFAULT 0,
		name TEXT,
		translate_name TEXT DEFAULT "",
		FOREIGN KEY (owner_user_id) REFERENCES app_user(id) ON DELETE CASCADE
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("tag", "owner_user_id", `ALTER TABLE tag ADD COLUMN owner_user_id INTEGER DEFAULT 0`)

	_, err = db.Exec(`
    CREATE TABLE IF NOT EXISTS image (
        id INTEGER PRIMARY KEY,
        owner_user_id INTEGER DEFAULT 0,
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
        FOREIGN KEY (owner_user_id) REFERENCES app_user(id) ON DELETE CASCADE,
        FOREIGN KEY (author_id) REFERENCES author(id) ON DELETE CASCADE
    );`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("image", "owner_user_id", `ALTER TABLE image ADD COLUMN owner_user_id INTEGER DEFAULT 0`)
	ensureColumnExists("image", "published_at", `ALTER TABLE image ADD COLUMN published_at INTEGER DEFAULT 0`)

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS page (
		id INTEGER PRIMARY KEY,
		owner_user_id INTEGER DEFAULT 0,
		image_id INTEGER,
		page_id INTEGER,
		FOREIGN KEY (owner_user_id) REFERENCES app_user(id) ON DELETE CASCADE,
		FOREIGN KEY (image_id) REFERENCES image(id) ON DELETE CASCADE 
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("page", "owner_user_id", `ALTER TABLE page ADD COLUMN owner_user_id INTEGER DEFAULT 0`)

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS image_tag (
		id INTEGER PRIMARY KEY,
		owner_user_id INTEGER DEFAULT 0,
		image_id INTEGER,
		tag_id INTEGER,
		FOREIGN KEY (owner_user_id) REFERENCES app_user(id) ON DELETE CASCADE,
		FOREIGN KEY (image_id) REFERENCES image(pid) ON DELETE CASCADE,
		FOREIGN KEY (tag_id) REFERENCES tag(id) ON DELETE CASCADE
	);`)
	if err != nil {
		log.Fatal().Err(err)
	}
	ensureColumnExists("image_tag", "owner_user_id", `ALTER TABLE image_tag ADD COLUMN owner_user_id INTEGER DEFAULT 0`)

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

	indexStatements := []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_app_user_name ON app_user(name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_user_configuration_user_key ON user_configuration(user_id, key)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_author_owner_uid ON author(owner_user_id, uid)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_author_owner_name ON author(owner_user_id, name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_tag_owner_name ON tag(owner_user_id, name)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_image_owner_pid ON image(owner_user_id, pid)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_page_owner_image_page ON page(owner_user_id, image_id, page_id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_image_tag_owner_image_tag ON image_tag(owner_user_id, image_id, tag_id)`,
	}
	for _, statement := range indexStatements {
		if _, err = db.Exec(statement); err != nil {
			log.Fatal().Err(err).Str("statement", statement).Msg("Failed to create index")
		}
	}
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
