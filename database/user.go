package database

import (
	"database/sql"
	"fmt"
	"go_/structs"
	"strings"
	"time"
)

const (
	userConfigPixivCookie = "pixiv_cookie"
	defaultAppUserName    = "Default"
)

func EnsureActiveAppUser() (structs.AppUser, error) {
	user, err := GetActiveAppUser()
	if err == nil {
		return user, nil
	}
	if err != sql.ErrNoRows {
		return structs.AppUser{}, err
	}

	now := time.Now().Unix()
	result, err := db.Exec(`
		INSERT INTO app_user(name, pixiv_user_id, is_active, created_at, updated_at)
		VALUES (?, ?, 1, ?, ?)
	`, defaultAppUserName, "", now, now)
	if err != nil {
		return structs.AppUser{}, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return structs.AppUser{}, err
	}

	return GetAppUserByID(int(id))
}

func ListAppUsers() ([]structs.AppUser, error) {
	rows, err := db.Query(`
		SELECT id, name, COALESCE(pixiv_user_id, ''), COALESCE(is_active, 0), COALESCE(created_at, 0), COALESCE(updated_at, 0)
		FROM app_user
		ORDER BY is_active DESC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []structs.AppUser
	for rows.Next() {
		var user structs.AppUser
		if err := scanAppUserRow(rows, &user); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return users, nil
}

func GetActiveAppUser() (structs.AppUser, error) {
	var user structs.AppUser
	row := db.QueryRow(`
		SELECT id, name, COALESCE(pixiv_user_id, ''), COALESCE(is_active, 0), COALESCE(created_at, 0), COALESCE(updated_at, 0)
		FROM app_user
		WHERE is_active = 1
		ORDER BY id ASC
		LIMIT 1
	`)
	if err := scanAppUserRow(row, &user); err != nil {
		return user, err
	}
	return user, nil
}

func GetAppUserByID(id int) (structs.AppUser, error) {
	var user structs.AppUser
	row := db.QueryRow(`
		SELECT id, name, COALESCE(pixiv_user_id, ''), COALESCE(is_active, 0), COALESCE(created_at, 0), COALESCE(updated_at, 0)
		FROM app_user
		WHERE id = ?
	`, id)
	if err := scanAppUserRow(row, &user); err != nil {
		return user, err
	}
	return user, nil
}

func GetAppUserByPixivUserID(pixivUserID string) (structs.AppUser, error) {
	var user structs.AppUser
	row := db.QueryRow(`
		SELECT id, name, COALESCE(pixiv_user_id, ''), COALESCE(is_active, 0), COALESCE(created_at, 0), COALESCE(updated_at, 0)
		FROM app_user
		WHERE pixiv_user_id = ?
		LIMIT 1
	`, strings.TrimSpace(pixivUserID))
	if err := scanAppUserRow(row, &user); err != nil {
		return user, err
	}
	return user, nil
}

func CreateAppUser(name string, pixivUserID string, setActive bool) (structs.AppUser, error) {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return structs.AppUser{}, fmt.Errorf("user name is required")
	}

	now := time.Now().Unix()
	tx, err := db.Begin()
	if err != nil {
		return structs.AppUser{}, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if setActive {
		if _, err = tx.Exec(`UPDATE app_user SET is_active = 0, updated_at = ?`, now); err != nil {
			return structs.AppUser{}, err
		}
	}

	result, err := tx.Exec(`
		INSERT INTO app_user(name, pixiv_user_id, is_active, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
	`, trimmedName, strings.TrimSpace(pixivUserID), setActive, now, now)
	if err != nil {
		return structs.AppUser{}, err
	}

	id, err := result.LastInsertId()
	if err != nil {
		return structs.AppUser{}, err
	}

	if err = tx.Commit(); err != nil {
		return structs.AppUser{}, err
	}
	return GetAppUserByID(int(id))
}

func SetActiveAppUser(id int) error {
	now := time.Now().Unix()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.Exec(`UPDATE app_user SET is_active = 0, updated_at = ?`, now); err != nil {
		return err
	}
	result, err := tx.Exec(`UPDATE app_user SET is_active = 1, updated_at = ? WHERE id = ?`, now, id)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func UpdateAppUserPixivUserID(id int, pixivUserID string) error {
	_, err := db.Exec(`
		UPDATE app_user
		SET pixiv_user_id = ?, updated_at = ?
		WHERE id = ?
	`, strings.TrimSpace(pixivUserID), time.Now().Unix(), id)
	return err
}

func UpdateAppUserName(id int, name string) error {
	_, err := db.Exec(`
		UPDATE app_user
		SET name = ?, updated_at = ?
		WHERE id = ?
	`, strings.TrimSpace(name), time.Now().Unix(), id)
	return err
}

func GetUserConfiguration(userID int, key string) (string, error) {
	var value sql.NullString
	err := db.QueryRow(`
		SELECT value
		FROM user_configuration
		WHERE user_id = ? AND key = ?
	`, userID, key).Scan(&value)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	return value.String, nil
}

func SetUserConfiguration(userID int, key string, value string) error {
	_, err := db.Exec(`
		INSERT INTO user_configuration(user_id, key, value)
		VALUES (?, ?, ?)
		ON CONFLICT(user_id, key) DO UPDATE SET value = excluded.value
	`, userID, key, value)
	return err
}

func BackfillOwnedData(defaultUserID int) error {
	statements := []string{
		`UPDATE author SET owner_user_id = ? WHERE COALESCE(owner_user_id, 0) = 0`,
		`UPDATE tag SET owner_user_id = ? WHERE COALESCE(owner_user_id, 0) = 0`,
		`UPDATE image SET owner_user_id = ? WHERE COALESCE(owner_user_id, 0) = 0`,
		`UPDATE page SET owner_user_id = ? WHERE COALESCE(owner_user_id, 0) = 0`,
		`UPDATE image_tag SET owner_user_id = ? WHERE COALESCE(owner_user_id, 0) = 0`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement, defaultUserID); err != nil {
			return err
		}
	}
	return nil
}

func MigrateLegacyPixivCookie(defaultUserID int) error {
	var legacyCookie sql.NullString
	err := db.QueryRow(`SELECT value FROM configuration WHERE key = ?`, userConfigPixivCookie).Scan(&legacyCookie)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if !legacyCookie.Valid || strings.TrimSpace(legacyCookie.String) == "" {
		return nil
	}

	existingCookie, err := GetUserConfiguration(defaultUserID, userConfigPixivCookie)
	if err != nil {
		return err
	}
	if strings.TrimSpace(existingCookie) != "" {
		return nil
	}
	return SetUserConfiguration(defaultUserID, userConfigPixivCookie, legacyCookie.String)
}

func scanAppUserRow(scanner interface {
	Scan(dest ...interface{}) error
}, user *structs.AppUser) error {
	return scanner.Scan(
		&user.ID,
		&user.Name,
		&user.PixivUserID,
		&user.IsActive,
		&user.CreatedAt,
		&user.UpdatedAt,
	)
}
